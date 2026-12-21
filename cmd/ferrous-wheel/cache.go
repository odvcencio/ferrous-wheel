package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	fwhostfs "m31labs.dev/ferrous-wheel/hostfs"
	fwops "m31labs.dev/ferrous-wheel/ops"
	fwweb "m31labs.dev/ferrous-wheel/web"
)

var (
	goVersionOnce   sync.Once
	cachedGoVersion string
)

func goToolVersion() string {
	goVersionOnce.Do(func() {
		out, err := exec.Command("go", "version").Output()
		if err == nil {
			cachedGoVersion = strings.TrimSpace(string(out))
		}
	})
	return cachedGoVersion
}

func hasGoEmbedDirective(src []byte) bool {
	for _, line := range bytes.Split(src, []byte("\n")) {
		trimmed := bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(trimmed, []byte("//go:embed ")) || bytes.HasPrefix(trimmed, []byte("//go:embed\t")) || bytes.Equal(trimmed, []byte("//go:embed")) {
			return true
		}
	}
	return false
}

func hashEmbeddedFS(writePart func(string, []byte), prefix string, fsys fs.FS) bool {
	var paths []string
	if err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || p == "." {
			return nil
		}
		paths = append(paths, p)
		return nil
	}); err != nil {
		return false
	}
	sort.Strings(paths)
	for _, p := range paths {
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return false
		}
		writePart(prefix+":"+p, data)
	}
	return true
}

func cacheDisabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("FW_NO_CACHE")))
	return v == "1" || v == "true" || v == "yes"
}

func resolveCacheBinDir() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("FW_CACHE_DIR")); custom != "" {
		return filepath.Join(custom, "bin"), nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "ferrous-wheel", "bin"), nil
}

// singleFileCachePath computes a content-addressed cache path for a single-file
// transpiled Go program. Returns "" if caching is disabled or unsafe (e.g. a
// host go.mod with local replace directives whose target could change).
func singleFileCachePath(goCode, sourcePath string) string {
	if cacheDisabled() {
		return ""
	}
	binDir, err := resolveCacheBinDir()
	if err != nil {
		return ""
	}

	h := sha256.New()
	writePart := func(label string, data []byte) {
		h.Write([]byte(label))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{0})
	}

	if hasGoEmbedDirective([]byte(goCode)) {
		return ""
	}

	writePart("version", []byte("fw-cache-v2"))
	writePart("fwversion", []byte(versionLine()))
	writePart("go", []byte(runtime.Version()))
	writePart("gotool", []byte(goToolVersion()))
	writePart("goos", []byte(runtime.GOOS))
	writePart("goarch", []byte(runtime.GOARCH))
	writePart("goflags", []byte(os.Getenv("GOFLAGS")))
	writePart("gowork", []byte(os.Getenv("GOWORK")))
	writePart("goexperiment", []byte(os.Getenv("GOEXPERIMENT")))
	writePart("cgo", []byte(os.Getenv("CGO_ENABLED")))
	writePart("code", []byte(goCode))
	if strings.Contains(goCode, `"m31labs.dev/ferrous-wheel/web"`) {
		writePart("fwweb", []byte(fwweb.EmbeddedSource))
	}
	if strings.Contains(goCode, `"m31labs.dev/ferrous-wheel/ops"`) {
		if !hashEmbeddedFS(writePart, "fwops", fwops.EmbeddedFiles) {
			return ""
		}
	}
	if strings.Contains(goCode, `"m31labs.dev/ferrous-wheel/hostfs"`) {
		if !hashEmbeddedFS(writePart, "fwhostfs", fwhostfs.EmbeddedFiles) {
			return ""
		}
	}

	parentMod := ""
	if sourcePath != "" {
		if absSource, err := filepath.Abs(sourcePath); err == nil {
			parentMod = findParentGoMod(filepath.Dir(absSource))
		}
	}

	if parentMod != "" {
		goModBytes, err := os.ReadFile(filepath.Join(parentMod, "go.mod"))
		if err != nil {
			return ""
		}
		parsedMod, err := modfile.Parse("go.mod", goModBytes, nil)
		if err != nil {
			return ""
		}
		// Local filesystem replace directives can change independently of go.mod/go.sum.
		for _, rep := range parsedMod.Replace {
			if rep.New.Version == "" {
				return ""
			}
		}
		writePart("gomod", goModBytes)
		if goSumBytes, err := os.ReadFile(filepath.Join(parentMod, "go.sum")); err == nil {
			writePart("gosum", goSumBytes)
		}

		// If the transpiled script imports packages from the enclosing module,
		// hash the Go files in those local package directories so edits invalidate
		// the cached binary immediately.
		if parsedMod.Module != nil && parsedMod.Module.Mod.Path != "" {
			if !hashLocalModuleImports(h, goCode, parentMod, parsedMod.Module.Mod.Path) {
				return ""
			}
		}
	}

	key := hex.EncodeToString(h.Sum(nil))[:32]
	name := key
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(binDir, name)
}

// hashLocalModuleImports walks local packages imported by goCode from the
// enclosing module and feeds their .go file contents into h. Returns false if
// any local package cannot be safely hashed.
func hashLocalModuleImports(h interface{ Write([]byte) (int, error) }, goCode, moduleRoot, modulePath string) bool {
	visited := make(map[string]bool)
	queue, ok := extractGoImports([]byte(goCode))
	if !ok {
		return false
	}
	for len(queue) > 0 {
		imp := queue[0]
		queue = queue[1:]
		if visited[imp] {
			continue
		}
		visited[imp] = true

		var pkgDir string
		if imp == modulePath {
			pkgDir = moduleRoot
		} else if strings.HasPrefix(imp, modulePath+"/") {
			rel := strings.TrimPrefix(imp, modulePath+"/")
			pkgDir = filepath.Join(moduleRoot, filepath.FromSlash(rel))
		} else {
			continue
		}
		if !pathWithin(moduleRoot, pkgDir) {
			return false
		}
		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			return false
		}
		var names []string
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			n := entry.Name()
			if strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			full := filepath.Join(pkgDir, n)
			data, err := os.ReadFile(full)
			if err != nil {
				return false
			}
			h.Write([]byte("local:" + imp + "/" + n))
			h.Write([]byte{0})
			h.Write(data)
			h.Write([]byte{0})
			subs, ok := extractGoImports(data)
			if !ok {
				return false
			}
			for _, sub := range subs {
				if !visited[sub] && (sub == modulePath || strings.HasPrefix(sub, modulePath+"/")) {
					queue = append(queue, sub)
				}
			}
		}
	}
	return true
}

func extractGoImports(src []byte) ([]string, bool) {
	if hasGoEmbedDirective(src) {
		return nil, false
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "file.go", src, parser.ImportsOnly)
	if err != nil {
		return nil, false
	}
	out := make([]string, 0, len(file.Imports))
	for _, imp := range file.Imports {
		if imp.Path == nil {
			continue
		}
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, false
		}
		out = append(out, p)
	}
	return out, true
}

func isCachedBinaryReady(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return false
	}
	return true
}

func commitCachedBinary(srcBin, cacheBin string) {
	if cacheBin == "" {
		return
	}
	dir := filepath.Dir(cacheBin)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".fw-bin-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	data, err := os.ReadFile(srcBin)
	if err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, cacheBin); err != nil {
		os.Remove(tmpPath)
	}
}

func runCacheCLI(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if isHelpFlag(a) {
			msg, _ := helpForCommand("cache")
			fmt.Fprint(os.Stdout, msg)
			return 0
		}
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usageCache)
		return 1
	}
	switch args[0] {
	case "dir":
		dir, err := resolveCacheBinDir()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, dir)
		return 0
	case "clean":
		dir, err := resolveCacheBinDir()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(stderr, "error: clean cache: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "Unknown cache subcommand: %s\n%s", args[0], usageCache)
		return 1
	}
}
