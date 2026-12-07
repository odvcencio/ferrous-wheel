package ferrouswheel

import (
	"fmt"
	"strconv"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

type shellArgToken struct {
	isSpread bool
	expr     string // Go expression evaluating to string (or []string when isSpread)
}

// emitShellCommand lowers $`git -C {dir} status` and $"echo {msg}" into an
// argv-safe _fwNewCmd(...) expression. It NEVER invokes /bin/sh.
func (t *fwTranspiler) emitShellCommand(n *gotreesitter.Node) string {
	raw := t.text(n)
	if len(raw) < 3 || raw[0] != '$' {
		return raw
	}
	rawMode := false
	switch raw[1] {
	case '"':
		if raw[len(raw)-1] != '"' {
			return raw
		}
	case '`':
		rawMode = true
		if raw[len(raw)-1] != '`' {
			return raw
		}
	default:
		return raw
	}

	inner := raw[2 : len(raw)-1]
	tokens, err := t.tokenizeShellTemplate(inner, rawMode)
	if err != nil {
		t.transpileErrors = append(t.transpileErrors, err)
		return t.text(n)
	}
	if len(tokens) == 0 {
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("empty command template"))
		return t.text(n)
	}

	t.needsCmdHelper = true
	t.needsFmt = true
	t.needsOS = true
	t.needsStrings = true
	t.needsTime = true
	t.needsContext = true
	t.needsJSON = true

	hasSpread := false
	for _, tok := range tokens {
		if tok.isSpread {
			hasSpread = true
			break
		}
	}

	if !hasSpread {
		parts := make([]string, len(tokens))
		for i, tok := range tokens {
			parts[i] = tok.expr
		}
		return fmt.Sprintf("_fwNewCmd(%s)", strings.Join(parts, ", "))
	}

	var b strings.Builder
	b.WriteString("func() *_fwCmd {\n\tvar _argv []string\n")
	for _, tok := range tokens {
		if tok.isSpread {
			fmt.Fprintf(&b, "\t_argv = append(_argv, %s...)\n", tok.expr)
		} else {
			fmt.Fprintf(&b, "\t_argv = append(_argv, %s)\n", tok.expr)
		}
	}
	b.WriteString("\treturn _fwNewCmd(_argv...)\n}()")
	return b.String()
}

type shellSeg struct {
	isExpr   bool
	isSpread bool
	text     string
}

// tokenizeShellTemplate splits a command template into discrete argv tokens.
// Whitespace separates arguments unless inside single/double quotes or {...}.
func (t *fwTranspiler) tokenizeShellTemplate(inner string, rawMode bool) ([]shellArgToken, error) {
	var tokens []shellArgToken
	var cur []shellSeg
	var lit strings.Builder
	inToken := false

	flushLit := func() {
		if lit.Len() > 0 {
			cur = append(cur, shellSeg{text: lit.String()})
			lit.Reset()
		}
	}

	flushToken := func() error {
		flushLit()
		if !inToken && len(cur) == 0 {
			return nil
		}
		if len(cur) == 0 {
			// Empty quoted argument like "" or ''
			tokens = append(tokens, shellArgToken{expr: `""`})
			inToken = false
			return nil
		}
		if len(cur) == 1 && cur[0].isExpr {
			if cur[0].isSpread {
				tokens = append(tokens, shellArgToken{isSpread: true, expr: cur[0].text})
			} else {
				tokens = append(tokens, shellArgToken{expr: fmt.Sprintf("fmt.Sprint(%s)", cur[0].text)})
			}
			cur = nil
			inToken = false
			return nil
		}
		// Check that spread is not mixed with literal text inside one token
		for _, seg := range cur {
			if seg.isSpread {
				return fmt.Errorf("spread interpolation {...expr} must be a standalone command argument")
			}
		}
		// All literal?
		hasExpr := false
		for _, seg := range cur {
			if seg.isExpr {
				hasExpr = true
				break
			}
		}
		if !hasExpr {
			var combined strings.Builder
			for _, seg := range cur {
				combined.WriteString(seg.text)
			}
			tokens = append(tokens, shellArgToken{expr: strconv.Quote(combined.String())})
			cur = nil
			inToken = false
			return nil
		}
		// Mixed literal + interpolations -> single fmt.Sprintf argument
		var fmtBuf strings.Builder
		var args []string
		for _, seg := range cur {
			if seg.isExpr {
				fmtBuf.WriteString("%v")
				args = append(args, seg.text)
			} else {
				fmtBuf.WriteString(strings.ReplaceAll(seg.text, "%", "%%"))
			}
		}
		tokens = append(tokens, shellArgToken{
			expr: fmt.Sprintf("fmt.Sprintf(%s, %s)", strconv.Quote(fmtBuf.String()), strings.Join(args, ", ")),
		})
		cur = nil
		inToken = false
		return nil
	}

	inSQ := false
	inDQ := false
	for i := 0; i < len(inner); {
		ch := inner[i]

		// Handle backslash escapes inside $"..." (double-quoted template)
		if !rawMode && ch == '\\' && i+1 < len(inner) {
			inToken = true
			next := inner[i+1]
			switch next {
			case 'n':
				lit.WriteByte('\n')
			case 't':
				lit.WriteByte('\t')
			case 'r':
				lit.WriteByte('\r')
			case '"', '\\', '\'':
				lit.WriteByte(next)
			default:
				lit.WriteByte('\\')
				lit.WriteByte(next)
			}
			i += 2
			continue
		}

		// Inside single quotes: everything is literal until closing '
		if inSQ {
			if ch == '\'' {
				inSQ = false
				i++
				continue
			}
			lit.WriteByte(ch)
			i++
			continue
		}

		// Inside double quotes inside template: spaces stay in token, {expr} still interpolates
		if inDQ {
			if ch == '"' {
				inDQ = false
				i++
				continue
			}
			if rawMode && ch == '\\' && i+1 < len(inner) && (inner[i+1] == '"' || inner[i+1] == '\\') {
				lit.WriteByte(inner[i+1])
				i += 2
				continue
			}
			if ch == '{' {
				if i+1 < len(inner) && inner[i+1] == '{' {
					lit.WriteByte('{')
					i += 2
					continue
				}
				end := scanInterpolationEnd(inner, i+1)
				if end < 0 {
					return nil, fmt.Errorf("unclosed interpolation in command template")
				}
				flushLit()
				hole := strings.TrimSpace(inner[i+1 : end])
				if hole == "" {
					return nil, fmt.Errorf("empty interpolation in command template")
				}
				if strings.HasPrefix(hole, "...") {
					return nil, fmt.Errorf("spread interpolation {...expr} cannot appear inside quotes")
				}
				exprSrc := hole
				if transpiled, err := t.transpileInlineFWExpr(exprSrc); err == nil {
					exprSrc = transpiled
				}
				cur = append(cur, shellSeg{isExpr: true, text: exprSrc})
				i = end + 1
				continue
			}
			if ch == '}' && i+1 < len(inner) && inner[i+1] == '}' {
				lit.WriteByte('}')
				i += 2
				continue
			}
			lit.WriteByte(ch)
			i++
			continue
		}

		// Outside quotes
		switch ch {
		case ' ', '\t', '\r', '\n':
			if err := flushToken(); err != nil {
				return nil, err
			}
			i++
		case '\'':
			inSQ = true
			inToken = true
			i++
		case '"':
			inDQ = true
			inToken = true
			i++
		case '{':
			inToken = true
			if i+1 < len(inner) && inner[i+1] == '{' {
				lit.WriteByte('{')
				i += 2
				continue
			}
			end := scanInterpolationEnd(inner, i+1)
			if end < 0 {
				return nil, fmt.Errorf("unclosed interpolation in command template")
			}
			flushLit()
			hole := strings.TrimSpace(inner[i+1 : end])
			if hole == "" {
				return nil, fmt.Errorf("empty interpolation in command template")
			}
			isSpread := false
			if strings.HasPrefix(hole, "...") {
				isSpread = true
				hole = strings.TrimSpace(strings.TrimPrefix(hole, "..."))
				if hole == "" {
					return nil, fmt.Errorf("empty spread interpolation in command template")
				}
			}
			exprSrc := hole
			if transpiled, err := t.transpileInlineFWExpr(exprSrc); err == nil {
				exprSrc = transpiled
			}
			cur = append(cur, shellSeg{isExpr: true, isSpread: isSpread, text: exprSrc})
			i = end + 1
		case '}':
			inToken = true
			if i+1 < len(inner) && inner[i+1] == '}' {
				lit.WriteByte('}')
				i += 2
				continue
			}
			lit.WriteByte(ch)
			i++
		default:
			inToken = true
			lit.WriteByte(ch)
			i++
		}
	}

	if inSQ || inDQ {
		return nil, fmt.Errorf("unterminated quote in command template")
	}
	if err := flushToken(); err != nil {
		return nil, err
	}
	return tokens, nil
}

// emitMapComprehension lowers:
//
//	map{k: v for x in items if cond}
//	map{k: v for i, x in items if cond}
func (t *fwTranspiler) emitMapComprehension(n *gotreesitter.Node) string {
	entry := t.childByField(n, "entry")
	varNode := t.childByField(n, "var")
	indexNode := t.childByField(n, "index")
	iterable := t.childByField(n, "iterable")
	filter := t.childByField(n, "filter")
	if entry == nil || varNode == nil || iterable == nil {
		return t.text(n)
	}
	keyNode := t.childByField(entry, "key")
	valNode := t.childByField(entry, "value")
	if keyNode == nil || valNode == nil {
		return t.text(n)
	}

	isRange := t.nodeType(iterable) == "range_expression"
	var indexType, elemType Type

	if isRange {
		elemType = t.rangeValueType(iterable)
		if indexNode != nil {
			indexType = Primitive("int")
		}
	} else if t.typeEnv != nil {
		if iterType, err := t.typeEnv.Resolve(iterable, t.lang, t.src); err == nil {
			if t.inferCtx != nil {
				iterType = t.inferCtx.Apply(iterType)
			}
			switch it := iterType.(type) {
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
	}

	varName := t.text(varNode)
	indexName := ""
	if indexNode != nil {
		indexName = t.text(indexNode)
	}

	var keyType, valType Type
	if expMap, ok := t.expectedType.(*MapType); ok {
		keyType = t.normalizeBindingType(expMap.Key)
		valType = t.normalizeBindingType(expMap.Value)
	}

	if (keyType == nil || valType == nil) && t.typeEnv != nil {
		t.typeEnv.PushScope()
		if elemType != nil {
			t.typeEnv.RegisterVar(varName, elemType)
		}
		if indexName != "" && indexType != nil {
			t.typeEnv.RegisterVar(indexName, indexType)
		}
		if keyType == nil {
			if kt, err := t.typeEnv.Resolve(keyNode, t.lang, t.src); err == nil {
				if t.inferCtx != nil {
					kt = t.inferCtx.Apply(kt)
				}
				keyType = t.normalizeBindingType(kt)
			}
		}
		if valType == nil {
			if vt, err := t.typeEnv.Resolve(valNode, t.lang, t.src); err == nil {
				if t.inferCtx != nil {
					vt = t.inferCtx.Apply(vt)
				}
				valType = t.normalizeBindingType(vt)
			}
		}
		t.typeEnv.PopScope()
	}

	ktStr, vtStr := "any", "any"
	if keyType != nil {
		ktStr = keyType.String()
	}
	if valType != nil {
		vtStr = valType.String()
	}

	emitInLoopScope := func(node *gotreesitter.Node) string {
		if node == nil {
			return ""
		}
		return t.withTypeScope(func() {
			if elemType != nil {
				t.registerBinding(varName, elemType)
			}
			if indexName != "" && indexType != nil {
				t.registerBinding(indexName, indexType)
			}
		}, func() string {
			return t.emit(node)
		})
	}

	prevExpected := t.expectedType
	t.expectedType = nil
	filterText := emitInLoopScope(filter)
	t.expectedType = keyType
	keyText := emitInLoopScope(keyNode)
	t.expectedType = valType
	valText := emitInLoopScope(valNode)
	t.expectedType = prevExpected

	var loopHeader string
	var loopPreamble string
	if isRange {
		start := t.childByField(iterable, "start")
		end := t.childByField(iterable, "end")
		if start != nil && end != nil {
			op := rangeUpperOp(iterable, t.lang, t.src)
			loopVar := loopCounterVarName(varName)
			if indexName != "" {
				idxVar := loopCounterVarName(indexName)
				if idxVar == loopVar {
					idxVar = "_fwIdx"
				}
				loopHeader = fmt.Sprintf("for %s, %s := 0, %s; %s %s %s; %s, %s = %s+1, %s+1 {",
					idxVar, loopVar, t.emit(start), loopVar, op, t.emit(end), idxVar, loopVar, idxVar, loopVar)
				if indexName != "_" {
					loopPreamble = fmt.Sprintf("\t\t_ = %s\n", idxVar)
				}
			} else {
				loopHeader = fmt.Sprintf("for %s := %s; %s %s %s; %s++ {",
					loopVar, t.emit(start), loopVar, op, t.emit(end), loopVar)
			}
		}
	}
	if loopHeader == "" {
		if indexName != "" {
			loopHeader = fmt.Sprintf("for %s, %s := range %s {", indexName, varName, t.emit(iterable))
		} else {
			// For maps with single var (`for k in myMap`), Go range yields key as first var;
			// for slices/strings, value is the second var.
			isMapIter := false
			if t.typeEnv != nil {
				if iterType, err := t.typeEnv.Resolve(iterable, t.lang, t.src); err == nil {
					if t.inferCtx != nil {
						iterType = t.inferCtx.Apply(iterType)
					}
					_, isMapIter = iterType.(*MapType)
				}
			}
			if isMapIter {
				loopHeader = fmt.Sprintf("for %s := range %s {", varName, t.emit(iterable))
			} else {
				loopHeader = fmt.Sprintf("for _, %s := range %s {", varName, t.emit(iterable))
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "func() map[%s]%s {\n", ktStr, vtStr)
	fmt.Fprintf(&b, "\t_result := make(map[%s]%s)\n", ktStr, vtStr)
	fmt.Fprintf(&b, "\t%s\n", loopHeader)
	if loopPreamble != "" {
		b.WriteString(loopPreamble)
	}
	if filter != nil {
		fmt.Fprintf(&b, "\t\tif %s {\n", filterText)
		fmt.Fprintf(&b, "\t\t\t_result[%s] = %s\n", keyText, valText)
		fmt.Fprintf(&b, "\t\t}\n")
	} else {
		fmt.Fprintf(&b, "\t\t_result[%s] = %s\n", keyText, valText)
	}
	b.WriteString("\t}\n")
	b.WriteString("\treturn _result\n")
	b.WriteString("}()")
	return b.String()
}

// emitFlagsBlock lowers declarative CLI flags into standard Go flag.* calls:
//
//	flags! {
//	    dry_run: bool = false, short: "n", "preview without executing"
//	    port: int = 8080, "listen port"
//	}
func (t *fwTranspiler) emitFlagsBlock(n *gotreesitter.Node) string {
	t.needsFlag = true

	var fields []*gotreesitter.Node
	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if c != nil && t.nodeType(c) == "flag_field" {
			fields = append(fields, c)
		}
	}

	var b strings.Builder
	var verboseBoolVar, quietBoolVar string

	for _, f := range fields {
		nameNode := t.childByField(f, "name")
		typeNode := t.childByField(f, "type")
		defNode := t.childByField(f, "default")
		shortNode := t.childByField(f, "short")
		usageNode := t.childByField(f, "usage")
		if nameNode == nil || typeNode == nil {
			continue
		}

		varName := t.text(nameNode)
		typeText := strings.TrimSpace(t.text(typeNode))
		cliName := strings.ReplaceAll(varName, "_", "-")

		usage := `""`
		if usageNode != nil {
			usage = t.emit(usageNode)
		}

		shortName := ""
		if shortNode != nil {
			optNode := t.childByField(shortNode, "option")
			valNode := t.childByField(shortNode, "value")
			if optNode == nil || t.text(optNode) != "short" {
				optText := ""
				if optNode != nil {
					optText = t.text(optNode)
				}
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("unknown flag option %q (expected \"short\")", optText))
				continue
			}
			if valNode != nil {
				unquoted, err := strconv.Unquote(t.text(valNode))
				if err != nil || unquoted == "" {
					t.transpileErrors = append(t.transpileErrors, fmt.Errorf("invalid short flag name for %s", varName))
					continue
				}
				shortName = strings.TrimLeft(unquoted, "-")
			}
		}

		// Determine Go flag.*Var registration
		var regFn, zeroDef string
		var goType Type
		isStringSlice := false
		switch typeText {
		case "bool":
			regFn, zeroDef, goType = "flag.BoolVar", "false", Primitive("bool")
			if varName == "verbose" {
				verboseBoolVar = varName
			} else if varName == "quiet" {
				quietBoolVar = varName
			}
		case "string":
			regFn, zeroDef, goType = "flag.StringVar", `""`, Primitive("string")
		case "int":
			regFn, zeroDef, goType = "flag.IntVar", "0", Primitive("int")
		case "int64":
			regFn, zeroDef, goType = "flag.Int64Var", "0", Primitive("int64")
		case "uint":
			regFn, zeroDef, goType = "flag.UintVar", "0", Primitive("uint")
		case "uint64":
			regFn, zeroDef, goType = "flag.Uint64Var", "0", Primitive("uint64")
		case "float64":
			regFn, zeroDef, goType = "flag.Float64Var", "0", Primitive("float64")
		case "time.Duration":
			t.needsTime = true
			regFn, zeroDef, goType = "flag.DurationVar", "0", &NamedType{Pkg: "time", Name: "Duration"}
		case "[]string":
			isStringSlice = true
			t.needsFlagSliceHelper = true
			t.needsStrings = true
			goType = &SliceType{Elem: Primitive("string")}
		default:
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("unsupported flag type %q for %s (supported: bool, string, int, int64, uint, uint64, float64, time.Duration, []string)", typeText, varName))
			continue
		}

		defExpr := zeroDef
		if defNode != nil {
			prevExp := t.expectedType
			t.expectedType = goType
			defExpr = t.emit(defNode)
			t.expectedType = prevExp
		}

		if isStringSlice {
			if defNode != nil {
				fmt.Fprintf(&b, "%s := %s\n", varName, defExpr)
			} else {
				fmt.Fprintf(&b, "var %s []string\n", varName)
			}
			holder := t.nextTempName("FlagSlice")
			fmt.Fprintf(&b, "%s := &_fwStringSliceFlag{dst: &%s}\n", holder, varName)
			fmt.Fprintf(&b, "flag.Var(%s, %q, %s)\n", holder, cliName, usage)
			if shortName != "" {
				fmt.Fprintf(&b, "flag.Var(%s, %q, %s)\n", holder, shortName, usage)
			}
		} else {
			fmt.Fprintf(&b, "var %s %s\n", varName, typeText)
			fmt.Fprintf(&b, "%s(&%s, %q, %s, %s)\n", regFn, varName, cliName, defExpr, usage)
			if shortName != "" {
				fmt.Fprintf(&b, "%s(&%s, %q, %s, %s)\n", regFn, varName, shortName, defExpr, usage)
			}
		}

		t.registerBinding(varName, goType)
	}

	b.WriteString("flag.Parse()")
	if t.fileUsesLogging {
		if verboseBoolVar != "" {
			t.needsSlog = true
			fmt.Fprintf(&b, "\nif %s {\n\t_fwSetLogLevel(slog.LevelDebug)\n}", verboseBoolVar)
		}
		if quietBoolVar != "" {
			t.needsSlog = true
			fmt.Fprintf(&b, "\nif %s {\n\t_fwSetLogLevel(slog.LevelWarn)\n}", quietBoolVar)
		}
	}
	return b.String()
}

// splitFStringDebugEquals checks if an f-string hole uses Python-style debug syntax:
//
//	{count=}         -> prefix="count=", rest="count", isDebug=true
//	{a + b = }       -> prefix="a + b = ", rest="a + b", isDebug=true
//	{ratio=:.2f}     -> prefix="ratio=", rest="ratio:.2f", isDebug=true
//	{a == b}         -> isDebug=false
func splitFStringDebugEquals(hole string) (prefix, rest string, isDebug bool) {
	// First check if there's a top-level format spec `:<spec>` so we only inspect
	// the expression portion before it.
	exprPart, specPart := splitFStringFormatSpec(hole)
	trimmed := strings.TrimRight(exprPart, " \t")
	if len(trimmed) < 2 || trimmed[len(trimmed)-1] != '=' {
		return "", hole, false
	}
	prev := trimmed[len(trimmed)-2]
	if prev == '=' || prev == '!' || prev == '<' || prev == '>' || prev == ':' {
		return "", hole, false
	}
	// Make sure the trailing `=` is at nesting depth 0 (not inside quotes/parens).
	paren, brack, brace := 0, 0, 0
	inDQ, inSQ, inBQ := false, false, false
	eqIdx := len(trimmed) - 1
	for i := 0; i < eqIdx; i++ {
		ch := trimmed[i]
		switch {
		case inDQ:
			if ch == '\\' {
				i++
			} else if ch == '"' {
				inDQ = false
			}
		case inSQ:
			if ch == '\\' {
				i++
			} else if ch == '\'' {
				inSQ = false
			}
		case inBQ:
			if ch == '`' {
				inBQ = false
			}
		default:
			switch ch {
			case '"':
				inDQ = true
			case '\'':
				inSQ = true
			case '`':
				inBQ = true
			case '(':
				paren++
			case ')':
				if paren > 0 {
					paren--
				}
			case '[':
				brack++
			case ']':
				if brack > 0 {
					brack--
				}
			case '{':
				brace++
			case '}':
				if brace > 0 {
					brace--
				}
			}
		}
	}
	if inDQ || inSQ || inBQ || paren != 0 || brack != 0 || brace != 0 {
		return "", hole, false
	}

	lhs := strings.TrimSpace(trimmed[:eqIdx])
	if lhs == "" {
		return "", hole, false
	}
	if specPart != "" {
		return exprPart, lhs + ":" + specPart, true
	}
	return exprPart, lhs, true
}

func treeUsesLogging(root *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if root == nil || lang == nil {
		return false
	}
	found := false
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || found {
			return
		}
		switch n.Type(lang) {
		case "log_statement", "log_with_block", "log_time_block", "log_config":
			found = true
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return found
}

func fwCmdPointerType() Type {
	return &PointerType{Elem: &NamedType{Name: "_fwCmd"}}
}

func resolveFWCmdMethod(objType Type, methodName string) (Type, bool) {
	ptr, ok := objType.(*PointerType)
	if !ok {
		return nil, false
	}
	named, ok := ptr.Elem.(*NamedType)
	if !ok || named.Pkg != "" || named.Name != "_fwCmd" {
		return nil, false
	}
	cmdPtr := fwCmdPointerType()
	switch methodName {
	case "Cwd", "Dir":
		return &FuncType{Params: []Type{Primitive("string")}, Results: []Type{cmdPtr}}, true
	case "Env":
		return &FuncType{Params: []Type{Primitive("string"), Primitive("string")}, Results: []Type{cmdPtr}}, true
	case "Stdin":
		return &FuncType{Params: []Type{&NamedType{Pkg: "io", Name: "Reader"}}, Results: []Type{cmdPtr}}, true
	case "StdinString":
		return &FuncType{Params: []Type{Primitive("string")}, Results: []Type{cmdPtr}}, true
	case "Timeout":
		return &FuncType{Params: []Type{&NamedType{Pkg: "time", Name: "Duration"}}, Results: []Type{cmdPtr}}, true
	case "Text", "Raw":
		return &FuncType{Results: []Type{Primitive("string"), Primitive("error")}}, true
	case "Bytes":
		return &FuncType{Results: []Type{&SliceType{Elem: Primitive("byte")}, Primitive("error")}}, true
	case "Lines":
		return &FuncType{Results: []Type{&SliceType{Elem: Primitive("string")}, Primitive("error")}}, true
	case "Output":
		return &FuncType{Results: []Type{&NamedType{Name: "_fwCmdResult"}, Primitive("error")}}, true
	case "Decode":
		return &FuncType{Params: []Type{Primitive("any")}, Results: []Type{Primitive("error")}}, true
	case "Run", "Quiet":
		return &FuncType{Results: []Type{Primitive("error")}}, true
	case "Ok":
		return &FuncType{Results: []Type{Primitive("bool")}}, true
	default:
		return nil, false
	}
}
