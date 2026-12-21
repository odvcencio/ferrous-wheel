package ferrouswheel

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/odvcencio/gotreesitter"
)

func fwGSXNodePointerType() Type {
	return &PointerType{Elem: &NamedType{Name: "_fwGSXNode"}}
}

type gsxNodeKind int

const (
	gsxNodeFragment gsxNodeKind = iota
	gsxNodeElement
	gsxNodeComponent
	gsxNodeText
	gsxNodeExpr
)

type gsxAttr struct {
	name   string
	isBool bool
	isExpr bool
	spread bool
	value  string // string literal content (unquoted) or FW expression
}

type gsxASTNode struct {
	kind     gsxNodeKind
	tag      string
	attrs    []gsxAttr
	children []*gsxASTNode
	text     string
	expr     string
	raw      bool
}

type gsxParamSpec struct {
	origName   string
	exportName string
	goType     string
}

var gsxVoidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func capitalizeExport(name string) string {
	if name == "" {
		return ""
	}
	r := []rune(name)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func extractGSXTemplateBody(raw string) (string, error) {
	if strings.HasPrefix(raw, "gsx`") && strings.HasSuffix(raw, "`") && len(raw) >= 5 {
		return raw[4 : len(raw)-1], nil
	}
	return "", fmt.Errorf("invalid gsx template literal")
}

// --- Pure-Go GSX Markup Parser ---

type gsxParser struct {
	s   string
	pos int
}

func parseGSXTemplate(inner string) (*gsxASTNode, error) {
	p := &gsxParser{s: strings.TrimSpace(inner)}
	if p.s == "" {
		return &gsxASTNode{kind: gsxNodeFragment}, nil
	}
	nodes, err := p.parseNodes("")
	if err != nil {
		return nil, err
	}
	if len(nodes) == 1 {
		return nodes[0], nil
	}
	return &gsxASTNode{kind: gsxNodeFragment, children: nodes}, nil
}

func (p *gsxParser) eof() bool {
	return p.pos >= len(p.s)
}

func (p *gsxParser) skipWS() {
	for p.pos < len(p.s) && unicode.IsSpace(rune(p.s[p.pos])) {
		p.pos++
	}
}

func (p *gsxParser) parseNodes(closingTag string) ([]*gsxASTNode, error) {
	var out []*gsxASTNode
	for !p.eof() {
		if closingTag != "" && p.startsClosingTag() {
			return out, nil
		}
		if strings.HasPrefix(p.s[p.pos:], "<!--") {
			end := strings.Index(p.s[p.pos+4:], "-->")
			if end < 0 {
				return nil, fmt.Errorf("unclosed HTML comment in gsx template")
			}
			p.pos += 4 + end + 3
			continue
		}
		if p.s[p.pos] == '<' {
			// Ensure either <> or </ or <ident
			if strings.HasPrefix(p.s[p.pos:], "</") {
				tag, err := p.readClosingTagNameOnly()
				if err != nil {
					return nil, err
				}
				return nil, fmt.Errorf("unexpected closing tag </%s>", tag)
			}
			node, err := p.parseElement()
			if err != nil {
				return nil, err
			}
			out = append(out, node)
			continue
		}
		if p.s[p.pos] == '{' {
			expr, err := p.scanBracedExpr()
			if err != nil {
				return nil, err
			}
			out = append(out, &gsxASTNode{kind: gsxNodeExpr, expr: expr})
			continue
		}
		start := p.pos
		for p.pos < len(p.s) && p.s[p.pos] != '<' && p.s[p.pos] != '{' {
			p.pos++
		}
		txt := p.s[start:p.pos]
		if txt != "" {
			if strings.TrimSpace(txt) == "" {
				// Preserve meaningful single spaces between inline nodes, skip pure formatting newlines.
				if !strings.Contains(txt, "\n") && len(out) > 0 {
					out = append(out, &gsxASTNode{kind: gsxNodeText, text: " "})
				}
			} else {
				out = append(out, &gsxASTNode{kind: gsxNodeText, text: txt})
			}
		}
	}
	if closingTag != "" {
		if closingTag == "<>" {
			return nil, fmt.Errorf("unclosed fragment <> in gsx template")
		}
		return nil, fmt.Errorf("unclosed tag <%s> in gsx template", closingTag)
	}
	return out, nil
}

func (p *gsxParser) startsClosingTag() bool {
	return strings.HasPrefix(p.s[p.pos:], "</") || strings.HasPrefix(p.s[p.pos:], "</>")
}

func (p *gsxParser) readClosingTagNameOnly() (string, error) {
	if strings.HasPrefix(p.s[p.pos:], "</>") {
		p.pos += 3
		return "<>", nil
	}
	p.pos += 2 // skip </
	p.skipWS()
	start := p.pos
	for p.pos < len(p.s) && isGSXTagChar(p.s[p.pos]) {
		p.pos++
	}
	name := p.s[start:p.pos]
	p.skipWS()
	if p.pos >= len(p.s) || p.s[p.pos] != '>' {
		return name, fmt.Errorf("malformed closing tag </%s", name)
	}
	p.pos++
	return name, nil
}

func isGSXTagChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == ':' || c == '.'
}

func (p *gsxParser) scanBracedExpr() (string, error) {
	if p.pos >= len(p.s) || p.s[p.pos] != '{' {
		return "", fmt.Errorf("expected '{'")
	}
	end := scanInterpolationEnd(p.s, p.pos+1)
	if end < 0 {
		return "", fmt.Errorf("unclosed '{' expression in gsx template")
	}
	expr := strings.TrimSpace(p.s[p.pos+1 : end])
	p.pos = end + 1
	return expr, nil
}

func (p *gsxParser) parseElement() (*gsxASTNode, error) {
	p.pos++ // skip '<'
	if !p.eof() && p.s[p.pos] == '>' {
		// Fragment <>...</>
		p.pos++
		children, err := p.parseNodes("<>")
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(p.s[p.pos:], "</>") {
			return nil, fmt.Errorf("unclosed fragment <> in gsx template")
		}
		p.pos += 3
		return &gsxASTNode{kind: gsxNodeFragment, children: children}, nil
	}

	tagStart := p.pos
	for !p.eof() && isGSXTagChar(p.s[p.pos]) {
		p.pos++
	}
	tag := p.s[tagStart:p.pos]
	if tag == "" {
		return nil, fmt.Errorf("expected tag name after '<'")
	}

	var attrs []gsxAttr
	selfClosing := false
	for {
		p.skipWS()
		if p.eof() {
			return nil, fmt.Errorf("unclosed opening tag <%s>", tag)
		}
		if strings.HasPrefix(p.s[p.pos:], "/>") {
			p.pos += 2
			selfClosing = true
			break
		}
		if p.s[p.pos] == '>' {
			p.pos++
			break
		}
		if p.s[p.pos] == '{' {
			expr, err := p.scanBracedExpr()
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(expr, "...") {
				attrs = append(attrs, gsxAttr{spread: true, isExpr: true, value: strings.TrimSpace(expr[3:])})
			} else {
				attrs = append(attrs, gsxAttr{name: expr, isExpr: true, value: expr})
			}
			continue
		}
		attrStart := p.pos
		for !p.eof() && isGSXTagChar(p.s[p.pos]) {
			p.pos++
		}
		attrName := p.s[attrStart:p.pos]
		if attrName == "" {
			return nil, fmt.Errorf("unexpected character %q in tag <%s>", p.s[p.pos], tag)
		}
		p.skipWS()
		if !p.eof() && p.s[p.pos] == '=' {
			p.pos++
			p.skipWS()
			if p.eof() {
				return nil, fmt.Errorf("missing attribute value for %s on <%s>", attrName, tag)
			}
			switch p.s[p.pos] {
			case '"', '\'':
				q := p.s[p.pos]
				p.pos++
				vStart := p.pos
				for !p.eof() && p.s[p.pos] != q {
					if p.s[p.pos] == '\\' && p.pos+1 < len(p.s) {
						p.pos += 2
						continue
					}
					p.pos++
				}
				if p.eof() {
					return nil, fmt.Errorf("unterminated string attribute %s on <%s>", attrName, tag)
				}
				val := p.s[vStart:p.pos]
				p.pos++
				attrs = append(attrs, gsxAttr{name: attrName, value: val})
			case '{':
				expr, err := p.scanBracedExpr()
				if err != nil {
					return nil, err
				}
				attrs = append(attrs, gsxAttr{name: attrName, isExpr: true, value: expr})
			default:
				return nil, fmt.Errorf("expected quoted string or {...} for attribute %s on <%s>", attrName, tag)
			}
		} else {
			attrs = append(attrs, gsxAttr{name: attrName, isBool: true, value: "true"})
		}
	}

	kind := gsxNodeElement
	if len(tag) > 0 && unicode.IsUpper(rune(tag[0])) {
		kind = gsxNodeComponent
	}
	node := &gsxASTNode{
		kind:  kind,
		tag:   tag,
		attrs: attrs,
	}
	if selfClosing {
		return node, nil
	}

	lowerTag := strings.ToLower(tag)
	if lowerTag == "script" || lowerTag == "style" {
		children, err := p.parseRawChildren(lowerTag)
		if err != nil {
			return nil, err
		}
		node.children = children
		return node, nil
	}

	if gsxVoidElements[lowerTag] {
		return node, nil
	}

	children, err := p.parseNodes(tag)
	if err != nil {
		return nil, err
	}
	if !p.startsClosingTag() {
		return nil, fmt.Errorf("missing closing tag </%s>", tag)
	}
	closeName, err := p.readClosingTagNameOnly()
	if err != nil {
		return nil, err
	}
	if closeName != tag {
		return nil, fmt.Errorf("mismatched closing tag </%s> for <%s>", closeName, tag)
	}
	node.children = children
	return node, nil
}

func (p *gsxParser) parseRawChildren(tag string) ([]*gsxASTNode, error) {
	closePrefix := "</" + tag
	var children []*gsxASTNode
	textStart := p.pos
	for !p.eof() {
		if len(p.s[p.pos:]) > len(closePrefix) && strings.EqualFold(p.s[p.pos:p.pos+len(closePrefix)], closePrefix) {
			j := p.pos + len(closePrefix)
			for j < len(p.s) && (p.s[j] == ' ' || p.s[j] == '\t' || p.s[j] == '\r' || p.s[j] == '\n') {
				j++
			}
			if j < len(p.s) && p.s[j] == '>' {
				if p.pos > textStart {
					children = append(children, &gsxASTNode{kind: gsxNodeText, text: p.s[textStart:p.pos], raw: true})
				}
				p.pos = j + 1
				return children, nil
			}
		}
		if p.s[p.pos] == '{' {
			if p.pos > textStart {
				children = append(children, &gsxASTNode{kind: gsxNodeText, text: p.s[textStart:p.pos], raw: true})
			}
			expr, err := p.scanBracedExpr()
			if err != nil {
				return nil, err
			}
			children = append(children, &gsxASTNode{kind: gsxNodeExpr, expr: expr})
			textStart = p.pos
			continue
		}
		p.pos++
	}
	return nil, fmt.Errorf("unclosed <%s> raw element in gsx template", tag)
}

// --- FW Sugar Preprocessor for JSX inside {expr} (e.g., [<li>{x}</li> for x in xs]) ---

func rewriteEmbeddedJSXInFWExpr(expr string) string {
	var out strings.Builder
	i := 0
	inStr := byte(0)
	depth := 0
	condSplit := -1
	jsxEndAfterAnd := -1
	for i < len(expr) {
		ch := expr[i]
		if inStr != 0 {
			out.WriteByte(ch)
			if ch == '\\' && inStr != '`' && i+1 < len(expr) {
				i++
				out.WriteByte(expr[i])
			} else if ch == inStr {
				inStr = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			inStr = ch
			out.WriteByte(ch)
			i++
			continue
		}
		switch ch {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case '&':
			if depth == 0 && i+1 < len(expr) && expr[i+1] == '&' {
				rest := strings.TrimSpace(expr[i+2:])
				if strings.HasPrefix(rest, "<") {
					condSplit = out.Len()
				}
			}
		}
		if ch == '<' && startsLikelyJSX(expr, i) {
			p := &gsxParser{s: expr, pos: i}
			if _, err := p.parseElement(); err == nil && p.pos > i {
				jsx := expr[i:p.pos]
				if !strings.Contains(jsx, "`") {
					out.WriteString("gsx`")
					out.WriteString(jsx)
					out.WriteByte('`')
					if condSplit >= 0 && strings.TrimSpace(expr[p.pos:]) == "" {
						jsxEndAfterAnd = out.Len()
					}
					i = p.pos
					continue
				}
			}
		}
		out.WriteByte(ch)
		i++
	}
	res := out.String()
	if condSplit >= 0 && jsxEndAfterAnd == len(res) {
		lhs := strings.TrimSpace(res[:condSplit])
		rhs := strings.TrimSpace(res[condSplit+2:])
		if lhs != "" && rhs != "" {
			return fmt.Sprintf("func() *_fwGSXNode { if %s { return %s }; return nil }()", lhs, rhs)
		}
	}
	return res
}

func startsLikelyJSX(s string, pos int) bool {
	if pos+1 >= len(s) {
		return false
	}
	next := s[pos+1]
	isTagStart := next == '>' || (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z')
	if !isTagStart {
		return false
	}
	j := pos - 1
	for j >= 0 && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
		j--
	}
	if j < 0 {
		return true
	}
	prev := s[j]
	// Do not misinterpret binary comparison `x < y` or `1 < y` or `a() < y`
	if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == ')' || prev == ']' || prev == '"' || prev == '\'' || prev == '`' {
		// Exception: keyword like `return <div/>` or `else <div/>`
		wordStart := j
		for wordStart >= 0 && ((s[wordStart] >= 'a' && s[wordStart] <= 'z') || (s[wordStart] >= 'A' && s[wordStart] <= 'Z') || (s[wordStart] >= '0' && s[wordStart] <= '9') || s[wordStart] == '_') {
			wordStart--
		}
		word := s[wordStart+1 : j+1]
		return word == "return" || word == "in" || word == "else" || word == "yield"
	}
	return true
}

// --- Code Emission (Go *_fwGSXNode lowering & Component Synthesis) ---

func (t *fwTranspiler) emitGSXTemplate(n *gotreesitter.Node) string {
	raw := t.text(n)
	inner, err := extractGSXTemplateBody(raw)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}
	ast, err := parseGSXTemplate(inner)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: gsx error: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}
	t.needsGSXHelper = true
	t.needsHTML = true
	t.needsStrings = true
	t.needsFmt = true
	return t.emitGSXNodeExpr(ast)
}

func (t *fwTranspiler) emitGSXExprHole(expr string) string {
	rewritten := rewriteEmbeddedJSXInFWExpr(expr)
	if transpiled, err := t.transpileInlineFWExpr(rewritten); err == nil {
		return transpiled
	}
	return rewritten
}

func (t *fwTranspiler) emitGSXNodeExpr(n *gsxASTNode) string {
	if n == nil {
		return "_fwGSXFragment()"
	}
	switch n.kind {
	case gsxNodeFragment:
		var childArgs []string
		for _, ch := range n.children {
			childArgs = append(childArgs, t.emitGSXChildArg(ch))
		}
		return fmt.Sprintf("_fwGSXFragment(%s)", strings.Join(childArgs, ", "))
	case gsxNodeText:
		if n.raw {
			return fmt.Sprintf("_fwGSXRawText(%s)", strconv.Quote(n.text))
		}
		return fmt.Sprintf("_fwGSXText(%s)", strconv.Quote(n.text))
	case gsxNodeExpr:
		return fmt.Sprintf("_fwGSXNodeFromAny(%s)", t.emitGSXExprHole(n.expr))
	case gsxNodeComponent:
		return t.emitGSXComponentCall(n)
	case gsxNodeElement:
		var attrPairs []string
		var spreads []string
		for _, a := range n.attrs {
			switch {
			case a.spread:
				spreads = append(spreads, t.emitGSXExprHole(a.value))
			case a.isBool:
				attrPairs = append(attrPairs, fmt.Sprintf("[2]string{%s, \"true\"}", strconv.Quote(a.name)))
			case a.isExpr:
				goExpr := t.emitGSXExprHole(a.value)
				attrPairs = append(attrPairs, fmt.Sprintf("[2]string{%s, fmt.Sprint(%s)}", strconv.Quote(a.name), goExpr))
			default:
				attrPairs = append(attrPairs, fmt.Sprintf("[2]string{%s, %s}", strconv.Quote(a.name), strconv.Quote(a.value)))
			}
		}
		attrsLiteral := "nil"
		if len(attrPairs) > 0 {
			attrsLiteral = "[][2]string{" + strings.Join(attrPairs, ", ") + "}"
		}
		if len(spreads) > 0 {
			attrsLiteral = fmt.Sprintf("_fwGSXMergeAttrs(%s, %s)", attrsLiteral, strings.Join(spreads, ", "))
		}
		var childArgs []string
		for _, ch := range n.children {
			childArgs = append(childArgs, t.emitGSXChildArg(ch))
		}
		if len(childArgs) == 0 {
			return fmt.Sprintf("_fwGSXElem(%s, %s)", strconv.Quote(n.tag), attrsLiteral)
		}
		return fmt.Sprintf("_fwGSXElem(%s, %s, %s)", strconv.Quote(n.tag), attrsLiteral, strings.Join(childArgs, ", "))
	}
	return "_fwGSXFragment()"
}

func (t *fwTranspiler) emitGSXChildArg(n *gsxASTNode) string {
	return t.emitGSXNodeExpr(n)
}

func (t *fwTranspiler) emitGSXComponentCall(n *gsxASTNode) string {
	var fields []string
	for _, a := range n.attrs {
		if a.spread {
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("gsx error: spread {...%s} is not supported on component <%s>", a.value, n.tag))
			continue
		}
		fieldName := capitalizeExport(strings.ReplaceAll(a.name, "-", "_"))
		if a.isBool {
			fields = append(fields, fmt.Sprintf("%s: true", fieldName))
		} else if a.isExpr {
			fields = append(fields, fmt.Sprintf("%s: %s", fieldName, t.emitGSXExprHole(a.value)))
		} else {
			fields = append(fields, fmt.Sprintf("%s: %s", fieldName, strconv.Quote(a.value)))
		}
	}
	if len(fields) == 0 && len(n.children) == 0 {
		return fmt.Sprintf("%s()", n.tag)
	}
	if len(n.children) > 0 {
		var childArgs []string
		for _, ch := range n.children {
			childArgs = append(childArgs, t.emitGSXChildArg(ch))
		}
		fields = append(fields, fmt.Sprintf("Children: _fwGSXFragment(%s)", strings.Join(childArgs, ", ")))
	}
	return fmt.Sprintf("%s(%sProps{%s})", n.tag, n.tag, strings.Join(fields, ", "))
}

func (t *fwTranspiler) extractComponentParams(params *gotreesitter.Node) []gsxParamSpec {
	if params == nil {
		return nil
	}
	var out []gsxParamSpec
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
		switch nt {
		case "fn_typed_param":
			nameNode := t.childByField(child, "name")
			typeNode := t.childByField(child, "type")
			if nameNode != nil && typeNode != nil {
				nm := t.text(nameNode)
				out = append(out, gsxParamSpec{
					origName:   nm,
					exportName: capitalizeExport(nm),
					goType:     t.text(typeNode),
				})
			}
		case "fn_go_param":
			for j := 0; j < int(child.NamedChildCount()); j++ {
				gc := child.NamedChild(j)
				if gc != nil && t.nodeType(gc) == "parameter_declaration" {
					out = append(out, t.extractGoParamSpecs(gc)...)
				}
			}
		case "parameter_declaration":
			out = append(out, t.extractGoParamSpecs(child)...)
		}
	}
	return out
}

func (t *fwTranspiler) extractGoParamSpecs(paramDecl *gotreesitter.Node) []gsxParamSpec {
	typeNode := t.childByField(paramDecl, "type")
	if typeNode == nil {
		return nil
	}
	typ := t.text(typeNode)
	var out []gsxParamSpec
	for j := 0; j < int(paramDecl.ChildCount()); j++ {
		if paramDecl.FieldNameForChild(j, t.lang) == "name" {
			if nm := paramDecl.Child(j); nm != nil {
				name := t.text(nm)
				out = append(out, gsxParamSpec{
					origName:   name,
					exportName: capitalizeExport(name),
					goType:     typ,
				})
			}
		}
	}
	return out
}

func (t *fwTranspiler) emitComponentDecl(n *gotreesitter.Node) string {
	kindNode := t.childByField(n, "kind")
	nameNode := t.childByField(n, "name")
	paramsNode := t.childByField(n, "parameters")
	bodyNode := t.childByField(n, "body")
	if nameNode == nil || bodyNode == nil {
		return t.text(n)
	}
	isIsland := kindNode != nil && t.text(kindNode) == "island"
	name := t.text(nameNode)
	params := t.extractComponentParams(paramsNode)

	t.needsGSXHelper = true
	t.needsHTML = true
	t.needsStrings = true
	t.needsFmt = true

	var b strings.Builder
	hasChildrenParam := false
	fmt.Fprintf(&b, "type %sProps struct {\n", name)
	for _, p := range params {
		if p.exportName == "Children" {
			hasChildrenParam = true
		}
		fmt.Fprintf(&b, "\t%s %s\n", p.exportName, p.goType)
	}
	if !hasChildrenParam {
		b.WriteString("\tChildren *_fwGSXNode\n")
	}
	b.WriteString("}\n\n")
	if isIsland {
		b.WriteString("//gosx:island\n")
	}
	if len(params) > 0 {
		fmt.Fprintf(&b, "func %s(props %sProps) *_fwGSXNode {\n", name, name)
	} else {
		fmt.Fprintf(&b, "func %s() *_fwGSXNode {\n", name)
	}

	bodyCode := t.withTypeScope(func() {
		for _, p := range params {
			if t.typeEnv != nil {
				t.registerBinding(p.origName, parseTypeString(p.goType))
			}
		}
	}, func() string {
		var inner strings.Builder
		for _, p := range params {
			if p.origName != "props" {
				fmt.Fprintf(&inner, "\t%s := props.%s\n\t_ = %s\n", p.origName, p.exportName, p.origName)
			}
		}
		if t.nodeType(bodyNode) == "block" {
			blk := strings.TrimSpace(t.emit(bodyNode))
			if strings.HasPrefix(blk, "{") && strings.HasSuffix(blk, "}") {
				blk = strings.TrimSpace(blk[1 : len(blk)-1])
			}
			inner.WriteString(blk)
			if blk != "" && !strings.HasSuffix(blk, "\n") {
				inner.WriteByte('\n')
			}
		} else {
			fmt.Fprintf(&inner, "\treturn %s\n", t.emit(bodyNode))
		}
		return inner.String()
	})
	b.WriteString(bodyCode)
	b.WriteString("}\n")
	return b.String()
}

// --- TranspileToGSX (.fw -> native .gsx) ---

// TranspileToGSX converts Ferrous Wheel component/island/gsx declarations into
// native .gsx source compatible with the GoSX compiler.
func TranspileToGSX(source []byte) (string, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return "", err
	}
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		return "", err
	}
	defer tree.Release()
	root := tree.RootNode()
	if err := validateNoUnparsedText(root, lang, source, ""); err != nil {
		return "", err
	}

	pkgName := "main"
	var components []*gotreesitter.Node
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "package_clause":
			if nameNode := n.ChildByFieldName("name", lang); nameNode != nil {
				pkgName = string(source[nameNode.StartByte():nameNode.EndByte()])
			} else {
				for i := 0; i < int(n.NamedChildCount()); i++ {
					ch := n.NamedChild(i)
					if ch != nil && ch.Type(lang) == "package_identifier" {
						pkgName = string(source[ch.StartByte():ch.EndByte()])
						break
					}
				}
			}
		case "component_declaration":
			components = append(components, n)
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)

	if len(components) == 0 {
		return "", fmt.Errorf("no component or island declarations found to emit as .gsx")
	}

	helperT := &fwTranspiler{src: source, lang: lang}
	var out strings.Builder
	fmt.Fprintf(&out, "package %s\n\n", pkgName)

	for idx, comp := range components {
		kindNode := helperT.childByField(comp, "kind")
		nameNode := helperT.childByField(comp, "name")
		paramsNode := helperT.childByField(comp, "parameters")
		bodyNode := helperT.childByField(comp, "body")
		if nameNode == nil || bodyNode == nil {
			continue
		}
		isIsland := kindNode != nil && helperT.text(kindNode) == "island"
		name := helperT.text(nameNode)
		params := helperT.extractComponentParams(paramsNode)

		if len(params) > 0 {
			fmt.Fprintf(&out, "type %sProps struct {\n", name)
			for _, p := range params {
				fmt.Fprintf(&out, "\t%s %s\n", p.exportName, p.goType)
			}
			out.WriteString("}\n\n")
		}
		if isIsland {
			out.WriteString("//gosx:island\n")
		}
		if len(params) > 0 {
			fmt.Fprintf(&out, "component %s(props: %sProps) {\n", name, name)
		} else {
			fmt.Fprintf(&out, "component %s() {\n", name)
		}

		bodyGSX := convertBodyToNativeGSX(helperT, bodyNode, params)
		out.WriteString(bodyGSX)
		out.WriteString("}\n")
		if idx+1 < len(components) {
			out.WriteByte('\n')
		}
	}
	return out.String(), nil
}

func convertBodyToNativeGSX(t *fwTranspiler, bodyNode *gotreesitter.Node, params []gsxParamSpec) string {
	paramRewrites := make(map[string]string, len(params))
	for _, p := range params {
		paramRewrites[p.origName] = "props." + p.exportName
	}

	// Replace gsx`...` blocks inside body source with native markup and map prop identifiers.
	raw := strings.TrimSpace(t.text(bodyNode))
	if t.nodeType(bodyNode) == "block" {
		if strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}") {
			raw = strings.TrimSpace(raw[1 : len(raw)-1])
		}
	} else {
		raw = "return " + raw
	}

	// Extract pure local let bindings outside gsx`...` and inline them into GSX
	// expressions (strict .gsx components only permit signal/computed/handler decls).
	// Also map `let` -> `:=` for signal/computed/handler declarations.
	rawLines := strings.Split(raw, "\n")
	var keptRaw []string
	inRawBT := false
	for _, ln := range rawLines {
		trimmed := strings.TrimSpace(ln)
		if !inRawBT {
			if name, rhs, ok := parseFWLetBindingLine(trimmed); ok {
				rewrittenRHS := rewriteIdentTokens(rhs, paramRewrites)
				if strings.HasPrefix(rewrittenRHS, "signal.") || strings.Contains(rewrittenRHS, "computed") || strings.HasPrefix(rewrittenRHS, "func(") {
					keptRaw = append(keptRaw, name+" := "+rewrittenRHS)
					continue
				}
				if strings.ContainsAny(rewrittenRHS, " +-*/%&|^<>=!:") && !strings.HasPrefix(rewrittenRHS, "\"") {
					rewrittenRHS = "(" + rewrittenRHS + ")"
				}
				paramRewrites[name] = rewrittenRHS
				continue
			}
		}
		keptRaw = append(keptRaw, ln)
		for k := 0; k < len(ln); k++ {
			if ln[k] == '`' {
				inRawBT = !inRawBT
			}
		}
	}
	raw = strings.Join(keptRaw, "\n")

	// Replace every gsx`...` with its unwrapped inner markup
	var replaced strings.Builder
	i := 0
	for i < len(raw) {
		if strings.HasPrefix(raw[i:], "gsx`") {
			end := strings.IndexByte(raw[i+4:], '`')
			if end >= 0 {
				markup := raw[i+4 : i+4+end]
				markup = rewriteMarkupBracesForGSX(markup, paramRewrites)
				replaced.WriteString(strings.TrimSpace(markup))
				i += 4 + end + 1
				continue
			}
		}
		replaced.WriteByte(raw[i])
		i++
	}

	lines := strings.Split(replaced.String(), "\n")
	var final strings.Builder
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		final.WriteByte('\t')
		final.WriteString(trimmed)
		final.WriteByte('\n')
	}
	return final.String()
}

func parseFWLetBindingLine(line string) (name, rhs string, ok bool) {
	rest := line
	switch {
	case strings.HasPrefix(line, "let mut "):
		rest = strings.TrimSpace(strings.TrimPrefix(line, "let mut "))
	case strings.HasPrefix(line, "let "):
		rest = strings.TrimSpace(strings.TrimPrefix(line, "let "))
	default:
		return "", "", false
	}
	if eq := strings.IndexByte(rest, '='); eq > 0 && !strings.HasPrefix(rest[eq:], "==") {
		lhs := strings.TrimSpace(rest[:eq])
		val := strings.TrimSpace(rest[eq+1:])
		if isValidGSXIdent(lhs) && val != "" {
			return lhs, val, true
		}
	}
	return "", "", false
}

func isValidGSXIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 && !unicode.IsLetter(r) && r != '_' {
			return false
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func rewriteMarkupBracesForGSX(markup string, rewrites map[string]string) string {
	if len(rewrites) == 0 {
		return markup
	}
	var out strings.Builder
	i := 0
	for i < len(markup) {
		if markup[i] == '{' {
			end := scanInterpolationEnd(markup, i+1)
			if end > i {
				expr := strings.TrimSpace(markup[i+1 : end])
				out.WriteByte('{')
				out.WriteString(rewriteIdentTokens(expr, rewrites))
				out.WriteByte('}')
				i = end + 1
				continue
			}
		}
		out.WriteByte(markup[i])
		i++
	}
	return out.String()
}

func rewriteIdentTokens(expr string, rewrites map[string]string) string {
	var out strings.Builder
	i := 0
	inStr := byte(0)
	for i < len(expr) {
		ch := expr[i]
		if inStr != 0 {
			out.WriteByte(ch)
			if ch == '\\' && inStr != '`' && i+1 < len(expr) {
				i++
				out.WriteByte(expr[i])
			} else if ch == inStr {
				inStr = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			inStr = ch
			out.WriteByte(ch)
			i++
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
			start := i
			for i < len(expr) && ((expr[i] >= 'a' && expr[i] <= 'z') || (expr[i] >= 'A' && expr[i] <= 'Z') || (expr[i] >= '0' && expr[i] <= '9') || expr[i] == '_') {
				i++
			}
			ident := expr[start:i]
			prevDot := start > 0 && expr[start-1] == '.'
			if repl, ok := rewrites[ident]; ok && !prevDot {
				out.WriteString(repl)
			} else {
				out.WriteString(ident)
			}
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

// --- LSP Hover Preview ---

// FormatGSXHover produces a Markdown hover preview for gsx`...` templates or component/island declarations.
func FormatGSXHover(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if node == nil || lang == nil {
		return ""
	}
	nt := node.Type(lang)
	helperT := &fwTranspiler{src: src, lang: lang}
	var b strings.Builder

	if nt == "component_declaration" {
		kindNode := helperT.childByField(node, "kind")
		nameNode := helperT.childByField(node, "name")
		paramsNode := helperT.childByField(node, "parameters")
		if nameNode == nil {
			return ""
		}
		isIsland := kindNode != nil && helperT.text(kindNode) == "island"
		badge := "GoSX Server Component"
		if isIsland {
			badge = "GoSX Interactive Island (`//gosx:island`)"
		}
		name := helperT.text(nameNode)
		params := helperT.extractComponentParams(paramsNode)
		fmt.Fprintf(&b, "### %s `%s`\n\n", badge, name)
		if len(params) > 0 {
			fmt.Fprintf(&b, "**Synthesized Props:** `type %sProps struct`\n\n", name)
			b.WriteString("| Prop Field | FW Param | Type |\n| --- | --- | --- |\n")
			for _, p := range params {
				fmt.Fprintf(&b, "| `%s` | `%s` | `%s` |\n", p.exportName, p.origName, p.goType)
			}
			b.WriteByte('\n')
		} else {
			b.WriteString("**Props:** none (0-arg component)\n\n")
		}
		// Find first gsx_template inside component body for preview
		if tmpl := findFirstChildType(node, lang, "gsx_template"); tmpl != nil {
			inner, err := extractGSXTemplateBody(helperT.text(tmpl))
			if err == nil {
				appendGSXTemplateSummary(&b, inner)
			}
		}
		return b.String()
	}

	if nt == "gsx_template" {
		inner, err := extractGSXTemplateBody(helperT.text(node))
		if err != nil {
			return fmt.Sprintf("### GoSX Template Error\n\n`%v`", err)
		}
		b.WriteString("### Embedded GoSX Template\n\n")
		appendGSXTemplateSummary(&b, inner)
		return b.String()
	}
	return ""
}

func findFirstChildType(n *gotreesitter.Node, lang *gotreesitter.Language, target string) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	if n.Type(lang) == target {
		return n
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if found := findFirstChildType(n.NamedChild(i), lang, target); found != nil {
			return found
		}
	}
	return nil
}

func appendGSXTemplateSummary(b *strings.Builder, inner string) {
	ast, err := parseGSXTemplate(inner)
	if err != nil {
		fmt.Fprintf(b, "**Validation Error:** `%v`\n", err)
		return
	}
	tags := make(map[string]int)
	var holes []string
	var collect func(n *gsxASTNode)
	collect = func(n *gsxASTNode) {
		if n == nil {
			return
		}
		if n.tag != "" {
			tags[n.tag]++
		}
		for _, a := range n.attrs {
			if a.isExpr {
				holes = append(holes, a.value)
			}
		}
		if n.kind == gsxNodeExpr {
			holes = append(holes, n.expr)
		}
		for _, ch := range n.children {
			collect(ch)
		}
	}
	collect(ast)

	tagNames := make([]string, 0, len(tags))
	for k := range tags {
		tagNames = append(tagNames, k)
	}
	sort.Strings(tagNames)
	if len(tagNames) > 0 {
		fmt.Fprintf(b, "**Elements:** `%s`\n", strings.Join(tagNames, "`, `"))
	}
	if len(holes) > 0 {
		fmt.Fprintf(b, "**Interpolations:** `%d` expression hole(s)\n", len(holes))
	}
	b.WriteString("\n**HTML Skeleton Preview:**\n```html\n")
	b.WriteString(renderGSXPreview(ast))
	b.WriteString("\n```\n")
}

func renderGSXPreview(n *gsxASTNode) string {
	if n == nil {
		return ""
	}
	switch n.kind {
	case gsxNodeFragment:
		var b strings.Builder
		for _, ch := range n.children {
			b.WriteString(renderGSXPreview(ch))
		}
		return b.String()
	case gsxNodeText:
		return n.text
	case gsxNodeExpr:
		return "{" + n.expr + "}"
	case gsxNodeElement, gsxNodeComponent:
		var b strings.Builder
		b.WriteByte('<')
		b.WriteString(n.tag)
		for _, a := range n.attrs {
			b.WriteByte(' ')
			if a.spread {
				b.WriteString("{..." + a.value + "}")
			} else if a.isBool {
				b.WriteString(a.name)
			} else if a.isExpr {
				fmt.Fprintf(&b, "%s={%s}", a.name, a.value)
			} else {
				fmt.Fprintf(&b, "%s=%q", a.name, a.value)
			}
		}
		if len(n.children) == 0 && (gsxVoidElements[strings.ToLower(n.tag)] || n.kind == gsxNodeComponent) {
			b.WriteString(" />")
			return b.String()
		}
		b.WriteByte('>')
		for _, ch := range n.children {
			b.WriteString(renderGSXPreview(ch))
		}
		fmt.Fprintf(&b, "</%s>", n.tag)
		return b.String()
	}
	return ""
}
