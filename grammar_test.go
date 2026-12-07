package ferrouswheel

import (
	"fmt"
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammargen"
)

var fwLang *gotreesitter.Language

func getFWLang(t *testing.T) *gotreesitter.Language {
	t.Helper()
	if fwLang != nil {
		return fwLang
	}
	lang, err := GenerateLanguage(Grammar())
	if err != nil {
		t.Fatalf("GenerateLanguage(Grammar): %v", err)
	}
	fwLang = lang
	return lang
}

func parseFW(t *testing.T, input string) string {
	t.Helper()
	lang := getFWLang(t)
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if tree == nil {
		t.Fatal("Parse returned nil tree")
	}
	root := tree.RootNode()
	if root == nil {
		t.Fatal("Root node is nil")
	}
	return root.SExpr(lang)
}

func TestGoCompat(t *testing.T) {
	samples := []struct {
		name  string
		input string
	}{
		{
			"package_only",
			"package main\n",
		},
		{
			"hello_world",
			`package main

func main() {
	fmt.Println("hi")
}
`,
		},
		{
			"var_decl",
			`package main

var x int = 1
`,
		},
		{
			"if_else",
			`package main

func f() {
	if x > 0 {
		return
	} else {
		x = 0
	}
}
`,
		},
		{
			"for_loop",
			`package main

func f() {
	for i := 0; i < 10; i++ {
		_ = i
	}
}
`,
		},
	}
	for _, tt := range samples {
		t.Run(tt.name, func(t *testing.T) {
			sexp := parseFW(t, tt.input)
			t.Logf("SExpr: %s", sexp)
			if strings.Contains(sexp, "ERROR") {
				t.Errorf("pure Go should parse clean, got ERROR in: %s", sexp)
			}
		})
	}
}

func TestEnum(t *testing.T) {
	sexp := parseFW(t, `package main
enum Color {
	Red,
	Green,
	Blue(int),
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "enum_declaration") {
		t.Error("expected enum_declaration")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestEnumSimple(t *testing.T) {
	sexp := parseFW(t, `package main
enum Direction {
	North,
	South,
	East,
	West,
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "enum_declaration") {
		t.Error("expected enum_declaration")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestEnumGeneric(t *testing.T) {
	sexp := parseFW(t, `package main
enum Option[T any] {
	Some(T),
	None,
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "enum_declaration") {
		t.Error("expected enum_declaration")
	}
	if !strings.Contains(sexp, "type_parameter_list") {
		t.Error("expected type_parameter_list")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestLet(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	let x = 42
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "let_declaration") {
		t.Error("expected let_declaration")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLetMut(t *testing.T) {
	sexpr := parseFW(t, `package main
func main() {
	let mut x = 1
}
`)
	if !strings.Contains(sexpr, "let_declaration") {
		t.Error("expected let_declaration node")
	}
	if !strings.Contains(sexpr, `"mut"`) {
		t.Error("expected mut keyword in parse tree")
	}
}

func TestParseLetMutMulti(t *testing.T) {
	sexpr := parseFW(t, `package main
func main() {
	let mut (a, b) = f()
}
`)
	if !strings.Contains(sexpr, "let_multi_declaration") {
		t.Error("expected let_multi_declaration node")
	}
	if !strings.Contains(sexpr, `"mut"`) {
		t.Error("expected mut keyword in parse tree")
	}
}

func TestParseLetImmutableStillWorks(t *testing.T) {
	sexpr := parseFW(t, `package main
func main() {
	let x = 1
}
`)
	if !strings.Contains(sexpr, "let_declaration") {
		t.Error("expected let_declaration node")
	}
}

func TestMatch(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := match val {
		1 => "one",
		2 => "two",
	}
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "match_expression") {
		t.Error("expected match_expression")
	}
}

func TestNullCoalesce(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := val ?? "default"
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "null_coalesce") {
		t.Error("expected null_coalesce")
	}
}

func TestLambda(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	f := fn(x) x
	_ = f
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "lambda_expression") {
		t.Error("expected lambda_expression")
	}
}

func TestDeriveGenericType(t *testing.T) {
	sexp := parseFW(t, `package main
type Box[T comparable] struct {
	Value T
}
derive Equal for Box[T]
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "derive_declaration") {
		t.Error("expected derive_declaration")
	}
	if !strings.Contains(sexp, "generic_type") {
		t.Error("expected generic_type")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestImplGenericType(t *testing.T) {
	sexp := parseFW(t, `package main
type Box[T any] struct {
	Value T
}
impl Box[T] {
	func Get() T { return self.Value }
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "impl_block") {
		t.Error("expected impl_block")
	}
	if !strings.Contains(sexp, "generic_type") {
		t.Error("expected generic_type")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestLambdaMultiParam(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	add := fn(x, y) x
	_ = add
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "lambda_expression") {
		t.Error("expected lambda_expression")
	}
	if !strings.Contains(sexp, "lambda_params") {
		t.Error("expected lambda_params")
	}
}

func TestErrorPropagation(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := try doSomething()
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "error_propagation") {
		t.Error("expected error_propagation")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestSafeNavigation(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := obj?.name
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "safe_navigation") {
		t.Error("expected safe_navigation")
	}
}

func TestLambdaBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	greet := fn(name) {
		fmt.Println(name)
	}
	_ = greet
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "lambda_expression") {
		t.Error("expected lambda_expression")
	}
}

func TestLambdaBinaryExpr(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	double := fn(x) x * 2
	_ = double
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "lambda_expression") {
		t.Error("expected lambda_expression")
	}
	// The body of the lambda should be a binary_expression, not just an identifier
	if !strings.Contains(sexp, "binary_expression") {
		t.Errorf("expected binary_expression in lambda body, body should capture 'x * 2' not just 'x'")
	}
}

// --- Feature 1: Ternary Operator ---

func TestTernaryExpression(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := true ? 1 : 0
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "ternary_expression") {
		t.Error("expected ternary_expression")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestTernaryNested(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := a ? b : c ? d : e
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "ternary_expression") {
		t.Error("expected ternary_expression")
	}
}

// --- Feature 3: Let Multi-Declaration ---

func TestLetMultiDeclaration(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	let (a, b) = getPair()
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "let_multi_declaration") {
		t.Error("expected let_multi_declaration")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestLetMultiThreeVars(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	let (x, y, z) = getTriple()
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "let_multi_declaration") {
		t.Error("expected let_multi_declaration")
	}
}

// --- Feature 4: Match Guards ---

func TestMatchGuard(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := match val {
		n if n > 0 => "positive",
		n if n < 0 => "negative",
		0 => "zero",
	}
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "match_expression") {
		t.Error("expected match_expression")
	}
	if !strings.Contains(sexp, "match_arm") {
		t.Error("expected match_arm")
	}
}

// === New Feature Parse Tests ===

func TestDerive(t *testing.T) {
	sexp := parseFW(t, `package main
derive Stringer for Color
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "derive_declaration") {
		t.Error("expected derive_declaration")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestDeriveJSON(t *testing.T) {
	sexp := parseFW(t, `package main
derive JSON for Config
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "derive_declaration") {
		t.Error("expected derive_declaration")
	}
}

func TestDeriveEqual(t *testing.T) {
	sexp := parseFW(t, `package main
derive Equal for Point
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "derive_declaration") {
		t.Error("expected derive_declaration")
	}
}

func TestIfLet(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	if let x = getValue() {
		_ = x
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "if_let_statement") {
		t.Error("expected if_let_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestIfLetElse(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	if let x = getValue() {
		_ = x
	} else {
		panic("nil")
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "if_let_statement") {
		t.Error("expected if_let_statement")
	}
}

func TestForIn(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	for v in items {
		_ = v
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "for_in_statement") {
		t.Error("expected for_in_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestForInRange(t *testing.T) {
	// Note: spaces around ".." are required to avoid Go float literal conflict
	sexp := parseFW(t, `package main
func f() {
	for i in 0 .. 10 {
		_ = i
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "for_in_statement") {
		t.Error("expected for_in_statement")
	}
	if !strings.Contains(sexp, "range_expression") {
		t.Error("expected range_expression")
	}
}

func TestForInIndex(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	for i, v in items {
		_ = i
		_ = v
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "for_in_index_statement") {
		t.Error("expected for_in_index_statement")
	}
}

func TestFString(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := f"hello {name}"
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "fstring") {
		t.Error("expected fstring")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestGuard(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	guard x > 0 else {
		return
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "guard_statement") {
		t.Error("expected guard_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestDeferError(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	defer! f.Close()
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "defer_error") {
		t.Error("expected defer_error")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestImplBlock(t *testing.T) {
	sexp := parseFW(t, `package main
impl Point {
	func Area() int {
		return 0
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "impl_block") {
		t.Error("expected impl_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestUnless(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	unless x > 0 {
		return
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "unless_statement") {
		t.Error("expected unless_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestUntil(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	until x > 10 {
		x = x + 1
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "until_statement") {
		t.Error("expected until_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestRepeat(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	repeat 5 {
		fmt.Println("hi")
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "repeat_statement") {
		t.Error("expected repeat_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestListComprehension(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := [x for x in items]
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "list_comprehension") {
		t.Error("expected list_comprehension")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestListComprehensionFilter(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := [x for x in items if x > 0]
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "list_comprehension") {
		t.Error("expected list_comprehension")
	}
}

func TestSwap(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	swap(a, b)
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "swap_statement") {
		t.Error("expected swap_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestDeriveInFunction(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	derive Stringer for Color
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "derive_declaration") {
		t.Error("expected derive_declaration in function body")
	}
}

// =============================================
// TYPE ANNOTATION PARSE TESTS
// =============================================

func TestAnnotatedLetParsesCorrectly(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"let with type", "package main\nfunc f() {\n\tlet x: int = 42\n}\n", "(let_declaration (identifier) (type_identifier)"},
		{"let without type", "package main\nfunc f() {\n\tlet x = 42\n}\n", "let_declaration"},
		{"lambda typed params", "package main\nfunc f() {\n\tf := fn(x: int, y: int) x + y\n\t_ = f\n}\n", "lambda_typed_param"},
		{"lambda return type", "package main\nfunc f() {\n\tf := fn(x: int) -> int { return x }\n\t_ = f\n}\n", "(lambda_expression (lambda_params (lambda_typed_param"},
		{"lambda untyped", "package main\nfunc f() {\n\tf := fn(x) x * 2\n\t_ = f\n}\n", "lambda_expression"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sexpr := parseFW(t, tt.input)
			if !strings.Contains(sexpr, tt.want) {
				t.Errorf("parse of %q missing %q in:\n%s", tt.input, tt.want, sexpr)
			}
		})
	}
}

// =============================================
// LOW-LEVEL MEMORY MANAGEMENT PARSE TESTS
// =============================================

func TestArenaBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	arena scratch {
		x := 1
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "arena_block") {
		t.Error("expected arena_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestArenaBlockWithSize(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	arena scratch 1024 {
		x := 1
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "arena_block") {
		t.Error("expected arena_block with size")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestPinStatement(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	pin data
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "pin_statement") {
		t.Error("expected pin_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestUnpinStatement(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	unpin data
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "unpin_statement") {
		t.Error("expected unpin_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestUnsafeCast(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := unsafe cast(s, int)
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "unsafe_cast") {
		t.Error("expected unsafe_cast")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestMmapBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	mmap file "data.bin" as data int {
		_ = data
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "mmap_block") {
		t.Error("expected mmap_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestMmapWritableBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	mmap file "data.bin" writable as data []byte {
		_ = data
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "mmap_block") {
		t.Error("expected mmap_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestPackedAnnotation(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	packed let x = 1
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "packed_annotation") {
		t.Error("expected packed_annotation")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestVectorizeStatement(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	vectorize for v in items {
		_ = v
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "vectorize_statement") {
		t.Error("expected vectorize_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

// =============================================
// CONCURRENCY PARSE TESTS
// =============================================

func TestSelectBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	select! {
		msg from inbox => process(msg),
		timeout 5 => log(x),
		default => noop(),
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "select_block") {
		t.Error("expected select_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestFanOutBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	fan out workers, 10 {
		doWork()
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "fan_out_block") {
		t.Error("expected fan_out_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestFanInExpression(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	merged := fan in [ch1, ch2, ch3]
	_ = merged
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "fan_in_expression") {
		t.Error("expected fan_in_expression")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestPipelineExpression(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	x := data |> transform
	_ = x
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "pipeline_expression") {
		t.Error("expected pipeline_expression")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestConcurrentBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	concurrent {
		fetch("url1")
		fetch("url2")
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "concurrent_block") {
		t.Error("expected concurrent_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestThrottleBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	throttle 100 {
		doWork()
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "throttle_block") {
		t.Error("expected throttle_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestRetryBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	retry 3 {
		doWork()
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "retry_block") {
		t.Error("expected retry_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestBreakerBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	breaker "myservice" {
		callService()
	}
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "breaker_block") {
		t.Error("expected breaker_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

// =============================================
// LOG LEVEL STATEMENT PARSE TESTS
// =============================================

func TestParseLogInfo(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	info "user registered", user_id: id, email: email
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_statement") {
		t.Error("expected log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogTrace(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	trace "parser state", node: n, depth: d
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_statement") {
		t.Error("expected log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogFatal(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	fatal "config missing", path: configPath
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_statement") {
		t.Error("expected log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogBareIdentifiers(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	info "registered", user_id, email
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_statement") {
		t.Error("expected log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogNoAttrs(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	info "started"
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_statement") {
		t.Error("expected log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogFString(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	info f"processed {n} items", count: n
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_statement") {
		t.Error("expected log_statement")
	}
	if !strings.Contains(sexp, "fstring") {
		t.Error("expected fstring node in log message")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogAllLevels(t *testing.T) {
	for _, level := range []string{"trace", "debug", "info", "warn", "error", "fatal"} {
		t.Run(level, func(t *testing.T) {
			sexp := parseFW(t, fmt.Sprintf(`package main
func f() {
    %s "msg"
}
`, level))
			if !strings.Contains(sexp, "log_statement") {
				t.Error("expected log_statement")
			}
			if strings.Contains(sexp, "ERROR") {
				t.Errorf("ERROR: %s", sexp)
			}
		})
	}
}

// =============================================
// POSTFIX ? ERROR PROPAGATION PARSE TESTS
// =============================================

func TestParsePostfixTry(t *testing.T) {
	sexpr := parseFW(t, `package main

import "os"

func main() error {
	let f = os.Open("test")?
	_ = f
	return nil
}
`)
	if !strings.Contains(sexpr, "postfix_try") {
		t.Error("expected postfix_try node in parse tree")
	}
}

func TestParsePostfixTryChained(t *testing.T) {
	// Two distinct postfix ? operators in the same block.
	// foo()? and bar()? each produce one postfix_try node.
	sexpr := parseFW(t, `package main

func main() error {
	let x = foo()?
	let y = bar()?
	_ = x
	_ = y
	return nil
}
`)
	count := strings.Count(sexpr, "postfix_try")
	if count < 2 {
		t.Errorf("expected 2 postfix_try nodes, got %d", count)
	}
}

func TestParseNullCoalesceStillWorks(t *testing.T) {
	sexpr := parseFW(t, `package main

func main() {
	let x = a ?? b
	_ = x
}
`)
	if !strings.Contains(sexpr, "null_coalesce") {
		t.Error("?? should still parse as null_coalesce")
	}
}

func TestParsePostfixTryWithSafeNav(t *testing.T) {
	sexpr := parseFW(t, `package main

func main() error {
	let x = obj?.field?
	_ = x
	return nil
}
`)
	if !strings.Contains(sexpr, "postfix_try") {
		t.Error("expected postfix_try wrapping safe_navigation")
	}
	if !strings.Contains(sexpr, "safe_navigation") {
		t.Error("expected safe_navigation inside postfix_try")
	}
}

func TestParseWithBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    with request_id: rid, tenant: t {
        info "handling"
    }
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_with_block") {
		t.Error("expected log_with_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseWithBlockBareIdents(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    with service, env {
        info "boot"
    }
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_with_block") {
		t.Error("expected log_with_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseTimeBlock(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    time "deploy" {
        info "starting"
    }
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_time_block") {
		t.Error("expected log_time_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseTimeBlockWithAttrs(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    time "query", sql: stmt {
        fetch()
    }
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_time_block") {
		t.Error("expected log_time_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseNestedTimeBlocks(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    time "outer" {
        time "inner" {
            work()
        }
    }
}
`)
	t.Logf("SExpr: %s", sexp)
	if strings.Count(sexp, "log_time_block") != 2 {
		t.Error("expected two nested log_time_blocks")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseWithNestedTime(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    with request_id: rid {
        time "handle" {
            info "done"
        }
    }
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_with_block") {
		t.Error("expected log_with_block")
	}
	if !strings.Contains(sexp, "log_time_block") {
		t.Error("expected log_time_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogConfig(t *testing.T) {
	sexp := parseFW(t, `package main

log.config!(level: .info, time: .relative, format: .pretty)

func f() {}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_config") {
		t.Error("expected log_config")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseLogConfigPartial(t *testing.T) {
	sexp := parseFW(t, `package main

log.config!(level: .debug)

func f() {}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "log_config") {
		t.Error("expected log_config")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseColorExpression(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    info f"deployed to {color.cyan(env)}", version: color.green(v)
}
`)
	t.Logf("SExpr: %s", sexp)
	if !strings.Contains(sexp, "color_call") {
		t.Error("expected color_call")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseColorNested(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
    info "status", label: color.bold(color.red(msg))
}
`)
	t.Logf("SExpr: %s", sexp)
	if strings.Count(sexp, "color_call") < 2 {
		t.Error("expected nested color_calls")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseGoTimeUsage(t *testing.T) {
	sexp := parseFW(t, `package main
import "time"
func f() {
	t := time.Now()
	_ = t
}
`)
	t.Logf("SExpr: %s", sexp)
	if strings.Contains(sexp, "log_time_block") {
		t.Error("time.Now() should NOT produce log_time_block")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseGoErrorType(t *testing.T) {
	sexp := parseFW(t, `package main
func f() error {
	return nil
}
`)
	t.Logf("SExpr: %s", sexp)
	if strings.Contains(sexp, "log_statement") {
		t.Error("error return type should NOT produce log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestParseGoInfoVariable(t *testing.T) {
	sexp := parseFW(t, `package main
func f() {
	info := getInfo()
	_ = info
}
`)
	t.Logf("SExpr: %s", sexp)
	// info := is a short var declaration, should NOT be a log_statement
	if strings.Contains(sexp, "log_statement") {
		t.Error("info := should NOT produce log_statement")
	}
	if strings.Contains(sexp, "ERROR") {
		t.Errorf("ERROR: %s", sexp)
	}
}

func TestGrammarGenerationReport(t *testing.T) {
	g := Grammar()
	valWarnings := grammargen.Validate(g)
	report, err := grammargen.GenerateWithReport(g)
	if err != nil {
		t.Fatalf("GenerateWithReport: %v", err)
	}
	if report.Language == nil {
		t.Fatal("nil language")
	}
	glrCount := 0
	for _, c := range report.Conflicts {
		if c.Resolution == "GLR" {
			glrCount++
			t.Logf("GLR conflict: state=%d lookahead=%d kind=%v merged=%v", c.State, c.LookaheadSym, c.Kind, c.IsMergedState)
		}
	}
	t.Logf("States=%d Symbols=%d Tokens=%d TotalConflicts=%d GLR=%d ValidateWarnings=%v ReportWarnings=%v",
		report.StateCount, report.SymbolCount, report.TokenCount, len(report.Conflicts), glrCount, valWarnings, report.Warnings)
	if glrCount != 0 {
		t.Fatalf("expected 0 GLR conflicts, got %d", glrCount)
	}
	if len(valWarnings) > 1 {
		t.Fatalf("unexpected grammar validation warnings: %v", valWarnings)
	}
}

func TestParseScriptingErgonomics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "shebang_and_script_statements",
			src:  "#!/usr/bin/env ferrous-wheel\nlet name = \"world\"\nlet nums = [1, 2, 3]\nprintln(nums)\n",
			want: []string{"shebang", "let_declaration", "list_literal"},
		},
		{
			name: "fn_declarations_and_named_args",
			src: `#!/usr/bin/env ferrous-wheel
fn add(a: int, b: int = 10) -> int => a + b
fn main {
	let res = add(1, b: 2)
	let f0 = fn() 42
	let f1 = fn(x) => x * 2
	let f2 = fn(x: int) -> int => x + 1
}
`,
			want: []string{"fn_declaration", "fn_typed_param", "named_argument", "lambda_expression"},
		},
		{
			name: "collections_and_comprehensions",
			src: `package main
func f() {
	let empty = []
	let xs = [1, 2, 3,]
	let m0 = map{}
	let m1 = map{"a": 1, "b": 2}
	let idx = [i + v for i, v in xs if i > 0]
}
`,
			want: []string{"list_literal", "map_literal", "map_literal_entry", "list_comprehension"},
		},
		{
			name: "range_inclusive_and_in_precedence",
			src: `package main
func f() {
	for i in 0..=10 {}
	let ok = flag && x + 1 in 0..n-1
	let ok2 = y in [1, 2, 3]
}
`,
			want: []string{
				"(in_expression (binary_expression (identifier) (int_literal)) (range_expression (int_literal) (binary_expression (identifier) (int_literal))))",
			},
		},
		{
			name: "error_or_and_destructuring",
			src: `package main
func f() {
	let p = parse(s) or 8080
	let d = read() or err => { warn("bad"); return err }
	let { host, port: pt } = cfg
	let [head, ...tail] = items
}
`,
			want: []string{"error_or_expression", "error_or_handler", "let_struct_declaration", "let_slice_declaration"},
		},
		{
			name: "fstrings_rich",
			src:  "package main\nfunc f() {\n\tlet a = f\"hi \\\"world\\\" {{literal}} {x ?? \"anon\"}\"\n\tlet b = f`line1\nline2 {a}`\n}\n",
			want: []string{"fstring"},
		},
		{
			name: "match_newline_arms",
			src: `package main
func f(x int) string {
	return match x {
		1 => "one"
		2 => "two"
		_ => "other"
	}
}
`,
			want: []string{"match_expression", "match_arm"},
		},
		{
			name: "color_non_reserved",
			src: `package main
func f() {
	let color = "red"
	let red = 1
	let bold = color.red(color)
}
`,
			want: []string{"let_declaration", "color_call"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sexp := parseFW(t, tc.src)
			t.Logf("SExpr: %s", sexp)
			if strings.Contains(sexp, "ERROR") || strings.Contains(sexp, "MISSING") {
				t.Fatalf("unexpected parse error in %s: %s", tc.name, sexp)
			}
			for _, w := range tc.want {
				if !strings.Contains(sexp, w) {
					t.Errorf("expected %q in SExpr: %s", w, sexp)
				}
			}
		})
	}
}
