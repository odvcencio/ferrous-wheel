package ferrouswheel

import (
	"bytes"
	"os"
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammargen"
)

func TestGeneratedGrammarKeepsBinaryConditionInsideTernary(t *testing.T) {
	lang, err := GenerateLanguage(Grammar())
	if err != nil {
		t.Fatalf("generate grammar: %v", err)
	}
	src := []byte("package main\nfunc f(value int) { let result = value > 0 ? value : 1 }\n")
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil {
		t.Fatalf("parse ternary: %v", err)
	}
	if tree == nil || tree.RootNode() == nil || tree.RootNode().HasError() {
		t.Fatal("ternary source produced an invalid syntax tree")
	}
	var ternary *gotreesitter.Node
	var visit func(*gotreesitter.Node)
	visit = func(node *gotreesitter.Node) {
		if node == nil {
			return
		}
		if node.Type(lang) == "ternary_expression" {
			ternary = node
		}
		for i := 0; i < node.ChildCount(); i++ {
			visit(node.Child(i))
		}
	}
	visit(tree.RootNode())
	if ternary == nil || ternary.Text(src) != "value > 0 ? value : 1" {
		t.Fatalf("ternary must enclose the comparison: %s", tree.RootNode().SExpr(lang))
	}
	condition := ternary.ChildByFieldName("condition", lang)
	if condition == nil || condition.Type(lang) != "binary_expression" || condition.Text(src) != "value > 0" {
		t.Fatalf("ternary condition must be value > 0: %s", tree.RootNode().SExpr(lang))
	}
}

func TestTrackedGrammarBlobRecognizesCurrentLoggingSyntax(t *testing.T) {
	blob, err := os.ReadFile("grammar.bin")
	if err != nil {
		t.Fatalf("read grammar.bin: %v", err)
	}
	lang, err := gotreesitter.LoadLanguage(blob)
	if err != nil {
		t.Fatalf("load grammar.bin: %v", err)
	}
	src := []byte("package main\nfunc f() { debug \"checking\" }\n")
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil {
		t.Fatalf("parse current logging syntax: %v", err)
	}
	if tree == nil || tree.RootNode() == nil || tree.RootNode().HasError() || !strings.Contains(tree.RootNode().SExpr(lang), "log_statement") {
		t.Fatal("grammar.bin does not parse current logging syntax")
	}
}

func TestEmbeddedGrammarMatchesCurrentSource(t *testing.T) {
	generated, err := grammargen.Generate(Grammar())
	if err != nil {
		t.Fatalf("generate grammar: %v", err)
	}
	if !bytes.Equal(generated, fwGrammarBlob) {
		t.Fatal("embedded grammar differs from Grammar(); run go generate .")
	}
	lang, err := GetFWLanguage()
	if err != nil {
		t.Fatalf("load embedded grammar: %v", err)
	}
	if lang.Name != "ferrous_wheel" || !lang.CompatibleWithRuntime() {
		t.Fatalf("embedded grammar has unexpected identity: name %q, ABI %d", lang.Name, lang.Version())
	}
}

func TestEmbeddedGrammarRejectsCorruptData(t *testing.T) {
	corrupt := append([]byte(nil), fwGrammarBlob...)
	corrupt[len(corrupt)/2] ^= 1
	_, err := loadVerifiedFWLanguage(corrupt)
	if err == nil || !strings.Contains(err.Error(), "embedded grammar checksum mismatch") {
		t.Fatalf("corrupt grammar error = %v", err)
	}
}

func TestHighlightsQueryCompilesStrictly(t *testing.T) {
	lang, err := GetFWLanguage()
	if err != nil {
		t.Fatalf("GetFWLanguage: %v", err)
	}
	scm, err := os.ReadFile("highlights.scm")
	if err != nil {
		t.Fatalf("read highlights.scm: %v", err)
	}
	if _, err := gotreesitter.NewQueryWithOptions(string(scm), lang, gotreesitter.WithStrictPatternValidation()); err != nil {
		t.Fatalf("strict query validation failed for highlights.scm: %v", err)
	}
}

func TestHighlightsQueryMatchesScriptingSyntax(t *testing.T) {
	lang, err := GetFWLanguage()
	if err != nil {
		t.Fatalf("GetFWLanguage: %v", err)
	}
	scm, err := os.ReadFile("highlights.scm")
	if err != nil {
		t.Fatalf("read highlights.scm: %v", err)
	}
	q, err := gotreesitter.NewQueryWithOptions(string(scm), lang, gotreesitter.WithStrictPatternValidation())
	if err != nil {
		t.Fatalf("compile query: %v", err)
	}
	src := []byte(`#!/usr/bin/env ferrous-wheel
flags! {
	dry_run: bool = false, short: "n", "preview"
}
schema! {
	table users {
		id: int, pk
		name: string
	}
}
struct Port {
	Number: int where Number > 0
	invariant Number <= 65535
}
fn add(a: int, b: int) -> int
	requires a >= 0 && b >= 0
	ensures result >= a
{
	return a + b
}
theorem add_comm(a: int, b: int) proves a + b == b + a by algebra
component Badge(label: string) => gsx` + "`<span>{label}</span>`" + `
fn greet(name: string = "world") -> string => f"hello {name}"
memo fn fib(n: int) -> int => n < 2 ? n : fib(n - 1) + fib(n - 2)
cached(ttl: 30s, singleflight) fn load(k: string) -> string => k
let mut xs = [1, 2, 3]
let { host, port: pt } = cfg
let [head, ...rest] = xs
let m = map{"ok": true}
let sq = map{n: n * n for n in 1..=4}
let par = parallel(2) [x * 2 for i, x in xs if x > 1]
let (a, b) = concurrent(greet("a"), greet("b"))
let buf = 64KB
let d = 250ms
let re = r` + "`^hello\\s+(?P<who>\\w+)$`" + `
let q = sql` + "`SELECT id, name FROM users WHERE id = {1}`" + `
let sh = selena` + "`material Base { param tint: color surface(geo) -> color { return tint } }`" + `
let kn = elio` + "`@workgroup(64) kernel k(gid: global_invocation_id) { let i = gid.x; }`" + `
let out = $` + "`echo {host}`" + `?
let ok = 2 in 1..=5
let missing = 9 !in 1..=5
if let Some(v) = opt { _ = v }
guard let cleaned = trim(host) where cleaned != "" else return
let n = parse("x") or err => { return 0 }
info "status", s: color.green("ok")
`)
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer tree.Release()
	if tree.RootNode().HasError() {
		t.Fatalf("unexpected parse error: %s", tree.RootNode().SExpr(lang))
	}
	matches := q.ExecuteNode(tree.RootNode(), lang, src)
	captured := make(map[string]int)
	for _, m := range matches {
		for _, cap := range m.Captures {
			captured[cap.Name]++
		}
	}
	for _, want := range []string{"comment", "keyword", "function", "variable.parameter", "variable.definition", "property", "string.special", "operator", "function.builtin", "number"} {
		if captured[want] == 0 {
			t.Errorf("expected capture %q to match scripting sample, got %+v", want, captured)
		}
	}
}

func TestInjectionsQueryCompilesStrictly(t *testing.T) {
	lang, err := GetFWLanguage()
	if err != nil {
		t.Fatalf("GetFWLanguage: %v", err)
	}
	scm, err := os.ReadFile("injections.scm")
	if err != nil {
		t.Fatalf("read injections.scm: %v", err)
	}
	if _, err := gotreesitter.NewQueryWithOptions(string(scm), lang, gotreesitter.WithStrictPatternValidation()); err != nil {
		t.Fatalf("strict query validation failed for injections.scm: %v", err)
	}
}
