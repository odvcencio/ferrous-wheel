package ferrouswheel

import (
	"fmt"
	"sort"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// IROpKind identifies a verification SSA IR instruction kind.
type IROpKind string

const (
	IRConst     IROpKind = "const"
	IRCopy      IROpKind = "copy"
	IRAdd       IROpKind = "add"
	IRSub       IROpKind = "sub"
	IRMul       IROpKind = "mul"
	IRNeg       IROpKind = "neg"
	IRCall      IROpKind = "call"
	IRPhi       IROpKind = "phi"
	IRAssume    IROpKind = "assume"
	IRAssert    IROpKind = "assert"
	IRInvariant IROpKind = "invariant"
	IRDecreases IROpKind = "decreases"
	IRBranch    IROpKind = "branch"
	IRReturn    IROpKind = "return"
)

// IRVal represents an SSA-versioned variable name.
type IRVal struct {
	Name     string
	OrigName string
	Version  int
}

// IRInst is a single instruction inside an IRBlock.
type IRInst struct {
	Kind   IROpKind
	Dest   IRVal
	Args   []string
	Op     string
	Imm    int64
	HasImm bool
	Callee string
	Cond   *gotreesitter.Node
	Node   *gotreesitter.Node
	Line   int
	Col    int
	Note   string
}

// IRBlock is a basic block in the verification CFG.
type IRBlock struct {
	ID    int
	Label string
	Preds []int
	Succs []int
	Insts []IRInst
}

// IRFunc is a lowered SSA representation of a Ferrous Wheel function body.
type IRFunc struct {
	Name            string
	Params          []proofParam
	RetName         string
	RetType         string
	Blocks          []*IRBlock
	Entry           int
	Pure            bool
	HasLoops        bool
	HasRecursion    bool
	HasIndirectCall bool
	HasUnmodeled    bool
	Decreases       *gotreesitter.Node
	DecreasesLine   int
	DecreasesCol    int
	// internal metadata for loop/termination verification
	loopMeta map[int]irLoopMeta
	recCalls []irRecCall
}

type irGuard struct {
	cond     *gotreesitter.Node
	positive bool
}

type irLoopMeta struct {
	loopVar   string
	startExpr *gotreesitter.Node
	endExpr   *gotreesitter.Node
	inclusive bool
	invs      []*gotreesitter.Node
	body      *gotreesitter.Node
	preDom    map[string]IRVal
}

type irRecCall struct {
	node *gotreesitter.Node
	args []*gotreesitter.Node
	line int
	col  int
	path []irGuard // branch assumptions guarding the call
}

func irText(n *gotreesitter.Node, src []byte) string {
	if n == nil || n.StartByte() > uint32(len(src)) || n.EndByte() > uint32(len(src)) {
		return ""
	}
	return strings.TrimSpace(string(src[n.StartByte():n.EndByte()]))
}

// FormatIR renders the lowered SSA CFG in a compact human-readable form.
func (f *IRFunc) FormatIR() string {
	if f == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "fn %s (", f.Name)
	for i, p := range f.Params {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s: %s", p.name, p.typ)
	}
	fmt.Fprintf(&b, ") pure=%v loops=%v recursion=%v\n", f.Pure, f.HasLoops, f.HasRecursion)
	for _, blk := range f.Blocks {
		fmt.Fprintf(&b, "b%d (%s):\n", blk.ID, blk.Label)
		for _, in := range blk.Insts {
			b.WriteString("  ")
			if in.Dest.Name != "" {
				fmt.Fprintf(&b, "%s = ", in.Dest.Name)
			}
			fmt.Fprintf(&b, "%s", in.Kind)
			if in.Callee != "" {
				fmt.Fprintf(&b, " %s", in.Callee)
			}
			if len(in.Args) > 0 {
				fmt.Fprintf(&b, " (%s)", strings.Join(in.Args, ", "))
			}
			if in.Note != "" {
				fmt.Fprintf(&b, " ; %s", in.Note)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func irNewBlock(f *IRFunc, label string) *IRBlock {
	blk := &IRBlock{ID: len(f.Blocks), Label: label}
	f.Blocks = append(f.Blocks, blk)
	return blk
}

func irConnect(from, to *IRBlock) {
	from.Succs = append(from.Succs, to.ID)
	to.Preds = append(to.Preds, from.ID)
}

func irCopyEnv(in map[string]IRVal) map[string]IRVal {
	out := make(map[string]IRVal, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func irDetectImpurity(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	impure := false
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || impure {
			return
		}
		typ := n.Type(lang)
		if typ == "shell_command" || typ == "go_statement" || typ == "send_statement" {
			impure = true
			return
		}
		if typ == "selector_expression" {
			txt := irText(n, src)
			for _, pfx := range []string{"os.", "exec.", "fmt.Print", "http.", "net.", "ops."} {
				if strings.HasPrefix(txt, pfx) {
					impure = true
					return
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return impure
}

func irFirstStmtList(blk *gotreesitter.Node, lang *gotreesitter.Language) []*gotreesitter.Node {
	if blk == nil {
		return nil
	}
	var list *gotreesitter.Node
	if blk.Type(lang) == "block" {
		for i := 0; i < int(blk.NamedChildCount()); i++ {
			if c := blk.NamedChild(i); c != nil && c.Type(lang) == "statement_list" {
				list = c
				break
			}
		}
	} else if blk.Type(lang) == "statement_list" {
		list = blk
	}
	if list == nil {
		return []*gotreesitter.Node{blk}
	}
	var out []*gotreesitter.Node
	for i := 0; i < int(list.NamedChildCount()); i++ {
		if c := list.NamedChild(i); c != nil && c.Type(lang) != "comment" {
			out = append(out, c)
		}
	}
	return out
}

func irExtractLoopInvariants(loopNode *gotreesitter.Node, body *gotreesitter.Node, lang *gotreesitter.Language) []*gotreesitter.Node {
	var invs []*gotreesitter.Node
	if invNode := loopNode.ChildByFieldName("invariant", lang); invNode != nil {
		if cond := invNode.ChildByFieldName("cond", lang); cond != nil {
			invs = append(invs, cond)
		}
	}
	for _, st := range irFirstStmtList(body, lang) {
		if st.Type(lang) == "invariant_statement" {
			if cond := st.ChildByFieldName("cond", lang); cond != nil {
				invs = append(invs, cond)
			}
		} else {
			break
		}
	}
	return invs
}

func irExtractFirstExpr(exprList *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if exprList == nil {
		return nil
	}
	if exprList.Type(lang) == "expression_list" && exprList.NamedChildCount() > 0 {
		return exprList.NamedChild(0)
	}
	return exprList
}

func irBaseFnName(key string) string {
	if idx := strings.LastIndex(key, "."); idx >= 0 {
		return key[idx+1:]
	}
	return key
}

// LowerFnToIR lowers a Ferrous Wheel function body into an SSA-versioned CFG.
func LowerFnToIR(sp *fnContractSpec, lang *gotreesitter.Language, src []byte) (*IRFunc, error) {
	if sp == nil || sp.body == nil || lang == nil {
		return nil, fmt.Errorf("function body required")
	}
	fn := &IRFunc{
		Name:     sp.name,
		Params:   sp.params,
		RetName:  sp.retName,
		RetType:  sp.retType,
		Pure:     !irDetectImpurity(sp.body, lang, src),
		loopMeta: make(map[int]irLoopMeta),
	}

	if sp.node != nil {
		if cn := sp.node.ChildByFieldName("contract", lang); cn != nil {
			for i := 0; i < int(cn.NamedChildCount()); i++ {
				cl := cn.NamedChild(i)
				if cl != nil && cl.Type(lang) == "decreases_clause" {
					m := cl.ChildByFieldName("measure", lang)
					if m != nil {
						fn.Decreases = m
						pt := m.StartPoint()
						fn.DecreasesLine = int(pt.Row) + 1
						fn.DecreasesCol = int(pt.Column) + 1
					}
				}
			}
		}
	}

	nextVer := make(map[string]int)
	fresh := func(name string) IRVal {
		v := nextVer[name]
		nextVer[name] = v + 1
		return IRVal{Name: fmt.Sprintf("%s_%d", name, v), OrigName: name, Version: v}
	}

	entry := irNewBlock(fn, "entry")
	initEnv := make(map[string]IRVal, len(sp.params))
	for _, p := range sp.params {
		initEnv[p.name] = fresh(p.name)
	}
	for _, req := range sp.requires {
		pt := req.StartPoint()
		entry.Insts = append(entry.Insts, IRInst{
			Kind: IRAssume,
			Cond: req,
			Line: int(pt.Row) + 1,
			Col:  int(pt.Column) + 1,
			Note: irText(req, src),
		})
	}

	calleeName := irBaseFnName(sp.name)
	paramNames := make(map[string]bool, len(sp.params))
	for _, p := range sp.params {
		paramNames[p.name] = true
	}
	var scanRecCalls func(n *gotreesitter.Node, guards []irGuard)
	scanRecCalls = func(n *gotreesitter.Node, guards []irGuard) {
		if n == nil {
			return
		}
		if n.Type(lang) == "call_expression" {
			fNode := n.ChildByFieldName("function", lang)
			aNode := n.ChildByFieldName("arguments", lang)
			if fNode != nil {
				ft := irText(fNode, src)
				if ft == calleeName {
					fn.HasRecursion = true
					pt := n.StartPoint()
					var args []*gotreesitter.Node
					if aNode != nil {
						args = collectArgNodes(aNode)
					}
					cp := make([]irGuard, len(guards))
					copy(cp, guards)
					fn.recCalls = append(fn.recCalls, irRecCall{
						node: n,
						args: args,
						line: int(pt.Row) + 1,
						col:  int(pt.Column) + 1,
						path: cp,
					})
				} else if fNode.Type(lang) == "identifier" && paramNames[ft] {
					fn.HasIndirectCall = true
				} else if fNode.Type(lang) == "selector_expression" || fNode.Type(lang) == "func_literal" {
					fn.HasIndirectCall = true
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			scanRecCalls(n.NamedChild(i), guards)
		}
	}

	emitUnknown := func(blk *IRBlock, env map[string]IRVal, name string, node *gotreesitter.Node) {
		if name == "" {
			return
		}
		pt := node.StartPoint()
		val := fresh(name)
		blk.Insts = append(blk.Insts, IRInst{
			Kind: IRCopy,
			Dest: val,
			Node: node,
			Line: int(pt.Row) + 1,
			Col:  int(pt.Column) + 1,
			Note: irText(node, src),
		})
		env[name] = val
	}

	emitAssign := func(blk *IRBlock, env map[string]IRVal, name string, op string, rhs *gotreesitter.Node, node *gotreesitter.Node) {
		if name == "" {
			return
		}
		pt := node.StartPoint()
		val := fresh(name)
		kind := IRCopy
		var args []string
		var imm int64
		hasImm := false
		if op == "+=" || op == "-=" {
			if v, c, ok := extractAffine(rhs, lang, src); ok && v == "" {
				if prev, hasPrev := env[name]; hasPrev {
					if op == "-=" {
						c = -c
					}
					if c == 0 {
						kind = IRCopy
						args = []string{prev.Name}
					} else if c > 0 {
						kind = IRAdd
						args = []string{prev.Name, fmt.Sprintf("%d", c)}
						imm = c
						hasImm = true
					} else {
						kind = IRSub
						if neg, okNeg := checkedNeg64(c); okNeg {
							args = []string{prev.Name, fmt.Sprintf("%d", neg)}
							imm = neg
							hasImm = true
						}
					}
				}
			}
		} else if op != "=" && op != ":=" {
			// Unknown compound operator (*=, /=, %=, <<=, >>=, etc.): emit fresh unknown SSA version.
			args = nil
		} else if v, c, ok := extractAffine(rhs, lang, src); ok {
			if v == "" {
				kind = IRConst
				imm = c
				hasImm = true
			} else {
				srcVal := v
				if ev, ok2 := env[v]; ok2 {
					srcVal = ev.Name
				}
				if c == 0 {
					kind = IRCopy
					args = []string{srcVal}
				} else if c > 0 {
					kind = IRAdd
					args = []string{srcVal, fmt.Sprintf("%d", c)}
					imm = c
					hasImm = true
				} else {
					kind = IRSub
					if neg, okNeg := checkedNeg64(c); okNeg {
						args = []string{srcVal, fmt.Sprintf("%d", neg)}
						imm = neg
						hasImm = true
					} else {
						kind = IRCopy
					}
				}
			}
		} else if rhs != nil {
			args = []string{irText(rhs, src)}
		}
		blk.Insts = append(blk.Insts, IRInst{
			Kind:   kind,
			Dest:   val,
			Args:   args,
			Imm:    imm,
			HasImm: hasImm,
			Node:   rhs,
			Line:   int(pt.Row) + 1,
			Col:    int(pt.Column) + 1,
			Note:   irText(node, src),
		})
		env[name] = val
	}

	var lowerStmtList func(cur *IRBlock, env map[string]IRVal, stmts []*gotreesitter.Node, guards []irGuard) (*IRBlock, map[string]IRVal, bool)
	lowerBlock := func(cur *IRBlock, env map[string]IRVal, node *gotreesitter.Node, guards []irGuard) (*IRBlock, map[string]IRVal, bool) {
		if node == nil {
			return cur, env, false
		}
		if node.Type(lang) == "if_statement" {
			return lowerStmtList(cur, env, []*gotreesitter.Node{node}, guards)
		}
		if node.Type(lang) != "block" && node.Type(lang) != "statement_list" {
			scanRecCalls(node, guards)
			pt := node.StartPoint()
			cur.Insts = append(cur.Insts, IRInst{
				Kind: IRReturn,
				Node: node,
				Line: int(pt.Row) + 1,
				Col:  int(pt.Column) + 1,
				Note: irText(node, src),
			})
			return cur, env, true
		}
		return lowerStmtList(cur, env, irFirstStmtList(node, lang), guards)
	}
	lowerStmtList = func(cur *IRBlock, env map[string]IRVal, stmts []*gotreesitter.Node, guards []irGuard) (*IRBlock, map[string]IRVal, bool) {
		for idx, st := range stmts {
			isLast := idx == len(stmts)-1
			switch st.Type(lang) {
			case "invariant_statement":
				// Handled at enclosing loop level when leading; ignore otherwise.
				continue
			case "let_declaration":
				nn := st.ChildByFieldName("name", lang)
				vn := st.ChildByFieldName("value", lang)
				if vn != nil {
					scanRecCalls(vn, guards)
				}
				if nn != nil && vn != nil {
					emitAssign(cur, env, irText(nn, src), ":=", vn, st)
				}
			case "short_var_declaration", "assignment_statement":
				op := "="
				if st.Type(lang) == "short_var_declaration" {
					op = ":="
				} else if opNode := st.ChildByFieldName("operator", lang); opNode != nil {
					op = irText(opNode, src)
				}
				leftList := st.ChildByFieldName("left", lang)
				right := irExtractFirstExpr(st.ChildByFieldName("right", lang), lang)
				if st.ChildByFieldName("right", lang) != nil {
					scanRecCalls(st.ChildByFieldName("right", lang), guards)
				}
				multiLHS := leftList != nil && leftList.Type(lang) == "expression_list" && leftList.NamedChildCount() > 1
				if multiLHS {
					fn.HasUnmodeled = true
					for k := 0; k < int(leftList.NamedChildCount()); k++ {
						el := leftList.NamedChild(k)
						if el != nil && el.Type(lang) == "identifier" {
							emitUnknown(cur, env, irText(el, src), st)
						}
					}
					continue
				}
				left := irExtractFirstExpr(leftList, lang)
				if left != nil && left.Type(lang) == "identifier" && right != nil {
					emitAssign(cur, env, irText(left, src), op, right, st)
				} else if left != nil {
					fn.HasUnmodeled = true
					if left.Type(lang) == "selector_expression" {
						emitUnknown(cur, env, irText(left, src), st)
					}
				}
			case "return_statement":
				var expr *gotreesitter.Node
				for k := 0; k < int(st.NamedChildCount()); k++ {
					ch := st.NamedChild(k)
					if ch != nil {
						expr = irExtractFirstExpr(ch, lang)
						break
					}
				}
				if expr != nil {
					scanRecCalls(expr, guards)
				}
				pt := st.StartPoint()
				cur.Insts = append(cur.Insts, IRInst{
					Kind: IRReturn,
					Node: expr,
					Line: int(pt.Row) + 1,
					Col:  int(pt.Column) + 1,
					Note: irText(expr, src),
				})
				return cur, env, true
			case "guard_statement":
				cond := st.ChildByFieldName("condition", lang)
				body := st.ChildByFieldName("body", lang)
				if cond != nil {
					scanRecCalls(cond, guards)
				}
				failBlk := irNewBlock(fn, "guard_fail")
				okBlk := irNewBlock(fn, "guard_ok")
				irConnect(cur, failBlk)
				irConnect(cur, okBlk)
				pt := st.StartPoint()
				cur.Insts = append(cur.Insts, IRInst{
					Kind: IRBranch,
					Cond: cond,
					Args: []string{failBlk.Label, okBlk.Label},
					Line: int(pt.Row) + 1,
					Col:  int(pt.Column) + 1,
					Note: irText(cond, src),
				})
				failEnv := irCopyEnv(env)
				failBlk.Insts = append(failBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: "!(" + irText(cond, src) + ")"})
				failGuards := append(append([]irGuard(nil), guards...), irGuard{cond: cond, positive: false})
				lowerBlock(failBlk, failEnv, body, failGuards)

				okBlk.Insts = append(okBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: irText(cond, src)})
				guards = append(append([]irGuard(nil), guards...), irGuard{cond: cond, positive: true})
				cur = okBlk
			case "if_statement":
				if init := st.ChildByFieldName("initializer", lang); init != nil {
					fn.HasUnmodeled = true
					for name := range collectMutatedVars(init, lang, src) {
						emitUnknown(cur, env, name, init)
					}
				}
				cond := st.ChildByFieldName("condition", lang)
				cons := st.ChildByFieldName("consequence", lang)
				alt := st.ChildByFieldName("alternative", lang)
				if cond != nil {
					scanRecCalls(cond, guards)
				}
				thenBlk := irNewBlock(fn, "then")
				elseBlk := irNewBlock(fn, "else")
				joinBlk := irNewBlock(fn, "join")
				irConnect(cur, thenBlk)
				irConnect(cur, elseBlk)
				pt := st.StartPoint()
				cur.Insts = append(cur.Insts, IRInst{
					Kind: IRBranch,
					Cond: cond,
					Args: []string{thenBlk.Label, elseBlk.Label},
					Line: int(pt.Row) + 1,
					Col:  int(pt.Column) + 1,
					Note: irText(cond, src),
				})

				thenEnv := irCopyEnv(env)
				thenBlk.Insts = append(thenBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: irText(cond, src)})
				thenGuards := append(append([]irGuard(nil), guards...), irGuard{cond: cond, positive: true})
				thenEnd, thenOutEnv, thenTerm := lowerBlock(thenBlk, thenEnv, cons, thenGuards)
				if !thenTerm {
					irConnect(thenEnd, joinBlk)
				}

				elseEnv := irCopyEnv(env)
				elseBlk.Insts = append(elseBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: "!(" + irText(cond, src) + ")"})
				elseGuards := append(append([]irGuard(nil), guards...), irGuard{cond: cond, positive: false})
				elseEnd := elseBlk
				elseOutEnv := elseEnv
				elseTerm := false
				if alt != nil {
					if alt.Type(lang) == "if_statement" {
						// Wrap single if_statement as a statement list so lowerBlock processes it cleanly.
						elseEnd, elseOutEnv, elseTerm = lowerBlock(elseBlk, elseEnv, alt, elseGuards)
					} else {
						elseEnd, elseOutEnv, elseTerm = lowerBlock(elseBlk, elseEnv, alt, elseGuards)
					}
				}
				if !elseTerm {
					irConnect(elseEnd, joinBlk)
				}
				if thenTerm && elseTerm {
					return joinBlk, env, true
				}

				// Insert phi nodes for variables modified in either branch.
				nextEnv := irCopyEnv(env)
				if !thenTerm && !elseTerm {
					names := make([]string, 0, len(thenOutEnv))
					for name := range thenOutEnv {
						names = append(names, name)
					}
					sort.Strings(names)
					for _, name := range names {
						tv := thenOutEnv[name]
						ev, inElse := elseOutEnv[name]
						if !inElse {
							continue
						}
						if tv.Name != ev.Name {
							pv := fresh(name)
							joinBlk.Insts = append(joinBlk.Insts, IRInst{
								Kind: IRPhi,
								Dest: pv,
								Args: []string{tv.Name, ev.Name},
								Note: fmt.Sprintf("phi(%s, %s)", tv.Name, ev.Name),
							})
							nextEnv[name] = pv
						} else {
							nextEnv[name] = tv
						}
					}
				} else if !thenTerm {
					nextEnv = thenOutEnv
					guards = thenGuards
				} else {
					nextEnv = elseOutEnv
					guards = elseGuards
				}
				cur = joinBlk
				env = nextEnv
			case "for_in_statement", "for_in_index_statement":
				fn.HasLoops = true
				hdr := irNewBlock(fn, "loop_header")
				bodyBlk := irNewBlock(fn, "loop_body")
				exitBlk := irNewBlock(fn, "loop_exit")
				irConnect(cur, hdr)
				irConnect(hdr, bodyBlk)
				irConnect(hdr, exitBlk)

				varNode := st.ChildByFieldName("var", lang)
				iterNode := st.ChildByFieldName("iterable", lang)
				bodyNode := findChildOfType(st, lang, "block")
				invs := irExtractLoopInvariants(st, bodyNode, lang)
				meta := irLoopMeta{
					loopVar: irText(varNode, src),
					invs:    invs,
					body:    bodyNode,
					preDom:  irCopyEnv(env),
				}
				if iterNode != nil && iterNode.Type(lang) == "range_expression" {
					meta.startExpr = iterNode.ChildByFieldName("start", lang)
					meta.endExpr = iterNode.ChildByFieldName("end", lang)
					meta.inclusive = rangeUpperOp(iterNode, lang, src) == "<="
				}
				fn.loopMeta[hdr.ID] = meta
				for _, inv := range invs {
					pt := inv.StartPoint()
					hdr.Insts = append(hdr.Insts, IRInst{
						Kind: IRInvariant,
						Cond: inv,
						Node: st,
						Line: int(pt.Row) + 1,
						Col:  int(pt.Column) + 1,
						Note: irText(inv, src),
					})
				}
				bodyEnv := irCopyEnv(env)
				if meta.loopVar != "" {
					bodyEnv[meta.loopVar] = fresh(meta.loopVar)
				}
				lowerBlock(bodyBlk, bodyEnv, bodyNode, guards)
				for name := range collectMutatedVars(bodyNode, lang, src) {
					emitUnknown(exitBlk, env, name, st)
				}
				cur = exitBlk
			case "for_statement":
				fn.HasLoops = true
				hdr := irNewBlock(fn, "loop_header")
				bodyBlk := irNewBlock(fn, "loop_body")
				exitBlk := irNewBlock(fn, "loop_exit")
				irConnect(cur, hdr)
				irConnect(hdr, bodyBlk)
				irConnect(hdr, exitBlk)

				bodyNode := st.ChildByFieldName("body", lang)
				if bodyNode == nil {
					bodyNode = findChildOfType(st, lang, "block")
				}
				invs := irExtractLoopInvariants(st, bodyNode, lang)
				meta := irLoopMeta{
					invs:   invs,
					body:   bodyNode,
					preDom: irCopyEnv(env),
				}
				for i := 0; i < int(st.NamedChildCount()); i++ {
					ch := st.NamedChild(i)
					if ch == nil || ch.Type(lang) != "for_clause" {
						continue
					}
					var initVar string
					var initStart *gotreesitter.Node
					if init := ch.ChildByFieldName("initializer", lang); init != nil && init.Type(lang) == "short_var_declaration" {
						lhs := irExtractFirstExpr(init.ChildByFieldName("left", lang), lang)
						rhs := irExtractFirstExpr(init.ChildByFieldName("right", lang), lang)
						if lhs != nil && rhs != nil && lhs.Type(lang) == "identifier" {
							initVar = irText(lhs, src)
							initStart = rhs
						}
					}
					meta.loopVar = initVar
					upd := ch.ChildByFieldName("update", lang)
					nonDecreasing := isNonDecreasingUpdate(upd, initVar, lang, src)
					if initVar != "" && nonDecreasing {
						meta.startExpr = initStart
						if cond := ch.ChildByFieldName("condition", lang); cond != nil && cond.Type(lang) == "binary_expression" {
							left := unwrapParensNode(cond.ChildByFieldName("left", lang), lang)
							op := irText(cond.ChildByFieldName("operator", lang), src)
							if left != nil && left.Type(lang) == "identifier" && irText(left, src) == initVar && (op == "<" || op == "<=") {
								meta.endExpr = cond.ChildByFieldName("right", lang)
								meta.inclusive = op == "<="
							}
						}
					}
				}
				fn.loopMeta[hdr.ID] = meta
				for _, inv := range invs {
					pt := inv.StartPoint()
					hdr.Insts = append(hdr.Insts, IRInst{
						Kind: IRInvariant,
						Cond: inv,
						Node: st,
						Line: int(pt.Row) + 1,
						Col:  int(pt.Column) + 1,
						Note: irText(inv, src),
					})
				}
				lowerBlock(bodyBlk, irCopyEnv(env), bodyNode, guards)
				for name := range collectMutatedVars(bodyNode, lang, src) {
					emitUnknown(exitBlk, env, name, st)
				}
				cur = exitBlk
			case "break_statement", "continue_statement", "empty_statement":
				fn.HasUnmodeled = true
			case "inc_statement", "dec_statement":
				fn.HasUnmodeled = true
				for name := range collectMutatedVars(st, lang, src) {
					emitUnknown(cur, env, name, st)
				}
			case "switch_statement", "expression_switch_statement", "type_switch_statement",
				"select_statement", "defer_statement", "go_statement", "send_statement",
				"labeled_statement", "goto_statement", "block":
				fn.HasUnmodeled = true
				scanRecCalls(st, guards)
			default:
				scanRecCalls(st, guards)
				if isLast && (st.Type(lang) == "expression_statement" || isValueExprNodeType(st.Type(lang))) {
					expr := st
					if st.Type(lang) == "expression_statement" && st.NamedChildCount() > 0 {
						expr = st.NamedChild(0)
					}
					pt := expr.StartPoint()
					cur.Insts = append(cur.Insts, IRInst{
						Kind: IRReturn,
						Node: expr,
						Line: int(pt.Row) + 1,
						Col:  int(pt.Column) + 1,
						Note: irText(expr, src),
					})
					return cur, env, true
				}
			}
		}
		return cur, env, false
	}

	lowerBlock(entry, initEnv, sp.body, nil)
	return fn, nil
}

func findChildOfType(n *gotreesitter.Node, lang *gotreesitter.Language, typ string) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if c := n.NamedChild(i); c != nil && c.Type(lang) == typ {
			return c
		}
	}
	return nil
}

// irAssumeAffine assigns dst = aff(rhs) inside dom (handling self-referencing names via a temp).
func irAssumeAffine(dom *boundsDomain, dst string, rhs *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	if rhs == nil {
		return false
	}
	if v, c, ok := extractAffine(rhs, lang, src); ok {
		if v == "" {
			dom.addDiff(dst, boundsZeroNode, c)
			dom.addDiff(boundsZeroNode, dst, -c)
		} else {
			dom.addDiff(dst, v, c)
			dom.addDiff(v, dst, -c)
		}
		return true
	}
	mn, hasMn, mx, hasMx := dom.interval(rhs, lang, src)
	if hasMn {
		dom.addDiff(boundsZeroNode, dst, -mn)
	}
	if hasMx {
		dom.addDiff(dst, boundsZeroNode, mx)
	}
	return hasMn || hasMx
}

func irBuildLoopDomain(sp *fnContractSpec, meta irLoopMeta, lang *gotreesitter.Language, src []byte) (entryDom, bodyDom *boundsDomain) {
	entryDom = newBoundsDomain()
	for _, req := range sp.requires {
		entryDom.assumeExpr(req, lang, src, true)
	}
	// Build bodyDom independently so it never inherits entryDom's `loopVar == startExpr`.
	bodyDom = entryDom.clone()
	if meta.loopVar != "" && meta.startExpr != nil {
		irAssumeAffine(entryDom, meta.loopVar, meta.startExpr, lang, src)
		if sv, sc, ok := extractAffine(meta.startExpr, lang, src); ok {
			// loopVar >= sv + sc  =>  sv - loopVar <= -sc
			if sv == "" {
				bodyDom.addDiff(boundsZeroNode, meta.loopVar, -sc)
			} else {
				bodyDom.addDiff(sv, meta.loopVar, -sc)
			}
		}
	}
	if meta.loopVar != "" && meta.endExpr != nil {
		if ev, ec, ok := extractAffine(meta.endExpr, lang, src); ok {
			limit := ec
			if !meta.inclusive {
				limit = ec - 1
			}
			if ev == "" {
				bodyDom.addDiff(meta.loopVar, boundsZeroNode, limit)
			} else {
				bodyDom.addDiff(meta.loopVar, ev, limit)
			}
		}
	}
	// Forget any variable mutated inside the loop body (other than the bounded loopVar).
	for name := range collectMutatedVars(meta.body, lang, src) {
		if name != meta.loopVar {
			bodyDom.forgetVar(name)
		}
	}
	return entryDom, bodyDom
}

func isNonDecreasingUpdate(upd *gotreesitter.Node, loopVar string, lang *gotreesitter.Language, src []byte) bool {
	if upd == nil || loopVar == "" {
		return false
	}
	switch upd.Type(lang) {
	case "inc_statement":
		if upd.NamedChildCount() > 0 {
			el := upd.NamedChild(0)
			return el != nil && el.Type(lang) == "identifier" && irText(el, src) == loopVar
		}
	case "assignment_statement":
		lhs := irExtractFirstExpr(upd.ChildByFieldName("left", lang), lang)
		rhs := irExtractFirstExpr(upd.ChildByFieldName("right", lang), lang)
		op := irText(upd.ChildByFieldName("operator", lang), src)
		if lhs == nil || lhs.Type(lang) != "identifier" || irText(lhs, src) != loopVar {
			return false
		}
		if op == "+=" {
			if v, c, ok := extractAffine(rhs, lang, src); ok && v == "" && c > 0 {
				return true
			}
		}
	}
	return false
}

func isValueExprNodeType(t string) bool {
	switch t {
	case "identifier", "int_literal", "true", "false", "binary_expression", "unary_expression",
		"parenthesized_expression", "call_expression", "ternary_expression", "selector_expression",
		"interpreted_string_literal", "raw_string_literal":
		return true
	}
	return false
}

func hasPointerWriteOrAddrOf(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	found := false
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || found {
			return
		}
		switch n.Type(lang) {
		case "unary_expression":
			op := irText(n.ChildByFieldName("operator", lang), src)
			if op == "&" {
				found = true
				return
			}
		case "assignment_statement":
			left := n.ChildByFieldName("left", lang)
			if left != nil {
				for i := 0; i < int(left.NamedChildCount()); i++ {
					el := unwrapParensNode(left.NamedChild(i), lang)
					if el != nil && el.Type(lang) == "unary_expression" && irText(el.ChildByFieldName("operator", lang), src) == "*" {
						found = true
						return
					}
				}
				ul := unwrapParensNode(left, lang)
				if ul != nil && ul.Type(lang) == "unary_expression" && irText(ul.ChildByFieldName("operator", lang), src) == "*" {
					found = true
					return
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return found
}

func collectMutatedVars(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) map[string]bool {
	out := make(map[string]bool)
	recordLHS := func(el *gotreesitter.Node) {
		if el == nil {
			return
		}
		el = unwrapParensNode(el, lang)
		if el == nil {
			return
		}
		switch el.Type(lang) {
		case "identifier", "selector_expression":
			out[irText(el, src)] = true
		}
	}
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "assignment_statement":
			left := n.ChildByFieldName("left", lang)
			if left != nil {
				if left.Type(lang) == "expression_list" {
					for i := 0; i < int(left.NamedChildCount()); i++ {
						recordLHS(left.NamedChild(i))
					}
				} else {
					recordLHS(left)
				}
			}
		case "short_var_declaration":
			left := n.ChildByFieldName("left", lang)
			if left != nil {
				if left.Type(lang) == "expression_list" {
					for i := 0; i < int(left.NamedChildCount()); i++ {
						recordLHS(left.NamedChild(i))
					}
				} else {
					recordLHS(left)
				}
			}
		case "inc_statement", "dec_statement":
			if n.NamedChildCount() > 0 {
				recordLHS(n.NamedChild(0))
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return out
}

func collectReferencedIdents(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, out map[string]bool) {
	if n == nil {
		return
	}
	if n.Type(lang) == "call_expression" {
		fn := n.ChildByFieldName("function", lang)
		if fn != nil && irText(fn, src) == "len" {
			if args := n.ChildByFieldName("arguments", lang); args != nil {
				collectReferencedIdents(args, lang, src, out)
			}
			return
		}
	}
	if n.Type(lang) == "identifier" {
		out[irText(n, src)] = true
		return
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		collectReferencedIdents(n.NamedChild(i), lang, src, out)
	}
}

func nodeReferencesIdent(n *gotreesitter.Node, target string, lang *gotreesitter.Language, src []byte) bool {
	if n == nil || target == "" {
		return false
	}
	if n.Type(lang) == "identifier" && irText(n, src) == target {
		return true
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if nodeReferencesIdent(n.NamedChild(i), target, lang, src) {
			return true
		}
	}
	return false
}

// VerifyIRFunction checks loop invariants and recursive termination (decreases) clauses via boundsDomain.
func VerifyIRFunction(fn *IRFunc, sp *fnContractSpec, lang *gotreesitter.Language, src []byte) []ProofItem {
	return VerifyIRFunctionWithStructs(fn, sp, nil, lang, src)
}

// VerifyIRFunctionWithStructs checks loop invariants and recursive termination with struct refinement assumptions.
func VerifyIRFunctionWithStructs(fn *IRFunc, sp *fnContractSpec, structs map[string]*structRefinementSpec, lang *gotreesitter.Language, src []byte) []ProofItem {
	if fn == nil || sp == nil || lang == nil {
		return nil
	}
	var out []ProofItem

	// 1. Loop invariants (deterministic block ID order)
	blkIDs := make([]int, 0, len(fn.loopMeta))
	for id := range fn.loopMeta {
		blkIDs = append(blkIDs, id)
	}
	sort.Ints(blkIDs)

	paramSet := make(map[string]bool, len(sp.params))
	for _, p := range sp.params {
		paramSet[p.name] = true
	}

	for _, blkID := range blkIDs {
		meta := fn.loopMeta[blkID]
		if len(meta.invs) == 0 {
			continue
		}
		ptrHazard := hasPointerWriteOrAddrOf(meta.body, lang, src)
		entryDom, bodyDom := irBuildLoopDomain(sp, meta, lang, src)
		for _, p := range sp.params {
			assumeStructRefinements(entryDom, p, structs, lang, src, nil, sp.file)
			assumeStructRefinements(bodyDom, p, structs, lang, src, nil, sp.file)
		}
		mutated := collectMutatedVars(meta.body, lang, src)
		for _, inv := range meta.invs {
			pt := inv.StartPoint()
			it := ProofItem{
				Kind:   "loop_invariant",
				Name:   fn.Name,
				Line:   int(pt.Row) + 1,
				Col:    int(pt.Column) + 1,
				Goal:   irText(inv, src),
				Tactic: "ssa_bounds",
			}
			if ptrHazard {
				it.Status = ProofRuntime
				it.Detail = "loop body contains pointer write or address-taking"
				out = append(out, it)
				continue
			}
			// Fail closed if any pre-loop variable referenced in inv/startExpr/endExpr
			// was mutated or shadowed before the loop (so sp.requires may not apply to it).
			stalePreLoop := false
			refs := make(map[string]bool)
			collectReferencedIdents(inv, lang, src, refs)
			collectReferencedIdents(meta.startExpr, lang, src, refs)
			collectReferencedIdents(meta.endExpr, lang, src, refs)
			for refName := range refs {
				if refName == meta.loopVar {
					continue
				}
				if v, ok := meta.preDom[refName]; ok {
					if v.Version != 0 || !paramSet[refName] {
						stalePreLoop = true
						break
					}
				} else if !paramSet[refName] {
					stalePreLoop = true
					break
				}
			}
			if stalePreLoop {
				it.Status = ProofRuntime
				it.Detail = "loop invariant references pre-loop mutated or local variable"
				out = append(out, it)
				continue
			}
			refsMutated := false
			for m := range mutated {
				if m == meta.loopVar {
					continue
				}
				if nodeReferencesIdent(inv, m, lang, src) {
					refsMutated = true
					break
				}
			}
			if refsMutated {
				it.Status = ProofRuntime
				it.Detail = "loop invariant references mutated variable without proven preservation"
				out = append(out, it)
				continue
			}
			entrySt, entryDetail, entryCE := entryDom.checkExpr(inv, lang, src)
			if entrySt == ProofDisproved {
				it.Status = ProofDisproved
				it.Detail = "loop invariant fails on entry: " + entryDetail
				it.Counterexample = entryCE
				out = append(out, it)
				continue
			}
			bodySt, bodyDetail, bodyCE := bodyDom.checkExpr(inv, lang, src)
			if bodySt == ProofDisproved {
				it.Status = ProofDisproved
				it.Detail = "loop invariant violated in body: " + bodyDetail
				it.Counterexample = bodyCE
				out = append(out, it)
				continue
			}
			if entrySt == ProofProved && bodySt == ProofProved {
				it.Status = ProofProved
				it.Detail = "invariant holds on entry and across loop range"
			} else {
				it.Status = ProofRuntime
				it.Detail = "loop invariant requires runtime check"
			}
			out = append(out, it)
		}
	}

	// 2. Recursive termination (`decreases`)
	if fn.Decreases != nil && (fn.HasRecursion || fn.HasIndirectCall) {
		it := ProofItem{
			Kind:   "termination",
			Name:   fn.Name,
			Line:   fn.DecreasesLine,
			Col:    fn.DecreasesCol,
			Goal:   irText(fn.Decreases, src),
			Tactic: "decreases",
		}
		if fn.HasIndirectCall {
			it.Status = ProofRuntime
			it.Detail = "function contains indirect call; termination cannot be statically verified"
			out = append(out, it)
			return out
		}
		mv, mc, mOK := extractAffine(fn.Decreases, lang, src)
		if !mOK || mv == "" {
			it.Status = ProofRuntime
			it.Detail = "non-affine decreases measure"
			out = append(out, it)
			return out
		}
		// Reject/fail closed if measure variable is mutated inside the function body.
		if sp.body != nil && collectMutatedVars(sp.body, lang, src)[mv] {
			it.Status = ProofRuntime
			it.Detail = fmt.Sprintf("decreases measure variable %s is mutated in function body", mv)
			out = append(out, it)
			return out
		}

		// Measure must be non-negative under preconditions.
		base := newBoundsDomain()
		for _, req := range sp.requires {
			base.assumeExpr(req, lang, src, true)
		}
		mMin, hasMin, _, _ := base.interval(fn.Decreases, lang, src)
		if !hasMin {
			it.Status = ProofRuntime
			it.Detail = "cannot establish non-negative decreases measure"
			out = append(out, it)
			return out
		}
		if mMin < 0 {
			it.Status = ProofDisproved
			it.Detail = fmt.Sprintf("decreases measure can be negative (%d < 0)", mMin)
			it.Counterexample = fmt.Sprintf("%s < 0", irText(fn.Decreases, src))
			out = append(out, it)
			return out
		}

		// Match mv against a parameter index so we can substitute recursive call args.
		paramIdx := -1
		for i, p := range sp.params {
			if p.name == mv {
				paramIdx = i
				break
			}
		}
		if paramIdx < 0 {
			it.Status = ProofRuntime
			it.Detail = "decreases measure does not reference a parameter"
			out = append(out, it)
			return out
		}
		paramWidth, hasParamWidth := LookupIntWidth(sp.params[paramIdx].typ)

		allDecreased := true
		for _, rc := range fn.recCalls {
			arg := matchCallArgForParam(rc.args, sp.params, paramIdx, lang, src)
			if arg == nil {
				allDecreased = false
				continue
			}
			av, ac, aOK := extractAffine(arg, lang, src)
			if !aOK || av != mv {
				allDecreased = false
				continue
			}
			// Strictly decreasing iff ac < 0.
			if ac >= 0 {
				it.Status = ProofDisproved
				it.Detail = fmt.Sprintf("recursive call at line %d does not strictly decrease %s (delta=%+d)", rc.line, mv, ac)
				it.Counterexample = fmt.Sprintf("%s -> %s", mv, irText(arg, src))
				out = append(out, it)
				return out
			}
			// Under call path guards, prove 0 <= measure(arg) < measure(param)
			// and reject unsigned subtraction without proving arg cannot underflow.
			callDom := base.clone()
			for _, g := range rc.path {
				callDom.assumeExpr(g.cond, lang, src, g.positive)
			}
			argMin, hasArgMin, _, _ := callDom.interval(arg, lang, src)
			if hasParamWidth && !paramWidth.Signed {
				if !hasArgMin || argMin < 0 {
					allDecreased = false
					continue
				}
			}
			if !hasArgMin {
				allDecreased = false
				continue
			}
			measArgMin, okSum := checkedAdd64(argMin, mc)
			if !okSum || measArgMin < 0 {
				allDecreased = false
				continue
			}
		}
		if allDecreased && len(fn.recCalls) > 0 {
			it.Status = ProofProved
			it.Detail = fmt.Sprintf("measure %s >= %d and strictly decreases across %d recursive call(s)", irText(fn.Decreases, src), mMin, len(fn.recCalls))
		} else {
			it.Status = ProofRuntime
			it.Detail = "could not statically prove 0 <= measure(arg) < measure(param) for all recursive calls"
		}
		out = append(out, it)
	}

	return out
}

func matchCallArgForParam(args []*gotreesitter.Node, params []proofParam, paramIdx int, lang *gotreesitter.Language, src []byte) *gotreesitter.Node {
	if paramIdx < 0 || paramIdx >= len(params) {
		return nil
	}
	targetName := params[paramIdx].name
	hasNamed := false
	for _, a := range args {
		if a != nil && a.Type(lang) == "named_argument" {
			hasNamed = true
			if nn := a.ChildByFieldName("name", lang); nn != nil && irText(nn, src) == targetName {
				return a.ChildByFieldName("value", lang)
			}
		}
	}
	if hasNamed {
		// If positional args precede named args, allow matching positional index only if that slot isn't named.
		if paramIdx < len(args) && args[paramIdx] != nil && args[paramIdx].Type(lang) != "named_argument" {
			return args[paramIdx]
		}
		return nil
	}
	if paramIdx < len(args) {
		return args[paramIdx]
	}
	return nil
}

// VerifyFnEnsuresViaIR checks an ensures clause across SSA-versioned CFG paths.
// It resolves multi-branch variable reassignments (phi nodes) that direct CST walking misses.
func VerifyFnEnsuresViaIR(sp *fnContractSpec, ensuresNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (ProofItem, bool) {
	if sp == nil || ensuresNode == nil || sp.body == nil || lang == nil {
		return ProofItem{}, false
	}
	if unmodeled, _ := hasUnmodeledEnsuresConstruct(sp.body, lang, src); unmodeled {
		return ProofItem{}, false
	}
	fn, err := LowerFnToIR(sp, lang, src)
	if err != nil {
		return ProofItem{}, false
	}
	if fn.HasLoops || fn.HasUnmodeled {
		return ProofItem{}, false
	}
	pt := ensuresNode.StartPoint()
	item := ProofItem{
		Kind:      "ensures",
		Name:      sp.name,
		Line:      int(pt.Row) + 1,
		Col:       int(pt.Column) + 1,
		Goal:      irText(ensuresNode, src),
		Tactic:    "ssa_bounds",
		StartByte: ensuresNode.StartByte(),
		EndByte:   ensuresNode.EndByte(),
	}

	// Build reverse post-order (RPO) so predecessors are visited before join blocks.
	rpo := irComputeRPO(fn)
	entryDom := newBoundsDomain()
	for _, req := range sp.requires {
		entryDom.assumeExpr(req, lang, src, true)
	}
	initLatest := make(map[string]string, len(sp.params))
	for _, p := range sp.params {
		ssaName := p.name + "_0"
		initLatest[p.name] = ssaName
		entryDom.addDiff(ssaName, p.name, 0)
		entryDom.addDiff(p.name, ssaName, 0)
	}

	blockOutDom := make(map[int]*boundsDomain, len(fn.Blocks))
	blockOutLatest := make(map[int]map[string]string, len(fn.Blocks))

	type retOutcome struct {
		status ProofStatus
		detail string
		ce     string
	}
	var outcomes []retOutcome

	for _, blkID := range rpo {
		blk := fn.Blocks[blkID]
		var cur *boundsDomain
		var latest map[string]string
		var predDoms []*boundsDomain
		var predLatests []map[string]string

		if blkID == fn.Entry {
			cur = entryDom.clone()
			latest = make(map[string]string, len(initLatest))
			for k, v := range initLatest {
				latest[k] = v
			}
		} else {
			for _, pid := range blk.Preds {
				if pd, ok := blockOutDom[pid]; ok {
					predDoms = append(predDoms, pd)
					predLatests = append(predLatests, blockOutLatest[pid])
				}
			}
			if len(predDoms) == 0 {
				continue
			}
			if len(predDoms) == 1 {
				cur = predDoms[0].clone()
				latest = make(map[string]string, len(predLatests[0]))
				for k, v := range predLatests[0] {
					latest[k] = v
				}
			} else {
				// Sound widening join across all reachable predecessors:
				// take max upper bound for edges present in EVERY predecessor.
				cur = joinBoundsDomains(predDoms)
				latest = make(map[string]string)
				for k, v := range predLatests[0] {
					same := true
					for i := 1; i < len(predLatests); i++ {
						if predLatests[i][k] != v {
							same = false
							break
						}
					}
					if same {
						latest[k] = v
					}
				}
			}
		}

		for _, in := range blk.Insts {
			switch in.Kind {
			case IRAssume:
				if in.Cond != nil {
					pos := !strings.HasPrefix(in.Note, "!(")
					assumeExprSSA(cur, in.Cond, latest, lang, src, pos)
				}
			case IRConst:
				latest[in.Dest.OrigName] = in.Dest.Name
				cur.addDiff(in.Dest.Name, boundsZeroNode, in.Imm)
				cur.addDiff(boundsZeroNode, in.Dest.Name, -in.Imm)
			case IRCopy:
				latest[in.Dest.OrigName] = in.Dest.Name
				bound := false
				if len(in.Args) == 1 {
					srcName := in.Args[0]
					if _, hasNode := cur.nodes[srcName]; hasNode || latest[srcName] != "" {
						cur.addDiff(in.Dest.Name, srcName, 0)
						cur.addDiff(srcName, in.Dest.Name, 0)
						if mn, hasMn, mx, hasMx := cur.intervalIdent(srcName); hasMn || hasMx {
							if hasMn {
								if neg, ok := checkedNeg64(mn); ok {
									cur.addDiff(boundsZeroNode, in.Dest.Name, neg)
								}
							}
							if hasMx {
								cur.addDiff(in.Dest.Name, boundsZeroNode, mx)
							}
						}
						bound = true
					}
				}
				if !bound && in.Node != nil {
					if mn, hasMn, mx, hasMx := intervalSSA(cur, in.Node, latest, lang, src); hasMn || hasMx {
						if hasMn {
							if neg, ok := checkedNeg64(mn); ok {
								cur.addDiff(boundsZeroNode, in.Dest.Name, neg)
							}
						}
						if hasMx {
							cur.addDiff(in.Dest.Name, boundsZeroNode, mx)
						}
					}
				}
			case IRAdd:
				latest[in.Dest.OrigName] = in.Dest.Name
				if len(in.Args) >= 1 && in.HasImm {
					cur.addDiff(in.Dest.Name, in.Args[0], in.Imm)
					if neg, ok := checkedNeg64(in.Imm); ok {
						cur.addDiff(in.Args[0], in.Dest.Name, neg)
					}
				}
			case IRSub:
				latest[in.Dest.OrigName] = in.Dest.Name
				if len(in.Args) >= 1 && in.HasImm {
					if neg, ok := checkedNeg64(in.Imm); ok {
						cur.addDiff(in.Dest.Name, in.Args[0], neg)
					}
					cur.addDiff(in.Args[0], in.Dest.Name, in.Imm)
				}
			case IRPhi:
				latest[in.Dest.OrigName] = in.Dest.Name
				if len(predDoms) == 0 || len(in.Args) == 0 {
					continue
				}
				anchors := make([]string, 0, len(sp.params)+1)
				anchors = append(anchors, boundsZeroNode)
				for _, p := range sp.params {
					anchors = append(anchors, p.name)
				}
				for _, anchor := range anchors {
					var maxUpper int64
					haveAllUpper := true
					var maxLower int64
					haveAllLower := true
					for i, arg := range in.Args {
						var pd *boundsDomain
						if len(in.Args) == len(blk.Preds) {
							pd = blockOutDom[blk.Preds[i]]
						}
						if pd == nil {
							for _, cand := range predDoms {
								if _, has := cand.nodes[arg]; has {
									pd = cand
									break
								}
							}
						}
						if pd == nil {
							haveAllUpper = false
							haveAllLower = false
							break
						}
						ub, okU := pd.upperDiff(arg, anchor)
						if !okU {
							haveAllUpper = false
						} else if i == 0 || ub > maxUpper {
							maxUpper = ub
						}
						lb, okL := pd.upperDiff(anchor, arg)
						if !okL {
							haveAllLower = false
						} else if i == 0 || lb > maxLower {
							maxLower = lb
						}
					}
					if haveAllUpper {
						cur.addDiff(in.Dest.Name, anchor, maxUpper)
					}
					if haveAllLower {
						cur.addDiff(anchor, in.Dest.Name, maxLower)
					}
				}
			case IRReturn:
				retDom := cur.clone()
				if in.Node != nil {
					if v, c, ok := extractAffine(in.Node, lang, src); ok {
						if v == "" {
							retDom.addDiff("result", boundsZeroNode, c)
							if neg, okN := checkedNeg64(c); okN {
								retDom.addDiff(boundsZeroNode, "result", neg)
							}
						} else {
							target := v
							if ssa, ok2 := latest[v]; ok2 {
								target = ssa
							} else {
								// Variable has no unambiguous SSA binding; leave result unconstrained.
								target = ""
							}
							if target != "" {
								retDom.addDiff("result", target, c)
								if neg, okN := checkedNeg64(c); okN {
									retDom.addDiff(target, "result", neg)
								}
							}
						}
					} else {
						mn, hasMn, mx, hasMx := intervalSSA(retDom, in.Node, latest, lang, src)
						if hasMn {
							if neg, okN := checkedNeg64(mn); okN {
								retDom.addDiff(boundsZeroNode, "result", neg)
							}
						}
						if hasMx {
							retDom.addDiff("result", boundsZeroNode, mx)
						}
					}
				}
				if sp.retName != "" && sp.retName != "result" {
					retDom.addDiff(sp.retName, "result", 0)
					retDom.addDiff("result", sp.retName, 0)
				}
				st, detail, ce := retDom.checkExpr(ensuresNode, lang, src)
				outcomes = append(outcomes, retOutcome{status: st, detail: detail, ce: ce})
			}
		}

		blockOutDom[blkID] = cur
		cpLatest := make(map[string]string, len(latest))
		for k, v := range latest {
			cpLatest[k] = v
		}
		blockOutLatest[blkID] = cpLatest
	}

	if len(outcomes) == 0 {
		return item, false
	}
	allProved := true
	for _, o := range outcomes {
		if o.status == ProofDisproved {
			item.Status = ProofDisproved
			item.Detail = o.detail
			item.Counterexample = o.ce
			return item, true
		}
		if o.status != ProofProved {
			allProved = false
		}
	}
	if allProved {
		item.Status = ProofProved
		item.Detail = fmt.Sprintf("all %d SSA return path(s) statically proved", len(outcomes))
		return item, true
	}
	item.Status = ProofRuntime
	return item, false
}

func irComputeRPO(fn *IRFunc) []int {
	visited := make(map[int]bool, len(fn.Blocks))
	var post []int
	var dfs func(id int)
	dfs = func(id int) {
		if visited[id] || id < 0 || id >= len(fn.Blocks) {
			return
		}
		visited[id] = true
		for _, succ := range fn.Blocks[id].Succs {
			dfs(succ)
		}
		post = append(post, id)
	}
	dfs(fn.Entry)
	for i, j := 0, len(post)-1; i < j; i, j = i+1, j-1 {
		post[i], post[j] = post[j], post[i]
	}
	return post
}

// joinBoundsDomains computes a sound widening join across all predecessor domains:
// an edge (u -> v) is retained ONLY if present in ALL predecessors, with weight max(w_i).
func joinBoundsDomains(preds []*boundsDomain) *boundsDomain {
	out := newBoundsDomain()
	if len(preds) == 0 {
		return out
	}
	for _, pd := range preds {
		pd.ensureClosed()
	}
	first := preds[0]
	for uName, uID := range first.nodes {
		for vName, vID := range first.nodes {
			if uID == vID {
				continue
			}
			if uID >= len(first.dist) || vID >= len(first.dist[uID]) {
				continue
			}
			maxW := first.dist[uID][vID]
			if maxW >= boundsInf/4 {
				continue
			}
			allHave := true
			for i := 1; i < len(preds); i++ {
				w, ok := preds[i].upperDiff(uName, vName)
				if !ok {
					allHave = false
					break
				}
				if w > maxW {
					maxW = w
				}
			}
			if allHave {
				out.addDiff(uName, vName, maxW)
			}
		}
	}
	// Intersect constant disequalities.
	for name, cset := range first.neqs {
		for c := range cset {
			allHave := true
			for i := 1; i < len(preds); i++ {
				if preds[i].neqs[name] == nil || !preds[i].neqs[name][c] {
					allHave = false
					break
				}
			}
			if allHave {
				out.addNeqConst(name, c)
			}
		}
	}
	// Intersect variable disequalities.
	for pair := range first.neqVar {
		allHave := true
		for i := 1; i < len(preds); i++ {
			if !preds[i].neqVar[pair] {
				allHave = false
				break
			}
		}
		if allHave {
			out.neqVar[pair] = true
		}
	}
	return out
}

func resolveSSAName(name string, latest map[string]string) string {
	if ssa, ok := latest[name]; ok && ssa != "" {
		return ssa
	}
	return name
}

func assumeExprSSA(d *boundsDomain, n *gotreesitter.Node, latest map[string]string, lang *gotreesitter.Language, src []byte, positive bool) {
	if n == nil || d == nil {
		return
	}
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "!" {
			assumeExprSSA(d, n.ChildByFieldName("operand", lang), latest, lang, src, !positive)
		}
	case "binary_expression":
		opNode := n.ChildByFieldName("operator", lang)
		if opNode == nil {
			return
		}
		op := string(src[opNode.StartByte():opNode.EndByte()])
		left := n.ChildByFieldName("left", lang)
		right := n.ChildByFieldName("right", lang)
		if op == "&&" && positive {
			assumeExprSSA(d, left, latest, lang, src, true)
			assumeExprSSA(d, right, latest, lang, src, true)
			return
		}
		if op == "||" && !positive {
			assumeExprSSA(d, left, latest, lang, src, false)
			assumeExprSSA(d, right, latest, lang, src, false)
			return
		}
		if !positive {
			op = negateRelOp(op)
		}
		v1, c1, ok1 := extractAffine(left, lang, src)
		v2, c2, ok2 := extractAffine(right, lang, src)
		if !ok1 || !ok2 {
			return
		}
		u := boundsZeroNode
		if v1 != "" {
			u = resolveSSAName(v1, latest)
		}
		v := boundsZeroNode
		if v2 != "" {
			v = resolveSSAName(v2, latest)
		}
		rhs, ok := checkedSub64(c2, c1)
		if !ok {
			return
		}
		switch op {
		case "<=":
			d.addDiff(u, v, rhs)
		case "<":
			if r, ok := checkedSub64(rhs, 1); ok {
				d.addDiff(u, v, r)
			}
		case ">=":
			if r, ok := checkedNeg64(rhs); ok {
				d.addDiff(v, u, r)
			}
		case ">":
			if nr, ok := checkedNeg64(rhs); ok {
				if r, ok2 := checkedSub64(nr, 1); ok2 {
					d.addDiff(v, u, r)
				}
			}
		case "==":
			if nr, ok := checkedNeg64(rhs); ok {
				d.addDiff(u, v, rhs)
				d.addDiff(v, u, nr)
			}
		case "!=":
			if v2 == "" {
				d.addNeqConst(u, rhs)
			} else if v1 == "" {
				if nr, ok := checkedNeg64(rhs); ok {
					d.addNeqConst(v, nr)
				}
			} else if c1 == c2 {
				d.addNeqVar(u, v)
			}
		}
	}
}

func intervalSSA(d *boundsDomain, n *gotreesitter.Node, latest map[string]string, lang *gotreesitter.Language, src []byte) (int64, bool, int64, bool) {
	if n == nil || d == nil {
		return 0, false, 0, false
	}
	n = unwrapParensNode(n, lang)
	if n.Type(lang) == "identifier" {
		name := resolveSSAName(string(src[n.StartByte():n.EndByte()]), latest)
		return d.intervalIdent(name)
	}
	return d.interval(n, lang, src)
}

func (d *boundsDomain) intervalIdent(name string) (int64, bool, int64, bool) {
	if d == nil {
		return 0, false, 0, false
	}
	var mn, mx int64
	hasMn, hasMx := false, false
	if lb, ok := d.upperDiff(boundsZeroNode, name); ok {
		mn = -lb
		hasMn = true
	}
	if ub, ok := d.upperDiff(name, boundsZeroNode); ok {
		mx = ub
		hasMx = true
	}
	return mn, hasMn, mx, hasMx
}
