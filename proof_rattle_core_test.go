package ferrouswheel

import (
	"strings"
	"testing"
)

func TestRattleCoreDecideBoundedVsProved(t *testing.T) {
	fw := `package main

theorem closed_true proves 2 + 2 == 4 by decide
theorem bool_equiv(a: bool, b: bool) proves !(a && b) == (!a || !b) by decide
fn double(x: int) -> int => x + x
theorem sample_int(x: int) requires x >= 0 proves double(x) >= 0 by decide
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{Strict: true})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	if rep.HasFailures() {
		t.Fatalf("unexpected failure:\n%s", rep.FormatSummary())
	}
	if !rep.HasUnproven() {
		t.Fatalf("expected HasUnproven=true because sample_int is ProofBounded:\n%s", rep.FormatSummary())
	}
	byName := map[string]ProofItem{}
	for _, it := range rep.Items {
		byName[it.Name] = it
	}
	if byName["closed_true"].Status != ProofProved {
		t.Errorf("closed_true should be ProofProved, got %+v", byName["closed_true"])
	}
	if byName["bool_equiv"].Status != ProofProved {
		t.Errorf("bool_equiv should be ProofProved, got %+v", byName["bool_equiv"])
	}
	if byName["sample_int"].Status != ProofBounded {
		t.Errorf("sample_int should be ProofBounded, got %+v", byName["sample_int"])
	}
	if !strings.Contains(rep.FormatSummary(), "bounded") {
		t.Errorf("FormatSummary should mention bounded:\n%s", rep.FormatSummary())
	}
	hover := rep.FormatHoverForLine(byName["sample_int"].Line)
	if !strings.Contains(hover, "bounded-tested") {
		t.Errorf("FormatHoverForLine should show bounded-tested, got:\n%s", hover)
	}
}

func TestRattleCoreSameLineEnsuresExactMatch(t *testing.T) {
	fw := `package main

fn clamp(x: int) -> int requires x >= 0 ensures result >= 0 ensures result%2 == 1 {
	return x + x + 1
}
`
	goCode, _, err := TranspileWithOptions([]byte(fw), TranspileOptions{})
	if err != nil {
		t.Fatalf("TranspileWithOptions error: %v", err)
	}
	if strings.Contains(goCode, `contract ensures failed: result >= 0`) {
		t.Fatalf("proved ensures on same line should be erased, got:\n%s", goCode)
	}
	if !strings.Contains(goCode, `contract ensures failed: result%2 == 1`) {
		t.Fatalf("unproved ensures on same line must keep runtime check, got:\n%s", goCode)
	}
}

func TestRattleCoreRequiresErasureUnexportedVsExportedAndEscaped(t *testing.T) {
	fw := `package main

fn erasedHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn ExportedHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn unprovedHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn escapedHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn useFn(f: func(int) int, x: int) -> int => f(x)

fn main() {
	_ = erasedHelper(5)
	_ = ExportedHelper(5)
	var unknown int
	_ = unprovedHelper(unknown)
	_ = escapedHelper(5)
	_ = useFn(escapedHelper, 5)
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	if !rep.CanEraseRequires("erasedHelper") {
		t.Fatalf("expected erasedHelper requires to be erasable, ErasedRequires=%v\n%s", rep.ErasedRequires, rep.FormatSummary())
	}
	if rep.CanEraseRequires("ExportedHelper") {
		t.Fatalf("exported helper must NOT erase requires")
	}
	if rep.CanEraseRequires("unprovedHelper") {
		t.Fatalf("helper with unproved call site must NOT erase requires")
	}
	if rep.CanEraseRequires("escapedHelper") {
		t.Fatalf("escaped helper must NOT erase requires")
	}

	goCode, _, err := TranspileWithOptions([]byte(fw), TranspileOptions{})
	if err != nil {
		t.Fatalf("TranspileWithOptions error: %v", err)
	}
	if !strings.Contains(goCode, "// requires erased: all in-file callers statically proved") {
		t.Fatalf("expected erased requires comment in generated Go:\n%s", goCode)
	}
	if count := strings.Count(goCode, `contract requires failed: n > 0`); count != 3 {
		t.Fatalf("expected exactly 3 remaining runtime requires panics (ExportedHelper, unprovedHelper, escapedHelper), got %d:\n%s", count, goCode)
	}
}

func TestRattleCoreInterProceduralChaining(t *testing.T) {
	fw := `package main

fn incPos(n: int) -> int requires n > 0 ensures result >= n + 1 {
	return n + 1
}

fn caller(x: int) -> int requires x >= 10 ensures result >= 11 {
	return incPos(x)
}

fn badCaller(x: int) -> int requires x >= -5 ensures result >= 1 {
	return incPos(x)
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	var callerItem, badCallerItem ProofItem
	for _, it := range rep.Items {
		if it.Kind == "ensures" && it.Name == "caller" {
			callerItem = it
		}
		if it.Kind == "ensures" && it.Name == "badCaller" {
			badCallerItem = it
		}
	}
	if callerItem.Status != ProofProved {
		t.Fatalf("expected caller ensures to be proved by chaining incPos contract, got %+v\n%s", callerItem, rep.FormatSummary())
	}
	if badCallerItem.Status != ProofDisproved {
		t.Fatalf("expected badCaller ensures to fail callee precondition, got %+v\n%s", badCallerItem, rep.FormatSummary())
	}
}

func TestProofEngineTheoremOverflowAndBranchMutationInvalidation(t *testing.T) {
	// Theorem overflow check under bv64: x + 1 > 0 for int8 can overflow at 127.
	fwOverflow := `package main

theorem no_overflow_trap(x: int8) requires x > 0 proves x + 1 > 0 by arith
`
	rep, err := VerifySource([]byte(fwOverflow), VerifyOptions{OverflowMode: string(OverflowBV64)})
	if err != nil {
		t.Fatalf("VerifySource bv64 error: %v", err)
	}
	if len(rep.OverflowRisks) == 0 {
		t.Fatalf("expected overflow risk recorded for theorem under bv64, got report:\n%s", rep.FormatSummary())
	}

	// Branch mutation must invalidate prior bounds fact (forgetVar).
	fwMut := `package main

fn mutateInBranch(c: bool) -> int ensures result >= 10 {
	x := 10
	if c {
		x = -5
	}
	return x
}
`
	repMut, err := VerifySource([]byte(fwMut), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource mutation error: %v", err)
	}
	for _, it := range repMut.Items {
		if it.Kind == "ensures" && it.Name == "mutateInBranch" && it.Status == ProofProved {
			t.Fatalf("mutateInBranch must NOT be proved after branch mutation, got %+v", it)
		}
	}
}
