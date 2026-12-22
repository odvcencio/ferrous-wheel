package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	gobuild "go/build"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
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
	target, goTestFlags, testBinArgs, showHelp := parseTestArgsSplit(args)
	goTestFlags = append(goTestFlags, testBinArgs...)
	return target, goTestFlags, showHelp
}

func parseTestArgsSplit(args []string) (target string, goTestFlags []string, testBinArgs []string, showHelp bool) {
	target = "."
	targetSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			testBinArgs = append(testBinArgs, args[i+1:]...)
			break
		}
		if isHelpFlag(arg) {
			return "", nil, nil, true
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
	return target, goTestFlags, testBinArgs, false
}

// runTestCLI implements `ferrous-wheel test [go test flags...] [dir|file_test.fw] [-- go test flags...]`.
// It transpiles both `.fw` and `*_test.fw` files into an out-of-tree Go overlay
// (mapping `foo_test.fw` -> `foo_fw_test.go` so `go test` recognizes test files)
// and invokes `go test` with exact exit-code passthrough.
func runTestCLI(args []string, stderr io.Writer) int {
	target, goTestFlags, testBinArgs, showHelp := parseTestArgsSplit(args)
	if showHelp {
		msg, _ := helpForCommand("test")
		fmt.Fprint(os.Stdout, msg)
		return 0
	}
	if err := runFWTest(target, goTestFlags, testBinArgs); err != nil {
		var status *exitStatusError
		if errors.As(err, &status) {
			return status.code
		}
		printCommandError(stderr, err)
		return 1
	}
	return 0
}

func runFWTest(target string, goTestFlags, testBinArgs []string) error {
	return runFWTestWithOptions(context.Background(), target, goTestFlags, testBinArgs, nil, os.Stdout, os.Stderr, true)
}

func runFWTestWithOptions(ctx context.Context, target string, goTestFlags, testBinArgs, extraEnv []string, stdout, stderr io.Writer, handleSignals bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	var signals chan os.Signal
	if handleSignals {
		signals = make(chan os.Signal, 2)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(signals)
	}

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
	// Discover local .fw packages imported by *_test.fw files (which discoverFWPackage skips).
	var testFiles []fwPackageFile
	for _, f := range fwFiles {
		if strings.HasSuffix(f.path, "_test.fw") {
			testFiles = append(testFiles, f)
		}
	}
	for _, tf := range testFiles {
		if pkg, discoverErr := discoverFWImports(tf.path, tf.source, gobuild.Default); discoverErr == nil && pkg != nil {
			for _, f := range pkg.files {
				if !seenPaths[f.path] {
					fwFiles = append(fwFiles, f)
					seenPaths[f.path] = true
				}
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

	var combinedGo strings.Builder
	type generics struct{ result, option bool }
	defined := make(map[string]generics)
	dirCounts := make(map[string]int, len(fwFiles))
	for _, file := range fwFiles {
		dirCounts[filepath.Dir(file.path)]++
	}
	multiFile := make(map[string]bool, len(dirCounts))
	for d, count := range dirCounts {
		multiFile[d] = len(fwFiles) > 1 || dirHasMultipleSourceFiles(d, count)
	}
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

		fileDir := filepath.Dir(file.path)
		have := defined[fileDir]
		goCode, warnings, err := transpileSourceWithOptions(file.path, file.source, ferrouswheel.TranspileOptions{
			OmitResultType:   have.result,
			OmitOptionType:   have.option,
			MultiFilePackage: multiFile[fileDir],
		})
		if err != nil {
			return err
		}
		res, opt, err := packageGenericTypes(goCode)
		if err != nil {
			return fmt.Errorf("inspect generated Go for %s: %w", file.path, err)
		}
		defined[fileDir] = generics{result: have.result || res, option: have.option || opt}
		goCode = namespaceFWHelpers(goCode, i)
		combinedGo.WriteString(goCode)
		combinedGo.WriteByte('\n')
		printWarnings(stderr, warnings)

		backing := filepath.Join(backingDir, fmt.Sprintf("test-src-%04d.go", i))
		if err := os.WriteFile(backing, []byte(goCode), 0o644); err != nil {
			return fmt.Errorf("write generated Go for %s: %w", file.path, err)
		}
		replacements[virtual] = backing
	}
	if modulePath == "" {
		extraMod, err := materializeEmbeddedRuntimePackages(stageDir, combinedGo.String())
		if err != nil {
			return err
		}
		if extraMod != "" {
			if err := os.WriteFile(filepath.Join(stageDir, "go.mod"), []byte("module fwtest\n\ngo 1.25.0\n"+extraMod), 0o644); err != nil {
				return fmt.Errorf("write temporary go.mod: %w", err)
			}
		}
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
	cmdArgs = append(cmdArgs, testBinArgs...)
	cmd := exec.CommandContext(ctx, "go", cmdArgs...)
	cmd.Dir = buildDir
	if len(extraEnv) > 0 {
		cmd.Env = append(append([]string(nil), extraEnv...), "GOWORK=off")
	} else {
		cmd.Env = append(os.Environ(), "GOWORK=off")
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if handleSignals {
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
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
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
	isWatched := func(name string) bool {
		return strings.HasSuffix(name, ".fw") || strings.HasSuffix(name, ".go")
	}
	if !info.IsDir() {
		stamps[path] = fileStamp{modTime: info.ModTime().UnixNano(), size: info.Size()}
		dir := filepath.Dir(path)
		if entries, readErr := os.ReadDir(dir); readErr == nil {
			for _, d := range entries {
				if d.IsDir() || strings.HasPrefix(d.Name(), ".") || !isWatched(d.Name()) {
					continue
				}
				p := filepath.Join(dir, d.Name())
				if fi, statErr := d.Info(); statErr == nil {
					stamps[p] = fileStamp{modTime: fi.ModTime().UnixNano(), size: fi.Size()}
				}
			}
		}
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
		if isWatched(d.Name()) {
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

func runWatchCommand(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	prepareProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := postStartProcessGroup(cmd); err != nil {
		killErr := cmd.Process.Kill()
		waitErr := cmd.Wait()
		return errors.Join(fmt.Errorf("attach process group: %w", err), killErr, waitErr)
	}
	defer func() {
		_ = releaseProcessGroup(cmd)
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = killProcessGroup(cmd)
		return <-done
	}
}

// runWatchWithPolicy runs a script or package immediately and restarts whenever
// any watched .fw or .go file changes, terminating any active run cleanly.
func runWatchWithPolicy(path, cwd string, scriptArgs []string, check *loadedPolicy, stderr io.Writer) error {
	if path == "-" {
		return fmt.Errorf("--watch cannot be used with stdin (-)")
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	var activeCancel context.CancelFunc
	var activeDone chan struct{}
	stopActive := func() {
		if activeCancel != nil {
			activeCancel()
			activeCancel = nil
		}
		if activeDone != nil {
			<-activeDone
			activeDone = nil
		}
	}
	startRun := func() {
		stopActive()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		activeCancel = cancel
		activeDone = done
		go func() {
			defer close(done)
			staged, err := stageCLIInputWithPolicy(path, gobuild.Default, check)
			if err != nil {
				printCommandError(stderr, err)
				return
			}
			defer staged.cleanup()
			if err := staged.ensureBuildDir(); err != nil {
				printCommandError(stderr, err)
				return
			}
			bin := filepath.Join(staged.stageDir, "fwwatch")
			if runtime.GOOS == "windows" {
				bin += ".exe"
			}
			buildArgs := []string{"build", "-buildvcs=false"}
			if staged.overlayPath != "" {
				buildArgs = append(buildArgs, "-overlay="+staged.overlayPath)
			}
			buildArgs = append(buildArgs, "-o", bin, staged.targetBuildInput())
			buildCmd := exec.Command("go", buildArgs...)
			buildCmd.Dir = staged.buildDir
			if staged.fwSourcePackage != nil {
				buildCmd.Env = append(os.Environ(), "GOWORK=off")
			}
			buildCmd.Stdout = os.Stdout
			buildCmd.Stderr = stderr
			if err := runWatchCommand(ctx, buildCmd); err != nil {
				if ctx.Err() == nil {
					printCommandError(stderr, fmt.Errorf("go build: %w", err))
				}
				return
			}
			if ctx.Err() != nil {
				return
			}
			cmd := exec.Command(bin, scriptArgs...)
			cmd.Dir = cwd
			cmd.Stdout = os.Stdout
			cmd.Stderr = stderr
			if err := runWatchCommand(ctx, cmd); err != nil && ctx.Err() == nil {
				printCommandError(stderr, scriptRunError(err))
			}
		}()
	}

	prev := snapshotFWPath(path)
	startRun()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-signals:
			stopActive()
			return nil
		case <-ticker.C:
			next := snapshotFWPath(path)
			if stampsChanged(prev, next) {
				prev = next
				stopActive()
				fmt.Fprintf(stderr, "[watch] change detected, re-running %s...\n", filepath.Base(path))
				startRun()
			}
		}
	}
}
