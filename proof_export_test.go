package ferrouswheel

import (
	"strings"
	"testing"
)

func TestExportAllProofArtifacts(t *testing.T) {
	fw := `package main

theorem nonneg_sq(x: int) proves x*x >= 0 by algebra

fn addPos(x: int8, y: int8) -> int8 requires x > 0 requires y > 0 ensures result > x {
	return x + y
}

struct Account {
	balance: uint16 where balance >= 0
	limit: uint16
	invariant balance <= limit
}

impl Account {
	fn debit(self, amt: uint16) -> uint16 requires amt > 0 ensures result >= 0 {
		return self.balance - amt
	}
}
`
	arts, err := ExportAllProofArtifacts([]byte(fw), DefaultProofExportOptions())
	if err != nil {
		t.Fatalf("ExportAllProofArtifacts: %v", err)
	}
	byKind := map[string][]ProofArtifact{}
	seenNames := map[string]bool{}
	for _, a := range arts {
		if seenNames[a.Name] {
			t.Fatalf("duplicate artifact name %q", a.Name)
		}
		seenNames[a.Name] = true
		byKind[a.Kind] = append(byKind[a.Kind], a)
	}
	if len(byKind["theorem"]) != 1 {
		t.Fatalf("expected 1 theorem artifact, got %d", len(byKind["theorem"]))
	}
	if len(byKind["fn_contract"]) != 2 {
		t.Fatalf("expected 2 fn_contract artifacts (addPos + Account.debit), got %d (%+v)", len(byKind["fn_contract"]), byKind["fn_contract"])
	}
	if len(byKind["struct_invariant"]) != 1 {
		t.Fatalf("expected 1 struct_invariant artifact, got %d", len(byKind["struct_invariant"]))
	}

	fnArt := byKind["fn_contract"][0]
	if !strings.Contains(fnArt.Lean4, "theorem fn") && !strings.Contains(fnArt.Lean4, "theorem addPos_contract") {
		t.Fatalf("unexpected Lean4 fn contract:\n%s", fnArt.Lean4)
	}
	if !strings.Contains(fnArt.SMT2, "(declare-const x Int)") || !strings.Contains(fnArt.SMT2, "unbounded-Z") {
		t.Fatalf("unexpected Int SMT2:\n%s", fnArt.SMT2)
	}
	if !strings.Contains(fnArt.SMT2BV, "(_ BitVec 8)") || !strings.Contains(fnArt.SMT2BV, "bvsgt") || !strings.Contains(fnArt.SMT2BV, "QF_BV") {
		t.Fatalf("unexpected BV SMT2:\n%s", fnArt.SMT2BV)
	}

	stArt := byKind["struct_invariant"][0]
	if !strings.Contains(stArt.Lean4, "def Valid_Account") {
		t.Fatalf("unexpected Lean4 struct invariant:\n%s", stArt.Lean4)
	}
	if !strings.Contains(stArt.SMT2, "(declare-const balance Int)") || !strings.Contains(stArt.SMT2, "(assert (not (and") {
		t.Fatalf("unexpected SMT2 struct invariant:\n%s", stArt.SMT2)
	}
	if !strings.Contains(stArt.SMT2BV, "(_ BitVec 16)") || !strings.Contains(stArt.SMT2BV, "bvule") {
		t.Fatalf("unexpected BV SMT2 struct invariant:\n%s", stArt.SMT2BV)
	}
}
