package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	gobuild "go/build"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	ferrouswheel "m31labs.dev/ferrous-wheel"
)

const maxSourcePackageFiles = 4096

type fwPackageFile struct {
	path     string
	relative string
	source   []byte
}

type fwSourcePackage struct {
	dir        string
	moduleRoot string
	modulePath string
	files      []fwPackageFile
	// scriptDir is set for a single-file script. The .fw files of that
	// directory are separate scripts, not one package, so they stay out
	// of the build even when the directory is also an imported Go package.
	scriptDir string
}

type sourceImport struct {
	path string
	file string
	line int
}

// discoverFWPackage follows local imports from the input directory. Each
// directory is one Go package. Files and imports are visited in name order.
func discoverFWPackage(inputDir string, target gobuild.Context) (*fwSourcePackage, error) {
	abs, err := filepath.Abs(inputDir)
	if err != nil {
		return nil, fmt.Errorf("resolve package directory: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("inspect package directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("package input is not a directory: %s", inputDir)
	}
	// The Go command resolves its working directory before it looks up overlay
	// paths. Use the same physical paths for the package and its module root.
	realDir, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve package directory: %w", err)
	}
	pkg, err := newFWSourcePackage(realDir)
	if err != nil {
		return nil, err
	}
	if err := pkg.collect([]string{pkg.dir}, target); err != nil {
		return nil, err
	}
	foundEntryFile := false
	for _, file := range pkg.files {
		if filepath.Dir(file.path) == pkg.dir {
			foundEntryFile = true
			break
		}
	}
	if !foundEntryFile {
		return nil, fmt.Errorf("package directory has no .fw files: %s", inputDir)
	}
	return pkg, nil
}

// discoverFWImports returns the local .fw packages that a single-file script
// imports, directly or through other local packages. The script itself is
// not in the result. It returns nil when the script is outside a Go module or
// imports no local .fw package: the Go tool then needs no help.
func discoverFWImports(entryPath string, source []byte, target gobuild.Context) (*fwSourcePackage, error) {
	abs, err := filepath.Abs(entryPath)
	if err != nil {
		return nil, nil
	}
	realFile, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, nil
	}
	if findParentGoMod(filepath.Dir(realFile)) == "" {
		return nil, nil
	}
	pkg, err := newFWSourcePackage(filepath.Dir(realFile))
	if err != nil {
		// A go.mod that cannot be read is the Go tool's to report.
		return nil, nil
	}
	pkg.scriptDir = pkg.dir
	imports, err := sourceImports(entryPath, source)
	if err != nil {
		// The transpiler reports what is wrong with the source.
		return nil, nil
	}
	var roots []string
	for _, imp := range imports {
		dir, ok := pkg.localImportDir(imp.path)
		if !ok {
			continue
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		roots = append(roots, dir)
	}
	if len(roots) == 0 {
		return nil, nil
	}
	if err := pkg.collect(roots, target); err != nil {
		return nil, err
	}
	if len(pkg.files) == 0 {
		return nil, nil
	}
	return pkg, nil
}

// newFWSourcePackage resolves the module that holds dir. dir must be a
// physical path. Without a go.mod above it, dir is its own root.
func newFWSourcePackage(dir string) (*fwSourcePackage, error) {
	pkg := &fwSourcePackage{dir: dir}
	pkg.moduleRoot = findParentGoMod(pkg.dir)
	if pkg.moduleRoot != "" {
		data, err := os.ReadFile(filepath.Join(pkg.moduleRoot, "go.mod"))
		if err != nil {
			return nil, fmt.Errorf("read go.mod: %w", err)
		}
		pkg.modulePath = modfile.ModulePath(data)
		if pkg.modulePath == "" {
			return nil, fmt.Errorf("go.mod has no module path: %s", pkg.moduleRoot)
		}
	} else {
		pkg.moduleRoot = pkg.dir
	}
	realRoot, err := filepath.EvalSymlinks(pkg.moduleRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve module root: %w", err)
	}
	pkg.moduleRoot = realRoot
	return pkg, nil
}

// collect reads the .fw files of each root directory and of every local
// package that those files import, directly or through other packages.
func (pkg *fwSourcePackage) collect(roots []string, target gobuild.Context) error {
	realRoot := pkg.moduleRoot
	state := make(map[string]uint8)
	var stack []string
	var visit func(string) error
	visit = func(dir string) error {
		if state[dir] == 2 {
			return nil
		}
		if len(state) >= maxSourcePackageFiles {
			return fmt.Errorf("package graph exceeds %d directories", maxSourcePackageFiles)
		}
		state[dir] = 1
		stack = append(stack, dir)
		defer func() {
			stack = stack[:len(stack)-1]
			state[dir] = 2
		}()

		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return fmt.Errorf("resolve package directory %s: %w", dir, err)
		}
		if !pathWithin(realRoot, realDir) {
			return fmt.Errorf("package directory escapes module root: %s", dir)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("read package directory %s: %w", dir, err)
		}
		var imports []sourceImport
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_test.fw") {
				continue
			}
			isFW := strings.HasSuffix(name, ".fw")
			if !isFW && !strings.HasSuffix(name, ".go") {
				continue
			}
			if isFW && dir == pkg.scriptDir {
				continue
			}
			if isFW && entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("package source is a symlink: %s", filepath.Join(dir, name))
			}
			if !isFW {
				matched, err := target.MatchFile(dir, name)
				if err != nil {
					return fmt.Errorf("match Go source %s: %w", name, err)
				}
				if !matched {
					continue
				}
			}
			path := filepath.Join(dir, name)
			data, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read source %s: %w", path, err)
			}
			if isFW {
				if len(pkg.files) == maxSourcePackageFiles {
					return fmt.Errorf("package graph exceeds %d .fw files", maxSourcePackageFiles)
				}
				relative, err := filepath.Rel(pkg.moduleRoot, path)
				if err != nil {
					return fmt.Errorf("resolve source path %s: %w", path, err)
				}
				pkg.files = append(pkg.files, fwPackageFile{path: path, relative: filepath.ToSlash(relative), source: data})
			}
			found, err := sourceImports(path, data)
			if err != nil {
				return err
			}
			imports = append(imports, found...)
		}
		sort.Slice(imports, func(i, j int) bool {
			if imports[i].path == imports[j].path {
				if imports[i].file == imports[j].file {
					return imports[i].line < imports[j].line
				}
				return imports[i].file < imports[j].file
			}
			return imports[i].path < imports[j].path
		})
		for _, imp := range imports {
			child, ok := pkg.localImportDir(imp.path)
			if !ok {
				continue
			}
			if state[child] == 1 {
				start := 0
				for stack[start] != child {
					start++
				}
				cycle := make([]string, 0, len(stack)-start+1)
				for _, item := range append(append([]string(nil), stack[start:]...), child) {
					cycle = append(cycle, pkg.importName(item))
				}
				rel, _ := filepath.Rel(pkg.moduleRoot, imp.file)
				return fmt.Errorf("%s:%d: import cycle: %s", filepath.ToSlash(rel), imp.line, strings.Join(cycle, " -> "))
			}
			if err := visit(child); err != nil {
				return err
			}
		}
		return nil
	}
	for _, root := range roots {
		if err := visit(root); err != nil {
			return err
		}
	}
	sort.Slice(pkg.files, func(i, j int) bool { return pkg.files[i].relative < pkg.files[j].relative })
	return nil
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (pkg *fwSourcePackage) localImportDir(importPath string) (string, bool) {
	if pkg.modulePath == "" {
		return "", false
	}
	if importPath == pkg.modulePath {
		return pkg.moduleRoot, true
	}
	if !strings.HasPrefix(importPath, pkg.modulePath+"/") {
		return "", false
	}
	rel := strings.TrimPrefix(importPath, pkg.modulePath+"/")
	if rel == "" || filepath.IsAbs(filepath.FromSlash(rel)) || !pathWithin(".", filepath.FromSlash(rel)) {
		return "", false
	}
	return filepath.Join(pkg.moduleRoot, filepath.FromSlash(rel)), true
}

func (pkg *fwSourcePackage) importName(dir string) string {
	if pkg.modulePath == "" {
		return dir
	}
	rel, err := filepath.Rel(pkg.moduleRoot, dir)
	if err != nil || rel == "." {
		return pkg.modulePath
	}
	return pkg.modulePath + "/" + filepath.ToSlash(rel)
}

func sourceImports(path string, source []byte) ([]sourceImport, error) {
	cleaned := source
	if bytes.HasPrefix(cleaned, []byte("#!")) {
		if nl := bytes.IndexByte(cleaned, '\n'); nl >= 0 {
			cleaned = append(append([]byte("//"), bytes.Repeat([]byte(" "), max(0, nl-2))...), cleaned[nl:]...)
		} else {
			cleaned = []byte("package main\n")
		}
	}
	lineOffset := 0
	if !hasGoPackageHeader(cleaned) {
		cleaned = append([]byte("package main\n"), cleaned...)
		lineOffset = -1
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, cleaned, parser.ImportsOnly)
	if err != nil {
		return nil, fmt.Errorf("read imports in %s: %w", path, err)
	}
	imports := make([]sourceImport, 0, len(file.Imports))
	for _, item := range file.Imports {
		importPath, err := strconv.Unquote(item.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid import path: %w", fset.Position(item.Pos()), err)
		}
		line := fset.Position(item.Pos()).Line + lineOffset
		if line < 1 {
			line = 1
		}
		imports = append(imports, sourceImport{path: importPath, file: path, line: line})
	}
	return imports, nil
}

func hasGoPackageHeader(src []byte) bool {
	s := strings.TrimSpace(string(src))
	for len(s) > 0 {
		if strings.HasPrefix(s, "//") {
			if nl := strings.IndexByte(s, '\n'); nl >= 0 {
				s = strings.TrimSpace(s[nl+1:])
				continue
			}
			return false
		}
		if strings.HasPrefix(s, "/*") {
			if end := strings.Index(s, "*/"); end >= 0 {
				s = strings.TrimSpace(s[end+2:])
				continue
			}
			return false
		}
		break
	}
	return strings.HasPrefix(s, "package ") || strings.HasPrefix(s, "package\t")
}

type stagedFWPackage struct {
	*fwSourcePackage
	stageDir            string
	buildDir            string
	buildInput          string
	overlayPath         string
	overlayReplacements map[string]string
	source              []byte
	goCode              string
	sourcePath          string
	warnings            []ferrouswheel.Warning
	cleanup             func()
}

func (s *stagedFWPackage) targetBuildInput() string {
	if s.buildInput != "" {
		return s.buildInput
	}
	return "."
}

func stageCLIInput(path string, target gobuild.Context) (*stagedFWPackage, error) {
	return stageCLIInputWithPolicy(path, target, nil)
}

func stageCLIInputWithPolicy(path string, target gobuild.Context, check *loadedPolicy) (*stagedFWPackage, error) {
	return stageCLIInputWithOptions(path, target, check, os.Stderr)
}

func stageCLIInputWithOptions(path string, target gobuild.Context, check *loadedPolicy, warnOut io.Writer) (*stagedFWPackage, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect source: %w", err)
	}
	if info.IsDir() {
		return stageFWPackageWithOptions(path, target, check, warnOut)
	}
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read source %s: %w", path, err)
	}
	staged, err := stageInlineSourceWithOptions(path, path, source, check, warnOut)
	if err != nil {
		return nil, err
	}
	if err := staged.stageLocalImports(target, check); err != nil {
		staged.cleanup()
		return nil, err
	}
	return staged, nil
}

func stageInlineSourceWithPolicy(label, sourcePath string, source []byte, check *loadedPolicy) (*stagedFWPackage, error) {
	return stageInlineSourceWithOptions(label, sourcePath, source, check, os.Stderr)
}

func stageInlineSourceWithOptions(label, sourcePath string, source []byte, check *loadedPolicy, warnOut io.Writer) (*stagedFWPackage, error) {
	if check != nil {
		if err := check.checkSource(label, source); err != nil {
			return nil, err
		}
	}
	goCode, warnings, err := transpileSource(label, source)
	if err != nil {
		return nil, err
	}
	if warnOut != nil {
		printWarnings(warnOut, warnings)
	}
	return &stagedFWPackage{
		source:     source,
		goCode:     goCode,
		sourcePath: sourcePath,
		warnings:   warnings,
		cleanup:    func() {},
	}, nil
}

func (s *stagedFWPackage) ensureBuildDir() error {
	if s.buildDir != "" {
		return nil
	}
	proj, err := stageTempProject(s.goCode, s.sourcePath)
	if err != nil {
		return err
	}
	s.stageDir = proj.stageDir
	s.buildDir = proj.buildDir
	s.buildInput = proj.buildInput
	s.overlayPath = proj.overlayPath
	s.overlayReplacements = proj.overlayReplacements
	s.cleanup = proj.cleanup
	return nil
}

// stageFWPackage stores generated Go outside the source tree. The Go overlay
// makes files appear beside their .fw sources during package compilation.
func stageFWPackage(inputDir string, target gobuild.Context) (_ *stagedFWPackage, returnErr error) {
	return stageFWPackageWithPolicy(inputDir, target, nil)
}

func stageFWPackageWithPolicy(inputDir string, target gobuild.Context, check *loadedPolicy) (_ *stagedFWPackage, returnErr error) {
	return stageFWPackageWithOptions(inputDir, target, check, os.Stderr)
}

func stageFWPackageWithOptions(inputDir string, target gobuild.Context, check *loadedPolicy, warnOut io.Writer) (_ *stagedFWPackage, returnErr error) {
	pkg, err := discoverFWPackage(inputDir, target)
	if err != nil {
		return nil, err
	}
	if check != nil {
		if err := check.checkPackage(pkg); err != nil {
			return nil, err
		}
	}
	stageDir, err := os.MkdirTemp("", "ferrous-wheel-stage-*")
	if err != nil {
		return nil, fmt.Errorf("create stage directory: %w", err)
	}
	if realStage, err := filepath.EvalSymlinks(stageDir); err == nil {
		stageDir = realStage
	}
	staged := &stagedFWPackage{fwSourcePackage: pkg, stageDir: stageDir, buildDir: pkg.dir, buildInput: "."}
	staged.cleanup = func() {
		if err := os.RemoveAll(stageDir); err != nil {
			fmt.Fprintf(os.Stderr, "error: remove staging directory: %v\n", err)
		}
	}
	defer func() {
		if returnErr != nil {
			staged.cleanup()
		}
	}()
	replacements := make(map[string]string, len(pkg.files))
	backingDir := stageDir
	if pkg.modulePath == "" {
		staged.buildDir = stageDir
		backingDir = filepath.Join(stageDir, ".backing")
		if err := os.Mkdir(backingDir, 0o700); err != nil {
			return nil, fmt.Errorf("create generated source directory: %w", err)
		}
		if err := os.WriteFile(filepath.Join(stageDir, "go.mod"), []byte("module fwrun\n\ngo 1.25.0\n"), 0o644); err != nil {
			return nil, fmt.Errorf("write temporary go.mod: %w", err)
		}
		if err := overlayStandaloneAssets(pkg.dir, stageDir, replacements); err != nil {
			return nil, err
		}
	}
	virtual := func(file fwPackageFile) string {
		if pkg.modulePath == "" {
			return filepath.Join(stageDir, filepath.Base(file.path)+".go")
		}
		return file.path + ".go"
	}
	warnings, err := writeGeneratedGoWithWarnings(pkg.files, backingDir, virtual, replacements, warnOut)
	if err != nil {
		return nil, err
	}
	staged.warnings = append(staged.warnings, warnings...)
	if pkg.modulePath == "" {
		var combined strings.Builder
		for _, backing := range replacements {
			if strings.HasPrefix(backing, backingDir+string(filepath.Separator)) {
				if data, readErr := os.ReadFile(backing); readErr == nil {
					combined.Write(data)
					combined.WriteByte('\n')
				}
			}
		}
		extraMod, err := materializeEmbeddedRuntimePackages(stageDir, combined.String())
		if err != nil {
			return nil, err
		}
		if extraMod != "" {
			if err := os.WriteFile(filepath.Join(stageDir, "go.mod"), []byte("module fwrun\n\ngo 1.25.0\n"+extraMod), 0o644); err != nil {
				return nil, fmt.Errorf("write temporary go.mod: %w", err)
			}
		}
	}
	staged.overlayPath, err = writeGoOverlay(stageDir, replacements)
	if err != nil {
		return nil, err
	}
	return staged, nil
}

// stageLocalImports lets a single-file script import .fw packages of the Go
// module it is in. The script keeps its own build directory, as before. The
// imported packages reach the Go tool through an overlay that puts their
// generated Go beside the .fw sources, as directory mode does.
func (s *stagedFWPackage) stageLocalImports(target gobuild.Context, check *loadedPolicy) error {
	pkg, err := discoverFWImports(s.sourcePath, s.source, target)
	if err != nil || pkg == nil {
		return err
	}
	if check != nil {
		// The policy must hold for the imported packages too, or a script
		// could do through a local package what it may not do itself.
		if err := check.checkPackage(pkg); err != nil {
			return err
		}
	}
	if err := s.ensureBuildDir(); err != nil {
		return err
	}
	// The backing files are in a folder of their own: a .go file beside the
	// script's main.go would be compiled as part of the script.
	backingDir := filepath.Join(s.stageDir, ".backing")
	if err := os.Mkdir(backingDir, 0o700); err != nil {
		return fmt.Errorf("create generated source directory: %w", err)
	}
	replacements := make(map[string]string, len(pkg.files)+len(s.overlayReplacements))
	for k, v := range s.overlayReplacements {
		replacements[k] = v
	}
	virtual := func(file fwPackageFile) string { return file.path + ".go" }
	if err := writeGeneratedGo(pkg.files, backingDir, virtual, replacements); err != nil {
		return err
	}
	s.overlayReplacements = replacements
	s.overlayPath, err = writeGoOverlay(backingDir, replacements)
	if err != nil {
		return err
	}
	s.fwSourcePackage = pkg
	return nil
}

// dirHasNonTestGoFiles reports whether dir contains any non-test, non-hidden
// Go source files alongside .fw files.
func dirHasNonTestGoFiles(dir string) bool {
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			return true
		}
	}
	return false
}

// writeGeneratedGo transpiles each .fw file, writes the Go to backingDir and
// records in replacements where the Go tool must see it. Files of one
// directory are one Go package: the first file of a package that needs
// Result or Option defines it for the other files of that package.
func dirHasMultipleSourceFiles(dir string, fwCount int) bool {
	if fwCount > 1 {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_test.fw") {
			continue
		}
		if strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".fw") {
			count++
			if count > 1 {
				return true
			}
		}
	}
	return false
}

func writeGeneratedGo(files []fwPackageFile, backingDir string, virtual func(fwPackageFile) string, replacements map[string]string) error {
	_, err := writeGeneratedGoWithWarnings(files, backingDir, virtual, replacements, os.Stderr)
	return err
}

func writeGeneratedGoWithWarnings(files []fwPackageFile, backingDir string, virtual func(fwPackageFile) string, replacements map[string]string, warnOut io.Writer) ([]ferrouswheel.Warning, error) {
	type generics struct{ result, option bool }
	defined := make(map[string]generics)
	dirCounts := make(map[string]int, len(files))
	for _, file := range files {
		dirCounts[filepath.Dir(file.path)]++
	}
	multiFile := make(map[string]bool, len(dirCounts))
	for dir, count := range dirCounts {
		multiFile[dir] = len(files) > 1 || dirHasMultipleSourceFiles(dir, count)
	}
	var allWarnings []ferrouswheel.Warning
	for i, file := range files {
		target := virtual(file)
		if _, err := os.Lstat(target); err == nil {
			return nil, fmt.Errorf("%s: generated Go path already exists: %s", file.path, target)
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("inspect generated Go path %s: %w", target, err)
		}
		dir := filepath.Dir(file.path)
		have := defined[dir]
		goCode, warnings, err := transpileSourceWithOptions(file.path, file.source, ferrouswheel.TranspileOptions{
			OmitResultType:   have.result,
			OmitOptionType:   have.option,
			MultiFilePackage: multiFile[dir],
		})
		if err != nil {
			return nil, err
		}
		result, option, err := packageGenericTypes(goCode)
		if err != nil {
			return nil, fmt.Errorf("inspect generated Go for %s: %w", file.path, err)
		}
		defined[dir] = generics{result: have.result || result, option: have.option || option}
		goCode = namespaceFWHelpers(goCode, i)
		if warnOut != nil {
			printWarnings(warnOut, warnings)
		}
		allWarnings = append(allWarnings, warnings...)
		backing := filepath.Join(backingDir, fmt.Sprintf("source-%04d.go", i))
		if err := os.WriteFile(backing, []byte(goCode), 0o644); err != nil {
			return nil, fmt.Errorf("write generated Go for %s: %w", file.path, err)
		}
		replacements[target] = backing
	}
	return allWarnings, nil
}

// writeGoOverlay writes the overlay file for `go build -overlay` and returns
// its path.
func writeGoOverlay(dir string, replacements map[string]string) (string, error) {
	data, err := json.Marshal(struct {
		Replace map[string]string `json:"Replace"`
	}{Replace: replacements})
	if err != nil {
		return "", fmt.Errorf("encode Go overlay: %w", err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("write Go overlay: %w", err)
	}
	return path, nil
}

func packageGenericTypes(goCode string) (result, option bool, err error) {
	file, err := parser.ParseFile(token.NewFileSet(), "generated.go", goCode, parser.SkipObjectResolution)
	if err != nil {
		return false, false, err
	}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range group.Specs {
			typ, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			switch typ.Name.Name {
			case "Result":
				result = true
			case "Option":
				option = true
			}
		}
	}
	return result, option, nil
}

func namespaceFWHelpers(goCode string, fileIndex int) string {
	source := []byte(goCode)
	fset := token.NewFileSet()
	file := fset.AddFile("generated.go", -1, len(source))
	var scan scanner.Scanner
	scan.Init(file, source, nil, 0)
	prefix := fmt.Sprintf("_fwFile%04d", fileIndex)
	var result strings.Builder
	last := 0
	for {
		pos, kind, name := scan.Scan()
		if kind == token.EOF {
			break
		}
		if kind != token.IDENT || !strings.HasPrefix(name, "_fw") {
			continue
		}
		start := file.Offset(pos)
		result.Write(source[last:start])
		result.WriteString(prefix)
		result.WriteString(name[len("_fw"):])
		last = start + len(name)
	}
	result.Write(source[last:])
	return result.String()
}

func overlayStandaloneAssets(sourceDir, stageDir string, replacements map[string]string) error {
	count := 0
	return filepath.WalkDir(sourceDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == sourceDir {
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			if strings.HasPrefix(name, ".") || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || strings.HasSuffix(name, ".fw") {
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		count++
		if count > maxSourcePackageFiles {
			return fmt.Errorf("standalone package exceeds %d adjacent files", maxSourcePackageFiles)
		}
		rel, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}
		replacements[filepath.Join(stageDir, rel)] = path
		return nil
	})
}

func sourceManifest(sourceHashes map[string]string) ([]packageSourceFile, string) {
	paths := make([]string, 0, len(sourceHashes))
	for path := range sourceHashes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	files := make([]packageSourceFile, 0, len(paths))
	hash := sha256.New()
	for _, path := range paths {
		digest := sourceHashes[path]
		files = append(files, packageSourceFile{Path: path, SHA256: digest})
		hash.Write([]byte(path))
		hash.Write([]byte{0})
		hash.Write([]byte(digest))
	}
	return files, hex.EncodeToString(hash.Sum(nil))
}
