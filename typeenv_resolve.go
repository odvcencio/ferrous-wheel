package ferrouswheel

import (
	"fmt"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// Unify returns the common type of two types, or an error if they are incompatible.
func Unify(a, b Type) (Type, error) {
	// Rule 1: structurally identical
	if TypeEquals(a, b) {
		return a, nil
	}
	// Nil has no standalone value type and only unifies with nillable types.
	if isUntypedNil(a) || isUntypedNil(b) {
		if isUntypedNil(a) && isNillable(b) {
			return b, nil
		}
		if isUntypedNil(b) && isNillable(a) {
			return a, nil
		}
		return nil, fmt.Errorf("incompatible types: %s and %s", a, b)
	}

	// Rule 2: UntypedConst + concrete -> concrete
	if ua, ok := a.(*UntypedConstType); ok {
		if _, ok := b.(*UntypedConstType); !ok {
			return unifyUntypedWithConcrete(ua, b)
		}
	}
	if ub, ok := b.(*UntypedConstType); ok {
		if _, ok := a.(*UntypedConstType); !ok {
			return unifyUntypedWithConcrete(ub, a)
		}
	}

	// Rule 3: two untyped -> promote
	if ua, ok := a.(*UntypedConstType); ok {
		if ub, ok := b.(*UntypedConstType); ok {
			if !compatibleUntypedKinds(ua.Kind, ub.Kind) {
				return nil, fmt.Errorf("incompatible types: %s and %s", a, b)
			}
			return promoteUntyped(ua, ub), nil
		}
	}

	// Rule 4 & 6: Named vs underlying does NOT unify; otherwise error
	return nil, fmt.Errorf("incompatible types: %s and %s", a, b)
}

func unifyUntypedWithConcrete(u *UntypedConstType, concrete Type) (Type, error) {
	underlying := concrete
	if named, ok := concrete.(*NamedType); ok {
		underlying = named.Underlying
	}
	if _, ok := underlying.(*InterfaceType); ok {
		return concrete, nil
	}
	if primitive, ok := underlying.(Primitive); ok {
		kind := string(primitive)
		compatible := false
		switch u.Kind {
		case UntypedBool:
			compatible = kind == "bool" || kind == "any"
		case UntypedString:
			compatible = kind == "string" || kind == "any"
		case UntypedInt, UntypedRune:
			compatible = kind == "any" || isIntegerTypeName(kind) || isFloatingTypeName(kind)
		case UntypedFloat:
			compatible = kind == "any" || isFloatingTypeName(kind)
		}
		if compatible {
			return concrete, nil
		}
	}
	return nil, fmt.Errorf("incompatible types: %s and %s", u, concrete)
}

func compatibleUntypedKinds(a, b UntypedKind) bool {
	if a == b {
		return true
	}
	isNumeric := func(k UntypedKind) bool {
		return k == UntypedInt || k == UntypedRune || k == UntypedFloat
	}
	return isNumeric(a) && isNumeric(b)
}

func isIntegerTypeName(name string) bool {
	switch name {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune":
		return true
	}
	return false
}

func isFloatingTypeName(name string) bool {
	switch name {
	case "float32", "float64", "complex64", "complex128":
		return true
	}
	return false
}

func promoteUntyped(a, b *UntypedConstType) Type {
	if a.Kind == UntypedFloat || b.Kind == UntypedFloat {
		return (&UntypedConstType{Kind: UntypedFloat}).Default()
	}
	if a.Kind == UntypedRune || b.Kind == UntypedRune {
		return (&UntypedConstType{Kind: UntypedRune}).Default()
	}
	return a.Default()
}

func isUntypedNil(t Type) bool {
	u, ok := t.(*UntypedConstType)
	return ok && u.Kind == UntypedNil
}

func isNillable(t Type) bool {
	if named, ok := t.(*NamedType); ok {
		return named.Underlying != nil && isNillable(named.Underlying)
	}
	switch t.(type) {
	case *PointerType, *SliceType, *MapType, *ChanType, *InterfaceType, *FuncType:
		return true
	case Primitive:
		return t == Primitive("any") || t == Primitive("error")
	}
	return false
}

// Resolve returns the type of the expression at node n.
func (e *TypeEnv) Resolve(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (Type, error) {
	if n == nil {
		return nil, fmt.Errorf("nil node")
	}

	text := func(node *gotreesitter.Node) string {
		return string(src[node.StartByte():node.EndByte()])
	}
	field := func(name string) *gotreesitter.Node {
		return n.ChildByFieldName(name, lang)
	}

	switch n.Type(lang) {
	// --- Literals ---
	case "int_literal":
		return &UntypedConstType{Kind: UntypedInt}, nil
	case "float_literal":
		return &UntypedConstType{Kind: UntypedFloat}, nil
	case "interpreted_string_literal", "raw_string_literal":
		return &UntypedConstType{Kind: UntypedString}, nil
	case "fstring":
		return Primitive("string"), nil
	case "duration_literal":
		return &NamedType{Pkg: "time", Name: "Duration"}, nil
	case "size_literal":
		return &UntypedConstType{Kind: UntypedInt}, nil
	case "regex_literal":
		return &PointerType{Elem: &NamedType{Pkg: "regexp", Name: "Regexp"}}, nil
	case "true", "false":
		return &UntypedConstType{Kind: UntypedBool}, nil
	case "in_expression":
		return Primitive("bool"), nil
	case "rune_literal":
		return &UntypedConstType{Kind: UntypedRune}, nil
	case "nil":
		return &UntypedConstType{Kind: UntypedNil}, nil

	// --- Identifiers ---
	case "identifier":
		name := text(n)
		if typ, err := e.LookupVar(name); err == nil {
			return typ, nil
		}
		if fn, err := e.LookupFunc(name); err == nil {
			return fn, nil
		}
		return nil, fmt.Errorf("undefined identifier: %s", name)

	// --- Let bindings ---
	case "let_declaration":
		if ann := field("type_annotation"); ann != nil {
			return e.resolveTypeExpr(ann, lang, src)
		}
		if val := field("value"); val != nil {
			typ, err := e.Resolve(val, lang, src)
			if err != nil {
				return nil, err
			}
			if u, ok := typ.(*UntypedConstType); ok {
				return u.Default(), nil
			}
			return typ, nil
		}
		return nil, fmt.Errorf("let declaration has no value")

	// --- Function calls ---
	case "call_expression":
		fn := field("function")
		if fn == nil {
			return nil, fmt.Errorf("call has no function")
		}
		if fn.Type(lang) == "identifier" {
			switch text(fn) {
			case "len", "cap", "copy":
				return Primitive("int"), nil
			case "append":
				if args := field("arguments"); args != nil && args.NamedChildCount() >= 1 {
					return e.Resolve(args.NamedChild(0), lang, src)
				}
			case "make":
				if args := field("arguments"); args != nil && args.NamedChildCount() >= 1 {
					return e.resolveTypeExpr(args.NamedChild(0), lang, src)
				}
			case "new":
				if args := field("arguments"); args != nil && args.NamedChildCount() >= 1 {
					if elem, err := e.resolveTypeExpr(args.NamedChild(0), lang, src); err == nil {
						return &PointerType{Elem: elem}, nil
					}
				}
			case "string", "bool", "byte", "rune",
				"int", "int8", "int16", "int32", "int64",
				"uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
				"float32", "float64", "complex64", "complex128":
				return Primitive(text(fn)), nil
			case "Ok":
				if ta := field("type_arguments"); ta != nil && ta.NamedChildCount() >= 1 {
					if inner, err := e.resolveTypeExpr(ta.NamedChild(0), lang, src); err == nil {
						return &GenericType{Name: "Result", TypeParams: []Type{inner}}, nil
					}
				}
				if args := field("arguments"); args != nil && args.NamedChildCount() >= 1 {
					if vt, verr := e.Resolve(args.NamedChild(0), lang, src); verr == nil {
						if u, ok := vt.(*UntypedConstType); ok {
							vt = u.Default()
						}
						return &GenericType{Name: "Result", TypeParams: []Type{vt}}, nil
					}
				}
				return &GenericType{Name: "Result"}, nil
			case "Err":
				if ta := field("type_arguments"); ta != nil && ta.NamedChildCount() >= 1 {
					if inner, err := e.resolveTypeExpr(ta.NamedChild(0), lang, src); err == nil {
						return &GenericType{Name: "Result", TypeParams: []Type{inner}}, nil
					}
				}
				return &GenericType{Name: "Result"}, nil
			case "Some":
				if ta := field("type_arguments"); ta != nil && ta.NamedChildCount() >= 1 {
					if inner, err := e.resolveTypeExpr(ta.NamedChild(0), lang, src); err == nil {
						return &GenericType{Name: "Option", TypeParams: []Type{inner}}, nil
					}
				}
				if args := field("arguments"); args != nil && args.NamedChildCount() >= 1 {
					if vt, verr := e.Resolve(args.NamedChild(0), lang, src); verr == nil {
						if u, ok := vt.(*UntypedConstType); ok {
							vt = u.Default()
						}
						return &GenericType{Name: "Option", TypeParams: []Type{vt}}, nil
					}
				}
				return &GenericType{Name: "Option"}, nil
			case "None":
				if ta := field("type_arguments"); ta != nil && ta.NamedChildCount() >= 1 {
					if inner, err := e.resolveTypeExpr(ta.NamedChild(0), lang, src); err == nil {
						return &GenericType{Name: "Option", TypeParams: []Type{inner}}, nil
					}
				}
				return &GenericType{Name: "Option"}, nil
			}
		}
		var fnType Type
		var err error
		var explicitTypeArgs []Type
		if ta := field("type_arguments"); ta != nil && ta.NamedChildCount() >= 1 {
			for i := 0; i < int(ta.NamedChildCount()); i++ {
				if argT, aerr := e.resolveTypeExpr(ta.NamedChild(i), lang, src); aerr == nil {
					explicitTypeArgs = append(explicitTypeArgs, argT)
				}
			}
		}
		if fn.Type(lang) == "index_expression" && len(explicitTypeArgs) == 0 {
			if op := fn.ChildByFieldName("operand", lang); op != nil {
				if idx := fn.ChildByFieldName("index", lang); idx != nil {
					if opFn, opErr := e.Resolve(op, lang, src); opErr == nil {
						if ft, isFunc := opFn.(*FuncType); isFunc && len(ft.TypeParams) > 0 {
							if argT, aerr := e.resolveTypeExpr(idx, lang, src); aerr == nil {
								fnType = ft
								explicitTypeArgs = []Type{argT}
							}
						}
					}
				}
			}
		}
		if fnType == nil {
			fnType, err = e.Resolve(fn, lang, src)
			if err != nil {
				if fn.Type(lang) == "identifier" {
					if nt, terr := e.LookupType(text(fn)); terr == nil {
						return nt, nil
					}
				}
				return nil, err
			}
		}
		// Type conversion (e.g., http.HandlerFunc(fn(w, r) { ... })) vs calling
		// a variable/field whose named type has an underlying function type (e.g., Handler).
		if named, isNamed := fnType.(*NamedType); isNamed {
			if underlyingFn, isFunc := unwrapNamedUnderlying(named).(*FuncType); isFunc && e.isCallableValueExpr(fn, lang, src) {
				fnType = underlyingFn
			} else {
				return fnType, nil
			}
		}
		ft, ok := fnType.(*FuncType)
		if !ok {
			return nil, fmt.Errorf("%s is not callable", text(fn))
		}
		results := ft.Results
		subst := make(map[string]Type)
		if len(explicitTypeArgs) > 0 {
			if len(ft.TypeParams) > 0 {
				for i, tp := range ft.TypeParams {
					if i < len(explicitTypeArgs) {
						subst[tp] = explicitTypeArgs[i]
					}
				}
			} else {
				substituted := make([]Type, len(results))
				for i, r := range results {
					substituted[i] = substituteCallType(r, explicitTypeArgs)
				}
				results = substituted
			}
		}
		if len(ft.TypeParams) > 0 {
			tpSet := make(map[string]bool, len(ft.TypeParams))
			missing := false
			for _, tp := range ft.TypeParams {
				tpSet[tp] = true
				if _, bound := subst[tp]; !bound {
					missing = true
				}
			}
			if missing {
				if args := field("arguments"); args != nil {
					argIdx := 0
					for i := 0; i < int(args.NamedChildCount()) && argIdx < len(ft.Params); i++ {
						argNode := args.NamedChild(i)
						if argNode == nil || argNode.Type(lang) == "comment" {
							continue
						}
						if argT, aerr := e.Resolve(argNode, lang, src); aerr == nil && argT != nil {
							inferTypeParamSubst(ft.Params[argIdx], argT, tpSet, subst)
						}
						argIdx++
					}
				}
			}
		}
		if len(subst) > 0 {
			substituted := make([]Type, len(results))
			for i, r := range results {
				substituted[i] = SubstituteTypeParams(r, subst)
			}
			results = substituted
		}
		switch len(results) {
		case 0:
			return nil, fmt.Errorf("%s returns no value", text(fn))
		case 1:
			return results[0], nil
		default:
			return &TupleType{Elems: results}, nil
		}

	case "composite_literal":
		typeNode := field("type")
		if typeNode == nil {
			return nil, fmt.Errorf("composite literal has no type")
		}
		return e.resolveTypeExpr(typeNode, lang, src)

	case "index_expression":
		operand := field("operand")
		if operand == nil {
			return nil, fmt.Errorf("index expression incomplete")
		}
		opType, err := e.Resolve(operand, lang, src)
		if err != nil {
			return nil, err
		}
		switch t := unwrapNamedUnderlying(opType).(type) {
		case *SliceType:
			return t.Elem, nil
		case *MapType:
			return t.Value, nil
		case Primitive:
			if t == Primitive("string") {
				return Primitive("byte"), nil
			}
		}
		return nil, fmt.Errorf("cannot index %s", opType)

	case "slice_expression":
		operand := field("operand")
		if operand == nil {
			return nil, fmt.Errorf("slice expression incomplete")
		}
		return e.Resolve(operand, lang, src)

	case "list_literal":
		var unified Type
		for i := 0; i < int(n.NamedChildCount()); i++ {
			elem := n.NamedChild(i)
			et, err := e.Resolve(elem, lang, src)
			if err != nil {
				return nil, err
			}
			if unified == nil {
				unified = et
			} else {
				u, uerr := Unify(unified, et)
				if uerr != nil {
					unified = Primitive("interface{}")
					break
				}
				unified = u
			}
		}
		if unified == nil {
			return nil, fmt.Errorf("cannot infer element type of empty list literal")
		}
		if u, ok := unified.(*UntypedConstType); ok {
			unified = u.Default()
		}
		return &SliceType{Elem: unified}, nil

	case "map_literal":
		var keyType, valType Type
		for i := 0; i < int(n.NamedChildCount()); i++ {
			entry := n.NamedChild(i)
			if entry == nil || entry.Type(lang) != "map_literal_entry" {
				continue
			}
			kNode := entry.ChildByFieldName("key", lang)
			vNode := entry.ChildByFieldName("value", lang)
			if kNode == nil || vNode == nil {
				continue
			}
			kt, kerr := e.Resolve(kNode, lang, src)
			vt, verr := e.Resolve(vNode, lang, src)
			if kerr != nil {
				return nil, kerr
			}
			if verr != nil {
				return nil, verr
			}
			if keyType == nil {
				keyType = kt
			} else if u, uerr := Unify(keyType, kt); uerr == nil {
				keyType = u
			} else {
				keyType = Primitive("interface{}")
			}
			if valType == nil {
				valType = vt
			} else if u, uerr := Unify(valType, vt); uerr == nil {
				valType = u
			} else {
				valType = Primitive("interface{}")
			}
		}
		if keyType == nil || valType == nil {
			return nil, fmt.Errorf("cannot infer types of empty map literal")
		}
		if u, ok := keyType.(*UntypedConstType); ok {
			keyType = u.Default()
		}
		if u, ok := valType.(*UntypedConstType); ok {
			valType = u.Default()
		}
		return &MapType{Key: keyType, Value: valType}, nil

	case "shell_command":
		return fwCmdPointerType(), nil

	case "sql_query":
		return fwSQLQueryPointerType(), nil

	case "gsx_template":
		return fwGSXNodePointerType(), nil

	case "selena_shader":
		return fwSelenaShaderPointerType(), nil

	case "elio_kernel":
		return fwElioKernelPointerType(), nil

	case "map_comprehension":
		entry := field("entry")
		varNode := field("var")
		indexNode := field("index")
		iterable := field("iterable")
		if entry == nil || varNode == nil || iterable == nil {
			return nil, fmt.Errorf("map comprehension incomplete")
		}
		keyNode := entry.ChildByFieldName("key", lang)
		valNode := entry.ChildByFieldName("value", lang)
		if keyNode == nil || valNode == nil {
			return nil, fmt.Errorf("map comprehension entry incomplete")
		}
		var indexType, elemType Type
		if iterable.Type(lang) == "range_expression" {
			elemType = Primitive("int")
			if indexNode != nil {
				indexType = Primitive("int")
			}
		} else if iterType, err := e.Resolve(iterable, lang, src); err == nil {
			switch it := unwrapNamedUnderlying(iterType).(type) {
			case *SliceType:
				elemType = it.Elem
				if indexNode != nil {
					indexType = Primitive("int")
				}
			case *MapType:
				if indexNode != nil {
					indexType = it.Key
					elemType = it.Value
				} else {
					elemType = it.Key
				}
			case Primitive:
				if string(it) == "string" {
					elemType = Primitive("rune")
					if indexNode != nil {
						indexType = Primitive("int")
					}
				}
			}
		}
		e.PushScope()
		if elemType != nil {
			e.RegisterVar(text(varNode), elemType)
		}
		if indexNode != nil && indexType != nil {
			e.RegisterVar(text(indexNode), indexType)
		}
		kt, kerr := e.Resolve(keyNode, lang, src)
		vt, verr := e.Resolve(valNode, lang, src)
		e.PopScope()
		if kerr != nil {
			return nil, kerr
		}
		if verr != nil {
			return nil, verr
		}
		if u, ok := kt.(*UntypedConstType); ok {
			kt = u.Default()
		}
		if u, ok := vt.(*UntypedConstType); ok {
			vt = u.Default()
		}
		return &MapType{Key: kt, Value: vt}, nil

	case "unary_expression":
		operator := field("operator")
		operand := field("operand")
		if operator == nil || operand == nil {
			return nil, fmt.Errorf("unary expression incomplete")
		}
		operandType, err := e.Resolve(operand, lang, src)
		if err != nil {
			return nil, err
		}
		switch text(operator) {
		case "&":
			return &PointerType{Elem: operandType}, nil
		case "*":
			if ptr, ok := operandType.(*PointerType); ok {
				return ptr.Elem, nil
			}
			return nil, fmt.Errorf("cannot dereference %s", operandType)
		case "<-":
			if ch, ok := operandType.(*ChanType); ok {
				return ch.Elem, nil
			}
			return nil, fmt.Errorf("cannot receive from %s", operandType)
		default:
			return operandType, nil
		}

	case "binary_expression":
		left := field("left")
		right := field("right")
		operator := field("operator")
		if left == nil || right == nil || operator == nil {
			return nil, fmt.Errorf("binary expression incomplete")
		}
		switch text(operator) {
		case "|":
			lt, lerr := e.Resolve(left, lang, src)
			rt, rerr := e.Resolve(right, lang, src)
			if (lerr == nil && isFWCmdType(lt)) || (rerr == nil && isFWCmdType(rt)) {
				return fwCmdPointerType(), nil
			}
		case "==", "!=", "<", "<=", ">", ">=", "&&", "||":
			return Primitive("bool"), nil
		case "<<", ">>":
			return e.Resolve(left, lang, src)
		}
		lt, lerr := e.Resolve(left, lang, src)
		if lerr != nil {
			return nil, lerr
		}
		rt, rerr := e.Resolve(right, lang, src)
		if rerr != nil {
			return nil, rerr
		}
		return Unify(lt, rt)

	case "parenthesized_expression":
		if n.NamedChildCount() > 0 {
			return e.Resolve(n.NamedChild(0), lang, src)
		}
		return nil, fmt.Errorf("empty parenthesized expression")

	case "type_conversion_expression":
		if typNode := field("type"); typNode != nil {
			// Single-type-arg generic function calls like Identity[string]("hi")
			// can be parsed as type_conversion_expression with a generic_type node.
			if typNode.Type(lang) == "generic_type" {
				if baseNode := typNode.ChildByFieldName("type", lang); baseNode != nil {
					if argsNode := typNode.ChildByFieldName("type_arguments", lang); argsNode != nil && argsNode.NamedChildCount() >= 1 {
						var baseTyp Type
						switch baseNode.Type(lang) {
						case "type_identifier", "identifier":
							name := string(src[baseNode.StartByte():baseNode.EndByte()])
							if v, verr := e.LookupVar(name); verr == nil {
								baseTyp = v
							} else if f, ferr := e.LookupFunc(name); ferr == nil {
								baseTyp = f
							}
						case "qualified_type":
							pNode := baseNode.ChildByFieldName("package", lang)
							nNode := baseNode.ChildByFieldName("name", lang)
							if pNode != nil && nNode != nil {
								if f, ferr := e.LookupImportedFunc(string(src[pNode.StartByte():pNode.EndByte()]), string(src[nNode.StartByte():nNode.EndByte()])); ferr == nil {
									baseTyp = f
								}
							}
						default:
							if bt, berr := e.Resolve(baseNode, lang, src); berr == nil {
								baseTyp = bt
							}
						}
						if ft, isFunc := baseTyp.(*FuncType); isFunc {
							var typeArgs []Type
							for i := 0; i < int(argsNode.NamedChildCount()); i++ {
								if at, aerr := e.resolveTypeExpr(argsNode.NamedChild(i), lang, src); aerr == nil {
									typeArgs = append(typeArgs, at)
								}
							}
							results := ft.Results
							if len(ft.TypeParams) > 0 && len(typeArgs) > 0 {
								subst := make(map[string]Type, len(ft.TypeParams))
								for i, tp := range ft.TypeParams {
									if i < len(typeArgs) {
										subst[tp] = typeArgs[i]
									}
								}
								substituted := make([]Type, len(results))
								for i, r := range results {
									substituted[i] = SubstituteTypeParams(r, subst)
								}
								results = substituted
							} else if len(typeArgs) > 0 {
								substituted := make([]Type, len(results))
								for i, r := range results {
									substituted[i] = substituteCallType(r, typeArgs)
								}
								results = substituted
							}
							switch len(results) {
							case 0:
								return nil, fmt.Errorf("%s returns no value", string(src[baseNode.StartByte():baseNode.EndByte()]))
							case 1:
								return results[0], nil
							default:
								return &TupleType{Elems: results}, nil
							}
						}
					}
				}
			}
			return e.resolveTypeExpr(typNode, lang, src)
		}
		return nil, fmt.Errorf("incomplete type conversion")

	// --- Selector (pkg.Func or obj.Field) ---
	case "selector_expression":
		operand := field("operand")
		sel := field("field")
		if operand == nil || sel == nil {
			return nil, fmt.Errorf("incomplete selector")
		}
		if operand.Type(lang) == "identifier" {
			pkgName := text(operand)
			if _, localErr := e.LookupVar(pkgName); localErr != nil {
				if fn, err := e.LookupImportedFunc(pkgName, text(sel)); err == nil {
					return fn, nil
				}
				if typ, err := e.LookupImportedType(pkgName, text(sel)); err == nil {
					return typ, nil
				}
				if typ, err := e.LookupImportedVar(pkgName, text(sel)); err == nil {
					return typ, nil
				}
			}
		}
		objType, err := e.Resolve(operand, lang, src)
		if err != nil {
			return nil, err
		}
		if methodType, ok := resolveFWCmdMethod(objType, text(sel)); ok {
			return methodType, nil
		}
		if polyType, ok := resolveFWPolyglotMember(objType, text(sel)); ok {
			return polyType, nil
		}
		return e.ResolveFieldAccess(objType, text(sel))

	// --- Try / postfix ? (error propagation) ---
	case "error_propagation", "postfix_try":
		expr := field("expr")
		if expr == nil {
			return nil, fmt.Errorf("try has no expression")
		}
		if expr.Type(lang) == "shell_command" {
			return Primitive("string"), nil
		}
		typ, err := e.Resolve(expr, lang, src)
		if err != nil {
			return nil, err
		}
		if isFWCmdType(typ) {
			return Primitive("string"), nil
		}
		if inner, isRes := isResultType(typ); isRes {
			if inner != nil {
				return inner, nil
			}
			return Primitive("any"), nil
		}
		tup, ok := typ.(*TupleType)
		if !ok {
			return typ, nil
		}
		if len(tup.Elems) >= 2 && tup.Elems[len(tup.Elems)-1].String() == "error" {
			remaining := tup.Elems[:len(tup.Elems)-1]
			if len(remaining) == 1 {
				return remaining[0], nil
			}
			return &TupleType{Elems: remaining}, nil
		}
		return typ, nil

	// --- Inline error fallback: expr or fallback ---
	case "error_or_expression":
		expr := field("expr")
		fallback := field("fallback")
		if expr == nil {
			return nil, fmt.Errorf("or has no expression")
		}
		var lhsType Type
		if expr.Type(lang) == "shell_command" {
			lhsType = Primitive("string")
		} else if typ, err := e.Resolve(expr, lang, src); err == nil {
			if isFWCmdType(typ) {
				lhsType = Primitive("string")
			} else if tup, ok := typ.(*TupleType); ok && len(tup.Elems) >= 2 && tup.Elems[len(tup.Elems)-1].String() == "error" {
				rem := tup.Elems[:len(tup.Elems)-1]
				if len(rem) == 1 {
					lhsType = rem[0]
				} else {
					lhsType = &TupleType{Elems: rem}
				}
			} else if typ.String() != "error" {
				lhsType = typ
			}
		}
		if fallback != nil {
			ft := fallback.Type(lang)
			if ft == "error_or_handler" {
				errNode := fallback.ChildByFieldName("err", lang)
				bodyNode := fallback.ChildByFieldName("body", lang)
				if bodyNode != nil && bodyNode.Type(lang) != "block" {
					e.PushScope()
					if errNode != nil {
						e.RegisterVar(text(errNode), Primitive("error"))
					}
					rhsType, rerr := e.Resolve(bodyNode, lang, src)
					e.PopScope()
					if rerr == nil && rhsType != nil {
						if lhsType == nil {
							return rhsType, nil
						}
						if u, uerr := Unify(lhsType, rhsType); uerr == nil {
							return u, nil
						}
					}
				}
			} else if ft != "block" && ft != "return_statement" && ft != "break_statement" && ft != "continue_statement" {
				if rhsType, rerr := e.Resolve(fallback, lang, src); rerr == nil && rhsType != nil {
					if lhsType == nil {
						return rhsType, nil
					}
					if u, uerr := Unify(lhsType, rhsType); uerr == nil {
						return u, nil
					}
				}
			}
		}
		if lhsType != nil {
			return lhsType, nil
		}
		return nil, fmt.Errorf("cannot resolve type of or expression")

	// --- Null coalesce ---
	case "null_coalesce":
		left := field("left")
		if left == nil {
			return nil, fmt.Errorf("?? has no left operand")
		}
		return e.Resolve(left, lang, src)

	// --- Safe navigation ---
	case "safe_navigation":
		obj := field("object")
		fld := field("field")
		if obj == nil || fld == nil {
			return nil, fmt.Errorf("?. incomplete")
		}
		objType, err := e.Resolve(obj, lang, src)
		if err != nil {
			return nil, err
		}
		return e.ResolveFieldAccess(objType, text(fld))

	// --- Ternary ---
	case "ternary_expression":
		cons := field("consequence")
		alt := field("alternative")
		if cons == nil || alt == nil {
			return nil, fmt.Errorf("ternary incomplete")
		}
		ct, err := e.Resolve(cons, lang, src)
		if err != nil {
			return nil, err
		}
		at, err := e.Resolve(alt, lang, src)
		if err != nil {
			return nil, err
		}
		return Unify(ct, at)

	// --- Match ---
	case "match_expression":
		subject := field("subject")
		var subjectType Type
		if subject != nil {
			if st, serr := e.Resolve(subject, lang, src); serr == nil {
				subjectType = st
			}
		}
		var armTypes []Type
		for i := 0; i < int(n.NamedChildCount()); i++ {
			c := n.NamedChild(i)
			if c.Type(lang) != "match_arm" {
				continue
			}
			pattern := c.ChildByFieldName("pattern", lang)
			guard := c.ChildByFieldName("guard", lang)
			body := c.ChildByFieldName("body", lang)
			if body == nil {
				continue
			}
			e.PushScope()
			e.registerMatchArmBindings(pattern, guard, subjectType, lang, src)
			var bt Type
			var err error
			if body.Type(lang) == "block" {
				bt, err = e.resolveBlockValueType(body, lang, src)
			} else {
				bt, err = e.Resolve(body, lang, src)
			}
			e.PopScope()
			if err != nil {
				return nil, err
			}
			armTypes = append(armTypes, bt)
		}
		if len(armTypes) == 0 {
			return nil, fmt.Errorf("match has no arms")
		}
		result := armTypes[0]
		for _, at := range armTypes[1:] {
			var err error
			result, err = Unify(result, at)
			if err != nil {
				return nil, fmt.Errorf("match arms have incompatible types: %w", err)
			}
		}
		return result, nil

	// --- Lambda ---
	case "lambda_expression":
		params := field("params")
		retType := field("return_type")
		paramTypes, paramErr := e.resolveLambdaParams(params, lang, src)
		if retType != nil {
			rt, err := e.resolveTypeExpr(retType, lang, src)
			if err != nil {
				return nil, err
			}
			if paramErr != nil {
				return nil, paramErr
			}
			return &FuncType{Params: paramTypes, Results: []Type{rt}}, nil
		}
		if paramErr != nil {
			return nil, &UnresolvedType{
				Msg: "cannot infer lambda type; add type annotations: fn(x: int) ...",
			}
		}
		return &FuncType{Params: paramTypes}, nil

	// --- List comprehension & parallel comprehension ---
	case "list_comprehension", "parallel_comprehension":
		iterableNode := field("iterable")
		indexNode := field("index")
		varNode := field("var")
		exprNode := field("expression")
		if exprNode == nil {
			exprNode = field("expr")
		}
		if iterableNode == nil || varNode == nil || exprNode == nil {
			return nil, fmt.Errorf("list comprehension incomplete")
		}
		var elemType, indexType Type
		if iterableNode.Type(lang) == "range_expression" {
			elemType = Primitive("int")
			indexType = Primitive("int")
		} else {
			iterType, err := e.Resolve(iterableNode, lang, src)
			if err != nil {
				return nil, err
			}
			switch it := unwrapNamedUnderlying(iterType).(type) {
			case *SliceType:
				elemType = it.Elem
				indexType = Primitive("int")
			case *MapType:
				if indexNode == nil {
					elemType = it.Key
				} else {
					elemType = it.Value
					indexType = it.Key
				}
			case Primitive:
				if it == Primitive("string") {
					elemType = Primitive("rune")
					indexType = Primitive("int")
				} else {
					return nil, fmt.Errorf("for-in requires a slice, got %s", iterType)
				}
			default:
				return nil, fmt.Errorf("for-in requires a slice, got %s", iterType)
			}
		}
		e.PushScope()
		if indexNode != nil && indexType != nil {
			e.RegisterVar(text(indexNode), indexType)
		}
		e.RegisterVar(text(varNode), elemType)
		exprType, err := e.Resolve(exprNode, lang, src)
		e.PopScope()
		if err != nil {
			return nil, err
		}
		if u, ok := exprType.(*UntypedConstType); ok {
			exprType = u.Default()
		}
		sliceType := &SliceType{Elem: exprType}
		if n.Type(lang) == "parallel_comprehension" && nodeContainsDirectTry(exprNode, lang) {
			return &TupleType{Elems: []Type{sliceType, Primitive("error")}}, nil
		}
		return sliceType, nil

	// --- Concurrent expression: concurrent(a, b, ...) ---
	case "concurrent_expression":
		var elems []Type
		hasTry := false
		for i := 0; i < int(n.NamedChildCount()); i++ {
			child := n.NamedChild(i)
			if child == nil || child.Type(lang) == "comment" {
				continue
			}
			if nodeContainsDirectTry(child, lang) {
				hasTry = true
			}
			bt, err := e.Resolve(child, lang, src)
			if err != nil || bt == nil {
				bt = Primitive("any")
			} else if u, ok := bt.(*UntypedConstType); ok {
				bt = u.Default()
			}
			elems = append(elems, bt)
		}
		if len(elems) == 0 {
			return nil, fmt.Errorf("concurrent expression requires at least one branch")
		}
		if hasTry {
			elems = append(elems, Primitive("error"))
		}
		if len(elems) == 1 {
			return elems[0], nil
		}
		return &TupleType{Elems: elems}, nil

	// --- Fan in ---
	case "fan_in_expression":
		for i := 0; i < int(n.NamedChildCount()); i++ {
			c := n.NamedChild(i)
			ct, err := e.Resolve(c, lang, src)
			if err != nil {
				continue
			}
			if ch, ok := ct.(*ChanType); ok {
				return &ChanType{Elem: ch.Elem, Dir: ChanRecv}, nil
			}
		}
		return nil, fmt.Errorf("fan in: no typed channels found")

	// --- Pipeline ---
	case "pipeline_expression":
		left := field("left")
		right := field("right")
		if left == nil || right == nil {
			return nil, fmt.Errorf("pipeline incomplete")
		}
		target := right
		if right.Type(lang) == "call_expression" {
			if fn := right.ChildByFieldName("function", lang); fn != nil {
				target = fn
			}
		}
		rightType, err := e.Resolve(target, lang, src)
		if err != nil {
			return nil, err
		}
		ft, ok := rightType.(*FuncType)
		if !ok {
			return nil, fmt.Errorf("right side of |> must be callable, got %s", rightType)
		}
		if len(ft.Results) == 0 {
			return nil, fmt.Errorf("pipeline stage returns no value")
		}
		if len(ft.Results) > 1 {
			return &TupleType{Elems: ft.Results}, nil
		}
		return ft.Results[0], nil

	default:
		return nil, fmt.Errorf("cannot resolve type of %s node", n.Type(lang))
	}
}

// ResolveWithExpected resolves the type of expression n, optionally using expected
// type to guide inference (checking mode). When expected is nil, behaves like Resolve.
func (e *TypeEnv) ResolveWithExpected(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, expected Type) (Type, error) {
	// First try normal resolution
	typ, err := e.Resolve(n, lang, src)
	if err == nil && typ != nil {
		// If we have an expected type and an inference context, add constraint
		if expected != nil && e.InferCtx != nil {
			UnifyWithContext(e.InferCtx, typ, expected)
		}
		return typ, nil
	}
	// If normal resolution failed but we have an expected type, use it
	if expected != nil {
		return expected, nil
	}
	return typ, err
}

// MustResolve is like Resolve but formats error with source location.
func (e *TypeEnv) MustResolve(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (Type, error) {
	if n == nil {
		if e == nil {
			return nil, fmt.Errorf("type error: nil node")
		}
		return nil, fmt.Errorf("%s: type error: nil node", e.filename)
	}
	typ, err := e.Resolve(n, lang, src)
	if err != nil {
		pos := n.StartPoint()
		return nil, fmt.Errorf("%s:%d:%d: type error: %s", e.filename, pos.Row+1, pos.Column+1, err)
	}
	if typ == nil {
		pos := n.StartPoint()
		return nil, fmt.Errorf("%s:%d:%d: type error: unresolved type", e.filename, pos.Row+1, pos.Column+1)
	}
	if u, ok := typ.(*UnresolvedType); ok {
		pos := n.StartPoint()
		return nil, fmt.Errorf("%s:%d:%d: type error: %s", e.filename, pos.Row+1, pos.Column+1, u.Msg)
	}
	return typ, nil
}

// ResolveFieldAccess resolves the type of a field or method on a type,
// including promoted fields/methods from embedded structs and instantiated
// generic struct fields/methods.
func (e *TypeEnv) ResolveFieldAccess(objType Type, fieldName string) (Type, error) {
	var origNamed *NamedType
	seenNamed := make(map[*NamedType]bool)
	for objType != nil {
		if ptr, ok := objType.(*PointerType); ok {
			objType = ptr.Elem
			continue
		}
		named, ok := objType.(*NamedType)
		if !ok {
			break
		}
		if seenNamed[named] {
			break
		}
		seenNamed[named] = true
		if origNamed == nil {
			origNamed = named
		}
		if fn, hasMethod := named.Methods[fieldName]; hasMethod {
			return fn, nil
		}
		if named.Underlying == nil {
			if named.Pkg != "" && e != nil {
				if imp, err := e.LookupImportedType(named.Pkg, named.Name); err == nil && imp != named {
					objType = imp
					continue
				}
			}
			if named.Pkg == "" && e != nil {
				if lt, ok := e.types[named.Name]; ok && lt != named {
					objType = lt
					continue
				}
				if st, err := e.LookupStruct(named.Name); err == nil {
					objType = st
					continue
				}
				if fn, err := e.LookupFunc(named.Name + "." + fieldName); err == nil {
					return fn, nil
				}
			}
			return nil, fmt.Errorf("cannot access field %s on unresolved named type %s", fieldName, named.String())
		}
		objType = named.Underlying
	}
	originPkg := ""
	if origNamed != nil {
		originPkg = origNamed.Pkg
	}
	switch t := objType.(type) {
	case *InterfaceType:
		if fn, ok := t.Methods[fieldName]; ok {
			return fn, nil
		}
		return nil, fmt.Errorf("interface %s has no method %s", t.Name, fieldName)
	case *StructType:
		if ft, ok := t.Fields[fieldName]; ok {
			return ft, nil
		}
		if originPkg == "" && e != nil {
			if fn, err := e.LookupFunc(t.Name + "." + fieldName); err == nil {
				return fn, nil
			}
		}
		if fields := e.allStructFields(t, originPkg); len(fields) > 0 {
			if ft, ok := fields[fieldName]; ok {
				return ft, nil
			}
		}
		if methods := e.allStructMethods(t, origNamed); len(methods) > 0 {
			if fn, ok := methods[fieldName]; ok {
				return fn, nil
			}
		}
		return nil, fmt.Errorf("struct %s has no field %s", t.Name, fieldName)
	case *EnumType:
		if fn, err := e.LookupFunc(t.Name + "." + fieldName); err == nil {
			return fn, nil
		}
		return nil, fmt.Errorf("enum %s has no method %s", t.Name, fieldName)
	case *GenericType:
		var inner Type
		if len(t.TypeParams) > 0 {
			inner = t.TypeParams[0]
		}
		if t.Name == "Option" {
			switch fieldName {
			case "Unwrap":
				if inner != nil {
					return &FuncType{Results: []Type{inner}}, nil
				}
			case "UnwrapOr":
				if inner != nil {
					return &FuncType{Params: []Type{inner}, Results: []Type{inner}}, nil
				}
			case "UnwrapOrElse":
				if inner != nil {
					return &FuncType{Params: []Type{&FuncType{Results: []Type{inner}}}, Results: []Type{inner}}, nil
				}
			case "IsSome", "IsNone":
				return &FuncType{Results: []Type{Primitive("bool")}}, nil
			case "Map":
				if inner != nil {
					return &FuncType{Params: []Type{&FuncType{Params: []Type{inner}, Results: []Type{inner}}}, Results: []Type{t}}, nil
				}
			case "Filter":
				if inner != nil {
					return &FuncType{Params: []Type{&FuncType{Params: []Type{inner}, Results: []Type{Primitive("bool")}}}, Results: []Type{t}}, nil
				}
			case "OkOr":
				res := &GenericType{Name: "Result"}
				if inner != nil {
					res.TypeParams = []Type{inner}
				}
				return &FuncType{Params: []Type{Primitive("error")}, Results: []Type{res}}, nil
			}
		} else if t.Name == "Result" {
			switch fieldName {
			case "Unwrap":
				if inner != nil {
					return &FuncType{Results: []Type{inner}}, nil
				}
			case "UnwrapErr":
				return &FuncType{Results: []Type{Primitive("error")}}, nil
			case "UnwrapOr":
				if inner != nil {
					return &FuncType{Params: []Type{inner}, Results: []Type{inner}}, nil
				}
			case "UnwrapOrElse":
				if inner != nil {
					return &FuncType{Params: []Type{&FuncType{Params: []Type{Primitive("error")}, Results: []Type{inner}}}, Results: []Type{inner}}, nil
				}
			case "IsOk", "IsErr":
				return &FuncType{Results: []Type{Primitive("bool")}}, nil
			case "Map":
				if inner != nil {
					return &FuncType{Params: []Type{&FuncType{Params: []Type{inner}, Results: []Type{inner}}}, Results: []Type{t}}, nil
				}
			case "AndThen":
				if inner != nil {
					return &FuncType{Params: []Type{&FuncType{Params: []Type{inner}, Results: []Type{t}}}, Results: []Type{t}}, nil
				}
			}
		}
		if e != nil {
			var st *StructType
			var genNamed *NamedType
			genPkg := originPkg
			if p, n, hasPkg := splitQualifiedTypeString(t.Name); hasPkg {
				genPkg = p
				if imp, err := e.LookupImportedType(p, n); err == nil {
					if nt, ok := imp.(*NamedType); ok {
						genNamed = nt
					}
					st = unwrapStructType(imp)
				}
			} else if originPkg != "" {
				if imp, err := e.LookupImportedType(originPkg, t.Name); err == nil {
					if nt, ok := imp.(*NamedType); ok {
						genNamed = nt
					}
					st = unwrapStructType(imp)
				}
			}
			if st == nil {
				if s, err := e.LookupStruct(t.Name); err == nil {
					st = s
					genPkg = ""
				}
			}
			if st != nil {
				subst := make(map[string]Type, len(st.TypeParams))
				for i, tp := range st.TypeParams {
					if i < len(t.TypeParams) {
						subst[tp] = t.TypeParams[i]
					}
				}
				if fields := e.allStructFields(st, genPkg); len(fields) > 0 {
					if ft, ok := fields[fieldName]; ok {
						return SubstituteTypeParams(ft, subst), nil
					}
				}
				if methods := e.allStructMethods(st, genNamed); len(methods) > 0 {
					if fn, ok := methods[fieldName]; ok {
						mSubst := subst
						if len(mSubst) == 0 && len(fn.TypeParams) > 0 {
							mSubst = make(map[string]Type, len(fn.TypeParams))
							for i, tp := range fn.TypeParams {
								if i < len(t.TypeParams) {
									mSubst[tp] = t.TypeParams[i]
								}
							}
						}
						return SubstituteTypeParams(fn, mSubst), nil
					}
				}
			}
			if fn, err := e.LookupFunc(t.Name + "." + fieldName); err == nil {
				if len(fn.TypeParams) > 0 && len(t.TypeParams) > 0 {
					subst := make(map[string]Type, len(fn.TypeParams))
					for i, tp := range fn.TypeParams {
						if i < len(t.TypeParams) {
							subst[tp] = t.TypeParams[i]
						}
					}
					return SubstituteTypeParams(fn, subst), nil
				}
				return fn, nil
			}
		}
		return nil, fmt.Errorf("type %s has no method %s", t.String(), fieldName)
	default:
		if origNamed != nil && originPkg == "" && e != nil {
			if fn, err := e.LookupFunc(origNamed.Name + "." + fieldName); err == nil {
				return fn, nil
			}
		}
		return nil, fmt.Errorf("cannot access field %s on %s", fieldName, objType)
	}
}

func (e *TypeEnv) resolveBlockValueType(block *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (Type, error) {
	if block == nil {
		return nil, fmt.Errorf("empty block")
	}
	list := block
	for i := 0; i < int(block.NamedChildCount()); i++ {
		if c := block.NamedChild(i); c != nil && c.Type(lang) == "statement_list" {
			list = c
			break
		}
	}
	n := int(list.NamedChildCount())
	var last *gotreesitter.Node
	for i := n - 1; i >= 0; i-- {
		c := list.NamedChild(i)
		if c != nil && c.Type(lang) != "comment" {
			last = c
			break
		}
	}
	if last == nil {
		return nil, fmt.Errorf("empty match arm block")
	}
	switch last.Type(lang) {
	case "return_statement":
		for i := 0; i < int(last.NamedChildCount()); i++ {
			c := last.NamedChild(i)
			if c != nil && c.Type(lang) == "expression_list" && c.NamedChildCount() > 0 {
				return e.Resolve(c.NamedChild(0), lang, src)
			}
		}
	case "expression_statement":
		if last.NamedChildCount() > 0 {
			return e.Resolve(last.NamedChild(0), lang, src)
		}
	}
	return e.Resolve(last, lang, src)
}

func (e *TypeEnv) resolveEnumForType(typ Type) *EnumType {
	if en, ok := typ.(*EnumType); ok {
		return en
	}
	if named, ok := typ.(*NamedType); ok {
		if en, ok := named.Underlying.(*EnumType); ok {
			return en
		}
		if en, err := e.LookupEnum(named.Name); err == nil {
			return en
		}
	}
	return nil
}

func (e *TypeEnv) registerMatchArmBindings(pattern, guard *gotreesitter.Node, subjectType Type, lang *gotreesitter.Language, src []byte) {
	if pattern == nil {
		return
	}
	text := func(node *gotreesitter.Node) string {
		return string(src[node.StartByte():node.EndByte()])
	}
	en := e.resolveEnumForType(subjectType)
	if en != nil && pattern.Type(lang) == "call_expression" {
		fn := pattern.ChildByFieldName("function", lang)
		args := pattern.ChildByFieldName("arguments", lang)
		if fn != nil && args != nil {
			vName := text(fn)
			if payloadTypes, ok := en.Variants[vName]; ok {
				idx := 0
				for i := 0; i < int(args.NamedChildCount()) && idx < len(payloadTypes); i++ {
					arg := args.NamedChild(i)
					if arg != nil && arg.Type(lang) == "identifier" {
						name := text(arg)
						if name != "_" {
							e.RegisterVar(name, payloadTypes[idx])
						}
						idx++
					}
				}
				return
			}
		}
	}
	if pattern.Type(lang) == "call_expression" {
		fn := pattern.ChildByFieldName("function", lang)
		args := pattern.ChildByFieldName("arguments", lang)
		if fn != nil && args != nil && args.NamedChildCount() > 0 {
			vName := text(fn)
			arg := args.NamedChild(0)
			if arg != nil && arg.Type(lang) == "identifier" && text(arg) != "_" {
				switch vName {
				case "Ok":
					if inner, ok := isResultType(subjectType); ok && inner != nil {
						e.RegisterVar(text(arg), inner)
						return
					}
				case "Err":
					if _, ok := isResultType(subjectType); ok {
						e.RegisterVar(text(arg), Primitive("error"))
						return
					}
				case "Some":
					if inner, ok := isOptionType(subjectType); ok && inner != nil {
						e.RegisterVar(text(arg), inner)
						return
					}
				}
			}
		}
	}
	if guard != nil && pattern.Type(lang) == "identifier" && subjectType != nil {
		name := text(pattern)
		if name != "_" {
			e.RegisterVar(name, subjectType)
		}
	}
}

// resolveTypeExpr converts a CST type node to a Type.
func (e *TypeEnv) resolveTypeExpr(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (Type, error) {
	if n == nil {
		return nil, fmt.Errorf("nil type expression")
	}

	text := string(src[n.StartByte():n.EndByte()])
	field := func(node *gotreesitter.Node, name string) *gotreesitter.Node {
		return node.ChildByFieldName(name, lang)
	}

	switch n.Type(lang) {
	case "type_identifier", "identifier":
		if isBuiltinTypeName(text) {
			return Primitive(text), nil
		}
		if st, err := e.LookupStruct(text); err == nil {
			return &NamedType{Name: text, Underlying: st}, nil
		}
		if en, err := e.LookupEnum(text); err == nil {
			return &NamedType{Name: text, Underlying: en}, nil
		}
		if nt, err := e.LookupType(text); err == nil {
			return nt, nil
		}
		return &NamedType{Name: text}, nil
	case "qualified_type":
		pkgNode := field(n, "package")
		nameNode := field(n, "name")
		if pkgNode == nil || nameNode == nil {
			break
		}
		pkg := string(src[pkgNode.StartByte():pkgNode.EndByte()])
		name := string(src[nameNode.StartByte():nameNode.EndByte()])
		if typ, err := e.LookupImportedType(pkg, name); err == nil {
			return typ, nil
		}
		return &NamedType{Pkg: pkg, Name: name}, nil
	case "pointer_type":
		elem := n.NamedChild(0)
		if elem == nil {
			break
		}
		elemType, err := e.resolveTypeExpr(elem, lang, src)
		if err != nil {
			return nil, err
		}
		return &PointerType{Elem: elemType}, nil
	case "slice_type":
		elem := field(n, "element")
		if elem == nil {
			break
		}
		elemType, err := e.resolveTypeExpr(elem, lang, src)
		if err != nil {
			return nil, err
		}
		return &SliceType{Elem: elemType}, nil
	case "map_type":
		keyNode := field(n, "key")
		valueNode := field(n, "value")
		if keyNode == nil || valueNode == nil {
			break
		}
		keyType, err := e.resolveTypeExpr(keyNode, lang, src)
		if err != nil {
			return nil, err
		}
		valueType, err := e.resolveTypeExpr(valueNode, lang, src)
		if err != nil {
			return nil, err
		}
		return &MapType{Key: keyType, Value: valueType}, nil
	case "channel_type":
		valueNode := field(n, "value")
		if valueNode == nil {
			break
		}
		valueType, err := e.resolveTypeExpr(valueNode, lang, src)
		if err != nil {
			return nil, err
		}
		dir := ChanBidi
		switch {
		case len(text) >= 2 && text[:2] == "<-":
			dir = ChanRecv
		case len(text) >= 6 && text[:6] == "chan<-":
			dir = ChanSend
		}
		return &ChanType{Elem: valueType, Dir: dir}, nil
	case "generic_type":
		baseNode := field(n, "type")
		typeArgsNode := field(n, "type_arguments")
		if baseNode == nil || typeArgsNode == nil {
			break
		}
		typeArgs := make([]Type, 0, int(typeArgsNode.NamedChildCount()))
		for i := 0; i < int(typeArgsNode.NamedChildCount()); i++ {
			argNode := typeArgsNode.NamedChild(i)
			argType, err := e.resolveTypeExpr(argNode, lang, src)
			if err != nil {
				return nil, err
			}
			typeArgs = append(typeArgs, argType)
		}
		return &GenericType{
			Name:       string(src[baseNode.StartByte():baseNode.EndByte()]),
			TypeParams: typeArgs,
		}, nil
	}

	if parsed := parseTypeString(text); parsed != nil {
		return e.bindType(parsed), nil
	}
	return nil, fmt.Errorf("unknown type: %s", text)
}

// resolveLambdaParams extracts types from lambda params.
func (e *TypeEnv) resolveLambdaParams(params *gotreesitter.Node, lang *gotreesitter.Language, src []byte) ([]Type, error) {
	if params == nil {
		return nil, nil
	}
	var types []Type
	for i := 0; i < int(params.NamedChildCount()); i++ {
		c := params.NamedChild(i)
		switch c.Type(lang) {
		case "lambda_typed_param":
			typNode := c.ChildByFieldName("type", lang)
			if typNode == nil {
				return nil, fmt.Errorf("typed param missing type")
			}
			t, err := e.resolveTypeExpr(typNode, lang, src)
			if err != nil {
				return nil, err
			}
			types = append(types, t)
		case "identifier":
			return nil, fmt.Errorf("untyped lambda parameter: %s", string(src[c.StartByte():c.EndByte()]))
		}
	}
	return types, nil
}

func (e *TypeEnv) isCallableValueExpr(fn *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	if fn == nil {
		return false
	}
	switch fn.Type(lang) {
	case "identifier":
		_, err := e.LookupVar(string(src[fn.StartByte():fn.EndByte()]))
		return err == nil
	case "selector_expression":
		op := fn.ChildByFieldName("operand", lang)
		sel := fn.ChildByFieldName("field", lang)
		if op != nil && sel != nil && op.Type(lang) == "identifier" {
			pkgName := string(src[op.StartByte():op.EndByte()])
			if _, localErr := e.LookupVar(pkgName); localErr != nil {
				if _, impErr := e.LookupImportedType(pkgName, string(src[sel.StartByte():sel.EndByte()])); impErr == nil {
					return false
				}
			}
		}
		return true
	default:
		return true
	}
}

func inferTypeParamSubst(pattern, actual Type, tpSet map[string]bool, subst map[string]Type) {
	if pattern == nil || actual == nil || len(tpSet) == 0 {
		return
	}
	if u, ok := actual.(*UntypedConstType); ok {
		actual = u.Default()
		if actual == nil {
			return
		}
	}
	switch p := pattern.(type) {
	case *TypeParamType:
		if tpSet[p.Name] {
			if _, bound := subst[p.Name]; !bound {
				subst[p.Name] = actual
			}
		}
	case *NamedType:
		if p.Pkg == "" && tpSet[p.Name] {
			if _, bound := subst[p.Name]; !bound {
				subst[p.Name] = actual
			}
		}
	case *PointerType:
		if a, ok := actual.(*PointerType); ok {
			inferTypeParamSubst(p.Elem, a.Elem, tpSet, subst)
		}
	case *SliceType:
		if a, ok := actual.(*SliceType); ok {
			inferTypeParamSubst(p.Elem, a.Elem, tpSet, subst)
		}
	case *MapType:
		if a, ok := actual.(*MapType); ok {
			inferTypeParamSubst(p.Key, a.Key, tpSet, subst)
			inferTypeParamSubst(p.Value, a.Value, tpSet, subst)
		}
	case *ChanType:
		if a, ok := actual.(*ChanType); ok {
			inferTypeParamSubst(p.Elem, a.Elem, tpSet, subst)
		}
	case *GenericType:
		if a, ok := actual.(*GenericType); ok && p.Name == a.Name {
			for i := 0; i < len(p.TypeParams) && i < len(a.TypeParams); i++ {
				inferTypeParamSubst(p.TypeParams[i], a.TypeParams[i], tpSet, subst)
			}
		}
	case *FuncType:
		if a, ok := actual.(*FuncType); ok {
			for i := 0; i < len(p.Params) && i < len(a.Params); i++ {
				inferTypeParamSubst(p.Params[i], a.Params[i], tpSet, subst)
			}
			for i := 0; i < len(p.Results) && i < len(a.Results); i++ {
				inferTypeParamSubst(p.Results[i], a.Results[i], tpSet, subst)
			}
		}
	case *TupleType:
		if a, ok := actual.(*TupleType); ok {
			for i := 0; i < len(p.Elems) && i < len(a.Elems); i++ {
				inferTypeParamSubst(p.Elems[i], a.Elems[i], tpSet, subst)
			}
		}
	}
}

func substituteCallType(t Type, args []Type) Type {
	if p, ok := t.(*TypeParamType); ok {
		for i, name := range []string{"T", "U", "V", "K", "E"} {
			if p.Name == name && i < len(args) {
				return args[i]
			}
		}
		if len(args) > 0 {
			return args[0]
		}
	}
	return t
}
