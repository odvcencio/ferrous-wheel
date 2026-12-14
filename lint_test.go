package ferrouswheel

import (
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
