package ferrouswheel

import (
	"bytes"
	"fmt"
	"unicode/utf8"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// Format formats .fw source code and returns the formatted result.
// It parses the source with tree-sitter, walks the CST, and makes targeted
// whitespace adjustments while preserving comments and intentional structure.
// The formatter is idempotent: Format(Format(source)) equals Format(source).
// Source that does not parse returns a *ParseError.
func Format(source []byte) ([]byte, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return nil, fmt.Errorf("generate ferrous-wheel language: %w", err)
	}

	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	defer tree.Release()

	root := tree.RootNode()
	if root == nil {
		return nil, fmt.Errorf("parse returned nil root")
	}
	// Moving whitespace around a tree the parser had to repair can change
	// what the source means, so broken source is reported, not formatted.
	if root.HasError() {
		return nil, newParseErrorsError(root, lang, source, "")
	}

	f := &formatter{
		src:  source,
		lang: lang,
		out:  bytes.Buffer{},
	}
	f.out.Grow(len(source))
	f.formatNode(root, 0)
	// Emit any trailing content after the last token (e.g., final newline).
	if f.pos < uint32(len(source)) {
		f.out.Write(source[f.pos:])
	}
	return f.out.Bytes(), nil
}

type formatter struct {
	src  []byte
	lang *gotreesitter.Language
	out  bytes.Buffer
	// pos tracks the current position in the source being consumed.
	pos uint32
}

// nodeType returns the tree-sitter node type string.
func (f *formatter) nodeType(n *gotreesitter.Node) string {
	return n.Type(f.lang)
}

// formatNode processes a node. For leaf nodes, it emits the token text with
// appropriate whitespace. For internal nodes, it recurses into children.
func (f *formatter) formatNode(n *gotreesitter.Node, depth int) {
	if n == nil {
		return
	}

	ntype := f.nodeType(n)

	switch ntype {
	case "let_declaration":
		f.formatLetDecl(n, depth)
		return
	case "let_multi_declaration":
		f.formatLetMultiDecl(n, depth)
		return
	case "let_struct_declaration":
		f.formatLetStructDecl(n, depth)
		return
	case "let_slice_declaration":
		f.formatLetSliceDecl(n, depth)
		return
	case "fn_declaration":
		f.formatFnDecl(n, depth)
		return
	case "struct_field_decl":
		f.formatStructFieldDecl(n, depth)
		return
	case "struct_invariant", "requires_clause", "ensures_clause", "decreases_clause", "loop_invariant_clause", "invariant_statement":
		f.formatKeywordExpr(n, depth)
		return
	case "schema_column", "schema_col_opt":
		f.formatSchemaColumn(n, depth)
		return
	case "component_declaration":
		f.formatComponentDecl(n, depth)
		return
	case "theorem_declaration":
		f.formatTheoremDecl(n, depth)
		return
	case "named_argument":
		f.formatNamedArg(n, depth)
		return
	case "argument_list":
		if f.isSingleLine(n) {
			f.formatArgList(n, depth)
			return
		}
	case "list_literal":
		if f.isSingleLine(n) {
			f.formatListLiteral(n, depth)
			return
		}
	case "map_literal":
		if f.isSingleLine(n) {
			f.formatMapLiteral(n, depth)
			return
		}
	case "match_expression":
		f.formatMatchExpr(n, depth)
		return
	case "enum_declaration":
		f.formatEnumDecl(n, depth)
		return
	case "flag_field":
		f.formatFlagField(n, depth)
		return
	case "flag_short_opt":
		f.formatFlagShortOpt(n, depth)
		return
	}

	childCount := n.ChildCount()
	if childCount == 0 {
		// Leaf node: emit any whitespace gap before this token, then the token itself.
		f.emitGap(n.StartByte())
		f.emitToken(n)
		return
	}

	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child != nil {
			f.formatNode(child, depth)
		}
	}
}

// emitGap writes the whitespace between the current position and targetStart.
// It preserves newlines but normalizes horizontal whitespace on each line
// (though the leading indent is preserved from source, since we operate
// on the gaps between CST tokens).
func (f *formatter) emitGap(targetStart uint32) {
	if targetStart <= f.pos {
		return
	}
	gap := f.src[f.pos:targetStart]
	f.out.Write(gap)
	f.pos = targetStart
}

// emitGapIfComment emits the gap up to targetStart if it contains a line or block
// comment; otherwise it advances f.pos to targetStart without writing anything.
func (f *formatter) emitGapIfComment(targetStart uint32) bool {
	if targetStart <= f.pos {
		return false
	}
	gap := f.src[f.pos:targetStart]
	if bytes.Contains(gap, []byte("//")) || bytes.Contains(gap, []byte("/*")) {
		f.emitGap(targetStart)
		return true
	}
	f.pos = targetStart
	return false
}

// emitToken writes the source text for a leaf node.
func (f *formatter) emitToken(n *gotreesitter.Node) {
	start := n.StartByte()
	end := n.EndByte()
	if start < f.pos {
		start = f.pos
	}
	if end > start {
		f.out.Write(f.src[start:end])
		f.pos = end
	}
}

// emitString writes a literal string, advancing past the source range.
func (f *formatter) emitString(s string, skipTo uint32) {
	f.out.WriteString(s)
	if skipTo > f.pos {
		f.pos = skipTo
	}
}

// emitChild emits a child node: recurse if it has children, otherwise emit the token.
func (f *formatter) emitChild(child *gotreesitter.Node, depth int) {
	if child.ChildCount() > 0 {
		f.formatNode(child, depth)
	} else {
		f.emitToken(child)
	}
}

// formatLetDecl normalizes spacing in let declarations.
// "let   x   =   1" becomes "let x = 1"
// "let  mut  x = 1" becomes "let mut x = 1"
func (f *formatter) formatLetDecl(n *gotreesitter.Node, depth int) {
	// Emit any gap (including indentation) before this node.
	f.emitGap(n.StartByte())

	// Collect all children in order and emit them with normalized single spaces.
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}

		ctype := f.nodeType(child)

		if i == 0 {
			// First child is "let" keyword - emit directly.
			f.pos = child.StartByte()
			f.emitToken(child)
			continue
		}

		// Skip source gap unless it contains a comment that must be preserved.
		f.emitGapIfComment(child.StartByte())

		switch ctype {
		case ":":
			// "x: int" — no space before colon.
			f.out.WriteByte(':')
			f.pos = child.EndByte()
		case "=":
			// " =" — space before =. The space after = is added by the next
			// child's default case.
			f.out.WriteString(" =")
			f.pos = child.EndByte()
		default:
			f.out.WriteByte(' ')
			f.emitChild(child, depth)
		}
	}
}

// formatLetMultiDecl normalizes spacing in let multi-declarations.
// "let  (a, b)  =  f()" becomes "let (a, b) = f()"
func (f *formatter) formatLetMultiDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())

	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}

		ctype := f.nodeType(child)

		if i == 0 {
			// "let" keyword
			f.pos = child.StartByte()
			f.emitToken(child)
			continue
		}

		// Preserve comments in the original gap while normalizing whitespace.
		f.emitGapIfComment(child.StartByte())

		switch ctype {
		case "(":
			f.out.WriteString(" (")
			f.pos = child.EndByte()
		case ")":
			f.out.WriteByte(')')
			f.pos = child.EndByte()
		case ",":
			f.out.WriteByte(',')
			f.pos = child.EndByte()
		case "=":
			f.out.WriteString(" =")
			f.pos = child.EndByte()
		default:
			// For identifiers after "(" or ",", add a space.
			// After "(" we want no space, after "," we want one space.
			if i > 0 {
				prev := n.Child(i - 1)
				prevType := ""
				if prev != nil {
					prevType = f.nodeType(prev)
				}
				if prevType == "(" {
					// No space after open paren.
				} else {
					f.out.WriteByte(' ')
				}
			}
			f.emitChild(child, depth)
		}
	}
}

// formatMatchExpr formats match expressions with aligned => arrows.
func (f *formatter) formatMatchExpr(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())

	// Collect match arms and find the longest pattern for alignment.
	type armInfo struct {
		node       *gotreesitter.Node
		patternLen int
	}
	var arms []armInfo

	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child != nil && f.nodeType(child) == "match_arm" {
			plen := f.matchArmPatternLen(child)
			arms = append(arms, armInfo{node: child, patternLen: plen})
		}
	}

	// Find max pattern length for alignment.
	maxPatLen := 0
	for _, a := range arms {
		if a.patternLen > maxPatLen {
			maxPatLen = a.patternLen
		}
	}

	// Walk all children. When we hit a match_arm, format it specially.
	armIdx := 0
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)

		if ctype == "match_arm" && armIdx < len(arms) {
			f.formatMatchArm(child, depth+1, maxPatLen, arms[armIdx].patternLen)
			armIdx++
		} else {
			f.emitGap(child.StartByte())
			if child.ChildCount() > 0 {
				f.formatNode(child, depth)
			} else {
				f.emitToken(child)
			}
		}
	}
}

// matchArmPatternLen computes the text length of the pattern portion of a match arm
// (everything before the => token).
func (f *formatter) matchArmPatternLen(arm *gotreesitter.Node) int {
	for i := 0; i < arm.ChildCount(); i++ {
		child := arm.Child(i)
		if child != nil && f.nodeType(child) == "=>" {
			// Everything from arm start to => start, trimmed.
			patText := bytes.TrimSpace(f.src[arm.StartByte():child.StartByte()])
			return utf8.RuneCount(patText)
		}
	}
	return 0
}

// formatMatchArm formats a single match arm with => alignment.
func (f *formatter) formatMatchArm(arm *gotreesitter.Node, depth int, maxPatLen, thisPatLen int) {
	// Emit the gap (newline + indentation) before this arm.
	f.emitGap(arm.StartByte())

	padding := ""
	if maxPatLen > thisPatLen {
		padding = spaces(maxPatLen - thisPatLen)
	}

	childCount := arm.ChildCount()
	for i := 0; i < childCount; i++ {
		child := arm.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)

		if ctype == "=>" {
			f.emitGapIfComment(child.StartByte())
			f.emitString(padding+" => ", child.EndByte())
		} else if i > 0 {
			// For children after =>, preserve gap.
			prev := arm.Child(i - 1)
			if prev != nil && f.nodeType(prev) == "=>" {
				// Already handled space in => emission.
				f.emitGapIfComment(child.StartByte())
			} else {
				f.emitGap(child.StartByte())
			}
			if child.ChildCount() > 0 {
				f.formatNode(child, depth)
			} else {
				f.emitToken(child)
			}
		} else {
			f.emitGap(child.StartByte())
			if child.ChildCount() > 0 {
				f.formatNode(child, depth)
			} else {
				f.emitToken(child)
			}
		}
	}
}

// formatEnumDecl formats enum declarations with one variant per line.
func (f *formatter) formatEnumDecl(n *gotreesitter.Node, depth int) {
	// For now, just use the default formatting (preserve source structure).
	// Enum declarations in the grammar already expect one variant per line.
	f.emitGap(n.StartByte())
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child != nil {
			f.formatNode(child, depth)
		}
	}
}

// spaces returns a string of n spaces.
func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	b := make([]byte, n)
	for i := range b {
		b[i] = ' '
	}
	return string(b)
}

func (f *formatter) isSingleLine(n *gotreesitter.Node) bool {
	if n == nil {
		return true
	}
	return !bytes.ContainsRune(f.src[n.StartByte():n.EndByte()], '\n')
}

func (f *formatter) formatLetStructDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		if i == 0 {
			f.pos = child.StartByte()
			f.emitToken(child)
			continue
		}
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case "{":
			f.out.WriteString(" { ")
			f.pos = child.EndByte()
		case "}":
			f.out.WriteString(" }")
			f.pos = child.EndByte()
		case ",":
			f.out.WriteByte(',')
			f.pos = child.EndByte()
		case "=":
			f.out.WriteString(" = ")
			f.pos = child.EndByte()
		case "let_struct_field":
			if i > 0 {
				prevType := f.nodeType(n.Child(i - 1))
				if prevType == "," {
					f.out.WriteByte(' ')
				}
			}
			f.formatLetStructField(child)
		default:
			if ctype == "mut" {
				f.out.WriteByte(' ')
				f.emitToken(child)
			} else {
				f.emitChild(child, depth)
			}
		}
	}
}

func (f *formatter) formatLetStructField(n *gotreesitter.Node) {
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case ":":
			f.out.WriteString(": ")
			f.pos = child.EndByte()
		default:
			f.emitToken(child)
		}
	}
}

func (f *formatter) formatLetSliceDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		if i == 0 {
			f.pos = child.StartByte()
			f.emitToken(child)
			continue
		}
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case "[":
			f.out.WriteString(" [")
			f.pos = child.EndByte()
		case "]":
			f.out.WriteByte(']')
			f.pos = child.EndByte()
		case ",":
			f.out.WriteByte(',')
			f.pos = child.EndByte()
		case "=":
			f.out.WriteString(" = ")
			f.pos = child.EndByte()
		case "let_slice_rest":
			if i > 0 && f.nodeType(n.Child(i-1)) == "," {
				f.out.WriteByte(' ')
			}
			for j := 0; j < child.ChildCount(); j++ {
				gc := child.Child(j)
				if gc != nil {
					f.emitGapIfComment(gc.StartByte())
					f.emitToken(gc)
				}
			}
		default:
			if ctype == "mut" {
				f.out.WriteByte(' ')
				f.emitToken(child)
			} else {
				if i > 0 && f.nodeType(n.Child(i-1)) == "," {
					f.out.WriteByte(' ')
				}
				f.emitChild(child, depth)
			}
		}
	}
}

func (f *formatter) formatNamedArg(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		f.emitGapIfComment(child.StartByte())
		if f.nodeType(child) == ":" {
			f.out.WriteString(": ")
			f.pos = child.EndByte()
			continue
		}
		f.emitChild(child, depth)
	}
}

func (f *formatter) formatArgList(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case "(", ")", ",":
			f.emitToken(child)
		default:
			if i > 0 && f.nodeType(n.Child(i-1)) == "," {
				f.out.WriteByte(' ')
			}
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatListLiteral(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case "[", "]", ",":
			f.emitToken(child)
		default:
			if i > 0 && f.nodeType(n.Child(i-1)) == "," {
				f.out.WriteByte(' ')
			}
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatMapLiteral(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case "map", "{", "}", ",":
			f.emitToken(child)
		case "map_literal_entry":
			if i > 0 && f.nodeType(n.Child(i-1)) == "," {
				f.out.WriteByte(' ')
			}
			for j := 0; j < child.ChildCount(); j++ {
				ec := child.Child(j)
				if ec == nil {
					continue
				}
				f.emitGapIfComment(ec.StartByte())
				if f.nodeType(ec) == ":" {
					f.out.WriteString(": ")
					f.pos = ec.EndByte()
					continue
				}
				f.emitChild(ec, depth)
			}
		default:
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatFnDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		prev := ""
		if i > 0 && n.Child(i-1) != nil {
			prev = f.nodeType(n.Child(i - 1))
		}
		switch ctype {
		case "locked":
			f.emitGapIfComment(child.StartByte())
			f.emitToken(child)
		case "fn_cache_modifier":
			f.emitGapIfComment(child.StartByte())
			f.emitChild(child, depth)
			f.out.WriteByte(' ')
		case "fn_contract":
			f.emitGap(child.StartByte())
			f.formatNode(child, depth)
		case "fn":
			hasComment := f.emitGapIfComment(child.StartByte())
			if !hasComment && prev == "locked" {
				f.out.WriteByte(' ')
			}
			f.emitToken(child)
		case "identifier":
			hasComment := f.emitGapIfComment(child.StartByte())
			if !hasComment && prev == "fn" {
				f.out.WriteByte(' ')
			}
			f.emitToken(child)
		case "type_parameter_list":
			f.emitGapIfComment(child.StartByte())
			f.emitChild(child, depth)
		case "fn_parameter_list":
			f.emitGapIfComment(child.StartByte())
			if f.isSingleLine(child) {
				f.formatFnParamList(child, depth)
			} else {
				f.emitChild(child, depth)
			}
		case "=>":
			gap := f.src[f.pos:child.StartByte()]
			if prev == "fn_contract" && bytes.Contains(gap, []byte("\n")) {
				f.emitGap(child.StartByte())
				f.out.WriteString("=> ")
				f.pos = child.EndByte()
			} else {
				f.emitGapIfComment(child.StartByte())
				f.out.WriteString(" => ")
				f.pos = child.EndByte()
			}
		case "block":
			gap := f.src[f.pos:child.StartByte()]
			if bytes.Contains(gap, []byte("//")) || bytes.Contains(gap, []byte("/*")) || (prev == "fn_contract" && bytes.Contains(gap, []byte("\n"))) {
				f.emitGap(child.StartByte())
			} else {
				f.pos = child.StartByte()
				if prev != "=>" {
					f.out.WriteByte(' ')
				}
			}
			f.formatNode(child, depth)
		default:
			gap := f.src[f.pos:child.StartByte()]
			if bytes.Contains(gap, []byte("//")) || bytes.Contains(gap, []byte("/*")) {
				f.emitGap(child.StartByte())
			} else if bytes.Contains(gap, []byte("->")) {
				f.out.WriteString(" -> ")
				f.pos = child.StartByte()
			} else if prev == "fn_contract" && bytes.Contains(gap, []byte("\n")) {
				f.emitGap(child.StartByte())
			} else {
				f.pos = child.StartByte()
				if prev != "=>" {
					f.out.WriteByte(' ')
				}
			}
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatFnParamList(n *gotreesitter.Node, depth int) {
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		f.emitGapIfComment(child.StartByte())
		switch ctype {
		case "(", ")", ",":
			f.emitToken(child)
		case "fn_parameter":
			if i > 0 && f.nodeType(n.Child(i-1)) == "," {
				f.out.WriteByte(' ')
			}
			f.formatFnParam(child, depth)
		default:
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatFnParam(n *gotreesitter.Node, depth int) {
	if n.NamedChildCount() == 1 {
		inner := n.NamedChild(0)
		switch f.nodeType(inner) {
		case "fn_typed_param":
			for j := 0; j < inner.ChildCount(); j++ {
				gc := inner.Child(j)
				if gc == nil {
					continue
				}
				f.emitGapIfComment(gc.StartByte())
				switch f.nodeType(gc) {
				case ":":
					f.out.WriteString(": ")
					f.pos = gc.EndByte()
				case "=":
					f.out.WriteString(" = ")
					f.pos = gc.EndByte()
				default:
					f.emitChild(gc, depth)
				}
			}
			return
		case "fn_mut_self_param":
			for j := 0; j < inner.ChildCount(); j++ {
				gc := inner.Child(j)
				if gc != nil {
					hasComment := f.emitGapIfComment(gc.StartByte())
					if !hasComment && j > 0 {
						f.out.WriteByte(' ')
					}
					f.emitToken(gc)
				}
			}
			return
		case "fn_go_param":
			for j := 0; j < inner.ChildCount(); j++ {
				gc := inner.Child(j)
				if gc == nil {
					continue
				}
				f.emitGapIfComment(gc.StartByte())
				if f.nodeType(gc) == "=" {
					f.out.WriteString(" = ")
					f.pos = gc.EndByte()
					continue
				}
				f.emitChild(gc, depth)
			}
			return
		}
	}
	f.emitChild(n, depth)
}

func (f *formatter) formatFlagField(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		f.emitGapIfComment(child.StartByte())
		switch f.nodeType(child) {
		case ":":
			f.out.WriteString(": ")
			f.pos = child.EndByte()
		case "=":
			f.out.WriteString(" = ")
			f.pos = child.EndByte()
		case ",":
			f.out.WriteString(", ")
			f.pos = child.EndByte()
		default:
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatStructFieldDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		hasComment := f.emitGapIfComment(child.StartByte())
		switch f.nodeType(child) {
		case ":":
			f.out.WriteString(": ")
			f.pos = child.EndByte()
		case "where":
			if !hasComment {
				f.out.WriteByte(' ')
			}
			f.out.WriteString("where ")
			f.pos = child.EndByte()
		default:
			if !hasComment && i > 0 && (f.nodeType(child) == "interpreted_string_literal" || f.nodeType(child) == "raw_string_literal") {
				f.out.WriteByte(' ')
			}
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatFlagShortOpt(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		f.emitGapIfComment(child.StartByte())
		if f.nodeType(child) == ":" {
			f.out.WriteString(": ")
			f.pos = child.EndByte()
			continue
		}
		f.emitChild(child, depth)
	}
}

func (f *formatter) formatKeywordExpr(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		if i == 0 {
			f.pos = child.StartByte()
			f.emitToken(child)
			continue
		}
		if !f.emitGapIfComment(child.StartByte()) {
			f.out.WriteByte(' ')
		}
		f.emitChild(child, depth)
	}
}

func (f *formatter) formatSchemaColumn(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		f.emitGapIfComment(child.StartByte())
		switch f.nodeType(child) {
		case ":":
			f.out.WriteString(": ")
			f.pos = child.EndByte()
		case ",":
			f.out.WriteString(", ")
			f.pos = child.EndByte()
		default:
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatComponentDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		switch ctype {
		case "component", "island":
			f.emitGapIfComment(child.StartByte())
			f.emitToken(child)
		case "identifier":
			hasComment := f.emitGapIfComment(child.StartByte())
			if !hasComment && i > 0 {
				prev := f.nodeType(n.Child(i - 1))
				if prev == "component" || prev == "island" {
					f.out.WriteByte(' ')
				}
			}
			f.emitToken(child)
		case "fn_parameter_list":
			f.emitGapIfComment(child.StartByte())
			if f.isSingleLine(child) {
				f.formatFnParamList(child, depth)
			} else {
				f.emitChild(child, depth)
			}
		case "=>":
			f.emitGapIfComment(child.StartByte())
			f.out.WriteString(" => ")
			f.pos = child.EndByte()
		case "block":
			gap := f.src[f.pos:child.StartByte()]
			if bytes.Contains(gap, []byte("//")) || bytes.Contains(gap, []byte("/*")) {
				f.emitGap(child.StartByte())
			} else {
				f.pos = child.StartByte()
				prev := ""
				if i > 0 {
					prev = f.nodeType(n.Child(i - 1))
				}
				if prev != "=>" {
					f.out.WriteByte(' ')
				}
			}
			f.formatNode(child, depth)
		default:
			f.emitGapIfComment(child.StartByte())
			f.emitChild(child, depth)
		}
	}
}

func (f *formatter) formatTheoremDecl(n *gotreesitter.Node, depth int) {
	f.emitGap(n.StartByte())
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		ctype := f.nodeType(child)
		switch ctype {
		case "theorem":
			f.emitGapIfComment(child.StartByte())
			f.emitToken(child)
		case "identifier":
			hasComment := f.emitGapIfComment(child.StartByte())
			if !hasComment && i > 0 {
				f.out.WriteByte(' ')
			}
			f.emitToken(child)
		case "fn_parameter_list":
			f.emitGapIfComment(child.StartByte())
			if f.isSingleLine(child) {
				f.formatFnParamList(child, depth)
			} else {
				f.emitChild(child, depth)
			}
		case "requires_clause":
			gap := f.src[f.pos:child.StartByte()]
			if bytes.Contains(gap, []byte("\n")) || bytes.Contains(gap, []byte("//")) || bytes.Contains(gap, []byte("/*")) {
				f.emitGap(child.StartByte())
			} else {
				f.pos = child.StartByte()
				f.out.WriteByte(' ')
			}
			f.emitChild(child, depth)
		case "proves":
			gap := f.src[f.pos:child.StartByte()]
			if bytes.Contains(gap, []byte("\n")) || bytes.Contains(gap, []byte("//")) || bytes.Contains(gap, []byte("/*")) {
				f.emitGap(child.StartByte())
			} else {
				f.pos = child.StartByte()
				f.out.WriteByte(' ')
			}
			f.emitToken(child)
		case "by":
			if !f.emitGapIfComment(child.StartByte()) {
				f.out.WriteByte(' ')
			}
			f.out.WriteString("by")
			f.pos = child.EndByte()
		default:
			if !f.emitGapIfComment(child.StartByte()) {
				f.out.WriteByte(' ')
			}
			f.emitChild(child, depth)
		}
	}
}
