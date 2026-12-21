package ferrouswheel

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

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
	hasLitOrQuote := false

	flushLit := func() {
		if lit.Len() > 0 {
			cur = append(cur, shellSeg{text: lit.String()})
			lit.Reset()
			hasLitOrQuote = true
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
			hasLitOrQuote = false
			return nil
		}
		if len(cur) == 1 && cur[0].isExpr {
			if cur[0].isSpread {
				if hasLitOrQuote {
					return fmt.Errorf("spread interpolation {...expr} must be a standalone command argument")
				}
				tokens = append(tokens, shellArgToken{isSpread: true, expr: cur[0].text})
			} else {
				tokens = append(tokens, shellArgToken{expr: fmt.Sprintf("fmt.Sprint(%s)", cur[0].text)})
			}
			cur = nil
			inToken = false
			hasLitOrQuote = false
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
			hasLitOrQuote = false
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
		hasLitOrQuote = false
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
				if strings.HasPrefix(hole, "...") || strings.HasSuffix(hole, "...") {
					return nil, fmt.Errorf("spread interpolation {...expr} / {expr...} cannot appear inside quotes")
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
			hasLitOrQuote = true
			i++
		case '"':
			inDQ = true
			inToken = true
			hasLitOrQuote = true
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
			} else if strings.HasSuffix(hole, "...") {
				isSpread = true
				hole = strings.TrimSpace(strings.TrimSuffix(hole, "..."))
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
	seenNames := make(map[string]bool)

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
		cliName, cliAliases := flagNamesForVar(varName)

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
				if shortName == "" || strings.ContainsAny(shortName, "= \t\r\n") {
					t.transpileErrors = append(t.transpileErrors, fmt.Errorf("invalid short flag name %q for %s", unquoted, varName))
					continue
				}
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

		if seenNames[cliName] {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duplicate flag name %q for %s", cliName, varName))
			continue
		}
		seenNames[cliName] = true
		fieldSeen := map[string]bool{cliName: true}

		defExpr := zeroDef
		if defNode != nil {
			prevExp := t.expectedType
			t.expectedType = goType
			defExpr = t.emit(defNode)
			t.expectedType = prevExp
			if !isStringSlice && !isFlagLiteralDefault(t.nodeType(defNode)) {
				defVar := t.nextTempName("FlagDef")
				fmt.Fprintf(&b, "var %s %s = %s\n", defVar, typeText, defExpr)
				defExpr = defVar
			}
		}

		registerAlias := func(alias string) {
			if alias == "" || fieldSeen[alias] {
				return
			}
			if seenNames[alias] {
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duplicate flag alias %q for %s", alias, varName))
				return
			}
			fieldSeen[alias] = true
			seenNames[alias] = true
			aliasUsage := fmt.Sprintf("%q", "alias for --"+cliName)
			if isStringSlice {
				return
			}
			fmt.Fprintf(&b, "%s(&%s, %q, %s, %s)\n", regFn, varName, alias, defExpr, aliasUsage)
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
			for _, alias := range cliAliases {
				if alias == "" || fieldSeen[alias] {
					continue
				}
				if seenNames[alias] {
					t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duplicate flag alias %q for %s", alias, varName))
					continue
				}
				fieldSeen[alias] = true
				seenNames[alias] = true
				fmt.Fprintf(&b, "flag.Var(%s, %q, %q)\n", holder, alias, "alias for --"+cliName)
			}
			if shortName != "" && !fieldSeen[shortName] {
				if seenNames[shortName] {
					t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duplicate short flag %q for %s", shortName, varName))
				} else {
					fieldSeen[shortName] = true
					seenNames[shortName] = true
					fmt.Fprintf(&b, "flag.Var(%s, %q, %s)\n", holder, shortName, usage)
				}
			}
		} else {
			fmt.Fprintf(&b, "var %s %s\n", varName, typeText)
			fmt.Fprintf(&b, "%s(&%s, %q, %s, %s)\n", regFn, varName, cliName, defExpr, usage)
			for _, alias := range cliAliases {
				registerAlias(alias)
			}
			if shortName != "" && !fieldSeen[shortName] {
				if seenNames[shortName] {
					t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duplicate short flag %q for %s", shortName, varName))
				} else {
					fieldSeen[shortName] = true
					seenNames[shortName] = true
					fmt.Fprintf(&b, "%s(&%s, %q, %s, %s)\n", regFn, varName, shortName, defExpr, usage)
				}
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

func isFlagLiteralDefault(nodeType string) bool {
	switch nodeType {
	case "int_literal", "float_literal", "interpreted_string_literal", "raw_string_literal", "true", "false", "duration_literal":
		return true
	}
	return false
}

// camelToKebab converts camelCase, PascalCase, and snake_case flag names to kebab-case.
// Examples: dryRun -> dry-run, skipLocalGate -> skip-local-gate, httpURL -> http-url, dry_run -> dry-run.
func camelToKebab(name string) string {
	rs := []rune(name)
	var b strings.Builder
	for i, r := range rs {
		if r == '_' || r == '-' {
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
			continue
		}
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := rs[i-1]
				prevLowerOrDigit := unicode.IsLower(prev) || unicode.IsDigit(prev)
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if (prevLowerOrDigit || (unicode.IsUpper(prev) && nextLower)) &&
					b.Len() > 0 && b.String()[b.Len()-1] != '-' {
					b.WriteByte('-')
				}
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// flagNamesForVar returns the primary CLI flag name (kebab-case) and compatible aliases.
func flagNamesForVar(varName string) (primary string, aliases []string) {
	primary = camelToKebab(varName)
	seen := map[string]bool{primary: true}
	addAlias := func(a string) {
		if a == "" || seen[a] {
			return
		}
		seen[a] = true
		aliases = append(aliases, a)
	}
	// Preserve legacy underscore-to-hyphen form and original camelCase identifier as aliases.
	addAlias(strings.ReplaceAll(varName, "_", "-"))
	addAlias(varName)
	return primary, aliases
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

func isFWCmdType(typ Type) bool {
	ptr, ok := typ.(*PointerType)
	if !ok {
		return false
	}
	named, ok := ptr.Elem.(*NamedType)
	return ok && named.Pkg == "" && named.Name == "_fwCmd"
}

func isNilableType(typ Type) bool {
	if typ == nil {
		return false
	}
	switch t := typ.(type) {
	case *PointerType, *SliceType, *MapType, *ChanType, *FuncType, *InterfaceType:
		return true
	case *NamedType:
		return isNilableType(t.Underlying)
	case Primitive:
		switch string(t) {
		case "any", "interface{}", "error":
			return true
		}
	}
	return false
}

func resolveFWCmdMethod(objType Type, methodName string) (Type, bool) {
	if !isFWCmdType(objType) {
		return nil, false
	}
	cmdPtr := fwCmdPointerType()
	switch methodName {
	case "Pipe":
		return &FuncType{Params: []Type{cmdPtr}, Results: []Type{cmdPtr}}, true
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
	case "Run", "Quiet", "Stream":
		return &FuncType{Results: []Type{Primitive("error")}}, true
	case "Tee":
		return &FuncType{Results: []Type{&NamedType{Name: "_fwCmdResult"}, Primitive("error")}}, true
	case "Combined":
		return &FuncType{Results: []Type{Primitive("string"), Primitive("error")}}, true
	case "JSON":
		return &FuncType{Results: []Type{&MapType{Key: Primitive("string"), Value: Primitive("any")}, Primitive("error")}}, true
	case "Dig":
		return &FuncType{Params: []Type{Primitive("any")}, Results: []Type{Primitive("any"), Primitive("error")}}, true
	case "DigString":
		return &FuncType{Params: []Type{Primitive("any")}, Results: []Type{Primitive("string"), Primitive("error")}}, true
	case "DigInt":
		return &FuncType{Params: []Type{Primitive("any")}, Results: []Type{Primitive("int"), Primitive("error")}}, true
	case "Ok":
		return &FuncType{Results: []Type{Primitive("bool")}}, true
	default:
		return nil, false
	}
}

func fwPolyglotTypeName(typ Type) string {
	if ptr, ok := typ.(*PointerType); ok {
		typ = ptr.Elem
	}
	if named, ok := typ.(*NamedType); ok && named.Pkg == "" {
		return named.Name
	}
	return ""
}

func resolveFWPolyglotMember(objType Type, memberName string) (Type, bool) {
	switch fwPolyglotTypeName(objType) {
	case "_fwSQLQuery":
		sqlDB := &PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}
		ctxType := &NamedType{Pkg: "context", Name: "Context"}
		switch memberName {
		case "SQL":
			return Primitive("string"), true
		case "Args":
			return &SliceType{Elem: Primitive("any")}, true
		case "QuestionSQL", "Explain":
			return &FuncType{Results: []Type{Primitive("string")}}, true
		case "Query":
			return &FuncType{Params: []Type{sqlDB}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Rows"}}, Primitive("error")}}, true
		case "QueryContext":
			return &FuncType{Params: []Type{ctxType, sqlDB}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Rows"}}, Primitive("error")}}, true
		case "QueryRow":
			return &FuncType{Params: []Type{sqlDB}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Row"}}}}, true
		case "QueryRowContext":
			return &FuncType{Params: []Type{ctxType, sqlDB}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Row"}}}}, true
		case "Exec":
			return &FuncType{Params: []Type{sqlDB}, Results: []Type{&NamedType{Pkg: "sql", Name: "Result"}, Primitive("error")}}, true
		case "ExecContext":
			return &FuncType{Params: []Type{ctxType, sqlDB}, Results: []Type{&NamedType{Pkg: "sql", Name: "Result"}, Primitive("error")}}, true
		}
	case "_fwGSXNode":
		switch memberName {
		case "Tag", "Text":
			return Primitive("string"), true
		case "Raw", "IsFragment":
			return Primitive("bool"), true
		case "Attrs":
			return &SliceType{Elem: Primitive("[2]string")}, true
		case "Children":
			return &SliceType{Elem: fwGSXNodePointerType()}, true
		case "Render", "String":
			return &FuncType{Results: []Type{Primitive("string")}}, true
		case "WriteTo":
			return &FuncType{Params: []Type{&NamedType{Pkg: "io", Name: "Writer"}}, Results: []Type{Primitive("int64"), Primitive("error")}}, true
		}
	case "_fwSelenaShader":
		switch memberName {
		case "Name", "WGSL", "GLSL", "Metal", "GLES":
			return Primitive("string"), true
		case "UniformSize":
			return Primitive("int"), true
		case "Params":
			return &SliceType{Elem: &NamedType{Name: "_fwSelenaParam"}}, true
		case "Pack":
			return &FuncType{Params: []Type{&MapType{Key: Primitive("string"), Value: Primitive("any")}}, Results: []Type{&SliceType{Elem: Primitive("byte")}, Primitive("error")}}, true
		}
	case "_fwElioKernel":
		switch memberName {
		case "Name", "WGSL", "GLSL", "Metal":
			return Primitive("string"), true
		case "Workgroup":
			return Primitive("[3]uint32"), true
		case "Bindings":
			return &SliceType{Elem: &NamedType{Name: "_fwElioBinding"}}, true
		case "GatherEligible":
			return Primitive("bool"), true
		case "GatherReasons":
			return &SliceType{Elem: Primitive("string")}, true
		case "DispatchGroups":
			return &FuncType{Params: []Type{Primitive("uint32"), Primitive("uint32"), Primitive("uint32")}, Results: []Type{Primitive("[3]uint32")}}, true
		case "ValidateDispatch":
			return &FuncType{Params: []Type{Primitive("uint32"), Primitive("uint32"), Primitive("uint32")}, Results: []Type{Primitive("error")}}, true
		}
	}
	return nil, false
}

// isResultType checks if typ is Result[T] and returns T (may be nil if unknown).
func isResultType(typ Type) (Type, bool) {
	if typ == nil {
		return nil, false
	}
	switch t := typ.(type) {
	case *GenericType:
		if t.Name == "Result" {
			if len(t.TypeParams) == 1 {
				return t.TypeParams[0], true
			}
			return nil, true
		}
	case *NamedType:
		if t.Pkg == "" && (t.Name == "Result" || strings.HasPrefix(t.Name, "Result[")) {
			return nil, true
		}
	}
	return nil, false
}

// isOptionType checks if typ is Option[T] and returns T (may be nil if unknown).
func isOptionType(typ Type) (Type, bool) {
	if typ == nil {
		return nil, false
	}
	switch t := typ.(type) {
	case *GenericType:
		if t.Name == "Option" {
			if len(t.TypeParams) == 1 {
				return t.TypeParams[0], true
			}
			return nil, true
		}
	case *NamedType:
		if t.Pkg == "" && (t.Name == "Option" || strings.HasPrefix(t.Name, "Option[")) {
			return nil, true
		}
	}
	return nil, false
}

// resultTypeInnerText extracts T from a return type text like "Result[string]".
func resultTypeInnerText(typeText string) (string, bool) {
	s := strings.TrimSpace(typeText)
	if strings.HasPrefix(s, "Result[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[len("Result[") : len(s)-1])
		if inner != "" {
			return inner, true
		}
	}
	return "", false
}

// flattenOrPatterns splits top-level `a | b | c` binary expressions in match arm patterns.
func flattenOrPatterns(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []*gotreesitter.Node {
	if n == nil || n.Type(lang) != "binary_expression" {
		return []*gotreesitter.Node{n}
	}
	op := n.ChildByFieldName("operator", lang)
	if op == nil || string(src[op.StartByte():op.EndByte()]) != "|" {
		return []*gotreesitter.Node{n}
	}
	left := n.ChildByFieldName("left", lang)
	right := n.ChildByFieldName("right", lang)
	if left == nil || right == nil {
		return []*gotreesitter.Node{n}
	}
	out := flattenOrPatterns(left, lang, src)
	out = append(out, flattenOrPatterns(right, lang, src)...)
	return out
}

// inExprIsNegated reports whether an in_expression uses the `!in` operator.
func inExprIsNegated(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	if n == nil || lang == nil {
		return false
	}
	elem := n.ChildByFieldName("elem", lang)
	cont := n.ChildByFieldName("container", lang)
	if elem == nil || cont == nil || elem.EndByte() >= cont.StartByte() || int(cont.StartByte()) > len(src) {
		return false
	}
	between := string(stripLineComments(src[elem.EndByte():cont.StartByte()]))
	return strings.Contains(between, "!in")
}

type resolvedVariantPattern struct {
	cond      string
	negCond   string
	preBind   []string
	bindTypes []Type
	bindings  []string
}

func (t *fwTranspiler) resolveVariantPattern(n, pattern *gotreesitter.Node, tmpVar string, valType Type, errCtx string) (resolvedVariantPattern, bool) {
	variantNode := t.childByField(pattern, "variant")
	if variantNode == nil {
		return resolvedVariantPattern{}, false
	}
	variantName := t.text(variantNode)
	var bindings []string
	for i := 0; i < int(pattern.ChildCount()); i++ {
		if pattern.FieldNameForChild(i, t.lang) == "binding" {
			if c := pattern.Child(i); c != nil {
				bindings = append(bindings, t.text(c))
			}
		}
	}

	var cond, negCond string
	var preBind []string
	var bindTypes []Type

	switch variantName {
	case "Some":
		cond = fmt.Sprintf("%s.IsSome()", tmpVar)
		negCond = "!" + cond
		if len(bindings) > 0 && bindings[0] != "_" {
			preBind = append(preBind, fmt.Sprintf("%s := %s.Unwrap()", bindings[0], tmpVar))
			if inner, ok := isOptionType(valType); ok && inner != nil {
				bindTypes = []Type{inner}
			}
		}
	case "Ok":
		cond = fmt.Sprintf("%s.IsOk()", tmpVar)
		negCond = "!" + cond
		if len(bindings) > 0 && bindings[0] != "_" {
			preBind = append(preBind, fmt.Sprintf("%s := %s.Unwrap()", bindings[0], tmpVar))
			if inner, ok := isResultType(valType); ok && inner != nil {
				bindTypes = []Type{inner}
			}
		}
	case "Err":
		cond = fmt.Sprintf("%s.IsErr()", tmpVar)
		negCond = "!" + cond
		if len(bindings) > 0 && bindings[0] != "_" {
			preBind = append(preBind, fmt.Sprintf("%s := %s.UnwrapErr()", bindings[0], tmpVar))
			bindTypes = []Type{Primitive("error")}
		}
	default:
		var enumType *EnumType
		if t.typeEnv != nil {
			enumType = t.typeEnv.resolveEnumForType(valType)
			if enumType == nil {
				for _, e := range t.typeEnv.Enums() {
					if _, ok := e.Variants[variantName]; ok {
						enumType = e
						break
					}
				}
			}
		}
		if enumType == nil {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("unknown variant %q in %s", variantName, errCtx))
			return resolvedVariantPattern{}, false
		}
		cond = fmt.Sprintf("%s.tag == %s%s", tmpVar, enumType.Name, variantName)
		negCond = fmt.Sprintf("%s.tag != %s%s", tmpVar, enumType.Name, variantName)
		fieldPfx := strings.ToLower(variantName)
		payloadTypes := enumType.Variants[variantName]
		for idx, bn := range bindings {
			if bn != "_" {
				preBind = append(preBind, fmt.Sprintf("%s := %s.%s%d", bn, tmpVar, fieldPfx, idx))
			}
		}
		bindTypes = payloadTypes
	}

	return resolvedVariantPattern{
		cond:      cond,
		negCond:   negCond,
		preBind:   preBind,
		bindTypes: bindTypes,
		bindings:  bindings,
	}, true
}

// emitIfLetVariant lowers `if let Variant(a, b) = expr { ... } else { ... }`:
// supports Option's Some(v), Result's Ok(v)/Err(e), and user-defined enum variants.
func (t *fwTranspiler) emitIfLetVariant(n, pattern, value *gotreesitter.Node) string {
	valExpr := t.emit(value)
	valType := t.resolvedType(value)
	tmpVar := t.nextTempName("IfLet")

	resolved, ok := t.resolveVariantPattern(n, pattern, tmpVar, valType, "if let")
	if !ok {
		return t.text(n)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "if %s := %s; %s", tmpVar, valExpr, resolved.cond)

	blockFound := false
	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if t.nodeType(c) != "block" {
			continue
		}
		if !blockFound {
			bodyOut := t.emitScopedNode(c, func() {
				for idx, bn := range resolved.bindings {
					if bn == "_" {
						continue
					}
					var bt Type
					if idx < len(resolved.bindTypes) {
						bt = resolved.bindTypes[idx]
					}
					t.registerLetBinding(bn, bt, false)
				}
			})
			inner := strings.TrimSpace(stripOuterBraces(bodyOut))
			b.WriteString(" {\n")
			for _, pb := range resolved.preBind {
				b.WriteString("\t" + pb + "\n")
			}
			if inner != "" {
				b.WriteString(indentLines(inner, "\t") + "\n")
			}
			b.WriteString("}")
			blockFound = true
		} else {
			b.WriteString(" else ")
			b.WriteString(t.emit(c))
		}
	}
	return b.String()
}

// emitGuardLet lowers:
//   - guard let Some(v) = opt [where cond] else ... / Ok(v) / Err(e) / EnumVariant(a, b)
//   - guard let x = m[k] [where cond] else ...      (map comma-ok or 2-tuple (T, bool))
//   - guard let x = opt [where cond] else ...       (Option[T] unwrap)
//   - guard let x = ptr [where cond] else ...       (pointer / nilable nil-check)
//   - guard let x = expr where cond else ...        (bind + predicate guard)
func (t *fwTranspiler) emitGuardLet(n *gotreesitter.Node) string {
	pattern := t.childByField(n, "pattern")
	value := t.childByField(n, "value")
	whereNode := t.childByField(n, "where")
	body := t.childByField(n, "body")
	if pattern == nil || value == nil || body == nil {
		return t.text(n)
	}
	isMut := t.childByField(n, "mutable") != nil

	var elseBody string
	if t.nodeType(body) != "block" {
		inner := t.withStatementHoist(func() string {
			return t.emit(body)
		})
		elseBody = "{\n\t" + strings.ReplaceAll(inner, "\n", "\n\t") + "\n}"
	} else {
		elseBody = t.emit(body)
	}

	valExpr := t.emit(value)
	valType := t.resolvedType(value)

	appendWhereCheck := func(b *strings.Builder) {
		if whereNode == nil {
			return
		}
		t.hoistTryStack = append(t.hoistTryStack, nil)
		whereExpr := t.emit(whereNode)
		top := len(t.hoistTryStack) - 1
		whereHoisted := t.hoistTryStack[top]
		t.hoistTryStack = t.hoistTryStack[:top]
		for _, h := range whereHoisted {
			b.WriteByte('\n')
			b.WriteString(h)
		}
		fmt.Fprintf(b, "\nif !(%s) %s", whereExpr, elseBody)
	}

	if t.nodeType(pattern) == "if_let_variant" {
		tmpVar := t.nextTempName("GuardLet")
		resolved, ok := t.resolveVariantPattern(n, pattern, tmpVar, valType, "guard let")
		if !ok {
			return t.text(n)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s := %s\nif %s %s", tmpVar, valExpr, resolved.negCond, elseBody)
		for _, pb := range resolved.preBind {
			b.WriteByte('\n')
			b.WriteString(pb)
		}
		for idx, bn := range resolved.bindings {
			if bn == "_" {
				continue
			}
			var bt Type
			if idx < len(resolved.bindTypes) {
				bt = resolved.bindTypes[idx]
			}
			t.registerLetBinding(bn, bt, isMut)
		}
		appendWhereCheck(&b)
		return b.String()
	}

	varName := t.text(pattern)

	// Map index or (T, bool) comma-ok form
	var okElemType Type
	isCommaBool := false
	if t.nodeType(value) == "index_expression" && t.typeEnv != nil {
		if obj := t.childByField(value, "operand"); obj != nil {
			if mt, ok := t.resolvedType(obj).(*MapType); ok {
				isCommaBool = true
				okElemType = mt.Value
			}
		}
	}
	if tup, ok := valType.(*TupleType); ok && len(tup.Elems) == 2 && isBoolType(tup.Elems[1]) {
		isCommaBool = true
		okElemType = tup.Elems[0]
	}

	if isCommaBool {
		okVar := t.nextTempName("GuardOk")
		if varName != "_" {
			t.registerLetBinding(varName, okElemType, isMut)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s, %s := %s\nif !%s %s", varName, okVar, valExpr, okVar, elseBody)
		appendWhereCheck(&b)
		return b.String()
	}

	// Identifier unwrap of Option[T]
	if inner, isOpt := isOptionType(valType); isOpt {
		tmpVar := t.nextTempName("GuardLet")
		var b strings.Builder
		fmt.Fprintf(&b, "%s := %s\nif !%s.IsSome() %s",
			tmpVar, valExpr, tmpVar, elseBody)
		if varName != "_" {
			t.registerLetBinding(varName, inner, isMut)
			fmt.Fprintf(&b, "\n%s := %s.Unwrap()", varName, tmpVar)
		}
		appendWhereCheck(&b)
		return b.String()
	}

	bindVar := varName
	if varName == "_" {
		bindVar = t.nextTempName("GuardDiscard")
	} else {
		t.registerLetBinding(varName, valType, isMut)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s := %s", bindVar, valExpr)
	if whereNode == nil || isNilableType(valType) {
		fmt.Fprintf(&b, "\nif %s == nil %s", bindVar, elseBody)
	}
	appendWhereCheck(&b)
	return b.String()
}
