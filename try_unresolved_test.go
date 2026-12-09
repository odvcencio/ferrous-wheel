package ferrouswheel

import (
	"strings"
	"testing"
)

// A closure is one of the callees whose type the type environment does not
// resolve. `call()?` as a statement must still work for it, whatever the
// number of results, and must still propagate a failure.
func TestTryStatementOnUnresolvedCallee(t *testing.T) {
	source := `func run(fail bool) error {
	let onlyErr = func() error {
		if fail {
			return errors.New("boom")
		}
		return nil
	}
	let pair = func() (int, error) { return 1, nil }
	let triple = func() (int, string, error) { return 1, "a", nil }
	pair()?
	triple()?
	onlyErr()?
	return nil
}

fmt.Println(run(false))
fmt.Println(run(true))
`
	goCode, err := Transpile([]byte(source))
	if err != nil {
		t.Fatalf("transpile: %v", err)
	}
	if strings.Contains(goCode, "_, _fwTryErr") {
		t.Fatalf("unresolved callee still lowered to a two-value assignment:\n%s", goCode)
	}
	for _, want := range []string{"_fwLastErr(pair())", "_fwLastErr(triple())", "_fwLastErr(onlyErr())", "func _fwLastErr("} {
		if !strings.Contains(goCode, want) {
			t.Fatalf("generated Go lacks %q:\n%s", want, goCode)
		}
	}
	stdout, _ := compileAndRunFW(t, source)
	if stdout != "<nil>\nboom\n" {
		t.Fatalf("output %q, want %q", stdout, "<nil>\nboom\n")
	}
}

// A resolved callee keeps the direct lowering, so a wrong `?` on it stays a
// compile-time error and the helper is not emitted.
func TestTryStatementOnResolvedCalleeKeepsDirectLowering(t *testing.T) {
	source := `func check() error { return nil }

func run() error {
	check()?
	os.Remove("/nonexistent-ferrous-wheel-test-file")?
	return nil
}

fmt.Println(run() != nil)
`
	goCode, err := Transpile([]byte(source))
	if err != nil {
		t.Fatalf("transpile: %v", err)
	}
	if strings.Contains(goCode, "_fwLastErr") {
		t.Fatalf("resolved callee uses the fallback helper:\n%s", goCode)
	}
	if !strings.Contains(goCode, ":= check(); _fwTryErr0 != nil") {
		t.Fatalf("expected the direct error check for check():\n%s", goCode)
	}
	stdout, _ := compileAndRunFW(t, source)
	if stdout != "true\n" {
		t.Fatalf("output %q, want %q", stdout, "true\n")
	}
}

// The helper reads the error out of a Result value, and stops the script when
// the last result is neither an error nor a Result.
func TestTryStatementHelperResultAndMisuse(t *testing.T) {
	source := `func run() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	let count = func() int { return 3 }
	count()?
	return nil
}

fmt.Println(run())
`
	stdout, _ := compileAndRunFW(t, source)
	want := "ferrous-wheel: ? needs a call whose last result is an error or a Result, got int\n"
	if stdout != want {
		t.Fatalf("output %q, want %q", stdout, want)
	}
}
