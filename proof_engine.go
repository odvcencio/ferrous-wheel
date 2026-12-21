package ferrouswheel

import (
	"context"
	"fmt"
	"math"
	"math/big"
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
	File           string      `json:"file,omitempty"`
	Goal           string      `json:"goal,omitempty"`
	Status         ProofStatus `json:"status"`
	Tactic         string      `json:"tactic,omitempty"`
	Detail         string      `json:"detail,omitempty"`
	Counterexample string      `json:"counterexample,omitempty"`
	Trace          []string    `json:"trace,omitempty"`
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
	Strict                 bool
	ProverCmd              string
	Prover                 string // "" / "builtin" / "auto" / "z3" / "cvc5" / "lean"
	Explain                bool
	OverflowMode           string
	OverflowCheck          bool
	DisableRequiresErasure bool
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
		loc := fmt.Sprintf("line %d", it.Line)
		if it.File != "" {
			loc = fmt.Sprintf("%s:%d", it.File, it.Line)
		}
		fmt.Fprintf(&b, "%s %s: [%s] %s: %s (%s", icon, loc, it.Kind, it.Name, it.Status, it.Tactic)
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

// FormatExplain renders each proof item together with its derivation trace.
func (r *ProofReport) FormatExplain() string {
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
		loc := fmt.Sprintf("line %d", it.Line)
		if it.File != "" {
			loc = fmt.Sprintf("%s:%d", it.File, it.Line)
		}
		fmt.Fprintf(&b, "%s %s: [%s] %s: %s (%s", icon, loc, it.Kind, it.Name, it.Status, it.Tactic)
		if it.Detail != "" {
			fmt.Fprintf(&b, ": %s", it.Detail)
		}
		b.WriteString(")")
		if it.Counterexample != "" {
			fmt.Fprintf(&b, " | counterexample: %s", it.Counterexample)
		}
		b.WriteByte('\n')
		if it.Goal != "" && len(it.Trace) > 0 {
			fmt.Fprintf(&b, "  goal: %s\n", it.Goal)
		}
		for _, step := range it.Trace {
			fmt.Fprintf(&b, "  -> %s\n", step)
		}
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
	file     string
	src      []byte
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
	file        string
	src         []byte
	node        *gotreesitter.Node
	fields      map[string]string
	fieldWheres []*gotreesitter.Node
	invariants  []*gotreesitter.Node
}

func specSource(spSrc, fallback []byte) []byte {
	if len(spSrc) > 0 {
		return spSrc
	}
	return fallback
}

type callSiteStats struct {
	calls     int
	allProved bool
	escaped   bool
}

type verifyContext struct {
	file          string
	pkgContracts  map[string]*fnContractSpec
	pkgPureFuncs  map[string]*fnContractSpec
	pkgStructs    map[string]*structRefinementSpec
	sharedStats   map[string]*callSiteStats
	skipLockOrder bool
	skipTCB       bool
	skipErasure   bool
}

type theoremSpec struct {
	name     string
	node     *gotreesitter.Node
	params   []proofParam
	requires []*gotreesitter.Node
	goal     *gotreesitter.Node
	tactic   string
}

func collectVerificationSpecs(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, file string) (fnContracts map[string]*fnContractSpec, pureFuncs map[string]*fnContractSpec, structs map[string]*structRefinementSpec) {
	fnContracts = make(map[string]*fnContractSpec)
	pureFuncs = make(map[string]*fnContractSpec)
	structs = make(map[string]*structRefinementSpec)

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
					file:   file,
					src:    src,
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
				file:   file,
				src:    src,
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
	return fnContracts, pureFuncs, structs
}

func verifyParsedSource(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, env *TypeEnv, opts VerifyOptions) *ProofReport {
	return verifyParsedSourceWithContext(root, lang, src, env, opts, nil)
}

func verifyParsedSourceWithContext(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, env *TypeEnv, opts VerifyOptions, vctx *verifyContext) *ProofReport {
	report := &ProofReport{}
	if root == nil || lang == nil {
		return report
	}

	curFile := ""
	if vctx != nil {
		curFile = vctx.file
	}
	localContracts, localPure, localStructs := collectVerificationSpecs(root, lang, src, curFile)

	fnContracts := make(map[string]*fnContractSpec, len(localContracts))
	pureFuncs := make(map[string]*fnContractSpec, len(localPure))
	structs := make(map[string]*structRefinementSpec, len(localStructs))
	if vctx != nil {
		for k, v := range vctx.pkgContracts {
			fnContracts[k] = v
		}
		for k, v := range vctx.pkgPureFuncs {
			pureFuncs[k] = v
		}
		for k, v := range vctx.pkgStructs {
			structs[k] = v
		}
	}
	// Same-file declarations take precedence if shadowed.
	for k, v := range localContracts {
		fnContracts[k] = v
	}
	for k, v := range localPure {
		pureFuncs[k] = v
	}
	for k, v := range localStructs {
		structs[k] = v
	}

	// 1. Verify all theorem declarations
	var theorems []theoremSpec
	var verifyTheorems func(n *gotreesitter.Node)
	verifyTheorems = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "theorem_declaration" {
			th := parseTheoremSpec(n, lang, src)
			theorems = append(theorems, th)
			it := verifyTheoremWithStructs(th, pureFuncs, structs, lang, src, opts, curFile)
			report.Items = append(report.Items, it)
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			verifyTheorems(n.NamedChild(i))
		}
	}
	verifyTheorems(root)

	// 2. Verify function `ensures` contracts across body paths (only functions declared in this file)
	mode := OverflowUnboundedZ
	if m, err := NormalizeOverflowMode(opts.OverflowMode); err == nil {
		mode = m
	}
	report.OverflowMode = string(mode)

	var sortedFns []*fnContractSpec
	for _, sp := range localContracts {
		sortedFns = append(sortedFns, sp)
	}
	// Also include functions with decreases_clause or loop invariants even without requires/ensures.
	seenIR := make(map[string]bool, len(localContracts))
	for _, sp := range sortedFns {
		seenIR[sp.name] = true
	}
	var irExtra []*fnContractSpec
	for key, sp := range localPure {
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
			it := verifyFnEnsuresWithStructs(sp, ens, pureFuncs, structs, lang, src, opts, curFile)
			if it.Status == ProofRuntime {
				if irIt, ok := VerifyFnEnsuresViaIR(sp, ens, lang, src); ok && irIt.Status != ProofRuntime {
					if opts.Explain {
						irIt.Trace = append(append([]string(nil), it.Trace...), fmt.Sprintf("retried via SSA IR cfg: %s (%s)", irIt.Status, irIt.Detail))
					}
					it = irIt
				}
			}
			if it.Status == ProofRuntime || it.Status == ProofBounded {
				it = tryExternalProverFallback(it, sp.params, sp.requires, ens, opts, lang, src)
			}
			report.Items = append(report.Items, it)
		}
	}

	// 2b. Verify SSA IR loop invariants & recursive termination (`decreases`)
	mutuallyRecursive := detectMutualRecursion(pureFuncs, lang, src)
	allVerifiedFns := append(append([]*fnContractSpec(nil), sortedFns...), irExtra...)
	for _, sp := range allVerifiedFns {
		hasDec := sp.node != nil && nodeTreeContainsType(sp.node.ChildByFieldName("contract", lang), lang, "decreases_clause")
		hasInv := sp.body != nil && (nodeTreeContainsType(sp.body, lang, "loop_invariant_clause") || nodeTreeContainsType(sp.body, lang, "invariant_statement"))
		if !hasDec && !hasInv {
			continue
		}
		if irFn, err := LowerFnToIR(sp, lang, src); err == nil {
			irItems := VerifyIRFunctionWithStructs(irFn, sp, structs, lang, src)
			if hasDec && mutuallyRecursive[sp.name] {
				replaced := false
				for i := range irItems {
					if irItems[i].Kind == "termination" {
						irItems[i].Status = ProofRuntime
						irItems[i].Detail = "function participates in mutual recursion cycle; termination cannot be statically proved"
						replaced = true
					}
				}
				if !replaced && irFn.Decreases != nil {
					irItems = append(irItems, ProofItem{
						Kind:   "termination",
						Name:   sp.name,
						Line:   irFn.DecreasesLine,
						Col:    irFn.DecreasesCol,
						Goal:   irText(irFn.Decreases, src),
						Status: ProofRuntime,
						Tactic: "decreases",
						Detail: "function participates in mutual recursion cycle; termination cannot be statically proved",
					})
				}
			}
			if opts.Explain {
				for i := range irItems {
					irItems[i].Trace = append(irItems[i].Trace, fmt.Sprintf("ir tactic %s: %s (%s)", irItems[i].Tactic, irItems[i].Status, irItems[i].Detail))
				}
			}
			report.Items = append(report.Items, irItems...)
		}
	}

	// 2b-ii. Verify slice index bounds safety inside verified functions/loops.
	for _, sp := range allVerifiedFns {
		if items := verifySliceBoundsInFn(sp, structs, env, lang, src, opts, curFile); len(items) > 0 {
			report.Items = append(report.Items, items...)
		}
	}

	// 2c. Machine-integer overflow checking across contract functions and theorems
	overflowRiskByFn := make(map[string]bool)
	recordOverflow := func(owner string, obs []OverflowObligation) {
		for _, ob := range obs {
			if ob.ProvenNoOverflow {
				continue
			}
			overflowRiskByFn[owner] = true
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
					Name:           owner,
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
	for _, sp := range sortedFns {
		recordOverflow(sp.name, CheckFnOverflow(sp, lang, src))
	}
	for _, th := range theorems {
		thDom := newBoundsDomain()
		for _, p := range th.params {
			assumeStructRefinements(thDom, p, structs, lang, src, nil, "")
		}
		for _, req := range th.requires {
			thDom.assumeExpr(req, lang, src, true)
		}
		recordOverflow(th.name, CheckExprOverflow(th.goal, th.params, thDom, lang, src))
	}

	// Do not erase `ensures` checks when overflow obligations remain unproven under bv64/checked modes.
	if mode == OverflowBV64 || mode == OverflowChecked {
		for i := range report.Items {
			it := &report.Items[i]
			if it.Kind == "ensures" && it.Status == ProofProved && overflowRiskByFn[it.Name] {
				it.Status = ProofRuntime
				it.Tactic = string(mode)
				it.Detail = "ensures runtime check retained because overflow obligations remain unproven under " + string(mode)
			}
		}
	}

	// 3. Verify call sites against `requires` contracts & struct composite literals against `where`/`invariant`
	var stats map[string]*callSiteStats
	if vctx != nil && vctx.sharedStats != nil {
		stats = vctx.sharedStats
	}
	skipErasure := opts.DisableRequiresErasure || (vctx != nil && vctx.skipErasure)
	verifyCallAndStructSitesWithStats(root, lang, src, fnContracts, structs, report, stats, skipErasure, opts.Explain, curFile)
	if opts.DisableRequiresErasure {
		report.ErasedRequires = nil
	}

	// 4. Inter-procedural locked deadlock-freedom analysis
	if vctx == nil || !vctx.skipLockOrder {
		if dlItems := verifyLockOrdering(root, lang, src); len(dlItems) > 0 {
			report.Items = append(report.Items, dlItems...)
		}
	}

	// Stamp file name on all items produced for this unit.
	if curFile != "" {
		for i := range report.Items {
			if report.Items[i].File == "" {
				report.Items[i].File = curFile
			}
		}
	}

	// 5. Build unified TCB / explicit assumptions report
	if vctx == nil || !vctx.skipTCB {
		if tcb, err := BuildTCBReport(src, report, string(mode), len(report.OverflowRisks)); err == nil {
			report.TCB = tcb
		}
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
	return verifyTheoremWithStructs(th, pureFuncs, nil, lang, src, opts, "")
}

func verifyTheoremWithStructs(th theoremSpec, pureFuncs map[string]*fnContractSpec, structs map[string]*structRefinementSpec, lang *gotreesitter.Language, src []byte, opts VerifyOptions, curFile string) ProofItem {
	pt := th.node.StartPoint()
	item := ProofItem{
		Kind: "theorem",
		Name: th.name,
		Line: int(pt.Row) + 1,
		Col:  int(pt.Column) + 1,
		File: curFile,
	}
	if th.goal == nil {
		item.Status = ProofDisproved
		item.Tactic = th.tactic
		item.Detail = "missing goal expression"
		return item
	}
	item.Goal = string(src[th.goal.StartByte():th.goal.EndByte()])

	var trace []string
	addTrace := func(msg string) {
		if opts.Explain {
			trace = append(trace, msg)
		}
	}
	baseDom := newBoundsDomain()
	for _, p := range th.params {
		var pTrace *[]string
		if opts.Explain {
			pTrace = &trace
		}
		assumeStructRefinements(baseDom, p, structs, lang, src, pTrace, curFile)
	}
	for _, req := range th.requires {
		baseDom.assumeExpr(req, lang, src, true)
		addTrace("assume requires: " + string(src[req.StartByte():req.EndByte()]))
	}
	attachTrace := func(it ProofItem) ProofItem {
		if opts.Explain && len(trace) > 0 {
			it.Trace = append(append([]string(nil), trace...), it.Trace...)
		}
		return it
	}

	switch th.tactic {
	case "truth_table":
		out, ok := proveTruthTable(th.params, th.requires, th.goal, lang, src)
		if ok {
			addTrace(fmt.Sprintf("truth_table: %s (%s)", out.status, out.detail))
		}
		return attachTrace(finalizeTheoremTactic(item, out, ok))
	case "algebra":
		out, ok := proveAlgebra(th.requires, th.goal, lang, src)
		if ok {
			addTrace(fmt.Sprintf("algebra: %s (%s)", out.status, out.detail))
		}
		return attachTrace(finalizeTheoremTactic(item, out, ok))
	case "bounds":
		var bTrace *[]string
		if opts.Explain {
			bTrace = &trace
		}
		out, ok := proveBoundsWithDomain(baseDom.clone(), th.goal, lang, src, bTrace)
		if ok {
			addTrace(fmt.Sprintf("bounds: %s (%s)", out.status, out.detail))
		}
		return attachTrace(finalizeTheoremTactic(item, out, ok))
	case "decide":
		out, ok := proveDecide(th.params, th.requires, th.goal, pureFuncs, lang, src)
		if ok {
			addTrace(fmt.Sprintf("decide: %s (%s)", out.status, out.detail))
		}
		res := attachTrace(finalizeTheoremTactic(item, out, ok))
		if res.Status == ProofBounded {
			res = tryExternalProverFallback(res, th.params, th.requires, th.goal, opts, lang, src)
		}
		return res
	case "lean", "z3", "cvc5", "smt":
		res := verifyWithExternalProver(item, th, opts, lang, src)
		addTrace(fmt.Sprintf("external prover %s: %s (%s)", th.tactic, res.Status, res.Detail))
		return attachTrace(res)
	case "auto", "simp", "omega", "":
		// 1. Complete boolean truth table if boolean-shaped
		if res, ok := proveTruthTable(th.params, th.requires, th.goal, lang, src); ok {
			addTrace(fmt.Sprintf("truth_table: %s (%s)", res.status, res.detail))
			return attachTrace(finalizeTheoremTactic(item, res, true))
		}
		// 2. Complete polynomial algebra / SOS over Z
		if res, ok := proveAlgebra(th.requires, th.goal, lang, src); ok {
			addTrace(fmt.Sprintf("algebra: %s (%s)", res.status, res.detail))
			return attachTrace(finalizeTheoremTactic(item, res, true))
		}
		// 3. Difference-logic + interval bounds (+ piecewise min/max/abs/clamp splitting)
		var bTrace *[]string
		if opts.Explain {
			bTrace = &trace
		}
		if res, ok := proveBoundsWithDomain(baseDom.clone(), th.goal, lang, src, bTrace); ok {
			addTrace(fmt.Sprintf("bounds: %s (%s)", res.status, res.detail))
			return attachTrace(finalizeTheoremTactic(item, res, true))
		}
		// 4. Bounded CST evaluation (returns concrete counterexamples or proves finite/closed goals)
		if res, ok := proveDecide(th.params, th.requires, th.goal, pureFuncs, lang, src); ok {
			addTrace(fmt.Sprintf("decide: %s (%s)", res.status, res.detail))
			out := attachTrace(finalizeTheoremTactic(item, res, true))
			if out.Status == ProofBounded {
				out = tryExternalProverFallback(out, th.params, th.requires, th.goal, opts, lang, src)
			}
			return out
		}
		item.Status = ProofSkipped
		item.Tactic = "auto"
		item.Detail = "goal outside decidable pure-Go fragment (try by lean or z3)"
		addTrace("fallback: goal outside decidable pure-Go fragment")
		item = attachTrace(item)
		return tryExternalProverFallback(item, th.params, th.requires, th.goal, opts, lang, src)
	default:
		item.Status = ProofSkipped
		item.Tactic = th.tactic
		item.Detail = fmt.Sprintf("unknown proof tactic %q (available: auto, truth_table, algebra, bounds, decide, lean, z3, cvc5)", th.tactic)
		return attachTrace(item)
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

func checkedNeg64(a int64) (int64, bool) {
	if a == math.MinInt64 {
		return 0, false
	}
	return -a, true
}

func checkedAdd64(a, b int64) (int64, bool) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, false
	}
	return a + b, true
}

func checkedSub64(a, b int64) (int64, bool) {
	if (b > 0 && a < math.MinInt64+b) || (b < 0 && a > math.MaxInt64+b) {
		return 0, false
	}
	return a - b, true
}

func checkedMul64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a == -1 && b == math.MinInt64 || b == -1 && a == math.MinInt64 {
		return 0, false
	}
	r := a * b
	if r/b != a {
		return 0, false
	}
	return r, true
}

func polyAdd(a, b intPoly, sign int64) (intPoly, bool) {
	out := make(map[string]int64, len(a.terms)+len(b.terms))
	for k, v := range a.terms {
		if v != 0 {
			out[k] = v
		}
	}
	for k, v := range b.terms {
		sv, ok := checkedMul64(sign, v)
		if !ok {
			return intPoly{}, false
		}
		nv, ok := checkedAdd64(out[k], sv)
		if !ok {
			return intPoly{}, false
		}
		if nv == 0 {
			delete(out, k)
		} else {
			out[k] = nv
		}
	}
	return intPoly{terms: out}, true
}

func polyMul(a, b intPoly) (intPoly, bool) {
	out := make(map[string]int64)
	for ka, va := range a.terms {
		for kb, vb := range b.terms {
			k := polyMulMono(ka, kb)
			prod, ok := checkedMul64(va, vb)
			if !ok {
				return intPoly{}, false
			}
			nv, ok := checkedAdd64(out[k], prod)
			if !ok {
				return intPoly{}, false
			}
			if nv == 0 {
				delete(out, k)
			} else {
				out[k] = nv
			}
		}
	}
	return intPoly{terms: out}, true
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
			if a > 0 {
				ba := big.NewInt(b)
				bb := new(big.Int).Mul(ba, ba)
				fourAC := new(big.Int).Mul(big.NewInt(4), new(big.Int).Mul(big.NewInt(a), big.NewInt(c)))
				if bb.Cmp(fourAC) <= 0 {
					return fmt.Sprintf("univariate quadratic %d*%s^2 + %d*%s + %d has discriminant <= 0", a, vName, b, vName, c), true
				}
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
			return polyAdd(intPoly{}, inner, -1)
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
			return polyAdd(l, r, 1)
		case "-":
			return polyAdd(l, r, -1)
		case "*":
			return polyMul(l, r)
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
		diff, ok := polyAdd(lp, rp, -1)
		if !ok {
			return out, false
		}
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
		diff, ok := polyAdd(lp, rp, -1)
		if !ok {
			return out, false
		}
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
		var ok bool
		switch op {
		case ">=":
			norm, ok = polyAdd(lp, rp, -1)
		case ">":
			var d intPoly
			if d, ok = polyAdd(lp, rp, -1); ok {
				norm, ok = polyAdd(d, newConstPoly(1), -1)
			}
		case "<=":
			norm, ok = polyAdd(rp, lp, -1)
		case "<":
			var d intPoly
			if d, ok = polyAdd(rp, lp, -1); ok {
				norm, ok = polyAdd(d, newConstPoly(1), -1)
			}
		}
		if !ok {
			return out, false
		}
		if reason, proved := norm.isNonNegOverZ(); proved {
			out.status = ProofProved
			out.detail = reason
			return out, true
		}
		// Check negation for universal falsehood (e.g. x*x < 0 -> -x^2 - 1 >= 0)
		neg, ok1 := polyAdd(intPoly{}, norm, -1)
		if ok1 {
			if negNorm, ok2 := polyAdd(neg, newConstPoly(1), -1); ok2 {
				if _, alwaysFalse := negNorm.isNonNegOverZ(); alwaysFalse {
					out.status = ProofDisproved
					out.detail = "inequality is universally false over Z"
					out.counterexample = "all integers"
					return out, true
				}
			}
		}
	}
	return out, false
}

// ---------- Tactic 3: Difference-Logic (QF_IDL) + Interval Bounds ----------

const boundsZeroNode = "__FW_ZERO__"
const boundsInf = int64(1 << 58)
const lenVarPrefix = "__fw_len_"

func sanitizeLenName(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func isLenVar(name string) bool {
	return strings.HasPrefix(name, lenVarPrefix)
}

// canonicalLenVar maps `len(x)` and `len(a.b)` calls to canonical `__fw_len_<sanitized>`.
func canonicalLenVar(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (string, bool) {
	if n == nil || lang == nil {
		return "", false
	}
	n = unwrapParensNode(n, lang)
	if n == nil || n.Type(lang) != "call_expression" {
		return "", false
	}
	fn := n.ChildByFieldName("function", lang)
	argsNode := n.ChildByFieldName("arguments", lang)
	if fn == nil || argsNode == nil {
		return "", false
	}
	if fn.Type(lang) != "identifier" || string(src[fn.StartByte():fn.EndByte()]) != "len" {
		return "", false
	}
	args := collectArgNodes(argsNode)
	if len(args) != 1 {
		return "", false
	}
	arg := unwrapParensNode(args[0], lang)
	if arg == nil {
		return "", false
	}
	switch arg.Type(lang) {
	case "identifier", "selector_expression":
		raw := strings.TrimSpace(string(src[arg.StartByte():arg.EndByte()]))
		if raw == "" {
			return "", false
		}
		return lenVarPrefix + sanitizeLenName(raw), true
	}
	return "", false
}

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
	if isLenVar(name) {
		z := d.nodes[boundsZeroNode]
		key := [2]int{z, id}
		if prev, ok := d.edges[key]; !ok || 0 < prev {
			d.edges[key] = 0
		}
	}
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

// forgetVar drops all difference edges, constant inequalities, and variable
// disequalities touching name (and any selector subfields name.*) so stale bounds cannot survive mutation.
func (d *boundsDomain) forgetVar(name string) {
	if d == nil || name == "" {
		return
	}
	prefix := name + "."
	lenExact := lenVarPrefix + sanitizeLenName(name)
	lenPrefix := lenExact + "_"
	toDrop := make(map[int]bool)
	for n, id := range d.nodes {
		if n == name || strings.HasPrefix(n, prefix) || n == lenExact || strings.HasPrefix(n, lenPrefix) {
			toDrop[id] = true
		}
	}
	if len(toDrop) > 0 {
		for k := range d.edges {
			if toDrop[k[0]] || toDrop[k[1]] {
				delete(d.edges, k)
			}
		}
	}
	for n := range d.neqs {
		if n == name || strings.HasPrefix(n, prefix) || n == lenExact || strings.HasPrefix(n, lenPrefix) {
			delete(d.neqs, n)
		}
	}
	for k := range d.neqVar {
		if k[0] == name || k[1] == name ||
			strings.HasPrefix(k[0], prefix) || strings.HasPrefix(k[1], prefix) ||
			k[0] == lenExact || k[1] == lenExact ||
			strings.HasPrefix(k[0], lenPrefix) || strings.HasPrefix(k[1], lenPrefix) {
			delete(d.neqVar, k)
		}
	}
	d.closed = false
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
				nd, ok := checkedAdd64(dist[i][k], dist[k][j])
				if !ok || nd >= boundsInf/2 {
					continue
				}
				if nd < dist[i][j] {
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
			if neg, okN := checkedNeg64(u); okN {
				minV = neg
				hasMin = true
			}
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
			var outMin, outMax int64
			var okMin, okMax bool
			if hasMx {
				outMin, okMin = checkedNeg64(mx)
			}
			if hasMn {
				outMax, okMax = checkedNeg64(mn)
			}
			return outMin, okMin, outMax, okMax
		}
	case "call_expression":
		if lv, ok := canonicalLenVar(n, lang, src); ok {
			d.node(lv)
			return d.intervalIdent(lv)
		}
		fn := n.ChildByFieldName("function", lang)
		if fn != nil {
			fname := string(src[fn.StartByte():fn.EndByte()])
			if fname == "len" {
				return 0, true, 0, false
			}
			argsNode := n.ChildByFieldName("arguments", lang)
			var args []*gotreesitter.Node
			if argsNode != nil {
				args = collectArgNodes(argsNode)
			}
			switch fname {
			case "abs":
				if len(args) == 1 {
					lo, hasLo, hi, hasHi := d.interval(args[0], lang, src)
					outLo := int64(0)
					if hasLo && lo > 0 {
						outLo = lo
					} else if hasHi && hi < 0 {
						if nh, ok := checkedNeg64(hi); ok && nh > outLo {
							outLo = nh
						}
					}
					if hasLo && hasHi {
						alo, ok1 := checkedNeg64(lo)
						if lo >= 0 {
							alo, ok1 = lo, true
						}
						ahi, ok2 := checkedNeg64(hi)
						if hi >= 0 {
							ahi, ok2 = hi, true
						}
						if ok1 && ok2 {
							outHi := alo
							if ahi > outHi {
								outHi = ahi
							}
							return outLo, true, outHi, true
						}
					}
					return outLo, true, 0, false
				}
			case "min":
				if len(args) == 2 {
					lmin, hasLmin, lmax, hasLmax := d.interval(args[0], lang, src)
					rmin, hasRmin, rmax, hasRmax := d.interval(args[1], lang, src)
					var lo, hi int64
					hasLo, hasHi := false, false
					if hasLmin && hasRmin {
						lo = lmin
						if rmin < lo {
							lo = rmin
						}
						hasLo = true
					}
					if hasLmax && hasRmax {
						hi = lmax
						if rmax < hi {
							hi = rmax
						}
						hasHi = true
					} else if hasLmax {
						hi, hasHi = lmax, true
					} else if hasRmax {
						hi, hasHi = rmax, true
					}
					return lo, hasLo, hi, hasHi
				}
			case "max":
				if len(args) == 2 {
					lmin, hasLmin, lmax, hasLmax := d.interval(args[0], lang, src)
					rmin, hasRmin, rmax, hasRmax := d.interval(args[1], lang, src)
					var lo, hi int64
					hasLo, hasHi := false, false
					if hasLmin && hasRmin {
						lo = lmin
						if rmin > lo {
							lo = rmin
						}
						hasLo = true
					} else if hasLmin {
						lo, hasLo = lmin, true
					} else if hasRmin {
						lo, hasLo = rmin, true
					}
					if hasLmax && hasRmax {
						hi = lmax
						if rmax > hi {
							hi = rmax
						}
						hasHi = true
					}
					return lo, hasLo, hi, hasHi
				}
			case "clamp":
				if len(args) == 3 {
					loMin, hasLoMin, _, _ := d.interval(args[1], lang, src)
					_, _, hiMax, hasHiMax := d.interval(args[2], lang, src)
					return loMin, hasLoMin, hiMax, hasHiMax
				}
			}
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
			var lo, hi int64
			var okLo, okHi bool
			if hasLmin && hasRmin {
				lo, okLo = checkedAdd64(lmin, rmin)
			}
			if hasLmax && hasRmax {
				hi, okHi = checkedAdd64(lmax, rmax)
			}
			return lo, okLo, hi, okHi
		case "-":
			var lo, hi int64
			var okLo, okHi bool
			if hasLmin && hasRmax {
				lo, okLo = checkedSub64(lmin, rmax)
			}
			if hasLmax && hasRmin {
				hi, okHi = checkedSub64(lmax, rmin)
			}
			return lo, okLo, hi, okHi
		case "*":
			if hasLmin && hasRmin && lmin >= 0 && rmin >= 0 {
				lo, okLo := checkedMul64(lmin, rmin)
				var maxOut int64
				hasMaxOut := false
				if hasLmax && hasRmax {
					maxOut, hasMaxOut = checkedMul64(lmax, rmax)
				}
				return lo, okLo, maxOut, hasMaxOut
			}
			if hasLmin && hasLmax && hasRmin && hasRmax {
				p1, ok1 := checkedMul64(lmin, rmin)
				p2, ok2 := checkedMul64(lmin, rmax)
				p3, ok3 := checkedMul64(lmax, rmin)
				p4, ok4 := checkedMul64(lmax, rmax)
				if ok1 && ok2 && ok3 && ok4 {
					cands := []int64{p1, p2, p3, p4}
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
	case "call_expression":
		if lv, ok := canonicalLenVar(n, lang, src); ok {
			return lv, 0, true
		}
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "-" {
			vn, c, ok := extractAffine(n.ChildByFieldName("operand", lang), lang, src)
			if ok && vn == "" {
				if nc, okN := checkedNeg64(c); okN {
					return "", nc, true
				}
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
			sum, okSum := checkedAdd64(c1, c2)
			if !okSum {
				return "", 0, false
			}
			if v1 == "" && v2 == "" {
				return "", sum, true
			}
			if v2 == "" {
				return v1, sum, true
			}
			if v1 == "" {
				return v2, sum, true
			}
		case "-":
			diff, okDiff := checkedSub64(c1, c2)
			if !okDiff {
				return "", 0, false
			}
			if v1 == "" && v2 == "" {
				return "", diff, true
			}
			if v2 == "" {
				return v1, diff, true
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
		rhs, okRhs := checkedSub64(c2, c1)
		if !okRhs {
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
			if nr, ok := checkedNeg64(rhs); ok {
				d.addDiff(v, u, nr)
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
		} else if isLenVar(u) {
			d.node(u)
		}
		v := v2
		if v == "" {
			v = boundsZeroNode
		} else if isLenVar(v) {
			d.node(v)
		}
		rhs, okRhs := checkedSub64(c2, c1)
		if !okRhs {
			return ProofRuntime, "", ""
		}
		switch op {
		case "<=":
			if ub, ok := d.upperDiff(u, v); ok && ub <= rhs {
				return ProofProved, fmt.Sprintf("difference bound %s - %s <= %d <= %d", u, v, ub, rhs), ""
			}
			if lb, ok := d.upperDiff(v, u); ok {
				if nlb, okN := checkedNeg64(lb); okN && nlb > rhs {
					return ProofDisproved, fmt.Sprintf("violated: %s - %s >= %d > %d", u, v, nlb, rhs), fmt.Sprintf("%s=%d", v1, nlb)
				}
			}
		case "<":
			if ub, ok := d.upperDiff(u, v); ok && ub < rhs {
				return ProofProved, fmt.Sprintf("difference bound %s - %s <= %d < %d", u, v, ub, rhs), ""
			}
			if ub, ok := d.upperDiff(u, v); ok && ub == rhs {
				if v2 == "" && d.neqs[u] != nil && d.neqs[u][rhs] {
					return ProofProved, fmt.Sprintf("difference bound %s <= %d and %s != %d", u, rhs, u, rhs), ""
				}
				if v1 == "" {
					if nrhs, okN := checkedNeg64(rhs); okN && d.neqs[v] != nil && d.neqs[v][nrhs] {
						return ProofProved, fmt.Sprintf("difference bound %s >= %d and %s != %d", v, nrhs, v, nrhs), ""
					}
				}
				if c1 == c2 && d.neqVar[[2]string{u, v}] {
					return ProofProved, fmt.Sprintf("difference bound %s <= %s and %s != %s", u, v, u, v), ""
				}
			}
			if lb, ok := d.upperDiff(v, u); ok {
				if nlb, okN := checkedNeg64(lb); okN && nlb >= rhs {
					return ProofDisproved, fmt.Sprintf("violated: %s - %s >= %d >= %d", u, v, nlb, rhs), fmt.Sprintf("%s=%d", v1, nlb)
				}
			}
		case ">=":
			if ub, ok := d.upperDiff(v, u); ok {
				if nub, okN := checkedNeg64(ub); okN && nub >= rhs {
					return ProofProved, fmt.Sprintf("difference bound %s - %s >= %d >= %d", u, v, nub, rhs), ""
				}
			}
			if lb, ok := d.upperDiff(u, v); ok && lb < rhs {
				return ProofDisproved, fmt.Sprintf("violated: %s - %s <= %d < %d", u, v, lb, rhs), fmt.Sprintf("%s=%d", v1, lb)
			}
		case ">":
			if ub, ok := d.upperDiff(v, u); ok {
				if nub, okN := checkedNeg64(ub); okN && nub > rhs {
					return ProofProved, fmt.Sprintf("difference bound %s - %s >= %d > %d", u, v, nub, rhs), ""
				}
				if nub, okN := checkedNeg64(ub); okN && nub == rhs {
					if v2 == "" && d.neqs[u] != nil && d.neqs[u][rhs] {
						return ProofProved, fmt.Sprintf("difference bound %s >= %d and %s != %d", u, rhs, u, rhs), ""
					}
					if v1 == "" {
						if nrhs, okNR := checkedNeg64(rhs); okNR && d.neqs[v] != nil && d.neqs[v][nrhs] {
							return ProofProved, fmt.Sprintf("difference bound %s <= %d and %s != %d", v, nrhs, v, nrhs), ""
						}
					}
					if c1 == c2 && d.neqVar[[2]string{u, v}] {
						return ProofProved, fmt.Sprintf("difference bound %s >= %s and %s != %s", u, v, u, v), ""
					}
				}
			}
			if lb, ok := d.upperDiff(u, v); ok && lb <= rhs {
				return ProofDisproved, fmt.Sprintf("violated: %s - %s <= %d <= %d", u, v, lb, rhs), fmt.Sprintf("%s=%d", v1, lb)
			}
		case "==":
			ub, okU := d.upperDiff(u, v)
			lbNeg, okL := d.upperDiff(v, u)
			nlb, okN := checkedNeg64(lbNeg)
			if okU && okL && okN && ub <= rhs && nlb >= rhs {
				return ProofProved, "bounds squeeze equality", ""
			}
			if (okU && ub < rhs) || (okL && okN && nlb > rhs) {
				return ProofDisproved, "equality contradicts interval bounds", ""
			}
		case "!=":
			if ub, ok := d.upperDiff(u, v); ok && ub < rhs {
				return ProofProved, "strict upper bound excludes equality", ""
			}
			if ub, ok := d.upperDiff(v, u); ok {
				if nub, okN := checkedNeg64(ub); okN && nub > rhs {
					return ProofProved, "strict lower bound excludes equality", ""
				}
			}
			if v2 == "" && d.neqs[u] != nil && d.neqs[u][rhs] {
				return ProofProved, fmt.Sprintf("%s != %d holds from path conditions", u, rhs), ""
			}
			if v1 == "" {
				if nrhs, okN := checkedNeg64(rhs); okN && d.neqs[v] != nil && d.neqs[v][nrhs] {
					return ProofProved, fmt.Sprintf("%s != %d holds from path conditions", v, nrhs), ""
				}
			}
			if c1 == c2 && d.neqVar[[2]string{u, v}] {
				return ProofProved, fmt.Sprintf("%s != %s holds from path conditions", u, v), ""
			}
			if ub, okU := d.upperDiff(u, v); okU {
				if lbNeg, okL := d.upperDiff(v, u); okL {
					if nlb, okN := checkedNeg64(lbNeg); okN && ub == rhs && nlb == rhs {
						return ProofDisproved, fmt.Sprintf("value forced to %d, violating !=", rhs), fmt.Sprintf("%s=%d", v1, rhs)
					}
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
	return proveBoundsWithDomain(dom, goal, lang, src, nil)
}

func proveBoundsWithDomain(dom *boundsDomain, goal *gotreesitter.Node, lang *gotreesitter.Language, src []byte, trace *[]string) (tacticOutcome, bool) {
	st, detail, ce := checkExprWithPiecewise(dom, goal, lang, src, trace, 0)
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

// ---------- Piecewise Case-Splitting (abs/min/max/clamp/ternary) ----------

type piecewiseTerm struct {
	text string
	node *gotreesitter.Node
	kind string // "abs", "min", "max", "clamp", "ternary"
	args []*gotreesitter.Node
}

func findFirstPiecewiseTerm(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (piecewiseTerm, bool) {
	var found piecewiseTerm
	ok := false
	var walk func(cur *gotreesitter.Node)
	walk = func(cur *gotreesitter.Node) {
		if cur == nil || ok {
			return
		}
		typ := cur.Type(lang)
		if typ == "call_expression" {
			fn := cur.ChildByFieldName("function", lang)
			argsNode := cur.ChildByFieldName("arguments", lang)
			if fn != nil && argsNode != nil && fn.Type(lang) == "identifier" {
				name := string(src[fn.StartByte():fn.EndByte()])
				args := collectArgNodes(argsNode)
				switch {
				case name == "abs" && len(args) == 1:
					found = piecewiseTerm{text: strings.TrimSpace(string(src[cur.StartByte():cur.EndByte()])), node: cur, kind: "abs", args: args}
					ok = true
					return
				case name == "min" && len(args) == 2:
					found = piecewiseTerm{text: strings.TrimSpace(string(src[cur.StartByte():cur.EndByte()])), node: cur, kind: "min", args: args}
					ok = true
					return
				case name == "max" && len(args) == 2:
					found = piecewiseTerm{text: strings.TrimSpace(string(src[cur.StartByte():cur.EndByte()])), node: cur, kind: "max", args: args}
					ok = true
					return
				case name == "clamp" && len(args) == 3:
					found = piecewiseTerm{text: strings.TrimSpace(string(src[cur.StartByte():cur.EndByte()])), node: cur, kind: "clamp", args: args}
					ok = true
					return
				}
			}
		} else if typ == "ternary_expression" {
			c := cur.ChildByFieldName("condition", lang)
			t := cur.ChildByFieldName("consequence", lang)
			e := cur.ChildByFieldName("alternative", lang)
			if c != nil && t != nil && e != nil {
				found = piecewiseTerm{text: strings.TrimSpace(string(src[cur.StartByte():cur.EndByte()])), node: cur, kind: "ternary", args: []*gotreesitter.Node{c, t, e}}
				ok = true
				return
			}
		}
		for i := 0; i < int(cur.NamedChildCount()); i++ {
			walk(cur.NamedChild(i))
		}
	}
	walk(n)
	return found, ok
}

func checkExprWithPiecewise(dom *boundsDomain, goal *gotreesitter.Node, lang *gotreesitter.Language, src []byte, trace *[]string, depth int) (ProofStatus, string, string) {
	if dom == nil || goal == nil {
		return ProofRuntime, "", ""
	}
	if depth == 0 {
		if st, detail, ce := dom.checkExpr(goal, lang, src); st == ProofProved || st == ProofDisproved {
			return st, detail, ce
		}
	}
	if depth >= 4 {
		return dom.checkExpr(goal, lang, src)
	}
	pw, found := findFirstPiecewiseTerm(goal, lang, src)
	if !found {
		return dom.checkExpr(goal, lang, src)
	}
	type pwBranch struct {
		label string
		setup func(b *boundsDomain)
		val   string // replacement expression text
	}
	nodeText := func(n *gotreesitter.Node) string {
		if n == nil {
			return ""
		}
		return strings.TrimSpace(string(src[n.StartByte():n.EndByte()]))
	}
	var branches []pwBranch
	switch pw.kind {
	case "abs":
		a := pw.args[0]
		aTxt := nodeText(a)
		branches = []pwBranch{
			{
				label: fmt.Sprintf("%s >= 0 => %s", aTxt, aTxt),
				setup: func(b *boundsDomain) {
					if v, c, ok := extractAffine(a, lang, src); ok {
						u := v
						if u == "" {
							u = boundsZeroNode
						}
						b.addDiff(boundsZeroNode, u, c)
					}
				},
				val: "(" + aTxt + ")",
			},
			{
				label: fmt.Sprintf("%s < 0 => -(%s)", aTxt, aTxt),
				setup: func(b *boundsDomain) {
					if v, c, ok := extractAffine(a, lang, src); ok {
						u := v
						if u == "" {
							u = boundsZeroNode
						}
						if nc, okN := checkedNeg64(c); okN {
							if lim, okL := checkedSub64(nc, 1); okL {
								b.addDiff(u, boundsZeroNode, lim)
							}
						}
					}
				},
				val: "(-(" + aTxt + "))",
			},
		}
	case "min":
		a, bNode := pw.args[0], pw.args[1]
		aTxt, bTxt := nodeText(a), nodeText(bNode)
		branches = []pwBranch{
			{
				label: fmt.Sprintf("%s <= %s => %s", aTxt, bTxt, aTxt),
				setup: func(d *boundsDomain) { assumeAffineOrder(d, a, bNode, "<=", lang, src) },
				val:   "(" + aTxt + ")",
			},
			{
				label: fmt.Sprintf("%s > %s => %s", aTxt, bTxt, bTxt),
				setup: func(d *boundsDomain) { assumeAffineOrder(d, a, bNode, ">", lang, src) },
				val:   "(" + bTxt + ")",
			},
		}
	case "max":
		a, bNode := pw.args[0], pw.args[1]
		aTxt, bTxt := nodeText(a), nodeText(bNode)
		branches = []pwBranch{
			{
				label: fmt.Sprintf("%s >= %s => %s", aTxt, bTxt, aTxt),
				setup: func(d *boundsDomain) { assumeAffineOrder(d, a, bNode, ">=", lang, src) },
				val:   "(" + aTxt + ")",
			},
			{
				label: fmt.Sprintf("%s < %s => %s", aTxt, bTxt, bTxt),
				setup: func(d *boundsDomain) { assumeAffineOrder(d, a, bNode, "<", lang, src) },
				val:   "(" + bTxt + ")",
			},
		}
	case "clamp":
		x, lo, hi := pw.args[0], pw.args[1], pw.args[2]
		xTxt, loTxt, hiTxt := nodeText(x), nodeText(lo), nodeText(hi)
		branches = []pwBranch{
			{
				label: fmt.Sprintf("%s < %s => %s", xTxt, loTxt, loTxt),
				setup: func(d *boundsDomain) { assumeAffineOrder(d, x, lo, "<", lang, src) },
				val:   "(" + loTxt + ")",
			},
			{
				label: fmt.Sprintf("%s >= %s && %s > %s => %s", xTxt, loTxt, xTxt, hiTxt, hiTxt),
				setup: func(d *boundsDomain) {
					assumeAffineOrder(d, x, lo, ">=", lang, src)
					assumeAffineOrder(d, x, hi, ">", lang, src)
				},
				val: "(" + hiTxt + ")",
			},
			{
				label: fmt.Sprintf("%s >= %s && %s <= %s => %s", xTxt, loTxt, xTxt, hiTxt, xTxt),
				setup: func(d *boundsDomain) {
					assumeAffineOrder(d, x, lo, ">=", lang, src)
					assumeAffineOrder(d, x, hi, "<=", lang, src)
				},
				val: "(" + xTxt + ")",
			},
		}
	case "ternary":
		cond, cons, alt := pw.args[0], pw.args[1], pw.args[2]
		cTxt := nodeText(cond)
		branches = []pwBranch{
			{
				label: fmt.Sprintf("%s => %s", cTxt, nodeText(cons)),
				setup: func(d *boundsDomain) { d.assumeExpr(cond, lang, src, true) },
				val:   "(" + nodeText(cons) + ")",
			},
			{
				label: fmt.Sprintf("!(%s) => %s", cTxt, nodeText(alt)),
				setup: func(d *boundsDomain) { d.assumeExpr(cond, lang, src, false) },
				val:   "(" + nodeText(alt) + ")",
			},
		}
	}

	goalTxt := strings.TrimSpace(string(src[goal.StartByte():goal.EndByte()]))
	parser := gotreesitter.NewParser(lang)
	allProved := true
	for _, br := range branches {
		bDom := dom.clone()
		br.setup(bDom)
		bDom.ensureClosed()
		if bDom.unsat {
			if trace != nil {
				*trace = append(*trace, fmt.Sprintf("piecewise split [%s]: unreachable", br.label))
			}
			continue
		}
		replaced := replaceExactText(goalTxt, pw.text, br.val)
		if replaced == goalTxt {
			return ProofRuntime, "", ""
		}
		wrapped := []byte("package main\nvar _ = " + replaced + "\n")
		tree, err := parser.Parse(wrapped)
		if err != nil || tree == nil {
			return ProofRuntime, "", ""
		}
		var newGoal *gotreesitter.Node
		var findExpr func(n *gotreesitter.Node)
		findExpr = func(n *gotreesitter.Node) {
			if n == nil || newGoal != nil {
				return
			}
			if n.Type(lang) == "var_spec" {
				if val := n.ChildByFieldName("value", lang); val != nil {
					if val.Type(lang) == "expression_list" && val.NamedChildCount() > 0 {
						newGoal = val.NamedChild(0)
					} else {
						newGoal = val
					}
					return
				}
			}
			for i := 0; i < int(n.NamedChildCount()); i++ {
				findExpr(n.NamedChild(i))
			}
		}
		findExpr(tree.RootNode())
		var st ProofStatus
		var detail, ce string
		if newGoal != nil && !tree.RootNode().HasError() {
			st, detail, ce = checkExprWithPiecewise(bDom, newGoal, lang, wrapped, trace, depth+1)
		} else {
			st = ProofRuntime
		}
		tree.Release()
		if trace != nil {
			*trace = append(*trace, fmt.Sprintf("piecewise split [%s]: %s (%s)", br.label, st, detail))
		}
		if st == ProofDisproved {
			return ProofDisproved, fmt.Sprintf("violated in case [%s]: %s", br.label, detail), ce
		}
		if st != ProofProved {
			allProved = false
		}
	}
	if allProved {
		return ProofProved, fmt.Sprintf("proved across all %d piecewise case(s) for %s", len(branches), pw.kind), ""
	}
	return ProofRuntime, "", ""
}

func assumeAffineOrder(d *boundsDomain, left, right *gotreesitter.Node, op string, lang *gotreesitter.Language, src []byte) {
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
	rhs, ok := checkedSub64(c2, c1)
	if !ok {
		return
	}
	switch op {
	case "<=":
		d.addDiff(u, v, rhs)
	case "<":
		if r, ok2 := checkedSub64(rhs, 1); ok2 {
			d.addDiff(u, v, r)
		}
	case ">=":
		if nr, ok2 := checkedNeg64(rhs); ok2 {
			d.addDiff(v, u, nr)
		}
	case ">":
		if nr, ok2 := checkedNeg64(rhs); ok2 {
			if r, ok3 := checkedSub64(nr, 1); ok3 {
				d.addDiff(v, u, r)
			}
		}
	}
}

func replaceExactText(s, old, new string) string {
	return strings.ReplaceAll(s, old, new)
}

// ---------- Struct Refinement Invariant Propagation ----------

func stripPointerType(t string) (base string, isPtr bool) {
	t = strings.TrimSpace(t)
	if strings.HasPrefix(t, "*") {
		return strings.TrimSpace(strings.TrimPrefix(t, "*")), true
	}
	return t, false
}

func extractNonNilVar(cond *gotreesitter.Node, lang *gotreesitter.Language, src []byte, positive bool) (string, bool) {
	cond = unwrapParensNode(cond, lang)
	if cond == nil || cond.Type(lang) != "binary_expression" {
		return "", false
	}
	opNode := cond.ChildByFieldName("operator", lang)
	if opNode == nil {
		return "", false
	}
	op := string(src[opNode.StartByte():opNode.EndByte()])
	if !positive {
		op = negateRelOp(op)
	}
	if op != "!=" {
		return "", false
	}
	l := unwrapParensNode(cond.ChildByFieldName("left", lang), lang)
	r := unwrapParensNode(cond.ChildByFieldName("right", lang), lang)
	if l == nil || r == nil {
		return "", false
	}
	if l.Type(lang) == "identifier" && r.Type(lang) == "nil" {
		return string(src[l.StartByte():l.EndByte()]), true
	}
	if r.Type(lang) == "identifier" && l.Type(lang) == "nil" {
		return string(src[r.StartByte():r.EndByte()]), true
	}
	return "", false
}

func assumeStructRefinementsForType(dom *boundsDomain, paramName string, sp *structRefinementSpec, lang *gotreesitter.Language, fallbackSrc []byte, trace *[]string, curFile string) {
	if dom == nil || sp == nil || (len(sp.fieldWheres) == 0 && len(sp.invariants) == 0) {
		return
	}
	stSrc := specSource(sp.src, fallbackSrc)
	subst := func(name string) string {
		if isLenVar(name) {
			raw := strings.TrimPrefix(name, lenVarPrefix)
			if _, isField := sp.fields[raw]; isField {
				return lenVarPrefix + sanitizeLenName(paramName+"."+raw)
			}
			return name
		}
		if _, isField := sp.fields[name]; isField {
			return paramName + "." + name
		}
		return name
	}
	locNote := ""
	if sp.file != "" && sp.file != curFile {
		locNote = " (from " + sp.file + ")"
	}
	for _, w := range sp.fieldWheres {
		assumeExprSubst(dom, w, lang, stSrc, true, subst)
		if trace != nil {
			*trace = append(*trace, fmt.Sprintf("assume struct %s refinement for %s%s: %s", sp.name, paramName, locNote, string(stSrc[w.StartByte():w.EndByte()])))
		}
	}
	for _, inv := range sp.invariants {
		assumeExprSubst(dom, inv, lang, stSrc, true, subst)
		if trace != nil {
			*trace = append(*trace, fmt.Sprintf("assume struct %s invariant for %s%s: %s", sp.name, paramName, locNote, string(stSrc[inv.StartByte():inv.EndByte()])))
		}
	}
}

func assumeStructRefinements(dom *boundsDomain, p proofParam, structs map[string]*structRefinementSpec, lang *gotreesitter.Language, fallbackSrc []byte, trace *[]string, curFile string) {
	if dom == nil || len(structs) == 0 || p.name == "" || p.typ == "" {
		return
	}
	baseType, isPtr := stripPointerType(p.typ)
	if isPtr {
		return // Pointer params only assume refinements after a non-nil check.
	}
	if sp, ok := structs[baseType]; ok {
		assumeStructRefinementsForType(dom, p.name, sp, lang, fallbackSrc, trace, curFile)
	}
}

func assumeExprSubst(d *boundsDomain, n *gotreesitter.Node, lang *gotreesitter.Language, src []byte, positive bool, subst func(string) string) {
	if n == nil || d == nil {
		return
	}
	n = unwrapParensNode(n, lang)
	switch n.Type(lang) {
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op != nil && string(src[op.StartByte():op.EndByte()]) == "!" {
			assumeExprSubst(d, n.ChildByFieldName("operand", lang), lang, src, !positive, subst)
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
			assumeExprSubst(d, left, lang, src, true, subst)
			assumeExprSubst(d, right, lang, src, true, subst)
			return
		}
		if op == "||" && !positive {
			assumeExprSubst(d, left, lang, src, false, subst)
			assumeExprSubst(d, right, lang, src, false, subst)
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
			u = subst(v1)
		}
		v := boundsZeroNode
		if v2 != "" {
			v = subst(v2)
		}
		rhs, okRhs := checkedSub64(c2, c1)
		if !okRhs {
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
			if nr, ok := checkedNeg64(rhs); ok {
				d.addDiff(v, u, nr)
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

// ---------- Function Ensures Path-Sensitive Verification ----------

func hasUnmodeledEnsuresConstruct(body *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (bool, string) {
	if body == nil || lang == nil {
		return false, ""
	}
	var walk func(n *gotreesitter.Node, inLoop bool) (bool, string)
	walk = func(n *gotreesitter.Node, inLoop bool) (bool, string) {
		if n == nil {
			return false, ""
		}
		typ := n.Type(lang)
		switch typ {
		case "switch_statement", "expression_switch_statement", "type_switch_statement",
			"select_statement", "defer_statement", "labeled_statement", "goto_statement", "go_statement":
			return true, "unmodeled control-flow construct: " + typ
		case "block":
			// Nested standalone block statement inside a statement_list (not attached to if/for/guard).
			if par := n.Parent(); par != nil && par.Type(lang) == "statement_list" {
				return true, "unmodeled nested block statement"
			}
		case "for_statement", "for_in_statement", "for_in_index_statement":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				if bad, why := walk(n.NamedChild(i), true); bad {
					return true, why
				}
			}
			return false, ""
		case "return_statement":
			if inLoop {
				return true, "unmodeled return inside loop"
			}
		case "unary_expression":
			if op := n.ChildByFieldName("operator", lang); op != nil && string(src[op.StartByte():op.EndByte()]) == "&" {
				return true, "address-taking expression (&) disables static contract proof"
			}
		case "assignment_statement":
			left := n.ChildByFieldName("left", lang)
			if left != nil {
				checkLHS := func(el *gotreesitter.Node) bool {
					el = unwrapParensNode(el, lang)
					return el != nil && el.Type(lang) == "unary_expression" &&
						el.ChildByFieldName("operator", lang) != nil &&
						string(src[el.ChildByFieldName("operator", lang).StartByte():el.ChildByFieldName("operator", lang).EndByte()]) == "*"
				}
				if left.Type(lang) == "expression_list" {
					for i := 0; i < int(left.NamedChildCount()); i++ {
						if checkLHS(left.NamedChild(i)) {
							return true, "pointer dereference write disables static contract proof"
						}
					}
				} else if checkLHS(left) {
					return true, "pointer dereference write disables static contract proof"
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			if bad, why := walk(n.NamedChild(i), inLoop); bad {
				return true, why
			}
		}
		return false, ""
	}
	return walk(body, false)
}

func detectMutualRecursion(pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte) map[string]bool {
	out := make(map[string]bool)
	adj := make(map[string][]string)
	seenFn := make(map[string]bool)
	for key, sp := range pureFuncs {
		if sp == nil || sp.body == nil || key != sp.name || seenFn[sp.name] {
			continue
		}
		seenFn[sp.name] = true
		spSrc := specSource(sp.src, src)
		seenEdge := make(map[string]bool)
		var walk func(n *gotreesitter.Node)
		walk = func(n *gotreesitter.Node) {
			if n == nil {
				return
			}
			if n.Type(lang) == "call_expression" {
				if fnNode := n.ChildByFieldName("function", lang); fnNode != nil {
					callee := string(spSrc[fnNode.StartByte():fnNode.EndByte()])
					if target, ok := pureFuncs[callee]; ok && target != nil && target.name != sp.name && !seenEdge[target.name] {
						seenEdge[target.name] = true
						adj[sp.name] = append(adj[sp.name], target.name)
					}
				}
			}
			for i := 0; i < int(n.NamedChildCount()); i++ {
				walk(n.NamedChild(i))
			}
		}
		walk(sp.body)
	}
	// Mark any node that lies on a directed cycle of length >= 2.
	for start := range seenFn {
		visited := make(map[string]bool)
		var dfs func(u string) bool
		dfs = func(u string) bool {
			for _, v := range adj[u] {
				if v == start {
					return true
				}
				if !visited[v] {
					visited[v] = true
					if dfs(v) {
						return true
					}
				}
			}
			return false
		}
		if dfs(start) {
			out[start] = true
		}
	}
	return out
}

func bindCallLenBounds(dom *boundsDomain, name string, rhs *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	rhs = unwrapParensNode(rhs, lang)
	if rhs == nil || rhs.Type(lang) != "call_expression" {
		return false
	}
	fn := rhs.ChildByFieldName("function", lang)
	argsNode := rhs.ChildByFieldName("arguments", lang)
	if fn == nil || argsNode == nil || fn.Type(lang) != "identifier" {
		return false
	}
	fname := string(src[fn.StartByte():fn.EndByte()])
	args := collectArgNodes(argsNode)
	destLen := lenVarPrefix + sanitizeLenName(name)
	switch fname {
	case "make":
		if len(args) >= 2 {
			lenArg := args[1]
			if lv, lc, ok := extractAffine(lenArg, lang, src); ok {
				if lv == "" {
					dom.addDiff(destLen, boundsZeroNode, lc)
					if neg, okN := checkedNeg64(lc); okN {
						dom.addDiff(boundsZeroNode, destLen, neg)
					}
				} else {
					dom.addDiff(destLen, lv, lc)
					if neg, okN := checkedNeg64(lc); okN {
						dom.addDiff(lv, destLen, neg)
					}
				}
				return true
			}
			mn, hasMn, mx, hasMx := dom.interval(lenArg, lang, src)
			if hasMn {
				if neg, ok := checkedNeg64(mn); ok {
					dom.addDiff(boundsZeroNode, destLen, neg)
				}
			}
			if hasMx {
				dom.addDiff(destLen, boundsZeroNode, mx)
			}
			return hasMn || hasMx
		}
	case "append":
		if len(args) >= 1 {
			base := unwrapParensNode(args[0], lang)
			if base != nil && (base.Type(lang) == "identifier" || base.Type(lang) == "selector_expression") {
				baseLen := lenVarPrefix + sanitizeLenName(string(src[base.StartByte():base.EndByte()]))
				// Detect variadic spread `append(xs, ys...)` — lower bound >= len(xs) only.
				isVariadic := strings.Contains(string(src[argsNode.StartByte():argsNode.EndByte()]), "...")
				added := int64(len(args) - 1)
				if !isVariadic && added >= 0 {
					dom.addDiff(destLen, baseLen, added)
					if neg, okN := checkedNeg64(added); okN {
						dom.addDiff(baseLen, destLen, neg)
					}
				} else {
					dom.addDiff(baseLen, destLen, 0)
				}
				return true
			}
		}
	}
	return false
}

func bindVarFromRHS(dom *boundsDomain, name string, rhs *gotreesitter.Node, lang *gotreesitter.Language, src []byte) {
	if dom == nil || name == "" || rhs == nil {
		return
	}
	selfRef := nodeReferencesIdent(rhs, name, lang, src)
	if selfRef {
		// Compute bounds against pre-assignment domain before forgetting old name to prevent UNSAT.
		mn, hasMn, mx, hasMx := dom.interval(rhs, lang, src)
		// Preserve append(xs, e...) length growth when self-referencing.
		unwrapped := unwrapParensNode(rhs, lang)
		var appendBase string
		var appendAdded int64
		appendExact := false
		if unwrapped != nil && unwrapped.Type(lang) == "call_expression" {
			fn := unwrapped.ChildByFieldName("function", lang)
			argsNode := unwrapped.ChildByFieldName("arguments", lang)
			if fn != nil && argsNode != nil && string(src[fn.StartByte():fn.EndByte()]) == "append" {
				args := collectArgNodes(argsNode)
				if len(args) >= 1 && strings.TrimSpace(string(src[args[0].StartByte():args[0].EndByte()])) == name {
					oldLen := lenVarPrefix + sanitizeLenName(name)
					var oldMin int64
					var hasOldMin bool
					if lb, ok := dom.upperDiff(boundsZeroNode, oldLen); ok {
						oldMin, hasOldMin = checkedNeg64(lb)
					}
					isVariadic := strings.Contains(string(src[argsNode.StartByte():argsNode.EndByte()]), "...")
					if hasOldMin {
						if !isVariadic {
							if s, ok := checkedAdd64(oldMin, int64(len(args)-1)); ok {
								appendBase = name
								appendAdded = s
								appendExact = true
							}
						} else {
							appendBase = name
							appendAdded = oldMin
						}
					}
				}
			}
		}
		dom.forgetVar(name)
		if hasMn {
			if neg, ok := checkedNeg64(mn); ok {
				dom.addDiff(boundsZeroNode, name, neg)
			}
		}
		if hasMx {
			dom.addDiff(name, boundsZeroNode, mx)
		}
		if appendBase != "" {
			destLen := lenVarPrefix + sanitizeLenName(name)
			if neg, ok := checkedNeg64(appendAdded); ok {
				dom.addDiff(boundsZeroNode, destLen, neg)
			}
			_ = appendExact
		}
		return
	}
	dom.forgetVar(name)
	if bindCallLenBounds(dom, name, rhs, lang, src) {
		return
	}
	if affV, affC, ok := extractAffine(rhs, lang, src); ok {
		if affV == "" {
			dom.addDiff(name, boundsZeroNode, affC)
			if neg, okN := checkedNeg64(affC); okN {
				dom.addDiff(boundsZeroNode, name, neg)
			}
		} else {
			dom.addDiff(name, affV, affC)
			if neg, okN := checkedNeg64(affC); okN {
				dom.addDiff(affV, name, neg)
			}
			if affC == 0 && !isLenVar(affV) {
				// Copy slice/string length equality for `ys := xs`.
				dom.addDiff(lenVarPrefix+sanitizeLenName(name), lenVarPrefix+sanitizeLenName(affV), 0)
				dom.addDiff(lenVarPrefix+sanitizeLenName(affV), lenVarPrefix+sanitizeLenName(name), 0)
			}
		}
		return
	}
	mn, hasMn, mx, hasMx := dom.interval(rhs, lang, src)
	if hasMn {
		if neg, ok := checkedNeg64(mn); ok {
			dom.addDiff(boundsZeroNode, name, neg)
		}
	}
	if hasMx {
		dom.addDiff(name, boundsZeroNode, mx)
	}
}

func verifyFnEnsures(sp *fnContractSpec, ensuresNode *gotreesitter.Node, pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte) ProofItem {
	return verifyFnEnsuresWithStructs(sp, ensuresNode, pureFuncs, nil, lang, src, VerifyOptions{}, "")
}

func verifyFnEnsuresWithStructs(sp *fnContractSpec, ensuresNode *gotreesitter.Node, pureFuncs map[string]*fnContractSpec, structs map[string]*structRefinementSpec, lang *gotreesitter.Language, src []byte, opts VerifyOptions, curFile string) ProofItem {
	pt := ensuresNode.StartPoint()
	goalText := string(src[ensuresNode.StartByte():ensuresNode.EndByte()])
	item := ProofItem{
		Kind:      "ensures",
		Name:      sp.name,
		Line:      int(pt.Row) + 1,
		Col:       int(pt.Column) + 1,
		File:      curFile,
		Goal:      goalText,
		StartByte: ensuresNode.StartByte(),
		EndByte:   ensuresNode.EndByte(),
	}
	if sp.body == nil {
		item.Status = ProofRuntime
		item.Tactic = "bounds"
		return item
	}
	if unmodeled, why := hasUnmodeledEnsuresConstruct(sp.body, lang, src); unmodeled {
		item.Status = ProofRuntime
		item.Tactic = "runtime"
		item.Detail = why
		if opts.Explain {
			item.Trace = append(item.Trace, "fallback to runtime: "+why)
		}
		return item
	}

	var trace []string
	var tracePtr *[]string
	if opts.Explain {
		tracePtr = &trace
	}
	addTrace := func(msg string) {
		if opts.Explain {
			trace = append(trace, msg)
		}
	}

	ptrRefinedParams := make(map[string]*structRefinementSpec)
	base := newBoundsDomain()
	for _, p := range sp.params {
		baseType, isPtr := stripPointerType(p.typ)
		if isPtr {
			if st, ok := structs[baseType]; ok && (len(st.fieldWheres) > 0 || len(st.invariants) > 0) {
				ptrRefinedParams[p.name] = st
			}
		} else {
			assumeStructRefinements(base, p, structs, lang, src, tracePtr, curFile)
		}
	}
	for _, req := range sp.requires {
		base.assumeExpr(req, lang, src, true)
		addTrace("assume requires: " + string(src[req.StartByte():req.EndByte()]))
	}

	assumePtrRefinement := func(dom *boundsDomain, cond *gotreesitter.Node, positive bool) {
		if len(ptrRefinedParams) == 0 {
			return
		}
		if vname, ok := extractNonNilVar(cond, lang, src, positive); ok {
			if st, tracked := ptrRefinedParams[vname]; tracked {
				assumeStructRefinementsForType(dom, vname, st, lang, src, tracePtr, curFile)
			}
		}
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
				if isMakeOrAppend := bindCallLenBounds(c, "result", unwrapped, lang, src); !isMakeOrAppend {
					if disproved, detail, ce := applyCalleeContractWithTrace(c, unwrapped, "result", pureFuncs, lang, src, tracePtr, curFile); disproved {
						outcomes = append(outcomes, pathOutcome{status: ProofDisproved, detail: detail, ce: ce})
						return
					}
				}
			} else if vn, offset, ok := extractAffine(retExpr, lang, src); ok {
				if vn == "" {
					c.addDiff("result", boundsZeroNode, offset)
					c.addDiff(boundsZeroNode, "result", -offset)
				} else {
					c.addDiff("result", vn, offset)
					c.addDiff(vn, "result", -offset)
					if offset == 0 && !isLenVar(vn) {
						c.addDiff(lenVarPrefix+"result", lenVarPrefix+sanitizeLenName(vn), 0)
						c.addDiff(lenVarPrefix+sanitizeLenName(vn), lenVarPrefix+"result", 0)
					}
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
		st, detail, ce := checkExprWithPiecewise(c, ensuresNode, lang, src, tracePtr, 0)
		if retExpr != nil {
			addTrace(fmt.Sprintf("return %s => %s (%s)", strings.TrimSpace(string(src[retExpr.StartByte():retExpr.EndByte()])), st, detail))
		}
		outcomes = append(outcomes, pathOutcome{status: st, detail: detail, ce: ce})
	}

	var walkBlock func(dom *boundsDomain, blk *gotreesitter.Node) (terminated bool)
	var walkIf func(dom *boundsDomain, ifNode *gotreesitter.Node) bool
	walkIf = func(dom *boundsDomain, ifNode *gotreesitter.Node) bool {
		if init := ifNode.ChildByFieldName("initializer", lang); init != nil {
			for name := range collectMutatedVars(init, lang, src) {
				dom.forgetVar(name)
			}
			if init.Type(lang) == "short_var_declaration" {
				left := init.ChildByFieldName("left", lang)
				right := init.ChildByFieldName("right", lang)
				if left != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() == 1 &&
					right != nil && right.Type(lang) == "expression_list" && right.NamedChildCount() == 1 {
					lhs := left.NamedChild(0)
					rhs := right.NamedChild(0)
					if lhs != nil && lhs.Type(lang) == "identifier" {
						bindVarFromRHS(dom, string(src[lhs.StartByte():lhs.EndByte()]), rhs, lang, src)
					}
				}
			}
		}
		cond := ifNode.ChildByFieldName("condition", lang)
		cons := ifNode.ChildByFieldName("consequence", lang)
		alt := ifNode.ChildByFieldName("alternative", lang)
		condText := ""
		if cond != nil {
			condText = strings.TrimSpace(string(src[cond.StartByte():cond.EndByte()]))
		}
		tDom := dom.clone()
		tDom.assumeExpr(cond, lang, src, true)
		assumePtrRefinement(tDom, cond, true)
		if condText != "" {
			addTrace("branch true: " + condText)
		}
		tTerm := walkBlock(tDom, cons)
		fTerm := false
		if alt != nil {
			fDom := dom.clone()
			fDom.assumeExpr(cond, lang, src, false)
			assumePtrRefinement(fDom, cond, false)
			if condText != "" {
				addTrace("branch false: !(" + condText + ")")
			}
			if alt.Type(lang) == "if_statement" {
				fTerm = walkIf(fDom, alt)
			} else {
				fTerm = walkBlock(fDom, alt)
			}
			if tTerm && fTerm {
				return true
			}
		}
		if tTerm && !fTerm {
			if alt != nil {
				for name := range collectMutatedVars(alt, lang, src) {
					dom.forgetVar(name)
				}
			}
			dom.assumeExpr(cond, lang, src, false)
			assumePtrRefinement(dom, cond, false)
		} else if !tTerm && fTerm {
			for name := range collectMutatedVars(cons, lang, src) {
				dom.forgetVar(name)
			}
			dom.assumeExpr(cond, lang, src, true)
			assumePtrRefinement(dom, cond, true)
		} else {
			// Branch may have mutated variables without returning; conservatively forget mutated vars.
			for name := range collectMutatedVars(ifNode, lang, src) {
				dom.forgetVar(name)
			}
		}
		return false
	}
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
				assumePtrRefinement(elseDom, cond, false)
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
				assumePtrRefinement(dom, cond, true)
			case "guard_let_statement":
				if wn := st.ChildByFieldName("where", lang); wn != nil {
					dom.assumeExpr(wn, lang, src, true)
				}
			case "if_statement":
				if walkIf(dom, st) {
					return true
				}
			case "assignment_statement":
				left := st.ChildByFieldName("left", lang)
				right := st.ChildByFieldName("right", lang)
				opNode := st.ChildByFieldName("operator", lang)
				op := "="
				if opNode != nil {
					op = string(src[opNode.StartByte():opNode.EndByte()])
				}
				if left != nil {
					var lhsItems []*gotreesitter.Node
					if left.Type(lang) == "expression_list" {
						for k := 0; k < int(left.NamedChildCount()); k++ {
							lhsItems = append(lhsItems, left.NamedChild(k))
						}
					} else {
						lhsItems = append(lhsItems, left)
					}
					if op == "=" && len(lhsItems) == 1 && lhsItems[0] != nil &&
						(lhsItems[0].Type(lang) == "identifier" || lhsItems[0].Type(lang) == "selector_expression") && right != nil {
						name := string(src[lhsItems[0].StartByte():lhsItems[0].EndByte()])
						rEl := right
						if rEl.Type(lang) == "expression_list" && rEl.NamedChildCount() == 1 {
							rEl = rEl.NamedChild(0)
						}
						if rEl != nil && rEl.Type(lang) != "expression_list" {
							bindVarFromRHS(dom, name, rEl, lang, src)
						} else {
							dom.forgetVar(name)
						}
					} else {
						for _, lhsEl := range lhsItems {
							if lhsEl != nil && (lhsEl.Type(lang) == "identifier" || lhsEl.Type(lang) == "selector_expression") {
								dom.forgetVar(string(src[lhsEl.StartByte():lhsEl.EndByte()]))
							}
						}
					}
				}
			case "inc_statement", "dec_statement":
				if st.NamedChildCount() > 0 {
					target := st.NamedChild(0)
					if target != nil && (target.Type(lang) == "identifier" || target.Type(lang) == "selector_expression") {
						dom.forgetVar(string(src[target.StartByte():target.EndByte()]))
					}
				}
			case "for_statement", "for_in_statement", "for_in_index_statement":
				for name := range collectMutatedVars(st, lang, src) {
					dom.forgetVar(name)
				}
			case "let_declaration":
				nn := st.ChildByFieldName("name", lang)
				vn := st.ChildByFieldName("value", lang)
				if nn != nil {
					name := string(src[nn.StartByte():nn.EndByte()])
					if vn == nil {
						dom.forgetVar(name)
						break
					}
					unwrapped := unwrapParensNode(vn, lang)
					if unwrapped != nil && unwrapped.Type(lang) == "call_expression" {
						if !bindCallLenBounds(dom, name, unwrapped, lang, src) {
							if disproved, detail, ce := applyCalleeContractWithTrace(dom, unwrapped, name, pureFuncs, lang, src, tracePtr, curFile); disproved {
								outcomes = append(outcomes, pathOutcome{status: ProofDisproved, detail: detail, ce: ce})
								return true
							}
						}
					} else {
						bindVarFromRHS(dom, name, vn, lang, src)
					}
				}
			case "short_var_declaration":
				left := st.ChildByFieldName("left", lang)
				right := st.ChildByFieldName("right", lang)
				if left != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() > 1 {
					for k := 0; k < int(left.NamedChildCount()); k++ {
						el := left.NamedChild(k)
						if el != nil && el.Type(lang) == "identifier" {
							dom.forgetVar(string(src[el.StartByte():el.EndByte()]))
						}
					}
					break
				}
				if left != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() > 0 {
					left = left.NamedChild(0)
				}
				if right != nil && right.Type(lang) == "expression_list" && right.NamedChildCount() > 0 {
					right = right.NamedChild(0)
				}
				if left != nil && left.Type(lang) == "identifier" {
					name := string(src[left.StartByte():left.EndByte()])
					if right == nil {
						dom.forgetVar(name)
						break
					}
					unwrapped := unwrapParensNode(right, lang)
					if unwrapped != nil && unwrapped.Type(lang) == "call_expression" {
						if !bindCallLenBounds(dom, name, unwrapped, lang, src) {
							if disproved, detail, ce := applyCalleeContractWithTrace(dom, unwrapped, name, pureFuncs, lang, src, tracePtr, curFile); disproved {
								outcomes = append(outcomes, pathOutcome{status: ProofDisproved, detail: detail, ce: ce})
								return true
							}
						}
					} else {
						bindVarFromRHS(dom, name, right, lang, src)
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
	if opts.Explain && len(trace) > 0 {
		item.Trace = trace
	}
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
	if opts.Explain {
		item.Trace = append(item.Trace, "fallback to runtime: not all return paths statically discharged")
	}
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
		arg := matchCallArgForParam(args, sp.params, idx, lang, src)
		if arg == nil {
			continue
		}
		if affV, affC, ok := extractAffine(arg, lang, src); ok {
			if affV == "" {
				callDom.addDiff(param.name, boundsZeroNode, affC)
				if neg, okN := checkedNeg64(affC); okN {
					callDom.addDiff(boundsZeroNode, param.name, neg)
				}
			} else {
				if mn, hasMn, mx, hasMx := dom.interval(arg, lang, src); hasMn || hasMx {
					if hasMn {
						if neg, okN := checkedNeg64(mn); okN {
							callDom.addDiff(boundsZeroNode, param.name, neg)
						}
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
				if neg, okN := checkedNeg64(mn); okN {
					callDom.addDiff(boundsZeroNode, param.name, neg)
				}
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
	return applyCalleeContractWithTrace(dom, callNode, destVar, pureFuncs, lang, src, nil, "")
}

func applyCalleeContractWithTrace(dom *boundsDomain, callNode *gotreesitter.Node, destVar string, pureFuncs map[string]*fnContractSpec, lang *gotreesitter.Language, src []byte, trace *[]string, curFile string) (disproved bool, detail string, ce string) {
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
		dom.forgetVar(destVar)
		return false, "", ""
	}
	calleeSrc := specSource(sp.src, src)
	args := collectArgNodes(argsNode)
	callDom := projectCallArgsDomain(dom, sp, args, lang, src)
	// Also propagate len(arg) bounds into callee param's len(param).
	for idx, param := range sp.params {
		arg := matchCallArgForParam(args, sp.params, idx, lang, src)
		if arg == nil {
			continue
		}
		argUn := unwrapParensNode(arg, lang)
		if argUn != nil && (argUn.Type(lang) == "identifier" || argUn.Type(lang) == "selector_expression") {
			argLen := lenVarPrefix + sanitizeLenName(string(src[argUn.StartByte():argUn.EndByte()]))
			paramLen := lenVarPrefix + sanitizeLenName(param.name)
			if mn, hasMn, mx, hasMx := dom.intervalIdent(argLen); hasMn || hasMx {
				if hasMn {
					if neg, okN := checkedNeg64(mn); okN {
						callDom.addDiff(boundsZeroNode, paramLen, neg)
					}
				}
				if hasMx {
					callDom.addDiff(paramLen, boundsZeroNode, mx)
				}
			}
		}
	}
	locNote := ""
	if sp.file != "" && sp.file != curFile {
		locNote = " (cross-file from " + sp.file + ")"
	}
	for _, req := range sp.requires {
		st, d, c := callDom.checkExpr(req, lang, calleeSrc)
		if st == ProofDisproved {
			return true, fmt.Sprintf("call to %s%s violates precondition %s (%s)", callee, locNote, string(calleeSrc[req.StartByte():req.EndByte()]), d), c
		}
	}
	if trace != nil && len(sp.ensures) > 0 {
		*trace = append(*trace, fmt.Sprintf("chain contract from %s%s", callee, locNote))
	}
	selfRef := false
	for _, a := range args {
		if nodeReferencesIdent(a, destVar, lang, src) {
			selfRef = true
			break
		}
	}
	targetDom := dom
	tmpDest := destVar
	if selfRef {
		targetDom = dom.clone()
		tmpDest = "__FW_CALL_RESULT__"
	} else {
		dom.forgetVar(destVar)
	}
	// Map callee param names -> caller affine (baseVar, offset)
	type affMap struct {
		base string
		off  int64
		ok   bool
	}
	pmap := make(map[string]affMap, len(sp.params))
	paramLenMap := make(map[string]string, len(sp.params))
	for idx, param := range sp.params {
		arg := matchCallArgForParam(args, sp.params, idx, lang, src)
		if arg == nil {
			continue
		}
		if v, c, aok := extractAffine(arg, lang, src); aok {
			pmap[param.name] = affMap{base: v, off: c, ok: true}
			if c == 0 && v != "" && !isLenVar(v) {
				paramLenMap[lenVarPrefix+sanitizeLenName(param.name)] = lenVarPrefix + sanitizeLenName(v)
			}
		}
	}
	substSide := func(expr *gotreesitter.Node) (string, int64, bool) {
		v, c, aok := extractAffine(expr, lang, calleeSrc)
		if !aok {
			return "", 0, false
		}
		if v == "" {
			return boundsZeroNode, c, true
		}
		if v == "result" || (sp.retName != "" && v == sp.retName) {
			return tmpDest, c, true
		}
		if v == lenVarPrefix+"result" || (sp.retName != "" && v == lenVarPrefix+sanitizeLenName(sp.retName)) {
			return lenVarPrefix + sanitizeLenName(tmpDest), c, true
		}
		if isLenVar(v) {
			if mapped, found := paramLenMap[v]; found {
				return mapped, c, true
			}
			return "", 0, false
		}
		if pm, found := pmap[v]; found && pm.ok {
			sum, okSum := checkedAdd64(pm.off, c)
			if !okSum {
				return "", 0, false
			}
			if pm.base == "" {
				return boundsZeroNode, sum, true
			}
			return pm.base, sum, true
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
		op := string(calleeSrc[opNode.StartByte():opNode.EndByte()])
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
			if d, ok := checkedSub64(lc, rc); ok {
				targetDom.addDiff(rv, lv, d)
			}
		case ">":
			if d, ok := checkedSub64(lc, rc); ok {
				if d2, ok2 := checkedSub64(d, 1); ok2 {
					targetDom.addDiff(rv, lv, d2)
				}
			}
		case "<=":
			if d, ok := checkedSub64(rc, lc); ok {
				targetDom.addDiff(lv, rv, d)
			}
		case "<":
			if d, ok := checkedSub64(rc, lc); ok {
				if d2, ok2 := checkedSub64(d, 1); ok2 {
					targetDom.addDiff(lv, rv, d2)
				}
			}
		case "==":
			if d1, ok1 := checkedSub64(rc, lc); ok1 {
				if d2, ok2 := checkedSub64(lc, rc); ok2 {
					targetDom.addDiff(lv, rv, d1)
					targetDom.addDiff(rv, lv, d2)
				}
			}
		}
	}
	for _, ens := range sp.ensures {
		assumeEns(ens)
	}
	if selfRef {
		mn, hasMn, mx, hasMx := targetDom.intervalIdent(tmpDest)
		dom.forgetVar(destVar)
		if hasMn {
			if neg, ok := checkedNeg64(mn); ok {
				dom.addDiff(boundsZeroNode, destVar, neg)
			}
		}
		if hasMx {
			dom.addDiff(destVar, boundsZeroNode, mx)
		}
	}
	return false, "", ""
}

func verifyCallAndStructSites(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, fnContracts map[string]*fnContractSpec, structs map[string]*structRefinementSpec, report *ProofReport) {
	verifyCallAndStructSitesWithStats(root, lang, src, fnContracts, structs, report, nil, false, false, "")
}

func verifyCallAndStructSitesWithStats(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte, fnContracts map[string]*fnContractSpec, structs map[string]*structRefinementSpec, report *ProofReport, sharedStats map[string]*callSiteStats, skipErasure bool, explain bool, curFile string) {
	stats := sharedStats
	if stats == nil {
		stats = make(map[string]*callSiteStats)
		for name, sp := range fnContracts {
			if len(sp.requires) > 0 && isUnexportedTopLevelFn(name) {
				stats[name] = &callSiteStats{allProved: true}
			}
		}
	}

	var curPtrRefined map[string]*structRefinementSpec
	assumePtrRef := func(d *boundsDomain, cond *gotreesitter.Node, positive bool) {
		if len(curPtrRefined) == 0 {
			return
		}
		if vname, ok := extractNonNilVar(cond, lang, src, positive); ok {
			if st, tracked := curPtrRefined[vname]; tracked {
				assumeStructRefinementsForType(d, vname, st, lang, src, nil, curFile)
			}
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
		case "func_literal", "lambda_expression":
			// Reset domain inside closures so outer assumptions cannot leak in.
			prevPtr := curPtrRefined
			curPtrRefined = nil
			closureDom := newBoundsDomain()
			for i := 0; i < int(n.NamedChildCount()); i++ {
				walk(n.NamedChild(i), closureDom)
			}
			curPtrRefined = prevPtr
			return
		case "fn_declaration", "function_declaration":
			prevPtr := curPtrRefined
			curPtrRefined = make(map[string]*structRefinementSpec)
			bodyDom := newBoundsDomain()
			for _, p := range extractProofParams(n.ChildByFieldName("parameters", lang), lang, src) {
				baseType, isPtr := stripPointerType(p.typ)
				if isPtr {
					if st, ok := structs[baseType]; ok && (len(st.fieldWheres) > 0 || len(st.invariants) > 0) {
						curPtrRefined[p.name] = st
					}
				} else {
					assumeStructRefinements(bodyDom, p, structs, lang, src, nil, curFile)
				}
			}
			if cn := n.ChildByFieldName("contract", lang); cn != nil {
				for i := 0; i < int(cn.NamedChildCount()); i++ {
					cl := cn.NamedChild(i)
					if cl != nil {
						walk(cl, bodyDom)
					}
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
			curPtrRefined = prevPtr
			return
		case "block", "statement_list":
			curDom := dom.clone()
			for i := 0; i < int(n.NamedChildCount()); i++ {
				ch := n.NamedChild(i)
				walk(ch, curDom)
				if ch != nil {
					switch ch.Type(lang) {
					case "guard_statement":
						cond := ch.ChildByFieldName("condition", lang)
						curDom.assumeExpr(cond, lang, src, true)
						assumePtrRef(curDom, cond, true)
					case "guard_let_statement":
						if wn := ch.ChildByFieldName("where", lang); wn != nil {
							curDom.assumeExpr(wn, lang, src, true)
						}
					case "let_declaration":
						nn := ch.ChildByFieldName("name", lang)
						vn := ch.ChildByFieldName("value", lang)
						if nn != nil {
							name := string(src[nn.StartByte():nn.EndByte()])
							if vn != nil {
								bindVarFromRHS(curDom, name, vn, lang, src)
							} else {
								curDom.forgetVar(name)
							}
						}
					case "assignment_statement", "short_var_declaration", "inc_statement", "dec_statement":
						for name := range collectMutatedVars(ch, lang, src) {
							curDom.forgetVar(name)
						}
						if ch.Type(lang) == "assignment_statement" || ch.Type(lang) == "short_var_declaration" {
							op := "="
							if ch.Type(lang) == "assignment_statement" {
								if opN := ch.ChildByFieldName("operator", lang); opN != nil {
									op = string(src[opN.StartByte():opN.EndByte()])
								}
							}
							if op == "=" {
								left := ch.ChildByFieldName("left", lang)
								right := ch.ChildByFieldName("right", lang)
								if left != nil && right != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() == 1 &&
									right.Type(lang) == "expression_list" && right.NamedChildCount() == 1 {
									lhs := left.NamedChild(0)
									rhs := right.NamedChild(0)
									if lhs != nil && (lhs.Type(lang) == "identifier" || lhs.Type(lang) == "selector_expression") {
										bindVarFromRHS(curDom, string(src[lhs.StartByte():lhs.EndByte()]), rhs, lang, src)
									}
								}
							}
						}
					case "for_statement", "for_in_statement", "for_in_index_statement":
						for name := range collectMutatedVars(ch, lang, src) {
							curDom.forgetVar(name)
						}
					}
				}
			}
			return
		case "if_statement":
			initDom := dom.clone()
			if init := n.ChildByFieldName("initializer", lang); init != nil {
				walk(init, initDom)
				for name := range collectMutatedVars(init, lang, src) {
					initDom.forgetVar(name)
				}
				if init.Type(lang) == "short_var_declaration" {
					left := init.ChildByFieldName("left", lang)
					right := init.ChildByFieldName("right", lang)
					if left != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() == 1 &&
						right != nil && right.Type(lang) == "expression_list" && right.NamedChildCount() == 1 {
						lhs := left.NamedChild(0)
						rhs := right.NamedChild(0)
						if lhs != nil && lhs.Type(lang) == "identifier" {
							bindVarFromRHS(initDom, string(src[lhs.StartByte():lhs.EndByte()]), rhs, lang, src)
						}
					}
				}
			}
			cond := n.ChildByFieldName("condition", lang)
			if cond != nil {
				walk(cond, initDom)
			}
			cons := n.ChildByFieldName("consequence", lang)
			alt := n.ChildByFieldName("alternative", lang)
			tDom := initDom.clone()
			tDom.assumeExpr(cond, lang, src, true)
			assumePtrRef(tDom, cond, true)
			walk(cons, tDom)
			if alt != nil {
				fDom := initDom.clone()
				fDom.assumeExpr(cond, lang, src, false)
				assumePtrRef(fDom, cond, false)
				walk(alt, fDom)
			}
			for name := range collectMutatedVars(n, lang, src) {
				dom.forgetVar(name)
			}
			return
		case "call_expression":
			fnNode := n.ChildByFieldName("function", lang)
			argsNode := n.ChildByFieldName("arguments", lang)
			if fnNode != nil && argsNode != nil {
				callee := string(src[fnNode.StartByte():fnNode.EndByte()])
				if sp, ok := fnContracts[callee]; ok && len(sp.requires) > 0 {
					calleeSrc := specSource(sp.src, src)
					args := collectArgNodes(argsNode)
					callDom := projectCallArgsDomain(dom, sp, args, lang, src)
					for idx, param := range sp.params {
						arg := matchCallArgForParam(args, sp.params, idx, lang, src)
						if arg == nil {
							continue
						}
						argUn := unwrapParensNode(arg, lang)
						if argUn != nil && (argUn.Type(lang) == "identifier" || argUn.Type(lang) == "selector_expression") {
							argLen := lenVarPrefix + sanitizeLenName(string(src[argUn.StartByte():argUn.EndByte()]))
							paramLen := lenVarPrefix + sanitizeLenName(param.name)
							if mn, hasMn, mx, hasMx := dom.intervalIdent(argLen); hasMn || hasMx {
								if hasMn {
									if neg, okN := checkedNeg64(mn); okN {
										callDom.addDiff(boundsZeroNode, paramLen, neg)
									}
								}
								if hasMx {
									callDom.addDiff(paramLen, boundsZeroNode, mx)
								}
							}
						}
					}
					pt := n.StartPoint()
					cs := stats[callee]
					if cs != nil {
						cs.calls++
					}
					crossNote := ""
					if sp.file != "" && sp.file != curFile {
						crossNote = " (cross-file callee in " + sp.file + ")"
					}
					for _, req := range sp.requires {
						st, detail, ce := callDom.checkExpr(req, lang, calleeSrc)
						reqTxt := string(calleeSrc[req.StartByte():req.EndByte()])
						if st != ProofProved && cs != nil {
							cs.allProved = false
						}
						var trace []string
						if explain {
							trace = append(trace, fmt.Sprintf("call site %s%s requires: %s", callee, crossNote, reqTxt))
							trace = append(trace, fmt.Sprintf("bounds check: %s (%s)", st, detail))
						}
						if st == ProofDisproved {
							report.Items = append(report.Items, ProofItem{
								Kind:           "call-requires",
								Name:           callee,
								Line:           int(pt.Row) + 1,
								Col:            int(pt.Column) + 1,
								File:           curFile,
								Goal:           reqTxt,
								Status:         ProofDisproved,
								Tactic:         "bounds",
								Detail:         detail + crossNote,
								Counterexample: ce,
								Trace:          trace,
							})
						} else if st == ProofProved {
							report.Items = append(report.Items, ProofItem{
								Kind:   "call-requires",
								Name:   callee,
								Line:   int(pt.Row) + 1,
								Col:    int(pt.Column) + 1,
								File:   curFile,
								Goal:   reqTxt,
								Status: ProofProved,
								Tactic: "bounds",
								Detail: "caller satisfies precondition (" + detail + ")" + crossNote,
								Trace:  trace,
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
					stSrc := specSource(sp.src, src)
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
						st, detail, ce := litDom.checkExpr(cond, lang, stSrc)
						if st == ProofDisproved {
							report.Items = append(report.Items, ProofItem{
								Kind:           "invariant",
								Name:           tname,
								Line:           int(pt.Row) + 1,
								Col:            int(pt.Column) + 1,
								File:           curFile,
								Goal:           string(stSrc[cond.StartByte():cond.EndByte()]),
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
	if !skipErasure {
		for name, cs := range stats {
			if cs.calls > 0 && cs.allProved && !cs.escaped {
				if report.ErasedRequires == nil {
					report.ErasedRequires = make(map[string]bool)
				}
				report.ErasedRequires[name] = true
			}
		}
	}
}

// ---------- Slice Index Bounds Safety (`bounds_check`) ----------

func verifySliceBoundsInFn(sp *fnContractSpec, structs map[string]*structRefinementSpec, env *TypeEnv, lang *gotreesitter.Language, src []byte, opts VerifyOptions, curFile string) []ProofItem {
	if sp == nil || sp.body == nil || lang == nil {
		return nil
	}
	// Only emit bounds_check inside verified functions (contracts, decreases, loop invariants, or explicit len preconditions).
	hasDec := sp.node != nil && nodeTreeContainsType(sp.node.ChildByFieldName("contract", lang), lang, "decreases_clause")
	hasInv := nodeTreeContainsType(sp.body, lang, "loop_invariant_clause") || nodeTreeContainsType(sp.body, lang, "invariant_statement")
	if len(sp.requires) == 0 && len(sp.ensures) == 0 && !hasDec && !hasInv {
		return nil
	}

	var traceInit []string
	var traceInitPtr *[]string
	if opts.Explain {
		traceInitPtr = &traceInit
	}
	base := newBoundsDomain()
	ptrRefined := make(map[string]*structRefinementSpec)
	for _, p := range sp.params {
		baseType, isPtr := stripPointerType(p.typ)
		if isPtr {
			if st, ok := structs[baseType]; ok && (len(st.fieldWheres) > 0 || len(st.invariants) > 0) {
				ptrRefined[p.name] = st
			}
		} else {
			assumeStructRefinements(base, p, structs, lang, src, traceInitPtr, curFile)
		}
	}
	for _, req := range sp.requires {
		base.assumeExpr(req, lang, src, true)
		if opts.Explain {
			traceInit = append(traceInit, "assume requires: "+string(src[req.StartByte():req.EndByte()]))
		}
	}

	paramTypes := make(map[string]string, len(sp.params))
	for _, p := range sp.params {
		paramTypes[p.name] = strings.TrimSpace(p.typ)
	}

	isMapOperand := func(op *gotreesitter.Node) bool {
		if op == nil {
			return false
		}
		op = unwrapParensNode(op, lang)
		if op.Type(lang) == "identifier" {
			t := paramTypes[string(src[op.StartByte():op.EndByte()])]
			if strings.HasPrefix(t, "map[") {
				return true
			}
		}
		if env != nil {
			if ty, err := env.Resolve(op, lang, src); err == nil {
				if _, isMap := ty.(*MapType); isMap {
					return true
				}
			}
		}
		return false
	}

	var items []ProofItem
	checkIndex := func(dom *boundsDomain, idxExpr *gotreesitter.Node, localTrace []string) {
		op := unwrapParensNode(idxExpr.ChildByFieldName("operand", lang), lang)
		ix := unwrapParensNode(idxExpr.ChildByFieldName("index", lang), lang)
		if op == nil || ix == nil {
			return
		}
		if op.Type(lang) != "identifier" && op.Type(lang) != "selector_expression" {
			return
		}
		if isMapOperand(op) {
			return
		}
		opText := strings.TrimSpace(string(src[op.StartByte():op.EndByte()]))
		ixText := strings.TrimSpace(string(src[ix.StartByte():ix.EndByte()]))
		lenName := lenVarPrefix + sanitizeLenName(opText)
		c := dom.clone()
		c.node(lenName)
		c.ensureClosed()

		var lowSt, hiSt ProofStatus
		var lowDetail, hiDetail, lowCE, hiCE string
		iv, ic, affOK := extractAffine(ix, lang, src)
		if affOK {
			u := iv
			if u == "" {
				u = boundsZeroNode
			} else if isLenVar(u) {
				c.node(u)
			}
			// Check 0 <= u + ic  <=>  u >= -ic  <=>  ZERO - u <= ic
			if ub, ok := c.upperDiff(boundsZeroNode, u); ok && ub <= ic {
				lowSt, lowDetail = ProofProved, fmt.Sprintf("%s >= 0", ixText)
			} else if lb, ok := c.upperDiff(u, boundsZeroNode); ok && lb < -ic {
				lowSt = ProofDisproved
				lowDetail = fmt.Sprintf("negative index: %s <= %d < 0", ixText, lb+ic)
				lowCE = fmt.Sprintf("%s=%d", ixText, lb+ic)
			} else {
				lowSt, lowDetail = ProofRuntime, fmt.Sprintf("cannot prove %s >= 0", ixText)
			}
			// Check u + ic < lenName  <=>  u - lenName <= -1 - ic
			targetHi := -1 - ic
			if ub, ok := c.upperDiff(u, lenName); ok && ub <= targetHi {
				hiSt, hiDetail = ProofProved, fmt.Sprintf("%s < len(%s)", ixText, opText)
			} else if ub, ok := c.upperDiff(u, lenName); ok && ub == targetHi+1 &&
				((c.neqVar[[2]string{u, lenName}] && ic == 0) ||
					(u == boundsZeroNode && c.neqs[lenName] != nil && c.neqs[lenName][-ic])) {
				if c.neqVar[[2]string{u, lenName}] && ic == 0 {
					hiSt, hiDetail = ProofProved, fmt.Sprintf("%s <= len(%s) and %s != len(%s)", ixText, opText, ixText, opText)
				} else {
					hiSt, hiDetail = ProofProved, fmt.Sprintf("len(%s) >= %d and len(%s) != %d", opText, -ic, opText, -ic)
				}
			} else if lb, ok := c.upperDiff(lenName, u); ok {
				if nlb, okN := checkedNeg64(lb); okN && nlb >= -ic {
					hiSt = ProofDisproved
					hiDetail = fmt.Sprintf("index out of bounds: %s >= len(%s)", ixText, opText)
					hiCE = fmt.Sprintf("%s >= len(%s)", ixText, opText)
				} else {
					hiSt, hiDetail = ProofRuntime, fmt.Sprintf("cannot prove %s < len(%s)", ixText, opText)
				}
			} else {
				hiSt, hiDetail = ProofRuntime, fmt.Sprintf("cannot prove %s < len(%s)", ixText, opText)
			}
		} else {
			mn, hasMn, mx, hasMx := c.interval(ix, lang, src)
			if hasMn && mn >= 0 {
				lowSt, lowDetail = ProofProved, fmt.Sprintf("interval min %d >= 0", mn)
			} else if hasMx && mx < 0 {
				lowSt = ProofDisproved
				lowDetail = fmt.Sprintf("negative index: interval max %d < 0", mx)
				lowCE = fmt.Sprintf("%s<=%d", ixText, mx)
			} else {
				lowSt, lowDetail = ProofRuntime, fmt.Sprintf("cannot prove %s >= 0", ixText)
			}
			_, _, _, _ = hasMx, mx, c, lenName
			hiSt, hiDetail = ProofRuntime, fmt.Sprintf("cannot prove %s < len(%s)", ixText, opText)
		}

		pt := idxExpr.StartPoint()
		item := ProofItem{
			Kind:   "bounds_check",
			Name:   sp.name,
			Line:   int(pt.Row) + 1,
			Col:    int(pt.Column) + 1,
			File:   curFile,
			Goal:   fmt.Sprintf("0 <= %s && %s < len(%s)", ixText, ixText, opText),
			Tactic: "bounds",
		}
		if lowSt == ProofDisproved {
			item.Status = ProofDisproved
			item.Detail = lowDetail
			item.Counterexample = lowCE
		} else if hiSt == ProofDisproved {
			item.Status = ProofDisproved
			item.Detail = hiDetail
			item.Counterexample = hiCE
		} else if lowSt == ProofProved && hiSt == ProofProved {
			item.Status = ProofProved
			item.Detail = fmt.Sprintf("slice index %s[%s] proved in bounds", opText, ixText)
		} else {
			item.Status = ProofRuntime
			if lowSt != ProofProved {
				item.Detail = lowDetail
			} else {
				item.Detail = hiDetail
			}
		}
		if opts.Explain {
			t := append([]string(nil), localTrace...)
			t = append(t, fmt.Sprintf("check %s[%s]: lower=%s (%s), upper=%s (%s)", opText, ixText, lowSt, lowDetail, hiSt, hiDetail))
			item.Trace = t
		}
		items = append(items, item)
	}

	assumePtr := func(dom *boundsDomain, cond *gotreesitter.Node, positive bool, tr *[]string) {
		if len(ptrRefined) == 0 {
			return
		}
		if vn, ok := extractNonNilVar(cond, lang, src, positive); ok {
			if st, tracked := ptrRefined[vn]; tracked {
				assumeStructRefinementsForType(dom, vn, st, lang, src, tr, curFile)
			}
		}
	}

	var walk func(n *gotreesitter.Node, dom *boundsDomain, tr []string)
	walk = func(n *gotreesitter.Node, dom *boundsDomain, tr []string) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "index_expression":
			checkIndex(dom, n, tr)
			// Walk subexpressions for nested indexing (e.g. a[b[i]]).
			if ix := n.ChildByFieldName("index", lang); ix != nil {
				walk(ix, dom, tr)
			}
			return
		case "block", "statement_list":
			cur := dom.clone()
			curTr := append([]string(nil), tr...)
			for i := 0; i < int(n.NamedChildCount()); i++ {
				ch := n.NamedChild(i)
				walk(ch, cur, curTr)
				if ch == nil {
					continue
				}
				switch ch.Type(lang) {
				case "guard_statement":
					cond := ch.ChildByFieldName("condition", lang)
					cur.assumeExpr(cond, lang, src, true)
					assumePtr(cur, cond, true, &curTr)
					if opts.Explain && cond != nil {
						curTr = append(curTr, "guard true: "+string(src[cond.StartByte():cond.EndByte()]))
					}
				case "let_declaration":
					nn := ch.ChildByFieldName("name", lang)
					vn := ch.ChildByFieldName("value", lang)
					if nn != nil && vn != nil {
						bindVarFromRHS(cur, string(src[nn.StartByte():nn.EndByte()]), vn, lang, src)
					}
				case "assignment_statement", "short_var_declaration", "inc_statement", "dec_statement":
					for name := range collectMutatedVars(ch, lang, src) {
						cur.forgetVar(name)
					}
					if ch.Type(lang) == "assignment_statement" || ch.Type(lang) == "short_var_declaration" {
						op := "="
						if ch.Type(lang) == "assignment_statement" {
							if opN := ch.ChildByFieldName("operator", lang); opN != nil {
								op = string(src[opN.StartByte():opN.EndByte()])
							}
						}
						if op == "=" {
							left := ch.ChildByFieldName("left", lang)
							right := ch.ChildByFieldName("right", lang)
							if left != nil && right != nil && left.Type(lang) == "expression_list" && left.NamedChildCount() == 1 &&
								right.Type(lang) == "expression_list" && right.NamedChildCount() == 1 {
								lhs := left.NamedChild(0)
								rhs := right.NamedChild(0)
								if lhs != nil && (lhs.Type(lang) == "identifier" || lhs.Type(lang) == "selector_expression") {
									bindVarFromRHS(cur, string(src[lhs.StartByte():lhs.EndByte()]), rhs, lang, src)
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
			if cond != nil {
				walk(cond, dom, tr)
			}
			tDom := dom.clone()
			tTr := append([]string(nil), tr...)
			tDom.assumeExpr(cond, lang, src, true)
			assumePtr(tDom, cond, true, &tTr)
			if opts.Explain && cond != nil {
				tTr = append(tTr, "branch true: "+string(src[cond.StartByte():cond.EndByte()]))
			}
			walk(cons, tDom, tTr)
			if alt != nil {
				fDom := dom.clone()
				fTr := append([]string(nil), tr...)
				fDom.assumeExpr(cond, lang, src, false)
				assumePtr(fDom, cond, false, &fTr)
				if opts.Explain && cond != nil {
					fTr = append(fTr, "branch false: !("+string(src[cond.StartByte():cond.EndByte()])+")")
				}
				walk(alt, fDom, fTr)
			}
			// Early return in consequence/alternative refines fallthrough domain.
			tTerm := cons != nil && nodeContainsDirectReturn(cons, lang)
			fTerm := alt != nil && nodeContainsDirectReturn(alt, lang)
			if tTerm && !fTerm {
				dom.assumeExpr(cond, lang, src, false)
				assumePtr(dom, cond, false, nil)
			} else if !tTerm && fTerm {
				dom.assumeExpr(cond, lang, src, true)
				assumePtr(dom, cond, true, nil)
			}
			for name := range collectMutatedVars(n, lang, src) {
				dom.forgetVar(name)
			}
			return
		case "for_in_statement", "for_in_index_statement":
			varNode := n.ChildByFieldName("var", lang)
			iterNode := n.ChildByFieldName("iterable", lang)
			bodyNode := findChildOfType(n, lang, "block")
			loopDom := dom.clone()
			loopTr := append([]string(nil), tr...)
			for name := range collectMutatedVars(bodyNode, lang, src) {
				if varNode == nil || name != strings.TrimSpace(string(src[varNode.StartByte():varNode.EndByte()])) {
					loopDom.forgetVar(name)
				}
			}
			if varNode != nil && iterNode != nil && iterNode.Type(lang) == "range_expression" {
				lv := strings.TrimSpace(string(src[varNode.StartByte():varNode.EndByte()]))
				start := iterNode.ChildByFieldName("start", lang)
				end := iterNode.ChildByFieldName("end", lang)
				inclusive := rangeUpperOp(iterNode, lang, src) == "<="
				if sv, sc, ok := extractAffine(start, lang, src); ok {
					su := sv
					if su == "" {
						su = boundsZeroNode
					}
					loopDom.addDiff(su, lv, -sc)
				}
				if ev, ec, ok := extractAffine(end, lang, src); ok {
					eu := ev
					if eu == "" {
						eu = boundsZeroNode
					}
					limit := ec
					if !inclusive {
						limit = ec - 1
					}
					loopDom.addDiff(lv, eu, limit)
				}
				if opts.Explain {
					loopTr = append(loopTr, fmt.Sprintf("loop bound: %s in %s", lv, strings.TrimSpace(string(src[iterNode.StartByte():iterNode.EndByte()]))))
				}
			}
			walk(bodyNode, loopDom, loopTr)
			return
		case "for_statement":
			bodyNode := n.ChildByFieldName("body", lang)
			if bodyNode == nil {
				bodyNode = findChildOfType(n, lang, "block")
			}
			loopDom := dom.clone()
			loopTr := append([]string(nil), tr...)
			var loopVar string
			for i := 0; i < int(n.NamedChildCount()); i++ {
				ch := n.NamedChild(i)
				if ch == nil || ch.Type(lang) != "for_clause" {
					continue
				}
				if init := ch.ChildByFieldName("initializer", lang); init != nil && init.Type(lang) == "short_var_declaration" {
					lhs := irExtractFirstExpr(init.ChildByFieldName("left", lang), lang)
					rhs := irExtractFirstExpr(init.ChildByFieldName("right", lang), lang)
					if lhs != nil && rhs != nil && lhs.Type(lang) == "identifier" {
						loopVar = strings.TrimSpace(string(src[lhs.StartByte():lhs.EndByte()]))
						if isNonDecreasingUpdate(ch.ChildByFieldName("update", lang), loopVar, lang, src) {
							if sv, sc, ok := extractAffine(rhs, lang, src); ok {
								su := sv
								if su == "" {
									su = boundsZeroNode
								}
								loopDom.addDiff(su, loopVar, -sc)
							}
							if cond := ch.ChildByFieldName("condition", lang); cond != nil {
								loopDom.assumeExpr(cond, lang, src, true)
								if opts.Explain {
									loopTr = append(loopTr, "loop condition: "+string(src[cond.StartByte():cond.EndByte()]))
								}
							}
						}
					}
				}
			}
			for name := range collectMutatedVars(bodyNode, lang, src) {
				if name != loopVar {
					loopDom.forgetVar(name)
				}
			}
			walk(bodyNode, loopDom, loopTr)
			return
		case "func_literal", "lambda_expression":
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i), dom, tr)
		}
	}
	walk(sp.body, base, traceInit)
	return items
}

func nodeContainsDirectReturn(blk *gotreesitter.Node, lang *gotreesitter.Language) bool {
	for _, st := range irFirstStmtList(blk, lang) {
		if st != nil && st.Type(lang) == "return_statement" {
			return true
		}
	}
	return false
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
		for i := range sp.params {
			a := matchCallArgForParam(args, sp.params, i, lang, src)
			if a == nil {
				return evalVal{}, false
			}
			av, aok := evalCSTNode(a, env, fns, lang, src, budget)
			if !aok {
				return evalVal{}, false
			}
			cEnv[sp.params[i].name] = av
		}
		calleeSrc := specSource(sp.src, src)
		if sp.body.Type(lang) != "block" {
			return evalCSTNode(sp.body, cEnv, fns, lang, calleeSrc, budget)
		}
		ret, returned, bok := evalCSTBlock(sp.body, cEnv, fns, lang, calleeSrc, budget)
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
			if isLast && (st.Type(lang) == "expression_statement" || isValueExprNodeType(st.Type(lang))) {
				target := st
				if st.Type(lang) == "expression_statement" && st.NamedChildCount() > 0 {
					target = st.NamedChild(0)
				}
				v, ok := evalCSTNode(target, env, fns, lang, src, budget)
				return v, true, ok
			}
			return evalVal{}, false, false
		}
	}
	return evalVal{}, false, true
}

// ---------- Inter-Procedural Locked Deadlock-Freedom Prover ----------

func verifyLockOrdering(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []ProofItem {
	type fnTarget struct {
		id     string
		line   int
		col    int
		locked bool
		node   *gotreesitter.Node
	}
	allFuncs := make(map[string]fnTarget)
	lockedNodes := make(map[string]fnTarget)
	var ordered []string

	var collectFuncs func(n *gotreesitter.Node, implType string, implLocked bool)
	collectFuncs = func(n *gotreesitter.Node, implType string, implLocked bool) {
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
				collectFuncs(item, recv, lk)
			}
			return
		case "fn_declaration", "function_declaration":
			nn := n.ChildByFieldName("name", lang)
			if nn == nil {
				break
			}
			fn := string(src[nn.StartByte():nn.EndByte()])
			id := fn
			if implType != "" {
				id = implType + "." + fn
			}
			isLocked := implLocked || n.ChildByFieldName("locked", lang) != nil
			pt := n.StartPoint()
			ft := fnTarget{id: id, line: int(pt.Row) + 1, col: int(pt.Column) + 1, locked: isLocked, node: n}
			allFuncs[id] = ft
			if isLocked {
				lockedNodes[id] = ft
				ordered = append(ordered, id)
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collectFuncs(n.NamedChild(i), implType, implLocked)
		}
	}
	collectFuncs(root, "", false)

	if len(ordered) == 0 {
		return nil
	}

	fullAdj := make(map[string][]string)
	hasIndirectOrExternal := false
	resolveTarget := func(srcID, ft string) (string, bool) {
		srcRecv := ""
		if idx := strings.IndexByte(srcID, '.'); idx >= 0 {
			srcRecv = srcID[:idx]
		}
		if _, ok := allFuncs[ft]; ok {
			return ft, true
		}
		if idx := strings.LastIndexByte(ft, '.'); idx >= 0 {
			methodName := ft[idx+1:]
			if srcRecv != "" && strings.HasPrefix(ft, "self.") {
				cand := srcRecv + "." + methodName
				if _, ok := allFuncs[cand]; ok {
					return cand, true
				}
			}
			for cand := range allFuncs {
				if strings.HasSuffix(cand, "."+methodName) {
					return cand, true
				}
			}
		}
		return "", false
	}

	for srcID, ft := range allFuncs {
		seenEdge := make(map[string]bool)
		var walkCalls func(cur *gotreesitter.Node)
		walkCalls = func(cur *gotreesitter.Node) {
			if cur == nil {
				return
			}
			if cur.Type(lang) == "call_expression" {
				if fn := cur.ChildByFieldName("function", lang); fn != nil {
					callText := string(src[fn.StartByte():fn.EndByte()])
					if targetID, ok := resolveTarget(srcID, callText); ok {
						if !seenEdge[targetID] {
							seenEdge[targetID] = true
							fullAdj[srcID] = append(fullAdj[srcID], targetID)
						}
					} else if ft.locked {
						hasIndirectOrExternal = true
					}
				}
			}
			for i := 0; i < int(cur.NamedChildCount()); i++ {
				walkCalls(cur.NamedChild(i))
			}
		}
		walkCalls(ft.node.ChildByFieldName("body", lang))
	}

	adj := make(map[string][]string)
	for _, srcID := range ordered {
		seenLocked := make(map[string]bool)
		visited := make(map[string]bool)
		var reach func(u string)
		reach = func(u string) {
			for _, v := range fullAdj[u] {
				if _, isLocked := lockedNodes[v]; isLocked {
					if !seenLocked[v] {
						seenLocked[v] = true
						adj[srcID] = append(adj[srcID], v)
					}
					continue
				}
				if !visited[v] {
					visited[v] = true
					reach(v)
				}
			}
		}
		reach(srcID)
	}

	sort.Strings(ordered)
	for _, u := range ordered {
		for _, v := range adj[u] {
			if v == u {
				lt := lockedNodes[u]
				return []ProofItem{{
					Kind:           "lock-order",
					Name:           u,
					Line:           lt.line,
					Col:            lt.col,
					Goal:           "acyclic lock acquisition order",
					Status:         ProofDisproved,
					Tactic:         "call_graph",
					Detail:         "non-reentrant lock self-deadlock: " + u + " -> " + u,
					Counterexample: u + " -> " + u,
				}}
			}
		}
	}

	if len(ordered) < 2 {
		return nil
	}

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
	if hasIndirectOrExternal {
		return []ProofItem{{
			Kind:   "lock-order",
			Name:   fmt.Sprintf("%d locked targets", len(ordered)),
			Line:   first.line,
			Col:    first.col,
			Goal:   "acyclic lock acquisition order",
			Status: ProofRuntime,
			Tactic: "call_graph",
			Detail: fmt.Sprintf("no cycle detected across %d locked functions/methods, but indirect/external calls exist", len(ordered)),
		}}
	}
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
	fmt.Fprintf(&b, "theorem %s", safeProofName(th.name))
	for _, p := range th.params {
		fmt.Fprintf(&b, " (%s : %s)", safeProofName(p.name), exportLeanType(p.typ))
	}
	b.WriteString(" : ")
	if len(th.requires) > 0 {
		for _, r := range th.requires {
			fmt.Fprintf(&b, "(%s) → ", exportLeanExpr(string(src[r.StartByte():r.EndByte()])))
		}
	}
	if th.goal == nil {
		b.WriteString("False")
	} else {
		b.WriteString(exportLeanExpr(string(src[th.goal.StartByte():th.goal.EndByte()])))
	}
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

func smtEscapeString(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func exprToSMTLIB2(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if n == nil || lang == nil {
		return "(unsupported_expr)"
	}
	n = unwrapParensNode(n, lang)
	if n == nil {
		return "(unsupported_expr)"
	}
	switch n.Type(lang) {
	case "true", "false", "identifier":
		return string(src[n.StartByte():n.EndByte()])
	case "int_literal":
		raw := strings.ReplaceAll(string(src[n.StartByte():n.EndByte()]), "_", "")
		if v, ok := new(big.Int).SetString(raw, 0); ok {
			if v.Sign() < 0 {
				return "(- " + new(big.Int).Abs(v).String() + ")"
			}
			return v.String()
		}
		return "(unsupported_expr)"
	case "interpreted_string_literal", "raw_string_literal":
		s, err := strconv.Unquote(string(src[n.StartByte():n.EndByte()]))
		if err != nil {
			return "(unsupported_expr)"
		}
		return smtEscapeString(s)
	case "unary_expression":
		op := n.ChildByFieldName("operator", lang)
		if op == nil {
			return "(unsupported_expr)"
		}
		switch string(src[op.StartByte():op.EndByte()]) {
		case "!":
			return "(not " + exprToSMTLIB2(n.ChildByFieldName("operand", lang), lang, src) + ")"
		case "-":
			return "(- " + exprToSMTLIB2(n.ChildByFieldName("operand", lang), lang, src) + ")"
		case "+":
			return exprToSMTLIB2(n.ChildByFieldName("operand", lang), lang, src)
		}
		return "(unsupported_expr)"
	case "binary_expression":
		opNode := n.ChildByFieldName("operator", lang)
		if opNode == nil {
			return "(unsupported_expr)"
		}
		op := string(src[opNode.StartByte():opNode.EndByte()])
		l := exprToSMTLIB2(n.ChildByFieldName("left", lang), lang, src)
		r := exprToSMTLIB2(n.ChildByFieldName("right", lang), lang, src)
		switch op {
		case "&&":
			return fmt.Sprintf("(and %s %s)", l, r)
		case "||":
			return fmt.Sprintf("(or %s %s)", l, r)
		case "==":
			return fmt.Sprintf("(= %s %s)", l, r)
		case "!=":
			return fmt.Sprintf("(distinct %s %s)", l, r)
		case "+", "-", "*", "<", "<=", ">", ">=":
			return fmt.Sprintf("(%s %s %s)", op, l, r)
		case "/":
			return fmt.Sprintf("(ite (or (= %s 0) (and (>= %s 0) (> %s 0))) (div %s %s) (unsupported_expr))", r, l, r, l, r)
		case "%":
			return fmt.Sprintf("(ite (or (= %s 0) (and (>= %s 0) (> %s 0))) (mod %s %s) (unsupported_expr))", r, l, r, l, r)
		}
		return "(unsupported_expr)"
	}
	return "(unsupported_expr)"
}

func isSMTProverName(name string) bool {
	b := strings.ToLower(filepath.Base(name))
	return b == "z3" || b == "cvc5" || b == "smt" || strings.Contains(b, "z3") || strings.Contains(b, "cvc5")
}

func verifyWithExternalProver(item ProofItem, th theoremSpec, opts VerifyOptions, lang *gotreesitter.Language, src []byte) ProofItem {
	item.Tactic = th.tactic
	bin := opts.ProverCmd
	if bin == "" {
		bin = os.Getenv("FW_PROVER_CMD")
	}
	if bin == "" {
		if th.tactic == "smt" {
			bin = "z3"
		} else {
			bin = th.tactic
		}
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

	isSMT := isSMTProverName(th.tactic) || isSMTProverName(resolved)
	var filePath, content string
	if isSMT {
		filePath = filepath.Join(tmpDir, "goal.smt2")
		if opts.OverflowMode == string(OverflowBV64) {
			content = exportTheoremSMTLIB2BV(th, lang, src)
		} else {
			content = ExportSMTLIB2(th, lang, src)
		}
		if strings.Contains(content, "unsupported_expr") || strings.Contains(content, "overflow_literal") {
			item.Status = ProofSkipped
			item.Detail = "goal contains expression or out-of-range literal unsupported by SMT-LIB2 export"
			return item
		}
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
	label := filepath.Base(resolved)
	if isSMT {
		if runErr == nil && strings.HasPrefix(outStr, "unsat") {
			item.Status = ProofProved
			item.Detail = "proved unsat by external " + label + " sidecar"
			return item
		}
		if strings.HasPrefix(outStr, "sat") {
			item.Status = ProofDisproved
			item.Detail = "satisfiable negation found by external " + label + " sidecar"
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

func tryExternalProverFallback(item ProofItem, params []proofParam, assumes []*gotreesitter.Node, goal *gotreesitter.Node, opts VerifyOptions, lang *gotreesitter.Language, src []byte) ProofItem {
	prover := strings.ToLower(strings.TrimSpace(opts.Prover))
	if prover == "" || prover == "builtin" {
		return item
	}
	if goal == nil {
		return item
	}
	var candidates []string
	envCmd := os.Getenv("FW_PROVER_CMD")
	switch prover {
	case "auto":
		if opts.ProverCmd != "" {
			candidates = append(candidates, opts.ProverCmd)
		} else if envCmd != "" {
			candidates = append(candidates, envCmd)
		}
		candidates = append(candidates, "z3", "cvc5", "lean")
	case "z3", "cvc5", "lean":
		if opts.ProverCmd != "" {
			candidates = append(candidates, opts.ProverCmd)
		} else if envCmd != "" {
			candidates = append(candidates, envCmd)
		} else {
			candidates = append(candidates, prover)
		}
	default:
		if opts.Explain {
			item.Trace = append(item.Trace, fmt.Sprintf("prover=%q unknown; kept %s", opts.Prover, item.Status))
		}
		return item
	}

	var resolved string
	var chosen string
	for _, cand := range candidates {
		if path, err := exec.LookPath(cand); err == nil {
			resolved = path
			chosen = cand
			break
		}
	}
	if resolved == "" {
		if opts.Explain {
			item.Trace = append(item.Trace, fmt.Sprintf("prover=%s: unavailable (%s not installed); falling back to %s", prover, strings.Join(candidates, ", "), item.Status))
		}
		return item
	}

	th := theoremSpec{
		name:     item.Name,
		params:   params,
		requires: assumes,
		goal:     goal,
		tactic:   filepath.Base(chosen),
	}
	if !isSMTProverName(th.tactic) && th.tactic != "lean" {
		th.tactic = prover
	}
	ext := verifyWithExternalProver(item, th, VerifyOptions{
		ProverCmd:    resolved,
		OverflowMode: opts.OverflowMode,
	}, lang, src)
	if ext.Status == ProofProved || ext.Status == ProofDisproved {
		if opts.Explain {
			ext.Trace = append(append([]string(nil), item.Trace...), fmt.Sprintf("prover=%s (%s): %s (%s)", prover, filepath.Base(resolved), ext.Status, ext.Detail))
		}
		return ext
	}
	if opts.Explain {
		item.Trace = append(item.Trace, fmt.Sprintf("prover=%s (%s): %s; kept %s", prover, filepath.Base(resolved), ext.Detail, item.Status))
	}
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
