package main

import (
	"encoding/json"
	"errors"
	"fmt"
	gobuild "go/build"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/modfile"
	ferrouswheel "m31labs.dev/ferrous-wheel"
)

const usageTest = "Usage: ferrous-wheel test [go test flags...] [dir|file_test.fw] [-- go test flags...]\n"

var goTestValueFlags = map[string]bool{
	"-run": true, "-skip": true, "-bench": true, "-benchtime": true,
	"-count": true, "-cpu": true, "-fuzz": true, "-fuzztime": true,
	"-fuzzminimizetime": true, "-list": true, "-parallel": true,
	"-timeout": true, "-shuffle": true, "-outputdir": true,
	"-covermode": true, "-coverpkg": true, "-coverprofile": true,
	"-cpuprofile": true, "-memprofile": true, "-blockprofile": true,
	"-mutexprofile": true, "-trace": true, "-tags": true,
	"-ldflags": true, "-gcflags": true, "-asmflags": true,
	"-mod": true, "-p": true, "-exec": true, "-vet": true,
	"-o": true, "-C": true,
}

func goTestFlagTakesValue(flag string) bool {
	if strings.HasPrefix(flag, "--") {
		flag = flag[1:]
	}
	return goTestValueFlags[flag]
}

func parseTestArgs(args []string) (target string, goTestFlags []string, showHelp bool) {
	target = "."
	targetSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			goTestFlags = append(goTestFlags, args[i+1:]...)
			break
		}
		if isHelpFlag(arg) {
			return "", nil, true
		}
		if strings.HasPrefix(arg, "-") {
			goTestFlags = append(goTestFlags, arg)
			if !strings.Contains(arg, "=") && goTestFlagTakesValue(arg) && i+1 < len(args) {
				i++
				goTestFlags = append(goTestFlags, args[i])
			}
			continue
		}
		if !targetSet {
			target = arg
			targetSet = true
			continue
		}
		goTestFlags = append(goTestFlags, arg)
	}
	return target, goTestFlags, false
}

// runTestCLI implements `ferrous-wheel test [go test flags...] [dir|file_test.fw] [-- go test flags...]`.
// It transpiles both `.fw` and `*_test.fw` files into an out-of-tree Go overlay
// (mapping `foo_test.fw` -> `foo_fw_test.go` so `go test` recognizes test files)
// and invokes `go test` with exact exit-code passthrough.
func runTestCLI(args []string, stderr io.Writer) int {
	target, goTestFlags, showHelp := parseTestArgs(args)
	if showHelp {
		msg, _ := helpForCommand("test")
		fmt.Fprint(os.Stdout, msg)
		return 0
	}
	if err := runFWTest(target, goTestFlags); err != nil {
		var status *exitStatusError
		if errors.As(err, &status) {
			return status.code
		}
		printCommandError(stderr, err)
		return 1
	}
	return 0
}

func runFWTest(target string, goTestFlags []string) error {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	absTarget, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("resolve test target: %w", err)
	}
	info, err := os.Stat(absTarget)
	if err != nil {
		return fmt.Errorf("inspect test target: %w", err)
	}
	dir := absTarget
	if !info.IsDir() {
		if !strings.HasSuffix(absTarget, ".fw") {
			return fmt.Errorf("test target must be a directory or .fw file: %s", target)
		}
		dir = filepath.Dir(absTarget)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve test directory: %w", err)
	}

	// Collect all .fw and *_test.fw files in the target directory plus any local
	// imported .fw packages inside the enclosing module.
	moduleRoot := findParentGoMod(realDir)
	modulePath := ""
	if moduleRoot != "" {
		if realMod, err := filepath.EvalSymlinks(moduleRoot); err == nil {
			moduleRoot = realMod
		}
		if data, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod")); err == nil {
			modulePath = modfile.ModulePath(data)
		}
	}

	entries, err := os.ReadDir(realDir)
	if err != nil {
		return fmt.Errorf("read test directory: %w", err)
	}
	var fwFiles []fwPackageFile
	seenPaths := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".fw") {
			continue
		}
		full := filepath.Join(realDir, name)
		data, err := os.ReadFile(full)
		if err != nil {
			return fmt.Errorf("read %s: %w", full, err)
		}
		fwFiles = append(fwFiles, fwPackageFile{path: full, relative: name, source: data})
		seenPaths[full] = true
	}

	// Also discover any non-test local imported .fw packages if this dir has regular .fw files.
	if pkg, discoverErr := discoverFWPackage(realDir, gobuild.Default); discoverErr == nil {
		for _, f := range pkg.files {
			if !seenPaths[f.path] {
				fwFiles = append(fwFiles, f)
				seenPaths[f.path] = true
			}
		}
	}

	if len(fwFiles) == 0 {
		return fmt.Errorf("no .fw files found in %s", target)
	}
	sort.Slice(fwFiles, func(i, j int) bool { return fwFiles[i].path < fwFiles[j].path })

	stageDir, err := os.MkdirTemp("", "ferrous-wheel-test-*")
	if err != nil {
		return fmt.Errorf("create test staging directory: %w", err)
	}
	if realStage, err := filepath.EvalSymlinks(stageDir); err == nil {
		stageDir = realStage
	}
	defer os.RemoveAll(stageDir)

	replacements := make(map[string]string, len(fwFiles))
	buildDir := realDir
	backingDir := stageDir
	if modulePath == "" {
		buildDir = stageDir
		backingDir = filepath.Join(stageDir, ".backing")
		if err := os.Mkdir(backingDir, 0o700); err != nil {
			return fmt.Errorf("create backing dir: %w", err)
		}
		if err := os.WriteFile(filepath.Join(stageDir, "go.mod"), []byte("module fwtest\n\ngo 1.25.0\n"), 0o644); err != nil {
			return fmt.Errorf("write temporary go.mod: %w", err)
		}
		if err := overlayStandaloneAssets(realDir, stageDir, replacements); err != nil {
			return err
		}
	}

	resultDefined, optionDefined := false, false
	for i, file := range fwFiles {
		isTestFile := strings.HasSuffix(file.path, "_test.fw")
		var virtual string
		if isTestFile {
			base := strings.TrimSuffix(filepath.Base(file.path), "_test.fw")
			genName := base + "_fw_test.go"
			if modulePath == "" {
				virtual = filepath.Join(stageDir, genName)
			} else {
				virtual = filepath.Join(filepath.Dir(file.path), genName)
			}
		} else {
			if modulePath == "" {
				virtual = filepath.Join(stageDir, filepath.Base(file.path)+".go")
			} else {
				virtual = file.path + ".go"
			}
		}

		goCode, warnings, err := transpileSourceWithOptions(file.path, file.source, ferrouswheel.TranspileOptions{
			OmitResultType: resultDefined,
			OmitOptionType: optionDefined,
		})
		if err != nil {
			return err
		}
		res, opt, err := packageGenericTypes(goCode)
		if err != nil {
			return fmt.Errorf("inspect generated Go for %s: %w", file.path, err)
		}
		resultDefined = resultDefined || res
		optionDefined = optionDefined || opt
		goCode = namespaceFWHelpers(goCode, i)
		printWarnings(os.Stderr, warnings)

		backing := filepath.Join(backingDir, fmt.Sprintf("test-src-%04d.go", i))
		if err := os.WriteFile(backing, []byte(goCode), 0o644); err != nil {
			return fmt.Errorf("write generated Go for %s: %w", file.path, err)
		}
		replacements[virtual] = backing
	}

	overlayData, err := json.Marshal(struct {
		Replace map[string]string `json:"Replace"`
	}{Replace: replacements})
	if err != nil {
		return fmt.Errorf("encode test overlay: %w", err)
	}
	overlayPath := filepath.Join(stageDir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlayData, 0o600); err != nil {
		return fmt.Errorf("write test overlay: %w", err)
	}

	cmdArgs := []string{"test", "-buildvcs=false", "-overlay=" + overlayPath}
	cmdArgs = append(cmdArgs, goTestFlags...)
	cmdArgs = append(cmdArgs, ".")
	cmd := exec.Command("go", cmdArgs...)
	cmd.Dir = buildDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err, sig := runWithSignals(cmd, signals); err != nil || sig != nil {
		if sig != nil {
			return &exitStatusError{code: 128 + signalNumber(sig), label: "test"}
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return &exitStatusError{code: processExitCode(exit), label: "test"}
		}
		return fmt.Errorf("go test: %w", err)
	}
	return nil
}

type fileStamp struct {
	modTime int64
	size    int64
}

func snapshotFWPath(path string) map[string]fileStamp {
	stamps := make(map[string]fileStamp)
	info, err := os.Stat(path)
	if err != nil {
		return stamps
	}
	if !info.IsDir() {
		stamps[path] = fileStamp{modTime: info.ModTime().UnixNano(), size: info.Size()}
		return stamps
	}
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && p != path {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".fw") {
			if fi, statErr := d.Info(); statErr == nil {
				stamps[p] = fileStamp{modTime: fi.ModTime().UnixNano(), size: fi.Size()}
			}
		}
		return nil
	})
	return stamps
}

func stampsChanged(prev, next map[string]fileStamp) bool {
	if len(prev) != len(next) {
		return true
	}
	for k, v := range next {
		if prev[k] != v {
			return true
		}
	}
	return false
}

// runWatchWithPolicy runs a script or package immediately and re-runs whenever
// any watched .fw file changes, until interrupted by SIGINT or SIGTERM.
func runWatchWithPolicy(path, cwd string, scriptArgs []string, check *loadedPolicy, stderr io.Writer) error {
	if path == "-" {
		return fmt.Errorf("--watch cannot be used with stdin (-)")
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	execOnce := func() {
		if err := runScriptWithPolicy(path, cwd, scriptArgs, check); err != nil {
			printCommandError(stderr, err)
		}
	}

	prev := snapshotFWPath(path)
	execOnce()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-signals:
			return nil
		case <-ticker.C:
			next := snapshotFWPath(path)
			if stampsChanged(prev, next) {
				prev = next
				fmt.Fprintf(stderr, "[watch] change detected, re-running %s...\n", filepath.Base(path))
				execOnce()
			}
		}
	}
}
