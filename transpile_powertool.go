package ferrouswheel

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

type hoistedRegex struct {
	name    string
	pattern string
}

type fnCacheConfig struct {
	enabled      bool
	ttlExpr      string
	maxExpr      string
	singleflight bool
}

type fnCacheParam struct {
	name     string
	typeExpr string
}

type durationUnitSpec struct {
	suffix string
	goUnit string
	nanos  int64
}

var durationUnits = []durationUnitSpec{
	{suffix: "ns", goUnit: "time.Nanosecond", nanos: 1},
	{suffix: "µs", goUnit: "time.Microsecond", nanos: 1000},
	{suffix: "us", goUnit: "time.Microsecond", nanos: 1000},
	{suffix: "ms", goUnit: "time.Millisecond", nanos: 1000 * 1000},
	{suffix: "s", goUnit: "time.Second", nanos: 1000 * 1000 * 1000},
	{suffix: "m", goUnit: "time.Minute", nanos: 60 * 1000 * 1000 * 1000},
	{suffix: "h", goUnit: "time.Hour", nanos: 3600 * 1000 * 1000 * 1000},
	{suffix: "d", goUnit: "24 * time.Hour", nanos: 24 * 3600 * 1000 * 1000 * 1000},
}

type sizeUnitSpec struct {
	suffix string
	mult   int64
}

var sizeUnits = []sizeUnitSpec{
	{suffix: "TiB", mult: 1 << 40},
	{suffix: "GiB", mult: 1 << 30},
	{suffix: "MiB", mult: 1 << 20},
	{suffix: "KiB", mult: 1 << 10},
	{suffix: "TB", mult: 1 << 40},
	{suffix: "GB", mult: 1 << 30},
	{suffix: "MB", mult: 1 << 20},
	{suffix: "KB", mult: 1 << 10},
	{suffix: "B", mult: 1},
}

func nodeTreeContainsType(root *gotreesitter.Node, lang *gotreesitter.Language, nodeType string) bool {
	if root == nil || lang == nil {
		return false
	}
	if root.Type(lang) == nodeType {
		return true
	}
	for i := 0; i < int(root.NamedChildCount()); i++ {
		if nodeTreeContainsType(root.NamedChild(i), lang, nodeType) {
			return true
		}
	}
	return false
}

// nodeContainsDirectTry reports whether n contains a `?` or `try` node belonging
// directly to n's own try-scope (not shielded by a nested callable or concurrent/retry boundary).
func nodeContainsDirectTry(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if n == nil || lang == nil {
		return false
	}
	var walk func(cur *gotreesitter.Node, isRoot bool) bool
	walk = func(cur *gotreesitter.Node, isRoot bool) bool {
		if cur == nil {
			return false
		}
		nt := cur.Type(lang)
		if !isRoot {
			switch nt {
			case "lambda_expression", "func_literal", "fn_declaration", "function_declaration",
				"retry_block", "parallel_comprehension", "concurrent_expression":
				return false
			}
		}
		if nt == "postfix_try" || nt == "error_propagation" {
			return true
		}
		for i := 0; i < int(cur.NamedChildCount()); i++ {
			if walk(cur.NamedChild(i), false) {
				return true
			}
		}
		return false
	}
	return walk(n, true)
}

// emitDurationLiteral transpiles `250ms`, `5s`, `1.5m`, `7d` to time.Duration expressions.
func (t *fwTranspiler) emitDurationLiteral(n *gotreesitter.Node) string {
	raw := t.text(n)
	for _, spec := range durationUnits {
		if !strings.HasSuffix(raw, spec.suffix) {
			continue
		}
		numStr := strings.ReplaceAll(strings.TrimSuffix(raw, spec.suffix), "_", "")
		t.needsTime = true
		if !strings.Contains(numStr, ".") {
			v, err := strconv.ParseInt(numStr, 10, 64)
			if err != nil || (spec.nanos > 1 && v > math.MaxInt64/spec.nanos) {
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duration literal %q overflows time.Duration", raw))
				return raw
			}
			if spec.suffix == "ns" {
				return fmt.Sprintf("time.Duration(%d)", v)
			}
			return fmt.Sprintf("time.Duration(%d) * %s", v, spec.goUnit)
		}
		f, err := strconv.ParseFloat(numStr, 64)
		if err != nil {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("invalid duration literal %q: %v", raw, err))
			return raw
		}
		nanosFloat := math.Round(f * float64(spec.nanos))
		if math.IsNaN(nanosFloat) || math.IsInf(nanosFloat, 0) || nanosFloat > float64(math.MaxInt64) {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("duration literal %q overflows time.Duration", raw))
			return raw
		}
		return fmt.Sprintf("time.Duration(%d)", int64(nanosFloat))
	}
	return raw
}

// emitSizeLiteral transpiles `64KB`, `16MB`, `2GB`, `1.5MiB` to untyped integer byte counts.
func (t *fwTranspiler) emitSizeLiteral(n *gotreesitter.Node) string {
	raw := t.text(n)
	for _, spec := range sizeUnits {
		if !strings.HasSuffix(raw, spec.suffix) {
			continue
		}
		numStr := strings.ReplaceAll(strings.TrimSuffix(raw, spec.suffix), "_", "")
		if !strings.Contains(numStr, ".") {
			v, err := strconv.ParseInt(numStr, 10, 64)
			if err != nil || (spec.mult > 1 && v > math.MaxInt64/spec.mult) {
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("size literal %q overflows int64", raw))
				return raw
			}
			return strconv.FormatInt(v*spec.mult, 10)
		}
		f, err := strconv.ParseFloat(numStr, 64)
		if err != nil {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("invalid size literal %q: %v", raw, err))
			return raw
		}
		total := math.Round(f * float64(spec.mult))
		if math.IsNaN(total) || math.IsInf(total, 0) || total > float64(math.MaxInt64) {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("size literal %q overflows int64", raw))
			return raw
		}
		return strconv.FormatInt(int64(total), 10)
	}
	return raw
}

func (t *fwTranspiler) isDurationExpr(n *gotreesitter.Node) bool {
	for n != nil && t.nodeType(n) == "parenthesized_expression" && n.NamedChildCount() > 0 {
		n = n.NamedChild(0)
	}
	if n == nil {
		return false
	}
	if t.nodeType(n) == "duration_literal" {
		return true
	}
	typ := t.resolvedType(n)
	if typ == nil {
		return false
	}
	if named, ok := typ.(*NamedType); ok {
		return named.Pkg == "time" && named.Name == "Duration"
	}
	return typ.String() == "time.Duration"
}

func extractRegexLiteralPattern(raw string) (string, bool) {
	if len(raw) < 3 || !strings.HasPrefix(raw, "r`") || !strings.HasSuffix(raw, "`") {
		return "", false
	}
	return raw[2 : len(raw)-1], true
}

func (t *fwTranspiler) hoistRegex(n *gotreesitter.Node, pattern string) string {
	if t.hoistedRegexMap == nil {
		t.hoistedRegexMap = make(map[string]string)
	}
	if existing, ok := t.hoistedRegexMap[pattern]; ok {
		t.needsRegexp = true
		return existing
	}
	if _, err := regexp.Compile(pattern); err != nil {
		pos := gotreesitter.Point{}
		if n != nil {
			pos = n.StartPoint()
		}
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: invalid regex literal: %v", pos.Row+1, pos.Column+1, err))
		return "nil"
	}
	name := fmt.Sprintf("_fwRe%d", len(t.hoistedRegexes))
	t.hoistedRegexMap[pattern] = name
	t.hoistedRegexes = append(t.hoistedRegexes, hoistedRegex{name: name, pattern: pattern})
	t.needsRegexp = true
	return name
}

func (t *fwTranspiler) emitRegexLiteral(n *gotreesitter.Node) string {
	pat, ok := extractRegexLiteralPattern(t.text(n))
	if !ok {
		return t.text(n)
	}
	return t.hoistRegex(n, pat)
}

func (t *fwTranspiler) isFWCmdExpr(n *gotreesitter.Node) bool {
	for n != nil && t.nodeType(n) == "parenthesized_expression" && n.NamedChildCount() > 0 {
		n = n.NamedChild(0)
	}
	if n == nil {
		return false
	}
	switch t.nodeType(n) {
	case "shell_command":
		return true
	case "binary_expression":
		op := t.childByField(n, "operator")
		if op != nil && t.text(op) == "|" {
			left := t.childByField(n, "left")
			right := t.childByField(n, "right")
			if t.isFWCmdExpr(left) || t.isFWCmdExpr(right) {
				return true
			}
		}
	}
	return isFWCmdType(t.resolvedType(n))
}

func (t *fwTranspiler) emitBinaryExpression(n *gotreesitter.Node) string {
	op := t.childByField(n, "operator")
	if op != nil && t.text(op) == "|" {
		left := t.childByField(n, "left")
		right := t.childByField(n, "right")
		if t.isFWCmdExpr(left) || t.isFWCmdExpr(right) {
			return fmt.Sprintf("%s.Pipe(%s)", t.emit(left), t.emit(right))
		}
	}
	return t.emitDefault(n)
}

func (t *fwTranspiler) parseFnCacheConfig(fnNode *gotreesitter.Node) (fnCacheConfig, bool) {
	return t.parseFnCacheConfigNode(t.childByField(fnNode, "cache"))
}

func (t *fwTranspiler) parseFnCacheConfigNode(cacheNode *gotreesitter.Node) (fnCacheConfig, bool) {
	if cacheNode == nil {
		return fnCacheConfig{}, true
	}
	cfg := fnCacheConfig{enabled: true}
	for i := 0; i < int(cacheNode.NamedChildCount()); i++ {
		opt := cacheNode.NamedChild(i)
		if opt == nil || t.nodeType(opt) != "fn_cache_opt" {
			continue
		}
		if flag := t.childByField(opt, "flag"); flag != nil {
			flagName := t.text(flag)
			switch flagName {
			case "singleflight":
				cfg.singleflight = true
			default:
				pos := opt.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: unknown cached option %q (supported: ttl:, max:, singleflight)", pos.Row+1, pos.Column+1, flagName))
				return cfg, false
			}
			continue
		}
		keyNode := t.childByField(opt, "key")
		valNode := t.childByField(opt, "value")
		if keyNode == nil || valNode == nil {
			continue
		}
		key := t.text(keyNode)
		switch key {
		case "ttl":
			cfg.ttlExpr = t.emit(valNode)
			t.needsTime = true
		case "max":
			cfg.maxExpr = t.emit(valNode)
		default:
			pos := opt.StartPoint()
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: unknown cached option %q (supported: ttl:, max:, singleflight)", pos.Row+1, pos.Column+1, key))
			return cfg, false
		}
	}
	return cfg, true
}

func (t *fwTranspiler) extractFnCacheParams(fnNode *gotreesitter.Node, receiverType string) ([]fnCacheParam, bool) {
	params := t.childByField(fnNode, "parameters")
	if params == nil {
		return nil, false
	}
	var out []fnCacheParam
	for i := 0; i < int(params.NamedChildCount()); i++ {
		child := params.NamedChild(i)
		if child == nil {
			continue
		}
		nt := t.nodeType(child)
		if nt == "fn_parameter" && child.NamedChildCount() > 0 {
			child = child.NamedChild(0)
			nt = t.nodeType(child)
		}
		if i == 0 {
			if _, ok := t.selfReceiverMode(child, nt); ok {
				continue
			}
		}
		switch nt {
		case "fn_typed_param":
			if t.childByField(child, "variadic") != nil {
				return nil, true
			}
			nameNode := t.childByField(child, "name")
			typeNode := t.childByField(child, "type")
			if nameNode != nil && typeNode != nil {
				typeText := strings.TrimSpace(t.text(typeNode))
				if receiverType != "" {
					typeText = substituteSelfType(typeText, receiverType)
				}
				out = append(out, fnCacheParam{name: t.text(nameNode), typeExpr: typeText})
			}
		case "fn_go_param":
			for j := 0; j < int(child.NamedChildCount()); j++ {
				gc := child.NamedChild(j)
				if gc != nil && t.nodeType(gc) == "parameter_declaration" {
					out = t.appendCacheGoParams(gc, receiverType, out)
				}
			}
		case "parameter_declaration":
			out = t.appendCacheGoParams(child, receiverType, out)
		case "variadic_parameter_declaration":
			return nil, true
		}
	}
	return out, false
}

func (t *fwTranspiler) appendCacheGoParams(paramDecl *gotreesitter.Node, receiverType string, out []fnCacheParam) []fnCacheParam {
	typeNode := t.childByField(paramDecl, "type")
	if typeNode == nil {
		return out
	}
	typeText := strings.TrimSpace(t.text(typeNode))
	if receiverType != "" {
		typeText = substituteSelfType(typeText, receiverType)
	}
	for j := 0; j < int(paramDecl.ChildCount()); j++ {
		if paramDecl.FieldNameForChild(j, t.lang) == "name" {
			if nm := paramDecl.Child(j); nm != nil {
				out = append(out, fnCacheParam{name: t.text(nm), typeExpr: typeText})
			}
		}
	}
	return out
}

func (t *fwTranspiler) extractFnReturnTypeTexts(resultNode *gotreesitter.Node, resultText, receiverType string) []string {
	trimmed := strings.TrimSpace(resultText)
	if trimmed == "" {
		return nil
	}
	if resultNode == nil || t.nodeType(resultNode) != "parameter_list" {
		if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") {
			inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			parts := strings.Split(inner, ",")
			types := make([]string, 0, len(parts))
			for _, p := range parts {
				if tp := strings.TrimSpace(p); tp != "" {
					types = append(types, tp)
				}
			}
			return types
		}
		return []string{trimmed}
	}
	var types []string
	for i := 0; i < int(resultNode.NamedChildCount()); i++ {
		param := resultNode.NamedChild(i)
		if param == nil || t.nodeType(param) != "parameter_declaration" {
			continue
		}
		typeNode := t.childByField(param, "type")
		if typeNode == nil {
			continue
		}
		typText := strings.TrimSpace(t.text(typeNode))
		if receiverType != "" {
			typText = substituteSelfType(typText, receiverType)
		}
		nameCount := 0
		for j := 0; j < int(param.ChildCount()); j++ {
			if param.FieldNameForChild(j, t.lang) == "name" {
				nameCount++
			}
		}
		if nameCount == 0 {
			nameCount = 1
		}
		for range nameCount {
			types = append(types, typText)
		}
	}
	return types
}

func sanitizeCacheIdent(parts ...string) string {
	var b strings.Builder
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i > 0 && b.Len() > 0 {
			b.WriteByte('_')
		}
		for _, r := range part {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
		}
	}
	return b.String()
}

func isCacheKeyTypeComparable(typeExpr string) bool {
	s := strings.TrimSpace(typeExpr)
	if strings.HasPrefix(s, "[]") || strings.HasPrefix(s, "map[") || strings.HasPrefix(s, "func(") || strings.HasPrefix(s, "func ") {
		return false
	}
	return true
}

func (t *fwTranspiler) wrapFnWithCache(fnNode *gotreesitter.Node, cfg fnCacheConfig, recvBase, recvType, name string, resultNode *gotreesitter.Node, resultText, bodyCode string) (string, string) {
	if t.childByField(fnNode, "type_parameters") != nil {
		pos := fnNode.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: cached/memo functions with type parameters are not supported", pos.Row+1, pos.Column+1))
		return "", bodyCode
	}
	if strings.Contains(recvType, "[") {
		pos := fnNode.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: cached/memo methods on generic impl receiver %s are not supported", pos.Row+1, pos.Column+1, recvType))
		return "", bodyCode
	}
	params, hasVariadic := t.extractFnCacheParams(fnNode, recvType)
	if hasVariadic {
		pos := fnNode.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: cached/memo functions cannot have variadic parameters", pos.Row+1, pos.Column+1))
		return "", bodyCode
	}
	for _, p := range params {
		if p.name == "" || p.name == "_" {
			continue
		}
		if !isCacheKeyTypeComparable(p.typeExpr) {
			pos := fnNode.StartPoint()
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: cached/memo parameter %s of non-comparable type %s is not supported", pos.Row+1, pos.Column+1, p.name, p.typeExpr))
			return "", bodyCode
		}
	}
	retTypes := t.extractFnReturnTypeTexts(resultNode, resultText, recvType)
	if len(retTypes) == 0 {
		pos := fnNode.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: cached/memo function %s must return at least one value", pos.Row+1, pos.Column+1, name))
		return "", bodyCode
	}

	t.needsSync = true
	if cfg.ttlExpr != "" {
		t.needsTime = true
	}

	var cacheID string
	if recvBase != "" {
		cacheID = "m_" + sanitizeCacheIdent(recvBase, name)
	} else {
		cacheID = "f_" + sanitizeCacheIdent(name)
	}
	keyType := "_fwCacheKey_" + cacheID
	entryType := "_fwCacheEntry_" + cacheID
	flightType := "_fwCacheFlight_" + cacheID
	muVar := "_fwCacheMu_" + cacheID
	mapVar := "_fwCacheMap_" + cacheID
	flightsVar := "_fwCacheFlights_" + cacheID

	hasTrailingErr := retTypes[len(retTypes)-1] == "error"
	_, isSingleResult := resultTypeInnerText(retTypes[0])
	if len(retTypes) != 1 {
		isSingleResult = false
	}
	entryValCount := len(retTypes)
	if hasTrailingErr {
		entryValCount = len(retTypes) - 1
	}

	var decl strings.Builder
	fmt.Fprintf(&decl, "type %s struct {\n", keyType)
	if recvType != "" {
		fmt.Fprintf(&decl, "\t_self *%s\n", recvType)
	}
	type keyField struct {
		fieldName string
		expr      string
	}
	var keyFields []keyField
	if recvType != "" {
		keyFields = append(keyFields, keyField{fieldName: "_self", expr: "self"})
	}
	for i, p := range params {
		if p.name == "" || p.name == "_" {
			continue
		}
		fn := fmt.Sprintf("p%d", i)
		fmt.Fprintf(&decl, "\t%s %s\n", fn, p.typeExpr)
		keyFields = append(keyFields, keyField{fieldName: fn, expr: p.name})
	}
	decl.WriteString("}\n")

	fmt.Fprintf(&decl, "type %s struct {\n", entryType)
	for i := 0; i < entryValCount; i++ {
		fmt.Fprintf(&decl, "\tr%d %s\n", i, retTypes[i])
	}
	if cfg.ttlExpr != "" {
		decl.WriteString("\texpiresAt time.Time\n")
	}
	decl.WriteString("}\n")

	if cfg.singleflight {
		fmt.Fprintf(&decl, "type %s struct {\n\tdone chan struct{}\n\tpanicked bool\n\tpanicVal any\n", flightType)
		for i, rt := range retTypes {
			fmt.Fprintf(&decl, "\tr%d %s\n", i, rt)
		}
		decl.WriteString("}\n")
	}

	fmt.Fprintf(&decl, "var (\n\t%s sync.RWMutex\n\t%s = make(map[%s]%s)\n", muVar, mapVar, keyType, entryType)
	if cfg.singleflight {
		fmt.Fprintf(&decl, "\t%s = make(map[%s]*%s)\n", flightsVar, keyType, flightType)
	}
	decl.WriteString(")\n")

	var body strings.Builder
	body.WriteString("{\n")
	if len(keyFields) == 0 {
		fmt.Fprintf(&body, "\t_key := %s{}\n", keyType)
	} else {
		var parts []string
		for _, kf := range keyFields {
			parts = append(parts, fmt.Sprintf("%s: %s", kf.fieldName, kf.expr))
		}
		fmt.Fprintf(&body, "\t_key := %s{%s}\n", keyType, strings.Join(parts, ", "))
	}
	if cfg.ttlExpr != "" {
		fmt.Fprintf(&body, "\t_ttl := %s\n", cfg.ttlExpr)
	}
	if cfg.maxExpr != "" {
		fmt.Fprintf(&body, "\t_maxCap := int(%s)\n", cfg.maxExpr)
	}

	hitReturnStmt := func(entryVar string) string {
		var rets []string
		for i := 0; i < entryValCount; i++ {
			rets = append(rets, fmt.Sprintf("%s.r%d", entryVar, i))
		}
		if hasTrailingErr {
			rets = append(rets, "nil")
		}
		return "return " + strings.Join(rets, ", ")
	}

	writeCacheHitCheck := func(indent string) {
		fmt.Fprintf(&body, "%s_entry, _hit := func() (%s, bool) {\n", indent, entryType)
		fmt.Fprintf(&body, "%s\t%s.RLock()\n", indent, muVar)
		fmt.Fprintf(&body, "%s\tdefer %s.RUnlock()\n", indent, muVar)
		fmt.Fprintf(&body, "%s\t_e, _ok := %s[_key]\n", indent, mapVar)
		fmt.Fprintf(&body, "%s\treturn _e, _ok\n", indent)
		fmt.Fprintf(&body, "%s}()\n", indent)
		if cfg.ttlExpr != "" {
			fmt.Fprintf(&body, "%sif _hit && time.Now().Before(_entry.expiresAt) {\n", indent)
		} else {
			fmt.Fprintf(&body, "%sif _hit {\n", indent)
		}
		fmt.Fprintf(&body, "%s\t%s\n", indent, hitReturnStmt("_entry"))
		fmt.Fprintf(&body, "%s}\n", indent)
	}

	writeCacheHitCheck("\t")

	if cfg.singleflight {
		fmt.Fprintf(&body, "\t_entry2, _hit2, _inflight, _busy, _flight := func() (%s, bool, *%s, bool, *%s) {\n", entryType, flightType, flightType)
		fmt.Fprintf(&body, "\t\t%s.Lock()\n", muVar)
		fmt.Fprintf(&body, "\t\tdefer %s.Unlock()\n", muVar)
		fmt.Fprintf(&body, "\t\t_e2, _h2 := %s[_key]\n", mapVar)
		if cfg.ttlExpr != "" {
			body.WriteString("\t\tif _h2 && time.Now().Before(_e2.expiresAt) {\n")
		} else {
			body.WriteString("\t\tif _h2 {\n")
		}
		body.WriteString("\t\t\treturn _e2, true, nil, false, nil\n")
		body.WriteString("\t\t}\n")
		fmt.Fprintf(&body, "\t\tif _if, _b := %s[_key]; _b {\n", flightsVar)
		body.WriteString("\t\t\treturn _e2, false, _if, true, nil\n")
		body.WriteString("\t\t}\n")
		fmt.Fprintf(&body, "\t\t_fl := &%s{done: make(chan struct{})}\n", flightType)
		fmt.Fprintf(&body, "\t\t%s[_key] = _fl\n", flightsVar)
		body.WriteString("\t\treturn _e2, false, nil, false, _fl\n")
		body.WriteString("\t}()\n")
		body.WriteString("\tif _hit2 {\n")
		fmt.Fprintf(&body, "\t\t%s\n", hitReturnStmt("_entry2"))
		body.WriteString("\t}\n")
		body.WriteString("\tif _busy {\n")
		body.WriteString("\t\t<-_inflight.done\n")
		body.WriteString("\t\tif _inflight.panicked {\n\t\t\tpanic(_inflight.panicVal)\n\t\t}\n")
		var flightRets []string
		for i := range retTypes {
			flightRets = append(flightRets, fmt.Sprintf("_inflight.r%d", i))
		}
		fmt.Fprintf(&body, "\t\treturn %s\n", strings.Join(flightRets, ", "))
		body.WriteString("\t}\n")
		body.WriteString("\t_sfDone := false\n")
		body.WriteString("\tdefer func() {\n\t\tif !_sfDone {\n")
		body.WriteString("\t\t\tif _pv := recover(); _pv != nil {\n")
		body.WriteString("\t\t\t\t_flight.panicked = true\n\t\t\t\t_flight.panicVal = _pv\n")
		fmt.Fprintf(&body, "\t\t\t\tfunc() {\n\t\t\t\t\t%s.Lock()\n\t\t\t\t\tdefer %s.Unlock()\n\t\t\t\t\tdelete(%s, _key)\n\t\t\t\t}()\n", muVar, muVar, flightsVar)
		body.WriteString("\t\t\t\tclose(_flight.done)\n")
		body.WriteString("\t\t\t\tpanic(_pv)\n")
		body.WriteString("\t\t\t}\n")
		fmt.Fprintf(&body, "\t\t\tfunc() {\n\t\t\t\t%s.Lock()\n\t\t\t\tdefer %s.Unlock()\n\t\t\t\tdelete(%s, _key)\n\t\t\t}()\n", muVar, muVar, flightsVar)
		body.WriteString("\t\t\tclose(_flight.done)\n")
		body.WriteString("\t\t}\n\t}()\n")
	}

	sigRes := strings.TrimSpace(resultText)
	if len(retTypes) > 1 && !strings.HasPrefix(sigRes, "(") {
		sigRes = "(" + strings.Join(retTypes, ", ") + ")"
	}
	fmt.Fprintf(&body, "\t_compute := func() %s %s\n", sigRes, indentLinesAfterFirst(bodyCode, "\t"))
	var lhsNames []string
	for i := range retTypes {
		lhsNames = append(lhsNames, fmt.Sprintf("_r%d", i))
	}
	fmt.Fprintf(&body, "\t%s := _compute()\n", strings.Join(lhsNames, ", "))

	switch {
	case hasTrailingErr:
		fmt.Fprintf(&body, "\t_shouldCache := %s == nil\n", lhsNames[len(lhsNames)-1])
	case isSingleResult:
		body.WriteString("\t_shouldCache := _r0.IsOk()\n")
	default:
		body.WriteString("\t_shouldCache := true\n")
	}
	if cfg.maxExpr != "" {
		body.WriteString("\tif _maxCap <= 0 { _shouldCache = false }\n")
	}
	if cfg.ttlExpr != "" {
		body.WriteString("\tif _ttl <= 0 { _shouldCache = false }\n")
	}

	body.WriteString("\tif _shouldCache {\n")
	if cfg.ttlExpr != "" {
		body.WriteString("\t\t_now := time.Now()\n")
	}
	body.WriteString("\t\tfunc() {\n")
	fmt.Fprintf(&body, "\t\t\t%s.Lock()\n", muVar)
	fmt.Fprintf(&body, "\t\t\tdefer %s.Unlock()\n", muVar)
	if cfg.ttlExpr != "" {
		fmt.Fprintf(&body, "\t\t\tfor _k, _e := range %s {\n\t\t\t\tif !_now.Before(_e.expiresAt) {\n\t\t\t\t\tdelete(%s, _k)\n\t\t\t\t}\n\t\t\t}\n", mapVar, mapVar)
	}
	if cfg.maxExpr != "" {
		body.WriteString("\t\t\tif len(" + mapVar + ") >= _maxCap {\n")
		fmt.Fprintf(&body, "\t\t\t\tfor _k := range %s {\n\t\t\t\t\tif len(%s) < _maxCap {\n\t\t\t\t\t\tbreak\n\t\t\t\t\t}\n\t\t\t\t\tdelete(%s, _k)\n\t\t\t\t}\n", mapVar, mapVar, mapVar)
		body.WriteString("\t\t\t}\n")
	}
	var entryParts []string
	for i := 0; i < entryValCount; i++ {
		entryParts = append(entryParts, fmt.Sprintf("r%d: _r%d", i, i))
	}
	if cfg.ttlExpr != "" {
		entryParts = append(entryParts, "expiresAt: _now.Add(_ttl)")
	}
	fmt.Fprintf(&body, "\t\t\t%s[_key] = %s{%s}\n", mapVar, entryType, strings.Join(entryParts, ", "))
	body.WriteString("\t\t}()\n")
	body.WriteString("\t}\n")

	if cfg.singleflight {
		for i := range retTypes {
			fmt.Fprintf(&body, "\t_flight.r%d = _r%d\n", i, i)
		}
		fmt.Fprintf(&body, "\tfunc() {\n\t\t%s.Lock()\n\t\tdefer %s.Unlock()\n\t\tdelete(%s, _key)\n\t}()\n", muVar, muVar, flightsVar)
		body.WriteString("\t_sfDone = true\n")
		body.WriteString("\tclose(_flight.done)\n")
	}

	fmt.Fprintf(&body, "\treturn %s\n", strings.Join(lhsNames, ", "))
	body.WriteByte('}')
	return decl.String(), body.String()
}

func indentLinesAfterFirst(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

// emitParallelComprehension lowers:
//
//	parallel(8) [fetch(u)? for u in urls if u != ""]
//	parallel [work(i, x) for i, x in items]
func (t *fwTranspiler) emitParallelComprehension(n *gotreesitter.Node) string {
	expr := t.childByField(n, "expr")
	indexNode := t.childByField(n, "index")
	varNode := t.childByField(n, "var")
	iterable := t.childByField(n, "iterable")
	filter := t.childByField(n, "filter")
	workersNode := t.childByField(n, "workers")
	if expr == nil || varNode == nil || iterable == nil {
		return t.text(n)
	}

	t.needsSync = true
	workersExpr := ""
	if workersNode != nil {
		workersExpr = t.emit(workersNode)
	} else {
		t.needsRuntime = true
		workersExpr = "runtime.NumCPU()"
	}

	isRange := t.nodeType(iterable) == "range_expression"
	varName := t.text(varNode)
	indexName := ""
	if indexNode != nil {
		indexName = t.text(indexNode)
	}

	elemTypeStr := "interface{}"
	indexTypeStr := "int"
	outElemTypeStr := "interface{}"
	var elemType, indexType Type
	if isRange {
		elemType = Primitive("int")
		indexType = Primitive("int")
	} else if t.typeEnv != nil {
		if iterType, err := t.typeEnv.Resolve(iterable, t.lang, t.src); err == nil {
			if t.inferCtx != nil {
				iterType = t.inferCtx.Apply(iterType)
			}
			switch it := iterType.(type) {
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
				}
			}
		}
	}
	if elemType != nil {
		if nt := t.normalizeBindingType(elemType); nt != nil {
			elemTypeStr = nt.String()
		}
	}
	if indexType != nil {
		if nt := t.normalizeBindingType(indexType); nt != nil {
			indexTypeStr = nt.String()
		}
	}

	registerCompVars := func() {
		if indexName != "" && indexName != "_" && indexType != nil {
			t.registerBinding(indexName, indexType)
		}
		if varName != "_" && elemType != nil {
			t.registerBinding(varName, elemType)
		}
	}

	if t.typeEnv != nil && (elemType != nil || indexType != nil) {
		t.typeEnv.PushScope()
		registerCompVars()
		exprType, exprErr := t.typeEnv.Resolve(expr, t.lang, t.src)
		t.typeEnv.PopScope()
		if exprErr == nil {
			if t.inferCtx != nil {
				exprType = t.inferCtx.Apply(exprType)
			}
			if nt := t.normalizeBindingType(exprType); nt != nil {
				outElemTypeStr = nt.String()
			}
		}
	}

	fallible := nodeContainsDirectTry(expr, t.lang)

	filterText := ""
	if filter != nil {
		filterText = t.withTypeScope(registerCompVars, func() string {
			return t.emit(filter)
		})
	}

	var hoisted []string
	exprText := t.withTypeScope(registerCompVars, func() string {
		emitBody := func() string {
			if t.nodeType(expr) == "if_statement" {
				return t.emitIfExpression(expr)
			}
			return t.emit(expr)
		}
		if !fallible {
			return emitBody()
		}
		t.hoistTryStack = append(t.hoistTryStack, nil)
		out := t.withTryTarget(tryTarget{kind: tryTargetFunction, returnTypes: []string{outElemTypeStr, "error"}}, emitBody)
		top := len(t.hoistTryStack) - 1
		hoisted = t.hoistTryStack[top]
		t.hoistTryStack = t.hoistTryStack[:top]
		return out
	})

	var loopHeader string
	jobVar := varName
	if isRange {
		start := t.childByField(iterable, "start")
		end := t.childByField(iterable, "end")
		if start != nil && end != nil {
			loopVar := loopCounterVarName(varName)
			jobVar = loopVar
			op := rangeUpperOp(iterable, t.lang, t.src)
			if indexName != "" && indexName != "_" {
				loopHeader = fmt.Sprintf("for %s, %s := 0, %s; %s %s %s; %s, %s = %s+1, %s+1 {",
					indexName, loopVar, t.emit(start), loopVar, op, t.emit(end), indexName, loopVar, indexName, loopVar)
			} else {
				loopHeader = fmt.Sprintf("for %s := %s; %s %s %s; %s++ {",
					loopVar, t.emit(start), loopVar, op, t.emit(end), loopVar)
			}
		}
	}
	if loopHeader == "" {
		isMapSingle := false
		if indexName == "" && t.typeEnv != nil {
			if it, err := t.typeEnv.Resolve(iterable, t.lang, t.src); err == nil {
				if t.inferCtx != nil {
					it = t.inferCtx.Apply(it)
				}
				if mt, ok := it.(*MapType); ok {
					isMapSingle = true
					if mt.Key != nil {
						elemTypeStr = mt.Key.String()
					}
				}
			}
		}
		if isMapSingle {
			if jobVar == "_" {
				jobVar = "_fwParVal"
			}
			loopHeader = fmt.Sprintf("for %s := range %s {", jobVar, t.emit(iterable))
		} else {
			lhsIdx := "_"
			if indexName != "" {
				lhsIdx = indexName
			}
			if jobVar == "_" {
				jobVar = "_fwParVal"
			}
			loopHeader = fmt.Sprintf("for %s, %s := range %s {", lhsIdx, jobVar, t.emit(iterable))
		}
	}

	var b strings.Builder
	if fallible {
		fmt.Fprintf(&b, "func() ([]%s, error) {\n", outElemTypeStr)
	} else {
		fmt.Fprintf(&b, "func() []%s {\n", outElemTypeStr)
	}
	hasIndex := indexName != "" && indexName != "_"
	if hasIndex {
		fmt.Fprintf(&b, "\ttype _fwParJob struct { idx %s; val %s }\n", indexTypeStr, elemTypeStr)
	} else {
		fmt.Fprintf(&b, "\ttype _fwParJob struct { val %s }\n", elemTypeStr)
	}
	b.WriteString("\tvar _jobs []_fwParJob\n")
	fmt.Fprintf(&b, "\t%s\n", loopHeader)
	jobLit := fmt.Sprintf("_fwParJob{val: %s}", jobVar)
	if hasIndex {
		jobLit = fmt.Sprintf("_fwParJob{idx: %s, val: %s}", indexName, jobVar)
	}
	if filter != nil {
		fmt.Fprintf(&b, "\t\tif %s {\n\t\t\t_jobs = append(_jobs, %s)\n\t\t}\n", filterText, jobLit)
	} else {
		fmt.Fprintf(&b, "\t\t_jobs = append(_jobs, %s)\n", jobLit)
	}
	b.WriteString("\t}\n")
	b.WriteString("\tif len(_jobs) == 0 {\n")
	if fallible {
		b.WriteString("\t\treturn nil, nil\n")
	} else {
		b.WriteString("\t\treturn nil\n")
	}
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, "\t_out := make([]%s, len(_jobs))\n", outElemTypeStr)
	fmt.Fprintf(&b, "\t_workers := int(%s)\n", workersExpr)
	b.WriteString("\tif _workers <= 0 { _workers = 1 }\n")
	b.WriteString("\tif _workers > len(_jobs) { _workers = len(_jobs) }\n")
	b.WriteString("\t_jobCh := make(chan int, len(_jobs))\n")
	b.WriteString("\tfor _ji := range _jobs { _jobCh <- _ji }\n")
	b.WriteString("\tclose(_jobCh)\n")
	if fallible {
		b.WriteString("\tvar _errMu sync.Mutex\n")
		b.WriteString("\tvar _firstErr error\n")
	}
	b.WriteString("\tvar _panicMu sync.Mutex\n")
	b.WriteString("\tvar _hasPanic bool\n")
	b.WriteString("\tvar _panicVal any\n")
	b.WriteString("\tvar _wg sync.WaitGroup\n")
	b.WriteString("\t_wg.Add(_workers)\n")
	b.WriteString("\tfor _w := 0; _w < _workers; _w++ {\n")
	b.WriteString("\t\tgo func() {\n")
	b.WriteString("\t\t\tdefer func() {\n")
	b.WriteString("\t\t\t\tif _pv := recover(); _pv != nil {\n")
	b.WriteString("\t\t\t\t\t_panicMu.Lock()\n")
	b.WriteString("\t\t\t\t\tif !_hasPanic { _hasPanic = true; _panicVal = _pv }\n")
	b.WriteString("\t\t\t\t\t_panicMu.Unlock()\n")
	b.WriteString("\t\t\t\t}\n")
	b.WriteString("\t\t\t\t_wg.Done()\n")
	b.WriteString("\t\t\t}()\n")
	b.WriteString("\t\t\tfor _ji := range _jobCh {\n")
	if fallible {
		b.WriteString("\t\t\t\t_errMu.Lock()\n\t\t\t\t_aborted := _firstErr != nil\n\t\t\t\t_errMu.Unlock()\n\t\t\t\tif _aborted { continue }\n")
	}
	b.WriteString("\t\t\t\t_job := _jobs[_ji]\n")
	if hasIndex {
		fmt.Fprintf(&b, "\t\t\t\t%s := _job.idx\n", indexName)
	}
	if varName != "_" {
		fmt.Fprintf(&b, "\t\t\t\t%s := _job.val\n", varName)
	}
	if fallible {
		fmt.Fprintf(&b, "\t\t\t\t_val, _err := func() (%s, error) {\n", outElemTypeStr)
		for _, h := range hoisted {
			for _, hl := range strings.Split(h, "\n") {
				b.WriteString("\t\t\t\t\t" + hl + "\n")
			}
		}
		fmt.Fprintf(&b, "\t\t\t\t\treturn %s, nil\n", exprText)
		b.WriteString("\t\t\t\t}()\n")
		b.WriteString("\t\t\t\tif _err != nil {\n")
		b.WriteString("\t\t\t\t\t_errMu.Lock()\n\t\t\t\t\tif _firstErr == nil { _firstErr = _err }\n\t\t\t\t\t_errMu.Unlock()\n\t\t\t\t\tcontinue\n")
		b.WriteString("\t\t\t\t}\n")
		b.WriteString("\t\t\t\t_out[_ji] = _val\n")
	} else {
		fmt.Fprintf(&b, "\t\t\t\t_out[_ji] = %s\n", exprText)
	}
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t}()\n")
	b.WriteString("\t}\n")
	b.WriteString("\t_wg.Wait()\n")
	b.WriteString("\tif _hasPanic { panic(_panicVal) }\n")
	if fallible {
		b.WriteString("\tif _firstErr != nil { return nil, _firstErr }\n")
		b.WriteString("\treturn _out, nil\n")
	} else {
		b.WriteString("\treturn _out\n")
	}
	b.WriteString("}()")
	return b.String()
}

// emitConcurrentExpression lowers:
//
//	let (a, b) = concurrent(fetchA()?, fetchB()?)?
func (t *fwTranspiler) emitConcurrentExpression(n *gotreesitter.Node) string {
	var branches []*gotreesitter.Node
	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if c != nil && t.nodeType(c) != "comment" {
			branches = append(branches, c)
		}
	}
	if len(branches) == 0 {
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("concurrent expression requires at least one branch"))
		return t.text(n)
	}

	t.needsSync = true
	type branchPlan struct {
		typeStr  string
		fallible bool
		hoisted  []string
		exprOut  string
	}
	plans := make([]branchPlan, len(branches))
	anyFallible := false

	for i, br := range branches {
		typeStr := "interface{}"
		if t.typeEnv != nil {
			if bt, err := t.typeEnv.Resolve(br, t.lang, t.src); err == nil && bt != nil {
				if nt := t.normalizeBindingType(bt); nt != nil {
					typeStr = nt.String()
				}
			}
		}
		fallible := nodeContainsDirectTry(br, t.lang)
		if fallible {
			anyFallible = true
		}
		emitBr := func() string {
			if t.nodeType(br) == "if_statement" {
				return t.emitIfExpression(br)
			}
			return t.emit(br)
		}
		var hoisted []string
		var exprOut string
		if fallible {
			t.hoistTryStack = append(t.hoistTryStack, nil)
			exprOut = t.withTryTarget(tryTarget{kind: tryTargetFunction, returnTypes: []string{typeStr, "error"}}, emitBr)
			top := len(t.hoistTryStack) - 1
			hoisted = t.hoistTryStack[top]
			t.hoistTryStack = t.hoistTryStack[:top]
		} else {
			exprOut = emitBr()
		}
		plans[i] = branchPlan{
			typeStr:  typeStr,
			fallible: fallible,
			hoisted:  hoisted,
			exprOut:  exprOut,
		}
	}

	retTypes := make([]string, 0, len(plans)+1)
	resNames := make([]string, 0, len(plans)+1)
	for i, pl := range plans {
		retTypes = append(retTypes, pl.typeStr)
		resNames = append(resNames, fmt.Sprintf("_r%d", i))
	}
	if anyFallible {
		retTypes = append(retTypes, "error")
		resNames = append(resNames, "_firstErr")
	}

	sig := strings.Join(retTypes, ", ")
	if len(retTypes) > 1 {
		sig = "(" + sig + ")"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "func() %s {\n", sig)
	for i, pl := range plans {
		fmt.Fprintf(&b, "\tvar _r%d %s\n", i, pl.typeStr)
	}
	if anyFallible {
		b.WriteString("\tvar _errMu sync.Mutex\n")
		b.WriteString("\tvar _firstErr error\n")
	}
	b.WriteString("\tvar _panicMu sync.Mutex\n")
	b.WriteString("\tvar _hasPanic bool\n")
	b.WriteString("\tvar _panicVal any\n")
	b.WriteString("\tvar _wg sync.WaitGroup\n")
	fmt.Fprintf(&b, "\t_wg.Add(%d)\n", len(plans))

	for i, pl := range plans {
		b.WriteString("\tgo func() {\n")
		b.WriteString("\t\tdefer func() {\n")
		b.WriteString("\t\t\tif _pv := recover(); _pv != nil {\n")
		b.WriteString("\t\t\t\t_panicMu.Lock()\n")
		b.WriteString("\t\t\t\tif !_hasPanic { _hasPanic = true; _panicVal = _pv }\n")
		b.WriteString("\t\t\t\t_panicMu.Unlock()\n")
		b.WriteString("\t\t\t}\n")
		b.WriteString("\t\t\t_wg.Done()\n")
		b.WriteString("\t\t}()\n")
		if pl.fallible {
			fmt.Fprintf(&b, "\t\t_val, _err := func() (%s, error) {\n", pl.typeStr)
			for _, h := range pl.hoisted {
				for _, hl := range strings.Split(h, "\n") {
					b.WriteString("\t\t\t" + hl + "\n")
				}
			}
			fmt.Fprintf(&b, "\t\t\treturn %s, nil\n", pl.exprOut)
			b.WriteString("\t\t}()\n")
			b.WriteString("\t\tif _err != nil {\n")
			b.WriteString("\t\t\t_errMu.Lock()\n\t\t\tif _firstErr == nil { _firstErr = _err }\n\t\t\t_errMu.Unlock()\n\t\t\treturn\n")
			b.WriteString("\t\t}\n")
			fmt.Fprintf(&b, "\t\t_r%d = _val\n", i)
		} else {
			fmt.Fprintf(&b, "\t\t_r%d = %s\n", i, pl.exprOut)
		}
		b.WriteString("\t}()\n")
	}
	b.WriteString("\t_wg.Wait()\n")
	b.WriteString("\tif _hasPanic { panic(_panicVal) }\n")
	fmt.Fprintf(&b, "\treturn %s\n", strings.Join(resNames, ", "))
	b.WriteString("}()")
	return b.String()
}
