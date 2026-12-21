package ferrouswheel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyPackageCrossFileContractChainingAndFileStamping(t *testing.T) {
	files := map[string][]byte{
		"b.fw": []byte(`package pkg

fn incPos(n: int) -> int requires n > 0 ensures result >= n + 1 {
	return n + 1
}
`),
		"a.fw": []byte(`package pkg

fn caller(x: int) -> int requires x >= 10 ensures result >= 11 {
	return incPos(x)
}

fn badCaller(x: int) -> int requires x >= -5 ensures result >= 1 {
	return incPos(x)
}
`),
	}
	rep, err := VerifyPackage(files, PackageVerifyOptions{
		VerifyOptions: VerifyOptions{Explain: true},
	})
	if err != nil {
		t.Fatalf("VerifyPackage error: %v", err)
	}
	if len(rep.Items) == 0 {
		t.Fatalf("expected proof items from package verification")
	}
	for _, it := range rep.Items {
		if it.File == "" {
			t.Errorf("expected ProofItem.File to be stamped, got %+v", it)
		}
	}

	var callerEns, badCallerEns ProofItem
	for _, it := range rep.Items {
		if it.Kind == "ensures" && it.Name == "caller" {
			callerEns = it
		}
		if it.Kind == "ensures" && it.Name == "badCaller" {
			badCallerEns = it
		}
	}
	if callerEns.File != "a.fw" || callerEns.Status != ProofProved {
		t.Fatalf("expected caller ensures proved in a.fw via b.fw contract, got %+v\n%s", callerEns, rep.FormatExplain())
	}
	if !strings.Contains(strings.Join(callerEns.Trace, "\n"), "b.fw") {
		t.Errorf("expected Explain trace on caller to mention cross-file b.fw chaining, got %v", callerEns.Trace)
	}
	if badCallerEns.File != "a.fw" || badCallerEns.Status != ProofDisproved {
		t.Fatalf("expected badCaller ensures disproved in a.fw, got %+v\n%s", badCallerEns, rep.FormatExplain())
	}
	if rep.TCB == nil {
		t.Fatalf("expected combined package TCB report")
	}
	if rep.TCB.Summary.Proved == 0 || rep.TCB.Summary.Disproved == 0 {
		t.Errorf("expected non-zero proved/disproved counts in package TCB, got %+v", rep.TCB.Summary)
	}
}

func TestVerifyPackageErasedRequiresAndGoSiblingsAndEscape(t *testing.T) {
	files := map[string][]byte{
		"helpers.fw": []byte(`package pkg

fn safeHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn escapedHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn unprovedHelper(n: int) -> int requires n > 0 {
	return n + 1
}

fn useFn(f: func(int) int, x: int) -> int => f(x)
`),
		"users.fw": []byte(`package pkg

fn runAll(unknown: int) {
	_ = safeHelper(5)
	_ = escapedHelper(5)
	_ = useFn(escapedHelper, 5)
	_ = unprovedHelper(unknown)
}
`),
	}

	repNoGo, err := VerifyPackage(files, PackageVerifyOptions{HasGoSiblings: false})
	if err != nil {
		t.Fatalf("VerifyPackage (no Go siblings): %v", err)
	}
	if !repNoGo.CanEraseRequires("safeHelper") {
		t.Fatalf("expected safeHelper requires to be erasable across package, ErasedRequires=%v\n%s", repNoGo.ErasedRequires, repNoGo.FormatSummary())
	}
	if repNoGo.CanEraseRequires("escapedHelper") {
		t.Fatalf("escapedHelper must NOT erase requires when escaped in sibling file")
	}
	if repNoGo.CanEraseRequires("unprovedHelper") {
		t.Fatalf("unprovedHelper must NOT erase requires when sibling caller is unproved")
	}

	repWithGo, err := VerifyPackage(files, PackageVerifyOptions{HasGoSiblings: true})
	if err != nil {
		t.Fatalf("VerifyPackage (HasGoSiblings=true): %v", err)
	}
	if repWithGo.CanEraseRequires("safeHelper") {
		t.Fatalf("safeHelper must NOT erase requires when HasGoSiblings=true")
	}
}

func TestVerifyPackageCrossFileLockedDeadlockCycle(t *testing.T) {
	files := map[string][]byte{
		"a.fw": []byte(`package pkg

locked fn lockA() {
	bridgeToB()
}
`),
		"b.fw": []byte(`package pkg

fn bridgeToB() {
	lockB()
}

locked fn lockB() {
	lockA()
}
`),
	}
	rep, err := VerifyPackage(files, PackageVerifyOptions{
		VerifyOptions: VerifyOptions{Explain: true},
	})
	if err != nil {
		t.Fatalf("VerifyPackage deadlock error: %v", err)
	}
	var lockItem ProofItem
	found := false
	for _, it := range rep.Items {
		if it.Kind == "lock-order" {
			lockItem = it
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected lock-order item in package report:\n%s", rep.FormatSummary())
	}
	if lockItem.Status != ProofDisproved {
		t.Fatalf("expected cross-file transitive lock cycle disproved, got %+v", lockItem)
	}
	if !strings.Contains(lockItem.Detail, "a.fw") || !strings.Contains(lockItem.Detail, "b.fw") {
		t.Errorf("expected cycle detail to mention both a.fw and b.fw, got %q", lockItem.Detail)
	}
	if lockItem.File == "" {
		t.Errorf("expected lock-order item File to be stamped, got %+v", lockItem)
	}
}

func TestFrontierLenBoundsAndSliceBoundsChecks(t *testing.T) {
	fw := `package main

fn headSafe(xs: []int) -> int requires len(xs) > 0 {
	return xs[0]
}

fn headIfChecked(xs: []int) -> int ensures result >= 0 {
	if len(xs) > 0 {
		return xs[0]
	}
	return 0
}

fn headEqZeroCheck(xs: []int) -> int ensures result >= 0 {
	if len(xs) == 0 {
		return 0
	}
	return xs[0]
}

fn loopRangeSafe(xs: []int) -> int requires len(xs) > 0 {
	s := 0
	for i in 0..len(xs) invariant i < len(xs) {
		s = s + xs[i]
	}
	return s
}

fn badNegIndex(xs: []int) -> int requires len(xs) > 0 {
	return xs[-1]
}

fn badLenIndex(xs: []int) -> int requires len(xs) > 0 {
	return xs[len(xs)]
}

fn indeterminateIndex(xs: []int, i: int) -> int requires len(xs) > 0 {
	return xs[i]
}

fn makeLenEnsures(n: int) -> []int requires n >= 0 ensures len(result) >= n {
	out := make([]int, n)
	return out
}

fn appendLenEnsures(xs: []int, v: int) -> []int ensures len(result) >= len(xs) + 1 {
	out := append(xs, v)
	return out
}

fn unannotated(xs: []int, i: int) -> int {
	return xs[i]
}

struct Container {
	items: []int
}

fn selectorLen(c: Container) -> int requires len(c.items) > 0 {
	return c.items[0]
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{Explain: true})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}

	find := func(kind, name string) (ProofItem, bool) {
		for _, it := range rep.Items {
			if it.Kind == kind && it.Name == name {
				return it, true
			}
		}
		return ProofItem{}, false
	}

	for _, name := range []string{"headSafe", "headIfChecked", "headEqZeroCheck", "loopRangeSafe", "selectorLen"} {
		it, ok := find("bounds_check", name)
		if !ok || it.Status != ProofProved {
			t.Errorf("expected bounds_check proved for %s, got ok=%v item=%+v\n%s", name, ok, it, rep.FormatExplain())
		}
	}
	if inv, ok := find("loop_invariant", "loopRangeSafe"); !ok || inv.Status != ProofProved {
		t.Errorf("expected loop_invariant i < len(xs) proved for loopRangeSafe, got ok=%v item=%+v\n%s", ok, inv, rep.FormatExplain())
	}
	for _, name := range []string{"badNegIndex", "badLenIndex"} {
		it, ok := find("bounds_check", name)
		if !ok || it.Status != ProofDisproved {
			t.Errorf("expected bounds_check disproved for %s, got ok=%v item=%+v\n%s", name, ok, it, rep.FormatExplain())
		}
	}
	if it, ok := find("bounds_check", "indeterminateIndex"); !ok || it.Status != ProofRuntime {
		t.Errorf("expected bounds_check runtime for indeterminateIndex, got ok=%v item=%+v\n%s", ok, it, rep.FormatExplain())
	}
	if _, ok := find("bounds_check", "unannotated"); ok {
		t.Errorf("unannotated function must NOT emit bounds_check item")
	}
	if it, ok := find("ensures", "makeLenEnsures"); !ok || it.Status != ProofProved {
		t.Errorf("expected makeLenEnsures proved, got ok=%v item=%+v\n%s", ok, it, rep.FormatExplain())
	}
	if it, ok := find("ensures", "appendLenEnsures"); !ok || it.Status != ProofProved {
		t.Errorf("expected appendLenEnsures proved, got ok=%v item=%+v\n%s", ok, it, rep.FormatExplain())
	}
}

func TestFrontierStructRefinementPropagation(t *testing.T) {
	fw := `package main

struct Port {
	value: int where value >= 1 && value <= 65535
}

fn portValue(p: Port) -> int ensures result >= 1 && result <= 65535 {
	return p.value
}

fn portPtrChecked(p: *Port) -> int ensures result >= 0 {
	if p != nil {
		return p.value
	}
	return 0
}

theorem port_bounds(p: Port) proves p.value >= 1 && p.value <= 65535 by auto
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{Explain: true})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	for _, want := range []struct {
		kind string
		name string
	}{
		{"ensures", "portValue"},
		{"ensures", "portPtrChecked"},
		{"theorem", "port_bounds"},
	} {
		found := false
		for _, it := range rep.Items {
			if it.Kind == want.kind && it.Name == want.name {
				found = true
				if it.Status != ProofProved {
					t.Errorf("expected %s %s proved, got %+v\n%s", want.kind, want.name, it, rep.FormatExplain())
				}
				if !strings.Contains(strings.Join(it.Trace, "\n"), "Port") {
					t.Errorf("expected Explain trace for %s %s to mention Port refinement, got %v", want.kind, want.name, it.Trace)
				}
			}
		}
		if !found {
			t.Errorf("missing %s %s in report:\n%s", want.kind, want.name, rep.FormatExplain())
		}
	}
}

func TestFrontierPiecewiseAbsMinMaxClamp(t *testing.T) {
	fw := `package main

fn myAbs(x: int) -> int ensures result >= 0 {
	if x < 0 {
		return -x
	}
	return x
}

fn myMin(a: int, b: int) -> int ensures result <= a && result <= b {
	if a <= b {
		return a
	}
	return b
}

fn myMax(a: int, b: int) -> int ensures result >= a && result >= b {
	if a >= b {
		return a
	}
	return b
}

fn myClamp(x: int, lo: int, hi: int) -> int requires lo <= hi ensures result >= lo && result <= hi {
	if x < lo {
		return lo
	} else if x > hi {
		return hi
	}
	return x
}

fn myClampAssign(x: int, lo: int, hi: int) -> int requires lo <= hi ensures result >= lo && result <= hi {
	r := x
	if r < lo {
		r = lo
	} else if r > hi {
		r = hi
	}
	return r
}

theorem th_abs_nonneg(x: int) proves abs(x) >= 0 by auto
theorem th_min_le(a: int, b: int) proves min(a, b) <= a && min(a, b) <= b by auto
theorem th_max_ge(a: int, b: int) proves max(a, b) >= a && max(a, b) >= b by auto
theorem th_clamp_range(x: int, lo: int, hi: int) requires lo <= hi proves clamp(x, lo, hi) >= lo && clamp(x, lo, hi) <= hi by auto
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{Explain: true})
	if err != nil {
		t.Fatalf("VerifySource error: %v", err)
	}
	for _, name := range []string{"myAbs", "myMin", "myMax", "myClamp", "myClampAssign", "th_abs_nonneg", "th_min_le", "th_max_ge", "th_clamp_range"} {
		found := false
		for _, it := range rep.Items {
			if it.Name == name {
				found = true
				if it.Status != ProofProved {
					t.Errorf("expected %s proved, got %+v\n%s", name, it, rep.FormatExplain())
				}
			}
		}
		if !found {
			t.Errorf("missing proof item %s in report:\n%s", name, rep.FormatExplain())
		}
	}
}

func TestFrontierExplainAndProverFallback(t *testing.T) {
	fw := `package main

fn double(x: int) -> int => x + x
theorem fallback_goal(x: int) requires x >= 0 proves double(x) >= 0 by decide
`
	// builtin mode: stays bounded without probing external solvers
	repBuiltin, err := VerifySource([]byte(fw), VerifyOptions{Prover: "builtin", Explain: true})
	if err != nil {
		t.Fatalf("VerifySource builtin: %v", err)
	}
	if len(repBuiltin.Items) == 0 || repBuiltin.Items[0].Status != ProofBounded {
		t.Fatalf("expected bounded in builtin mode, got %+v", repBuiltin.Items)
	}
	explained := repBuiltin.FormatExplain()
	if !strings.Contains(explained, "->") || !strings.Contains(explained, "fallback_goal") {
		t.Errorf("expected FormatExplain to contain derivation trace arrows, got:\n%s", explained)
	}

	// explicit unavailable prover: cleanly falls back with a trace note
	t.Setenv("FW_PROVER_CMD", "")
	repMissing, err := VerifySource([]byte(fw), VerifyOptions{
		Prover:    "cvc5",
		ProverCmd: filepath.Join(t.TempDir(), "does-not-exist-cvc5"),
		Explain:   true,
	})
	if err != nil {
		t.Fatalf("VerifySource unavailable cvc5: %v", err)
	}
	if repMissing.Items[0].Status != ProofBounded {
		t.Errorf("expected clean fallback to bounded, got %+v", repMissing.Items[0])
	}
	if !strings.Contains(strings.Join(repMissing.Items[0].Trace, "\n"), "unavailable") {
		t.Errorf("expected trace note about unavailable prover, got %v", repMissing.Items[0].Trace)
	}

	// auto mode with fake solver via FW_PROVER_CMD
	tmpDir := t.TempDir()
	fakeSolver := filepath.Join(tmpDir, "fake-z3")
	if err := os.WriteFile(fakeSolver, []byte("#!/bin/sh\necho unsat\n"), 0o755); err != nil {
		t.Fatalf("write fake solver: %v", err)
	}
	t.Setenv("FW_PROVER_CMD", fakeSolver)
	repAuto, err := VerifySource([]byte(fw), VerifyOptions{Prover: "auto", Explain: true})
	if err != nil {
		t.Fatalf("VerifySource auto: %v", err)
	}
	if repAuto.Items[0].Status != ProofBounded && repAuto.Items[0].Status != ProofProved {
		t.Errorf("unexpected status in auto mode: %+v", repAuto.Items[0])
	}
	if !strings.Contains(strings.Join(repAuto.Items[0].Trace, "\n"), "prover=auto") {
		t.Errorf("expected trace note for prover=auto, got %v", repAuto.Items[0].Trace)
	}
}
