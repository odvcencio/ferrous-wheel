package ferrouswheel

import (
	"fmt"
	"sort"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// PackageVerifyOptions configures whole-package verification across multiple .fw files.
type PackageVerifyOptions struct {
	VerifyOptions
	HasGoSiblings bool
}

type pkgFileUnit struct {
	name      string
	src       []byte
	tree      *gotreesitter.Tree
	root      *gotreesitter.Node
	contracts map[string]*fnContractSpec
	pureFuncs map[string]*fnContractSpec
	structs   map[string]*structRefinementSpec
}

// VerifyPackage parses and verifies all .fw files in files together as a single package.
// It shares contract, pure-function, and struct-refinement tables across files, computes
// package-wide requires erasure only when !opts.HasGoSiblings, and performs transitive
// cross-file locked deadlock cycle detection.
func VerifyPackage(files map[string][]byte, opts PackageVerifyOptions) (*ProofReport, error) {
	mode := OverflowUnboundedZ
	if m, err := NormalizeOverflowMode(opts.OverflowMode); err == nil {
		mode = m
	}
	combined := &ProofReport{OverflowMode: string(mode)}
	if len(files) == 0 {
		return combined, nil
	}

	lang, err := getFWLanguage()
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	parser := gotreesitter.NewParser(lang)
	units := make([]*pkgFileUnit, 0, len(names))
	defer func() {
		for _, u := range units {
			if u.tree != nil {
				u.tree.Release()
			}
		}
	}()

	for _, name := range names {
		src := files[name]
		tree, parseErr := parser.Parse(src)
		if parseErr != nil {
			return nil, fmt.Errorf("parse %s: %w", name, parseErr)
		}
		root := tree.RootNode()
		if root.HasError() {
			tree.Release()
			return nil, newParseErrorsError(root, lang, src, name)
		}
		contracts, pure, structs := collectVerificationSpecs(root, lang, src, name)
		units = append(units, &pkgFileUnit{
			name:      name,
			src:       src,
			tree:      tree,
			root:      root,
			contracts: contracts,
			pureFuncs: pure,
			structs:   structs,
		})
	}

	var env *TypeEnv
	if collected, collectErr := CollectTypesMulti(files); collectErr == nil {
		env = collected
	}

	// Build package-wide tables in deterministic sorted filename order.
	// Same-file declarations still take precedence when verifying each unit.
	pkgContracts := make(map[string]*fnContractSpec)
	pkgPure := make(map[string]*fnContractSpec)
	pkgStructs := make(map[string]*structRefinementSpec)
	for _, u := range units {
		for k, v := range u.contracts {
			if _, exists := pkgContracts[k]; !exists {
				pkgContracts[k] = v
			}
		}
		for k, v := range u.pureFuncs {
			if _, exists := pkgPure[k]; !exists {
				pkgPure[k] = v
			}
		}
		for k, v := range u.structs {
			if _, exists := pkgStructs[k]; !exists {
				pkgStructs[k] = v
			}
		}
	}

	// Track package-wide call sites and escapes for unexported top-level helpers.
	sharedStats := make(map[string]*callSiteStats)
	for name, sp := range pkgContracts {
		if len(sp.requires) > 0 && isUnexportedTopLevelFn(name) {
			sharedStats[name] = &callSiteStats{allProved: true}
		}
	}

	subResults := make([]pkgTCBInput, 0, len(units))

	for _, u := range units {
		vctx := &verifyContext{
			file:          u.name,
			pkgContracts:  pkgContracts,
			pkgPureFuncs:  pkgPure,
			pkgStructs:    pkgStructs,
			sharedStats:   sharedStats,
			skipLockOrder: true,
			skipTCB:       true,
			skipErasure:   true,
		}
		rep := verifyParsedSourceWithContext(u.root, lang, u.src, env, opts.VerifyOptions, vctx)
		for i := range rep.Items {
			rep.Items[i].File = u.name
		}
		combined.Items = append(combined.Items, rep.Items...)
		combined.OverflowRisks = append(combined.OverflowRisks, rep.OverflowRisks...)
		subResults = append(subResults, pkgTCBInput{
			unit:          u,
			report:        rep,
			overflowCount: len(rep.OverflowRisks),
		})
	}

	// Compute package-wide requires erasure only when there are no sibling Go files
	// and erasure is not explicitly disabled.
	if !opts.HasGoSiblings && !opts.DisableRequiresErasure {
		for name, cs := range sharedStats {
			if cs.calls > 0 && cs.allProved && !cs.escaped {
				if combined.ErasedRequires == nil {
					combined.ErasedRequires = make(map[string]bool)
				}
				combined.ErasedRequires[name] = true
			}
		}
	}

	// Run package-wide transitive locked deadlock-freedom cycle detection.
	if dlItems := verifyLockOrderingMulti(units, lang, opts.Explain); len(dlItems) > 0 {
		combined.Items = append(combined.Items, dlItems...)
	}

	// Combine TCB reports across all files.
	combined.TCB = buildPackageTCBReport(subResults, combined, string(mode))
	return combined, nil
}

type pkgTCBInput struct {
	unit          *pkgFileUnit
	report        *ProofReport
	overflowCount int
}

func buildPackageTCBReport(results []pkgTCBInput, combined *ProofReport, overflowMode string) *TCBReport {
	if overflowMode == "" {
		overflowMode = string(OverflowUnboundedZ)
	}
	tcb := &TCBReport{OverflowMode: overflowMode}

	for _, it := range combined.Items {
		switch it.Status {
		case ProofProved:
			tcb.Proved = append(tcb.Proved, it)
		case ProofBounded:
			tcb.Bounded = append(tcb.Bounded, it)
		case ProofRuntime:
			tcb.RuntimeGuarded = append(tcb.RuntimeGuarded, it)
		case ProofDisproved:
			tcb.Disproved = append(tcb.Disproved, it)
		case ProofSkipped:
			tcb.Skipped = append(tcb.Skipped, it)
		}
	}
	for name := range combined.ErasedRequires {
		tcb.ErasedRequires = append(tcb.ErasedRequires, name)
	}
	sort.Strings(tcb.ErasedRequires)

	seenEff := make(map[string]bool)
	for _, res := range results {
		ftcb, err := BuildTCBReport(res.unit.src, res.report, overflowMode, res.overflowCount)
		if err != nil || ftcb == nil {
			continue
		}
		for _, eff := range ftcb.Effects {
			sym := eff.Symbol
			if res.unit.name != "" {
				sym = res.unit.name + ": " + eff.Symbol
			}
			key := fmt.Sprintf("%s|%s|%d|%d", eff.Category, sym, eff.Line, eff.Col)
			if seenEff[key] {
				continue
			}
			seenEff[key] = true
			tcb.Effects = append(tcb.Effects, TCBEffect{
				Category: eff.Category,
				Symbol:   sym,
				Line:     eff.Line,
				Col:      eff.Col,
			})
		}
	}

	sort.SliceStable(tcb.Effects, func(i, j int) bool {
		if tcb.Effects[i].Symbol != tcb.Effects[j].Symbol {
			return tcb.Effects[i].Symbol < tcb.Effects[j].Symbol
		}
		if tcb.Effects[i].Line != tcb.Effects[j].Line {
			return tcb.Effects[i].Line < tcb.Effects[j].Line
		}
		return tcb.Effects[i].Col < tcb.Effects[j].Col
	})

	tcb.Summary = TCBSummary{
		Proved:         len(tcb.Proved),
		Bounded:        len(tcb.Bounded),
		RuntimeGuarded: len(tcb.RuntimeGuarded),
		Disproved:      len(tcb.Disproved),
		Skipped:        len(tcb.Skipped),
		ErasedRequires: len(tcb.ErasedRequires),
		OverflowRisks:  len(combined.OverflowRisks),
		Effects:        len(tcb.Effects),
	}
	tcb.Assumptions = []string{
		"Go compiler and runtime semantics are trusted",
		fmt.Sprintf("Integer arithmetic overflow mode: %s", overflowMode),
	}
	if tcb.Summary.Bounded > 0 {
		tcb.Assumptions = append(tcb.Assumptions, "Bounded-tested decide obligations are not universal proofs")
	}
	if tcb.Summary.RuntimeGuarded > 0 {
		tcb.Assumptions = append(tcb.Assumptions, "Runtime-guarded contracts depend on emitted runtime checks executing")
	}
	if tcb.Summary.ErasedRequires > 0 {
		tcb.Assumptions = append(tcb.Assumptions, "Erased helper requires clauses assume all callers are within this verified package")
	}
	if tcb.Summary.OverflowRisks > 0 {
		tcb.Assumptions = append(tcb.Assumptions, fmt.Sprintf("%d arithmetic operation(s) may overflow machine integer bounds unless constrained", tcb.Summary.OverflowRisks))
	}
	if tcb.Summary.Effects > 0 {
		tcb.Assumptions = append(tcb.Assumptions, "External packages and unverified effects are outside the verifier proof boundary")
	}
	return tcb
}

func verifyLockOrderingMulti(units []*pkgFileUnit, lang *gotreesitter.Language, explain bool) []ProofItem {
	type fnTarget struct {
		id     string
		file   string
		src    []byte
		line   int
		col    int
		locked bool
		node   *gotreesitter.Node
	}
	allFuncs := make(map[string]fnTarget)
	lockedNodes := make(map[string]fnTarget)
	var ordered []string

	for _, u := range units {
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
					recv = string(u.src[tn.StartByte():tn.EndByte()])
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
				fn := string(u.src[nn.StartByte():nn.EndByte()])
				id := fn
				if implType != "" {
					id = implType + "." + fn
				}
				isLocked := implLocked || n.ChildByFieldName("locked", lang) != nil
				pt := n.StartPoint()
				ft := fnTarget{
					id:     id,
					file:   u.name,
					src:    u.src,
					line:   int(pt.Row) + 1,
					col:    int(pt.Column) + 1,
					locked: isLocked,
					node:   n,
				}
				if _, exists := allFuncs[id]; !exists {
					allFuncs[id] = ft
				}
				if isLocked {
					if _, exists := lockedNodes[id]; !exists {
						lockedNodes[id] = ft
						ordered = append(ordered, id)
					}
				}
			}
			for i := 0; i < int(n.NamedChildCount()); i++ {
				collectFuncs(n.NamedChild(i), implType, implLocked)
			}
		}
		collectFuncs(u.root, "", false)
	}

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
					callText := string(ft.src[fn.StartByte():fn.EndByte()])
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

	// Sort adjacency lists for deterministic cycle reporting.
	for k := range fullAdj {
		sort.Strings(fullAdj[k])
	}

	adj := make(map[string][]string)
	witnessPath := make(map[[2]string][]string)
	for _, srcID := range ordered {
		seenLocked := make(map[string]bool)
		visited := make(map[string]bool)
		var reach func(u string, path []string)
		reach = func(u string, path []string) {
			for _, v := range fullAdj[u] {
				nextPath := append(append([]string(nil), path...), v)
				if _, isLocked := lockedNodes[v]; isLocked {
					if !seenLocked[v] {
						seenLocked[v] = true
						adj[srcID] = append(adj[srcID], v)
						witnessPath[[2]string{srcID, v}] = nextPath
					}
					continue
				}
				if !visited[v] {
					visited[v] = true
					reach(v, nextPath)
				}
			}
		}
		reach(srcID, []string{srcID})
	}

	fmtTarget := func(id string) string {
		if ft, ok := allFuncs[id]; ok && ft.file != "" {
			return ft.file + ":" + id
		}
		return id
	}
	fmtCycle := func(cycle []string) string {
		parts := make([]string, len(cycle))
		for i, id := range cycle {
			parts[i] = fmtTarget(id)
		}
		return strings.Join(parts, " -> ")
	}

	sort.Strings(ordered)
	for _, u := range ordered {
		for _, v := range adj[u] {
			if v == u {
				lt := lockedNodes[u]
				var trace []string
				if explain {
					wp := witnessPath[[2]string{u, v}]
					trace = append(trace, "transitive lock path: "+fmtCycle(wp))
				}
				return []ProofItem{{
					Kind:           "lock-order",
					Name:           u,
					Line:           lt.line,
					Col:            lt.col,
					File:           lt.file,
					Goal:           "acyclic lock acquisition order",
					Status:         ProofDisproved,
					Tactic:         "call_graph",
					Detail:         "non-reentrant lock self-deadlock: " + fmtTarget(u) + " -> " + fmtTarget(u),
					Counterexample: fmtTarget(u) + " -> " + fmtTarget(u),
					Trace:          trace,
				}}
			}
		}
	}

	if len(ordered) < 2 {
		return nil
	}

	state := make(map[string]int)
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
				var trace []string
				if explain {
					for i := 0; i < len(cycle)-1; i++ {
						if wp := witnessPath[[2]string{cycle[i], cycle[i+1]}]; len(wp) > 0 {
							trace = append(trace, "lock edge: "+fmtCycle(wp))
						}
					}
				}
				return []ProofItem{{
					Kind:           "lock-order",
					Name:           cycle[0],
					Line:           lt.line,
					Col:            lt.col,
					File:           lt.file,
					Goal:           "acyclic lock acquisition order",
					Status:         ProofDisproved,
					Tactic:         "call_graph",
					Detail:         "potential lock-order deadlock cycle: " + fmtCycle(cycle),
					Counterexample: fmtCycle(cycle),
					Trace:          trace,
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
			File:   first.file,
			Goal:   "acyclic lock acquisition order",
			Status: ProofRuntime,
			Tactic: "call_graph",
			Detail: fmt.Sprintf("no cycle detected across %d locked functions/methods across package, but indirect/external calls exist", len(ordered)),
		}}
	}
	return []ProofItem{{
		Kind:   "lock-order",
		Name:   fmt.Sprintf("%d locked targets", len(ordered)),
		Line:   first.line,
		Col:    first.col,
		File:   first.file,
		Goal:   "acyclic lock acquisition order",
		Status: ProofProved,
		Tactic: "call_graph",
		Detail: fmt.Sprintf("lock graph across %d locked functions/methods across package is acyclic", len(ordered)),
	}}
}
