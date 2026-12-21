package ferrouswheel

import (
	"fmt"
	"go/types"
	"os"
	"path/filepath"

	"golang.org/x/tools/go/packages"
)

// LoadImports loads type information for the given import paths.
// moduleDir is the directory containing go.mod (empty for stdlib-only).
func (e *TypeEnv) LoadImports(paths []string, moduleDir string) error {
	if len(paths) == 0 {
		return nil
	}

	var otherPaths []string
	hasWeb := false
	for _, p := range paths {
		if p == "m31labs.dev/ferrous-wheel/web" {
			hasWeb = true
			continue
		}
		otherPaths = append(otherPaths, p)
	}

	registerBuiltinWeb := func() {
		scope := builtinWebImportScope()
		e.imports["web"] = scope
		if _, ok := e.importPathMap["web"]; !ok {
			e.importPathMap["web"] = "m31labs.dev/ferrous-wheel/web"
		}
		for alias, path := range e.importPathMap {
			if path == "m31labs.dev/ferrous-wheel/web" {
				if alias == "web" {
					e.imports[alias] = scope
					continue
				}
				e.imports[alias] = importScopeWithAlias(scope, "web", alias)
			}
		}
	}

	loadList := func(list []string, allowWebFallback bool) error {
		if len(list) == 0 {
			return nil
		}
		cfg := &packages.Config{
			Mode: packages.NeedTypes | packages.NeedName,
			Dir:  moduleDir,
		}
		pkgs, err := packages.Load(cfg, list...)
		if err != nil {
			if allowWebFallback {
				registerBuiltinWeb()
				return nil
			}
			return fmt.Errorf("load packages: %w", err)
		}
		for _, pkg := range pkgs {
			if len(pkg.Errors) > 0 {
				if allowWebFallback && pkg.PkgPath == "m31labs.dev/ferrous-wheel/web" {
					registerBuiltinWeb()
					continue
				}
				return fmt.Errorf("package %s: %v", pkg.PkgPath, pkg.Errors[0])
			}
			if pkg.Types == nil {
				if allowWebFallback && pkg.PkgPath == "m31labs.dev/ferrous-wheel/web" {
					registerBuiltinWeb()
				}
				continue
			}
			scope := buildImportScope(pkg.Types)
			e.imports[pkg.Name] = scope
			if _, ok := e.importPathMap[pkg.Name]; !ok {
				e.importPathMap[pkg.Name] = pkg.PkgPath
			}
			for alias, path := range e.importPathMap {
				if path == pkg.PkgPath {
					if alias == pkg.Name {
						e.imports[alias] = scope
						continue
					}
					e.imports[alias] = importScopeWithAlias(scope, pkg.Name, alias)
				}
			}
		}
		return nil
	}

	if err := loadList(otherPaths, false); err != nil {
		return err
	}
	if hasWeb {
		if moduleDir != "" {
			_ = loadList([]string{"m31labs.dev/ferrous-wheel/web"}, true)
		} else {
			registerBuiltinWeb()
		}
	}
	e.bindNamedTypes()
	return nil
}

func importScopeWithAlias(scope ImportScope, packageName, alias string) ImportScope {
	aliased := ImportScope{
		Funcs: make(map[string]*FuncType, len(scope.Funcs)),
		Types: make(map[string]Type, len(scope.Types)),
		Vars:  make(map[string]Type, len(scope.Vars)),
	}
	for name, fn := range scope.Funcs {
		aliased.Funcs[name] = importTypeWithAlias(fn, packageName, alias).(*FuncType)
	}
	for name, typ := range scope.Types {
		aliased.Types[name] = importTypeWithAlias(typ, packageName, alias)
	}
	for name, typ := range scope.Vars {
		aliased.Vars[name] = importTypeWithAlias(typ, packageName, alias)
	}
	return aliased
}

func importTypeWithAlias(typ Type, packageName, alias string) Type {
	return importTypeWithAliasVisited(typ, packageName, alias, make(map[Type]Type))
}

func importTypeWithAliasVisited(typ Type, packageName, alias string, visited map[Type]Type) Type {
	switch t := typ.(type) {
	case nil, Primitive, *UntypedConstType, *UnresolvedType, *TypeParamType:
		return typ
	case *PointerType:
		return &PointerType{Elem: importTypeWithAliasVisited(t.Elem, packageName, alias, visited)}
	case *SliceType:
		return &SliceType{Elem: importTypeWithAliasVisited(t.Elem, packageName, alias, visited)}
	case *MapType:
		return &MapType{
			Key:   importTypeWithAliasVisited(t.Key, packageName, alias, visited),
			Value: importTypeWithAliasVisited(t.Value, packageName, alias, visited),
		}
	case *ChanType:
		return &ChanType{Elem: importTypeWithAliasVisited(t.Elem, packageName, alias, visited), Dir: t.Dir}
	case *FuncType:
		if cached, ok := visited[t]; ok {
			return cached
		}
		fn := &FuncType{
			Params:  make([]Type, 0, len(t.Params)),
			Results: make([]Type, 0, len(t.Results)),
		}
		if len(t.TypeParams) > 0 {
			fn.TypeParams = append([]string(nil), t.TypeParams...)
		}
		visited[t] = fn
		for _, param := range t.Params {
			fn.Params = append(fn.Params, importTypeWithAliasVisited(param, packageName, alias, visited))
		}
		for _, result := range t.Results {
			fn.Results = append(fn.Results, importTypeWithAliasVisited(result, packageName, alias, visited))
		}
		return fn
	case *TupleType:
		elems := make([]Type, 0, len(t.Elems))
		for _, elem := range t.Elems {
			elems = append(elems, importTypeWithAliasVisited(elem, packageName, alias, visited))
		}
		return &TupleType{Elems: elems}
	case *StructType:
		if cached, ok := visited[t]; ok {
			return cached
		}
		st := &StructType{Name: t.Name, Fields: make(map[string]Type, len(t.Fields)), Comparable: t.Comparable}
		if len(t.Embedded) > 0 {
			st.Embedded = append([]string(nil), t.Embedded...)
		}
		if len(t.TypeParams) > 0 {
			st.TypeParams = append([]string(nil), t.TypeParams...)
		}
		visited[t] = st
		for name, fieldType := range t.Fields {
			st.Fields[name] = importTypeWithAliasVisited(fieldType, packageName, alias, visited)
		}
		return st
	case *InterfaceType:
		if cached, ok := visited[t]; ok {
			return cached
		}
		it := &InterfaceType{Name: t.Name, Methods: make(map[string]*FuncType, len(t.Methods))}
		visited[t] = it
		for name, method := range t.Methods {
			it.Methods[name] = importTypeWithAliasVisited(method, packageName, alias, visited).(*FuncType)
		}
		return it
	case *EnumType:
		if cached, ok := visited[t]; ok {
			return cached
		}
		en := &EnumType{Name: t.Name, Variants: make(map[string][]Type, len(t.Variants))}
		visited[t] = en
		for name, payloads := range t.Variants {
			copied := make([]Type, 0, len(payloads))
			for _, payload := range payloads {
				copied = append(copied, importTypeWithAliasVisited(payload, packageName, alias, visited))
			}
			en.Variants[name] = copied
		}
		return en
	case *GenericType:
		args := make([]Type, 0, len(t.TypeParams))
		for _, arg := range t.TypeParams {
			args = append(args, importTypeWithAliasVisited(arg, packageName, alias, visited))
		}
		return &GenericType{Name: t.Name, TypeParams: args}
	case *NamedType:
		if cached, ok := visited[t]; ok {
			return cached
		}
		pkg := t.Pkg
		if pkg == packageName {
			pkg = alias
		}
		clone := &NamedType{Pkg: pkg, Name: t.Name}
		visited[t] = clone
		if t.Underlying != nil {
			clone.Underlying = importTypeWithAliasVisited(t.Underlying, packageName, alias, visited)
		}
		if len(t.Methods) > 0 {
			clone.Methods = make(map[string]*FuncType, len(t.Methods))
			for name, method := range t.Methods {
				clone.Methods[name] = importTypeWithAliasVisited(method, packageName, alias, visited).(*FuncType)
			}
		}
		return clone
	default:
		return typ
	}
}

func buildImportScope(pkg *types.Package) ImportScope {
	scope := ImportScope{
		Funcs: make(map[string]*FuncType),
		Types: make(map[string]Type),
		Vars:  make(map[string]Type),
	}
	for _, name := range pkg.Scope().Names() {
		obj := pkg.Scope().Lookup(name)
		if !obj.Exported() {
			continue
		}
		switch o := obj.(type) {
		case *types.Func:
			sig := o.Type().(*types.Signature)
			scope.Funcs[name] = fromGoSignature(sig)
		case *types.TypeName:
			scope.Types[name] = fromGoType(o.Type())
		case *types.Var:
			scope.Vars[name] = fromGoType(o.Type())
		case *types.Const:
			scope.Vars[name] = fromGoConstantType(o.Type())
		}
	}
	return scope
}

func fromGoConstantType(typ types.Type) Type {
	if basic, ok := typ.(*types.Basic); ok {
		switch basic.Kind() {
		case types.UntypedInt:
			return &UntypedConstType{Kind: UntypedInt}
		case types.UntypedFloat:
			return &UntypedConstType{Kind: UntypedFloat}
		case types.UntypedString:
			return &UntypedConstType{Kind: UntypedString}
		case types.UntypedBool:
			return &UntypedConstType{Kind: UntypedBool}
		case types.UntypedRune:
			return &UntypedConstType{Kind: UntypedRune}
		case types.UntypedComplex:
			return Primitive("complex128")
		}
	}
	return fromGoType(typ)
}

// LookupImportedFunc resolves a function from a loaded import.
func (e *TypeEnv) LookupImportedFunc(pkg, name string) (*FuncType, error) {
	imp, ok := e.imports[pkg]
	if !ok {
		return nil, fmt.Errorf("package %s not loaded", pkg)
	}
	fn, ok := imp.Funcs[name]
	if !ok {
		return nil, fmt.Errorf("%s.%s not found", pkg, name)
	}
	return fn, nil
}

// LookupImportedType resolves a type from a loaded import.
func (e *TypeEnv) LookupImportedType(pkg, name string) (Type, error) {
	imp, ok := e.imports[pkg]
	if !ok {
		return nil, fmt.Errorf("package %s not loaded", pkg)
	}
	typ, ok := imp.Types[name]
	if !ok {
		return nil, fmt.Errorf("%s.%s not found", pkg, name)
	}
	return typ, nil
}

// LookupImportedVar resolves a package-level variable or const from a loaded import.
func (e *TypeEnv) LookupImportedVar(pkg, name string) (Type, error) {
	imp, ok := e.imports[pkg]
	if !ok {
		return nil, fmt.Errorf("package %s not loaded", pkg)
	}
	typ, ok := imp.Vars[name]
	if !ok {
		return nil, fmt.Errorf("%s.%s not found", pkg, name)
	}
	return typ, nil
}

// fromGoType converts a go/types.Type to our Type interface.
// CRITICAL: Must check for *types.Named BEFORE calling .Underlying()
// to preserve named type info (e.g., os.File stays as NamedType).
func fromGoType(t types.Type) Type {
	return fromGoTypeWith(t, make(map[types.Type]Type))
}

func fromGoTypeWith(t types.Type, seen map[types.Type]Type) Type {
	if t == nil {
		return Primitive("any")
	}
	if basic, ok := t.(*types.Basic); ok {
		return Primitive(basic.Name())
	}
	if tp, ok := t.(*types.TypeParam); ok {
		return &TypeParamType{Name: tp.Obj().Name()}
	}
	if alias, ok := t.(*types.Alias); ok {
		if cached, ok := seen[t]; ok {
			return cached
		}
		pkg := ""
		if alias.Obj().Pkg() != nil {
			pkg = alias.Obj().Pkg().Name()
		}
		nt := &NamedType{Pkg: pkg, Name: alias.Obj().Name()}
		seen[t] = nt
		nt.Underlying = fromGoTypeWith(types.Unalias(alias), seen)
		return nt
	}

	// Preserve named type information before unwrapping
	if named, ok := t.(*types.Named); ok {
		if cached, ok := seen[t]; ok {
			return cached
		}
		pkg := ""
		if named.Obj().Pkg() != nil {
			pkg = named.Obj().Pkg().Name()
		}
		nt := &NamedType{Pkg: pkg, Name: named.Obj().Name()}
		seen[t] = nt
		nt.Underlying = fromGoTypeWith(named.Underlying(), seen)
		if st, ok := nt.Underlying.(*StructType); ok {
			if st.Name == "" {
				st.Name = nt.Name
			}
			if named.TypeParams() != nil && named.TypeParams().Len() > 0 && len(st.TypeParams) == 0 {
				st.TypeParams = make([]string, named.TypeParams().Len())
				for i := range named.TypeParams().Len() {
					st.TypeParams[i] = named.TypeParams().At(i).Obj().Name()
				}
			}
		} else if it, ok := nt.Underlying.(*InterfaceType); ok && it.Name == "" {
			it.Name = nt.Name
		}
		if nMethods := named.NumMethods(); nMethods > 0 {
			nt.Methods = make(map[string]*FuncType, nMethods)
			for i := range nMethods {
				m := named.Method(i)
				if !m.Exported() {
					continue
				}
				if sig, ok := m.Type().(*types.Signature); ok {
					nt.Methods[m.Name()] = fromGoSignatureWith(sig, seen)
				}
			}
		}
		return nt
	}
	switch t := t.(type) {
	case *types.Pointer:
		return &PointerType{Elem: fromGoTypeWith(t.Elem(), seen)}
	case *types.Slice:
		return &SliceType{Elem: fromGoTypeWith(t.Elem(), seen)}
	case *types.Map:
		return &MapType{Key: fromGoTypeWith(t.Key(), seen), Value: fromGoTypeWith(t.Elem(), seen)}
	case *types.Chan:
		dir := ChanBidi
		switch t.Dir() {
		case types.RecvOnly:
			dir = ChanRecv
		case types.SendOnly:
			dir = ChanSend
		}
		return &ChanType{Elem: fromGoTypeWith(t.Elem(), seen), Dir: dir}
	case *types.Signature:
		return fromGoSignatureWith(t, seen)
	case *types.Struct:
		fields := make(map[string]Type, t.NumFields())
		var embedded []string
		for i := range t.NumFields() {
			f := t.Field(i)
			fields[f.Name()] = fromGoTypeWith(f.Type(), seen)
			if f.Embedded() {
				embedded = append(embedded, f.Name())
			}
		}
		return &StructType{Name: "", Fields: fields, Embedded: embedded, Comparable: types.Comparable(t)}
	case *types.Interface:
		if cached, ok := seen[t]; ok {
			return cached
		}
		it := &InterfaceType{Name: "", Methods: make(map[string]*FuncType, t.NumMethods())}
		seen[t] = it
		for i := range t.NumMethods() {
			m := t.Method(i)
			if !m.Exported() {
				continue
			}
			if sig, ok := m.Type().(*types.Signature); ok {
				it.Methods[m.Name()] = fromGoSignatureWith(sig, seen)
			}
		}
		return it
	default:
		return Primitive("any")
	}
}

// fromGoSignature converts a go/types.Signature to FuncType.
func fromGoSignature(sig *types.Signature) *FuncType {
	return fromGoSignatureWith(sig, make(map[types.Type]Type))
}

func fromGoSignatureWith(sig *types.Signature, seen map[types.Type]Type) *FuncType {
	var typeParams []string
	if sig.TypeParams() != nil && sig.TypeParams().Len() > 0 {
		typeParams = make([]string, sig.TypeParams().Len())
		for i := range sig.TypeParams().Len() {
			typeParams[i] = sig.TypeParams().At(i).Obj().Name()
		}
	} else if sig.RecvTypeParams() != nil && sig.RecvTypeParams().Len() > 0 {
		typeParams = make([]string, sig.RecvTypeParams().Len())
		for i := range sig.RecvTypeParams().Len() {
			typeParams[i] = sig.RecvTypeParams().At(i).Obj().Name()
		}
	}
	params := make([]Type, 0, sig.Params().Len())
	for i := range sig.Params().Len() {
		params = append(params, fromGoTypeWith(sig.Params().At(i).Type(), seen))
	}
	results := make([]Type, 0, sig.Results().Len())
	for i := range sig.Results().Len() {
		results = append(results, fromGoTypeWith(sig.Results().At(i).Type(), seen))
	}
	return &FuncType{TypeParams: typeParams, Params: params, Results: results}
}

func builtinWebImportScope() ImportScope {
	errType := Primitive("error")
	strType := Primitive("string")
	intType := Primitive("int")
	boolType := Primitive("bool")
	anyType := Primitive("any")

	sseSendType := &FuncType{Params: []Type{strType, anyType}, Results: []Type{errType}}
	sseStreamType := &FuncType{Params: []Type{sseSendType}, Results: []Type{errType}}

	ctxType := &NamedType{Pkg: "web", Name: "Context"}
	ctxPtr := &PointerType{Elem: ctxType}
	ctxType.Underlying = &StructType{
		Name: "Context",
		Fields: map[string]Type{
			"Writer":  &NamedType{Pkg: "http", Name: "ResponseWriter"},
			"Request": &PointerType{Elem: &NamedType{Pkg: "http", Name: "Request"}},
		},
	}
	ctxType.Methods = map[string]*FuncType{
		"Context":    {Results: []Type{&NamedType{Pkg: "context", Name: "Context"}}},
		"Param":      {Params: []Type{strType}, Results: []Type{strType}},
		"ParamInt":   {Params: []Type{strType}, Results: []Type{intType, errType}},
		"Query":      {Params: []Type{strType, &SliceType{Elem: strType}}, Results: []Type{strType}},
		"QueryInt":   {Params: []Type{strType, intType}, Results: []Type{intType, errType}},
		"Header":     {Params: []Type{strType}, Results: []Type{strType}},
		"SetHeader":  {Params: []Type{strType, strType}},
		"FormValue":  {Params: []Type{strType}, Results: []Type{strType}},
		"Bind":       {Params: []Type{anyType}, Results: []Type{errType}},
		"JSON":       {Params: []Type{anyType, &SliceType{Elem: intType}}, Results: []Type{errType}},
		"Created":    {Params: []Type{anyType}, Results: []Type{errType}},
		"NoContent":  {Results: []Type{errType}},
		"Text":       {Params: []Type{strType, &SliceType{Elem: intType}}, Results: []Type{errType}},
		"HTML":       {Params: []Type{strType, &SliceType{Elem: intType}}, Results: []Type{errType}},
		"Redirect":   {Params: []Type{strType, &SliceType{Elem: intType}}, Results: []Type{errType}},
		"SSE":        {Params: []Type{sseStreamType}, Results: []Type{errType}},
		"BadRequest": {Params: []Type{strType}, Results: []Type{errType}},
		"NotFound":   {Params: []Type{strType}, Results: []Type{errType}},
		"Error":      {Params: []Type{intType, strType}, Results: []Type{errType}},
	}

	handlerType := &NamedType{
		Pkg:        "web",
		Name:       "Handler",
		Underlying: &FuncType{Params: []Type{ctxPtr}, Results: []Type{errType}},
	}
	mwType := &NamedType{
		Pkg:        "web",
		Name:       "Middleware",
		Underlying: &FuncType{Params: []Type{handlerType}, Results: []Type{handlerType}},
	}
	optType := &NamedType{
		Pkg:  "web",
		Name: "Option",
	}
	httpErrType := &NamedType{
		Pkg:  "web",
		Name: "HTTPError",
		Underlying: &StructType{
			Name: "HTTPError",
			Fields: map[string]Type{
				"Status":  intType,
				"Message": strType,
				"Err":     errType,
			},
		},
	}

	groupType := &NamedType{Pkg: "web", Name: "Group"}
	groupPtr := &PointerType{Elem: groupType}
	routeMethod := &FuncType{Params: []Type{strType, handlerType, &SliceType{Elem: mwType}}}
	useMethod := &FuncType{Params: []Type{&SliceType{Elem: mwType}}}
	groupType.Methods = map[string]*FuncType{
		"Use":     useMethod,
		"Group":   {Params: []Type{strType, &SliceType{Elem: mwType}}, Results: []Type{groupPtr}},
		"Get":     routeMethod,
		"Post":    routeMethod,
		"Put":     routeMethod,
		"Patch":   routeMethod,
		"Delete":  routeMethod,
		"Options": routeMethod,
		"Handle":  routeMethod,
	}

	appType := &NamedType{Pkg: "web", Name: "App"}
	appPtr := &PointerType{Elem: appType}
	appType.Methods = map[string]*FuncType{
		"Use":      useMethod,
		"Group":    {Params: []Type{strType, &SliceType{Elem: mwType}}, Results: []Type{groupPtr}},
		"Get":      routeMethod,
		"Post":     routeMethod,
		"Put":      routeMethod,
		"Patch":    routeMethod,
		"Delete":   routeMethod,
		"Options":  routeMethod,
		"Static":   {Params: []Type{strType, strType}},
		"StaticFS": {Params: []Type{strType, &NamedType{Pkg: "fs", Name: "FS"}}},
		"Handle":   routeMethod,
		"ServeHTTP": {Params: []Type{
			&NamedType{Pkg: "http", Name: "ResponseWriter"},
			&PointerType{Elem: &NamedType{Pkg: "http", Name: "Request"}},
		}},
		"Listen": {Params: []Type{strType}, Results: []Type{errType}},
	}

	return ImportScope{
		Funcs: map[string]*FuncType{
			"New":             {Params: []Type{&SliceType{Elem: optType}}, Results: []Type{appPtr}},
			"Bind":            {Params: []Type{ctxPtr}, Results: []Type{&TypeParamType{Name: "T"}, errType}},
			"Err":             {Params: []Type{intType, strType}, Results: []Type{&PointerType{Elem: httpErrType}}},
			"WithoutLogging":  {Results: []Type{optType}},
			"WithoutRecovery": {Results: []Type{optType}},
			"WithCORS":        {Params: []Type{&SliceType{Elem: strType}}, Results: []Type{optType}},
			"CORS":            {Params: []Type{&SliceType{Elem: strType}}, Results: []Type{mwType}},
			"Timeout":         {Params: []Type{&NamedType{Pkg: "time", Name: "Duration"}}, Results: []Type{mwType}},
			"BearerAuth":      {Params: []Type{&FuncType{Params: []Type{strType}, Results: []Type{boolType}}}, Results: []Type{mwType}},
		},
		Types: map[string]Type{
			"App":        appType,
			"Group":      groupType,
			"Context":    ctxType,
			"Handler":    handlerType,
			"Middleware": mwType,
			"Option":     optType,
			"HTTPError":  httpErrType,
		},
		Vars: map[string]Type{},
	}
}

// toGoType converts our Type to go/types.Type for interface satisfaction checks.
func toGoType(t Type, pkg *types.Package) types.Type {
	switch t := t.(type) {
	case Primitive:
		return types.Typ[basicKindFromName(string(t))]
	case *PointerType:
		return types.NewPointer(toGoType(t.Elem, pkg))
	case *SliceType:
		return types.NewSlice(toGoType(t.Elem, pkg))
	case *NamedType:
		return toGoType(t.Underlying, pkg)
	default:
		return types.Typ[types.Invalid]
	}
}

func basicKindFromName(name string) types.BasicKind {
	switch name {
	case "int":
		return types.Int
	case "int8":
		return types.Int8
	case "int16":
		return types.Int16
	case "int32":
		return types.Int32
	case "int64":
		return types.Int64
	case "uint":
		return types.Uint
	case "uint8":
		return types.Uint8
	case "uint16":
		return types.Uint16
	case "uint32":
		return types.Uint32
	case "uint64":
		return types.Uint64
	case "float32":
		return types.Float32
	case "float64":
		return types.Float64
	case "string":
		return types.String
	case "bool":
		return types.Bool
	case "byte":
		return types.Byte
	case "rune":
		return types.Rune
	case "uintptr":
		return types.Uintptr
	default:
		return types.Invalid
	}
}

// findModuleDir walks parent directories looking for go.mod.
// Returns empty string if no module found.
func findModuleDir(fwFilePath string) string {
	dir := filepath.Dir(fwFilePath)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// FindModuleDir walks parent directories looking for go.mod.
func FindModuleDir(fwFilePath string) string {
	return findModuleDir(fwFilePath)
}
