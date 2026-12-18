package ferrouswheel

import (
	"fmt"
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
	Name          string
	Params        []proofParam
	RetName       string
	RetType       string
	Blocks        []*IRBlock
	Entry         int
	Pure          bool
	HasLoops      bool
	HasRecursion  bool
	Decreases     *gotreesitter.Node
	DecreasesLine int
	DecreasesCol  int
	// internal metadata for loop/termination verification
	loopMeta map[int]irLoopMeta
	recCalls []irRecCall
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
	path []*gotreesitter.Node // branch assumptions guarding the call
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
	var scanRecCalls func(n *gotreesitter.Node, guards []*gotreesitter.Node)
	scanRecCalls = func(n *gotreesitter.Node, guards []*gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "call_expression" {
			fNode := n.ChildByFieldName("function", lang)
			aNode := n.ChildByFieldName("arguments", lang)
			if fNode != nil && irText(fNode, src) == calleeName {
				fn.HasRecursion = true
				pt := n.StartPoint()
				var args []*gotreesitter.Node
				if aNode != nil {
					args = collectArgNodes(aNode)
				}
				cp := make([]*gotreesitter.Node, len(guards))
				copy(cp, guards)
				fn.recCalls = append(fn.recCalls, irRecCall{
					node: n,
					args: args,
					line: int(pt.Row) + 1,
					col:  int(pt.Column) + 1,
					path: cp,
				})
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			scanRecCalls(n.NamedChild(i), guards)
		}
	}

	emitAssign := func(blk *IRBlock, env map[string]IRVal, name string, rhs *gotreesitter.Node, node *gotreesitter.Node) {
		if name == "" {
			return
		}
		pt := node.StartPoint()
		val := fresh(name)
		kind := IRCopy
		var args []string
		var imm int64
		hasImm := false
		if v, c, ok := extractAffine(rhs, lang, src); ok {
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
					args = []string{srcVal, fmt.Sprintf("%d", -c)}
					imm = -c
					hasImm = true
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

	var lowerBlock func(cur *IRBlock, env map[string]IRVal, node *gotreesitter.Node, guards []*gotreesitter.Node) (*IRBlock, map[string]IRVal, bool)
	lowerBlock = func(cur *IRBlock, env map[string]IRVal, node *gotreesitter.Node, guards []*gotreesitter.Node) (*IRBlock, map[string]IRVal, bool) {
		if node == nil {
			return cur, env, false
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

		stmts := irFirstStmtList(node, lang)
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
					emitAssign(cur, env, irText(nn, src), vn, st)
				}
			case "short_var_declaration", "assignment_statement":
				left := irExtractFirstExpr(st.ChildByFieldName("left", lang), lang)
				right := irExtractFirstExpr(st.ChildByFieldName("right", lang), lang)
				if right != nil {
					scanRecCalls(right, guards)
				}
				if left != nil && right != nil && left.Type(lang) == "identifier" {
					emitAssign(cur, env, irText(left, src), right, st)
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
				failBlk.Insts = append(failBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: "!( " + irText(cond, src) + " )"})
				failGuards := append(append([]*gotreesitter.Node(nil), guards...), cond)
				lowerBlock(failBlk, failEnv, body, failGuards)

				okBlk.Insts = append(okBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: irText(cond, src)})
				guards = append(append([]*gotreesitter.Node(nil), guards...), cond)
				cur = okBlk
			case "if_statement":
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
				thenEnd, thenOutEnv, thenTerm := lowerBlock(thenBlk, thenEnv, cons, append(append([]*gotreesitter.Node(nil), guards...), cond))
				if !thenTerm {
					irConnect(thenEnd, joinBlk)
				}

				elseEnv := irCopyEnv(env)
				var elseEnd *IRBlock = elseBlk
				var elseOutEnv map[string]IRVal = elseEnv
				elseTerm := false
				if alt != nil {
					elseBlk.Insts = append(elseBlk.Insts, IRInst{Kind: IRAssume, Cond: cond, Note: "!(" + irText(cond, src) + ")"})
					if alt.Type(lang) == "if_statement" {
						// Lower chained else-if inside elseBlk.
						elseEnd, elseOutEnv, elseTerm = lowerBlock(elseBlk, elseEnv, alt, guards)
					} else {
						elseEnd, elseOutEnv, elseTerm = lowerBlock(elseBlk, elseEnv, alt, guards)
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
					for name, tv := range thenOutEnv {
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
				} else {
					nextEnv = elseOutEnv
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
					opTxt := irText(iterNode, src)
					meta.inclusive = strings.Contains(opTxt, "..=")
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
					if init := ch.ChildByFieldName("initializer", lang); init != nil && init.Type(lang) == "short_var_declaration" {
						lhs := irExtractFirstExpr(init.ChildByFieldName("left", lang), lang)
						rhs := irExtractFirstExpr(init.ChildByFieldName("right", lang), lang)
						if lhs != nil && rhs != nil {
							meta.loopVar = irText(lhs, src)
							meta.startExpr = rhs
						}
					}
					if cond := ch.ChildByFieldName("condition", lang); cond != nil && cond.Type(lang) == "binary_expression" {
						op := irText(cond.ChildByFieldName("operator", lang), src)
						if op == "<" || op == "<=" {
							meta.endExpr = cond.ChildByFieldName("right", lang)
							meta.inclusive = op == "<="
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
				cur = exitBlk
			default:
				scanRecCalls(st, guards)
				if isLast {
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
	if meta.loopVar != "" && meta.startExpr != nil {
		irAssumeAffine(entryDom, meta.loopVar, meta.startExpr, lang, src)
	}
	bodyDom = entryDom.clone()
	if meta.loopVar != "" && meta.startExpr != nil {
		if sv, sc, ok := extractAffine(meta.startExpr, lang, src); ok {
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
	return entryDom, bodyDom
}

// VerifyIRFunction checks loop invariants and recursive termination (decreases) clauses via boundsDomain.
func VerifyIRFunction(fn *IRFunc, sp *fnContractSpec, lang *gotreesitter.Language, src []byte) []ProofItem {
	if fn == nil || sp == nil || lang == nil {
		return nil
	}
	var out []ProofItem

	// 1. Loop invariants
	for blkID, meta := range fn.loopMeta {
		_ = blkID
		if len(meta.invs) == 0 {
			continue
		}
		entryDom, bodyDom := irBuildLoopDomain(sp, meta, lang, src)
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
	if fn.Decreases != nil && fn.HasRecursion {
		it := ProofItem{
			Kind:   "termination",
			Name:   fn.Name,
			Line:   fn.DecreasesLine,
			Col:    fn.DecreasesCol,
			Goal:   irText(fn.Decreases, src),
			Tactic: "decreases",
		}
		mv, mc, mOK := extractAffine(fn.Decreases, lang, src)
		if !mOK || mv == "" {
			it.Status = ProofRuntime
			it.Detail = "non-affine decreases measure"
			out = append(out, it)
			return out
		}

		// Measure must be non-negative under preconditions.
		base := newBoundsDomain()
		for _, req := range sp.requires {
			base.assumeExpr(req, lang, src, true)
		}
		mMin, hasMin, _, _ := base.interval(fn.Decreases, lang, src)
		if hasMin && mMin < 0 {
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

		allDecreased := true
		for _, rc := range fn.recCalls {
			if paramIdx >= len(rc.args) {
				allDecreased = false
				continue
			}
			arg := rc.args[paramIdx]
			if arg != nil && arg.Type(lang) == "named_argument" {
				arg = arg.ChildByFieldName("value", lang)
			}
			av, ac, aOK := extractAffine(arg, lang, src)
			if !aOK || av != mv {
				allDecreased = false
				continue
			}
			// Measure(arg) = (mv + ac) + mc = mv + (ac + mc)
			// Measure(param) = mv + mc
			// Strictly decreasing iff ac < 0!
			if ac >= 0 {
				it.Status = ProofDisproved
				it.Detail = fmt.Sprintf("recursive call at line %d does not strictly decrease %s (delta=%+d)", rc.line, mv, ac)
				it.Counterexample = fmt.Sprintf("%s -> %s", mv, irText(arg, src))
				out = append(out, it)
				return out
			}
			_ = mc
		}
		if allDecreased && len(fn.recCalls) > 0 {
			it.Status = ProofProved
			if hasMin && mMin >= 0 {
				it.Detail = fmt.Sprintf("measure %s >= %d and strictly decreases across %d recursive call(s)", irText(fn.Decreases, src), mMin, len(fn.recCalls))
			} else {
				it.Detail = fmt.Sprintf("measure %s strictly decreases across %d recursive call(s)", irText(fn.Decreases, src), len(fn.recCalls))
			}
		} else {
			it.Status = ProofRuntime
			it.Detail = "could not statically prove strict decrease for all recursive calls"
		}
		out = append(out, it)
	}

	return out
}

// VerifyFnEnsuresViaIR checks an ensures clause across SSA-versioned CFG paths.
// It resolves multi-branch variable reassignments (phi nodes) that direct CST walking misses.
func VerifyFnEnsuresViaIR(sp *fnContractSpec, ensuresNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (ProofItem, bool) {
	if sp == nil || ensuresNode == nil || sp.body == nil || lang == nil {
		return ProofItem{}, false
	}
	fn, err := LowerFnToIR(sp, lang, src)
	if err != nil {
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

	// Propagate SSA-versioned bounds domains along the CFG DAG.
	// Store per-block entry domains; on join blocks, intersect lower/upper facts relative to params/zero.
	blockDom := make(map[int]*boundsDomain, len(fn.Blocks))
	entryDom := newBoundsDomain()
	for _, req := range sp.requires {
		entryDom.assumeExpr(req, lang, src, true)
	}
	blockDom[0] = entryDom

	type retOutcome struct {
		status ProofStatus
		detail string
		ce     string
	}
	var outcomes []retOutcome

	// Track per-block SSA env of latest version per original variable name.
	ssaToOrig := make(map[string]string)
	for _, blk := range fn.Blocks {
		dom, ok := blockDom[blk.ID]
		if !ok {
			continue
		}
		cur := dom.clone()
		// Seed parameter aliases: x -> x_0
		if blk.ID == 0 {
			for _, p := range sp.params {
				for _, in := range blk.Insts {
					_ = in
				}
				ssaName := p.name + "_0"
				ssaToOrig[ssaName] = p.name
				cur.addDiff(ssaName, p.name, 0)
				cur.addDiff(p.name, ssaName, 0)
			}
		}

		// Latest orig->ssa map for expression evaluation at return.
		latest := make(map[string]string)
		for ssa, orig := range ssaToOrig {
			latest[orig] = ssa
		}

		for _, in := range blk.Insts {
			switch in.Kind {
			case IRAssume:
				if in.Cond != nil {
					if strings.HasPrefix(in.Note, "!(") {
						cur.assumeExpr(in.Cond, lang, src, false)
					} else {
						cur.assumeExpr(in.Cond, lang, src, true)
					}
				}
			case IRConst:
				ssaToOrig[in.Dest.Name] = in.Dest.OrigName
				latest[in.Dest.OrigName] = in.Dest.Name
				cur.addDiff(in.Dest.Name, boundsZeroNode, in.Imm)
				cur.addDiff(boundsZeroNode, in.Dest.Name, -in.Imm)
				// Also update orig name bound inside this path block.
				cur.addDiff(in.Dest.OrigName, boundsZeroNode, in.Imm)
				cur.addDiff(boundsZeroNode, in.Dest.OrigName, -in.Imm)
			case IRCopy:
				ssaToOrig[in.Dest.Name] = in.Dest.OrigName
				latest[in.Dest.OrigName] = in.Dest.Name
				if len(in.Args) == 1 {
					srcName := in.Args[0]
					cur.addDiff(in.Dest.Name, srcName, 0)
					cur.addDiff(srcName, in.Dest.Name, 0)
					if mn, hasMn, mx, hasMx := cur.intervalIdent(srcName); hasMn || hasMx {
						if hasMn {
							cur.addDiff(boundsZeroNode, in.Dest.Name, -mn)
						}
						if hasMx {
							cur.addDiff(in.Dest.Name, boundsZeroNode, mx)
						}
					}
				}
			case IRAdd:
				ssaToOrig[in.Dest.Name] = in.Dest.OrigName
				latest[in.Dest.OrigName] = in.Dest.Name
				if len(in.Args) >= 1 && in.HasImm {
					cur.addDiff(in.Dest.Name, in.Args[0], in.Imm)
					cur.addDiff(in.Args[0], in.Dest.Name, -in.Imm)
				}
			case IRSub:
				ssaToOrig[in.Dest.Name] = in.Dest.OrigName
				latest[in.Dest.OrigName] = in.Dest.Name
				if len(in.Args) >= 1 && in.HasImm {
					cur.addDiff(in.Dest.Name, in.Args[0], -in.Imm)
					cur.addDiff(in.Args[0], in.Dest.Name, in.Imm)
				}
			case IRPhi:
				ssaToOrig[in.Dest.Name] = in.Dest.OrigName
				latest[in.Dest.OrigName] = in.Dest.Name
				// Compute tightest common difference bounds across phi inputs against all anchor nodes (zero + params).
				anchors := make([]string, 0, len(sp.params)+1)
				anchors = append(anchors, boundsZeroNode)
				for _, p := range sp.params {
					anchors = append(anchors, p.name)
				}
				for _, anchor := range anchors {
					// dest - anchor <= max_i(arg_i - anchor)
					var maxUpper int64
					haveAllUpper := len(in.Args) > 0
					var maxLower int64
					haveAllLower := len(in.Args) > 0
					for i, arg := range in.Args {
						ub, okU := cur.upperDiff(arg, anchor)
						if !okU {
							haveAllUpper = false
						} else if i == 0 || ub > maxUpper {
							maxUpper = ub
						}
						lb, okL := cur.upperDiff(anchor, arg)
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
							retDom.addDiff(boundsZeroNode, "result", -c)
						} else {
							target := v
							if ssa, ok2 := latest[v]; ok2 {
								target = ssa
							}
							retDom.addDiff("result", target, c)
							retDom.addDiff(target, "result", -c)
						}
					} else {
						mn, hasMn, mx, hasMx := retDom.interval(in.Node, lang, src)
						if hasMn {
							retDom.addDiff(boundsZeroNode, "result", -mn)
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

		// Propagate to successors (joining domains by keeping facts common to all incoming predecessors).
		for _, succID := range blk.Succs {
			existing, seen := blockDom[succID]
			if !seen {
				blockDom[succID] = cur.clone()
			} else {
				// Merge SSA facts: keep every pair (u, v) using max weight across branches so phi nodes can read them.
				// Note: distinct SSA names never conflict across branches!
				cur.ensureClosed()
				for name := range cur.nodes {
					if _, has := existing.nodes[name]; !has && strings.Contains(name, "_") {
						existing.node(name)
					}
				}
				for uName, uID := range cur.nodes {
					if !strings.Contains(uName, "_") {
						continue
					}
					for vName, vID := range cur.nodes {
						if uID == vID {
							continue
						}
						if uID < len(cur.dist) && vID < len(cur.dist[uID]) {
							if w := cur.dist[uID][vID]; w < boundsInf/2 {
								existing.addDiff(uName, vName, w)
							}
						}
					}
				}
				existing.closed = false
			}
		}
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
