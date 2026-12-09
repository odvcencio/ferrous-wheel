package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// scriptModule writes a Go module with one local .fw package, kit.
func scriptModule(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeContractFile(t, root, "go.mod", "module example.com/fwscripts\n\ngo 1.25.0\n")
	writeContractFile(t, root, "kit/kit.fw", `package kit

import "errors"

type Box struct{ N int }

func Fail(fail bool) error {
	if fail {
		return errors.New("kit failed")
	}
	return nil
}

func (b *Box) Check() error {
	if b.N < 0 {
		return errors.New("negative box")
	}
	return nil
}

func (b *Box) Value() (int, error) { return b.N, nil }

func Greeting() string { return "hello from kit" }
`)
	return root
}

func stagingLeftBehind(t *testing.T, root string) []string {
	t.Helper()
	var left []string
	for _, pattern := range []string{".ferrous-wheel-build-*", ".ferrous-wheel-build/*", "kit/*.go"} {
		found, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, found...)
	}
	return left
}

// `call()?` as a statement must work for a function and a method of a local
// .fw package, whose types the type environment does not resolve.
func TestTryStatementOnLocalPackageCalls(t *testing.T) {
	root := scriptModule(t)
	appDir := filepath.Join(root, "app")
	writeContractFile(t, root, "app/main.fw", `import "example.com/fwscripts/kit"

func run(n int) error {
	let box = &kit.Box{N: n}
	kit.Fail(false)?
	box.Value()?
	box.Check()?
	return nil
}

fmt.Println(run(1))
fmt.Println(run(-1))
kit.Fail(true)?
fmt.Println("not reached")
`)
	out, stderr, err := captureOutput(t, func() error { return runScript(appDir, appDir, nil) })
	if err == nil {
		t.Fatalf("script must stop at kit.Fail(true)?, output %q", out)
	}
	if out != "<nil>\nnegative box\n" {
		t.Fatalf("output %q, stderr %q, error %v", out, stderr, err)
	}
	if !strings.Contains(stderr, "kit failed") {
		t.Fatalf("stderr lacks the propagated error: %q", stderr)
	}
}

func TestSingleFileScriptImportsLocalFWPackage(t *testing.T) {
	root := scriptModule(t)
	script := writeContractFile(t, root, "tools/hello.fw", `import "example.com/fwscripts/kit"

fmt.Println(kit.Greeting())
`)
	// A second script in the same folder must not become part of the build.
	writeContractFile(t, root, "tools/other.fw", "fmt.Println(\"other\")\n")

	out, stderr, err := captureOutput(t, func() error { return runScript(script, root, nil) })
	if err != nil || out != "hello from kit\n" {
		t.Fatalf("run: output %q, stderr %q, error %v", out, stderr, err)
	}

	// The imported source is part of the build, so an edit must show at once.
	kitPath := filepath.Join(root, "kit", "kit.fw")
	kitSource, err := os.ReadFile(kitPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kitPath, bytes.Replace(kitSource, []byte("hello from kit"), []byte("hello again"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = captureOutput(t, func() error { return runScript(script, root, nil) })
	if err != nil || out != "hello again\n" {
		t.Fatalf("run after edit: output %q, stderr %q, error %v", out, stderr, err)
	}

	bin := filepath.Join(t.TempDir(), "hello")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if _, stderr, err := captureOutput(t, func() error { return build(script, bin) }); err != nil {
		t.Fatalf("build: %v\n%s", err, stderr)
	}
	if left := stagingLeftBehind(t, root); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

// A script can sit in a folder that is also a Go package and import that
// package. The other scripts of the folder stay separate programs.
func TestSingleFileScriptInAGoPackageFolder(t *testing.T) {
	root := scriptModule(t)
	writeContractFile(t, root, "name.go", "package fwscripts\n\nfunc Name() string { return \"module root\" }\n")
	writeContractFile(t, root, "other.fw", "fmt.Println(\"other\")\n")
	script := writeContractFile(t, root, "report.fw", `import (
	"example.com/fwscripts"
	"example.com/fwscripts/kit"
)

fmt.Println(fwscripts.Name(), "/", kit.Greeting())
`)
	out, stderr, err := captureOutput(t, func() error { return runScript(script, root, nil) })
	if err != nil || out != "module root / hello from kit\n" {
		t.Fatalf("output %q, stderr %q, error %v", out, stderr, err)
	}
	if left := stagingLeftBehind(t, root); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

func TestPackageRefusesSingleFileWithLocalFWImport(t *testing.T) {
	root := scriptModule(t)
	script := writeContractFile(t, root, "tools/hello.fw", "import \"example.com/fwscripts/kit\"\n\nfmt.Println(kit.Greeting())\n")
	var stderr bytes.Buffer
	code := runCLI(packageArgs(t, filepath.Join(t.TempDir(), "package"), script), &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "imports a local .fw package") {
		t.Fatalf("package exited %d with %q", code, stderr.String())
	}
	if left := stagingLeftBehind(t, root); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

// Result is defined once per Go package, so each package of one build that
// uses it needs its own definition.
func TestEachPackageOfABuildDefinesItsOwnResult(t *testing.T) {
	root := t.TempDir()
	writeContractFile(t, root, "go.mod", "module example.com/fwresult\n\ngo 1.25.0\n")
	writeContractFile(t, root, "app/main.fw", `import "example.com/fwresult/half"

func twice(n int) Result[int] {
	return Ok(n * 2)
}

fmt.Println(twice(2).Unwrap(), half.Of(4).Unwrap())
`)
	writeContractFile(t, root, "half/half.fw", `package half

import "errors"

func Of(n int) Result[int] {
	if n%2 != 0 {
		return Err[int](errors.New("odd"))
	}
	return Ok(n / 2)
}
`)
	appDir := filepath.Join(root, "app")
	out, stderr, err := captureOutput(t, func() error { return runScript(appDir, appDir, nil) })
	if err != nil || out != "4 2\n" {
		t.Fatalf("output %q, stderr %q, error %v", out, stderr, err)
	}
}

// A script can name a variable err, and a Go compile error names the line of
// the script that caused it.
func TestScriptTopLevelErrAndLineNumbers(t *testing.T) {
	dir := t.TempDir()
	ok := writeContractFile(t, dir, "ok.fw", `func mayFail() error {
	return nil
}

_, err := os.Stat(".")
if err != nil {
	return err
}
mayFail()?
fmt.Println("ok")
`)
	out, stderr, err := captureOutput(t, func() error { return runScript(ok, dir, nil) })
	if err != nil || out != "ok\n" {
		t.Fatalf("output %q, stderr %q, error %v", out, stderr, err)
	}

	bad := writeContractFile(t, dir, "bad.fw", `func mayFail() error {
	return nil
}

let names = ["a", "b"]
for name in names {
	fmt.Println(name)
}
mayFail()?
undefinedCall()
`)
	// The Go compiler is a child process, so its output goes to the real
	// stderr file, which captureOutput replaces.
	_, stderr, err = captureOutput(t, func() error { return runScript(bad, dir, nil) })
	if err == nil {
		t.Fatal("script with an undefined call ran")
	}
	if !strings.Contains(stderr, "bad.fw:10: undefined: undefinedCall") {
		t.Fatalf("compile error does not name line 10: %q", stderr)
	}
}

func TestLintCommandReportsWhatRunRejects(t *testing.T) {
	dir := t.TempDir()
	keyword := writeContractFile(t, dir, "keyword.fw", "guard := 3\nfmt.Println(guard)\n")
	immutable := writeContractFile(t, dir, "immutable.fw", "let tail = 1\ntail = 2\nfmt.Println(tail)\n")
	clean := writeContractFile(t, dir, "clean.fw", "let mut count = 0\ncount++\nfmt.Println(count)\n")

	for _, tc := range []struct {
		path string
		want string
	}{
		{keyword, `hint: "guard" is a Ferrous Wheel keyword.`},
		{immutable, "tail"},
	} {
		if err := run(tc.path); err == nil {
			t.Fatalf("run accepted %s", tc.path)
		}
		var stderr bytes.Buffer
		if code := runLint([]string{tc.path}, &stderr); code != 1 {
			t.Fatalf("lint %s exited %d, want 1: %q", tc.path, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), tc.want) {
			t.Fatalf("lint %s output lacks %q: %q", tc.path, tc.want, stderr.String())
		}
	}

	var stderr bytes.Buffer
	if code := runLint([]string{clean}, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("lint of a clean file exited %d with %q", code, stderr.String())
	}

	// A directory argument covers every .fw file under it.
	stderr.Reset()
	if code := runLint([]string{dir}, &stderr); code != 1 {
		t.Fatalf("lint of the directory exited %d, want 1", code)
	}
	for _, name := range []string{"keyword.fw", "immutable.fw"} {
		if !strings.Contains(stderr.String(), name) {
			t.Fatalf("lint of the directory does not report %s: %q", name, stderr.String())
		}
	}
}

func TestFmtReportsParseErrorAndGoesOn(t *testing.T) {
	dir := t.TempDir()
	const brokenSource = "guard := 3\nfmt.Println(guard)\n"
	broken := writeContractFile(t, dir, "a-broken.fw", brokenSource)
	messy := writeContractFile(t, dir, "b-messy.fw", "func  main()  {\n\tfmt.Println( \"x\" )\n}\n")

	var stderr bytes.Buffer
	if code := runFmt([]string{"--check", dir}, &stderr); code != 1 {
		t.Fatalf("fmt --check exited %d, want 1: %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "a-broken.fw: parse errors") {
		t.Fatalf("fmt --check does not report the parse error: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "b-messy.fw: not formatted") {
		t.Fatalf("fmt --check stopped at the broken file: %q", stderr.String())
	}

	stderr.Reset()
	if code := runFmt([]string{"-w", dir}, &stderr); code != 1 {
		t.Fatalf("fmt -w exited %d, want 1: %q", code, stderr.String())
	}
	after, err := os.ReadFile(broken)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != brokenSource {
		t.Fatalf("fmt -w changed a file that does not parse: %q", after)
	}
	formatted, err := os.ReadFile(messy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(formatted), `fmt.Println("x")`) {
		t.Fatalf("fmt -w did not format the file after the broken one: %q", formatted)
	}
}

func TestVersionCommand(t *testing.T) {
	for _, arg := range []string{"version", "--version"} {
		out, _, err := captureOutput(t, func() error {
			if code := runCLI([]string{"ferrous-wheel", arg}, os.Stderr); code != 0 {
				t.Errorf("%s exited %d", arg, code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out, "ferrous-wheel ") || !strings.Contains(out, runtime.Version()) {
			t.Fatalf("%s printed %q", arg, out)
		}
	}
	if !strings.Contains(usageMain, "version") {
		t.Fatal("the usage text does not list the version command")
	}
}
