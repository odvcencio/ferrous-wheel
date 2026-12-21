package ferrouswheel

import (
	"fmt"
	"sort"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// LintSeverity indicates how serious a lint diagnostic is.
type LintSeverity int

const (
	LintError   LintSeverity = iota // blocks transpilation
	LintWarning                     // reported, doesn't block
	LintInfo                        // informational
)

func (s LintSeverity) String() string {
	switch s {
	case LintError:
		return "error"
	case LintWarning:
		return "warning"
	case LintInfo:
		return "info"
	default:
		return "unknown"
	}
}

// LintDiagnostic is a single lint finding.
type LintDiagnostic struct {
	Rule     string       `json:"rule"`
	Line     int          `json:"line"`
	Col      int          `json:"col"`
	Message  string       `json:"message"`
	Severity LintSeverity `json:"severity"`
	Fix      *LintFix     `json:"fix,omitempty"`
}

// LintFix describes a source edit suggested by a lint diagnostic.
type LintFix struct {
	Title       string `json:"title"`
	StartByte   uint32 `json:"startByte"`
	EndByte     uint32 `json:"endByte"`
	Replacement string `json:"replacement"`
}

// ApplyLintFixes applies valid, non-overlapping fixes from right to left.
func ApplyLintFixes(src []byte, diags []LintDiagnostic) []byte {
	fixes := make([]LintFix, 0, len(diags))
	for _, d := range diags {
		if d.Fix != nil && d.Fix.StartByte <= d.Fix.EndByte && d.Fix.EndByte <= uint32(len(src)) {
			fixes = append(fixes, *d.Fix)
		}
	}
	sort.SliceStable(fixes, func(i, j int) bool {
		if fixes[i].StartByte != fixes[j].StartByte {
			return fixes[i].StartByte > fixes[j].StartByte
		}
		return fixes[i].EndByte > fixes[j].EndByte
	})
	out := append([]byte(nil), src...)
	lastStart := uint32(len(src))
	for _, fix := range fixes {
		if fix.EndByte > lastStart {
			continue
		}
		out = append(out[:fix.StartByte], append([]byte(fix.Replacement), out[fix.EndByte:]...)...)
		lastStart = fix.StartByte
	}
	return out
}

// LintContext provides the shared state available to lint rules.
type LintContext struct {
	Lang    *gotreesitter.Language
	Src     []byte
	TypeEnv *TypeEnv
	Root    *gotreesitter.Node
}

// NodeLintRule checks individual AST nodes.
type NodeLintRule interface {
	Name() string
	Description() string
	Severity() LintSeverity
	Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic
}

// ScopeLintRule performs whole-scope analysis (e.g., unused bindings).
type ScopeLintRule interface {
	Name() string
	Description() string
	Severity() LintSeverity
	CheckScope(scope *Scope, root *gotreesitter.Node, ctx *LintContext) []LintDiagnostic
}

// Global rule registries.
var (
	nodeRules  []NodeLintRule
	scopeRules []ScopeLintRule
)

func init() {
	nodeRules = []NodeLintRule{
		&emptyMatchRule{},
		&unreachableMatchArmRule{},
		&missingElseIfExprRule{},
		&emptyBlockRule{},
		&unreachableAfterGuardRule{},
		// Type-aware rules:
		&redundantTryRule{},
		&unnecessarySafeNavRule{},
		// Logging rules:
		&bareErrorRule{},
		&bareFatalRule{},
		&debugNoAttrsRule{},
		&timeEmptyBlockRule{},
		&withNoLogsRule{},
		&withSingleLogRule{},
		&nestedTimeSameNameRule{},
		&logInHotLoopRule{},
		&letSwallowRule{},
	}
	scopeRules = []ScopeLintRule{
		&unusedLetRule{},
		&unusedMutRule{},
		&shadowedLetRule{},
	}
}

// Lint runs all lint rules on the given source and returns diagnostics.
// Source that does not parse returns a *ParseError and no diagnostics.
func Lint(source []byte) ([]LintDiagnostic, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return nil, err
	}

	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		return nil, err
	}
	defer tree.Release()
	root := tree.RootNode()
	// Lint rules read a tree that the parser repaired as if it were sound,
	// so their findings on broken source mislead. Report the syntax instead.
	if root != nil && root.HasError() {
		return nil, newParseErrorsError(root, lang, source, "")
	}

	// Build a type environment for scope-aware rules.
	var env *TypeEnv
	if collected, collectErr := collectTypes(source); collectErr == nil {
		env = collected
	}

	ctx := &LintContext{
		Lang:    lang,
		Src:     source,
		TypeEnv: env,
		Root:    root,
	}

	var diags []LintDiagnostic

	// Walk the CST, running all NodeLintRules on each node.
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		for _, rule := range nodeRules {
			diags = append(diags, rule.Check(n, ctx)...)
		}
		for i := 0; i < int(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(root)

	// Run all ScopeLintRules on the root scope.
	scope := buildLintScope(root, lang, source)
	for _, rule := range scopeRules {
		diags = append(diags, rule.CheckScope(scope, root, ctx)...)
	}

	sort.Slice(diags, func(i, j int) bool {
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		return diags[i].Col < diags[j].Col
	})

	return diags, nil
}

// buildLintScope walks the CST and collects let/let mut bindings into a Scope.
func buildLintScope(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) *Scope {
	scope := newScope(nil)

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		forEachLetDeclBinding(n, lang, src, func(_ *gotreesitter.Node, name string, isMut bool) {
			if name != "_" {
				scope.setWithMut(name, nil, isMut)
			}
		})
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return scope
}

// ---------- empty-match rule ----------

type emptyMatchRule struct{}

func (r *emptyMatchRule) Name() string           { return "empty-match" }
func (r *emptyMatchRule) Description() string    { return "match expression with zero arms" }
func (r *emptyMatchRule) Severity() LintSeverity { return LintWarning }

func (r *emptyMatchRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "match_expression" {
		return nil
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		if n.NamedChild(i).Type(ctx.Lang) == "match_arm" {
			return nil
		}
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "match expression has zero arms",
		Severity: r.Severity(),
	}}
}

// ---------- unused-let rule ----------

type unusedLetRule struct{}

func (r *unusedLetRule) Name() string           { return "unused-let" }
func (r *unusedLetRule) Description() string    { return "let binding never read" }
func (r *unusedLetRule) Severity() LintSeverity { return LintWarning }

func (r *unusedLetRule) CheckScope(scope *Scope, root *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	bindings := analyzeScopedLetBindings(root, ctx.Lang, ctx.Src)
	var diags []LintDiagnostic
	for _, b := range bindings {
		if b.reads == 0 {
			diags = append(diags, LintDiagnostic{
				Rule:     r.Name(),
				Line:     b.line,
				Col:      b.col,
				Message:  "let binding '" + b.name + "' is never read",
				Severity: r.Severity(),
			})
		}
	}
	return diags
}

// ---------- unused-mut rule ----------

type unusedMutRule struct{}

func (r *unusedMutRule) Name() string           { return "unused-mut" }
func (r *unusedMutRule) Description() string    { return "let mut binding never reassigned" }
func (r *unusedMutRule) Severity() LintSeverity { return LintWarning }

func (r *unusedMutRule) CheckScope(scope *Scope, root *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	bindings := analyzeScopedLetBindings(root, ctx.Lang, ctx.Src)
	var diags []LintDiagnostic
	for _, b := range bindings {
		if !b.isMut {
			continue
		}
		if b.group != nil {
			if b.group.reported {
				continue
			}
			anyWritten := false
			for _, m := range b.group.members {
				if m.writes > 0 {
					anyWritten = true
					break
				}
			}
			if anyWritten {
				continue
			}
			b.group.reported = true
		} else if b.writes > 0 {
			continue
		}
		var fix *LintFix
		if b.mutEnd > b.mutStart && b.mutEnd <= uint32(len(ctx.Src)) {
			end := b.mutEnd
			for int(end) < len(ctx.Src) && (ctx.Src[end] == ' ' || ctx.Src[end] == '\t') {
				end++
			}
			fix = &LintFix{
				Title:       "Remove unused mut",
				StartByte:   b.mutStart,
				EndByte:     end,
				Replacement: "",
			}
		}
		diags = append(diags, LintDiagnostic{
			Rule:     r.Name(),
			Line:     b.line,
			Col:      b.col,
			Message:  "let mut binding '" + b.name + "' is never reassigned; consider using 'let' instead",
			Severity: r.Severity(),
			Fix:      fix,
		})
	}
	return diags
}

// ---------- helpers ----------

type letBinding struct {
	name string
	line int
	col  int
}

type letMutGroup struct {
	mutStart uint32
	mutEnd   uint32
	members  []*scopedLetBinding
	reported bool
}

type scopedLetBinding struct {
	name     string
	line     int
	col      int
	isMut    bool
	mutStart uint32
	mutEnd   uint32
	reads    int
	writes   int
	group    *letMutGroup
}

type lintScopeFrame struct {
	byName map[string]*scopedLetBinding
}

func isLintScopeNode(nodeType string) bool {
	switch nodeType {
	case "block", "function_declaration", "fn_declaration", "method_declaration", "func_literal", "lambda_expression",
		"for_statement", "for_in_statement", "for_in_index_statement",
		"if_let_statement", "match_arm", "select_arm",
		"list_comprehension", "parallel_comprehension", "map_comprehension":
		return true
	}
	return false
}

func isLetDeclNode(nodeType string) bool {
	switch nodeType {
	case "let_declaration", "let_multi_declaration", "let_struct_declaration", "let_slice_declaration", "guard_let_statement":
		return true
	}
	return false
}

// analyzeScopedLetBindings performs lexical-scope resolution for let/let mut
// bindings so shadowed or sibling-block bindings do not mask each other.
func analyzeScopedLetBindings(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []*scopedLetBinding {
	if root == nil || lang == nil {
		return nil
	}
	text := func(n *gotreesitter.Node) string {
		return string(src[n.StartByte():n.EndByte()])
	}

	writeLHS := make(map[*gotreesitter.Node]bool)
	var markWrites func(n *gotreesitter.Node)
	markWrites = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		markNonReadKeys(n, lang, src, writeLHS)
		for i := 0; i < int(n.NamedChildCount()); i++ {
			markWrites(n.NamedChild(i))
		}
	}
	markWrites(root)

	var all []*scopedLetBinding
	stack := []*lintScopeFrame{{byName: make(map[string]*scopedLetBinding)}}

	lookup := func(name string) *scopedLetBinding {
		for i := len(stack) - 1; i >= 0; i-- {
			if b, ok := stack[i].byName[name]; ok {
				return b
			}
		}
		return nil
	}

	shadow := func(name string) {
		if name != "" && name != "_" {
			stack[len(stack)-1].byName[name] = nil
		}
	}

	shadowParams := func(fnNode *gotreesitter.Node) {
		for _, field := range []string{"receiver", "parameters"} {
			list := fnNode.ChildByFieldName(field, lang)
			if list == nil {
				continue
			}
			for i := 0; i < int(list.NamedChildCount()); i++ {
				p := list.NamedChild(i)
				if p == nil {
					continue
				}
				switch p.Type(lang) {
				case "parameter_declaration":
					for j := 0; j < p.ChildCount(); j++ {
						if p.FieldNameForChild(j, lang) == "name" {
							if nameNode := p.Child(j); nameNode != nil {
								shadow(text(nameNode))
							}
						}
					}
				case "fn_parameter":
					for j := 0; j < int(p.NamedChildCount()); j++ {
						inner := p.NamedChild(j)
						if inner == nil {
							continue
						}
						switch inner.Type(lang) {
						case "fn_typed_param", "fn_go_param":
							if nameNode := inner.ChildByFieldName("name", lang); nameNode != nil {
								shadow(text(nameNode))
							}
							for k := 0; k < inner.ChildCount(); k++ {
								if inner.FieldNameForChild(k, lang) == "name" {
									if nc := inner.Child(k); nc != nil {
										shadow(text(nc))
									}
								}
							}
						case "fn_mut_self_param":
							shadow("self")
						case "identifier":
							shadow(text(inner))
						}
					}
				case "lambda_typed_param":
					if nameNode := p.ChildByFieldName("name", lang); nameNode != nil {
						shadow(text(nameNode))
					}
				case "identifier":
					shadow(text(p))
				}
			}
		}
		if fnNode.Type(lang) == "lambda_expression" {
			if paramsNode := fnNode.ChildByFieldName("params", lang); paramsNode != nil {
				for i := 0; i < int(paramsNode.NamedChildCount()); i++ {
					c := paramsNode.NamedChild(i)
					if c == nil {
						continue
					}
					if c.Type(lang) == "lambda_typed_param" {
						if nameNode := c.ChildByFieldName("name", lang); nameNode != nil {
							shadow(text(nameNode))
						}
					} else if c.Type(lang) == "identifier" {
						shadow(text(c))
					}
				}
			} else {
				for i := 0; i < int(fnNode.ChildCount()); i++ {
					if fnNode.FieldNameForChild(i, lang) == "param" {
						if c := fnNode.Child(i); c != nil {
							if c.Type(lang) == "lambda_typed_param" {
								if nameNode := c.ChildByFieldName("name", lang); nameNode != nil {
									shadow(text(nameNode))
								}
							} else if c.Type(lang) == "identifier" {
								shadow(text(c))
							}
						}
					}
				}
			}
		}
		if fnNode.Type(lang) == "fn_declaration" {
			if p := fnNode.Parent(); p != nil && p.Type(lang) == "block" {
				if gp := p.Parent(); gp != nil && gp.Type(lang) == "impl_block" {
					shadow("self")
				}
			}
		}
	}

	register := func(n *gotreesitter.Node) {
		var mutStart, mutEnd uint32
		if mutNode := n.ChildByFieldName("mutable", lang); mutNode != nil {
			mutStart = mutNode.StartByte()
			mutEnd = mutNode.EndByte()
		}
		var group *letMutGroup
		nt := n.Type(lang)
		if nt == "let_multi_declaration" || nt == "let_struct_declaration" || nt == "let_slice_declaration" {
			group = &letMutGroup{mutStart: mutStart, mutEnd: mutEnd}
		}
		forEachLetDeclBinding(n, lang, src, func(nameNode *gotreesitter.Node, name string, isMut bool) {
			if name == "_" {
				return
			}
			pt := nameNode.StartPoint()
			b := &scopedLetBinding{
				name:     name,
				line:     int(pt.Row) + 1,
				col:      int(pt.Column) + 1,
				isMut:    isMut,
				mutStart: mutStart,
				mutEnd:   mutEnd,
			}
			if isMut && group != nil {
				b.group = group
				group.members = append(group.members, b)
			}
			all = append(all, b)
			stack[len(stack)-1].byName[name] = b
		})
	}

	var markWriteExpr func(n *gotreesitter.Node)
	markWriteExpr = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "expression_list" {
			for i := 0; i < int(n.NamedChildCount()); i++ {
				markWriteExpr(n.NamedChild(i))
			}
			return
		}
		if id := writeRootIdent(n, lang); id != nil {
			if b := lookup(text(id)); b != nil {
				b.writes++
			}
		}
	}

	var shadowPatternBindings func(p *gotreesitter.Node)
	shadowPatternBindings = func(p *gotreesitter.Node) {
		if p == nil {
			return
		}
		switch p.Type(lang) {
		case "identifier":
			shadow(text(p))
		case "if_let_variant":
			for i := 0; i < p.ChildCount(); i++ {
				if p.FieldNameForChild(i, lang) == "binding" {
					if c := p.Child(i); c != nil {
						shadow(text(c))
					}
				}
			}
		case "call_expression":
			if args := p.ChildByFieldName("arguments", lang); args != nil {
				for i := 0; i < int(args.NamedChildCount()); i++ {
					arg := args.NamedChild(i)
					if arg != nil && arg.Type(lang) == "identifier" {
						shadow(text(arg))
					}
				}
			}
		case "or_pattern":
			for i := 0; i < int(p.NamedChildCount()); i++ {
				shadowPatternBindings(p.NamedChild(i))
			}
		}
	}

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		nodeType := n.Type(lang)

		if isLetDeclNode(nodeType) {
			// Evaluate initializer (and guard else body) before bringing new names into scope.
			for i := 0; i < int(n.NamedChildCount()); i++ {
				child := n.NamedChild(i)
				if child == nil {
					continue
				}
				field := ""
				for ci := 0; ci < n.ChildCount(); ci++ {
					if n.Child(ci) == child {
						field = n.FieldNameForChild(ci, lang)
						break
					}
				}
				if nodeType == "guard_let_statement" && (field == "value" || field == "body") {
					walk(child)
				} else if nodeType != "guard_let_statement" && field == "value" {
					walk(child)
				}
			}
			register(n)
			if nodeType == "guard_let_statement" {
				if whereNode := n.ChildByFieldName("where", lang); whereNode != nil {
					walk(whereNode)
				}
			}
			return
		}

		pushed := false
		if isLintScopeNode(nodeType) {
			// Walk expressions evaluated in the OUTER scope before pushing/shadowing.
			switch nodeType {
			case "for_in_statement", "for_in_index_statement":
				if iterable := n.ChildByFieldName("iterable", lang); iterable != nil {
					walk(iterable)
				}
				stack = append(stack, &lintScopeFrame{byName: make(map[string]*scopedLetBinding)})
				if idx := n.ChildByFieldName("index", lang); idx != nil {
					shadow(text(idx))
				}
				if v := n.ChildByFieldName("var", lang); v != nil {
					shadow(text(v))
				}
				for i := 0; i < int(n.NamedChildCount()); i++ {
					child := n.NamedChild(i)
					if child != nil && child != n.ChildByFieldName("iterable", lang) && child != n.ChildByFieldName("index", lang) && child != n.ChildByFieldName("var", lang) {
						walk(child)
					}
				}
				stack = stack[:len(stack)-1]
				return
			case "list_comprehension", "parallel_comprehension", "map_comprehension":
				if iterable := n.ChildByFieldName("iterable", lang); iterable != nil {
					walk(iterable)
				}
				if workers := n.ChildByFieldName("workers", lang); workers != nil {
					walk(workers)
				}
				stack = append(stack, &lintScopeFrame{byName: make(map[string]*scopedLetBinding)})
				if idx := n.ChildByFieldName("index", lang); idx != nil {
					shadow(text(idx))
				}
				if v := n.ChildByFieldName("var", lang); v != nil {
					shadow(text(v))
				}
				if k := n.ChildByFieldName("key", lang); k != nil {
					shadow(text(k))
				}
				if val := n.ChildByFieldName("val", lang); val != nil {
					shadow(text(val))
				}
				for _, field := range []string{"expr", "expression", "key_expr", "val_expr", "filter"} {
					if c := n.ChildByFieldName(field, lang); c != nil {
						walk(c)
					}
				}
				stack = stack[:len(stack)-1]
				return
			case "if_let_statement":
				if val := n.ChildByFieldName("value", lang); val != nil {
					walk(val)
				}
				var blocks []*gotreesitter.Node
				for i := 0; i < int(n.NamedChildCount()); i++ {
					c := n.NamedChild(i)
					if c != nil && c.Type(lang) == "block" {
						blocks = append(blocks, c)
					}
				}
				if len(blocks) > 0 {
					stack = append(stack, &lintScopeFrame{byName: make(map[string]*scopedLetBinding)})
					shadowPatternBindings(n.ChildByFieldName("pattern", lang))
					walk(blocks[0])
					stack = stack[:len(stack)-1]
				}
				if len(blocks) > 1 {
					walk(blocks[1])
				}
				return
			case "select_arm":
				if chanNode := n.ChildByFieldName("chan", lang); chanNode != nil {
					walk(chanNode)
				}
				if durNode := n.ChildByFieldName("duration", lang); durNode != nil {
					walk(durNode)
				}
				stack = append(stack, &lintScopeFrame{byName: make(map[string]*scopedLetBinding)})
				if v := n.ChildByFieldName("var", lang); v != nil {
					shadow(text(v))
				}
				if body := n.ChildByFieldName("body", lang); body != nil {
					walk(body)
				}
				stack = stack[:len(stack)-1]
				return
			case "match_arm":
				stack = append(stack, &lintScopeFrame{byName: make(map[string]*scopedLetBinding)})
				shadowPatternBindings(n.ChildByFieldName("pattern", lang))
				if guard := n.ChildByFieldName("guard", lang); guard != nil {
					walk(guard)
				}
				if body := n.ChildByFieldName("body", lang); body != nil {
					walk(body)
				}
				stack = stack[:len(stack)-1]
				return
			}
			stack = append(stack, &lintScopeFrame{byName: make(map[string]*scopedLetBinding)})
			pushed = true
			if nodeType == "function_declaration" || nodeType == "fn_declaration" || nodeType == "method_declaration" || nodeType == "func_literal" || nodeType == "lambda_expression" {
				shadowParams(n)
			}
		}

		switch nodeType {
		case "identifier":
			if !writeLHS[n] {
				if b := lookup(text(n)); b != nil {
					b.reads++
				}
			}
		case "fstring", "shell_command":
			tmp := make(map[string]int)
			countFStringReads(text(n), tmp)
			for name, cnt := range tmp {
				if b := lookup(name); b != nil {
					b.reads += cnt
				}
			}
		case "sql_query", "gsx_template":
			tmp := make(map[string]int)
			countEmbeddedTemplateReads(nodeType, text(n), tmp)
			for name, cnt := range tmp {
				if b := lookup(name); b != nil {
					b.reads += cnt
				}
			}
		case "assignment_statement":
			if left := n.ChildByFieldName("left", lang); left != nil {
				markWriteExpr(left)
			}
		case "short_var_declaration":
			if right := n.ChildByFieldName("right", lang); right != nil {
				walk(right)
			}
			if left := n.ChildByFieldName("left", lang); left != nil {
				for i := 0; i < int(left.NamedChildCount()); i++ {
					if c := left.NamedChild(i); c != nil && c.Type(lang) == "identifier" {
						shadow(text(c))
					}
				}
				if left.Type(lang) == "identifier" {
					shadow(text(left))
				}
			}
			if pushed {
				stack = stack[:len(stack)-1]
			}
			return
		case "inc_statement", "dec_statement":
			if name := writeRootName(n.NamedChild(0), lang, text); name != "" {
				if b := lookup(name); b != nil {
					b.writes++
				}
			}
		case "unary_expression":
			if op := n.ChildByFieldName("operator", lang); op != nil && text(op) == "&" {
				if name := writeRootName(n.ChildByFieldName("operand", lang), lang, text); name != "" {
					if b := lookup(name); b != nil {
						b.writes++
					}
				}
			}
		case "range_clause":
			if right := n.ChildByFieldName("right", lang); right != nil {
				walk(right)
			}
			if left := n.ChildByFieldName("left", lang); left != nil {
				if rangeClauseDeclares(n, lang) {
					for i := 0; i < int(left.NamedChildCount()); i++ {
						if c := left.NamedChild(i); c != nil && c.Type(lang) == "identifier" {
							shadow(text(c))
						}
					}
					if left.Type(lang) == "identifier" {
						shadow(text(left))
					}
				} else {
					markWriteExpr(left)
				}
			}
			if pushed {
				stack = stack[:len(stack)-1]
			}
			return
		}

		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
		if pushed {
			stack = stack[:len(stack)-1]
		}
	}
	walk(root)
	return all
}

func markNonReadKeys(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, writeLHS map[*gotreesitter.Node]bool) {
	if n == nil {
		return
	}
	nodeType := n.Type(lang)
	forEachLetDeclBinding(n, lang, src, func(nameNode *gotreesitter.Node, _ string, _ bool) {
		writeLHS[nameNode] = true
	})
	switch nodeType {
	case "let_struct_declaration":
		for i := 0; i < int(n.NamedChildCount()); i++ {
			c := n.NamedChild(i)
			if c != nil && c.Type(lang) == "let_struct_field" {
				if fn := c.ChildByFieldName("field", lang); fn != nil {
					writeLHS[fn] = true
				}
			}
		}
	case "named_argument", "struct_field_decl", "flag_field", "fn_typed_param", "lambda_typed_param":
		if nameNode := n.ChildByFieldName("name", lang); nameNode != nil {
			writeLHS[nameNode] = true
		}
	case "log_attr":
		if keyNode := n.ChildByFieldName("key", lang); keyNode != nil {
			writeLHS[keyNode] = true
		}
	case "assignment_statement", "short_var_declaration":
		if left := n.ChildByFieldName("left", lang); left != nil {
			markLHSIdents(left, lang, writeLHS)
		}
	}
}

// forEachLetDeclBinding visits each bound identifier in let / let-multi / let-struct / let-slice declarations.
func forEachLetDeclBinding(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, visit func(nameNode *gotreesitter.Node, name string, isMut bool)) {
	if n == nil || lang == nil {
		return
	}
	text := func(nd *gotreesitter.Node) string {
		return string(src[nd.StartByte():nd.EndByte()])
	}
	isMut := n.ChildByFieldName("mutable", lang) != nil
	switch n.Type(lang) {
	case "let_declaration":
		if nameNode := n.ChildByFieldName("name", lang); nameNode != nil {
			visit(nameNode, text(nameNode), isMut)
		}
	case "let_multi_declaration":
		for i := 0; i < int(n.NamedChildCount()); i++ {
			child := n.NamedChild(i)
			if child == nil {
				continue
			}
			switch child.Type(lang) {
			case "identifier":
				visit(child, text(child), isMut)
			case "let_typed_binding":
				if nameNode := child.ChildByFieldName("name", lang); nameNode != nil {
					visit(nameNode, text(nameNode), isMut)
				}
			}
		}
	case "let_struct_declaration":
		for i := 0; i < int(n.NamedChildCount()); i++ {
			child := n.NamedChild(i)
			if child != nil && child.Type(lang) == "let_struct_field" {
				target := child.ChildByFieldName("alias", lang)
				if target == nil {
					target = child.ChildByFieldName("field", lang)
				}
				if target != nil {
					visit(target, text(target), isMut)
				}
			}
		}
	case "guard_let_statement":
		pattern := n.ChildByFieldName("pattern", lang)
		if pattern == nil {
			return
		}
		switch pattern.Type(lang) {
		case "identifier":
			visit(pattern, text(pattern), isMut)
		case "if_let_variant":
			for i := 0; i < int(pattern.ChildCount()); i++ {
				if pattern.FieldNameForChild(i, lang) == "binding" {
					if c := pattern.Child(i); c != nil {
						visit(c, text(c), isMut)
					}
				}
			}
		}
	case "let_slice_declaration":
		valNode := n.ChildByFieldName("value", lang)
		for i := 0; i < int(n.NamedChildCount()); i++ {
			child := n.NamedChild(i)
			if child == nil || child == valNode {
				continue
			}
			switch child.Type(lang) {
			case "identifier":
				visit(child, text(child), isMut)
			case "let_slice_rest":
				if nameNode := child.ChildByFieldName("name", lang); nameNode != nil {
					visit(nameNode, text(nameNode), isMut)
				}
			}
		}
	}
}

// collectLetBindings finds all let/let mut binding names and positions.
func collectLetBindings(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, out *[]letBinding) {
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		forEachLetDeclBinding(n, lang, src, func(nameNode *gotreesitter.Node, name string, _ bool) {
			if name == "_" {
				return
			}
			pt := nameNode.StartPoint()
			*out = append(*out, letBinding{
				name: name,
				line: int(pt.Row) + 1,
				col:  int(pt.Column) + 1,
			})
		})
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
}

// collectMutBindings finds only let mut binding names and positions.
func collectMutBindings(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, out *[]letBinding) {
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		forEachLetDeclBinding(n, lang, src, func(nameNode *gotreesitter.Node, name string, isMut bool) {
			if !isMut || name == "_" {
				return
			}
			pt := nameNode.StartPoint()
			*out = append(*out, letBinding{
				name: name,
				line: int(pt.Row) + 1,
				col:  int(pt.Column) + 1,
			})
		})
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
}

// countIdentifierReads walks the CST and counts how many times each identifier
// appears in a read position (i.e., NOT on the LHS of an assignment and NOT
// as the name in a let declaration).
func countIdentifierReads(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) map[string]int {
	reads := make(map[string]int)
	text := func(n *gotreesitter.Node) string {
		return string(src[n.StartByte():n.EndByte()])
	}

	// Collect all identifiers that appear on the LHS of assignments or as
	// let binding names -- these are NOT reads. We use the node pointer as key.
	writeLHS := make(map[*gotreesitter.Node]bool)
	var markWrites func(n *gotreesitter.Node)
	markWrites = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		markNonReadKeys(n, lang, src, writeLHS)
		for i := 0; i < int(n.NamedChildCount()); i++ {
			markWrites(n.NamedChild(i))
		}
	}
	markWrites(root)

	// Now count reads: any identifier NOT in writeLHS.
	var countReads func(n *gotreesitter.Node)
	countReads = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "identifier" && !writeLHS[n] {
			reads[text(n)]++
		}
		// f-strings, command templates, and embedded sql/gsx templates:
		// identifiers inside {expr} are reads but not separate CST nodes.
		switch n.Type(lang) {
		case "fstring", "shell_command":
			countFStringReads(text(n), reads)
		case "sql_query", "gsx_template":
			countEmbeddedTemplateReads(n.Type(lang), text(n), reads)
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			countReads(n.NamedChild(i))
		}
	}
	countReads(root)

	return reads
}

// countFStringReads extracts identifiers from f-string interpolation expressions
// and counts them as reads. Supports both f"..." and f`...`, {{ / }} escapes,
// and format specifiers like {x:.2f}.
func countFStringReads(raw string, reads map[string]int) {
	if len(raw) < 3 || (raw[0] != 'f' && raw[0] != '$') || (raw[1] != '"' && raw[1] != '`') {
		return
	}
	rawMode := raw[1] == '`'
	inner := raw[2 : len(raw)-1]
	for i := 0; i < len(inner); {
		if !rawMode && inner[i] == '\\' && i+1 < len(inner) {
			i += 2
			continue
		}
		if inner[i] == '{' {
			if i+1 < len(inner) && inner[i+1] == '{' {
				i += 2
				continue
			}
			end := scanInterpolationEnd(inner, i+1)
			if end < 0 {
				break
			}
			exprPart, _ := splitFStringFormatSpec(inner[i+1 : end])
			extractIdentReads(exprPart, reads)
			i = end + 1
			continue
		}
		i++
	}
}

func countEmbeddedTemplateReads(kind, raw string, reads map[string]int) {
	var inner string
	rawMode := true
	switch kind {
	case "sql_query":
		if strings.HasPrefix(raw, "sql`") && strings.HasSuffix(raw, "`") && len(raw) >= 5 {
			inner = raw[4 : len(raw)-1]
		} else if strings.HasPrefix(raw, `sql"`) && strings.HasSuffix(raw, `"`) && len(raw) >= 5 {
			inner = raw[4 : len(raw)-1]
			rawMode = false
		} else {
			return
		}
	case "gsx_template":
		if strings.HasPrefix(raw, "gsx`") && strings.HasSuffix(raw, "`") && len(raw) >= 5 {
			inner = raw[4 : len(raw)-1]
		} else {
			return
		}
	default:
		return
	}
	for i := 0; i < len(inner); {
		if !rawMode && inner[i] == '\\' && i+1 < len(inner) {
			i += 2
			continue
		}
		if inner[i] == '{' {
			if i+1 < len(inner) && inner[i+1] == '{' {
				i += 2
				continue
			}
			end := scanInterpolationEnd(inner, i+1)
			if end < 0 {
				break
			}
			exprPart := strings.TrimSpace(inner[i+1 : end])
			if kind == "gsx_template" {
				exprPart = strings.TrimPrefix(exprPart, "...")
			}
			extractIdentReads(exprPart, reads)
			i = end + 1
			continue
		}
		i++
	}
}

// extractIdentReads scans an expression string for identifier-like tokens and
// increments their read count. Handles dotted access (a.b.c counts "a"),
// function calls (foo() counts "foo"), and index expressions.
func extractIdentReads(expr string, reads map[string]int) {
	var ident []byte
	for i := 0; i <= len(expr); i++ {
		var ch byte
		if i < len(expr) {
			ch = expr[i]
		}
		isIdentChar := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || (ch >= '0' && ch <= '9' && len(ident) > 0)
		if isIdentChar {
			ident = append(ident, ch)
		} else {
			if len(ident) > 0 {
				name := string(ident)
				// Skip Go keywords and builtins
				if !isGoKeyword(name) {
					reads[name]++
				}
				ident = ident[:0]
			}
		}
	}
}

func isGoKeyword(s string) bool {
	switch s {
	case "break", "case", "chan", "const", "continue", "default", "defer",
		"else", "fallthrough", "for", "func", "go", "goto", "if", "import",
		"interface", "map", "package", "range", "return", "select", "struct",
		"switch", "type", "var", "true", "false", "nil", "len", "cap",
		"append", "make", "new", "string", "int", "bool", "error", "fmt":
		return true
	}
	return false
}

// countIdentifierWrites walks the CST and counts how many times each identifier
// appears on the LHS of an assignment (excluding the initial let declaration).
func countIdentifierWrites(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) map[string]int {
	writes := make(map[string]int)
	text := func(n *gotreesitter.Node) string {
		return string(src[n.StartByte():n.EndByte()])
	}

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		nodeType := n.Type(lang)
		switch nodeType {
		case "assignment_statement":
			left := n.ChildByFieldName("left", lang)
			if left != nil {
				collectLHSNames(left, lang, src, writes, text)
			}
		case "inc_statement", "dec_statement":
			// n++ and n-- change n.
			if name := writeRootName(n.NamedChild(0), lang, text); name != "" {
				writes[name]++
			}
		case "unary_expression":
			// &n gives out a pointer that the receiver can write through,
			// as in json.Unmarshal(data, &n).
			if op := n.ChildByFieldName("operator", lang); op != nil && text(op) == "&" {
				if name := writeRootName(n.ChildByFieldName("operand", lang), lang, text); name != "" {
					writes[name]++
				}
			}
		case "range_clause":
			// `for n = range xs` assigns n on each pass. `:=` declares new
			// names and is not a write to an outer binding.
			if left := n.ChildByFieldName("left", lang); left != nil && !rangeClauseDeclares(n, lang) {
				collectLHSNames(left, lang, src, writes, text)
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return writes
}

// writeRootName returns the variable that a write to n changes: n itself for
// a name, and the base name for a field, an element or a parenthesized form
// of one (v.f, v[i], (v)). It returns "" for anything else.
func writeRootName(n *gotreesitter.Node, lang *gotreesitter.Language, text func(*gotreesitter.Node) string) string {
	for n != nil {
		switch n.Type(lang) {
		case "identifier":
			return text(n)
		case "selector_expression", "index_expression":
			n = n.ChildByFieldName("operand", lang)
		case "parenthesized_expression":
			n = n.NamedChild(0)
		default:
			return ""
		}
	}
	return ""
}

// rangeClauseDeclares reports whether a range clause uses `:=`.
func rangeClauseDeclares(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	for i := 0; i < n.ChildCount(); i++ {
		if child := n.Child(i); child != nil && child.Type(lang) == ":=" {
			return true
		}
	}
	return false
}

// writeRootIdent returns the root identifier node for a write target (v, v.f, v[i], (v)).
func writeRootIdent(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	for n != nil {
		switch n.Type(lang) {
		case "identifier":
			return n
		case "selector_expression", "index_expression":
			n = n.ChildByFieldName("operand", lang)
		case "parenthesized_expression":
			n = n.NamedChild(0)
		default:
			return nil
		}
	}
	return nil
}

// markLHSIdents marks root target identifier nodes within an expression list as writes.
func markLHSIdents(n *gotreesitter.Node, lang *gotreesitter.Language, ids map[*gotreesitter.Node]bool) {
	if n == nil {
		return
	}
	if n.Type(lang) == "expression_list" {
		for i := 0; i < int(n.NamedChildCount()); i++ {
			markLHSIdents(n.NamedChild(i), lang, ids)
		}
		return
	}
	if id := writeRootIdent(n, lang); id != nil {
		ids[id] = true
	}
}

// collectLHSNames adds identifiers from a LHS expression list to the writes map.
func collectLHSNames(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, writes map[string]int, text func(*gotreesitter.Node) string) {
	if n == nil {
		return
	}
	if n.Type(lang) == "identifier" {
		writes[text(n)]++
		return
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		collectLHSNames(n.NamedChild(i), lang, src, writes, text)
	}
}

// ---------- unreachable-match-arm rule ----------

type unreachableMatchArmRule struct{}

func (r *unreachableMatchArmRule) Name() string { return "unreachable-match-arm" }
func (r *unreachableMatchArmRule) Description() string {
	return "arm after wildcard/default pattern is unreachable"
}
func (r *unreachableMatchArmRule) Severity() LintSeverity { return LintWarning }

func (r *unreachableMatchArmRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "match_expression" {
		return nil
	}

	text := func(nd *gotreesitter.Node) string {
		return string(ctx.Src[nd.StartByte():nd.EndByte()])
	}

	var diags []LintDiagnostic
	wildcardSeen := false
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if child.Type(ctx.Lang) != "match_arm" {
			continue
		}
		if wildcardSeen {
			pt := child.StartPoint()
			diags = append(diags, LintDiagnostic{
				Rule:     r.Name(),
				Line:     int(pt.Row) + 1,
				Col:      int(pt.Column) + 1,
				Message:  "unreachable match arm after wildcard pattern",
				Severity: r.Severity(),
			})
			continue
		}
		pattern := child.ChildByFieldName("pattern", ctx.Lang)
		guard := child.ChildByFieldName("guard", ctx.Lang)
		if pattern != nil && guard == nil {
			ptext := text(pattern)
			if ptext == "_" {
				wildcardSeen = true
			}
		}
	}
	return diags
}

// ---------- missing-else-if-expr rule ----------

type missingElseIfExprRule struct{}

func (r *missingElseIfExprRule) Name() string           { return "missing-else-if-expr" }
func (r *missingElseIfExprRule) Description() string    { return "if-expression without else" }
func (r *missingElseIfExprRule) Severity() LintSeverity { return LintError }

func (r *missingElseIfExprRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "if_statement" {
		return nil
	}
	// Only applies to if in expression position
	if !lintIsExpressionPosition(n, ctx.Lang) {
		return nil
	}
	// Walk the chain: every terminal if must have an else
	if diag := r.checkChain(n, ctx); diag != nil {
		return []LintDiagnostic{*diag}
	}
	return nil
}

func (r *missingElseIfExprRule) checkChain(n *gotreesitter.Node, ctx *LintContext) *LintDiagnostic {
	alt := n.ChildByFieldName("alternative", ctx.Lang)
	if alt == nil {
		pt := n.StartPoint()
		return &LintDiagnostic{
			Rule:     r.Name(),
			Line:     int(pt.Row) + 1,
			Col:      int(pt.Column) + 1,
			Message:  "if-expression requires an else branch",
			Severity: r.Severity(),
		}
	}
	if alt.Type(ctx.Lang) == "if_statement" {
		return r.checkChain(alt, ctx)
	}
	return nil
}

// lintIsExpressionPosition checks whether an if_statement is in expression position
// (e.g. as the value of a let declaration, short_var_declaration, return statement, etc.)
func lintIsExpressionPosition(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	parent := n.Parent()
	if parent == nil {
		return false
	}
	parentType := parent.Type(lang)
	switch parentType {
	case "let_declaration", "let_multi_declaration", "let_struct_declaration", "let_slice_declaration":
		return parent.ChildByFieldName("value", lang) == n
	case "short_var_declaration", "return_statement", "call_expression",
		"argument_list", "named_argument", "list_literal", "map_literal_entry",
		"match_arm", "ternary_expression", "null_coalesce":
		return true
	case "error_or_expression":
		return parent.ChildByFieldName("fallback", lang) == n
	case "error_or_handler", "lambda_expression", "fn_declaration":
		return parent.ChildByFieldName("body", lang) == n
	case "flag_field":
		return parent.ChildByFieldName("default", lang) == n
	case "expression_list":
		gp := parent.Parent()
		if gp != nil {
			switch gp.Type(lang) {
			case "short_var_declaration", "assignment_statement", "return_statement":
				return true
			}
		}
	}
	return false
}

// ---------- redundant-try rule ----------

type redundantTryRule struct{}

func (r *redundantTryRule) Name() string { return "redundant-try" }
func (r *redundantTryRule) Description() string {
	return "try or ? on a function that doesn't return error"
}
func (r *redundantTryRule) Severity() LintSeverity { return LintWarning }

func (r *redundantTryRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if ctx.TypeEnv == nil {
		return nil
	}
	nodeType := n.Type(ctx.Lang)
	if nodeType != "error_propagation" && nodeType != "postfix_try" {
		return nil
	}
	// The operand is the first named child (the call expression)
	if n.NamedChildCount() == 0 {
		return nil
	}
	operand := n.NamedChild(0)
	if operand == nil || operand.Type(ctx.Lang) == "shell_command" {
		return nil
	}
	// Try to resolve the operand's type
	var typ Type
	var err error
	if ctx.Root != nil {
		typ, err = ctx.TypeEnv.ResolveAt(ctx.Root, operand, ctx.Lang, ctx.Src)
	} else {
		typ, err = ctx.TypeEnv.Resolve(operand, ctx.Lang, ctx.Src)
	}
	if err != nil || typ == nil {
		return nil
	}
	// Resolve(call_expression) returns its result type, not its function
	// signature. The try lowering requires a value and a trailing error.
	if isErrorType(typ) || isFWCmdType(typ) {
		return nil
	}
	if _, isRes := isResultType(typ); isRes {
		return nil
	}
	if tuple, ok := typ.(*TupleType); ok && len(tuple.Elems) >= 2 {
		if tuple.Elems[len(tuple.Elems)-1].String() == "error" {
			return nil
		}
	}
	var fix *LintFix
	if nodeType == "postfix_try" {
		for i := n.ChildCount() - 1; i >= 0; i-- {
			c := n.Child(i)
			if c != nil && !c.IsNamed() && c.Type(ctx.Lang) == "?" {
				fix = &LintFix{
					Title:       "Remove redundant '?'",
					StartByte:   c.StartByte(),
					EndByte:     c.EndByte(),
					Replacement: "",
				}
				break
			}
		}
	} else if nodeType == "error_propagation" {
		for i := 0; i < n.ChildCount(); i++ {
			c := n.Child(i)
			if c != nil && !c.IsNamed() && c.Type(ctx.Lang) == "try" {
				end := c.EndByte()
				for int(end) < len(ctx.Src) && (ctx.Src[end] == ' ' || ctx.Src[end] == '\t') {
					end++
				}
				fix = &LintFix{
					Title:       "Remove redundant 'try'",
					StartByte:   c.StartByte(),
					EndByte:     end,
					Replacement: "",
				}
				break
			}
		}
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "try/? requires a value and a trailing error result",
		Severity: r.Severity(),
		Fix:      fix,
	}}
}

// ---------- shadowed-let rule ----------

type shadowedLetRule struct{}

func (r *shadowedLetRule) Name() string { return "shadowed-let" }
func (r *shadowedLetRule) Description() string {
	return "let binding shadows same name in parent scope"
}
func (r *shadowedLetRule) Severity() LintSeverity { return LintWarning }

func (r *shadowedLetRule) CheckScope(_ *Scope, root *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	var diags []LintDiagnostic
	type scopeFrame struct {
		names map[string]bool
	}
	stack := []scopeFrame{{names: make(map[string]bool)}}

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		nodeType := n.Type(ctx.Lang)

		// Push scope on block or function entry
		isBlock := nodeType == "block" || nodeType == "function_declaration" || nodeType == "fn_declaration" || nodeType == "method_declaration" || nodeType == "func_literal" || nodeType == "lambda_expression"
		if isBlock {
			stack = append(stack, scopeFrame{names: make(map[string]bool)})
		}

		// Check let declarations (including destructuring forms)
		forEachLetDeclBinding(n, ctx.Lang, ctx.Src, func(nameNode *gotreesitter.Node, name string, _ bool) {
			if name == "_" {
				return
			}
			if len(stack) >= 2 {
				for i := len(stack) - 2; i >= 0; i-- {
					if stack[i].names[name] {
						pt := nameNode.StartPoint()
						diags = append(diags, LintDiagnostic{
							Rule:     r.Name(),
							Line:     int(pt.Row) + 1,
							Col:      int(pt.Column) + 1,
							Message:  "let binding '" + name + "' shadows binding in outer scope",
							Severity: r.Severity(),
						})
						break
					}
				}
			}
			stack[len(stack)-1].names[name] = true
		})

		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}

		if isBlock {
			stack = stack[:len(stack)-1]
		}
	}
	walk(root)
	return diags
}

// ---------- empty-block rule ----------

type emptyBlockRule struct{}

func (r *emptyBlockRule) Name() string           { return "empty-block" }
func (r *emptyBlockRule) Description() string    { return "empty {} body (likely a mistake)" }
func (r *emptyBlockRule) Severity() LintSeverity { return LintInfo }

func (r *emptyBlockRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "block" {
		return nil
	}
	// Only flag if parent is if_statement, for_statement, for_in_statement, or match_arm
	parent := n.Parent()
	if parent == nil {
		return nil
	}
	parentType := parent.Type(ctx.Lang)
	switch parentType {
	case "if_statement", "for_statement", "for_in_statement", "for_in_index_statement", "match_arm":
		// ok
	default:
		return nil
	}
	// Check if block is truly empty (no named children)
	if n.NamedChildCount() > 0 {
		return nil
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "empty block body in " + parentType,
		Severity: r.Severity(),
	}}
}

// ---------- unnecessary-safe-nav rule ----------

type unnecessarySafeNavRule struct{}

func (r *unnecessarySafeNavRule) Name() string           { return "unnecessary-safe-nav" }
func (r *unnecessarySafeNavRule) Description() string    { return "?. on a non-pointer type" }
func (r *unnecessarySafeNavRule) Severity() LintSeverity { return LintWarning }

func (r *unnecessarySafeNavRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if ctx.TypeEnv == nil {
		return nil
	}
	if n.Type(ctx.Lang) != "safe_navigation" {
		return nil
	}
	obj := n.ChildByFieldName("object", ctx.Lang)
	if obj == nil {
		return nil
	}
	var objType Type
	var err error
	if ctx.Root != nil {
		objType, err = ctx.TypeEnv.ResolveAt(ctx.Root, obj, ctx.Lang, ctx.Src)
	} else {
		objType, err = ctx.TypeEnv.Resolve(obj, ctx.Lang, ctx.Src)
	}
	if err != nil || objType == nil {
		return nil
	}
	if isSafeNavNilableTypeInEnv(ctx.TypeEnv, objType) {
		return nil // pointer, interface, or named wrapper; safe nav is meaningful
	}
	var fix *LintFix
	for i := 0; i < n.ChildCount(); i++ {
		c := n.Child(i)
		if c != nil && !c.IsNamed() && c.Type(ctx.Lang) == "?." {
			fix = &LintFix{
				Title:       "Replace ?. with .",
				StartByte:   c.StartByte(),
				EndByte:     c.EndByte(),
				Replacement: ".",
			}
			break
		}
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "unnecessary ?. on non-pointer type " + objType.String(),
		Severity: r.Severity(),
		Fix:      fix,
	}}
}

// ---------- unreachable-after-guard rule ----------

type unreachableAfterGuardRule struct{}

func (r *unreachableAfterGuardRule) Name() string           { return "unreachable-after-guard" }
func (r *unreachableAfterGuardRule) Description() string    { return "code after guard ... else return" }
func (r *unreachableAfterGuardRule) Severity() LintSeverity { return LintWarning }

func (r *unreachableAfterGuardRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	// This rule is intentionally conservative. A guard statement's else branch
	// executes when the condition is false. If the condition can be true, code
	// after the guard IS reachable. We only flag code after a guard whose
	// condition is the literal `false`.
	if n.Type(ctx.Lang) != "guard_statement" {
		return nil
	}
	cond := n.ChildByFieldName("condition", ctx.Lang)
	if cond == nil {
		return nil
	}
	condText := string(ctx.Src[cond.StartByte():cond.EndByte()])
	if condText != "false" {
		return nil // guard might pass, code after is reachable
	}
	// Check if the else body always exits (has return/panic)
	body := n.ChildByFieldName("body", ctx.Lang)
	if body == nil {
		return nil
	}
	if !containsExitNode(body, ctx.Lang) {
		return nil
	}
	// Find statements after this guard in the parent block
	parent := n.Parent()
	if parent == nil {
		return nil
	}
	// The guard is inside a statement_list or directly in a block
	foundGuard := false
	var diags []LintDiagnostic
	for i := 0; i < int(parent.NamedChildCount()); i++ {
		child := parent.NamedChild(i)
		if child == n {
			foundGuard = true
			continue
		}
		if foundGuard {
			pt := child.StartPoint()
			diags = append(diags, LintDiagnostic{
				Rule:     r.Name(),
				Line:     int(pt.Row) + 1,
				Col:      int(pt.Column) + 1,
				Message:  "unreachable code after guard with false condition",
				Severity: r.Severity(),
			})
			break // only flag the first unreachable statement
		}
	}
	return diags
}

// containsExitNode checks whether a node subtree contains a return_statement or
// a call to panic.
func containsExitNode(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if n == nil {
		return false
	}
	nodeType := n.Type(lang)
	if nodeType == "return_statement" {
		return true
	}
	for i := 0; i < int(n.ChildCount()); i++ {
		if containsExitNode(n.Child(i), lang) {
			return true
		}
	}
	return false
}

// ---------- logging lint helpers ----------

// logStatementLevel returns the level keyword text for a log_statement node.
// The level is the first (anonymous) child token.
func logStatementLevel(n *gotreesitter.Node, ctx *LintContext) string {
	if n.ChildCount() == 0 {
		return ""
	}
	first := n.Child(0)
	if first == nil {
		return ""
	}
	return string(ctx.Src[first.StartByte():first.EndByte()])
}

// countLogAttrs counts the number of log_attr named children of n.
func countLogAttrs(n *gotreesitter.Node, lang *gotreesitter.Language) int {
	count := 0
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if n.NamedChild(i).Type(lang) == "log_attr" {
			count++
		}
	}
	return count
}

// countLogDescendants counts log_statement, log_time_block, and log_with_block
// descendants inside a subtree (not counting the root node itself).
func countLogDescendants(n *gotreesitter.Node, lang *gotreesitter.Language) int {
	count := 0
	var walk func(nd *gotreesitter.Node)
	walk = func(nd *gotreesitter.Node) {
		if nd == nil {
			return
		}
		for i := 0; i < int(nd.ChildCount()); i++ {
			child := nd.Child(i)
			if child == nil {
				continue
			}
			switch child.Type(lang) {
			case "log_statement", "log_time_block", "log_with_block":
				count++
			}
			walk(child)
		}
	}
	walk(n)
	return count
}

// ---------- bare-error rule ----------

type bareErrorRule struct{}

func (r *bareErrorRule) Name() string           { return "bare-error" }
func (r *bareErrorRule) Description() string    { return "error log with no context attributes" }
func (r *bareErrorRule) Severity() LintSeverity { return LintWarning }

func (r *bareErrorRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_statement" {
		return nil
	}
	if logStatementLevel(n, ctx) != "error" {
		return nil
	}
	if countLogAttrs(n, ctx.Lang) > 0 {
		return nil
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "error log with no context attributes",
		Severity: r.Severity(),
	}}
}

// ---------- bare-fatal rule ----------

type bareFatalRule struct{}

func (r *bareFatalRule) Name() string           { return "bare-fatal" }
func (r *bareFatalRule) Description() string    { return "fatal log with no context attributes" }
func (r *bareFatalRule) Severity() LintSeverity { return LintWarning }

func (r *bareFatalRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_statement" {
		return nil
	}
	if logStatementLevel(n, ctx) != "fatal" {
		return nil
	}
	if countLogAttrs(n, ctx.Lang) > 0 {
		return nil
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "fatal log with no context attributes",
		Severity: r.Severity(),
	}}
}

// ---------- debug-no-attrs rule ----------

type debugNoAttrsRule struct{}

func (r *debugNoAttrsRule) Name() string           { return "debug-no-attrs" }
func (r *debugNoAttrsRule) Description() string    { return "debug/trace log with no attributes" }
func (r *debugNoAttrsRule) Severity() LintSeverity { return LintInfo }

func (r *debugNoAttrsRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_statement" {
		return nil
	}
	level := logStatementLevel(n, ctx)
	if level != "debug" && level != "trace" {
		return nil
	}
	if countLogAttrs(n, ctx.Lang) > 0 {
		return nil
	}
	pt := n.StartPoint()
	return []LintDiagnostic{{
		Rule:     r.Name(),
		Line:     int(pt.Row) + 1,
		Col:      int(pt.Column) + 1,
		Message:  "debug/trace log with no attributes",
		Severity: r.Severity(),
	}}
}

// ---------- time-empty-block rule ----------

type timeEmptyBlockRule struct{}

func (r *timeEmptyBlockRule) Name() string           { return "time-empty-block" }
func (r *timeEmptyBlockRule) Description() string    { return "time block with empty body" }
func (r *timeEmptyBlockRule) Severity() LintSeverity { return LintWarning }

func (r *timeEmptyBlockRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_time_block" {
		return nil
	}
	// Find the block child
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if child.Type(ctx.Lang) == "block" {
			if child.NamedChildCount() == 0 {
				pt := n.StartPoint()
				return []LintDiagnostic{{
					Rule:     r.Name(),
					Line:     int(pt.Row) + 1,
					Col:      int(pt.Column) + 1,
					Message:  "time block with empty body",
					Severity: r.Severity(),
				}}
			}
			return nil
		}
	}
	return nil
}

// ---------- with-no-logs rule ----------

type withNoLogsRule struct{}

func (r *withNoLogsRule) Name() string           { return "with-no-logs" }
func (r *withNoLogsRule) Description() string    { return "with block contains no log calls" }
func (r *withNoLogsRule) Severity() LintSeverity { return LintWarning }

func (r *withNoLogsRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_with_block" {
		return nil
	}
	// Find the block child and count log descendants
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if child.Type(ctx.Lang) == "block" {
			if countLogDescendants(child, ctx.Lang) == 0 {
				pt := n.StartPoint()
				return []LintDiagnostic{{
					Rule:     r.Name(),
					Line:     int(pt.Row) + 1,
					Col:      int(pt.Column) + 1,
					Message:  "with block contains no log calls",
					Severity: r.Severity(),
				}}
			}
			return nil
		}
	}
	return nil
}

// ---------- with-single-log rule ----------

type withSingleLogRule struct{}

func (r *withSingleLogRule) Name() string           { return "with-single-log" }
func (r *withSingleLogRule) Description() string    { return "with block wraps a single log call" }
func (r *withSingleLogRule) Severity() LintSeverity { return LintInfo }

func (r *withSingleLogRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_with_block" {
		return nil
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if child.Type(ctx.Lang) == "block" {
			if countLogDescendants(child, ctx.Lang) == 1 {
				pt := n.StartPoint()
				return []LintDiagnostic{{
					Rule:     r.Name(),
					Line:     int(pt.Row) + 1,
					Col:      int(pt.Column) + 1,
					Message:  "with block wraps a single log call — consider inlining attributes",
					Severity: r.Severity(),
				}}
			}
			return nil
		}
	}
	return nil
}

// ---------- nested-time-same-name rule ----------

type nestedTimeSameNameRule struct{}

func (r *nestedTimeSameNameRule) Name() string { return "nested-time-same-name" }
func (r *nestedTimeSameNameRule) Description() string {
	return "nested time blocks with identical name"
}
func (r *nestedTimeSameNameRule) Severity() LintSeverity { return LintWarning }

func (r *nestedTimeSameNameRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_time_block" {
		return nil
	}
	// Get this node's name field text
	nameNode := n.ChildByFieldName("name", ctx.Lang)
	if nameNode == nil {
		return nil
	}
	myName := string(ctx.Src[nameNode.StartByte():nameNode.EndByte()])

	// Walk up parent chain looking for another log_time_block with the same name
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Type(ctx.Lang) == "log_time_block" {
			pName := p.ChildByFieldName("name", ctx.Lang)
			if pName != nil {
				parentName := string(ctx.Src[pName.StartByte():pName.EndByte()])
				if parentName == myName {
					pt := n.StartPoint()
					return []LintDiagnostic{{
						Rule:     r.Name(),
						Line:     int(pt.Row) + 1,
						Col:      int(pt.Column) + 1,
						Message:  "nested time blocks with identical name",
						Severity: r.Severity(),
					}}
				}
			}
		}
	}
	return nil
}

// ---------- log-in-hot-loop rule ----------

type logInHotLoopRule struct{}

func (r *logInHotLoopRule) Name() string           { return "log-in-hot-loop" }
func (r *logInHotLoopRule) Description() string    { return "log call inside loop" }
func (r *logInHotLoopRule) Severity() LintSeverity { return LintInfo }

func (r *logInHotLoopRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	if n.Type(ctx.Lang) != "log_statement" {
		return nil
	}
	// Walk parent chain looking for loop constructs
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Type(ctx.Lang) {
		case "repeat_statement", "for_statement", "for_in_statement", "for_in_index_statement":
			pt := n.StartPoint()
			return []LintDiagnostic{{
				Rule:     r.Name(),
				Line:     int(pt.Row) + 1,
				Col:      int(pt.Column) + 1,
				Message:  "log call inside loop may produce excessive output",
				Severity: r.Severity(),
			}}
		}
	}
	return nil
}

// ---------- let-swallow rule ----------
//
// `let x =` (or `let (a, b) =`) followed immediately by a newline has no
// dedicated "end of initializer" marker in the grammar: the parser keeps
// consuming `_expression` grammar across the newline (newlines are
// insignificant whitespace, same as in real Go), so whatever follows —
// even an entire, unrelated statement like `fmt.Println(x)` — gets
// silently absorbed into the binding's initializer instead of becoming its
// own statement. This produces code that transpiles and often even
// compiles, but silently does something other than what was written (see
// the `broken1.fw` fixture and CHANGELOG for a worked example).
//
// Heuristic: if the initializer expression's first line differs from the
// line the `=` token is on, flag it. This is deliberately blunt (a
// legitimate `let x =\n    value` continuation also trips it) because a
// merged statement is a correctness bug, not a style nit — see the rule's
// message for how to resolve either case.
type letSwallowRule struct{}

func (r *letSwallowRule) Name() string { return "let-swallow" }
func (r *letSwallowRule) Description() string {
	return "let initializer starts on a different line than '='; may have silently absorbed the following statement"
}
func (r *letSwallowRule) Severity() LintSeverity { return LintError }

func (r *letSwallowRule) Check(n *gotreesitter.Node, ctx *LintContext) []LintDiagnostic {
	nodeType := n.Type(ctx.Lang)
	if nodeType != "let_declaration" && nodeType != "let_multi_declaration" &&
		nodeType != "let_struct_declaration" && nodeType != "let_slice_declaration" {
		return nil
	}
	value := n.ChildByFieldName("value", ctx.Lang)
	if value == nil {
		return nil
	}
	eq := letSwallowFindEquals(n, ctx.Lang)
	if eq == nil {
		return nil
	}
	eqRow := eq.StartPoint().Row
	valRow := value.StartPoint().Row
	if valRow == eqRow {
		return nil
	}
	pt := value.StartPoint()
	return []LintDiagnostic{{
		Rule: r.Name(),
		Line: int(pt.Row) + 1,
		Col:  int(pt.Column) + 1,
		Message: fmt.Sprintf(
			"initializer starts on line %d but '=' is on line %d; if code after this "+
				"point was meant to be a separate statement, it has been silently merged "+
				"into this binding's value — put the initializer on the same line as '=', "+
				"or if a multi-line expression is intended, verify nothing after it was swallowed",
			valRow+1, eqRow+1,
		),
		Severity: r.Severity(),
	}}
}

// letSwallowFindEquals returns the unnamed "=" token child of a
// let_declaration/let_multi_declaration node. The grammar doesn't field-tag
// it (only "name"/"type_annotation"/"value"/"mutable" are fields), so it's
// located by scanning direct children for the literal token.
func letSwallowFindEquals(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	count := n.ChildCount()
	for i := 0; i < count; i++ {
		c := n.Child(i)
		if c == nil || c.IsNamed() {
			continue
		}
		if c.Type(lang) == "=" {
			return c
		}
	}
	return nil
}
