package ferrouswheel

import (
	"go/types"
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

func parseFrontierFW(t *testing.T, src string) (*gotreesitter.Tree, *gotreesitter.Language) {
	t.Helper()
	lang, err := getFWLanguage()
	if err != nil {
		t.Fatalf("getFWLanguage: %v", err)
	}
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	t.Cleanup(tree.Release)
	return tree, lang
}

func resolveFrontierExpr(t *testing.T, env *TypeEnv, src, expr string) Type {
	t.Helper()
	tree, lang := parseFrontierFW(t, src)
	idx := strings.LastIndex(src, expr)
	if idx < 0 {
		t.Fatalf("expression %q not found in source:\n%s", expr, src)
	}
	node := tree.RootNode().NamedDescendantForByteRange(uint32(idx), uint32(idx+len(expr)))
	if node == nil {
		t.Fatalf("no CST node found for %q", expr)
	}
	typ, err := env.ResolveAt(tree.RootNode(), node, lang, []byte(src))
	if err != nil {
		t.Fatalf("ResolveAt(%q) node=%s: %v", expr, node.Type(lang), err)
	}
	return typ
}

func TestFrontierEmbeddedStructPromotionAndShadowing(t *testing.T) {
	src := `package main

type Root struct {
	ID    int
	Label string
}

func (r Root) GetID() int {
	return r.ID
}

func (r Root) Describe() string {
	return r.Label
}

type Base struct {
	Root
	Name  string
	Label bool
}

func (b *Base) Describe() int {
	return 1
}

func (b Base) GetName() string {
	return b.Name
}

type Admin struct {
	*Base
	Role string
	ID   string
}

func (a Admin) GetRole() string {
	return a.Role
}

func demo(a Admin) {
	_ = a.Base
	_ = a.Role
	_ = a.Name
	_ = a.Label
	_ = a.ID
	_ = a.GetRole()
	_ = a.GetName()
	_ = a.GetID()
	_ = a.Describe()
}
`
	env, err := CollectTypes([]byte(src))
	if err != nil {
		t.Fatalf("CollectTypes: %v", err)
	}

	adminSt, err := env.LookupStruct("Admin")
	if err != nil {
		t.Fatalf("LookupStruct(Admin): %v", err)
	}
	if len(adminSt.Embedded) != 1 || adminSt.Embedded[0] != "Base" {
		t.Fatalf("Admin.Embedded = %v, want [Base]", adminSt.Embedded)
	}
	if got := adminSt.Fields["Base"].String(); got != "*Base" {
		t.Fatalf("Admin.Fields[Base] = %s, want *Base", got)
	}

	allFields := env.AllStructFields(adminSt)
	wantFields := map[string]string{
		"Base":  "*Base",
		"Role":  "string",
		"ID":    "string", // Admin shadows Root.ID (int)
		"Name":  "string", // promoted from Base
		"Label": "bool",   // Base shadows Root.Label (string)
		"Root":  "Root",   // promoted embedded field name from Base
	}
	for field, want := range wantFields {
		got, ok := allFields[field]
		if !ok {
			t.Errorf("AllStructFields missing %q (got %v)", field, allFields)
			continue
		}
		if got.String() != want {
			t.Errorf("AllStructFields[%q] = %s, want %s", field, got, want)
		}
	}

	allMethods := env.AllStructMethods(adminSt)
	wantMethods := map[string]string{
		"GetRole":  "func() string",
		"GetName":  "func() string",
		"GetID":    "func() int",
		"Describe": "func() int", // Base shadows Root.Describe() string
	}
	for method, want := range wantMethods {
		got, ok := allMethods[method]
		if !ok {
			t.Errorf("AllStructMethods missing %q (got %v)", method, allMethods)
			continue
		}
		if got.String() != want {
			t.Errorf("AllStructMethods[%q] = %s, want %s", method, got, want)
		}
	}

	// Verify selector resolution through ResolveAt
	for _, tc := range []struct {
		expr string
		want string
	}{
		{"a.Base", "*Base"},
		{"a.Role", "string"},
		{"a.Name", "string"},
		{"a.Label", "bool"},
		{"a.ID", "string"},
		{"a.GetRole()", "string"},
		{"a.GetName()", "string"},
		{"a.GetID()", "int"},
		{"a.Describe()", "int"},
	} {
		got := resolveFrontierExpr(t, env, src, tc.expr)
		if got.String() != tc.want {
			t.Errorf("%s = %s, want %s", tc.expr, got, tc.want)
		}
	}
}

func TestFrontierEmbeddedStructCycleSafety(t *testing.T) {
	env := NewTypeEnv()
	a := &StructType{
		Name:     "A",
		Fields:   map[string]Type{"aField": Primitive("int")},
		Embedded: []string{"*B"},
	}
	b := &StructType{
		Name:     "B",
		Fields:   map[string]Type{"bField": Primitive("string")},
		Embedded: []string{"*A"},
	}
	self := &StructType{
		Name:     "Node",
		Fields:   map[string]Type{"val": Primitive("bool")},
		Embedded: []string{"*Node"},
	}
	env.RegisterStruct("A", a)
	env.RegisterStruct("B", b)
	env.RegisterStruct("Node", self)
	env.RegisterFunc("A.Foo", &FuncType{Results: []Type{Primitive("int")}})
	env.RegisterFunc("B.Bar", &FuncType{Results: []Type{Primitive("string")}})

	fieldsA := env.AllStructFields(a)
	if fieldsA["aField"].String() != "int" || fieldsA["bField"].String() != "string" {
		t.Fatalf("cyclic AllStructFields(A) = %v", fieldsA)
	}
	methodsA := env.AllStructMethods(a)
	if methodsA["Foo"].String() != "func() int" || methodsA["Bar"].String() != "func() string" {
		t.Fatalf("cyclic AllStructMethods(A) = %v", methodsA)
	}
	fieldsSelf := env.AllStructFields(self)
	if fieldsSelf["val"].String() != "bool" {
		t.Fatalf("self-embedded AllStructFields(Node) = %v", fieldsSelf)
	}
	if _, err := env.ResolveFieldAccess(a, "bField"); err != nil {
		t.Fatalf("ResolveFieldAccess(A, bField): %v", err)
	}
	if got := env.AllStructFields(nil); len(got) != 0 {
		t.Fatalf("AllStructFields(nil) = %v, want empty", got)
	}
	if got := env.AllStructMethods(nil); len(got) != 0 {
		t.Fatalf("AllStructMethods(nil) = %v, want empty", got)
	}
}

func TestFrontierEmbeddedImportedStruct(t *testing.T) {
	// Build a realistic imported Go package using go/types directly to test
	// embedded field tracking, method promotion, and pkg-qualified embedding.
	pkg := types.NewPackage("example.test/base", "base")
	baseName := types.NewTypeName(0, pkg, "Base", nil)
	baseNamed := types.NewNamed(baseName, types.NewStruct([]*types.Var{
		types.NewField(0, pkg, "ID", types.Typ[types.Int], false),
	}, nil), nil)
	baseSig := types.NewSignatureType(types.NewVar(0, pkg, "b", baseNamed), nil, nil, nil,
		types.NewTuple(types.NewVar(0, pkg, "", types.Typ[types.String])), false)
	baseNamed.AddMethod(types.NewFunc(0, pkg, "Tag", baseSig))
	pkg.Scope().Insert(baseName)

	childName := types.NewTypeName(0, pkg, "Child", nil)
	types.NewNamed(childName, types.NewStruct([]*types.Var{
		types.NewField(0, pkg, "Base", baseNamed, true), // embedded!
		types.NewField(0, pkg, "Extra", types.Typ[types.Bool], false),
	}, nil), nil)
	pkg.Scope().Insert(childName)

	scope := buildImportScope(pkg)
	childType := scope.Types["Child"].(*NamedType)
	childSt := childType.Underlying.(*StructType)
	if len(childSt.Embedded) != 1 || childSt.Embedded[0] != "Base" {
		t.Fatalf("imported Child.Embedded = %v, want [Base]", childSt.Embedded)
	}

	env := NewTypeEnv()
	env.imports["base"] = scope

	src := `package main

type Wrapper struct {
	*base.Child
	Local int
}

func inspect(w Wrapper) {
	_ = w.Child
	_ = w.Extra
	_ = w.ID
	_ = w.Tag()
	_ = w.Local
}
`
	collected, err := CollectTypes([]byte(src))
	if err != nil {
		t.Fatalf("CollectTypes: %v", err)
	}
	collected.imports["base"] = scope
	collected.bindNamedTypes()

	wrapperSt, err := collected.LookupStruct("Wrapper")
	if err != nil {
		t.Fatalf("LookupStruct(Wrapper): %v", err)
	}
	if len(wrapperSt.Embedded) != 1 || wrapperSt.Embedded[0] != "base.Child" {
		t.Fatalf("Wrapper.Embedded = %v, want [base.Child]", wrapperSt.Embedded)
	}

	for _, tc := range []struct {
		expr string
		want string
	}{
		{"w.Child", "*base.Child"},
		{"w.Extra", "bool"},
		{"w.ID", "int"},
		{"w.Tag()", "string"},
		{"w.Local", "int"},
	} {
		got := resolveFrontierExpr(t, collected, src, tc.expr)
		if got.String() != tc.want {
			t.Errorf("%s = %s, want %s", tc.expr, got, tc.want)
		}
	}

	// Also verify aliased import scope preserves Embedded and TypeParams
	aliased := importScopeWithAlias(scope, "base", "b")
	aliasedChild := aliased.Types["Child"].(*NamedType).Underlying.(*StructType)
	if len(aliasedChild.Embedded) != 1 || aliasedChild.Embedded[0] != "Base" {
		t.Fatalf("aliased Child.Embedded = %v, want [Base]", aliasedChild.Embedded)
	}
}

func TestFrontierSubstituteTypeParamsDoesNotMutate(t *testing.T) {
	tParam := &TypeParamType{Name: "T"}
	uNamed := &NamedType{Name: "U"}
	pkgT := &NamedType{Pkg: "other", Name: "T"}
	fn := &FuncType{
		TypeParams: []string{"T", "U"},
		Params: []Type{
			&PointerType{Elem: tParam},
			&SliceType{Elem: uNamed},
			&MapType{Key: uNamed, Value: tParam},
			&ChanType{Elem: tParam, Dir: ChanRecv},
			pkgT,
		},
		Results: []Type{
			&TupleType{Elems: []Type{tParam, &GenericType{Name: "Pair", TypeParams: []Type{uNamed, tParam}}}},
		},
	}

	subst := map[string]Type{
		"T": Primitive("string"),
		"U": Primitive("int"),
	}
	got := SubstituteTypeParams(fn, subst).(*FuncType)

	if len(got.TypeParams) != 0 {
		t.Fatalf("substituted FuncType.TypeParams = %v, want empty", got.TypeParams)
	}
	if got.Params[0].String() != "*string" {
		t.Errorf("Params[0] = %s, want *string", got.Params[0])
	}
	if got.Params[1].String() != "[]int" {
		t.Errorf("Params[1] = %s, want []int", got.Params[1])
	}
	if got.Params[2].String() != "map[int]string" {
		t.Errorf("Params[2] = %s, want map[int]string", got.Params[2])
	}
	if got.Params[3].String() != "<-chan string" {
		t.Errorf("Params[3] = %s, want <-chan string", got.Params[3])
	}
	if got.Params[4].String() != "other.T" {
		t.Errorf("Params[4] = %s, want other.T (pkg-qualified must not substitute)", got.Params[4])
	}
	if got.Results[0].String() != "(string, Pair[int, string])" {
		t.Errorf("Results[0] = %s, want (string, Pair[int, string])", got.Results[0])
	}

	// Ensure original FuncType was NOT mutated
	if len(fn.TypeParams) != 2 {
		t.Errorf("original TypeParams mutated: %v", fn.TypeParams)
	}
	if fn.Params[0].String() != "*T" {
		t.Errorf("original Params[0] mutated: %s", fn.Params[0])
	}
	if fn.Results[0].String() != "(T, Pair[U, T])" {
		t.Errorf("original Results[0] mutated: %s", fn.Results[0])
	}
}

func TestFrontierGenericStructsAndMethods(t *testing.T) {
	src := `package main

type Box[T any] struct {
	Value T
}

func (b *Box[T]) Set(v T) {
	b.Value = v
}

struct Pair[A any, B any] {
	First: A
	Second: B
}

impl Box[T] {
	fn Get(self) -> T {
		return self.Value
	}
}

type Wrap[U any] struct {
	Box[U]
	Tag string
}

func use(b Box[string], p Pair[int, string], w Wrap[float64]) {
	_ = b.Value
	_ = b.Get()
	_ = b.Set
	_ = p.First
	_ = p.Second
	_ = w.Value
	_ = w.Get()
	_ = w.Tag
}
`
	env, err := CollectTypes([]byte(src))
	if err != nil {
		t.Fatalf("CollectTypes: %v", err)
	}

	boxSt, err := env.LookupStruct("Box")
	if err != nil {
		t.Fatalf("LookupStruct(Box): %v", err)
	}
	if len(boxSt.TypeParams) != 1 || boxSt.TypeParams[0] != "T" {
		t.Fatalf("Box.TypeParams = %v, want [T]", boxSt.TypeParams)
	}

	pairSt, err := env.LookupStruct("Pair")
	if err != nil {
		t.Fatalf("LookupStruct(Pair): %v", err)
	}
	if len(pairSt.TypeParams) != 2 || pairSt.TypeParams[0] != "A" || pairSt.TypeParams[1] != "B" {
		t.Fatalf("Pair.TypeParams = %v, want [A B]", pairSt.TypeParams)
	}

	getFn, err := env.LookupFunc("Box.Get")
	if err != nil {
		t.Fatalf("LookupFunc(Box.Get): %v", err)
	}
	if len(getFn.TypeParams) != 1 || getFn.TypeParams[0] != "T" {
		t.Fatalf("Box.Get.TypeParams = %v, want [T]", getFn.TypeParams)
	}

	for _, tc := range []struct {
		expr string
		want string
	}{
		{"b.Value", "string"},
		{"b.Get()", "string"},
		{"b.Set", "func(string)"},
		{"p.First", "int"},
		{"p.Second", "string"},
		{"w.Value", "float64"},
		{"w.Get()", "float64"},
		{"w.Tag", "string"},
	} {
		got := resolveFrontierExpr(t, env, src, tc.expr)
		if got.String() != tc.want {
			t.Errorf("%s = %s, want %s", tc.expr, got, tc.want)
		}
	}
}

func TestFrontierGenericFunctionCalls(t *testing.T) {
	src := `package main

fn Identity[T any](x: T) -> T {
	return x
}

func PickSecond[A any, B any](a A, b B) B {
	return b
}

func First[T any](items []T) T {
	return items[0]
}

func MapKeys[K comparable, V any](m map[K]V) []K {
	return nil
}

func demo(nums []int, scores map[string]int) {
	_ = Identity[string]("hi")
	_ = Identity(42)
	_ = Identity("hello")
	_ = PickSecond[int, string](1, "two")
	_ = PickSecond(1, true)
	_ = First(nums)
	_ = MapKeys(scores)
}
`
	env, err := CollectTypes([]byte(src))
	if err != nil {
		t.Fatalf("CollectTypes: %v", err)
	}

	idFn, err := env.LookupFunc("Identity")
	if err != nil {
		t.Fatalf("LookupFunc(Identity): %v", err)
	}
	if len(idFn.TypeParams) != 1 || idFn.TypeParams[0] != "T" {
		t.Fatalf("Identity.TypeParams = %v, want [T]", idFn.TypeParams)
	}

	for _, tc := range []struct {
		expr string
		want string
	}{
		{`Identity[string]("hi")`, "string"},
		{`Identity(42)`, "int"},
		{`Identity("hello")`, "string"},
		{`PickSecond[int, string](1, "two")`, "string"},
		{`PickSecond(1, true)`, "bool"},
		{`First(nums)`, "int"},
		{`MapKeys(scores)`, "[]string"},
	} {
		got := resolveFrontierExpr(t, env, src, tc.expr)
		if got.String() != tc.want {
			t.Errorf("%s = %s, want %s", tc.expr, got, tc.want)
		}
	}
}

func TestFrontierInterfacesDefinedTypesAndAliases(t *testing.T) {
	src := `package main

import "io"

type ReadWriter interface {
	Reader
	Writer
	Flush() error
}

type Reader interface {
	Read(p []byte) (int, error)
}

type Writer interface {
	Write(p []byte) (n int, err error)
	Flush() string
}

type MyIO interface {
	io.Reader
	Reset()
}

type MyReader = io.Reader

type MyMap map[string]int

type Handler func(int) error

type CycA interface {
	CycB
	FromA() int
}

type CycB interface {
	CycA
	FromB() string
}

func demo(rw ReadWriter, mio MyIO, mr MyReader, m MyMap, h Handler, ca CycA) {
	_ = rw.Read
	_ = rw.Write
	_ = rw.Flush
	_ = mio.Read
	_ = mio.Reset
	_ = mr.Read
	_ = m["k"]
	_ = h(7)
	_ = ca.FromA()
	_ = ca.FromB()
}
`
	env, err := CollectTypes([]byte(src))
	if err != nil {
		t.Fatalf("CollectTypes: %v", err)
	}
	if err := env.LoadCollectedImports(""); err != nil {
		t.Fatalf("LoadCollectedImports: %v", err)
	}

	// Verify ReadWriter direct method shadows embedded Writer.Flush
	rwNT, err := env.LookupType("ReadWriter")
	if err != nil {
		t.Fatalf("LookupType(ReadWriter): %v", err)
	}
	rwIface := rwNT.Underlying.(*InterfaceType)
	if got := rwIface.Methods["Flush"].String(); got != "func() error" {
		t.Fatalf("ReadWriter.Flush = %s, want func() error", got)
	}
	if got := rwIface.Methods["Read"].String(); got != "func([]byte) (int, error)" {
		t.Fatalf("ReadWriter.Read = %s, want func([]byte) (int, error)", got)
	}
	if got := rwIface.Methods["Write"].String(); got != "func([]byte) (int, error)" {
		t.Fatalf("ReadWriter.Write = %s, want func([]byte) (int, error)", got)
	}

	for _, tc := range []struct {
		expr string
		want string
	}{
		{"rw.Read", "func([]byte) (int, error)"},
		{"rw.Write", "func([]byte) (int, error)"},
		{"rw.Flush", "func() error"},
		{"mio.Read", "func([]byte) (int, error)"},
		{"mio.Reset", "func()"},
		{"mr.Read", "func([]byte) (int, error)"},
		{`m["k"]`, "int"},
		{"h(7)", "error"},
		{"ca.FromA()", "int"},
		{"ca.FromB()", "string"},
	} {
		got := resolveFrontierExpr(t, env, src, tc.expr)
		if got.String() != tc.want {
			t.Errorf("%s = %s, want %s", tc.expr, got, tc.want)
		}
	}

	// Also verify type conversion on Handler still yields Handler (not error)
	convSrc := `package main
type Handler func(int) error
func wrap() {
	_ = Handler(nil)
}
`
	convEnv, err := CollectTypes([]byte(convSrc))
	if err != nil {
		t.Fatalf("CollectTypes(conv): %v", err)
	}
	got := resolveFrontierExpr(t, convEnv, convSrc, "Handler(nil)")
	if got.String() != "Handler" {
		t.Errorf("Handler(nil) = %s, want Handler", got)
	}
}
