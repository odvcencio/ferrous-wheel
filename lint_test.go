package ferrouswheel

import (
	"strings"
	"testing"
)

func TestLintUnusedLet(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = 1
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "unused-let" {
			found = true
		}
	}
	if !found {
		t.Error("expected unused-let diagnostic")
	}
}

func TestLintUnusedLetUsed(t *testing.T) {
	source := []byte(`package main

import "fmt"

func main() {
	let x = 1
	fmt.Println(x)
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-let" {
			t.Error("should not flag used let binding")
		}
	}
}

func TestLintEmptyMatch(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = match v {}
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "empty-match" {
			found = true
		}
	}
	if !found {
		t.Error("expected empty-match diagnostic")
	}
}

func TestLintUnusedMut(t *testing.T) {
	source := []byte(`package main

func main() {
	let mut x = 1
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "unused-mut" {
			found = true
		}
	}
	if !found {
		t.Error("expected unused-mut diagnostic (x is never reassigned)")
	}
}

func TestLintUnusedMutReassigned(t *testing.T) {
	source := []byte(`package main

func main() {
	let mut x = 1
	x = 2
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-mut" {
			t.Error("should not flag reassigned mut binding")
		}
	}
}

// ---------- unreachable-match-arm tests ----------

func TestLintUnreachableMatchArm(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = match v {
		_ => "default",
		1 => "one",
	}
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "unreachable-match-arm" {
			found = true
		}
	}
	if !found {
		t.Error("expected unreachable-match-arm diagnostic")
	}
}

func TestLintUnreachableMatchArmNegative(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = match v {
		1 => "one",
		_ => "default",
	}
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unreachable-match-arm" {
			t.Error("should not flag arms before wildcard")
		}
	}
}

// ---------- empty-block tests ----------

func TestLintEmptyBlock(t *testing.T) {
	source := []byte(`package main

func main() {
	if true {}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "empty-block" {
			found = true
		}
	}
	if !found {
		t.Error("expected empty-block diagnostic")
	}
}

func TestLintEmptyBlockNegative(t *testing.T) {
	source := []byte(`package main

func main() {
	if true {
		let x = 1
		_ = x
	}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "empty-block" {
			t.Error("should not flag non-empty block")
		}
	}
}

// ---------- shadowed-let tests ----------

func TestLintShadowedLet(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = 1
	if true {
		let x = 2
		_ = x
	}
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "shadowed-let" {
			found = true
		}
	}
	if !found {
		t.Error("expected shadowed-let diagnostic")
	}
}

func TestLintShadowedLetNegative(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = 1
	let y = 2
	_ = x
	_ = y
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "shadowed-let" {
			t.Error("should not flag non-shadowing let bindings")
		}
	}
}

// ---------- unreachable-after-guard tests ----------

func TestLintUnreachableAfterGuard(t *testing.T) {
	source := []byte(`package main

func main() {
	guard true else return
	_ = 1
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	// guard true else return: the guard passes (condition is true), so _ = 1 is reachable.
	for _, d := range diags {
		if d.Rule == "unreachable-after-guard" {
			t.Error("should not flag reachable code after guard with true condition")
		}
	}
}

func TestLintUnreachableAfterGuardFalse(t *testing.T) {
	source := []byte(`package main

func main() {
	guard false else { return }
	_ = 1
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "unreachable-after-guard" {
			found = true
		}
	}
	if !found {
		t.Error("expected unreachable-after-guard diagnostic for guard false else { return }")
	}
}

// ---------- missing-else-if-expr tests ----------

func TestLintMissingElseIfExpr(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = if true { 1 }
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "missing-else-if-expr" {
			found = true
		}
	}
	if !found {
		t.Error("expected missing-else-if-expr diagnostic")
	}
}

func TestLintMissingElseIfExprNegative(t *testing.T) {
	source := []byte(`package main

func main() {
	let x = if true { 1 } else { 2 }
	_ = x
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "missing-else-if-expr" {
			t.Error("should not flag if-expression with else branch")
		}
	}
}

// ---------- LintSeverity.String tests ----------

func TestLintSeverityString(t *testing.T) {
	tests := []struct {
		sev  LintSeverity
		want string
	}{
		{LintError, "error"},
		{LintWarning, "warning"},
		{LintInfo, "info"},
	}
	for _, tt := range tests {
		if got := tt.sev.String(); got != tt.want {
			t.Errorf("LintSeverity(%d).String() = %q, want %q", tt.sev, got, tt.want)
		}
	}
}

// ---------- bare-error tests ----------

func TestLintBareError(t *testing.T) {
	source := []byte(`package main
func f() {
	error "something failed"
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "bare-error" {
			found = true
		}
	}
	if !found {
		t.Error("expected bare-error diagnostic")
	}
}

func TestLintBareErrorWithAttrs(t *testing.T) {
	source := []byte(`package main
func f() {
	error "something failed", err: e
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "bare-error" {
			t.Error("should not flag error with attrs")
		}
	}
}

// ---------- bare-fatal tests ----------

func TestLintBareFatal(t *testing.T) {
	source := []byte(`package main
func f() {
	fatal "crash"
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "bare-fatal" {
			found = true
		}
	}
	if !found {
		t.Error("expected bare-fatal diagnostic")
	}
}

// ---------- debug-no-attrs tests ----------

func TestLintDebugNoAttrs(t *testing.T) {
	source := []byte(`package main
func f() {
	debug "checking"
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "debug-no-attrs" {
			found = true
		}
	}
	if !found {
		t.Error("expected debug-no-attrs diagnostic")
	}
}

// ---------- time-empty-block tests ----------

func TestLintTimeEmptyBlock(t *testing.T) {
	source := []byte(`package main
func f() {
	time "noop" {}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "time-empty-block" {
			found = true
		}
	}
	if !found {
		t.Error("expected time-empty-block diagnostic")
	}
}

// ---------- with-no-logs tests ----------

func TestLintWithNoLogs(t *testing.T) {
	source := []byte(`package main
func f() {
	with service: "api" {
		doWork()
	}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "with-no-logs" {
			found = true
		}
	}
	if !found {
		t.Error("expected with-no-logs diagnostic")
	}
}

// ---------- with-single-log tests ----------

func TestLintWithSingleLog(t *testing.T) {
	source := []byte(`package main
func f() {
	with service: "api" {
		info "boot", service: "api"
	}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "with-single-log" {
			found = true
		}
	}
	if !found {
		t.Error("expected with-single-log diagnostic")
	}
}

// ---------- nested-time-same-name tests ----------

func TestLintNestedTimeSameName(t *testing.T) {
	source := []byte(`package main
func f() {
	time "op" {
		time "op" {
			work()
		}
	}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "nested-time-same-name" {
			found = true
		}
	}
	if !found {
		t.Error("expected nested-time-same-name diagnostic")
	}
}

// ---------- log-in-hot-loop tests ----------

func TestLintLogInHotLoop(t *testing.T) {
	source := []byte(`package main
func f() {
	repeat 1000 {
		info "iteration"
	}
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Rule == "log-in-hot-loop" {
			found = true
		}
	}
	if !found {
		t.Error("expected log-in-hot-loop diagnostic")
	}
}

func TestLintLogInHotLoopNegative(t *testing.T) {
	source := []byte(`package main
func f() {
	info "not in a loop"
}
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "log-in-hot-loop" {
			t.Error("should not flag log outside loop")
		}
	}
}

func TestLintDestructuringAndFStringAndGuardedWildcard(t *testing.T) {
	source := []byte("package main\n\nimport \"os\"\n\ntype Cfg struct { Host string; Port int }\n\nfn check(v int, score float64, cfg Cfg, xs []int) -> error {\n\tlet { Host: h, Port } = cfg\n\tlet [head, ...rest] = xs\n\tlet _ = Port\n\tlet summary = f`host={h} score={score:.2f} head={head} rest={len(rest)} {{escaped}}`\n\t_ = summary\n\tlet lbl = match v {\n\t\t_ if v > 0 => \"pos\"\n\t\t0 => \"zero\"\n\t\t_ => \"neg\"\n\t}\n\t_ = lbl\n\tos.WriteFile(\"x\", []byte(\"y\"), 0o600)?\n\treturn nil\n}\n")
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-let" || d.Rule == "redundant-try" || d.Rule == "unreachable-match-arm" {
			t.Errorf("unexpected lint diagnostic %+v", d)
		}
	}
}

func TestLintEmbeddedSQLAndGSXInterpolationsNotUnused(t *testing.T) {
	source := []byte("package main\n\nschema! {\n\ttable users {\n\t\tid: int, pk\n\t\trole: text\n\t\tage: int\n\t}\n}\n\nfn check(items []string) {\n\tlet role = \"admin\"\n\tlet minAge = 21\n\tlet q = sql`SELECT id FROM users WHERE role = {role} AND age >= {minAge}`\n\t_ = q\n\tlet title = \"Dashboard\"\n\tlet attrs = map[string]string{\"data-mode\": \"live\"}\n\tlet ui = gsx`<section {...attrs}><h1>{title}</h1><ul>{[<li>{it}</li> for it in items]}</ul></section>`\n\t_ = ui\n}\n")
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-let" {
			t.Errorf("false positive unused-let on embedded sql/gsx interpolation: %+v", d)
		}
	}
}

func TestLintScopedBindingsAndNonReadKeysAndAutofixes(t *testing.T) {
	// Sibling block read of x must NOT mask unused let x in another block.
	scopedSrc := []byte(`package main

func f(cond bool) {
	if cond {
		let x = 1
		_ = x
	} else {
		let x = 2
	}
}
`)
	diags, err := Lint(scopedSrc)
	if err != nil {
		t.Fatalf("Lint scoped: %v", err)
	}
	unusedX := 0
	for _, d := range diags {
		if d.Rule == "unused-let" && strings.Contains(d.Message, "'x'") {
			unusedX++
		}
	}
	if unusedX != 1 {
		t.Fatalf("expected exactly 1 unused-let for sibling block x, got %d: %+v", unusedX, diags)
	}

	// Named argument / log_attr keys must NOT count as reads of local let bindings.
	keySrc := []byte(`package main

func helper(foo int) int { return foo }

func f() {
	let foo = 1
	_ = helper(foo: 42)
}
`)
	diags, err = Lint(keySrc)
	if err != nil {
		t.Fatalf("Lint keys: %v", err)
	}
	foundUnusedFoo := false
	for _, d := range diags {
		if d.Rule == "unused-let" && strings.Contains(d.Message, "'foo'") {
			foundUnusedFoo = true
		}
	}
	if !foundUnusedFoo {
		t.Fatalf("expected unused-let for foo when only used as named argument key, got %+v", diags)
	}

	// Autofix for unused-mut, unnecessary-safe-nav, and redundant-try.
	fixSrc := []byte(`package main

type User struct { Name string }

func pure() int { return 1 }

func f() int {
	let mut a = 1
	let u = User{}
	let _ = u?.Name
	let _ = pure()?
	return a
}
`)
	fixDiags, err := Lint(fixSrc)
	if err != nil {
		t.Fatalf("Lint autofix: %v", err)
	}
	rules := map[string]bool{}
	for _, d := range fixDiags {
		if d.Fix != nil {
			rules[d.Rule] = true
		}
	}
	for _, r := range []string{"unused-mut", "unnecessary-safe-nav", "redundant-try"} {
		if !rules[r] {
			t.Errorf("expected autofix on rule %q, got diags: %+v", r, fixDiags)
		}
	}
	fixed := string(ApplyLintFixes(fixSrc, fixDiags))
	if strings.Contains(fixed, "let mut a = 1") || !strings.Contains(fixed, "let a = 1") {
		t.Errorf("expected unused-mut autofix, got:\n%s", fixed)
	}
	if strings.Contains(fixed, "u?.Name") || !strings.Contains(fixed, "u.Name") {
		t.Errorf("expected unnecessary-safe-nav autofix, got:\n%s", fixed)
	}
	if strings.Contains(fixed, "pure()?") || !strings.Contains(fixed, "pure()") {
		t.Errorf("expected redundant-try autofix, got:\n%s", fixed)
	}
}

func TestLintHardeningRegressions(t *testing.T) {
	// 1. Multi-binding let mut (a, b): no unused-mut when at least one binding is mutated.
	multiMutSrc := []byte(`package main

func pair() (int, int) { return 1, 2 }

func f() int {
	let mut (a, b) = pair()
	a = 10
	return a + b
}
`)
	diags, err := Lint(multiMutSrc)
	if err != nil {
		t.Fatalf("Lint multi-mut: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-mut" {
			t.Errorf("did not expect unused-mut when one binding in let mut (a, b) is written, got: %+v", d)
		}
	}

	// Multi-binding let mut (a, b): emit exactly ONE unused-mut when zero bindings are mutated.
	multiUnusedSrc := []byte(`package main

func pair() (int, int) { return 1, 2 }

func f() int {
	let mut (a, b) = pair()
	return a + b
}
`)
	diags, err = Lint(multiUnusedSrc)
	if err != nil {
		t.Fatalf("Lint multi-unused-mut: %v", err)
	}
	mutCount := 0
	for _, d := range diags {
		if d.Rule == "unused-mut" {
			mutCount++
		}
	}
	if mutCount != 1 {
		t.Errorf("expected 1 grouped unused-mut diagnostic, got %d (%+v)", mutCount, diags)
	}

	// 2. Index identifier in m[k] = 1 counts as a read of k, not a write.
	indexSrc := []byte(`package main

func f() {
	let mut m = map[string]int{}
	let k = "a"
	m[k] = 1
	_ = m
}
`)
	diags, err = Lint(indexSrc)
	if err != nil {
		t.Fatalf("Lint index read: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-let" && strings.Contains(d.Message, "'k'") {
			t.Errorf("expected k in m[k] = 1 to be counted as a read, got: %+v", d)
		}
		if d.Rule == "unused-mut" && strings.Contains(d.Message, "'m'") {
			t.Errorf("expected m in m[k] = 1 to be counted as a write, got: %+v", d)
		}
	}

	// 3. guard let where clause sees newly bound variable.
	guardWhereSrc := []byte(`package main

func f(opt Option[int]) int {
	guard let Some(x) = opt where x > 0 else { return 0 }
	return x
}
`)
	diags, err = Lint(guardWhereSrc)
	if err != nil {
		t.Fatalf("Lint guard let where: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-let" && strings.Contains(d.Message, "'x'") {
			t.Errorf("unexpected unused-let for guard let binding x: %+v", d)
		}
	}

	// 4. Shadowing in for-in loop and lambda param prevents outer read credit.
	shadowSrc := []byte(`package main

func f(items []int) {
	let x = 1
	for x in items {
		_ = x
	}
	let fn1 = fn(x: int) x + 1
	_ = fn1
}
`)
	diags, err = Lint(shadowSrc)
	if err != nil {
		t.Fatalf("Lint shadow: %v", err)
	}
	foundUnusedX := false
	for _, d := range diags {
		if d.Rule == "unused-let" && strings.Contains(d.Message, "'x'") {
			foundUnusedX = true
		}
	}
	if !foundUnusedX {
		t.Errorf("expected unused-let for shadowed outer x, got: %+v", diags)
	}

	// 5. unnecessary-safe-nav allows nilable interfaces and any/error.
	ifaceSrc := []byte(`package main

type Reader interface { Read() string }

func f(r Reader, a any) {
	_ = r?.Read()
	_ = a?.Foo
}
`)
	diags, err = Lint(ifaceSrc)
	if err != nil {
		t.Fatalf("Lint interface safe nav: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unnecessary-safe-nav" {
			t.Errorf("did not expect unnecessary-safe-nav on nilable interface/any, got: %+v", d)
		}
	}
}
