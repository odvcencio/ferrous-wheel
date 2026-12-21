package ferrouswheel

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHardeningDisableRequiresErasure(t *testing.T) {
	fw := `package main

fn helper(n: int) -> int requires n > 0 {
	return n + 1
}

fn main() {
	_ = helper(5)
}
`
	repDefault, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource default: %v", err)
	}
	if !repDefault.CanEraseRequires("helper") {
		t.Fatalf("expected helper requires erasable by default")
	}

	repDisabled, err := VerifySource([]byte(fw), VerifyOptions{DisableRequiresErasure: true})
	if err != nil {
		t.Fatalf("VerifySource disabled: %v", err)
	}
	if repDisabled.CanEraseRequires("helper") {
		t.Fatalf("expected DisableRequiresErasure to prevent erasing helper requires")
	}
}

func TestHardeningNoEnsuresErasureWithBVOverflowRisk(t *testing.T) {
	fw := `package main

fn bump8(x: int8) -> int8 requires x > 0 ensures result > 0 {
	return x + 1
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{OverflowMode: string(OverflowBV64)})
	if err != nil {
		t.Fatalf("VerifySource bv64: %v", err)
	}
	for _, it := range rep.Items {
		if it.Kind == "ensures" && it.Name == "bump8" && it.Status == ProofProved {
			t.Fatalf("must NOT erase ensures when overflow risk remains unproven under bv64: %+v", it)
		}
	}
}

func TestHardeningIRJoinNoVacuousUnsatAndCompoundAssign(t *testing.T) {
	// Contradictory branch assumptions must NEVER merge into vacuous unsat at joinBlk.
	fwJoin := `package main

fn branchTrap(x: int) -> int ensures result >= 9999 {
	y := 0
	if x <= 0 {
		y = -10
	} else {
		y = 5
	}
	return y
}
`
	rep, err := VerifySource([]byte(fwJoin), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource join: %v", err)
	}
	for _, it := range rep.Items {
		if it.Kind == "ensures" && it.Name == "branchTrap" && it.Status == ProofProved {
			t.Fatalf("branchTrap must NOT be vacuously proved: %+v", it)
		}
	}

	// Compound assignment y -= 1000 must NOT be misread as y = 1000.
	fwCompound := `package main

fn subTrap(x: int) -> int requires x >= 0 ensures result >= 500 {
	y := 100
	y -= 1000
	return y
}
`
	rep2, err := VerifySource([]byte(fwCompound), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource compound: %v", err)
	}
	for _, it := range rep2.Items {
		if it.Kind == "ensures" && it.Name == "subTrap" && it.Status == ProofProved {
			t.Fatalf("subTrap must NOT prove result >= 500 after y -= 1000: %+v", it)
		}
	}

	// Reassigned variable guard must constrain the new SSA version, not stale x_0.
	fwStaleGuard := `package main

fn staleGuard(x: int) -> int requires x >= 10 ensures result >= 10 {
	x = x - 100
	if x > 0 {
		return x
	}
	return 10
}
`
	rep3, err := VerifySource([]byte(fwStaleGuard), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource staleGuard: %v", err)
	}
	for _, it := range rep3.Items {
		if it.Kind == "ensures" && it.Name == "staleGuard" && it.Status == ProofProved {
			t.Fatalf("staleGuard must NOT falsely prove result >= 10 after x = x - 100: %+v", it)
		}
	}
}

func TestHardeningIRLoopAndDecreasesSoundness(t *testing.T) {
	// Decreasing loop update must NOT assume i >= 0.
	fwDownLoop := `package main

fn downLoop(n: int) -> int requires n >= 0 {
	for i := 0; i < n; i-- {
		invariant i >= 0
	}
	return n
}
`
	rep, err := VerifySource([]byte(fwDownLoop), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource downLoop: %v", err)
	}
	for _, it := range rep.Items {
		if it.Kind == "loop_invariant" && it.Name == "downLoop" && it.Status == ProofProved {
			t.Fatalf("downLoop with i-- must NOT prove i >= 0: %+v", it)
		}
	}

	// Mutated measure variable must fail closed.
	fwMutDec := `package main

fn mutDec(n: int) -> int requires n >= 0 decreases n {
	if n <= 0 {
		return 0
	}
	n = n + 10
	return mutDec(n - 1)
}
`
	rep2, err := VerifySource([]byte(fwMutDec), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource mutDec: %v", err)
	}
	for _, it := range rep2.Items {
		if it.Kind == "termination" && it.Name == "mutDec" && it.Status == ProofProved {
			t.Fatalf("mutDec must NOT prove termination when n is mutated: %+v", it)
		}
	}

	// Unsigned subtraction without proving n >= 1 must fail closed.
	fwUnsigned := `package main

fn underflowDec(n: uint) -> uint decreases n {
	return underflowDec(n - 1)
}
`
	rep3, err := VerifySource([]byte(fwUnsigned), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource underflowDec: %v", err)
	}
	for _, it := range rep3.Items {
		if it.Kind == "termination" && it.Name == "underflowDec" && it.Status == ProofProved {
			t.Fatalf("underflowDec must NOT prove termination without guarding against unsigned underflow: %+v", it)
		}
	}

	// Mutual recursion cycle with decreases must emit ProofRuntime, never silently prove/skip.
	fwMutual := `package main

fn evenRec(n: int) -> int requires n >= 0 decreases n {
	if n <= 0 {
		return 1
	}
	return oddRec(n - 1)
}

fn oddRec(n: int) -> int requires n >= 0 decreases n {
	if n <= 0 {
		return 0
	}
	return evenRec(n - 1)
}
`
	rep4, err := VerifySource([]byte(fwMutual), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource mutual: %v", err)
	}
	sawMutual := false
	for _, it := range rep4.Items {
		if it.Kind == "termination" && it.Name == "evenRec" {
			sawMutual = true
			if it.Status != ProofRuntime {
				t.Fatalf("expected mutual recursion termination to be ProofRuntime, got %+v", it)
			}
		}
	}
	if !sawMutual {
		t.Fatalf("expected termination item for mutually recursive evenRec, got %s", rep4.FormatSummary())
	}
}

func TestHardeningUnmodeledConstructsAndSelfRefBinding(t *testing.T) {
	// switch statement inside ensures function must fail closed to ProofRuntime.
	fwSwitch := `package main

fn withSwitch(x: int) -> int requires x >= 0 ensures result >= 0 {
	switch x {
	case 0:
		return -1
	}
	return x
}
`
	rep, err := VerifySource([]byte(fwSwitch), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource switch: %v", err)
	}
	for _, it := range rep.Items {
		if it.Kind == "ensures" && it.Name == "withSwitch" && it.Status == ProofProved {
			t.Fatalf("withSwitch must NOT be proved with unmodeled switch: %+v", it)
		}
	}

	// Self-referential binding `let n = n + 1` must NOT create UNSAT domain.
	fwSelfRef := `package main

fn selfRef(n: int) -> int requires n >= 0 ensures result >= 1000 {
	let n = n + 1
	return n
}
`
	rep2, err := VerifySource([]byte(fwSelfRef), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource selfRef: %v", err)
	}
	for _, it := range rep2.Items {
		if it.Kind == "ensures" && it.Name == "selfRef" && it.Status == ProofProved {
			t.Fatalf("selfRef must NOT be vacuously proved due to UNSAT self-reference: %+v", it)
		}
	}

	// Self-referential callee binding `let n = inc(n)` must NOT create UNSAT domain.
	fwSelfCall := `package main

fn inc(x: int) -> int requires x >= 0 ensures result >= x + 1 {
	return x + 1
}

fn caller(n: int) -> int requires n >= 0 ensures result >= 1000 {
	let n = inc(n)
	return n
}
`
	rep3, err := VerifySource([]byte(fwSelfCall), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource selfCall: %v", err)
	}
	for _, it := range rep3.Items {
		if it.Kind == "ensures" && it.Name == "caller" && it.Status == ProofProved {
			t.Fatalf("caller with self-referential callee binding must NOT be vacuously proved: %+v", it)
		}
	}

	// Pointer dereference write must fail closed.
	fwPtr := `package main

fn ptrWrite(x: int) -> int requires x >= 10 ensures result >= 10 {
	p := &x
	*p = -5
	return x
}
`
	rep4, err := VerifySource([]byte(fwPtr), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource ptrWrite: %v", err)
	}
	for _, it := range rep4.Items {
		if it.Kind == "ensures" && it.Name == "ptrWrite" && it.Status == ProofProved {
			t.Fatalf("ptrWrite must NOT be proved with pointer deref write/&: %+v", it)
		}
	}
}

func TestHardeningCheckedOverflowMath(t *testing.T) {
	if _, ok := checkedNeg64(math.MinInt64); ok {
		t.Fatal("expected checkedNeg64(MinInt64) to report overflow")
	}
	if _, ok := checkedAdd64(math.MaxInt64, 1); ok {
		t.Fatal("expected checkedAdd64 overflow")
	}
	if _, ok := checkedSub64(math.MinInt64, 1); ok {
		t.Fatal("expected checkedSub64 overflow")
	}
	if _, ok := checkedMul64(math.MaxInt64, 2); ok {
		t.Fatal("expected checkedMul64 overflow")
	}
	// Polynomial discriminant overflow must NOT falsely prove non-negativity.
	p := intPoly{terms: map[string]int64{
		"x^2": 1,
		"x":   math.MaxInt64 / 2,
		"":    1,
	}}
	if _, ok := p.isNonNegOverZ(); ok {
		t.Fatal("large discriminant polynomial must NOT falsely prove >= 0 via int64 overflow")
	}
}

func TestHardeningLockOrderingSelfAndTransitive(t *testing.T) {
	// Direct self-call on a single locked function must be Disproved (non-reentrant mutex).
	fwSelf := `package main

locked fn selfDeadlock() {
	selfDeadlock()
}
`
	rep, err := VerifySource([]byte(fwSelf), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource selfDeadlock: %v", err)
	}
	var sawDisproved bool
	for _, it := range rep.Items {
		if it.Kind == "lock-order" && it.Status == ProofDisproved {
			sawDisproved = true
		}
	}
	if !sawDisproved {
		t.Fatalf("expected direct locked self-call to be disproved, got:\n%s", rep.FormatSummary())
	}

	// Transitive cycle through unlocked helper must be Disproved.
	fwTrans := `package main

locked fn lockA() {
	helper()
}

fn helper() {
	lockB()
}

locked fn lockB() {
	lockA()
}
`
	rep2, err := VerifySource([]byte(fwTrans), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource transitive lock: %v", err)
	}
	sawDisproved = false
	for _, it := range rep2.Items {
		if it.Kind == "lock-order" && it.Status == ProofDisproved {
			sawDisproved = true
		}
	}
	if !sawDisproved {
		t.Fatalf("expected transitive lock-order cycle to be disproved, got:\n%s", rep2.FormatSummary())
	}
}

func TestHardeningExternalProverOutputByFormat(t *testing.T) {
	// Fake prover named "my-z3-wrapper" returns "sat" even when invoked via `by lean`.
	tmpDir := t.TempDir()
	fakeZ3 := filepath.Join(tmpDir, "z3-fake")
	if err := os.WriteFile(fakeZ3, []byte("#!/bin/sh\necho sat\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake z3: %v", err)
	}
	fw := `package main

theorem t(x: int) proves x > 0 by lean
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{ProverCmd: fakeZ3})
	if err != nil {
		t.Fatalf("VerifySource fake z3: %v", err)
	}
	for _, it := range rep.Items {
		if it.Kind == "theorem" && it.Name == "t" {
			if it.Status != ProofDisproved {
				t.Fatalf("expected SMT 'sat' output to be ProofDisproved (never ProofProved), got %+v", it)
			}
		}
	}
}

func TestHardeningBVDivRemShiftAndLiteralRange(t *testing.T) {
	// Division by zero / MinInt8 / -1 / shift overflow.
	treeDiv, nodeDiv, langDiv, srcDiv := parseExprForBVTest(t, "x / y")
	defer treeDiv.Release()
	obsDiv := CheckExprOverflow(nodeDiv, []proofParam{{name: "x", typ: "int8"}, {name: "y", typ: "int8"}}, newBoundsDomain(), langDiv, srcDiv)
	if len(obsDiv) != 1 || obsDiv[0].ProvenNoOverflow || obsDiv[0].Kind != "div" {
		t.Fatalf("expected div overflow/zero obligation, got %+v", obsDiv)
	}

	treeShl, nodeShl, langShl, srcShl := parseExprForBVTest(t, "x << y")
	defer treeShl.Release()
	obsShl := CheckExprOverflow(nodeShl, []proofParam{{name: "x", typ: "int8"}, {name: "y", typ: "int8"}}, newBoundsDomain(), langShl, srcShl)
	if len(obsShl) != 1 || obsShl[0].ProvenNoOverflow || obsShl[0].Kind != "shl" {
		t.Fatalf("expected shl obligation, got %+v", obsShl)
	}

	// Out-of-range literal in signed int8 must NOT wrap silently.
	treeLit, nodeLit, langLit, srcLit := parseExprForBVTest(t, "x == 128")
	defer treeLit.Release()
	w8s, _ := LookupIntWidth("int8")
	smt := ExprToSMTLIB2BV(nodeLit, map[string]IntWidth{"x": w8s}, 8, langLit, srcLit)
	if !strings.Contains(smt, "overflow_literal") {
		t.Fatalf("expected out-of-range int8 literal 128 to be flagged, got %q", smt)
	}

	// Mixed-width boolean expression must stop inferOperandWidth at &&.
	treeMix, nodeMix, langMix, srcMix := parseExprForBVTest(t, "x > 0 && y > 0")
	defer treeMix.Release()
	w16u, _ := LookupIntWidth("uint16")
	smtMix := ExprToSMTLIB2BV(nodeMix, map[string]IntWidth{"x": w8s, "y": w16u}, 64, langMix, srcMix)
	if !strings.Contains(smtMix, "(bvsgt x (_ bv0 8))") || !strings.Contains(smtMix, "(bvugt y (_ bv0 16))") {
		t.Fatalf("expected separate widths across &&, got %q", smtMix)
	}
}

func TestHardeningTCBBlankImportCollisionAndEffects(t *testing.T) {
	fw := `package main
//go:linkname foo bar
import (
	"os"
	_ "example.com/fake/os"
	"plugin"
	"database/sql"
	"crypto/tls"
	"net/textproto"
)
func f() {
	_ = os.Open("/tmp/x")
	_ = http.Head("https://example.com")
	_ = f"{os.ReadFile(\"/tmp/y\")}"
}
`
	rep, err := BuildTCBReport([]byte(fw), nil, "unbounded-Z", 0)
	if err != nil {
		t.Fatalf("BuildTCBReport: %v", err)
	}
	cats := map[string]bool{}
	for _, e := range rep.Effects {
		cats[e.Category] = true
	}
	for _, want := range []string{"linkname", "filesystem", "plugin", "database", "network"} {
		if !cats[want] {
			t.Errorf("missing TCB effect category %q in %+v", want, rep.Effects)
		}
	}
}

func TestHardeningExportLean4AndSMTHonesty(t *testing.T) {
	got := exportLeanExpr(`!a && b != "x && y" && c == 1`)
	if strings.Contains(got, "!") || !strings.Contains(got, "¬a") || !strings.Contains(got, `"x && y"`) || !strings.Contains(got, "≠") {
		t.Fatalf("unexpected exportLeanExpr output: %q", got)
	}

	fw := `package main

fn add(a: int, b: int) -> int requires a >= 0 ensures result >= 0 {
	return a + b
}

struct Positive {
	v: int where v > 0
}
`
	arts, err := ExportAllProofArtifacts([]byte(fw), DefaultProofExportOptions())
	if err != nil {
		t.Fatalf("ExportAllProofArtifacts: %v", err)
	}
	var sawFn, sawStruct bool
	for _, a := range arts {
		if a.Kind == "fn_contract" {
			sawFn = true
			if !strings.Contains(a.Lean4, "sorry") || !strings.Contains(a.Lean4, "not encoded") {
				t.Fatalf("expected honest Lean4 stub note, got:\n%s", a.Lean4)
			}
			if !strings.Contains(a.SMT2, "(assert (= result (+ a b)))") {
				t.Fatalf("expected single-return body equation in SMT2 export, got:\n%s", a.SMT2)
			}
		}
		if a.Kind == "struct_invariant" {
			sawStruct = true
			if !strings.Contains(a.SMT2, "unconstrained fields") {
				t.Fatalf("expected honest struct invariant SMT2 note, got:\n%s", a.SMT2)
			}
		}
	}
	if !sawFn || !sawStruct {
		t.Fatalf("missing exported artifacts: sawFn=%v sawStruct=%v", sawFn, sawStruct)
	}
}
