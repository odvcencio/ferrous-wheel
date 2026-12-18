package ferrouswheel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProofEngineTheoremTacticsAndErase(t *testing.T) {
	fw := `package main

import "fmt"

theorem de_morgan(a: bool, b: bool) proves !(a && b) == (!a || !b) by truth_table

theorem diff_squares(a: int, b: int) proves (a - b) * (a + b) == a*a - b*b by algebra

theorem sq_nonneg(x: int) proves x*x >= 0 by algebra

theorem trans_bounds(x: int, y: int) requires x > 0 requires y > x proves y >= 2 by bounds

fn double(x: int) -> int => x + x
theorem double_even(x: int) requires x >= 0 proves double(x) >= 0 by decide

fn main() {
	fmt.Println(double(4))
}
`
	report, err := VerifySource([]byte(fw), VerifyOptions{Strict: true})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	if report.HasFailures() {
		t.Fatalf("expected zero disproved theorems, got:\n%s", report.FormatSummary())
	}
	// Non-boolean `by decide` is now honestly classified as ProofBounded (not ProofProved).
	if !report.HasUnproven() {
		t.Fatalf("expected HasUnproven=true due to bounded-tested non-bool decide, got:\n%s", report.FormatSummary())
	}
	sawBounded := false
	for _, it := range report.Items {
		if it.Name == "double_even" {
			if it.Status != ProofBounded {
				t.Fatalf("expected double_even to be ProofBounded, got %+v", it)
			}
			sawBounded = true
		} else if it.Status != ProofProved {
			t.Fatalf("expected %s to be ProofProved, got %+v", it.Name, it)
		}
	}
	if !sawBounded {
		t.Fatalf("missing double_even theorem in report:\n%s", report.FormatSummary())
	}

	if _, _, err := TranspileWithOptions([]byte(fw), TranspileOptions{StrictProofs: true}); err == nil || !strings.Contains(err.Error(), "bounded") {
		t.Fatalf("expected StrictProofs to reject bounded decide theorem, got err=%v", err)
	}
	goCode, _, err := TranspileWithOptions([]byte(fw), TranspileOptions{StrictProofs: false})
	if err != nil {
		t.Fatalf("TranspileWithOptions failed: %v", err)
	}
	// Theorems are proof-erased: only emitted as // theorem ... erased comments, zero runtime code.
	if !strings.Contains(goCode, "// theorem de_morgan:") || !strings.Contains(goCode, "erased") {
		t.Fatalf("expected theorem proof erasure comment, got:\n%s", goCode)
	}
	if strings.Contains(goCode, "func de_morgan") {
		t.Fatalf("theorem leaked runtime function into generated Go:\n%s", goCode)
	}
}

func TestProofEngineCounterexampleDisproved(t *testing.T) {
	bad := `package main

theorem broken_add(x: int) requires x >= 0 proves x > 10 by auto
`
	report, err := VerifySource([]byte(bad), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	if !report.HasFailures() {
		t.Fatalf("expected disproved theorem, got:\n%s", report.FormatSummary())
	}
	fail, ok := report.FirstFailure()
	if !ok || fail.Counterexample == "" {
		t.Fatalf("expected failure with counterexample, got %+v", fail)
	}

	_, _, err = TranspileWithOptions([]byte(bad), TranspileOptions{})
	if err == nil || !strings.Contains(err.Error(), "counterexample") {
		t.Fatalf("expected compile-time rejection with counterexample, got err=%v", err)
	}
}

func TestProofEngineContractErasureVsRuntimeAndStructValidate(t *testing.T) {
	fw := `package main

import "fmt"

struct User {
	age: int where age >= 0 && age <= 150
	name: string where len(name) > 0
	invariant age >= 0
}

fn clamp_pos(x: int) -> (res int)
	requires x > 0
	ensures res >= 1
{
	return x + 1
}

fn runtime_checked(x: int) -> (res int)
	requires x >= 0
	ensures res%2 == 0
{
	if x%2 == 0 {
		return x
	}
	return x + 1
}

fn main() {
	u := User{age: 30, name: "Ada"}
	fmt.Println("validate_ok:", u.Validate() == nil)
	bad := User{age: -5, name: "Ada"}
	fmt.Println("validate_bad:", bad.Validate() != nil)
	fmt.Println("clamp_pos:", clamp_pos(5))
	fmt.Println("runtime_checked:", runtime_checked(3))
}
`
	report, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	if report.HasFailures() {
		t.Fatalf("unexpected proof failure:\n%s", report.FormatSummary())
	}

	goCode, _, err := TranspileWithOptions([]byte(fw), TranspileOptions{})
	if err != nil {
		t.Fatalf("TranspileWithOptions error: %v", err)
	}
	// Statically proved ensures on clamp_pos should be erased!
	clampIdx := strings.Index(goCode, "func clamp_pos")
	runtimeIdx := strings.Index(goCode, "func runtime_checked")
	if clampIdx < 0 || runtimeIdx < 0 {
		t.Fatalf("missing emitted functions in Go:\n%s", goCode)
	}
	clampBody := goCode[clampIdx:runtimeIdx]
	if strings.Contains(clampBody, "contract ensures failed") {
		t.Fatalf("expected statically proved ensures on clamp_pos to be erased, got:\n%s", clampBody)
	}
	if !strings.Contains(clampBody, "// requires erased: all in-file callers statically proved") {
		t.Fatalf("expected erased requires comment in unexported clamp_pos with proved caller, got:\n%s", clampBody)
	}
	// runtime_checked has modulo postcondition that bounds/algebra leaves for runtime guard
	if !strings.Contains(goCode[runtimeIdx:], "contract ensures failed") {
		t.Fatalf("expected runtime ensures check in runtime_checked, got:\n%s", goCode[runtimeIdx:])
	}

	out, stderr := compileAndRunFW(t, fw)
	if !strings.Contains(out, "validate_ok: true") ||
		!strings.Contains(out, "validate_bad: true") ||
		!strings.Contains(out, "clamp_pos: 6") ||
		!strings.Contains(out, "runtime_checked: 4") {
		t.Fatalf("unexpected execution output:\nstdout=%q\nstderr=%q", out, stderr)
	}
}

func TestProofEngineCallSiteViolationAndDeadlockCycle(t *testing.T) {
	badCall := `package main

fn take_pos(x: int) -> int requires x > 0 {
	return x
}

fn main() {
	_ = take_pos(0)
}
`
	if _, _, err := TranspileWithOptions([]byte(badCall), TranspileOptions{}); err == nil {
		t.Fatalf("expected compile-time error for take_pos(0) violating requires x > 0")
	}

	deadlock := `package main

import "sync"

struct A {
	mu: sync.Mutex
	val: int
}

struct B {
	mu: sync.Mutex
	val: int
}

locked impl A {
	fn stepA(mut self, b *B) {
		b.stepB(self)
	}
}

locked impl B {
	fn stepB(mut self, a *A) {
		a.stepA(self)
	}
}
`
	report, err := VerifySource([]byte(deadlock), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	if !report.HasFailures() {
		t.Fatalf("expected lock cycle failure, got:\n%s", report.FormatSummary())
	}
	if _, _, err := TranspileWithOptions([]byte(deadlock), TranspileOptions{}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "lock") {
		t.Fatalf("expected lock cycle transpile failure, got err=%v", err)
	}
}

func TestProofEngineExportLean4AndSMTLIB2AndStrictProverMissing(t *testing.T) {
	fw := `package main

theorem comm(x: int, y: int) proves x + y == y + x by algebra
`
	lean4, smt2, found, err := ExportTheoremArtifacts([]byte(fw), "comm")
	if err != nil || !found {
		t.Fatalf("ExportTheoremArtifacts(%q) = found:%v err:%v", "comm", found, err)
	}
	if !strings.Contains(lean4, "theorem comm") || !strings.Contains(smt2, "(check-sat)") {
		t.Fatalf("unexpected export artifacts:\nlean4=%s\nsmt2=%s", lean4, smt2)
	}

	// Verify strict proof failure when external prover `by lean` is missing from PATH
	fwExt := `package main

theorem ext(x: int) proves x + 1 > x by lean
`
	emptyDir := t.TempDir()
	missingProver := filepath.Join(emptyDir, "missing-lean-bin")
	_ = os.WriteFile(filepath.Join(emptyDir, "marker"), []byte("1"), 0o644)
	report, err := VerifySource([]byte(fwExt), VerifyOptions{Strict: true, ProverCmd: missingProver})
	if err != nil {
		t.Fatalf("VerifySource unexpected error: %v", err)
	}
	if !report.HasUnproven() {
		t.Fatalf("expected unproven status when external prover missing, got:\n%s", report.FormatSummary())
	}
}
