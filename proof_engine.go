package ferrouswheel

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

type ProofStatus string

const (
	ProofProved    ProofStatus = "proved"
	ProofBounded   ProofStatus = "bounded"
	ProofRuntime   ProofStatus = "runtime"
	ProofDisproved ProofStatus = "disproved"
	ProofSkipped   ProofStatus = "skipped"
)

type ProofItem struct {
	Kind           string      `json:"kind"`
	Name           string      `json:"name"`
	Line           int         `json:"line"`
	Col            int         `json:"col"`
	Goal           string      `json:"goal,omitempty"`
	Status         ProofStatus `json:"status"`
	Tactic         string      `json:"tactic,omitempty"`
	Detail         string      `json:"detail,omitempty"`
	Counterexample string      `json:"counterexample,omitempty"`
	StartByte      uint32      `json:"startByte,omitempty"`
	EndByte        uint32      `json:"endByte,omitempty"`
}

type ProofReport struct {
	Items          []ProofItem          `json:"items"`
	ErasedRequires map[string]bool      `json:"erasedRequires,omitempty"`
	OverflowMode   string               `json:"overflowMode,omitempty"`
	OverflowRisks  []OverflowObligation `json:"overflowRisks,omitempty"`
	TCB            *TCBReport           `json:"tcb,omitempty"`
}

func (r *ProofReport) CanEraseRequires(fnName string) bool {
	return r != nil && r.ErasedRequires[fnName]
}

type VerifyOptions struct {
	Strict        bool
	ProverCmd     string
	OverflowMode  string
	OverflowCheck bool
}

func (r *ProofReport) HasFailures() bool {
	if r == nil {
		return false
	}
	for _, it := range r.Items {
		if it.Status == ProofDisproved {
			return true
		}
	}
	return false
}

func (r *ProofReport) HasUnproven() bool {
	if r == nil {
		return false
	}
	for _, it := range r.Items {
		if it.Status == ProofDisproved || it.Status == ProofRuntime || it.Status == ProofSkipped || it.Status == ProofBounded {
			return true
		}
	}
	return false
}

func (r *ProofReport) FirstFailure() (ProofItem, bool) {
	if r == nil {
		return ProofItem{}, false
	}
	for _, it := range r.Items {
		if it.Status == ProofDisproved {
			return it, true
		}
	}
	return ProofItem{}, false
}

func (r *ProofReport) FindByLine(line int) []ProofItem {
	if r == nil {
		return nil
	}
	var out []ProofItem
	for _, it := range r.Items {
		if it.Line == line {
			out = append(out, it)
		}
	}
	return out
}

func (r *ProofReport) FormatSummary() string {
	if r == nil || len(r.Items) == 0 {
		return "no theorems or contracts found"
	}
	var b strings.Builder
	proved, bounded, runtimeCnt, disproved, skipped := 0, 0, 0, 0, 0
	for _, it := range r.Items {
		switch it.Status {
		case ProofProved:
			proved++
		case ProofBounded:
			bounded++
		case ProofRuntime:
			runtimeCnt++
		case ProofDisproved:
			disproved++
		case ProofSkipped:
			skipped++
		}
		icon := "✓"
		switch it.Status {
		case ProofBounded:
			icon = "≈"
		case ProofRuntime:
			icon = "~"
		case ProofDisproved:
			icon = "✗"
		case ProofSkipped:
			icon = "?"
		}
		fmt.Fprintf(&b, "%s line %d: [%s] %s: %s (%s", icon, it.Line, it.Kind, it.Name, it.Status, it.Tactic)
		if it.Detail != "" {
			fmt.Fprintf(&b, ": %s", it.Detail)
		}
		b.WriteString(")")
		if it.Counterexample != "" {
			fmt.Fprintf(&b, " | counterexample: %s", it.Counterexample)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "summary: %d proved, %d bounded, %d runtime-guarded, %d disproved, %d skipped\n", proved, bounded, runtimeCnt, disproved, skipped)
	return b.String()
}

func (r *ProofReport) FormatHoverForLine(line int) string {
	items := r.FindByLine(line)
	if len(items) == 0 {
		return ""
	}
	var lines []string
	for _, it := range items {
		badge := "`✓ proved`"
		switch it.Status {
		case ProofBounded:
			badge = "`≈ bounded-tested`"
		case ProofRuntime:
			badge = "`⚠ runtime-checked`"
		case ProofDisproved:
			badge = "`✗ disproved`"
		case ProofSkipped:
			badge = "`○ skipped`"
		}
		lineStr := fmt.Sprintf("- **%s** `%s` — %s (%s)", it.Kind, it.Name, badge, it.Tactic)
		if it.Detail != "" {
			lineStr += " — " + it.Detail
		}
		if it.Counterexample != "" {
			lineStr += fmt.Sprintf("\n  - Counterexample: `%s`", it.Counterexample)
		}
		lines = append(lines, lineStr)
	}
	return "### Verification\n" + strings.Join(lines, "\n")
}

// VerifySource parses FW source and runs all proof tactics, contract checks,
// struct invariant checks, call-site obligation checks, and deadlock analysis.
func VerifySource(source []byte, opts VerifyOptions) (*ProofReport, error) {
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
	if root.HasError() {
		return nil, newParseErrorsError(root, lang, source, "")
	}
	var env *TypeEnv
	if collected, collectErr := collectTypes(source); collectErr == nil {
		env = collected
	}
	return verifyParsedSource(root, lang, source, env, opts), nil
}

func hasVerificationTargets(root *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if root == nil || lang == nil {
		return false
	}
	for _, nt := range []string{"theorem_declaration", "fn_contract", "struct_invariant", "requires_clause", "ensures_clause", "decreases_clause", "loop_invariant_clause", "invariant_statement"} {
		if nodeTreeContainsType(root, lang, nt) {
			return true
		}
	}
	return checkStructWhereOrMultiLocked(root, lang)
}

func checkStructWhereOrMultiLocked(root *gotreesitter.Node, lang *gotreesitter.Language) bool {
	foundWhere := false
	lockedCount := 0
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || foundWhere {
			return
		}
		switch n.Type(lang) {
		case "struct_field_decl":
			if n.ChildByFieldName("where", lang) != nil {
				foundWhere = true
				return
			}
		case "fn_declaration":
			if n.ChildByFieldName("locked", lang) != nil {
				lockedCount++
			}
		case "impl_block":
			if n.ChildByFieldName("locked", lang) != nil {
				lockedCount++
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return foundWhere || lockedCount >= 2
}

type proofParam struct {
	name string
	typ  string
}

type fnContractSpec struct {
	name     string
	node     *gotreesitter.Node
	params   []proofParam
	retType  string
	retName  string
	requires []*gotreesitter.Node
	ensures  []*gotreesitter.Node
	body     *gotreesitter.Node
}

type structRefinementSpec struct {
	name        string
	node        *gotreesitter.Node
	fields      map[string]string
	fieldWheres []*gotreesitter.Node
	invariants  []*gotreesitter.Node
}

type theoremSpec struct {
	name     string
	node     *gotreesitter.Node
	params   []proofParam
	requires []*gotreesitter.Node
	goal     *gotreesitter.Node
	tactic   string
}

func verifyParsedSource(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, env *TypeEnv, opts VerifyOptions) *ProofReport {
	report := &ProofReport{}
	if root == nil || lang == nil {
		return report
	}

	fnContracts := make(map[string]*fnContractSpec)
	pureFuncs := make(map[string]*fnContractSpec)
	structs := make(map[string]*structRefinementSpec)

	var collect func(n *gotreesitter.Node, implType string)
	collect = func(n *gotreesitter.Node, implType string) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "struct_declaration":
			nameNode := n.ChildByFieldName("name", lang)
			if nameNode != nil {
				sname := string(src[nameNode.StartByte():nameNode.EndByte()])
				sp := &structRefinementSpec{
					name:   sname,
					node:   n,
					fields: make(map[string]string),
				}
				for i := 0; i < int(n.NamedChildCount()); i++ {
					ch := n.NamedChild(i)
					if ch == nil {
						continue
					}
					switch ch.Type(lang) {
					case "struct_field_decl":
						fn := ch.ChildByFieldName("name", lang)
						ft := ch.ChildByFieldName("type", lang)
						if fn != nil && ft != nil {
							sp.fields[string(src[fn.StartByte():fn.EndByte()])] = string(src[ft.StartByte():ft.EndByte()])
						}
						if wn := ch.ChildByFieldName("where", lang); wn != nil {
							sp.fieldWheres = append(sp.fieldWheres, wn)
						}
					case "struct_invariant":
						if cn := ch.ChildByFieldName("cond", lang); cn != nil {
							sp.invariants = append(sp.invariants, cn)
						}
					}
				}
				structs[sname] = sp
			}
		case "impl_block":
			nextImpl := implType
			if tn := n.ChildByFieldName("type", lang); tn != nil {
				nextImpl = string(src[tn.StartByte():tn.EndByte()])
			}
			for _, item := range implBodyItems(n, lang) {
				collect(item, nextImpl)
			}
			return
		case "fn_declaration":
			nn := n.ChildByFieldName("name", lang)
			if nn == nil {
				break
			}
			fname := string(src[nn.StartByte():nn.EndByte()])
			key := fname
			if implType != "" {
				key = implType + "." + fname
			}
			sp := &fnContractSpec{
				name:   key,
				node:   n,
				params: extractProofParams(n.ChildByFieldName("parameters", lang), lang, src),
				body:   n.ChildByFieldName("body", lang),
			}
			if rn := n.ChildByFieldName("result", lang); rn != nil {
				sp.retType = strings.TrimSpace(string(src[rn.StartByte():rn.EndByte()]))
			}
			sp.retName = extractFirstReturnName(n, lang, src)
			if cn := n.ChildByFieldName("contract", lang); cn != nil {
				for i := 0; i < int(cn.NamedChildCount()); i++ {
					cl := cn.NamedChild(i)
					if cl == nil {
						continue
					}
					cond := cl.ChildByFieldName("cond", lang)
					if cond == nil {
						continue
					}
					switch cl.Type(lang) {
					case "requires_clause":
						sp.requires = append(sp.requires, cond)
					case "ensures_clause":
						sp.ensures = append(sp.ensures, cond)
					}
				}
			}
			pureFuncs[key] = sp
			if implType == "" {
				pureFuncs[fname] = sp
			}
			if len(sp.requires) > 0 || len(sp.ensures) > 0 {
				fnContracts[key] = sp
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collect(n.NamedChild(i), implType)
		}
	}
	collect(root, "")

	// 1. Verify all theorem declarations
	var verifyTheorems func(n *gotreesitter.Node)
	verifyTheorems = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "theorem_declaration" {
			th := parseTheoremSpec(n, lang, src)
			report.Items = append(report.Items, verifyTheorem(th, pureFuncs, lang, src, opts))
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			verifyTheorems(n.NamedChild(i))
		}
	}
	verifyTheorems(root)

	// 2. Verify function `ensures` contracts across body paths
	mode := OverflowUnboundedZ
	if m, err := NormalizeOverflowMode(opts.OverflowMode); err == nil {
		mode = m
	}
	report.OverflowMode = string(mode)

	var sortedFns []*fnContractSpec
	for _, sp := range fnContracts {
		sortedFns = append(sortedFns, sp)
	}
	// Also include functions with decreases_clause or loop invariants even without requires/ensures.
	seenIR := make(map[string]bool, len(fnContracts))
	for _, sp := range sortedFns {
		seenIR[sp.name] = true
	}
	var irExtra []*fnContractSpec
	for key, sp := range pureFuncs {
		if seenIR[sp.name] || sp.body == nil {
			continue
		}
		if key != sp.name {
			continue
		}
		hasDec := sp.node != nil && nodeTreeContainsType(sp.node.ChildByFieldName("contract", lang), lang, "decreases_clause")
		hasInv := nodeTreeContainsType(sp.body, lang, "loop_invariant_clause") || nodeTreeContainsType(sp.body, lang, "invariant_statement")
		if hasDec || hasInv {
			seenIR[sp.name] = true
			irExtra = append(irExtra, sp)
		}
	}
	sort.Slice(sortedFns, func(i, j int) bool {
		return sortedFns[i].node.StartByte() < sortedFns[j].node.StartByte()
	})
	sort.Slice(irExtra, func(i, j int) bool {
		return irExtra[i].node.StartByte() < irExtra[j].node.StartByte()
	})

	for _, sp := range sortedFns {
		for _, ens := range sp.ensures {
			it := verifyFnEnsures(sp, ens, pureFuncs, lang, src)
			if it.Status == ProofRuntime {
				if irIt, ok := VerifyFnEnsuresViaIR(sp, ens, lang, src); ok && irIt.Status != ProofRuntime {
					it = irIt
				}
			}
			report.Items = append(report.Items, it)
		}
	}

	// 2b. Verify SSA IR loop invariants & recursive termination (`decreases`)
	for _, sp := range append(append([]*fnContractSpec(nil), sortedFns...), irExtra...) {
		hasDec := sp.node != nil && nodeTreeContainsType(sp.node.ChildByFieldName("contract", lang), lang, "decreases_clause")
		hasInv := sp.body != nil && (nodeTreeContainsType(sp.body, lang, "loop_invariant_clause") || nodeTreeContainsType(sp.body, lang, "invariant_statement"))
		if !hasDec && !hasInv {
			continue
		}
		if irFn, err := LowerFnToIR(sp, lang, src); err == nil {
			report.Items = append(report.Items, VerifyIRFunction(irFn, sp, lang, src)...)
		}
	}

	// 2c. Machine-integer overflow checking across contract functions
	for _, sp := range sortedFns {
		obs := CheckFnOverflow(sp, lang, src)
		for _, ob := range obs {
			if ob.ProvenNoOverflow {
				continue
			}
			report.OverflowRisks = append(report.OverflowRisks, ob)
			if mode == OverflowBV64 || mode == OverflowChecked || opts.OverflowCheck {
				st := ProofBounded
				detail := fmt.Sprintf("unverified %s overflow under %s (%s)", ob.Type, mode, ob.SideCondition)
				if mode == OverflowChecked {
					if ob.Counterexample != "" {
						st = ProofDisproved
					} else {
						st = ProofRuntime
					}
					detail = fmt.Sprintf("potential %s overflow (%s)", ob.Type, ob.SideCondition)
				}
				report.Items = append(report.Items, ProofItem{
					Kind:           "overflow",
					Name:           sp.name,
					Line:           ob.Line,
					Col:            ob.Col,
					Goal:           ob.Expr,
					Status:         st,
					Tactic:         string(mode),
					Detail:         detail,
					Counterexample: ob.Counterexample,
				})
			}
		}
	}

	// 3. Verify call sites against `requires` contracts & struct composite literals against `where`/`invariant`
	verifyCallAndStructSites(root, lang, src, fnContracts, structs, report)

	// 4. Inter-procedural locked deadlock-freedom analysis
	if dlItems := verifyLockOrdering(root, lang, src); len(dlItems) > 0 {
		report.Items = append(report.Items, dlItems...)
	}

	// 5. Build unified TCB / explicit assumptions report
	if tcb, err := BuildTCBReport(src, report, string(mode), len(report.OverflowRisks)); err == nil {
		report.TCB = tcb
	}

	return report
}

func extractProofParams(paramList *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []proofParam {
	if paramList == nil {
		return nil
	}
	text := func(n *gotreesitter.Node) string {
		return string(src[n.StartByte():n.EndByte()])
	}
	var params []proofParam
	for i := 0; i < int(paramList.NamedChildCount()); i++ {
		child := paramList.NamedChild(i)
		if child == nil {
			continue
		}
		if child.Type(lang) == "fn_parameter" && child.NamedChildCount() > 0 {
			child = child.NamedChild(0)
		}
		switch child.Type(lang) {
		case "fn_typed_param":
			nn := child.ChildByFieldName("name", lang)
			tn := child.ChildByFieldName("type", lang)
			if nn != nil && tn != nil {
				params = append(params, proofParam{name: text(nn), typ: strings.TrimSpace(text(tn))})
			}
		case "fn_go_param":
			for j := 0; j < int(child.NamedChildCount()); j++ {
				gc := child.NamedChild(j)
				if gc != nil && gc.Type(lang) == "parameter_declaration" {
					tn := gc.ChildByFieldName("type", lang)
					typStr := ""
					if tn != nil {
						typStr = strings.TrimSpace(text(tn))
					}
					for k := 0; k < int(gc.ChildCount()); k++ {
						if gc.FieldNameForChild(k, lang) == "name" {
							if nm := gc.Child(k); nm != nil {
								params = append(params, proofParam{name: text(nm), typ: typStr})
							}
						}
					}
				}
			}
		case "parameter_declaration":
			tn := child.ChildByFieldName("type", lang)
			typStr := ""
			if tn != nil {
				typStr = strings.TrimSpace(text(tn))
			}
			hasName := false
			for k := 0; k < int(child.ChildCount()); k++ {
				if child.FieldNameForChild(k, lang) == "name" {
					hasName = true
					if nm := child.Child(k); nm != nil {
						params = append(params, proofParam{name: text(nm), typ: typStr})
					}
				}
			}
			if !hasName && (typStr == "self" || typStr == "*self") {
				continue
			}
		}
	}
	return params
}

func parseTheoremSpec(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) theoremSpec {
	text := func(nd *gotreesitter.Node) string {
		if nd == nil {
			return ""
		}
		return string(src[nd.StartByte():nd.EndByte()])
	}
	th := theoremSpec{
		name:   text(n.ChildByFieldName("name", lang)),
		node:   n,
		params: extractProofParams(n.ChildByFieldName("parameters", lang), lang, src),
		goal:   n.ChildByFieldName("goal", lang),
		tactic: "auto",
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		ch := n.NamedChild(i)
		if ch != nil && ch.Type(lang) == "requires_clause" {
			if c := ch.ChildByFieldName("cond", lang); c != nil {
				th.requires = append(th.requires, c)
			}
		}
	}
	if tn := n.ChildByFieldName("tactic", lang); tn != nil {
		if tn.Type(lang) == "identifier" {
			th.tactic = text(tn)
		} else {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text(tn), "{"), "}"))
			if inner != "" {
				th.tactic = strings.Fields(inner)[0]
			}
		}
	}
	return th
}

func verifyTheorem(th theoremSpec, pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte, opts VerifyOptions) ProofItem {
	pt := th.node.StartPoint()
	item := ProofItem{
		Kind: "theorem",
		Name: th.name,
		Line: int(pt.Row) + 1,
		Col:  int(pt.Column) + 1,
		Goal: string(src[th.goal.StartByte():th.goal.EndByte()]),
	}
	if th.goal == nil {
		item.Status = ProofDisproved
		item.Tactic = th.tactic
		item.Detail = "missing goal expression"
		return item
	}

	switch th.tactic {
	case "truth_table":
		out, ok := proveTruthTable(th.params, th.requires, th.goal, lang, src)
		return finalizeTheoremTactic(item, out, ok)
	case "algebra":
		out, ok := proveAlgebra(th.requires, th.goal, lang, src)
		return finalizeTheoremTactic(item, out, ok)
	case "bounds":
		out, ok := proveBounds(th.requires, th.goal, lang, src)
		return finalizeTheoremTactic(item, out, ok)
	case "decide":
		out, ok := proveDecide(th.params, th.requires, th.goal, pureFuncs, lang, src)
		return finalizeTheoremTactic(item, out, ok)
	case "lean", "z3":
		return verifyWithExternalProver(item, th, opts, lang, src)
	case "auto", "simp", "omega", "":
		// 1. Complete boolean truth table if boolean-shaped
		if res, ok := proveTruthTable(th.params, th.requires, th.goal, lang, src); ok {
			return finalizeTheoremTactic(item, res, true)
		}
		// 2. Complete polynomial algebra / SOS over Z
		if res, ok := proveAlgebra(th.requires, th.goal, lang, src); ok {
			return finalizeTheoremTactic(item, res, true)
		}
		// 3. Difference-logic + interval bounds
		if res, ok := proveBounds(th.requires, th.goal, lang, src); ok {
			return finalizeTheoremTactic(item, res, true)
		}
		// 4. Bounded CST evaluation (returns concrete counterexamples or proves finite/closed goals)
		if res, ok := proveDecide(th.params, th.requires, th.goal, pureFuncs, lang, src); ok {
			return finalizeTheoremTactic(item, res, true)
		}
		item.Status = ProofSkipped
		item.Tactic = "auto"
		item.Detail = "goal outside decidable pure-Go fragment (try by lean or z3)"
		return item
	default:
		item.Status = ProofSkipped
		item.Tactic = th.tactic
		item.Detail = fmt.Sprintf("unknown proof tactic %q (available: auto, truth_table, algebra, bounds, decide, lean, z3)", th.tactic)
		return item
	}
}

type tacticOutcome struct {
	status         ProofStatus
	tactic         string
	detail         string
	counterexample string
}

func finalizeTheoremTactic(item ProofItem, out tacticOutcome, ok bool) ProofItem {
	if !ok {
		item.Status = ProofSkipped
		item.Tactic = out.tactic
		if out.detail != "" {
			item.Detail = out.detail
		} else {
			item.Detail = "goal could not be decided by tactic"
		}
		return item
	}
	item.Status = out.status
	item.Tactic = out.tactic
	item.Detail = out.detail
	item.Counterexample = out.counterexample
	return item
}

// ---------- Tactic 1: Truth Table ----------

func proveTruthTable(params []proofParam, assumes []*gotreesitter.Node, goal *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (tacticOutcome, bool) {
	out := tacticOutcome{tactic: "truth_table"}
	for _, p := range params {
		if p.typ != "" && p.typ != "bool" {
			return out, false
		}
	}
	varsSet := make(map[string]bool)
	for _, p := range params {
		varsSet[p.name] = true
	}
	if !collectBoolExprVars(goal, lang, src, varsSet) {
		return out, false
	}
	for _, a := range assumes {
		if !collectBoolExprVars(a, lang, src, varsSet) {
			return out, false
		}
	}
	if len(varsSet) > 16 {
		return out, false
	}
	var vars []string
	for k := range varsSet {
		vars = append(vars, k)
	}
	sort.Strings(vars)

	nVars := len(vars)
	limit := 1 << nVars
	env := make(map[string]bool, nVars)
	satCount := 0
	for mask := 0; mask < limit; mask++ {
		for i, v := range vars {
			env[v] = (mask & (1 << i)) != 0
		}
		assumesHold := true
		for _, a := range assumes {
			v, ok := evalBoolNode(a, lang, src, env)
			if !ok {
				return out, false
			}
			if !v {
				assumesHold = false
				break
			}
		}
		if !assumesHold {
			continue
		}
		satCount++
		gVal, ok := evalBoolNode(goal, lang, src, env)
		if !ok {
			return out, false
		}
		if !gVal {
			var parts []string
			for _, v := range vars {
				parts = append(parts, fmt.Sprintf("%s=%v", v, env[v]))
			}
			out.status = ProofDisproved
			out.detail = "falsified by truth-table search"
			out.counterexample = strings.Join(parts, ", ")
			return out, true
		}
	}
	out.status = ProofProved
	out.detail = fmt.Sprintf("verified across %d satisfying boolean assignments", satCount)
	return out, true
}

func collectBoolExprVars(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, vars map[string]bool) bool {
	if n == nil {
		return false
	}
	switch n.Type(lang) {
	case "true", "false":
		return true
	case "identifier":
		vars[string(src[n.StartByte():n.EndByte()])] = true
		return true
	case "parenthesized_expression":
		if n.NamedChildCount() > 0 {
			return collectBoolExprVars(n.NamedChild(0), lang, src, vars)
		}
		return false
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		arg := n.ChildByFieldName("operand", lang)
		if op == nil || string(src[op.StartByte():op.EndByte()]) != "!" {
			return false
		}
		return collectBoolExprVars(arg, lang, src, vars)
	case "binary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op == nil {
			return false
		}
		switch string(src[op.StartByte():op.EndByte()]) {
		case "&&", "||", "==", "!=":
		default:
			return false
		}
		return collectBoolExprVars(n.ChildByFieldName("left", lang), lang, src, vars) &&
			collectBoolExprVars(n.ChildByFieldName("right", lang), lang, src, vars)
	default:
		return false
	}
}

func evalBoolNode(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, env map[string]bool) (bool, bool) {
	if n == nil {
		return false, false
	}
	switch n.Type(lang) {
	case "true":
		return true, true
	case "false":
		return false, true
	case "identifier":
		v, ok := env[string(src[n.StartByte():n.EndByte()])]
		return v, ok
	case "parenthesized_expression":
		if n.NamedChildCount() > 0 {
			return evalBoolNode(n.NamedChild(0), lang, src, env)
		}
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		arg := n.ChildByFieldName("operand", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "!" {
			v, ok := evalBoolNode(arg, lang, src, env)
			return !v, ok
		}
	case "binary_expression":
		opNode := n.ChildByFieldName("operator", lang)
		l, ok1 := evalBoolNode(n.ChildByFieldName("left", lang), lang, src, env)
		r, ok2 := evalBoolNode(n.ChildByFieldName("right", lang), lang, src, env)
		if !ok1 || !ok2 || opNode == nil {
			return false, false
		}
		switch string(src[opNode.StartByte():opNode.EndByte()]) {
		case "&&":
			return l && r, true
		case "||":
			return l || r, true
		case "==":
			return l == r, true
		case "!=":
			return l != r, true
		}
	}
	return false, false
}

// ---------- Tactic 2: Multivariate Polynomial Algebra Over Z ----------

type intPoly struct {
	terms map[string]int64 // monomial key -> coeff
}

func newConstPoly(c int64) intPoly {
	if c == 0 {
		return intPoly{terms: map[string]int64{}}
	}
	return intPoly{terms: map[string]int64{"": c}}
}

func newVarPoly(name string) intPoly {
	return intPoly{terms: map[string]int64{name: 1}}
}

func polyMulMono(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	pows := make(map[string]int)
	addKey := func(k string) {
		for _, part := range strings.Split(k, "*") {
			if part == "" {
				continue
			}
			if idx := strings.IndexByte(part, '^'); idx >= 0 {
				n, _ := strconv.Atoi(part[idx+1:])
				pows[part[:idx]] += n
			} else {
				pows[part]++
			}
		}
	}
	addKey(a)
	addKey(b)
	keys := make([]string, 0, len(pows))
	for v := range pows {
		keys = append(keys, v)
	}
	sort.Strings(keys)
	var parts []string
	for _, v := range keys {
		p := pows[v]
		if p == 1 {
			parts = append(parts, v)
		} else if p > 1 {
			parts = append(parts, fmt.Sprintf("%s^%d", v, p))
		}
	}
	return strings.Join(parts, "*")
}

func polyAdd(a, b intPoly, sign int64) intPoly {
	out := make(map[string]int64, len(a.terms)+len(b.terms))
	for k, v := range a.terms {
		if v != 0 {
			out[k] = v
		}
	}
	for k, v := range b.terms {
		nv := out[k] + sign*v
		if nv == 0 {
			delete(out, k)
		} else {
			out[k] = nv
		}
	}
	return intPoly{terms: out}
}

func polyMul(a, b intPoly) intPoly {
	out := make(map[string]int64)
	for ka, va := range a.terms {
		for kb, vb := range b.terms {
			k := polyMulMono(ka, kb)
			nv := out[k] + va*vb
			if nv == 0 {
				delete(out, k)
			} else {
				out[k] = nv
			}
		}
	}
	return intPoly{terms: out}
}

func (p intPoly) isZero() bool { return len(p.terms) == 0 }

func (p intPoly) constOnly() (int64, bool) {
	if len(p.terms) == 0 {
		return 0, true
	}
	if len(p.terms) == 1 {
		if c, ok := p.terms[""]; ok {
			return c, true
		}
	}
	return 0, false
}

// isNonNegOverZ proves simple structural & univariate quadratic non-negativity (p >= 0 over all Z).
func (p intPoly) isNonNegOverZ() (string, bool) {
	if c, ok := p.constOnly(); ok {
		return fmt.Sprintf("constant %d", c), c >= 0
	}
	// Check if every non-constant monomial has purely even powers and positive coefficient,
	// with constant >= 0.
	allEvenPos := true
	constTerm := p.terms[""]
	vars := make(map[string]bool)
	for k, coeff := range p.terms {
		if k == "" {
			continue
		}
		for _, part := range strings.Split(k, "*") {
			if idx := strings.IndexByte(part, '^'); idx >= 0 {
				vars[part[:idx]] = true
				exp, _ := strconv.Atoi(part[idx+1:])
				if exp%2 != 0 {
					allEvenPos = false
				}
			} else {
				vars[part] = true
				allEvenPos = false
			}
		}
		if coeff < 0 {
			allEvenPos = false
		}
	}
	if allEvenPos && constTerm >= 0 {
		return "sum of even-degree non-negative terms", true
	}
	// Univariate quadratic a*x^2 + b*x + c >= 0 iff a > 0 && b^2 - 4*a*c <= 0 (or 4*a*c - b^2 >= 0).
	if len(vars) == 1 {
		var vName string
		for k := range vars {
			vName = k
		}
		degOK := true
		for k := range p.terms {
			if k != "" && k != vName && k != vName+"^2" {
				degOK = false
			}
		}
		if degOK {
			a := p.terms[vName+"^2"]
			b := p.terms[vName]
			c := p.terms[""]
			if a > 0 && b*b-4*a*c <= 0 {
				return fmt.Sprintf("univariate quadratic %d*%s^2 + %d*%s + %d has discriminant <= 0", a, vName, b, vName, c), true
			}
		}
	}
	return "", false
}

func evalIntPoly(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (intPoly, bool) {
	if n == nil {
		return intPoly{}, false
	}
	switch n.Type(lang) {
	case "int_literal":
		raw := strings.ReplaceAll(string(src[n.StartByte():n.EndByte()]), "_", "")
		v, err := strconv.ParseInt(raw, 0, 64)
		if err != nil {
			return intPoly{}, false
		}
		return newConstPoly(v), true
	case "identifier":
		return newVarPoly(string(src[n.StartByte():n.EndByte()])), true
	case "parenthesized_expression":
		if n.NamedChildCount() > 0 {
			return evalIntPoly(n.NamedChild(0), lang, src)
		}
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		arg := n.ChildByFieldName("operand", lang)
		if op == nil {
			return intPoly{}, false
		}
		inner, ok := evalIntPoly(arg, lang, src)
		if !ok {
			return intPoly{}, false
		}
		switch string(src[op.StartByte():op.EndByte()]) {
		case "+":
			return inner, true
		case "-":
			return polyAdd(intPoly{}, inner, -1), true
		}
	case "binary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op == nil {
			return intPoly{}, false
		}
		l, ok1 := evalIntPoly(n.ChildByFieldName("left", lang), lang, src)
		r, ok2 := evalIntPoly(n.ChildByFieldName("right", lang), lang, src)
		if !ok1 || !ok2 {
			return intPoly{}, false
		}
		switch string(src[op.StartByte():op.EndByte()]) {
		case "+":
			return polyAdd(l, r, 1), true
		case "-":
			return polyAdd(l, r, -1), true
		case "*":
			return polyMul(l, r), true
		}
	}
	return intPoly{}, false
}

func proveAlgebra(assumes []*gotreesitter.Node, goal *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (tacticOutcome, bool) {
	_ = assumes
	out := tacticOutcome{tactic: "algebra"}
	cur := unwrapParensNode(goal, lang)
	if cur == nil || cur.Type(lang) != "binary_expression" {
		return out, false
	}
	opNode := cur.ChildByFieldName("operator", lang)
	if opNode == nil {
		return out, false
	}
	op := string(src[opNode.StartByte():opNode.EndByte()])
	if op == "&&" {
		r1, ok1 := proveAlgebra(assumes, cur.ChildByFieldName("left", lang), lang, src)
		r2, ok2 := proveAlgebra(assumes, cur.ChildByFieldName("right", lang), lang, src)
		if ok1 && ok2 {
			if r1.status == ProofDisproved {
				return r1, true
			}
			if r2.status == ProofDisproved {
				return r2, true
			}
			out.status = ProofProved
			out.detail = "conjunction proved by polynomial normalization"
			return out, true
		}
		return out, false
	}
	lp, ok1 := evalIntPoly(cur.ChildByFieldName("left", lang), lang, src)
	rp, ok2 := evalIntPoly(cur.ChildByFieldName("right", lang), lang, src)
	if !ok1 || !ok2 {
		return out, false
	}
	switch op {
	case "==":
		diff := polyAdd(lp, rp, -1)
		if diff.isZero() {
			out.status = ProofProved
			out.detail = "polynomial identity holds identically over Z"
			return out, true
		}
		if c, isC := diff.constOnly(); isC && c != 0 {
			out.status = ProofDisproved
			out.detail = fmt.Sprintf("contradictory polynomials differ by constant %d", c)
			out.counterexample = "all inputs"
			return out, true
		}
	case "!=":
		diff := polyAdd(lp, rp, -1)
		if c, isC := diff.constOnly(); isC && c != 0 {
			out.status = ProofProved
			out.detail = "polynomials always differ by non-zero constant"
			return out, true
		}
		if diff.isZero() {
			out.status = ProofDisproved
			out.detail = "left and right hand sides are identically equal"
			out.counterexample = "any input"
			return out, true
		}
	case ">=", ">", "<=", "<":
		var norm intPoly
		switch op {
		case ">=":
			norm = polyAdd(lp, rp, -1)
		case ">":
			norm = polyAdd(polyAdd(lp, rp, -1), newConstPoly(1), -1)
		case "<=":
			norm = polyAdd(rp, lp, -1)
		case "<":
			norm = polyAdd(polyAdd(rp, lp, -1), newConstPoly(1), -1)
		}
		if reason, proved := norm.isNonNegOverZ(); proved {
			out.status = ProofProved
			out.detail = reason
			return out, true
		}
		// Check negation for universal falsehood (e.g. x*x < 0 -> -x^2 - 1 >= 0? Actually check (-1)*norm - 1 >= 0)
		negNorm := polyAdd(polyAdd(intPoly{}, norm, -1), newConstPoly(1), -1)
		if _, alwaysFalse := negNorm.isNonNegOverZ(); alwaysFalse {
			out.status = ProofDisproved
			out.detail = "inequality is universally false over Z"
			out.counterexample = "all integers"
			return out, true
		}
	}
	return out, false
}

// ---------- Tactic 3: Difference-Logic (QF_IDL) + Interval Bounds ----------

const boundsZeroNode = "__FW_ZERO__"
const boundsInf = int64(1 << 58)

type boundsDomain struct {
	nodes  map[string]int
	names  []string
	edges  map[[2]int]int64 // (u, v) -> upper bound on node(u) - node(v) <= w
	neqs   map[string]map[int64]bool
	neqVar map[[2]string]bool
	closed bool
	unsat  bool
	dist   [][]int64
}

func newBoundsDomain() *boundsDomain {
	d := &boundsDomain{
		nodes:  make(map[string]int),
		edges:  make(map[[2]int]int64),
		neqs:   make(map[string]map[int64]bool),
		neqVar: make(map[[2]string]bool),
	}
	d.node(boundsZeroNode)
	return d
}

func (d *boundsDomain) clone() *boundsDomain {
	cp := &boundsDomain{
		nodes:  make(map[string]int, len(d.nodes)),
		names:  append([]string(nil), d.names...),
		edges:  make(map[[2]int]int64, len(d.edges)),
		neqs:   make(map[string]map[int64]bool, len(d.neqs)),
		neqVar: make(map[[2]string]bool, len(d.neqVar)),
	}
	for k, v := range d.nodes {
		cp.nodes[k] = v
	}
	for k, v := range d.edges {
		cp.edges[k] = v
	}
	for k, m := range d.neqs {
		nm := make(map[int64]bool, len(m))
		for kk, vv := range m {
			nm[kk] = vv
		}
		cp.neqs[k] = nm
	}
	for k, v := range d.neqVar {
		cp.neqVar[k] = v
	}
	return cp
}

func (d *boundsDomain) node(name string) int {
	if id, ok := d.nodes[name]; ok {
		return id
	}
	id := len(d.names)
	d.nodes[name] = id
	d.names = append(d.names, name)
	d.closed = false
	return id
}

func (d *boundsDomain) addDiff(u, v string, w int64) {
	ui := d.node(u)
	vi := d.node(v)
	key := [2]int{ui, vi}
	if prev, ok := d.edges[key]; !ok || w < prev {
		d.edges[key] = w
		d.closed = false
	}
}

func (d *boundsDomain) addNeqConst(v string, c int64) {
	if d.neqs[v] == nil {
		d.neqs[v] = make(map[int64]bool)
	}
	d.neqs[v][c] = true
}

func (d *boundsDomain) addNeqVar(u, v string) {
	d.neqVar[[2]string{u, v}] = true
	d.neqVar[[2]string{v, u}] = true
}

func (d *boundsDomain) ensureClosed() {
	if d.closed {
		return
	}
	n := len(d.names)
	dist := make([][]int64, n)
	for i := 0; i < n; i++ {
		dist[i] = make([]int64, n)
		for j := 0; j < n; j++ {
			if i == j {
				dist[i][j] = 0
			} else {
				dist[i][j] = boundsInf
			}
		}
	}
	for k, w := range d.edges {
		if w < dist[k[0]][k[1]] {
			dist[k[0]][k[1]] = w
		}
	}
	for k := 0; k < n; k++ {
		for i := 0; i < n; i++ {
			if dist[i][k] >= boundsInf/2 {
				continue
			}
			for j := 0; j < n; j++ {
				if dist[k][j] >= boundsInf/2 {
					continue
				}
				if nd := dist[i][k] + dist[k][j]; nd < dist[i][j] {
					dist[i][j] = nd
				}
			}
		}
	}
	d.unsat = false
	for i := 0; i < n; i++ {
		if dist[i][i] < 0 {
			d.unsat = true
			break
		}
	}
	if !d.unsat {
		z := d.nodes[boundsZeroNode]
		for name, cset := range d.neqs {
			if id, ok := d.nodes[name]; ok {
				lo := -dist[z][id]
				hi := dist[id][z]
				if lo == hi && cset[lo] {
					d.unsat = true
					break
				}
			}
		}
	}
	d.dist = dist
	d.closed = true
}

// upperDiff returns an upper bound on u - v if known.
func (d *boundsDomain) upperDiff(u, v string) (int64, bool) {
	d.ensureClosed()
	ui, ok1 := d.nodes[u]
	vi, ok2 := d.nodes[v]
	if !ok1 || !ok2 {
		return 0, false
	}
	w := d.dist[ui][vi]
	if w >= boundsInf/4 {
		return 0, false
	}
	return w, true
}

// interval returns (min, hasMin, max, hasMax) for an affine expression node.
func (d *boundsDomain) interval(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (int64, bool, int64, bool) {
	if n == nil {
		return 0, false, 0, false
	}
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "int_literal":
		raw := strings.ReplaceAll(string(src[n.StartByte():n.EndByte()]), "_", "")
		v, err := strconv.ParseInt(raw, 0, 64)
		if err == nil {
			return v, true, v, true
		}
	case "identifier":
		name := string(src[n.StartByte():n.EndByte()])
		var minV, maxV int64
		var hasMin, hasMax bool
		if u, ok := d.upperDiff(boundsZeroNode, name); ok {
			minV = -u
			hasMin = true
		}
		if u, ok := d.upperDiff(name, boundsZeroNode); ok {
			maxV = u
			hasMax = true
		}
		return minV, hasMin, maxV, hasMax
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "-" {
			mn, hasMn, mx, hasMx := d.interval(n.ChildByFieldName("operand", lang), lang, src)
			return -mx, hasMx, -mn, hasMn
		}
	case "call_expression":
		fn := n.ChildByFieldName("function", lang)
		if fn != nil && string(src[fn.StartByte():fn.EndByte()]) == "len" {
			return 0, true, 0, false
		}
	case "binary_expression":
		opNode := n.ChildByFieldName("operator", lang)
		if opNode == nil {
			break
		}
		op := string(src[opNode.StartByte():opNode.EndByte()])
		lmin, hasLmin, lmax, hasLmax := d.interval(n.ChildByFieldName("left", lang), lang, src)
		rmin, hasRmin, rmax, hasRmax := d.interval(n.ChildByFieldName("right", lang), lang, src)
		switch op {
		case "+":
			return lmin + rmin, hasLmin && hasRmin, lmax + rmax, hasLmax && hasRmax
		case "-":
			return lmin - rmax, hasLmin && hasRmax, lmax - rmin, hasLmax && hasRmin
		case "*":
			if hasLmin && hasRmin && lmin >= 0 && rmin >= 0 {
				var maxOut int64
				hasMaxOut := false
				if hasLmax && hasRmax {
					maxOut = lmax * rmax
					hasMaxOut = true
				}
				return lmin * rmin, true, maxOut, hasMaxOut
			}
			if hasLmin && hasLmax && hasRmin && hasRmax {
				cands := []int64{lmin * rmin, lmin * rmax, lmax * rmin, lmax * rmax}
				mn, mx := cands[0], cands[0]
				for _, c := range cands[1:] {
					if c < mn {
						mn = c
					}
					if c > mx {
						mx = c
					}
				}
				return mn, true, mx, true
			}
		}
	}
	return 0, false, 0, false
}

// extractAffine decomposes simple linear expression into (varName, offset).
// Constant k is represented as ("", k). Returns ok=false if non-affine or multi-var.
func extractAffine(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (string, int64, bool) {
	if n == nil {
		return "", 0, false
	}
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "int_literal":
		raw := strings.ReplaceAll(string(src[n.StartByte():n.EndByte()]), "_", "")
		v, err := strconv.ParseInt(raw, 0, 64)
		return "", v, err == nil
	case "identifier", "selector_expression":
		return string(src[n.StartByte():n.EndByte()]), 0, true
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "-" {
			vn, c, ok := extractAffine(n.ChildByFieldName("operand", lang), lang, src)
			if ok && vn == "" {
				return "", -c, true
			}
		}
	case "binary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op == nil {
			return "", 0, false
		}
		v1, c1, ok1 := extractAffine(n.ChildByFieldName("left", lang), lang, src)
		v2, c2, ok2 := extractAffine(n.ChildByFieldName("right", lang), lang, src)
		if !ok1 || !ok2 {
			return "", 0, false
		}
		switch string(src[op.StartByte():op.EndByte()]) {
		case "+":
			if v1 == "" && v2 == "" {
				return "", c1 + c2, true
			}
			if v2 == "" {
				return v1, c1 + c2, true
			}
			if v1 == "" {
				return v2, c1 + c2, true
			}
		case "-":
			if v1 == "" && v2 == "" {
				return "", c1 - c2, true
			}
			if v2 == "" {
				return v1, c1 - c2, true
			}
		}
	}
	return "", 0, false
}

func (d *boundsDomain) assumeExpr(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, positive bool) {
	if n == nil {
		return
	}
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "!" {
			d.assumeExpr(n.ChildByFieldName("operand", lang), lang, src, !positive)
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
			d.assumeExpr(left, lang, src, true)
			d.assumeExpr(right, lang, src, true)
			return
		}
		if op == "||" && !positive {
			d.assumeExpr(left, lang, src, false)
			d.assumeExpr(right, lang, src, false)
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
		u := v1
		if u == "" {
			u = boundsZeroNode
		}
		v := v2
		if v == "" {
			v = boundsZeroNode
		}
		// (v1 + c1) op (v2 + c2)  ==>  u - v op (c2 - c1)
		rhs := c2 - c1
		switch op {
		case "<=":
			d.addDiff(u, v, rhs)
		case "<":
			d.addDiff(u, v, rhs-1)
		case ">=":
			d.addDiff(v, u, -rhs)
		case ">":
			d.addDiff(v, u, -rhs-1)
		case "==":
			d.addDiff(u, v, rhs)
			d.addDiff(v, u, -rhs)
		case "!=":
			if v2 == "" {
				d.addNeqConst(u, rhs)
			} else if v1 == "" {
				d.addNeqConst(v, -rhs)
			} else if c1 == c2 {
				d.addNeqVar(u, v)
			}
		}
	}
}

func negateRelOp(op string) string {
	switch op {
	case "<":
		return ">="
	case "<=":
		return ">"
	case ">":
		return "<="
	case ">=":
		return "<"
	case "==":
		return "!="
	case "!=":
		return "=="
	default:
		return ""
	}
}

func (d *boundsDomain) checkExpr(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (ProofStatus, string, string) {
	if n == nil {
		return ProofRuntime, "", ""
	}
	d.ensureClosed()
	if d.unsat {
		return ProofProved, "preconditions are unreachable/vacuous", ""
	}
	n = unwrapParensNode(n, lang)
	if n.Type(lang) == "true" {
		return ProofProved, "trivially true", ""
	}
	if n.Type(lang) == "false" {
		return ProofDisproved, "trivially false", "false"
	}
	if n.Type(lang) != "binary_expression" {
		return ProofRuntime, "", ""
	}
	opNode := n.ChildByFieldName("operator", lang)
	if opNode == nil {
		return ProofRuntime, "", ""
	}
	op := string(src[opNode.StartByte():opNode.EndByte()])
	left := n.ChildByFieldName("left", lang)
	right := n.ChildByFieldName("right", lang)

	switch op {
	case "&&":
		s1, d1, ce1 := d.checkExpr(left, lang, src)
		s2, d2, ce2 := d.checkExpr(right, lang, src)
		if s1 == ProofDisproved {
			return s1, d1, ce1
		}
		if s2 == ProofDisproved {
			return s2, d2, ce2
		}
		if s1 == ProofProved && s2 == ProofProved {
			return ProofProved, "both conjuncts discharged by bounds solver", ""
		}
		return ProofRuntime, "", ""
	case "||":
		s1, d1, _ := d.checkExpr(left, lang, src)
		if s1 == ProofProved {
			return ProofProved, d1, ""
		}
		s2, d2, _ := d.checkExpr(right, lang, src)
		if s2 == ProofProved {
			return ProofProved, d2, ""
		}
		if s1 == ProofDisproved && s2 == ProofDisproved {
			return ProofDisproved, "neither disjunct can hold", "false"
		}
		return ProofRuntime, "", ""
	}

	// Difference-logic check on affine forms first
	v1, c1, ok1 := extractAffine(left, lang, src)
	v2, c2, ok2 := extractAffine(right, lang, src)
	if ok1 && ok2 {
		u := v1
		if u == "" {
			u = boundsZeroNode
		}
		v := v2
		if v == "" {
			v = boundsZeroNode
		}
		rhs := c2 - c1
		switch op {
		case "<=":
			if ub, ok := d.upperDiff(u, v); ok && ub <= rhs {
				return ProofProved, fmt.Sprintf("difference bound %s - %s <= %d <= %d", u, v, ub, rhs), ""
			}
			if lb, ok := d.upperDiff(v, u); ok && -lb > rhs {
				return ProofDisproved, fmt.Sprintf("violated: %s - %s >= %d > %d", u, v, -lb, rhs), fmt.Sprintf("%s=%d", v1, -lb)
			}
		case "<":
			if ub, ok := d.upperDiff(u, v); ok && ub < rhs {
				return ProofProved, fmt.Sprintf("difference bound %s - %s <= %d < %d", u, v, ub, rhs), ""
			}
			if lb, ok := d.upperDiff(v, u); ok && -lb >= rhs {
				return ProofDisproved, fmt.Sprintf("violated: %s - %s >= %d >= %d", u, v, -lb, rhs), fmt.Sprintf("%s=%d", v1, -lb)
			}
		case ">=":
			if ub, ok := d.upperDiff(v, u); ok && -ub >= rhs {
				return ProofProved, fmt.Sprintf("difference bound %s - %s >= %d >= %d", u, v, -ub, rhs), ""
			}
			if lb, ok := d.upperDiff(u, v); ok && lb < rhs {
				return ProofDisproved, fmt.Sprintf("violated: %s - %s <= %d < %d", u, v, lb, rhs), fmt.Sprintf("%s=%d", v1, lb)
			}
		case ">":
			if ub, ok := d.upperDiff(v, u); ok && -ub > rhs {
				return ProofProved, fmt.Sprintf("difference bound %s - %s >= %d > %d", u, v, -ub, rhs), ""
			}
			if lb, ok := d.upperDiff(u, v); ok && lb <= rhs {
				return ProofDisproved, fmt.Sprintf("violated: %s - %s <= %d <= %d", u, v, lb, rhs), fmt.Sprintf("%s=%d", v1, lb)
			}
		case "==":
			ub, okU := d.upperDiff(u, v)
			lbNeg, okL := d.upperDiff(v, u)
			if okU && okL && ub <= rhs && -lbNeg >= rhs {
				return ProofProved, "bounds squeeze equality", ""
			}
			if (okU && ub < rhs) || (okL && -lbNeg > rhs) {
				return ProofDisproved, "equality contradicts interval bounds", ""
			}
		case "!=":
			if ub, ok := d.upperDiff(u, v); ok && ub < rhs {
				return ProofProved, "strict upper bound excludes equality", ""
			}
			if ub, ok := d.upperDiff(v, u); ok && -ub > rhs {
				return ProofProved, "strict lower bound excludes equality", ""
			}
			if v2 == "" && d.neqs[u] != nil && d.neqs[u][rhs] {
				return ProofProved, fmt.Sprintf("%s != %d holds from path conditions", u, rhs), ""
			}
			if v1 == "" && d.neqs[v] != nil && d.neqs[v][-rhs] {
				return ProofProved, fmt.Sprintf("%s != %d holds from path conditions", v, -rhs), ""
			}
			if c1 == c2 && d.neqVar[[2]string{u, v}] {
				return ProofProved, fmt.Sprintf("%s != %s holds from path conditions", u, v), ""
			}
			if ub, okU := d.upperDiff(u, v); okU {
				if lbNeg, okL := d.upperDiff(v, u); okL && ub == rhs && -lbNeg == rhs {
					return ProofDisproved, fmt.Sprintf("value forced to %d, violating !=", rhs), fmt.Sprintf("%s=%d", v1, rhs)
				}
			}
		}
	}

	// Interval arithmetic fallback (handles linear combinations & non-negative products, e.g. a + b >= 0)
	lmin, hasLmin, lmax, hasLmax := d.interval(left, lang, src)
	rmin, hasRmin, rmax, hasRmax := d.interval(right, lang, src)
	switch op {
	case ">=":
		if hasLmin && hasRmax && lmin >= rmax {
			return ProofProved, fmt.Sprintf("interval lower bound %d >= %d", lmin, rmax), ""
		}
		if hasLmax && hasRmin && lmax < rmin {
			return ProofDisproved, fmt.Sprintf("interval max %d < min %d", lmax, rmin), fmt.Sprintf("lhs<=%d, rhs>=%d", lmax, rmin)
		}
	case ">":
		if hasLmin && hasRmax && lmin > rmax {
			return ProofProved, fmt.Sprintf("interval lower bound %d > %d", lmin, rmax), ""
		}
		if hasLmax && hasRmin && lmax <= rmin {
			return ProofDisproved, fmt.Sprintf("interval max %d <= min %d", lmax, rmin), fmt.Sprintf("lhs<=%d, rhs>=%d", lmax, rmin)
		}
	case "<=":
		if hasLmax && hasRmin && lmax <= rmin {
			return ProofProved, fmt.Sprintf("interval upper bound %d <= %d", lmax, rmin), ""
		}
		if hasLmin && hasRmax && lmin > rmax {
			return ProofDisproved, fmt.Sprintf("interval min %d > max %d", lmin, rmax), fmt.Sprintf("lhs>=%d, rhs<=%d", lmin, rmax)
		}
	case "<":
		if hasLmax && hasRmin && lmax < rmin {
			return ProofProved, fmt.Sprintf("interval upper bound %d < %d", lmax, rmin), ""
		}
		if hasLmin && hasRmax && lmin >= rmax {
			return ProofDisproved, fmt.Sprintf("interval min %d >= max %d", lmin, rmax), fmt.Sprintf("lhs>=%d, rhs<=%d", lmin, rmax)
		}
	case "!=":
		if hasLmin && hasRmax && lmin > rmax {
			return ProofProved, "disjoint intervals", ""
		}
		if hasLmax && hasRmin && lmax < rmin {
			return ProofProved, "disjoint intervals", ""
		}
		if hasLmin && hasLmax && hasRmin && hasRmax && lmin == lmax && rmin == rmax && lmin == rmin {
			return ProofDisproved, fmt.Sprintf("constant equality %d == %d contradicts !=", lmin, rmin), fmt.Sprintf("%d == %d", lmin, rmin)
		}
	}
	return ProofRuntime, "", ""
}

func proveBounds(assumes []*gotreesitter.Node, goal *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (tacticOutcome, bool) {
	dom := newBoundsDomain()
	for _, a := range assumes {
		dom.assumeExpr(a, lang, src, true)
	}
	st, detail, ce := dom.checkExpr(goal, lang, src)
	if st == ProofProved || st == ProofDisproved {
		return tacticOutcome{
			status:         st,
			tactic:         "bounds",
			detail:         detail,
			counterexample: ce,
		}, true
	}
	return tacticOutcome{tactic: "bounds"}, false
}

// ---------- Function Ensures Path-Sensitive Verification ----------

func verifyFnEnsures(sp *fnContractSpec, ensuresNode *gotreesitter.Node, pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte) ProofItem {
	pt := ensuresNode.StartPoint()
	goalText := string(src[ensuresNode.StartByte():ensuresNode.EndByte()])
	item := ProofItem{
		Kind:      "ensures",
		Name:      sp.name,
		Line:      int(pt.Row) + 1,
		Col:       int(pt.Column) + 1,
		Goal:      goalText,
		StartByte: ensuresNode.StartByte(),
		EndByte:   ensuresNode.EndByte(),
	}
	if sp.body == nil {
		item.Status = ProofRuntime
		item.Tactic = "bounds"
		return item
	}

	base := newBoundsDomain()
	for _, req := range sp.requires {
		base.assumeExpr(req, lang, src, true)
	}

	type pathOutcome struct {
		status ProofStatus
		detail string
		ce     string
	}
	var outcomes []pathOutcome

	checkRet := func(dom *boundsDomain, retExpr *gotreesitter.Node) {
		c := dom.clone()
		if retExpr != nil {
			unwrapped := unwrapParensNode(retExpr, lang)
			if unwrapped != nil && unwrapped.Type(lang) == "call_expression" {
				if disproved, detail, ce := applyCalleeContract(c, unwrapped, "result", pureFuncs, lang, src); disproved {
					outcomes = append(outcomes, pathOutcome{status: ProofDisproved, detail: detail, ce: ce})
					return
				}
			} else if vn, offset, ok := extractAffine(retExpr, lang, src); ok {
				if vn == "" {
					c.addDiff("result", boundsZeroNode, offset)
					c.addDiff(boundsZeroNode, "result", -offset)
				} else {
					c.addDiff("result", vn, offset)
					c.addDiff(vn, "result", -offset)
				}
			} else {
				mn, hasMn, mx, hasMx := c.interval(retExpr, lang, src)
				if hasMn {
					c.addDiff(boundsZeroNode, "result", -mn)
				}
				if hasMx {
					c.addDiff("result", boundsZeroNode, mx)
				}
			}
		}
		if sp.retName != "" && sp.retName != "result" {
			c.addDiff(sp.retName, "result", 0)
			c.addDiff("result", sp.retName, 0)
		}
		st, detail, ce := c.checkExpr(ensuresNode, lang, src)
		outcomes = append(outcomes, pathOutcome{status: st, detail: detail, ce: ce})
	}

	var walkBlock func(dom *boundsDomain, blk *gotreesitter.Node) (terminated bool)
	walkBlock = func(dom *boundsDomain, blk *gotreesitter.Node) bool {
		if blk == nil {
			return false
		}
		if blk.Type(lang) != "block" {
			checkRet(dom, blk)
			return true
		}
		var stmtList *gotreesitter.Node
		for i := 0; i < int(blk.NamedChildCount()); i++ {
			if c := blk.NamedChild(i); c != nil && c.Type(lang) == "statement_list" {
				stmtList = c
				break
			}
		}
		if stmtList == nil {
			return false
		}
		var stmts []*gotreesitter.Node
		for i := 0; i < int(stmtList.NamedChildCount()); i++ {
			c := stmtList.NamedChild(i)
			if c != nil && c.Type(lang) != "comment" {
				stmts = append(stmts, c)
			}
		}
		for idx, st := range stmts {
			isLast := idx == len(stmts)-1
			switch st.Type(lang) {
			case "return_statement":
				var expr *gotreesitter.Node
				for k := 0; k < int(st.NamedChildCount()); k++ {
					ch := st.NamedChild(k)
					if ch != nil && ch.Type(lang) == "expression_list" && ch.NamedChildCount() > 0 {
						expr = ch.NamedChild(0)
						break
					} else if ch != nil {
						expr = ch
						break
					}
				}
				checkRet(dom, expr)
				return true
			case "guard_statement":
				cond := st.ChildByFieldName("condition", lang)
				body := st.ChildByFieldName("body", lang)
				elseDom := dom.clone()
				elseDom.assumeExpr(cond, lang, src, false)
				if body != nil {
					if body.Type(lang) == "return_statement" {
						var expr *gotreesitter.Node
						if body.NamedChildCount() > 0 {
							expr = body.NamedChild(0)
							if expr.Type(lang) == "expression_list" && expr.NamedChildCount() > 0 {
								expr = expr.NamedChild(0)
							}
						}
						checkRet(elseDom, expr)
					} else if body.Type(lang) == "block" {
						walkBlock(elseDom, body)
					}
				}
				dom.assumeExpr(cond, lang, src, true)
			case "guard_let_statement":
				if wn := st.ChildByFieldName("where", lang); wn != nil {
					dom.assumeExpr(wn, lang, src, true)
				}
			case "if_statement":
				cond := st.ChildByFieldName("condition", lang)
				cons := st.ChildByFieldName("consequence", lang)
				alt := st.ChildByFieldName("alternative", lang)
				tDom := dom.clone()
				tDom.assumeExpr(cond, lang, src, true)
				tTerm := walkBlock(tDom, cons)
				if alt != nil {
					fDom := dom.clone()
					fDom.assumeExpr(cond, lang, src, false)
					var fTerm bool
					if alt.Type(lang) == "if_statement" {
						// wrap nested if
						fDom.assumeExpr(alt.ChildByFieldName("condition", lang), lang, src, true)
						walkBlock(fDom, alt.ChildByFieldName("consequence", lang))
						fTerm = false
					} else {
						fTerm = walkBlock(fDom, alt)
					}
					if tTerm && fTerm {
						return true
					}
				}
				if tTerm {
					dom.assumeExpr(cond, lang, src, false)
				}
			case "let_declaration":
				nn := st.ChildByFieldName("name", lang)
				vn := st.ChildByFieldName("value", lang)
				if nn != nil && vn != nil {
					name := string(src[nn.StartByte():nn.EndByte()])
					unwrapped := unwrapParensNode(vn, lang)
					if unwrapped != nil && unwrapped.Type(lang) == "call_expression" {
						if disproved, detail, ce := applyCalleeContract(dom, unwrapped, name, pureFuncs, lang, src); disproved {
							outcomes = append(outcomes, pathOutcome{status: ProofDisproved, detail: detail, ce: ce})
							return true
						}
					} else if affV, affC, ok := extractAffine(vn, lang, src); ok {
						if affV == "" {
							dom.addDiff(name, boundsZeroNode, affC)
							dom.addDiff(boundsZeroNode, name, -affC)
						} else {
							dom.addDiff(name, affV, affC)
							dom.addDiff(affV, name, -affC)
						}
					} else {
						mn, hasMn, mx, hasMx := dom.interval(vn, lang, src)
						if hasMn {
							dom.addDiff(boundsZeroNode, name, -mn)
						}
						if hasMx {
							dom.addDiff(name, boundsZeroNode, mx)
						}
					}
				}
			case "short_var_declaration":
				left := st.ChildByFieldName("left", lang)
				right := st.ChildByFieldName("right", lang)
				if left != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() > 0 {
					left = left.NamedChild(0)
				}
				if right != nil && right.Type(lang) == "expression_list" && right.NamedChildCount() > 0 {
					right = right.NamedChild(0)
				}
				if left != nil && right != nil && left.Type(lang) == "identifier" {
					name := string(src[left.StartByte():left.EndByte()])
					unwrapped := unwrapParensNode(right, lang)
					if unwrapped != nil && unwrapped.Type(lang) == "call_expression" {
						if disproved, detail, ce := applyCalleeContract(dom, unwrapped, name, pureFuncs, lang, src); disproved {
							outcomes = append(outcomes, pathOutcome{status: ProofDisproved, detail: detail, ce: ce})
							return true
						}
					} else if affV, affC, ok := extractAffine(right, lang, src); ok {
						if affV == "" {
							dom.addDiff(name, boundsZeroNode, affC)
							dom.addDiff(boundsZeroNode, name, -affC)
						} else {
							dom.addDiff(name, affV, affC)
							dom.addDiff(affV, name, -affC)
						}
					} else {
						mn, hasMn, mx, hasMx := dom.interval(right, lang, src)
						if hasMn {
							dom.addDiff(boundsZeroNode, name, -mn)
						}
						if hasMx {
							dom.addDiff(name, boundsZeroNode, mx)
						}
					}
				}
			default:
				if isLast {
					if st.Type(lang) == "expression_statement" && st.NamedChildCount() > 0 {
						checkRet(dom, st.NamedChild(0))
					} else {
						checkRet(dom, st)
					}
					return true
				}
			}
		}
		return false
	}

	walkBlock(base.clone(), sp.body)
	if len(outcomes) > 0 {
		allProved := true
		for _, o := range outcomes {
			if o.status == ProofDisproved {
				item.Status = ProofDisproved
				item.Tactic = "bounds"
				item.Detail = o.detail
				item.Counterexample = o.ce
				return item
			}
			if o.status != ProofProved {
				allProved = false
			}
		}
		if allProved {
			item.Status = ProofProved
			item.Tactic = "bounds"
			item.Detail = fmt.Sprintf("all %d return path(s) statically proved (erased at codegen)", len(outcomes))
			return item
		}
	}

	// Fallback: bounded decide check on pure functions
	if sp.body != nil && len(sp.params) > 0 && len(sp.params) <= 3 {
		dom := make(map[string][]evalVal)
		for _, p := range sp.params {
			dom[p.name] = sampleEvalDomain(p.typ)
		}
		if ce, ok := boundedCheckFnEnsures(sp, ensuresNode, pureFuncs, dom, lang, src); !ok && ce != "" {
			item.Status = ProofDisproved
			item.Tactic = "decide"
			item.Detail = "counterexample found for ensures clause"
			item.Counterexample = ce
			return item
		}
	}

	item.Status = ProofRuntime
	item.Tactic = "runtime"
	item.Detail = "runtime contract assertion emitted"
	return item
}

// ---------- Call-Site & Struct Refinement Verification ----------

func isUnexportedTopLevelFn(name string) bool {
	if name == "" || name == "main" || name == "init" || strings.Contains(name, ".") {
		return false
	}
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsLower(r)
}

func projectCallArgsDomain(dom *boundsDomain, sp *fnContractSpec, args []*gotreesitter.Node, lang *gotreesitter.Language, src []byte) *boundsDomain {
	callDom := newBoundsDomain()
	for idx, param := range sp.params {
		if idx >= len(args) {
			break
		}
		arg := args[idx]
		if arg != nil && arg.Type(lang) == "named_argument" {
			arg = arg.ChildByFieldName("value", lang)
		}
		if affV, affC, ok := extractAffine(arg, lang, src); ok {
			if affV == "" {
				callDom.addDiff(param.name, boundsZeroNode, affC)
				callDom.addDiff(boundsZeroNode, param.name, -affC)
			} else {
				if mn, hasMn, mx, hasMx := dom.interval(arg, lang, src); hasMn || hasMx {
					if hasMn {
						callDom.addDiff(boundsZeroNode, param.name, -mn)
					}
					if hasMx {
						callDom.addDiff(param.name, boundsZeroNode, mx)
					}
				}
				if dom.neqs[affV] != nil && affC == 0 {
					for neqC := range dom.neqs[affV] {
						callDom.addNeqConst(param.name, neqC)
					}
				}
			}
		} else {
			mn, hasMn, mx, hasMx := dom.interval(arg, lang, src)
			if hasMn {
				callDom.addDiff(boundsZeroNode, param.name, -mn)
			}
			if hasMx {
				callDom.addDiff(param.name, boundsZeroNode, mx)
			}
		}
	}
	return callDom
}

// applyCalleeContract checks callee requires against caller dom and assumes callee ensures
// (substituting result -> destVar and callee params -> caller affine args) into dom.
func applyCalleeContract(dom *boundsDomain, callNode *gotreesitter.Node, destVar string, pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte) (disproved bool, detail string, ce string) {
	if dom == nil || callNode == nil || len(pureFuncs) == 0 {
		return false, "", ""
	}
	fnNode := callNode.ChildByFieldName("function", lang)
	argsNode := callNode.ChildByFieldName("arguments", lang)
	if fnNode == nil || argsNode == nil {
		return false, "", ""
	}
	callee := string(src[fnNode.StartByte():fnNode.EndByte()])
	sp, ok := pureFuncs[callee]
	if !ok || (len(sp.requires) == 0 && len(sp.ensures) == 0) {
		return false, "", ""
	}
	args := collectArgNodes(argsNode)
	callDom := projectCallArgsDomain(dom, sp, args, lang, src)
	for _, req := range sp.requires {
		st, d, c := callDom.checkExpr(req, lang, src)
		if st == ProofDisproved {
			return true, fmt.Sprintf("call to %s violates precondition %s (%s)", callee, string(src[req.StartByte():req.EndByte()]), d), c
		}
	}
	// Map callee param names -> caller affine (baseVar, offset)
	type affMap struct {
		base string
		off  int64
		ok   bool
	}
	pmap := make(map[string]affMap, len(sp.params))
	for idx, param := range sp.params {
		if idx >= len(args) {
			break
		}
		arg := args[idx]
		if arg != nil && arg.Type(lang) == "named_argument" {
			arg = arg.ChildByFieldName("value", lang)
		}
		if v, c, aok := extractAffine(arg, lang, src); aok {
			pmap[param.name] = affMap{base: v, off: c, ok: true}
		}
	}
	substSide := func(expr *gotreesitter.Node) (string, int64, bool) {
		v, c, aok := extractAffine(expr, lang, src)
		if !aok {
			return "", 0, false
		}
		if v == "" {
			return boundsZeroNode, c, true
		}
		if v == "result" || (sp.retName != "" && v == sp.retName) {
			return destVar, c, true
		}
		if pm, found := pmap[v]; found && pm.ok {
			if pm.base == "" {
				return boundsZeroNode, pm.off + c, true
			}
			return pm.base, pm.off + c, true
		}
		return "", 0, false
	}
	var assumeEns func(n *gotreesitter.Node)
	assumeEns = func(n *gotreesitter.Node) {
		n = unwrapParensNode(n, lang)
		if n == nil || n.Type(lang) != "binary_expression" {
			return
		}
		opNode := n.ChildByFieldName("operator", lang)
		if opNode == nil {
			return
		}
		op := string(src[opNode.StartByte():opNode.EndByte()])
		left := n.ChildByFieldName("left", lang)
		right := n.ChildByFieldName("right", lang)
		if op == "&&" {
			assumeEns(left)
			assumeEns(right)
			return
		}
		lv, lc, lok := substSide(left)
		rv, rc, rok := substSide(right)
		if !lok || !rok {
			return
		}
		// (lv + lc) op (rv + rc)
		switch op {
		case ">=":
			// lv + lc >= rv + rc  =>  rv - lv <= lc - rc
			dom.addDiff(rv, lv, lc-rc)
		case ">":
			// rv - lv <= lc - rc - 1
			dom.addDiff(rv, lv, lc-rc-1)
		case "<=":
			// lv - rv <= rc - lc
			dom.addDiff(lv, rv, rc-lc)
		case "<":
			dom.addDiff(lv, rv, rc-lc-1)
		case "==":
			dom.addDiff(lv, rv, rc-lc)
			dom.addDiff(rv, lv, lc-rc)
		}
	}
	for _, ens := range sp.ensures {
		assumeEns(ens)
	}
	return false, "", ""
}

func verifyCallAndStructSites(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, fnContracts map[string]*fnContractSpec, structs map[string]*structRefinementSpec, report *ProofReport) {
	type callSiteStats struct {
		calls     int
		allProved bool
		escaped   bool
	}
	stats := make(map[string]*callSiteStats)
	for name, sp := range fnContracts {
		if len(sp.requires) > 0 && isUnexportedTopLevelFn(name) {
			stats[name] = &callSiteStats{allProved: true}
		}
	}

	var walk func(n *gotreesitter.Node, dom *boundsDomain)
	walk = func(n *gotreesitter.Node, dom *boundsDomain) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "identifier":
			if len(stats) > 0 {
				name := string(src[n.StartByte():n.EndByte()])
				if st, tracked := stats[name]; tracked {
					par := n.Parent()
					if par == nil {
						st.escaped = true
					} else {
						pt := par.Type(lang)
						isDeclName := pt == "fn_declaration" && par.ChildByFieldName("name", lang) == n
						isCallee := pt == "call_expression" && par.ChildByFieldName("function", lang) == n
						if !isDeclName && !isCallee {
							st.escaped = true
						}
					}
				}
			}
			return
		case "fn_declaration", "function_declaration":
			bodyDom := newBoundsDomain()
			if cn := n.ChildByFieldName("contract", lang); cn != nil {
				for i := 0; i < int(cn.NamedChildCount()); i++ {
					cl := cn.NamedChild(i)
					if cl != nil && cl.Type(lang) == "requires_clause" {
						bodyDom.assumeExpr(cl.ChildByFieldName("cond", lang), lang, src, true)
					}
				}
			}
			for i := 0; i < int(n.NamedChildCount()); i++ {
				ch := n.NamedChild(i)
				if ch != nil && ch != n.ChildByFieldName("contract", lang) {
					walk(ch, bodyDom)
				}
			}
			return
		case "block", "statement_list":
			curDom := dom.clone()
			for i := 0; i < int(n.NamedChildCount()); i++ {
				ch := n.NamedChild(i)
				walk(ch, curDom)
				if ch != nil {
					switch ch.Type(lang) {
					case "guard_statement":
						curDom.assumeExpr(ch.ChildByFieldName("condition", lang), lang, src, true)
					case "guard_let_statement":
						if wn := ch.ChildByFieldName("where", lang); wn != nil {
							curDom.assumeExpr(wn, lang, src, true)
						}
					case "let_declaration":
						nn := ch.ChildByFieldName("name", lang)
						vn := ch.ChildByFieldName("value", lang)
						if nn != nil && vn != nil {
							if v, c, ok := extractAffine(vn, lang, src); ok {
								name := string(src[nn.StartByte():nn.EndByte()])
								if v == "" {
									curDom.addDiff(name, boundsZeroNode, c)
									curDom.addDiff(boundsZeroNode, name, -c)
								} else {
									curDom.addDiff(name, v, c)
									curDom.addDiff(v, name, -c)
								}
							}
						}
					}
				}
			}
			return
		case "if_statement":
			cond := n.ChildByFieldName("condition", lang)
			cons := n.ChildByFieldName("consequence", lang)
			alt := n.ChildByFieldName("alternative", lang)
			tDom := dom.clone()
			tDom.assumeExpr(cond, lang, src, true)
			walk(cons, tDom)
			if alt != nil {
				fDom := dom.clone()
				fDom.assumeExpr(cond, lang, src, false)
				walk(alt, fDom)
			}
			return
		case "call_expression":
			fnNode := n.ChildByFieldName("function", lang)
			argsNode := n.ChildByFieldName("arguments", lang)
			if fnNode != nil && argsNode != nil {
				callee := string(src[fnNode.StartByte():fnNode.EndByte()])
				if sp, ok := fnContracts[callee]; ok && len(sp.requires) > 0 {
					args := collectArgNodes(argsNode)
					callDom := projectCallArgsDomain(dom, sp, args, lang, src)
					pt := n.StartPoint()
					cs := stats[callee]
					if cs != nil {
						cs.calls++
					}
					for _, req := range sp.requires {
						st, detail, ce := callDom.checkExpr(req, lang, src)
						reqTxt := string(src[req.StartByte():req.EndByte()])
						if st != ProofProved && cs != nil {
							cs.allProved = false
						}
						if st == ProofDisproved {
							report.Items = append(report.Items, ProofItem{
								Kind:           "call-requires",
								Name:           callee,
								Line:           int(pt.Row) + 1,
								Col:            int(pt.Column) + 1,
								Goal:           reqTxt,
								Status:         ProofDisproved,
								Tactic:         "bounds",
								Detail:         detail,
								Counterexample: ce,
							})
						} else if st == ProofProved {
							report.Items = append(report.Items, ProofItem{
								Kind:   "call-requires",
								Name:   callee,
								Line:   int(pt.Row) + 1,
								Col:    int(pt.Column) + 1,
								Goal:   reqTxt,
								Status: ProofProved,
								Tactic: "bounds",
								Detail: "caller satisfies precondition (" + detail + ")",
							})
						}
					}
				}
			}
		case "composite_literal":
			typeNode := n.ChildByFieldName("type", lang)
			bodyNode := n.ChildByFieldName("body", lang)
			if typeNode != nil && bodyNode != nil {
				tname := string(src[typeNode.StartByte():typeNode.EndByte()])
				if sp, ok := structs[tname]; ok && (len(sp.fieldWheres) > 0 || len(sp.invariants) > 0) {
					litDom := dom.clone()
					for i := 0; i < int(bodyNode.NamedChildCount()); i++ {
						el := bodyNode.NamedChild(i)
						if el == nil || el.Type(lang) != "keyed_element" {
							continue
						}
						kn := el.ChildByFieldName("key", lang)
						vn := el.ChildByFieldName("value", lang)
						if kn == nil && el.NamedChildCount() >= 2 {
							kn = el.NamedChild(0)
							vn = el.NamedChild(1)
						}
						if kn == nil || vn == nil {
							continue
						}
						fname := string(src[kn.StartByte():kn.EndByte()])
						if mn, hasMn, mx, hasMx := dom.interval(vn, lang, src); hasMn || hasMx {
							if hasMn {
								litDom.addDiff(boundsZeroNode, fname, -mn)
							}
							if hasMx {
								litDom.addDiff(fname, boundsZeroNode, mx)
							}
						}
					}
					pt := n.StartPoint()
					allConds := append(append([]*gotreesitter.Node(nil), sp.fieldWheres...), sp.invariants...)
					for _, cond := range allConds {
						st, detail, ce := litDom.checkExpr(cond, lang, src)
						if st == ProofDisproved {
							report.Items = append(report.Items, ProofItem{
								Kind:           "invariant",
								Name:           tname,
								Line:           int(pt.Row) + 1,
								Col:            int(pt.Column) + 1,
								Goal:           string(src[cond.StartByte():cond.EndByte()]),
								Status:         ProofDisproved,
								Tactic:         "bounds",
								Detail:         detail,
								Counterexample: ce,
							})
						}
					}
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i), dom)
		}
	}
	walk(root, newBoundsDomain())
	for name, cs := range stats {
		if cs.calls > 0 && cs.allProved && !cs.escaped {
			if report.ErasedRequires == nil {
				report.ErasedRequires = make(map[string]bool)
			}
			report.ErasedRequires[name] = true
		}
	}
}

// ---------- Tactic 4: Pure-Go Bounded CST Evaluator (`decide`) ----------

type evalVal struct {
	kind string // "int", "bool", "string"
	i    int64
	b    bool
	s    string
}

func (v evalVal) String() string {
	switch v.kind {
	case "int":
		return strconv.FormatInt(v.i, 10)
	case "bool":
		return strconv.FormatBool(v.b)
	case "string":
		return strconv.Quote(v.s)
	}
	return "?"
}

func sampleEvalDomain(typStr string) []evalVal {
	switch strings.TrimSpace(typStr) {
	case "bool":
		return []evalVal{{kind: "bool", b: false}, {kind: "bool", b: true}}
	case "string":
		return []evalVal{{kind: "string", s: ""}, {kind: "string", s: "a"}, {kind: "string", s: "ok"}}
	default:
		nums := []int64{-5, -1, 0, 1, 2, 5, 10}
		out := make([]evalVal, len(nums))
		for i, n := range nums {
			out[i] = evalVal{kind: "int", i: n}
		}
		return out
	}
}

func proveDecide(params []proofParam, assumes []*gotreesitter.Node, goal *gotreesitter.Node, pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte) (tacticOutcome, bool) {
	out := tacticOutcome{tactic: "decide"}
	if len(params) == 0 {
		budget := 5000
		val, ok := evalCSTNode(goal, nil, pureFuncs, lang, src, &budget)
		if !ok || val.kind != "bool" {
			return out, false
		}
		if val.b {
			out.status = ProofProved
			out.detail = "closed proposition evaluated to true"
		} else {
			out.status = ProofDisproved
			out.detail = "closed proposition evaluated to false"
			out.counterexample = "false"
		}
		return out, true
	}
	if len(params) > 4 {
		return out, false
	}
	domains := make([][]evalVal, len(params))
	for i, p := range params {
		domains[i] = sampleEvalDomain(p.typ)
	}

	tested := 0
	allBool := true
	for _, p := range params {
		if p.typ != "bool" {
			allBool = false
			break
		}
	}

	var foundCE string
	var walkCombos func(idx int, env map[string]evalVal) bool
	walkCombos = func(idx int, env map[string]evalVal) bool {
		if idx == len(params) {
			if tested >= 4096 {
				return true
			}
			for _, a := range assumes {
				budget := 1000
				av, ok := evalCSTNode(a, env, pureFuncs, lang, src, &budget)
				if !ok || av.kind != "bool" {
					return false
				}
				if !av.b {
					return true
				}
			}
			tested++
			budget := 2000
			gv, ok := evalCSTNode(goal, env, pureFuncs, lang, src, &budget)
			if !ok || gv.kind != "bool" {
				return false
			}
			if !gv.b {
				var parts []string
				for _, p := range params {
					parts = append(parts, fmt.Sprintf("%s=%s", p.name, env[p.name].String()))
				}
				foundCE = strings.Join(parts, ", ")
				return true
			}
			return true
		}
		for _, v := range domains[idx] {
			env[params[idx].name] = v
			if !walkCombos(idx+1, env) {
				return false
			}
			if foundCE != "" {
				return true
			}
		}
		return true
	}

	env := make(map[string]evalVal, len(params))
	if !walkCombos(0, env) {
		return out, false
	}
	if foundCE != "" {
		out.status = ProofDisproved
		out.detail = "counterexample found by decide evaluator"
		out.counterexample = foundCE
		return out, true
	}
	if tested == 0 {
		return out, false
	}
	if allBool {
		out.status = ProofProved
		out.detail = fmt.Sprintf("exhaustively verified across %d cases", tested)
		return out, true
	}
	out.status = ProofBounded
	out.detail = fmt.Sprintf("bounded-tested across %d boundary/sample inputs (not a universal proof)", tested)
	return out, true
}

func boundedCheckFnEnsures(sp *fnContractSpec, ensuresNode *gotreesitter.Node, pureFuncs map[string]*fnContractSpec, domains map[string][]evalVal, lang *gotreesitter.Language, src []byte) (string, bool) {
	if len(sp.params) == 0 || sp.body == nil {
		return "", true
	}
	var ce string
	var walk func(idx int, env map[string]evalVal)
	walk = func(idx int, env map[string]evalVal) {
		if ce != "" {
			return
		}
		if idx == len(sp.params) {
			for _, req := range sp.requires {
				budget := 500
				av, ok := evalCSTNode(req, env, pureFuncs, lang, src, &budget)
				if !ok || av.kind != "bool" || !av.b {
					return
				}
			}
			budget := 2000
			ret, returned, ok := evalCSTBlock(sp.body, env, pureFuncs, lang, src, &budget)
			if !ok || !returned {
				return
			}
			cEnv := make(map[string]evalVal, len(env)+1)
			for k, v := range env {
				cEnv[k] = v
			}
			cEnv["result"] = ret
			if sp.retName != "" && sp.retName != "result" {
				cEnv[sp.retName] = ret
			}
			budget2 := 500
			gv, ok := evalCSTNode(ensuresNode, cEnv, pureFuncs, lang, src, &budget2)
			if ok && gv.kind == "bool" && !gv.b {
				var parts []string
				for _, p := range sp.params {
					parts = append(parts, fmt.Sprintf("%s=%s", p.name, env[p.name].String()))
				}
				ce = strings.Join(parts, ", ")
			}
			return
		}
		pname := sp.params[idx].name
		for _, val := range domains[pname] {
			env[pname] = val
			walk(idx+1, env)
		}
	}
	walk(0, make(map[string]evalVal, len(sp.params)))
	return ce, ce == ""
}

func evalCSTNode(n *gotreesitter.Node, env map[string]evalVal, fns map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte, budget *int) (evalVal, bool) {
	if n == nil || *budget <= 0 {
		return evalVal{}, false
	}
	*budget--
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "true":
		return evalVal{kind: "bool", b: true}, true
	case "false":
		return evalVal{kind: "bool", b: false}, true
	case "int_literal":
		raw := strings.ReplaceAll(string(src[n.StartByte():n.EndByte()]), "_", "")
		v, err := strconv.ParseInt(raw, 0, 64)
		return evalVal{kind: "int", i: v}, err == nil
	case "interpreted_string_literal", "raw_string_literal":
		s, err := strconv.Unquote(string(src[n.StartByte():n.EndByte()]))
		return evalVal{kind: "string", s: s}, err == nil
	case "identifier":
		name := string(src[n.StartByte():n.EndByte()])
		if v, ok := env[name]; ok {
			return v, true
		}
		return evalVal{}, false
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op == nil {
			return evalVal{}, false
		}
		v, ok := evalCSTNode(n.ChildByFieldName("operand", lang), env, fns, lang, src, budget)
		if !ok {
			return evalVal{}, false
		}
		switch string(src[op.StartByte():op.EndByte()]) {
		case "!":
			if v.kind == "bool" {
				return evalVal{kind: "bool", b: !v.b}, true
			}
		case "-":
			if v.kind == "int" {
				return evalVal{kind: "int", i: -v.i}, true
			}
		case "+":
			return v, true
		}
	case "ternary_expression":
		c, ok := evalCSTNode(n.ChildByFieldName("condition", lang), env, fns, lang, src, budget)
		if !ok || c.kind != "bool" {
			return evalVal{}, false
		}
		if c.b {
			return evalCSTNode(n.ChildByFieldName("consequence", lang), env, fns, lang, src, budget)
		}
		return evalCSTNode(n.ChildByFieldName("alternative", lang), env, fns, lang, src, budget)
	case "binary_expression":
		opNode := n.ChildByFieldName("operator", lang)
		if opNode == nil {
			return evalVal{}, false
		}
		op := string(src[opNode.StartByte():opNode.EndByte()])
		lv, ok := evalCSTNode(n.ChildByFieldName("left", lang), env, fns, lang, src, budget)
		if !ok {
			return evalVal{}, false
		}
		if op == "&&" && lv.kind == "bool" && !lv.b {
			return evalVal{kind: "bool", b: false}, true
		}
		if op == "||" && lv.kind == "bool" && lv.b {
			return evalVal{kind: "bool", b: true}, true
		}
		rv, ok := evalCSTNode(n.ChildByFieldName("right", lang), env, fns, lang, src, budget)
		if !ok {
			return evalVal{}, false
		}
		switch op {
		case "&&":
			return evalVal{kind: "bool", b: lv.b && rv.b}, lv.kind == "bool" && rv.kind == "bool"
		case "||":
			return evalVal{kind: "bool", b: lv.b || rv.b}, lv.kind == "bool" && rv.kind == "bool"
		case "+":
			if lv.kind == "int" && rv.kind == "int" {
				return evalVal{kind: "int", i: lv.i + rv.i}, true
			}
			if lv.kind == "string" && rv.kind == "string" {
				return evalVal{kind: "string", s: lv.s + rv.s}, true
			}
		case "-":
			if lv.kind == "int" && rv.kind == "int" {
				return evalVal{kind: "int", i: lv.i - rv.i}, true
			}
		case "*":
			if lv.kind == "int" && rv.kind == "int" {
				return evalVal{kind: "int", i: lv.i * rv.i}, true
			}
		case "/":
			if lv.kind == "int" && rv.kind == "int" && rv.i != 0 {
				return evalVal{kind: "int", i: lv.i / rv.i}, true
			}
		case "%":
			if lv.kind == "int" && rv.kind == "int" && rv.i != 0 {
				return evalVal{kind: "int", i: lv.i % rv.i}, true
			}
		case "==":
			if lv.kind == rv.kind {
				switch lv.kind {
				case "int":
					return evalVal{kind: "bool", b: lv.i == rv.i}, true
				case "bool":
					return evalVal{kind: "bool", b: lv.b == rv.b}, true
				case "string":
					return evalVal{kind: "bool", b: lv.s == rv.s}, true
				}
			}
		case "!=":
			if lv.kind == rv.kind {
				switch lv.kind {
				case "int":
					return evalVal{kind: "bool", b: lv.i != rv.i}, true
				case "bool":
					return evalVal{kind: "bool", b: lv.b != rv.b}, true
				case "string":
					return evalVal{kind: "bool", b: lv.s != rv.s}, true
				}
			}
		case "<", "<=", ">", ">=":
			if lv.kind == "int" && rv.kind == "int" {
				switch op {
				case "<":
					return evalVal{kind: "bool", b: lv.i < rv.i}, true
				case "<=":
					return evalVal{kind: "bool", b: lv.i <= rv.i}, true
				case ">":
					return evalVal{kind: "bool", b: lv.i > rv.i}, true
				case ">=":
					return evalVal{kind: "bool", b: lv.i >= rv.i}, true
				}
			}
		}
	case "call_expression":
		fnNode := n.ChildByFieldName("function", lang)
		argsNode := n.ChildByFieldName("arguments", lang)
		if fnNode == nil || argsNode == nil {
			return evalVal{}, false
		}
		callee := string(src[fnNode.StartByte():fnNode.EndByte()])
		args := collectArgNodes(argsNode)
		if callee == "len" && len(args) == 1 {
			v, ok := evalCSTNode(args[0], env, fns, lang, src, budget)
			if ok && v.kind == "string" {
				return evalVal{kind: "int", i: int64(len(v.s))}, true
			}
			return evalVal{}, false
		}
		sp, ok := fns[callee]
		if !ok || sp.body == nil || len(args) != len(sp.params) {
			return evalVal{}, false
		}
		cEnv := make(map[string]evalVal, len(sp.params))
		for i, a := range args {
			if a != nil && a.Type(lang) == "named_argument" {
				a = a.ChildByFieldName("value", lang)
			}
			av, aok := evalCSTNode(a, env, fns, lang, src, budget)
			if !aok {
				return evalVal{}, false
			}
			cEnv[sp.params[i].name] = av
		}
		if sp.body.Type(lang) != "block" {
			return evalCSTNode(sp.body, cEnv, fns, lang, src, budget)
		}
		ret, returned, bok := evalCSTBlock(sp.body, cEnv, fns, lang, src, budget)
		return ret, bok && returned
	}
	return evalVal{}, false
}

func evalCSTBlock(blk *gotreesitter.Node, env map[string]evalVal, fns map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte, budget *int) (evalVal, bool, bool) {
	if blk == nil || *budget <= 0 {
		return evalVal{}, false, false
	}
	if blk.Type(lang) != "block" {
		v, ok := evalCSTNode(blk, env, fns, lang, src, budget)
		return v, true, ok
	}
	var stmtList *gotreesitter.Node
	for i := 0; i < int(blk.NamedChildCount()); i++ {
		if c := blk.NamedChild(i); c != nil && c.Type(lang) == "statement_list" {
			stmtList = c
			break
		}
	}
	if stmtList == nil {
		return evalVal{}, false, true
	}
	var stmts []*gotreesitter.Node
	for i := 0; i < int(stmtList.NamedChildCount()); i++ {
		c := stmtList.NamedChild(i)
		if c != nil && c.Type(lang) != "comment" {
			stmts = append(stmts, c)
		}
	}
	for idx, st := range stmts {
		isLast := idx == len(stmts)-1
		switch st.Type(lang) {
		case "return_statement":
			var expr *gotreesitter.Node
			for k := 0; k < int(st.NamedChildCount()); k++ {
				ch := st.NamedChild(k)
				if ch != nil && ch.Type(lang) == "expression_list" && ch.NamedChildCount() > 0 {
					expr = ch.NamedChild(0)
					break
				} else if ch != nil {
					expr = ch
					break
				}
			}
			v, ok := evalCSTNode(expr, env, fns, lang, src, budget)
			return v, true, ok
		case "let_declaration":
			nn := st.ChildByFieldName("name", lang)
			vn := st.ChildByFieldName("value", lang)
			if nn == nil || vn == nil {
				return evalVal{}, false, false
			}
			v, ok := evalCSTNode(vn, env, fns, lang, src, budget)
			if !ok {
				return evalVal{}, false, false
			}
			env[string(src[nn.StartByte():nn.EndByte()])] = v
		case "guard_statement":
			cv, ok := evalCSTNode(st.ChildByFieldName("condition", lang), env, fns, lang, src, budget)
			if !ok || cv.kind != "bool" {
				return evalVal{}, false, false
			}
			if !cv.b {
				return evalCSTBlock(st.ChildByFieldName("body", lang), env, fns, lang, src, budget)
			}
		case "if_statement":
			cv, ok := evalCSTNode(st.ChildByFieldName("condition", lang), env, fns, lang, src, budget)
			if !ok || cv.kind != "bool" {
				return evalVal{}, false, false
			}
			if cv.b {
				v, ret, ok := evalCSTBlock(st.ChildByFieldName("consequence", lang), env, fns, lang, src, budget)
				if !ok || ret {
					return v, ret, ok
				}
			} else if alt := st.ChildByFieldName("alternative", lang); alt != nil {
				v, ret, ok := evalCSTBlock(alt, env, fns, lang, src, budget)
				if !ok || ret {
					return v, ret, ok
				}
			}
		default:
			if isLast {
				target := st
				if st.Type(lang) == "expression_statement" && st.NamedChildCount() > 0 {
					target = st.NamedChild(0)
				}
				v, ok := evalCSTNode(target, env, fns, lang, src, budget)
				return v, true, ok
			}
		}
	}
	return evalVal{}, false, true
}

// ---------- Inter-Procedural Locked Deadlock-Freedom Prover ----------

func verifyLockOrdering(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []ProofItem {
	type lockTarget struct {
		id   string
		line int
		col  int
		node *gotreesitter.Node
	}
	lockedNodes := make(map[string]lockTarget)
	var ordered []string

	var collectLocks func(n *gotreesitter.Node, implType string, implLocked bool)
	collectLocks = func(n *gotreesitter.Node, implType string, implLocked bool) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "impl_block":
			tn := n.ChildByFieldName("type", lang)
			recv := implType
			if tn != nil {
				recv = string(src[tn.StartByte():tn.EndByte()])
			}
			lk := n.ChildByFieldName("locked", lang) != nil
			for _, item := range implBodyItems(n, lang) {
				collectLocks(item, recv, lk)
			}
			return
		case "fn_declaration":
			nn := n.ChildByFieldName("name", lang)
			if nn == nil {
				break
			}
			fn := string(src[nn.StartByte():nn.EndByte()])
			if implLocked || n.ChildByFieldName("locked", lang) != nil {
				id := fn
				if implType != "" {
					id = implType + "." + fn
				}
				pt := n.StartPoint()
				lockedNodes[id] = lockTarget{id: id, line: int(pt.Row) + 1, col: int(pt.Column) + 1, node: n}
				ordered = append(ordered, id)
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collectLocks(n.NamedChild(i), implType, implLocked)
		}
	}
	collectLocks(root, "", false)

	if len(ordered) < 2 {
		return nil
	}

	// Build edges from locked fn/method to other locked fn/methods it calls.
	adj := make(map[string][]string)
	for _, srcID := range ordered {
		lt := lockedNodes[srcID]
		srcRecv := ""
		if idx := strings.IndexByte(srcID, '.'); idx >= 0 {
			srcRecv = srcID[:idx]
		}
		seenEdge := make(map[string]bool)
		var walkCalls func(cur *gotreesitter.Node)
		walkCalls = func(cur *gotreesitter.Node) {
			if cur == nil {
				return
			}
			if cur.Type(lang) == "call_expression" {
				if fn := cur.ChildByFieldName("function", lang); fn != nil {
					ft := string(src[fn.StartByte():fn.EndByte()])
					targetID := ""
					if _, ok := lockedNodes[ft]; ok {
						targetID = ft
					} else if idx := strings.LastIndexByte(ft, '.'); idx >= 0 {
						methodName := ft[idx+1:]
						// Match receiverless or cross-type method call (exclude self.foo which preScan handles)
						if srcRecv != "" && strings.HasPrefix(ft, "self.") {
							targetID = srcRecv + "." + methodName
						} else {
							for _, cand := range ordered {
								if strings.HasSuffix(cand, "."+methodName) {
									targetID = cand
									break
								}
							}
						}
					}
					if targetID != "" && targetID != srcID && !seenEdge[targetID] {
						seenEdge[targetID] = true
						adj[srcID] = append(adj[srcID], targetID)
					}
				}
			}
			for i := 0; i < int(cur.NamedChildCount()); i++ {
				walkCalls(cur.NamedChild(i))
			}
		}
		walkCalls(lt.node.ChildByFieldName("body", lang))
	}

	// DFS for cycle
	state := make(map[string]int) // 0=unvisited, 1=visiting, 2=done
	var stack []string
	var cycle []string
	var dfs func(u string) bool
	dfs = func(u string) bool {
		state[u] = 1
		stack = append(stack, u)
		for _, v := range adj[u] {
			if state[v] == 1 {
				for i, s := range stack {
					if s == v {
						cycle = append(append([]string(nil), stack[i:]...), v)
						break
					}
				}
				return true
			}
			if state[v] == 0 {
				if dfs(v) {
					return true
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[u] = 2
		return false
	}

	sort.Strings(ordered)
	for _, u := range ordered {
		if state[u] == 0 {
			if dfs(u) {
				lt := lockedNodes[cycle[0]]
				return []ProofItem{{
					Kind:           "lock-order",
					Name:           cycle[0],
					Line:           lt.line,
					Col:            lt.col,
					Goal:           "acyclic lock acquisition order",
					Status:         ProofDisproved,
					Tactic:         "call_graph",
					Detail:         "potential lock-order deadlock cycle: " + strings.Join(cycle, " -> "),
					Counterexample: strings.Join(cycle, " -> "),
				}}
			}
		}
	}

	first := lockedNodes[ordered[0]]
	return []ProofItem{{
		Kind:   "lock-order",
		Name:   fmt.Sprintf("%d locked targets", len(ordered)),
		Line:   first.line,
		Col:    first.col,
		Goal:   "acyclic lock acquisition order",
		Status: ProofProved,
		Tactic: "call_graph",
		Detail: fmt.Sprintf("lock graph across %d locked functions/methods is acyclic", len(ordered)),
	}}
}

// ---------- Lean 4 & SMT-LIB2 Sidecar Export / Invocation ----------

func ExportLean4(th theoremSpec, src []byte) string {
	var b strings.Builder
	fmt.Fprintf(&b, "theorem %s", th.name)
	for _, p := range th.params {
		lt := "Int"
		switch p.typ {
		case "bool":
			lt = "Bool"
		case "string":
			lt = "String"
		}
		fmt.Fprintf(&b, " (%s : %s)", p.name, lt)
	}
	b.WriteString(" : ")
	if len(th.requires) > 0 {
		for _, r := range th.requires {
			fmt.Fprintf(&b, "(%s) -> ", string(src[r.StartByte():r.EndByte()]))
		}
	}
	b.WriteString(string(src[th.goal.StartByte():th.goal.EndByte()]))
	b.WriteString(" := by\n  omega\n")
	return b.String()
}

func ExportSMTLIB2(th theoremSpec, lang *gotreesitter.Language, src []byte) string {
	var b strings.Builder
	b.WriteString("(set-logic ALL)\n")
	for _, p := range th.params {
		st := "Int"
		switch p.typ {
		case "bool":
			st = "Bool"
		case "string":
			st = "String"
		}
		fmt.Fprintf(&b, "(declare-const %s %s)\n", p.name, st)
	}
	for _, r := range th.requires {
		fmt.Fprintf(&b, "(assert %s)\n", exprToSMTLIB2(r, lang, src))
	}
	fmt.Fprintf(&b, "(assert (not %s))\n(check-sat)\n", exprToSMTLIB2(th.goal, lang, src))
	return b.String()
}

func exprToSMTLIB2(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if n == nil {
		return "true"
	}
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "true", "false", "int_literal", "identifier":
		return string(src[n.StartByte():n.EndByte()])
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "!" {
			return "(not " + exprToSMTLIB2(n.ChildByFieldName("operand", lang), lang, src) + ")"
		}
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "-" {
			return "(- " + exprToSMTLIB2(n.ChildByFieldName("operand", lang), lang, src) + ")"
		}
	case "binary_expression":
		opNode := n.ChildByFieldName("operator", lang)
		if opNode != nil {
			op := string(src[opNode.StartByte():opNode.EndByte()])
			smtOp := op
			switch op {
			case "&&":
				smtOp = "and"
			case "||":
				smtOp = "or"
			case "==":
				smtOp = "="
			case "!=":
				return fmt.Sprintf("(distinct %s %s)",
					exprToSMTLIB2(n.ChildByFieldName("left", lang), lang, src),
					exprToSMTLIB2(n.ChildByFieldName("right", lang), lang, src))
			}
			return fmt.Sprintf("(%s %s %s)", smtOp,
				exprToSMTLIB2(n.ChildByFieldName("left", lang), lang, src),
				exprToSMTLIB2(n.ChildByFieldName("right", lang), lang, src))
		}
	}
	return string(src[n.StartByte():n.EndByte()])
}

func verifyWithExternalProver(item ProofItem, th theoremSpec, opts VerifyOptions, lang *gotreesitter.Language, src []byte) ProofItem {
	item.Tactic = th.tactic
	bin := opts.ProverCmd
	if bin == "" {
		bin = os.Getenv("FW_PROVER_CMD")
	}
	if bin == "" {
		bin = th.tactic
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		item.Status = ProofSkipped
		item.Detail = fmt.Sprintf("external prover %q not installed (using auto/algebra/bounds/decide recommended)", bin)
		return item
	}

	tmpDir, err := os.MkdirTemp("", "fw-prover-*")
	if err != nil {
		item.Status = ProofSkipped
		item.Detail = err.Error()
		return item
	}
	defer os.RemoveAll(tmpDir)

	var filePath, content string
	if th.tactic == "z3" || strings.Contains(filepath.Base(resolved), "z3") {
		filePath = filepath.Join(tmpDir, "goal.smt2")
		content = ExportSMTLIB2(th, lang, src)
	} else {
		filePath = filepath.Join(tmpDir, "Goal.lean")
		content = ExportLean4(th, src)
	}
	if err := os.WriteFile(filePath, []byte(content), 0o600); err != nil {
		item.Status = ProofSkipped
		item.Detail = err.Error()
		return item
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	outBytes, runErr := exec.CommandContext(ctx, resolved, filePath).CombinedOutput()
	outStr := strings.TrimSpace(string(outBytes))
	if th.tactic == "z3" {
		if runErr == nil && strings.HasPrefix(outStr, "unsat") {
			item.Status = ProofProved
			item.Detail = "proved unsat by external Z3 sidecar"
			return item
		}
		if strings.HasPrefix(outStr, "sat") {
			item.Status = ProofDisproved
			item.Detail = "satisfiable negation found by external Z3 sidecar"
			return item
		}
	} else if runErr == nil {
		item.Status = ProofProved
		item.Detail = "checked by external Lean sidecar"
		return item
	}
	item.Status = ProofSkipped
	item.Detail = fmt.Sprintf("external prover %s failed: %v (%s)", bin, runErr, outStr)
	return item
}

// ExportTheoremArtifacts returns Lean 4 and SMT-LIB2 representations of theorem `name` if found.
func ExportTheoremArtifacts(source []byte, name string) (lean4, smt2 string, found bool, err error) {
	lang, err := getFWLanguage()
	if err != nil {
		return "", "", false, err
	}
	tree, err := gotreesitter.NewParser(lang).Parse(source)
	if err != nil {
		return "", "", false, err
	}
	defer tree.Release()
	root := tree.RootNode()
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || found {
			return
		}
		if n.Type(lang) == "theorem_declaration" {
			th := parseTheoremSpec(n, lang, source)
			if name == "" || th.name == name {
				lean4 = ExportLean4(th, source)
				smt2 = ExportSMTLIB2(th, lang, source)
				found = true
				return
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return lean4, smt2, found, nil
}

// TheoremArtifact holds exported Lean 4 and SMT-LIB2 obligations for a theorem.
type TheoremArtifact struct {
	Name  string
	Lean4 string
	SMT2  string
}

// ExportAllTheoremArtifacts extracts Lean 4 and SMT-LIB2 artifacts for all theorems in source.
func ExportAllTheoremArtifacts(source []byte) ([]TheoremArtifact, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return nil, err
	}
	tree, err := gotreesitter.NewParser(lang).Parse(source)
	if err != nil {
		return nil, err
	}
	defer tree.Release()
	var out []TheoremArtifact
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "theorem_declaration" {
			th := parseTheoremSpec(n, lang, source)
			out = append(out, TheoremArtifact{
				Name:  th.name,
				Lean4: ExportLean4(th, source),
				SMT2:  ExportSMTLIB2(th, lang, source),
			})
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(tree.RootNode())
	return out, nil
}

func extractFirstReturnName(fnNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if fnNode == nil || lang == nil {
		return ""
	}
	rn := fnNode.ChildByFieldName("result", lang)
	if rn == nil || rn.Type(lang) != "parameter_list" {
		return ""
	}
	for i := 0; i < int(rn.NamedChildCount()); i++ {
		pd := rn.NamedChild(i)
		if pd == nil || pd.Type(lang) != "parameter_declaration" {
			continue
		}
		for j := 0; j < int(pd.ChildCount()); j++ {
			if pd.FieldNameForChild(j, lang) == "name" {
				if nm := pd.Child(j); nm != nil {
					return string(src[nm.StartByte():nm.EndByte()])
				}
			}
		}
	}
	return ""
}

func unwrapParensNode(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	for n != nil && n.Type(lang) == "parenthesized_expression" && n.NamedChildCount() > 0 {
		n = n.NamedChild(0)
	}
	return n
}

func (t *fwTranspiler) isEnsuresProved(ensNode *gotreesitter.Node) bool {
	if t.proofReport == nil || ensNode == nil {
		return false
	}
	startB := ensNode.StartByte()
	endB := ensNode.EndByte()
	pt := ensNode.StartPoint()
	line := int(pt.Row) + 1
	col := int(pt.Column) + 1
	for _, it := range t.proofReport.Items {
		if it.Kind != "ensures" || it.Status != ProofProved {
			continue
		}
		if it.StartByte != 0 || it.EndByte != 0 {
			if it.StartByte == startB && it.EndByte == endB {
				return true
			}
			continue
		}
		if it.Line == line && it.Col == col {
			return true
		}
	}
	return false
}

func (t *fwTranspiler) wrapFnWithContract(n *gotreesitter.Node, resultNode *gotreesitter.Node, resultText string, bodyCode string) string {
	contract := t.childByField(n, "contract")
	if contract == nil {
		return bodyCode
	}
	var reqConds []*gotreesitter.Node
	var unprovedEns []*gotreesitter.Node
	for i := 0; i < int(contract.NamedChildCount()); i++ {
		cl := contract.NamedChild(i)
		if cl == nil {
			continue
		}
		cond := t.childByField(cl, "cond")
		if cond == nil {
			continue
		}
		switch t.nodeType(cl) {
		case "requires_clause":
			reqConds = append(reqConds, cond)
		case "ensures_clause":
			if !t.isEnsuresProved(cond) {
				unprovedEns = append(unprovedEns, cond)
			}
		}
	}

	if len(unprovedEns) > 0 {
		retTypes := t.extractFnReturnTypeTexts(resultNode, resultText, t.implReceiver)
		if len(retTypes) > 0 {
			sigRes := strings.TrimSpace(resultText)
			if len(retTypes) > 1 && !strings.HasPrefix(sigRes, "(") {
				sigRes = "(" + strings.Join(retTypes, ", ") + ")"
			}
			var wb strings.Builder
			wb.WriteString("{\n")
			retName := extractFirstReturnName(n, t.lang, t.src)
			if len(retTypes) == 1 {
				fmt.Fprintf(&wb, "\tresult := func() %s %s()\n", sigRes, indentLinesAfterFirst(bodyCode, "\t"))
				wb.WriteString("\t_ = result\n")
				if retName != "" && retName != "result" {
					fmt.Fprintf(&wb, "\t%s = result\n", retName)
				}
				for _, ec := range unprovedEns {
					t.registerBinding("result", parseTypeString(retTypes[0]))
					fmt.Fprintf(&wb, "\tif !(%s) {\n\t\tpanic(%s)\n\t}\n",
						t.emit(ec), strconv.Quote("contract ensures failed: "+t.text(ec)))
				}
				wb.WriteString("\treturn result\n}")
			} else {
				lhs := make([]string, len(retTypes))
				for i := range retTypes {
					lhs[i] = fmt.Sprintf("_ensR%d", i)
				}
				fmt.Fprintf(&wb, "\t%s := func() %s %s()\n", strings.Join(lhs, ", "), sigRes, indentLinesAfterFirst(bodyCode, "\t"))
				wb.WriteString("\tresult := _ensR0\n\t_ = result\n")
				if retName != "" && retName != "result" {
					fmt.Fprintf(&wb, "\t%s = _ensR0\n", retName)
				}
				for _, ec := range unprovedEns {
					t.registerBinding("result", parseTypeString(retTypes[0]))
					fmt.Fprintf(&wb, "\tif !(%s) {\n\t\tpanic(%s)\n\t}\n",
						t.emit(ec), strconv.Quote("contract ensures failed: "+t.text(ec)))
				}
				fmt.Fprintf(&wb, "\treturn %s\n}", strings.Join(lhs, ", "))
			}
			bodyCode = wb.String()
		}
	}

	if len(reqConds) > 0 {
		fnName := ""
		if nn := t.childByField(n, "name"); nn != nil {
			fnName = t.text(nn)
		}
		var reqBuf strings.Builder
		if t.implReceiver == "" && fnName != "" && t.proofReport != nil && t.proofReport.CanEraseRequires(fnName) {
			reqBuf.WriteString("\t// requires erased: all in-file callers statically proved\n")
		} else {
			for _, rc := range reqConds {
				fmt.Fprintf(&reqBuf, "\tif !(%s) {\n\t\tpanic(%s)\n\t}\n",
					t.emit(rc), strconv.Quote("contract requires failed: "+t.text(rc)))
			}
		}
		if idx := strings.IndexByte(bodyCode, '{'); idx >= 0 {
			rest := strings.TrimPrefix(bodyCode[idx+1:], "\n")
			bodyCode = bodyCode[:idx+1] + "\n" + reqBuf.String() + rest
		}
	}
	return bodyCode
}

// emitStructRefinementValidator generates `func (self S) Validate() error` from
// field `where` clauses and struct `invariant` clauses.
func (t *fwTranspiler) emitStructRefinementValidator(n *gotreesitter.Node, structName, typeParams string, hasMutex bool) string {
	fields := make(map[string]bool)
	type checkSpec struct {
		label string
		cond  *gotreesitter.Node
	}
	var checks []checkSpec
	for i := 0; i < int(n.NamedChildCount()); i++ {
		ch := n.NamedChild(i)
		if ch == nil {
			continue
		}
		switch t.nodeType(ch) {
		case "struct_field_decl":
			fn := t.childByField(ch, "name")
			if fn != nil {
				fname := t.text(fn)
				fields[fname] = true
				if wn := t.childByField(ch, "where"); wn != nil {
					checks = append(checks, checkSpec{label: fname + " " + t.text(wn), cond: wn})
				}
			}
		case "struct_invariant":
			if cn := t.childByField(ch, "cond"); cn != nil {
				checks = append(checks, checkSpec{label: t.text(cn), cond: cn})
			}
		}
	}
	if len(checks) == 0 {
		return ""
	}
	// Only emit top-level method receivers (Go forbids methods on local types inside functions).
	if n.Parent() != nil && t.nodeType(n.Parent()) != "source_file" {
		return ""
	}
	t.needsFmt = true
	recvType := structName + typeParams
	if hasMutex {
		recvType = "*" + recvType
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\nfunc (self %s) Validate() error {\n", recvType)
	for _, chk := range checks {
		condCode := t.rewriteStructFieldExpr(chk.cond, fields)
		fmt.Fprintf(&b, "\tif !(%s) {\n\t\treturn fmt.Errorf(%s)\n\t}\n",
			condCode, strconv.Quote(fmt.Sprintf("%s validation failed: %s", structName, chk.label)))
	}
	b.WriteString("\treturn nil\n}")
	return b.String()
}

func (t *fwTranspiler) rewriteStructFieldExpr(n *gotreesitter.Node, fields map[string]bool) string {
	if n == nil {
		return ""
	}
	var rewrite func(cur *gotreesitter.Node) string
	rewrite = func(cur *gotreesitter.Node) string {
		if cur == nil {
			return ""
		}
		nt := t.nodeType(cur)
		if nt == "identifier" {
			name := t.text(cur)
			if fields[name] {
				if par := cur.Parent(); par != nil {
					pt := t.nodeType(par)
					if pt == "selector_expression" && par.ChildByFieldName("field", t.lang) == cur {
						return name
					}
					if pt == "call_expression" && par.ChildByFieldName("function", t.lang) == cur {
						return name
					}
				}
				return "self." + name
			}
			return name
		}
		if cur.ChildCount() == 0 {
			return t.text(cur)
		}
		var b strings.Builder
		prev := cur.StartByte()
		for i := 0; i < cur.ChildCount(); i++ {
			ch := cur.Child(i)
			if ch == nil {
				continue
			}
			if ch.StartByte() > prev {
				b.Write(t.src[prev:ch.StartByte()])
			}
			b.WriteString(rewrite(ch))
			prev = ch.EndByte()
		}
		if cur.EndByte() > prev {
			b.Write(t.src[prev:cur.EndByte()])
		}
		return b.String()
	}
	return rewrite(n)
}

func (t *fwTranspiler) emitTheoremDecl(n *gotreesitter.Node) string {
	name := ""
	if nn := t.childByField(n, "name"); nn != nil {
		name = t.text(nn)
	}
	tactic := "auto"
	status := "proved"
	if t.proofReport != nil {
		line := int(n.StartPoint().Row) + 1
		for _, it := range t.proofReport.Items {
			if it.Kind == "theorem" && it.Line == line {
				status = string(it.Status)
				if it.Tactic != "" {
					tactic = it.Tactic
				}
				break
			}
		}
	}
	return fmt.Sprintf("// theorem %s: %s (by %s) — erased at compile time", name, status, tactic)
}
