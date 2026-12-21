package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ferrouswheel "m31labs.dev/ferrous-wheel"
)

func writeFWFile(t *testing.T, dir, name, source string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatalf("write fw file: %v", err)
	}
	return path
}

func captureOutput(t *testing.T, fn func() error) (string, string, error) {
	t.Helper()

	oldStdout := os.Stdout
	oldStderr := os.Stderr

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}

	os.Stdout = stdoutW
	os.Stderr = stderrW

	runErr := fn()

	if err := stdoutW.Close(); err != nil {
		t.Fatalf("close stdout writer: %v", err)
	}
	if err := stderrW.Close(); err != nil {
		t.Fatalf("close stderr writer: %v", err)
	}

	os.Stdout = oldStdout
	os.Stderr = oldStderr

	stdout, err := io.ReadAll(stdoutR)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	stderr, err := io.ReadAll(stderrR)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}

	return string(stdout), string(stderr), runErr
}

func TestTranspileFileAddsGeneratedHeader(t *testing.T) {
	fw := writeFWFile(t, t.TempDir(), "hello.fw", `package main

func main() {
	let x = 1
	_ = x
}
`)

	got, warnings, err := transpileFile(fw)
	if err != nil {
		t.Fatalf("transpileFile: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings, got %+v", warnings)
	}
	if !strings.HasPrefix(got, generatedHeader) {
		t.Fatalf("expected generated header, got:\n%s", got)
	}
	if !strings.Contains(got, "x := 1") {
		t.Fatalf("expected transpiled let declaration, got:\n%s", got)
	}
}

func TestWriteTempProjectCreatesGoModuleAndMain(t *testing.T) {
	// Pass an empty sourcePath so writeTempProject falls into the legacy
	// /tmp branch (with a fresh fwrun go.mod). The new project-inheritance
	// branch is exercised by TestWriteTempProjectInheritsParentGoMod.
	tmpDir, cleanup, err := writeTempProject(generatedHeader+"package main\n\nfunc main() {}\n", "")
	if err != nil {
		t.Fatalf("writeTempProject: %v", err)
	}
	defer cleanup()

	goMod, err := os.ReadFile(filepath.Join(tmpDir, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	mainGo, err := os.ReadFile(filepath.Join(tmpDir, "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}

	if !strings.Contains(string(goMod), "module fwrun") {
		t.Fatalf("expected temp module, got:\n%s", goMod)
	}
	if !strings.Contains(string(mainGo), "func main() {}") {
		t.Fatalf("expected main.go contents, got:\n%s", mainGo)
	}
}

// TestWriteTempProjectInheritsParentGoMod verifies that when the .fw source
// lives inside a Go module, staging stays out-of-tree under os.TempDir() and
// uses a Go build -overlay virtual package so NO .ferrous-wheel-build directory
// is created inside the module while still inheriting the parent's go.mod.
func TestWriteTempProjectInheritsParentGoMod(t *testing.T) {
	parent := t.TempDir()
	if realParent, err := filepath.EvalSymlinks(parent); err == nil {
		parent = realParent
	}
	if err := os.WriteFile(filepath.Join(parent, "go.mod"), []byte("module example.com/host\n\ngo 1.24.0\n"), 0644); err != nil {
		t.Fatalf("seed parent go.mod: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(parent, "helper"), 0755); err != nil {
		t.Fatalf("mkdir helper: %v", err)
	}
	if err := os.WriteFile(filepath.Join(parent, "helper", "helper.go"), []byte("package helper\nfunc Msg() string { return \"inherited\" }\n"), 0644); err != nil {
		t.Fatalf("seed helper.go: %v", err)
	}
	scriptDir := filepath.Join(parent, "scripts")
	if err := os.MkdirAll(scriptDir, 0755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	scriptPath := filepath.Join(scriptDir, "demo.fw")
	if err := os.WriteFile(scriptPath, []byte("package main\n"), 0644); err != nil {
		t.Fatalf("seed script: %v", err)
	}

	proj, err := stageTempProject(generatedHeader+"package main\n\nimport \"example.com/host/helper\"\n\nfunc main() { _ = helper.Msg() }\n", scriptPath)
	if err != nil {
		t.Fatalf("stageTempProject: %v", err)
	}
	defer proj.cleanup()

	if _, err := os.Stat(filepath.Join(parent, ".ferrous-wheel-build")); !os.IsNotExist(err) {
		t.Fatalf("expected NO .ferrous-wheel-build inside module root %s, stat=%v", parent, err)
	}
	if strings.HasPrefix(proj.stageDir, parent+string(filepath.Separator)) {
		t.Fatalf("expected out-of-tree stageDir outside %s, got: %s", parent, proj.stageDir)
	}
	if proj.buildDir != parent || proj.buildInput != "./.ferrous-wheel-stage" || proj.overlayPath == "" {
		t.Fatalf("unexpected stagedTempProject: %+v", proj)
	}
	if _, err := os.Stat(filepath.Join(proj.stageDir, "go.mod")); !os.IsNotExist(err) {
		t.Fatalf("expected NO go.mod in out-of-tree staging dir, stat=%v", err)
	}
	mainGo, err := os.ReadFile(filepath.Join(proj.stageDir, "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !strings.Contains(string(mainGo), "helper.Msg()") {
		t.Fatalf("expected main.go contents, got:\n%s", mainGo)
	}
	// Verify go build actually succeeds with the overlay while inheriting parent go.mod.
	binPath := filepath.Join(t.TempDir(), "outbin")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-overlay="+proj.overlayPath, "-o", binPath, proj.buildInput)
	cmd.Dir = proj.buildDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build with out-of-tree overlay failed: %v\n%s", err, string(out))
	}
}

func TestRunExecutesTranspiledProgram(t *testing.T) {
	fw := writeFWFile(t, t.TempDir(), "hello.fw", `package main

import "fmt"

func main() {
	fmt.Println("hello from run")
}
`)

	stdout, stderr, err := captureOutput(t, func() error { return run(fw) })
	if err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr)
	}
	if strings.TrimSpace(stdout) != "hello from run" {
		t.Fatalf("expected program output, got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestBuildCreatesRunnableBinary(t *testing.T) {
	tmpDir := t.TempDir()
	fw := writeFWFile(t, tmpDir, "hello.fw", `package main

import "fmt"

func main() {
	fmt.Println("hello from build")
}
`)
	outputPath := filepath.Join(tmpDir, "hello-bin")

	_, stderr, err := captureOutput(t, func() error { return build(fw, outputPath) })
	if err != nil {
		t.Fatalf("build: %v\nstderr:\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "hello.fw -> hello-bin") {
		t.Fatalf("expected build status line, got stderr=%q", stderr)
	}

	cmd := exec.Command(outputPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run built binary: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "hello from build" {
		t.Fatalf("expected built binary output, got %q", out)
	}
}

func TestBuildCreatesMissingOutputDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	fw := writeFWFile(t, tmpDir, "hello.fw", `package main

import "fmt"

func main() {
	fmt.Println("hello from nested build")
}
`)
	outputPath := filepath.Join(tmpDir, "nested", "bin", "hello-bin")

	_, stderr, err := captureOutput(t, func() error { return build(fw, outputPath) })
	if err != nil {
		t.Fatalf("build: %v\nstderr:\n%s", err, stderr)
	}

	cmd := exec.Command(outputPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run built binary: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "hello from nested build" {
		t.Fatalf("expected built binary output, got %q", out)
	}
}

func TestEmitPrintsGeneratedGo(t *testing.T) {
	fw := writeFWFile(t, t.TempDir(), "hello.fw", `package main

func main() {
	let x = 42
	_ = x
}
`)

	stdout, stderr, err := captureOutput(t, func() error { return emit(fw) })
	if err != nil {
		t.Fatalf("emit: %v\nstderr:\n%s", err, stderr)
	}
	if !strings.HasPrefix(stdout, generatedHeader) {
		t.Fatalf("expected generated header, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "x := 42") {
		t.Fatalf("expected transpiled code, got:\n%s", stdout)
	}
}

func TestEmitPrintsWarningsToStderr(t *testing.T) {
	fw := writeFWFile(t, t.TempDir(), "warn.fw", `package main

func main() {
	fallback := fn(v) v ?? "fallback"
	_ = fallback
}
`)

	stdout, stderr, err := captureOutput(t, func() error { return emit(fw) })
	if err != nil {
		t.Fatalf("emit: %v\nstderr:\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "warning: line 4:") {
		t.Fatalf("expected warning location on stderr, got %q", stderr)
	}
	if !strings.Contains(stderr, "using reflection fallback") {
		t.Fatalf("expected warning message on stderr, got %q", stderr)
	}
	if !strings.Contains(stdout, "// fw:warn:") {
		t.Fatalf("expected inline warning comment in output, got:\n%s", stdout)
	}
}

func TestPrintWarningsFormatsLineAndColumn(t *testing.T) {
	var buf bytes.Buffer
	printWarnings(&buf, []ferrouswheel.Warning{{
		Line:    12,
		Col:     7,
		Message: "type of 'user' unresolved for ?. - using reflection fallback",
	}})
	if got := buf.String(); got != "warning: line 12:7: type of 'user' unresolved for ?. - using reflection fallback\n" {
		t.Fatalf("unexpected warning output %q", got)
	}
}

func TestCLIFmtToStdout(t *testing.T) {
	tmpDir := t.TempDir()
	fwFile := filepath.Join(tmpDir, "test.fw")
	os.WriteFile(fwFile, []byte("package main\n\nfunc main() {\n\tlet   x   =   1\n}\n"), 0644)

	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "fmt", fwFile}, &stderr)
	if code != 0 {
		t.Errorf("expected exit 0, got %d: %s", code, stderr.String())
	}
}

func TestCLIFmtCheck(t *testing.T) {
	tmpDir := t.TempDir()
	fwFile := filepath.Join(tmpDir, "test.fw")
	os.WriteFile(fwFile, []byte("package main\n\nfunc main() {\n\tlet   x   =   1\n}\n"), 0644)

	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "fmt", "--check", fwFile}, &stderr)
	if code != 1 {
		t.Errorf("expected exit 1 for unformatted file, got %d", code)
	}
}

func TestCLIFmtCheckAlreadyFormatted(t *testing.T) {
	tmpDir := t.TempDir()
	fwFile := filepath.Join(tmpDir, "test.fw")
	os.WriteFile(fwFile, []byte("package main\n\nfunc main() {\n\tlet x = 1\n}\n"), 0644)

	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "fmt", "--check", fwFile}, &stderr)
	if code != 0 {
		t.Errorf("expected exit 0 for already formatted file, got %d", code)
	}
}

func TestCLIFmtWriteInPlace(t *testing.T) {
	tmpDir := t.TempDir()
	fwFile := filepath.Join(tmpDir, "test.fw")
	os.WriteFile(fwFile, []byte("package main\n\nfunc main() {\n\tlet   x   =   1\n}\n"), 0644)

	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "fmt", "-w", fwFile}, &stderr)
	if code != 0 {
		t.Errorf("expected exit 0, got %d: %s", code, stderr.String())
	}

	result, _ := os.ReadFile(fwFile)
	if !strings.Contains(string(result), "let x = 1") {
		t.Errorf("expected formatted content written to file, got: %s", result)
	}
}

func TestCLILint(t *testing.T) {
	tmpDir := t.TempDir()
	fwFile := filepath.Join(tmpDir, "test.fw")
	os.WriteFile(fwFile, []byte("package main\n\nfunc main() {\n\tlet x = 1\n}\n"), 0644)

	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "lint", fwFile}, &stderr)
	// Should have warnings (unused-let) but exit 0 (warnings don't block)
	if code != 0 {
		t.Errorf("expected exit 0 for warnings only, got %d", code)
	}
	if !strings.Contains(stderr.String(), "unused-let") {
		t.Error("expected unused-let warning in output")
	}
}

func TestCLILintError(t *testing.T) {
	tmpDir := t.TempDir()
	fwFile := filepath.Join(tmpDir, "test.fw")
	os.WriteFile(fwFile, []byte("package main\n\nfunc main() {\n\tlet x = if true { 1 }\n\t_ = x\n}\n"), 0644)

	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "lint", fwFile}, &stderr)
	// Should exit 1 because missing-else-if-expr is a LintError
	if code != 1 {
		t.Errorf("expected exit 1 for lint errors, got %d", code)
	}
	if !strings.Contains(stderr.String(), "missing-else-if-expr") {
		t.Error("expected missing-else-if-expr error in output")
	}
}

func TestCLILintNoArgs(t *testing.T) {
	var stderr bytes.Buffer
	code := runCLI([]string{"ferrous-wheel", "lint"}, &stderr)
	if code != 1 {
		t.Errorf("expected exit 1, got %d", code)
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Error("expected usage message")
	}
}

func TestRunCLIErrors(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{
			name:       "missing command",
			args:       []string{"ferrous-wheel"},
			wantCode:   1,
			wantStderr: "Usage: ferrous-wheel <command> [args]",
		},
		{
			name:       "unknown command",
			args:       []string{"ferrous-wheel", "nope"},
			wantCode:   1,
			wantStderr: "Unknown command: nope",
		},
		{
			name:       "missing run file",
			args:       []string{"ferrous-wheel", "run"},
			wantCode:   1,
			wantStderr: "Usage: ferrous-wheel run [--cwd DIR] [--policy FILE] [--watch] <file.fw|dir> [--] [args...]",
		},
		{
			name:       "unknown run flag",
			args:       []string{"ferrous-wheel", "run", "--unknown", "main.fw"},
			wantCode:   1,
			wantStderr: "unknown run flag: --unknown",
		},
		{
			name:       "missing build file",
			args:       []string{"ferrous-wheel", "build"},
			wantCode:   1,
			wantStderr: "Usage: ferrous-wheel build [--policy FILE] <file.fw|dir> [-o output]",
		},
		{
			name:       "missing build output path",
			args:       []string{"ferrous-wheel", "build", "main.fw", "-o"},
			wantCode:   1,
			wantStderr: "missing output path after -o",
		},
		{
			name:       "duplicate build output flag",
			args:       []string{"ferrous-wheel", "build", "main.fw", "-o", "one", "-o", "two"},
			wantCode:   1,
			wantStderr: "duplicate -o flag",
		},
		{
			name:       "unexpected build arg",
			args:       []string{"ferrous-wheel", "build", "main.fw", "extra"},
			wantCode:   1,
			wantStderr: "unexpected build argument: extra",
		},
		{
			name:       "missing emit file",
			args:       []string{"ferrous-wheel", "emit"},
			wantCode:   1,
			wantStderr: "Usage: ferrous-wheel emit <file.fw>",
		},
		{
			name:       "extra emit arg",
			args:       []string{"ferrous-wheel", "emit", "main.fw", "extra"},
			wantCode:   1,
			wantStderr: "Usage: ferrous-wheel emit <file.fw>",
		},
		{
			name:       "runtime error",
			args:       []string{"ferrous-wheel", "emit", "/does/not/exist.fw"},
			wantCode:   1,
			wantStderr: "error:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			gotCode := runCLI(tt.args, &stderr)
			if gotCode != tt.wantCode {
				t.Fatalf("expected exit code %d, got %d", tt.wantCode, gotCode)
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Fatalf("expected stderr to contain %q, got %q", tt.wantStderr, stderr.String())
			}
		})
	}
}

func TestBuildArgsOutputFlagOrder(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantPath   string
		wantOutput string
		wantPolicy string
		wantError  string
	}{
		{name: "output before source", args: []string{"-o", "tool", "main.fw"}, wantPath: "main.fw", wantOutput: "tool"},
		{name: "output after source", args: []string{"main.fw", "-o", "tool"}, wantPath: "main.fw", wantOutput: "tool"},
		{name: "policy and output before source", args: []string{"--policy", "rules.json", "-o", "tool", "main.fw"}, wantPath: "main.fw", wantOutput: "tool", wantPolicy: "rules.json"},
		{name: "output then policy before source", args: []string{"-o", "tool", "--policy=rules.json", "main.fw"}, wantPath: "main.fw", wantOutput: "tool", wantPolicy: "rules.json"},
		{name: "missing source", args: []string{"-o", "tool"}, wantError: "Usage: ferrous-wheel build"},
		{name: "missing output", args: []string{"-o"}, wantError: "missing output path after -o"},
		{name: "duplicate output", args: []string{"-o", "one", "main.fw", "-o", "two"}, wantError: "duplicate -o flag"},
		{name: "extra source", args: []string{"-o", "tool", "main.fw", "other.fw"}, wantError: "unexpected build argument: other.fw"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, output, policyPath, err := buildArgs(tt.args)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("buildArgs(%q) error = %v, want %q", tt.args, err, tt.wantError)
				}
				return
			}
			if err != nil || path != tt.wantPath || output != tt.wantOutput || policyPath != tt.wantPolicy {
				t.Fatalf("buildArgs(%q) = (%q, %q, %q, %v), want (%q, %q, %q, nil)",
					tt.args, path, output, policyPath, err, tt.wantPath, tt.wantOutput, tt.wantPolicy)
			}
		})
	}
}

func TestDirectScriptExecutionAndShebangBuild(t *testing.T) {
	dir := t.TempDir()
	fw := writeFWFile(t, dir, "script.fw", `#!/usr/bin/env ferrous-wheel
fn greet(name: string = "world") -> string => f"hello {name}"
let target = len(os.Args) > 1 ? os.Args[1] : "script"
fmt.Println(greet(target))
`)

	stdout, stderr, runErr := func() (string, string, error) {
		var sErr bytes.Buffer
		var exitCode int
		out, _, _ := captureOutput(t, func() error {
			exitCode = runCLI([]string{"ferrous-wheel", fw, "ferris"}, &sErr)
			return nil
		})
		if exitCode != 0 {
			return out, sErr.String(), os.ErrInvalid
		}
		return out, sErr.String(), nil
	}()
	if runErr != nil {
		t.Fatalf("direct script runCLI failed: stderr=%q stdout=%q", stderr, stdout)
	}
	if strings.TrimSpace(stdout) != "hello ferris" {
		t.Fatalf("script output = %q, want %q", stdout, "hello ferris")
	}
}

func TestVerifyAndEmitGSXCLI(t *testing.T) {
	dir := t.TempDir()
	validFW := writeFWFile(t, dir, "valid.fw", `package main

theorem comm(x: int, y: int) proves x + y == y + x by algebra
`)
	runtimeFW := writeFWFile(t, dir, "runtime.fw", `package main

fn parity(x: int) -> (res int)
	requires x >= 0
	ensures res%2 == 0
{
	if x%2 == 0 {
		return x
	}
	return x + 1
}
`)
	brokenFW := writeFWFile(t, dir, "broken.fw", `package main

theorem broken(x: int) requires x >= 0 proves x > 5 by auto
`)
	compFW := writeFWFile(t, dir, "comp.fw", `package main

island Badge(label: string) => gsx`+"`<span>{label}</span>`"+`
`)

	// 1. verify valid
	var outBuf, errBuf bytes.Buffer
	code := runVerifyCLI([]string{validFW}, &outBuf, &errBuf)
	if code != 0 || !strings.Contains(outBuf.String(), "proved") {
		t.Fatalf("verify valid failed: code=%d out=%q err=%q", code, outBuf.String(), errBuf.String())
	}

	// 2. verify --strict on runtime-guarded ensures -> exit 1
	outBuf.Reset()
	errBuf.Reset()
	code = runVerifyCLI([]string{"--strict", runtimeFW}, &outBuf, &errBuf)
	if code != 1 {
		t.Fatalf("verify --strict on runtime ensures should exit 1, got %d (out=%q)", code, outBuf.String())
	}

	// 3. verify broken -> exit 1 with disproved + counterexample
	outBuf.Reset()
	errBuf.Reset()
	code = runVerifyCLI([]string{brokenFW}, &outBuf, &errBuf)
	if code != 1 || !strings.Contains(outBuf.String(), "disproved") || !strings.Contains(outBuf.String(), "counterexample") {
		t.Fatalf("verify broken unexpected result: code=%d out=%q err=%q", code, outBuf.String(), errBuf.String())
	}

	// 4. emit --gsx -> stdout native .gsx
	outBuf.Reset()
	errBuf.Reset()
	code = runEmitCLI([]string{"--gsx", compFW}, &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("emit --gsx failed: code=%d err=%q", code, errBuf.String())
	}
	gsx := outBuf.String()
	if !strings.Contains(gsx, "type BadgeProps struct") || !strings.Contains(gsx, "//gosx:island") || !strings.Contains(gsx, "component Badge(props: BadgeProps)") {
		t.Fatalf("emit --gsx missing expected output:\n%s", gsx)
	}
}

func TestCLIHelpFlags(t *testing.T) {
	cases := [][]string{
		{"ferrous-wheel", "--help"},
		{"ferrous-wheel", "-h"},
		{"ferrous-wheel", "help"},
		{"ferrous-wheel", "help", "run"},
		{"ferrous-wheel", "help", "test"},
		{"ferrous-wheel", "run", "-h"},
		{"ferrous-wheel", "run", "--help"},
		{"ferrous-wheel", "eval", "--help"},
		{"ferrous-wheel", "-e", "-h"},
		{"ferrous-wheel", "test", "-h"},
		{"ferrous-wheel", "test", "--help"},
		{"ferrous-wheel", "build", "--help"},
		{"ferrous-wheel", "package", "-h"},
		{"ferrous-wheel", "emit", "--help"},
		{"ferrous-wheel", "verify", "-h"},
		{"ferrous-wheel", "fmt", "--help"},
		{"ferrous-wheel", "lint", "-h"},
		{"ferrous-wheel", "cache", "--help"},
		{"ferrous-wheel", "lsp", "-h"},
	}
	for _, argv := range cases {
		var stderr bytes.Buffer
		var code int
		stdout, _, err := captureOutput(t, func() error {
			code = runCLI(argv, &stderr)
			return nil
		})
		if err != nil {
			t.Fatalf("captureOutput(%v): %v", argv, err)
		}
		if code != 0 {
			t.Fatalf("%v exited %d, want 0 (stderr=%q)", argv, code, stderr.String())
		}
		if !strings.Contains(stdout, "Usage:") {
			t.Fatalf("%v stdout missing Usage:, got:\n%s", argv, stdout)
		}
		if stderr.Len() != 0 {
			t.Fatalf("%v wrote unexpected stderr: %q", argv, stderr.String())
		}
	}

	var stderr bytes.Buffer
	if code := runCLI([]string{"ferrous-wheel", "help", "nonexistent"}, &stderr); code != 1 {
		t.Fatalf("help nonexistent exited %d, want 1", code)
	}
}

func TestRunForwardsScriptArgsWithoutDoubleDash(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/cleanrepo\n\ngo 1.24.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	scripts := filepath.Join(root, "scripts")
	if err := os.MkdirAll(scripts, 0755); err != nil {
		t.Fatal(err)
	}
	deployFW := writeFWFile(t, scripts, "deploy.fw", fmt.Sprintf(`package main
import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)
fn main() {
	if _, err := os.Stat(filepath.Join(%q, ".ferrous-wheel-build")); !os.IsNotExist(err) {
		fmt.Println("DIRTY_BUILD_STAGE")
		os.Exit(2)
	}
	fmt.Println("args=" + strings.Join(os.Args[1:], "|"))
}
`, root))

	var stderr bytes.Buffer
	var code int
	stdout, _, err := captureOutput(t, func() error {
		code = runCLI([]string{"ferrous-wheel", "run", deployFW, "rollback", "--dry-run", "-h"}, &stderr)
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutput: %v", err)
	}
	if code != 0 {
		t.Fatalf("run without -- failed: code=%d stdout=%q stderr=%q", code, stdout, stderr.String())
	}
	if strings.TrimSpace(stdout) != "args=rollback|--dry-run|-h" {
		t.Fatalf("unexpected forwarded args output: %q", stdout)
	}
	if _, err := os.Stat(filepath.Join(root, ".ferrous-wheel-build")); !os.IsNotExist(err) {
		t.Fatalf("expected NO .ferrous-wheel-build after run, stat=%v", err)
	}
}

func TestParseTestArgsFlagOrder(t *testing.T) {
	cases := []struct {
		args      []string
		wantDir   string
		wantFlags []string
		wantHelp  bool
	}{
		{args: []string{"-v", "scripts"}, wantDir: "scripts", wantFlags: []string{"-v"}},
		{args: []string{"-race", "-run", "TestDeploy", "scripts"}, wantDir: "scripts", wantFlags: []string{"-race", "-run", "TestDeploy"}},
		{args: []string{"scripts", "-v"}, wantDir: "scripts", wantFlags: []string{"-v"}},
		{args: []string{"scripts", "--", "-v", "-h"}, wantDir: "scripts", wantFlags: []string{"-v", "-h"}},
		{args: []string{"-h"}, wantHelp: true},
	}
	for _, tc := range cases {
		dir, flags, help := parseTestArgs(tc.args)
		if help != tc.wantHelp || dir != tc.wantDir || strings.Join(flags, " ") != strings.Join(tc.wantFlags, " ") {
			t.Fatalf("parseTestArgs(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.args, dir, flags, help, tc.wantDir, tc.wantFlags, tc.wantHelp)
		}
	}

	// End-to-end `ferrous-wheel test -v scripts` with zero in-repo staging artifacts
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/testorder\n\ngo 1.24.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	scripts := filepath.Join(root, "scripts")
	if err := os.MkdirAll(scripts, 0755); err != nil {
		t.Fatal(err)
	}
	writeFWFile(t, scripts, "deploy.fw", `package main
fn Add(a: int, b: int) -> int => a + b
`)
	writeFWFile(t, scripts, "deploy_test.fw", fmt.Sprintf(`package main
import (
	"path/filepath"
	"testing"
)
fn TestAddAndCleanRoot(t *testing.T) {
	if got := Add(2, 3); got != 5 {
		t.Fatalf("got %%d, want 5", got)
	}
	matches, _ := filepath.Glob(filepath.Join(%q, ".ferrous-wheel-*"))
	if len(matches) != 0 {
		t.Fatalf("repo root polluted by staging dirs: %%v", matches)
	}
}
`, root))

	var stderr bytes.Buffer
	if code := runCLI([]string{"ferrous-wheel", "test", "-v", scripts}, &stderr); code != 0 {
		t.Fatalf("test -v scripts failed with exit %d: %s", code, stderr.String())
	}
	if matches, _ := filepath.Glob(filepath.Join(root, ".ferrous-wheel-*")); len(matches) != 0 {
		t.Fatalf("repo root had leftover staging dirs: %v", matches)
	}
}

func TestVerifyJSONExportAndMultiTargetEmitCLI(t *testing.T) {
	dir := t.TempDir()
	fwFile := writeFWFile(t, dir, "all.fw", `package main

theorem comm(a: int, b: int) proves a + b == b + a by algebra

fn main() {
	let sh = selena`+"`material M { param s : float = 1.0\nsurface(g) -> color { return vec4(s, s, s, 1.0) } }`"+`
	let k = elio`+"`@group(0) @binding(0) storage read_write dst: []f32;\n@workgroup(16) kernel k(gid: global_invocation_id) { let i = gid.x; dst[i] = 1.0; }`"+`
	_, _ = sh, k
}
`)

	// 1. verify --json --export-lean --export-smt on directory
	leanDir := filepath.Join(dir, "lean")
	smtDir := filepath.Join(dir, "smt")
	var outBuf, errBuf bytes.Buffer
	code := runVerifyCLI([]string{"--strict", "--json", "--export-lean", leanDir, "--export-smt", smtDir, dir}, &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("verify --strict --json failed: code=%d err=%s out=%s", code, errBuf.String(), outBuf.String())
	}
	if !strings.Contains(outBuf.String(), `"status": "proved"`) || !strings.Contains(outBuf.String(), `"name": "comm"`) {
		t.Fatalf("unexpected verify json:\n%s", outBuf.String())
	}
	if _, err := os.Stat(filepath.Join(leanDir, "comm.lean")); err != nil {
		t.Fatalf("expected exported Lean file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(smtDir, "comm.smt2")); err != nil {
		t.Fatalf("expected exported SMT-LIB2 file: %v", err)
	}

	// 2. emit --selena=wgsl
	outBuf.Reset()
	errBuf.Reset()
	if code := runEmitCLI([]string{"--selena=wgsl", fwFile}, &outBuf, &errBuf); code != 0 || !strings.Contains(outBuf.String(), "@fragment") {
		t.Fatalf("emit --selena=wgsl failed: code=%d err=%s out=%s", code, errBuf.String(), outBuf.String())
	}

	// 3. emit --elio=glsl
	outBuf.Reset()
	errBuf.Reset()
	if code := runEmitCLI([]string{"--elio=glsl", fwFile}, &outBuf, &errBuf); code != 0 || !strings.Contains(outBuf.String(), "uint i = gid.x") {
		t.Fatalf("emit --elio=glsl failed: code=%d err=%s out=%s", code, errBuf.String(), outBuf.String())
	}
}

func TestVerifyRattleFlagsTCBBV64AndFullExportCLI(t *testing.T) {
	dir := t.TempDir()
	fwFile := writeFWFile(t, dir, "rattle.fw", `package main

theorem t_ok(x: int) requires x > 0 proves x >= 1 by bounds
fn dbl(x: int) -> int => x + x
theorem t_bounded(x: int) requires x >= 0 proves dbl(x) >= 0 by decide

fn addPos(x: int8, y: int8) -> int8 requires x > 0 requires y > 0 ensures result > x {
	return x + y
}

struct Account {
	balance: uint16 where balance >= 0
	limit: uint16
	invariant balance <= limit
}
`)

	// --strict must fail on ProofBounded (decide on non-bool)
	var outBuf, errBuf bytes.Buffer
	if code := runVerifyCLI([]string{"--strict", fwFile}, &outBuf, &errBuf); code == 0 {
		t.Fatalf("expected verify --strict to fail on ProofBounded, got exit 0:\n%s", outBuf.String())
	}

	// --tcb prints TCB Report headings
	outBuf.Reset()
	errBuf.Reset()
	if code := runVerifyCLI([]string{"--tcb", fwFile}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("verify --tcb failed: code=%d err=%s out=%s", code, errBuf.String(), outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "TCB Report") || !strings.Contains(outBuf.String(), "bounded: 1") {
		t.Fatalf("unexpected --tcb output:\n%s", outBuf.String())
	}

	// --json includes tcb object and --bv64 emits overflow items + QF_BV exports
	leanDir := filepath.Join(dir, "lean")
	smtDir := filepath.Join(dir, "smt")
	outBuf.Reset()
	errBuf.Reset()
	if code := runVerifyCLI([]string{"--json", "--bv64", "--export-lean", leanDir, "--export-smt", smtDir, fwFile}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("verify --json --bv64 failed: code=%d err=%s out=%s", code, errBuf.String(), outBuf.String())
	}
	if !strings.Contains(outBuf.String(), `"tcb"`) || !strings.Contains(outBuf.String(), `"overflowMode": "bv64"`) {
		t.Fatalf("expected tcb and bv64 in json:\n%s", outBuf.String())
	}
	for _, f := range []string{"t_ok.lean", "fn_addPos.lean", "struct_Account.lean"} {
		if _, err := os.Stat(filepath.Join(leanDir, f)); err != nil {
			t.Fatalf("missing exported lean artifact %s: %v", f, err)
		}
	}
	smtBytes, err := os.ReadFile(filepath.Join(smtDir, "fn_addPos.smt2"))
	if err != nil || !strings.Contains(string(smtBytes), "(_ BitVec 8)") {
		t.Fatalf("expected QF_BV BitVec 8 in fn_addPos.smt2, err=%v content=%s", err, string(smtBytes))
	}
}

func TestEmitGoFlagAndVerifyHelpCLI(t *testing.T) {
	dir := t.TempDir()
	fwFile := writeFWFile(t, dir, "script.fw", `flags! {
	dryRun: bool = false, "preview"
}
fmt.Println(dryRun)
`)

	var outBuf, errBuf bytes.Buffer
	if code := runEmitCLI([]string{"--go", fwFile}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("emit --go failed: code=%d err=%s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "package main") || !strings.Contains(outBuf.String(), `"dry-run"`) {
		t.Fatalf("unexpected emit --go output:\n%s", outBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := runEmitCLI([]string{"--go", "--gsx", fwFile}, &outBuf, &errBuf); code == 0 {
		t.Fatalf("expected emit --go --gsx mutual exclusion failure")
	}

	help, ok := helpForCommand("verify")
	if !ok || !strings.Contains(help, "--tcb") || !strings.Contains(help, "--bv64") || !strings.Contains(help, "--overflow=MODE") {
		t.Fatalf("verify help missing flags:\n%s", help)
	}
}

func TestVersionOverrideAndEvalFlagsAndLintFixAndInit(t *testing.T) {
	origVer := version
	version = "v9.9.9-test"
	defer func() { version = origVer }()
	if got := versionLine(); !strings.Contains(got, "v9.9.9-test") {
		t.Fatalf("expected stamped version in versionLine, got %q", got)
	}

	// -e shorthand honors --cwd and --policy
	code, cwd, pol, args, err := evalArgs("-e", []string{"--cwd", "/tmp", "--policy", "p.json", `fmt.Println("ok")`, "a1"})
	if err != nil || cwd != "/tmp" || pol != "p.json" || code != `fmt.Println("ok")` || len(args) != 1 || args[0] != "a1" {
		t.Fatalf("unexpected evalArgs(-e): code=%q cwd=%q pol=%q args=%v err=%v", code, cwd, pol, args, err)
	}

	// lint --fix removes unused mut in place
	lintDir := t.TempDir()
	fixFile := writeFWFile(t, lintDir, "fixme.fw", "package main\n\nfunc f() int {\n\tlet mut x = 1\n\treturn x\n}\n")
	var errBuf bytes.Buffer
	if rc := runLint([]string{"--fix", fixFile}, &errBuf); rc != 0 {
		t.Fatalf("lint --fix exited %d: %s", rc, errBuf.String())
	}
	gotSrc, readErr := os.ReadFile(fixFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(gotSrc), "let mut x = 1") || !strings.Contains(string(gotSrc), "let x = 1") {
		t.Fatalf("expected lint --fix to remove mut, got:\n%s", gotSrc)
	}

	// init creates starter files and refuses to overwrite
	initDir := filepath.Join(t.TempDir(), "starter")
	var outBuf bytes.Buffer
	errBuf.Reset()
	if rc := runInitCLI([]string{initDir}, &outBuf, &errBuf); rc != 0 {
		t.Fatalf("init exited %d: %s", rc, errBuf.String())
	}
	for _, name := range []string{"main.fw", "main_test.fw", "policy.json"} {
		if _, err := os.Stat(filepath.Join(initDir, name)); err != nil {
			t.Fatalf("expected %s created: %v", name, err)
		}
	}
	outBuf.Reset()
	errBuf.Reset()
	if rc := runInitCLI([]string{initDir}, &outBuf, &errBuf); rc == 0 {
		t.Fatalf("expected init to refuse overwriting existing files")
	}

	// materializeEmbeddedRuntimePackages stages ops and hostfs offline
	stageDir := t.TempDir()
	extra, err := materializeEmbeddedRuntimePackages(stageDir, `import "m31labs.dev/ferrous-wheel/ops"; import "m31labs.dev/ferrous-wheel/hostfs"`)
	if err != nil {
		t.Fatalf("materializeEmbeddedRuntimePackages: %v", err)
	}
	if !strings.Contains(extra, "replace m31labs.dev/ferrous-wheel/ops => ./_fwops") ||
		!strings.Contains(extra, "replace m31labs.dev/ferrous-wheel/hostfs => ./_fwhostfs") {
		t.Fatalf("unexpected go.mod replacements:\n%s", extra)
	}
}

func TestFmtAndLintPreserveModeAndDoubleDash(t *testing.T) {
	dir := t.TempDir()
	script := writeFWFile(t, dir, "exec.fw", "package main\n\nfunc f() int {\n\tlet   mut x   =   1\n\treturn x\n}\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}

	var errBuf bytes.Buffer
	if rc := runFmt([]string{"-w", script}, &errBuf); rc != 0 {
		t.Fatalf("fmt -w exited %d: %s", rc, errBuf.String())
	}
	info, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("fmt -w clobbered mode: got %o, want 0755", info.Mode().Perm())
	}

	errBuf.Reset()
	if rc := runLint([]string{"--fix", "--", script}, &errBuf); rc != 0 {
		t.Fatalf("lint --fix -- file exited %d: %s", rc, errBuf.String())
	}
	info, err = os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("lint --fix clobbered mode: got %o, want 0755", info.Mode().Perm())
	}
	got, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "let mut x") {
		t.Fatalf("expected lint --fix -- to fix unused mut, got:\n%s", got)
	}
}

func TestCacheKeyHardening(t *testing.T) {
	if _, ok := extractGoImports([]byte("package bad syntax {{{")); ok {
		t.Fatal("expected extractGoImports to return ok=false on parse failure")
	}
	if _, ok := extractGoImports([]byte("package p\n//go:embed data.txt\nvar data string\n")); ok {
		t.Fatal("expected extractGoImports to return ok=false on //go:embed")
	}
	imps, ok := extractGoImports([]byte("package p\nimport \"fmt\"\n"))
	if !ok || len(imps) != 1 || imps[0] != "fmt" {
		t.Fatalf("extractGoImports valid = (%v, %v), want ([fmt], true)", imps, ok)
	}

	t.Setenv("FW_NO_CACHE", "")
	t.Setenv("FW_CACHE_DIR", t.TempDir())
	if got := singleFileCachePath("package main\n//go:embed secret.txt\nvar s string\nfunc main(){}\n", ""); got != "" {
		t.Fatalf("expected empty cache path for //go:embed, got %q", got)
	}

	baseCode := "package main\nfunc main(){}\n"
	t.Setenv("GOWORK", "off")
	t.Setenv("GOEXPERIMENT", "")
	p1 := singleFileCachePath(baseCode, "")
	if p1 == "" {
		t.Fatal("expected non-empty cache path")
	}
	t.Setenv("GOWORK", "auto")
	p2 := singleFileCachePath(baseCode, "")
	if p1 == p2 {
		t.Fatal("expected cache key to change when GOWORK changes")
	}
	t.Setenv("GOEXPERIMENT", "rangefunc")
	p3 := singleFileCachePath(baseCode, "")
	if p2 == p3 {
		t.Fatal("expected cache key to change when GOEXPERIMENT changes")
	}
}

func TestVerifyFrontierPackageExplainAndProverCLI(t *testing.T) {
	// 1. Help documents --explain and --prover=MODE.
	help, ok := helpForCommand("verify")
	if !ok || !strings.Contains(help, "--explain") || !strings.Contains(help, "--prover=MODE") {
		t.Fatalf("verify help missing frontier flags:\n%s", help)
	}

	// 2. --prover=bogus exits 1; --prover=builtin and --prover builtin succeed.
	dir := t.TempDir()
	validFW := writeFWFile(t, dir, "valid.fw", `package main

theorem comm(x: int, y: int) proves x + y == y + x by algebra
`)
	var outBuf, errBuf bytes.Buffer
	if code := runVerifyCLI([]string{"--prover=bogus", validFW}, &outBuf, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "prover") {
		t.Fatalf("expected --prover=bogus to exit 1 with prover error, got code=%d stderr=%q", code, errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := runVerifyCLI([]string{"--prover", validFW}, &outBuf, &errBuf); code != 1 {
		t.Fatalf("expected --prover without mode to exit 1, got code=%d stderr=%q", code, errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := runVerifyCLI([]string{"--prover=builtin", validFW}, &outBuf, &errBuf); code != 0 || !strings.Contains(outBuf.String(), "proved") {
		t.Fatalf("expected --prover=builtin to succeed, got code=%d out=%q err=%q", code, outBuf.String(), errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := runVerifyCLI([]string{"--prover", "builtin", validFW}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("expected --prover builtin to succeed, got code=%d out=%q err=%q", code, outBuf.String(), errBuf.String())
	}

	// 3. --explain prints proof explanation trace output.
	outBuf.Reset()
	errBuf.Reset()
	if code := runVerifyCLI([]string{"--explain", validFW}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("expected --explain to succeed, got code=%d out=%q err=%q", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "comm") || !strings.Contains(strings.ToLower(outBuf.String()), "proved") {
		t.Fatalf("unexpected --explain output:\n%s", outBuf.String())
	}

	// 4. verify <dir> invokes VerifyPackage across a.fw + b.fw (catching cross-file lock cycle).
	pkgDir := t.TempDir()
	writeFWFile(t, pkgDir, "a.fw", `package main

locked fn lockA() {
	lockB()
}
`)
	writeFWFile(t, pkgDir, "b.fw", `package main

locked fn lockB() {
	lockA()
}
`)
	outBuf.Reset()
	errBuf.Reset()
	code := runVerifyCLI([]string{pkgDir}, &outBuf, &errBuf)
	if code != 1 {
		t.Fatalf("expected verify <dir> to catch cross-file lock cycle and exit 1, got code=%d out=%q err=%q", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "disproved") {
		t.Fatalf("expected disproved cross-file lock cycle in output:\n%s", outBuf.String())
	}
}
