package ferrouswheel

import (
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

func parseFirstFnSpecForIR(t *testing.T, src string) (*gotreesitter.Tree, *gotreesitter.Language, *fnContractSpec) {
	t.Helper()
	lang, err := getFWLanguage()
	if err != nil {
		t.Fatalf("getFWLanguage: %v", err)
	}
	tree, err := gotreesitter.NewParser(lang).Parse([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	root := tree.RootNode()
	if root.HasError() {
		tree.Release()
		t.Fatalf("parse errors in:\n%s", src)
	}
	var fnNode *gotreesitter.Node
	var find func(n *gotreesitter.Node)
	find = func(n *gotreesitter.Node) {
		if n == nil || fnNode != nil {
			return
		}
		if n.Type(lang) == "fn_declaration" {
			fnNode = n
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			find(n.NamedChild(i))
		}
	}
	find(root)
	if fnNode == nil {
		tree.Release()
		t.Fatalf("no fn_declaration found")
	}
	sp := &fnContractSpec{
		name:    string([]byte(src)[fnNode.ChildByFieldName("name", lang).StartByte():fnNode.ChildByFieldName("name", lang).EndByte()]),
		node:    fnNode,
		params:  extractProofParams(fnNode.ChildByFieldName("parameters", lang), lang, []byte(src)),
		body:    fnNode.ChildByFieldName("body", lang),
		retName: extractFirstReturnName(fnNode, lang, []byte(src)),
	}
	if cn := fnNode.ChildByFieldName("contract", lang); cn != nil {
		for i := 0; i < int(cn.NamedChildCount()); i++ {
			cl := cn.NamedChild(i)
			cond := cl.ChildByFieldName("cond", lang)
			if cond == nil {
				continue
			}
			switch cl.Type(lang) {
			case "requires_clause":
				sp.requires = append(sp.requires, cond)
			case "ensures_clause":
				sp.ensures = append(sp.ensures, cond)
			}
		}
	}
	return tree, lang, sp
}

func TestIRMultiBranchPhiAndEnsures(t *testing.T) {
	fw := `package main

fn bump(a: int, c: bool) -> int ensures result >= a {
	x := a
	if c {
		x = x + 1
	} else {
		x = x + 2
	}
	return x
}
`
	tree, lang, sp := parseFirstFnSpecForIR(t, fw)
	defer tree.Release()

	irFn, err := LowerFnToIR(sp, lang, []byte(fw))
	if err != nil {
		t.Fatalf("LowerFnToIR: %v", err)
	}
	formatted := irFn.FormatIR()
	if !strings.Contains(formatted, "phi") || !strings.Contains(formatted, "x_0") {
		t.Fatalf("expected SSA versions and phi node in IR:\n%s", formatted)
	}
	if !irFn.Pure {
		t.Fatalf("expected bump to be marked pure")
	}

	item, ok := VerifyFnEnsuresViaIR(sp, sp.ensures[0], lang, []byte(fw))
	if !ok || item.Status != ProofProved {
		t.Fatalf("expected VerifyFnEnsuresViaIR to prove result >= a, got ok=%v item=%+v", ok, item)
	}
}

func TestIRLoopInvariants(t *testing.T) {
	fw := `package main

fn sumGood(n: int) -> int requires n >= 0 {
	s := 0
	for i in 0..n invariant i >= 0 {
		s = s + i
	}
	return s
}

fn sumBad(n: int) -> int requires n >= 0 {
	s := 0
	for i in 0..n invariant i > 10 {
		s = s + i
	}
	return s
}

fn goLoop(n: int) -> int requires n >= 0 {
	for i := 0; i < n; i++ {
		invariant i >= 0
	}
	return n
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource: %v", err)
	}
	byName := map[string]ProofItem{}
	for _, it := range rep.Items {
		if it.Kind == "loop_invariant" {
			byName[it.Name] = it
		}
	}
	if byName["sumGood"].Status != ProofProved {
		t.Fatalf("expected sumGood loop_invariant proved, got %+v\n%s", byName["sumGood"], rep.FormatSummary())
	}
	if byName["sumBad"].Status != ProofDisproved {
		t.Fatalf("expected sumBad loop_invariant disproved, got %+v\n%s", byName["sumBad"], rep.FormatSummary())
	}
	if byName["goLoop"].Status != ProofProved {
		t.Fatalf("expected goLoop invariant_statement proved, got %+v\n%s", byName["goLoop"], rep.FormatSummary())
	}
}

func TestIRDecreasesTermination(t *testing.T) {
	fw := `package main

fn fact(n: int) -> int requires n >= 0 decreases n {
	if n <= 1 {
		return 1
	}
	return n * fact(n - 1)
}

fn badRec(n: int) -> int requires n >= 0 decreases n {
	return badRec(n + 1)
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource: %v", err)
	}
	byName := map[string]ProofItem{}
	for _, it := range rep.Items {
		if it.Kind == "termination" {
			byName[it.Name] = it
		}
	}
	if byName["fact"].Status != ProofProved {
		t.Fatalf("expected fact termination proved, got %+v\n%s", byName["fact"], rep.FormatSummary())
	}
	if byName["badRec"].Status != ProofDisproved {
		t.Fatalf("expected badRec termination disproved, got %+v\n%s", byName["badRec"], rep.FormatSummary())
	}
}

func TestIRLoopBoundUpperCheckAndNonNegativeDecreases(t *testing.T) {
	fw := `package main

fn loopUpper(n: int) -> int requires n > 0 {
	s := 0
	for i in 0..n invariant i < n {
		s = s + i
	}
	return s
}

fn loopMutatedInvariant(n: int) -> int requires n > 0 {
	m := 5
	for i in 0..n invariant m >= 5 {
		m = m - 10
	}
	return m
}

fn unguardedDec(n: int) -> int decreases n {
	if n <= 0 {
		return 0
	}
	return unguardedDec(n - 1)
}
`
	rep, err := VerifySource([]byte(fw), VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifySource: %v", err)
	}
	for _, it := range rep.Items {
		if it.Kind == "loop_invariant" && it.Name == "loopUpper" && it.Status != ProofProved {
			t.Fatalf("expected loopUpper invariant i < n proved, got %+v", it)
		}
		if it.Kind == "loop_invariant" && it.Name == "loopMutatedInvariant" && it.Status == ProofProved {
			t.Fatalf("loopMutatedInvariant must NOT be proved when m is mutated in loop body, got %+v", it)
		}
		if it.Kind == "termination" && it.Name == "unguardedDec" && it.Status == ProofProved {
			t.Fatalf("unguardedDec must NOT prove termination without n >= 0 lower bound, got %+v", it)
		}
	}
}
