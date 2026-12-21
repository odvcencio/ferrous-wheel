package ferrouswheel

import (
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

func parseExprForBVTest(t *testing.T, expr string) (*gotreesitter.Tree, *gotreesitter.Node, *gotreesitter.Language, []byte) {
	t.Helper()
	src := []byte("package main\nvar _ = " + expr + "\n")
	lang, err := getFWLanguage()
	if err != nil {
		t.Fatalf("getFWLanguage: %v", err)
	}
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var found *gotreesitter.Node
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || found != nil {
			return
		}
		if n.Type(lang) == "var_spec" {
			found = n.ChildByFieldName("value", lang)
			if found != nil && found.Type(lang) == "expression_list" && found.NamedChildCount() > 0 {
				found = found.NamedChild(0)
			}
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(tree.RootNode())
	if found == nil {
		tree.Release()
		t.Fatalf("could not find expr node for %q", expr)
	}
	return tree, found, lang, src
}

func TestLookupIntWidth(t *testing.T) {
	cases := []struct {
		name   string
		bits   int
		signed bool
		smt    string
		lean   string
	}{
		{"int8", 8, true, "(_ BitVec 8)", "Int8"},
		{"int16", 16, true, "(_ BitVec 16)", "Int16"},
		{"int32", 32, true, "(_ BitVec 32)", "Int32"},
		{"rune", 32, true, "(_ BitVec 32)", "Int32"},
		{"int64", 64, true, "(_ BitVec 64)", "Int64"},
		{"int", 64, true, "(_ BitVec 64)", "Int64"},
		{"uint8", 8, false, "(_ BitVec 8)", "UInt8"},
		{"byte", 8, false, "(_ BitVec 8)", "UInt8"},
		{"uint16", 16, false, "(_ BitVec 16)", "UInt16"},
		{"uint32", 32, false, "(_ BitVec 32)", "UInt32"},
		{"uint64", 64, false, "(_ BitVec 64)", "UInt64"},
		{"uint", 64, false, "(_ BitVec 64)", "UInt64"},
		{"uintptr", 64, false, "(_ BitVec 64)", "UInt64"},
	}
	for _, tc := range cases {
		w, ok := LookupIntWidth(tc.name)
		if !ok || w.Bits != tc.bits || w.Signed != tc.signed || w.SMTType() != tc.smt || w.LeanType() != tc.lean {
			t.Errorf("LookupIntWidth(%q) = %+v (ok=%v, smt=%s, lean=%s)", tc.name, w, ok, w.SMTType(), w.LeanType())
		}
	}
	if _, ok := LookupIntWidth("float64"); ok {
		t.Fatal("expected float64 to not match IntWidth")
	}
}

func TestOverflowDetectionAndSafeBounds(t *testing.T) {
	// Classic Rattle/C trap: x > 0 => x + 1 > 0 overflows at MaxInt
	tree, node, lang, src := parseExprForBVTest(t, "x + 1")
	defer tree.Release()

	domUnbounded := newBoundsDomain()
	domUnbounded.addDiff(boundsZeroNode, "x", -1) // x >= 1
	obs := CheckExprOverflow(node, []proofParam{{name: "x", typ: "int8"}}, domUnbounded, lang, src)
	if len(obs) != 1 || obs[0].ProvenNoOverflow {
		t.Fatalf("expected int8 x+1 overflow risk, got %+v", obs)
	}
	if !strings.Contains(obs[0].Counterexample, "127") {
		t.Fatalf("expected MaxInt8=127 counterexample, got %q", obs[0].Counterexample)
	}

	// Bounded safe: 0 <= x <= 100 => x + 1 fits in int8
	domSafe := newBoundsDomain()
	domSafe.addDiff(boundsZeroNode, "x", 0)
	domSafe.addDiff("x", boundsZeroNode, 100)
	obsSafe := CheckExprOverflow(node, []proofParam{{name: "x", typ: "int8"}}, domSafe, lang, src)
	if len(obsSafe) != 1 || !obsSafe[0].ProvenNoOverflow {
		t.Fatalf("expected int8 x+1 safe for [0,100], got %+v", obsSafe)
	}

	// Signed int64 multiplication overflow vs safe small square
	treeMul, nodeMul, langMul, srcMul := parseExprForBVTest(t, "x * x")
	defer treeMul.Release()
	obsMul := CheckExprOverflow(nodeMul, []proofParam{{name: "x", typ: "int64"}}, newBoundsDomain(), langMul, srcMul)
	if len(obsMul) != 1 || obsMul[0].ProvenNoOverflow {
		t.Fatalf("expected unbounded int64 x*x overflow risk, got %+v", obsMul)
	}
	domSmall := newBoundsDomain()
	domSmall.addDiff(boundsZeroNode, "x", 0)
	domSmall.addDiff("x", boundsZeroNode, 10)
	obsMulSafe := CheckExprOverflow(nodeMul, []proofParam{{name: "x", typ: "int64"}}, domSmall, langMul, srcMul)
	if len(obsMulSafe) != 1 || !obsMulSafe[0].ProvenNoOverflow {
		t.Fatalf("expected int64 x*x safe for [0,10], got %+v", obsMulSafe)
	}
}

func TestBVExprToSMTLIB2SignedAndUnsigned(t *testing.T) {
	tree1, n1, lang1, src1 := parseExprForBVTest(t, "x + 1 > 0")
	defer tree1.Release()
	w8s, _ := LookupIntWidth("int8")
	gotSigned := ExprToSMTLIB2BV(n1, map[string]IntWidth{"x": w8s}, 8, lang1, src1)
	if gotSigned != "(bvsgt (bvadd x (_ bv1 8)) (_ bv0 8))" {
		t.Fatalf("signed BV mismatch: got %q", gotSigned)
	}

	w16u, _ := LookupIntWidth("uint16")
	gotUnsigned := ExprToSMTLIB2BV(n1, map[string]IntWidth{"x": w16u}, 16, lang1, src1)
	if gotUnsigned != "(bvugt (bvadd x (_ bv1 16)) (_ bv0 16))" {
		t.Fatalf("unsigned BV mismatch: got %q", gotUnsigned)
	}

	report := FormatOverflowModeReport([]OverflowObligation{
		{Kind: "add", Expr: "x + 1", Line: 4, SideCondition: "no_overflow_add_int8(x, 1)", Counterexample: "x=127"},
	}, OverflowBV64)
	if !strings.Contains(report, "bv64") || !strings.Contains(report, "x=127") {
		t.Fatalf("unexpected report:\n%s", report)
	}
}

func TestBVDivRemSMTLIB2SignedAndUnsigned(t *testing.T) {
	treeDiv, nDiv, langDiv, srcDiv := parseExprForBVTest(t, "x / y")
	defer treeDiv.Release()
	w8s, _ := LookupIntWidth("int8")
	w8u, _ := LookupIntWidth("uint8")
	if got := ExprToSMTLIB2BV(nDiv, map[string]IntWidth{"x": w8s, "y": w8s}, 8, langDiv, srcDiv); got != "(bvsdiv x y)" {
		t.Fatalf("signed div = %q, want (bvsdiv x y)", got)
	}
	if got := ExprToSMTLIB2BV(nDiv, map[string]IntWidth{"x": w8u, "y": w8u}, 8, langDiv, srcDiv); got != "(bvudiv x y)" {
		t.Fatalf("unsigned div = %q, want (bvudiv x y)", got)
	}

	treeMod, nMod, langMod, srcMod := parseExprForBVTest(t, "x % y")
	defer treeMod.Release()
	if got := ExprToSMTLIB2BV(nMod, map[string]IntWidth{"x": w8s, "y": w8s}, 8, langMod, srcMod); got != "(bvsrem x y)" {
		t.Fatalf("signed rem = %q, want (bvsrem x y)", got)
	}
	if got := ExprToSMTLIB2BV(nMod, map[string]IntWidth{"x": w8u, "y": w8u}, 8, langMod, srcMod); got != "(bvurem x y)" {
		t.Fatalf("unsigned rem = %q, want (bvurem x y)", got)
	}
}
