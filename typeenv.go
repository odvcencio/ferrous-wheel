package ferrouswheel

import (
	"fmt"
	"strings"
)

// SymbolKind identifies a top-level symbol category for editor features.
type SymbolKind int

const (
	SymFunc SymbolKind = iota
	SymStruct
	SymEnum
	SymVar
	SymConst
	SymImpl
)

// SourceRange tracks a symbol's origin in source.
type SourceRange struct {
	File     string
	StartRow int
	StartCol int
	EndRow   int
	EndCol   int
}

// SymbolInfo describes a top-level declaration collected from source.
type SymbolInfo struct {
	Name     string
	Kind     SymbolKind
	Type     Type
	Location SourceRange
}

// Scope holds variable bindings for a lexical scope.
type Scope struct {
	vars    map[string]Type
	mutable map[string]bool // true = let mut, false = let; absent = Go-native (unrestricted)
	parent  *Scope
}

func newScope(parent *Scope) *Scope {
	return &Scope{vars: make(map[string]Type), mutable: make(map[string]bool), parent: parent}
}

func (s *Scope) set(name string, typ Type) { s.vars[name] = typ }

func (s *Scope) setWithMut(name string, typ Type, mut bool) {
	s.vars[name] = typ
	s.mutable[name] = mut
}

func (s *Scope) isMutable(name string) bool {
	if m, ok := s.mutable[name]; ok {
		return m
	}
	if s.parent != nil {
		return s.parent.isMutable(name)
	}
	return true // Go-native bindings default to mutable
}

func (s *Scope) isLetBinding(name string) bool {
	if _, ok := s.mutable[name]; ok {
		return true
	}
	if s.parent != nil {
		return s.parent.isLetBinding(name)
	}
	return false
}

func (s *Scope) get(name string) (Type, bool) {
	if t, ok := s.vars[name]; ok {
		return t, true
	}
	if s.parent != nil {
		return s.parent.get(name)
	}
	return nil, false
}

// TypeEnv is the type environment for a single file.
type TypeEnv struct {
	scope         *Scope
	funcs         map[string]*FuncType
	structs       map[string]*StructType
	enums         map[string]*EnumType
	types         map[string]*NamedType
	ifaceEmbeds   map[string][]string
	imports       map[string]ImportScope // alias -> exported types
	importPathMap map[string]string      // alias -> full import path
	symbols       []SymbolInfo
	symbolIndex   map[string]int
	filename      string
	InferCtx      *InferenceContext // nil until inference is active
}

// ImportScope holds the exported types from one Go package.
type ImportScope struct {
	Funcs map[string]*FuncType
	Types map[string]Type
	Vars  map[string]Type
}

func NewTypeEnv() *TypeEnv {
	return &TypeEnv{
		scope:         newScope(nil),
		funcs:         make(map[string]*FuncType),
		structs:       make(map[string]*StructType),
		enums:         make(map[string]*EnumType),
		types:         make(map[string]*NamedType),
		ifaceEmbeds:   make(map[string][]string),
		imports:       make(map[string]ImportScope),
		importPathMap: make(map[string]string),
		symbolIndex:   make(map[string]int),
	}
}

func (e *TypeEnv) PushScope()                        { e.scope = newScope(e.scope) }
func (e *TypeEnv) PopScope()                         { e.scope = e.scope.parent }
func (e *TypeEnv) RegisterVar(name string, typ Type) { e.scope.set(name, typ) }

func (e *TypeEnv) LookupVar(name string) (Type, error) {
	if t, ok := e.scope.get(name); ok {
		return t, nil
	}
	return nil, fmt.Errorf("undefined variable: %s", name)
}

func (e *TypeEnv) RegisterFunc(name string, typ *FuncType)     { e.funcs[name] = typ }
func (e *TypeEnv) RegisterStruct(name string, typ *StructType) { e.structs[name] = typ }
func (e *TypeEnv) RegisterEnum(name string, typ *EnumType)     { e.enums[name] = typ }
func (e *TypeEnv) RegisterType(name string, typ *NamedType) {
	if e.types == nil {
		e.types = make(map[string]*NamedType)
	}
	e.types[name] = typ
}

func (e *TypeEnv) LookupType(name string) (*NamedType, error) {
	if e != nil && e.types != nil {
		if t, ok := e.types[name]; ok {
			return t, nil
		}
	}
	return nil, fmt.Errorf("undefined type: %s", name)
}

func (e *TypeEnv) LookupFunc(name string) (*FuncType, error) {
	if t, ok := e.funcs[name]; ok {
		return t, nil
	}
	return nil, fmt.Errorf("undefined function: %s", name)
}

func (e *TypeEnv) LookupStruct(name string) (*StructType, error) {
	if t, ok := e.structs[name]; ok {
		return t, nil
	}
	return nil, fmt.Errorf("undefined struct: %s", name)
}

func (e *TypeEnv) LookupEnum(name string) (*EnumType, error) {
	if t, ok := e.enums[name]; ok {
		return t, nil
	}
	return nil, fmt.Errorf("undefined enum: %s", name)
}

func (e *TypeEnv) LookupFieldType(structName, fieldName string) (Type, error) {
	st, err := e.LookupStruct(structName)
	if err != nil {
		return nil, err
	}
	if ft, ok := st.Fields[fieldName]; ok {
		return ft, nil
	}
	if fields := e.AllStructFields(st); len(fields) > 0 {
		if ft, ok := fields[fieldName]; ok {
			return ft, nil
		}
	}
	return nil, fmt.Errorf("struct %s has no field %s", structName, fieldName)
}

// AllStructFields returns direct and promoted fields for st using cycle-safe BFS.
// Outer fields shadow inner embedded fields.
func (e *TypeEnv) AllStructFields(st *StructType) map[string]Type {
	return e.allStructFields(st, "")
}

func (e *TypeEnv) allStructFields(st *StructType, originPkg string) map[string]Type {
	result := make(map[string]Type)
	if st == nil {
		return result
	}
	type queueItem struct {
		st    *StructType
		pkg   string
		subst map[string]Type
	}
	visited := map[*StructType]bool{st: true}
	queue := []queueItem{{st: st, pkg: originPkg}}

	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]

		for name, ft := range item.st.Fields {
			if _, exists := result[name]; !exists {
				result[name] = SubstituteTypeParams(ft, item.subst)
			}
		}
		for _, emb := range item.st.Embedded {
			embSt, _, embPkg, embSubst := e.resolveEmbeddedEntry(item.st, emb, item.pkg, item.subst)
			if embSt == nil || visited[embSt] {
				continue
			}
			visited[embSt] = true
			queue = append(queue, queueItem{st: embSt, pkg: embPkg, subst: embSubst})
		}
	}
	return result
}

// AllStructMethods returns direct and promoted methods for st using cycle-safe BFS.
// Outer methods shadow inner embedded methods.
func (e *TypeEnv) AllStructMethods(st *StructType) map[string]*FuncType {
	return e.allStructMethods(st, nil)
}

func (e *TypeEnv) allStructMethods(st *StructType, originNamed *NamedType) map[string]*FuncType {
	result := make(map[string]*FuncType)
	if st == nil {
		return result
	}
	type queueItem struct {
		st    *StructType
		iface *InterfaceType
		named *NamedType
		pkg   string
		subst map[string]Type
	}
	visitedStructs := map[*StructType]bool{st: true}
	visitedIfaces := make(map[*InterfaceType]bool)
	visitedNamed := make(map[*NamedType]bool)
	originPkg := ""
	if originNamed != nil {
		originPkg = originNamed.Pkg
		visitedNamed[originNamed] = true
	}
	queue := []queueItem{{st: st, named: originNamed, pkg: originPkg}}

	addMethod := func(name string, fn *FuncType, subst map[string]Type) {
		if fn == nil {
			return
		}
		if _, exists := result[name]; exists {
			return
		}
		if len(subst) > 0 {
			if sf, ok := SubstituteTypeParams(fn, subst).(*FuncType); ok {
				fn = sf
			}
		}
		result[name] = fn
	}

	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]

		if item.named != nil {
			for mName, mFn := range item.named.Methods {
				addMethod(mName, mFn, item.subst)
			}
		}
		if item.iface != nil {
			for mName, mFn := range item.iface.Methods {
				addMethod(mName, mFn, item.subst)
			}
			continue
		}
		if item.st == nil {
			continue
		}
		if e != nil && item.pkg == "" && item.st.Name != "" {
			prefix := item.st.Name + "."
			for funcName, fn := range e.funcs {
				if strings.HasPrefix(funcName, prefix) {
					mName := funcName[len(prefix):]
					if mName != "" && !strings.ContainsRune(mName, '.') {
						addMethod(mName, fn, item.subst)
					}
				}
			}
		}
		for _, emb := range item.st.Embedded {
			embSt, embNamed, embPkg, embSubst := e.resolveEmbeddedEntry(item.st, emb, item.pkg, item.subst)
			if embNamed != nil {
				if embIface := unwrapInterfaceType(embNamed); embIface != nil {
					if !visitedIfaces[embIface] {
						visitedIfaces[embIface] = true
						queue = append(queue, queueItem{iface: embIface, named: embNamed, pkg: embPkg, subst: embSubst})
					}
					continue
				}
				if embSt == nil && !visitedNamed[embNamed] {
					visitedNamed[embNamed] = true
					queue = append(queue, queueItem{named: embNamed, pkg: embPkg, subst: embSubst})
					continue
				}
			}
			if embSt != nil && !visitedStructs[embSt] {
				visitedStructs[embSt] = true
				queue = append(queue, queueItem{st: embSt, named: embNamed, pkg: embPkg, subst: embSubst})
			} else if embSt == nil && embNamed == nil {
				if embIface := e.resolveEmbeddedInterface(item.st, emb, item.pkg); embIface != nil && !visitedIfaces[embIface] {
					visitedIfaces[embIface] = true
					queue = append(queue, queueItem{iface: embIface, pkg: embPkg, subst: embSubst})
				}
			}
		}
	}
	return result
}

func embeddedFieldName(emb string) string {
	s := strings.TrimSpace(emb)
	s = strings.TrimPrefix(s, "*")
	if idx := strings.IndexByte(s, '['); idx >= 0 {
		s = s[:idx]
	}
	if dot := strings.LastIndexByte(s, '.'); dot >= 0 {
		s = s[dot+1:]
	}
	return strings.TrimSpace(s)
}

func (e *TypeEnv) resolveEmbeddedEntry(parent *StructType, emb, parentPkg string, parentSubst map[string]Type) (*StructType, *NamedType, string, map[string]Type) {
	var rawType Type
	if parent != nil && parent.Fields != nil {
		if ft, ok := parent.Fields[embeddedFieldName(emb)]; ok {
			rawType = ft
		} else if ft, ok := parent.Fields[emb]; ok {
			rawType = ft
		}
	}
	if rawType == nil && e != nil {
		clean := strings.TrimPrefix(strings.TrimSpace(emb), "*")
		if parsed := parseTypeString(clean); parsed != nil {
			rawType = parsed
		}
	}
	if rawType == nil {
		return nil, nil, parentPkg, nil
	}
	if len(parentSubst) > 0 {
		rawType = SubstituteTypeParams(rawType, parentSubst)
	}
	if ptr, ok := rawType.(*PointerType); ok {
		rawType = ptr.Elem
	}
	if gen, ok := rawType.(*GenericType); ok {
		var st *StructType
		var named *NamedType
		pkg := parentPkg
		if e != nil {
			if p, n, hasPkg := splitQualifiedTypeString(gen.Name); hasPkg {
				pkg = p
				if imp, err := e.LookupImportedType(p, n); err == nil {
					if nt, ok := imp.(*NamedType); ok {
						named = nt
						st = unwrapStructType(nt)
					} else if s, ok := imp.(*StructType); ok {
						st = s
					}
				}
			} else if parentPkg != "" {
				if imp, err := e.LookupImportedType(parentPkg, gen.Name); err == nil {
					if nt, ok := imp.(*NamedType); ok {
						named = nt
						st = unwrapStructType(nt)
					} else if s, ok := imp.(*StructType); ok {
						st = s
					}
				}
			}
			if st == nil {
				if s, err := e.LookupStruct(gen.Name); err == nil {
					st = s
					pkg = ""
				}
			}
		}
		var subst map[string]Type
		if st != nil && len(st.TypeParams) > 0 && len(gen.TypeParams) > 0 {
			subst = make(map[string]Type, len(st.TypeParams))
			for i, tp := range st.TypeParams {
				if i < len(gen.TypeParams) {
					subst[tp] = gen.TypeParams[i]
				}
			}
		}
		return st, named, pkg, subst
	}
	return e.unwrapNamedOrStruct(rawType, parentPkg)
}

func (e *TypeEnv) resolveEmbeddedInterface(parent *StructType, emb, parentPkg string) *InterfaceType {
	var rawType Type
	if parent != nil && parent.Fields != nil {
		if ft, ok := parent.Fields[embeddedFieldName(emb)]; ok {
			rawType = ft
		} else if ft, ok := parent.Fields[emb]; ok {
			rawType = ft
		}
	}
	if rawType == nil {
		clean := strings.TrimPrefix(strings.TrimSpace(emb), "*")
		rawType = parseTypeString(clean)
	}
	if ptr, ok := rawType.(*PointerType); ok {
		rawType = ptr.Elem
	}
	if named, ok := rawType.(*NamedType); ok {
		if named.Pkg != "" && e != nil {
			if imp, err := e.LookupImportedType(named.Pkg, named.Name); err == nil {
				rawType = imp
			}
		} else if parentPkg != "" && e != nil {
			if imp, err := e.LookupImportedType(parentPkg, named.Name); err == nil {
				rawType = imp
			}
		} else if e != nil {
			if lt, ok := e.types[named.Name]; ok {
				rawType = lt
			}
		}
	}
	return unwrapInterfaceType(rawType)
}

func (e *TypeEnv) unwrapNamedOrStruct(rawType Type, parentPkg string) (*StructType, *NamedType, string, map[string]Type) {
	seen := make(map[*NamedType]bool)
	pkg := parentPkg
	var firstNamed *NamedType
	cur := rawType
	for cur != nil {
		switch t := cur.(type) {
		case *PointerType:
			cur = t.Elem
		case *StructType:
			return t, firstNamed, pkg, nil
		case *NamedType:
			if seen[t] {
				return nil, firstNamed, pkg, nil
			}
			seen[t] = true
			if t.Pkg != "" {
				pkg = t.Pkg
			}
			if firstNamed == nil {
				firstNamed = t
			}
			if t.Underlying != nil {
				cur = t.Underlying
				continue
			}
			if e != nil {
				if t.Pkg != "" {
					if imp, err := e.LookupImportedType(t.Pkg, t.Name); err == nil {
						if nt, ok := imp.(*NamedType); ok {
							firstNamed = nt
						}
						cur = imp
						continue
					}
				} else if parentPkg != "" {
					if imp, err := e.LookupImportedType(parentPkg, t.Name); err == nil {
						if nt, ok := imp.(*NamedType); ok {
							firstNamed = nt
						}
						cur = imp
						continue
					}
				}
				if s, err := e.LookupStruct(t.Name); err == nil {
					return s, firstNamed, "", nil
				}
				if lt, ok := e.types[t.Name]; ok && lt != t {
					firstNamed = lt
					cur = lt
					continue
				}
			}
			return nil, firstNamed, pkg, nil
		default:
			return nil, firstNamed, pkg, nil
		}
	}
	return nil, firstNamed, pkg, nil
}

func unwrapStructType(t Type) *StructType {
	seen := make(map[*NamedType]bool)
	for t != nil {
		switch v := t.(type) {
		case *StructType:
			return v
		case *PointerType:
			t = v.Elem
		case *NamedType:
			if seen[v] {
				return nil
			}
			seen[v] = true
			t = v.Underlying
		default:
			return nil
		}
	}
	return nil
}

func unwrapInterfaceType(t Type) *InterfaceType {
	seen := make(map[*NamedType]bool)
	for t != nil {
		switch v := t.(type) {
		case *InterfaceType:
			return v
		case *NamedType:
			if seen[v] {
				return nil
			}
			seen[v] = true
			t = v.Underlying
		default:
			return nil
		}
	}
	return nil
}

func unwrapNamedUnderlying(t Type) Type {
	seen := make(map[*NamedType]bool)
	for t != nil {
		nt, ok := t.(*NamedType)
		if !ok || nt.Underlying == nil || seen[nt] {
			return t
		}
		seen[nt] = true
		t = nt.Underlying
	}
	return t
}

// SetFilename sets the file name used in error messages.
func (e *TypeEnv) SetFilename(name string) { e.filename = name }

// Funcs returns the registered function types.
func (e *TypeEnv) Funcs() map[string]*FuncType { return e.funcs }

// Structs returns the registered struct types.
func (e *TypeEnv) Structs() map[string]*StructType { return e.structs }

// Enums returns the registered enum types.
func (e *TypeEnv) Enums() map[string]*EnumType { return e.enums }

// Imports returns the import scopes.
func (e *TypeEnv) Imports() map[string]ImportScope { return e.imports }

// Symbols returns the collected top-level symbols.
func (e *TypeEnv) Symbols() []SymbolInfo {
	out := make([]SymbolInfo, len(e.symbols))
	copy(out, e.symbols)
	return out
}

// FindSymbol returns the first symbol with the given name.
func (e *TypeEnv) FindSymbol(name string) (SymbolInfo, bool) {
	for _, symbol := range e.symbols {
		if symbol.Name == name {
			return symbol, true
		}
	}
	return SymbolInfo{}, false
}

// FindFileSymbols returns all symbols declared in the given source file.
func (e *TypeEnv) FindFileSymbols(file string) []SymbolInfo {
	var out []SymbolInfo
	for _, symbol := range e.symbols {
		if symbol.Location.File == file {
			out = append(out, symbol)
		}
	}
	return out
}

// importPaths returns the full import paths collected during type collection.
func (e *TypeEnv) importPaths() []string {
	seen := make(map[string]struct{}, len(e.importPathMap))
	paths := make([]string, 0, len(e.importPathMap))
	for _, p := range e.importPathMap {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	return paths
}

// LoadCollectedImports loads the packages referenced by collected import specs.
func (e *TypeEnv) LoadCollectedImports(moduleDir string) error {
	return e.LoadImports(e.importPaths(), moduleDir)
}

func (e *TypeEnv) bindNamedTypes() {
	for name, nt := range e.types {
		e.types[name] = e.bindType(nt).(*NamedType)
	}
	for name, fn := range e.funcs {
		e.funcs[name] = e.bindType(fn).(*FuncType)
	}
	for _, st := range e.structs {
		for fieldName, fieldType := range st.Fields {
			st.Fields[fieldName] = e.bindType(fieldType)
		}
	}
	for _, en := range e.enums {
		for variant, payloads := range en.Variants {
			for i, payload := range payloads {
				payloads[i] = e.bindType(payload)
			}
			en.Variants[variant] = payloads
		}
	}
	e.promoteEmbeddedInterfaces()
}

func (e *TypeEnv) promoteEmbeddedInterfaces() {
	if e == nil || len(e.ifaceEmbeds) == 0 {
		return
	}
	for name, embeds := range e.ifaceEmbeds {
		nt, ok := e.types[name]
		if !ok {
			continue
		}
		iface, ok := nt.Underlying.(*InterfaceType)
		if !ok || iface == nil {
			continue
		}
		if iface.Methods == nil {
			iface.Methods = make(map[string]*FuncType)
		}
		visited := map[string]bool{name: true}
		visitedIface := map[*InterfaceType]bool{iface: true}
		queue := append([]string(nil), embeds...)
		for len(queue) > 0 {
			emb := queue[0]
			queue = queue[1:]
			if visited[emb] {
				continue
			}
			visited[emb] = true
			var embIface *InterfaceType
			if pkg, tName, ok := splitQualifiedTypeString(emb); ok {
				if imp, err := e.LookupImportedType(pkg, tName); err == nil {
					embIface = unwrapInterfaceType(imp)
				}
			} else if embNT, ok := e.types[emb]; ok {
				embIface = unwrapInterfaceType(embNT)
				if more, ok := e.ifaceEmbeds[emb]; ok {
					queue = append(queue, more...)
				}
			}
			if embIface == nil || visitedIface[embIface] {
				continue
			}
			visitedIface[embIface] = true
			for mName, mFn := range embIface.Methods {
				if _, exists := iface.Methods[mName]; !exists {
					iface.Methods[mName] = mFn
				}
			}
		}
	}
}

func cloneScope(scope *Scope) *Scope {
	if scope == nil {
		return nil
	}
	cloned := &Scope{
		vars:    make(map[string]Type, len(scope.vars)),
		mutable: make(map[string]bool, len(scope.mutable)),
		parent:  cloneScope(scope.parent),
	}
	for name, typ := range scope.vars {
		cloned.vars[name] = typ
	}
	for name, mut := range scope.mutable {
		cloned.mutable[name] = mut
	}
	return cloned
}

// Clone returns a shallow copy of the type environment with an independent scope stack.
func (e *TypeEnv) Clone() *TypeEnv {
	if e == nil {
		return nil
	}
	cloned := &TypeEnv{
		scope:         cloneScope(e.scope),
		funcs:         make(map[string]*FuncType, len(e.funcs)),
		structs:       make(map[string]*StructType, len(e.structs)),
		enums:         make(map[string]*EnumType, len(e.enums)),
		types:         make(map[string]*NamedType, len(e.types)),
		ifaceEmbeds:   make(map[string][]string, len(e.ifaceEmbeds)),
		imports:       make(map[string]ImportScope, len(e.imports)),
		importPathMap: make(map[string]string, len(e.importPathMap)),
		symbols:       make([]SymbolInfo, len(e.symbols)),
		symbolIndex:   make(map[string]int, len(e.symbolIndex)),
		filename:      e.filename,
		InferCtx:      e.InferCtx,
	}
	for name, fn := range e.funcs {
		cloned.funcs[name] = fn
	}
	for name, st := range e.structs {
		cloned.structs[name] = st
	}
	for name, enum := range e.enums {
		cloned.enums[name] = enum
	}
	for name, nt := range e.types {
		cloned.types[name] = nt
	}
	for name, embeds := range e.ifaceEmbeds {
		copied := make([]string, len(embeds))
		copy(copied, embeds)
		cloned.ifaceEmbeds[name] = copied
	}
	for name, imp := range e.imports {
		cloned.imports[name] = imp
	}
	for name, path := range e.importPathMap {
		cloned.importPathMap[name] = path
	}
	copy(cloned.symbols, e.symbols)
	for key, idx := range e.symbolIndex {
		cloned.symbolIndex[key] = idx
	}
	return cloned
}

func (e *TypeEnv) registerSymbol(symbol SymbolInfo) error {
	if symbol.Name == "" {
		return nil
	}
	if idx, ok := e.symbolIndex[symbol.Name]; ok {
		existing := e.symbols[idx]
		return fmt.Errorf(
			"%s '%s' declared in both %s (line %d) and %s (line %d)",
			symbolKindLabel(symbol.Kind),
			symbol.Name,
			locationLabel(existing.Location.File),
			existing.Location.StartRow+1,
			locationLabel(symbol.Location.File),
			symbol.Location.StartRow+1,
		)
	}
	e.symbolIndex[symbol.Name] = len(e.symbols)
	e.symbols = append(e.symbols, symbol)
	return nil
}

func symbolKindLabel(kind SymbolKind) string {
	switch kind {
	case SymFunc:
		return "function"
	case SymStruct:
		return "struct"
	case SymEnum:
		return "enum"
	case SymVar:
		return "var"
	case SymConst:
		return "const"
	case SymImpl:
		return "method"
	default:
		return "symbol"
	}
}

func locationLabel(file string) string {
	if file == "" {
		return "<unknown>"
	}
	return file
}

func (e *TypeEnv) bindType(typ Type) Type {
	return e.bindTypeWith(typ, make(map[Type]bool))
}

func (e *TypeEnv) bindTypeWith(typ Type, visited map[Type]bool) Type {
	switch t := typ.(type) {
	case nil, Primitive, *StructType, *EnumType, *UntypedConstType, *UnresolvedType, *TypeParamType:
		return typ
	case *InterfaceType:
		if visited[t] {
			return t
		}
		visited[t] = true
		for name, method := range t.Methods {
			if bound, ok := e.bindTypeWith(method, visited).(*FuncType); ok {
				t.Methods[name] = bound
			}
		}
		return t
	case *PointerType:
		t.Elem = e.bindTypeWith(t.Elem, visited)
		return t
	case *SliceType:
		t.Elem = e.bindTypeWith(t.Elem, visited)
		return t
	case *MapType:
		t.Key = e.bindTypeWith(t.Key, visited)
		t.Value = e.bindTypeWith(t.Value, visited)
		return t
	case *ChanType:
		t.Elem = e.bindTypeWith(t.Elem, visited)
		return t
	case *FuncType:
		for i, param := range t.Params {
			t.Params[i] = e.bindTypeWith(param, visited)
		}
		for i, result := range t.Results {
			t.Results[i] = e.bindTypeWith(result, visited)
		}
		return t
	case *TupleType:
		for i, elem := range t.Elems {
			t.Elems[i] = e.bindTypeWith(elem, visited)
		}
		return t
	case *GenericType:
		for i, arg := range t.TypeParams {
			t.TypeParams[i] = e.bindTypeWith(arg, visited)
		}
		return t
	case *NamedType:
		if visited[t] {
			return t
		}
		visited[t] = true
		if t.Underlying != nil {
			t.Underlying = e.bindTypeWith(t.Underlying, visited)
			for name, method := range t.Methods {
				if bound, ok := e.bindTypeWith(method, visited).(*FuncType); ok {
					t.Methods[name] = bound
				}
			}
			return t
		}
		if t.Pkg != "" {
			if imported, err := e.LookupImportedType(t.Pkg, t.Name); err == nil {
				return imported
			}
			return t
		}
		if st, err := e.LookupStruct(t.Name); err == nil {
			t.Underlying = st
			return t
		}
		if en, err := e.LookupEnum(t.Name); err == nil {
			t.Underlying = en
			return t
		}
		if nt, ok := e.types[t.Name]; ok && nt != t {
			return e.bindTypeWith(nt, visited)
		}
		return t
	default:
		return typ
	}
}
