package ferrouswheel

import (
	"fmt"
	"sort"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// ProofExportOptions controls which obligations are included in proof export.
type ProofExportOptions struct {
	BitVec           bool
	IncludeTheorems  bool
	IncludeContracts bool
	IncludeStructs   bool
}

// DefaultProofExportOptions enables exporting theorems, function contracts, and struct invariants.
func DefaultProofExportOptions() ProofExportOptions {
	return ProofExportOptions{
		IncludeTheorems:  true,
		IncludeContracts: true,
		IncludeStructs:   true,
	}
}

// ProofArtifact holds exported Lean 4 and SMT-LIB2 obligations for a single verification target.
type ProofArtifact struct {
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	DisplayName  string `json:"displayName"`
	Lean4        string `json:"lean4"`
	SMT2         string `json:"smt2"`
	SMT2BV       string `json:"smt2bv"`
	OverflowMode string `json:"overflowMode"`
}

func exportNodeText(n *gotreesitter.Node, src []byte) string {
	if n == nil || n.EndByte() > uint32(len(src)) || n.StartByte() > n.EndByte() {
		return ""
	}
	return strings.TrimSpace(string(src[n.StartByte():n.EndByte()]))
}

func safeProofName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "proof"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "_" + out
	}
	return out
}

func exportLeanType(t string) string {
	if w, ok := LookupIntWidth(t); ok {
		return w.LeanType()
	}
	switch strings.TrimSpace(t) {
	case "bool":
		return "Bool"
	case "string":
		return "String"
	default:
		return "Int"
	}
}

func exportSMTType(t string, bitVec bool) string {
	switch strings.TrimSpace(t) {
	case "bool":
		return "Bool"
	case "string":
		return "String"
	}
	if bitVec {
		if w, ok := LookupIntWidth(t); ok {
			return w.SMTType()
		}
		return "(_ BitVec 64)"
	}
	return "Int"
}

func exportSMTLogic(types []string, bitVec bool) string {
	if !bitVec {
		return "ALL"
	}
	for _, t := range types {
		tt := strings.TrimSpace(t)
		if tt == "bool" || tt == "string" {
			return "ALL"
		}
	}
	return "QF_BV"
}

func exportLeanExpr(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		ch := s[i]
		// Preserve string literals verbatim.
		if ch == '"' {
			b.WriteByte(ch)
			i++
			for i < len(s) {
				c := s[i]
				b.WriteByte(c)
				i++
				if c == '\\' && i < len(s) {
					b.WriteByte(s[i])
					i++
					continue
				}
				if c == '"' {
					break
				}
			}
			continue
		}
		if ch == '`' {
			b.WriteByte(ch)
			i++
			for i < len(s) {
				c := s[i]
				b.WriteByte(c)
				i++
				if c == '`' {
					break
				}
			}
			continue
		}
		if i+1 < len(s) {
			switch s[i : i+2] {
			case "&&":
				b.WriteString("∧")
				i += 2
				continue
			case "||":
				b.WriteString("∨")
				i += 2
				continue
			case "!=":
				b.WriteString("≠")
				i += 2
				continue
			case "==":
				b.WriteString("=")
				i += 2
				continue
			}
		}
		if ch == '!' {
			b.WriteString("¬")
			i++
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func buildWidthMap(params []proofParam, retType string) map[string]IntWidth {
	m := make(map[string]IntWidth, len(params)+1)
	for _, p := range params {
		if w, ok := LookupIntWidth(p.typ); ok {
			m[p.name] = w
		}
	}
	if retType != "" {
		if w, ok := LookupIntWidth(retType); ok {
			m["result"] = w
		}
	}
	return m
}

func exportExprSMT(n *gotreesitter.Node, widths map[string]IntWidth, lang *gotreesitter.Language, src []byte, bitVec bool) string {
	if bitVec {
		return ExprToSMTLIB2BV(n, widths, 64, lang, src)
	}
	return exprToSMTLIB2(n, lang, src)
}

// ExportFnContractLean4 exports a function's requires/ensures contract as a Lean 4 theorem obligation.
func ExportFnContractLean4(sp *fnContractSpec, src []byte) string {
	if sp == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("-- NOTE: function body is not encoded; 'result' is unconstrained (contract obligation stub)\n")
	fmt.Fprintf(&b, "theorem %s_contract", safeProofName(sp.name))
	for _, p := range sp.params {
		fmt.Fprintf(&b, " (%s : %s)", safeProofName(p.name), exportLeanType(p.typ))
	}
	if sp.retType != "" {
		fmt.Fprintf(&b, " (result : %s)", exportLeanType(sp.retType))
	}
	b.WriteString(" : ")
	for _, req := range sp.requires {
		fmt.Fprintf(&b, "(%s) → ", exportLeanExpr(exportNodeText(req, src)))
	}
	if len(sp.ensures) == 0 {
		b.WriteString("True")
	} else {
		goals := make([]string, 0, len(sp.ensures))
		for _, ens := range sp.ensures {
			goals = append(goals, "("+exportLeanExpr(exportNodeText(ens, src))+")")
		}
		b.WriteString(strings.Join(goals, " ∧ "))
	}
	b.WriteString(" := by\n  sorry -- function body not encoded; supply implementation proof\n")
	return b.String()
}

func extractSingleReturnExpr(body *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if body == nil || lang == nil {
		return nil
	}
	if body.Type(lang) != "block" && body.Type(lang) != "statement_list" {
		return body
	}
	stmts := irFirstStmtList(body, lang)
	if len(stmts) != 1 {
		return nil
	}
	st := stmts[0]
	if st.Type(lang) == "return_statement" {
		for k := 0; k < int(st.NamedChildCount()); k++ {
			ch := st.NamedChild(k)
			if ch != nil {
				return irExtractFirstExpr(ch, lang)
			}
		}
		return nil
	}
	if st.Type(lang) == "expression_statement" && st.NamedChildCount() > 0 {
		return st.NamedChild(0)
	}
	return nil
}

// ExportFnContractSMTLIB2 exports a function's requires/ensures contract as SMT-LIB2.
func ExportFnContractSMTLIB2(sp *fnContractSpec, lang *gotreesitter.Language, src []byte, bitVec bool) string {
	if sp == nil {
		return ""
	}
	types := make([]string, 0, len(sp.params)+1)
	for _, p := range sp.params {
		types = append(types, p.typ)
	}
	if sp.retType != "" {
		types = append(types, sp.retType)
	}
	mode := string(OverflowUnboundedZ)
	if bitVec {
		mode = string(OverflowBV64)
	}
	widths := buildWidthMap(sp.params, sp.retType)
	if sp.retName != "" && sp.retName != "result" {
		if w, ok := widths["result"]; ok {
			widths[sp.retName] = w
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "; overflow-mode: %s\n(set-logic %s)\n", mode, exportSMTLogic(types, bitVec))
	for _, p := range sp.params {
		fmt.Fprintf(&b, "(declare-const %s %s)\n", safeProofName(p.name), exportSMTType(p.typ, bitVec))
	}
	if sp.retType != "" {
		fmt.Fprintf(&b, "(declare-const result %s)\n", exportSMTType(sp.retType, bitVec))
	}
	if sp.retName != "" && sp.retName != "result" {
		fmt.Fprintf(&b, "(declare-const %s %s)\n", safeProofName(sp.retName), exportSMTType(sp.retType, bitVec))
		fmt.Fprintf(&b, "(assert (= %s result))\n", safeProofName(sp.retName))
	}
	for _, req := range sp.requires {
		fmt.Fprintf(&b, "(assert %s)\n", exportExprSMT(req, widths, lang, src, bitVec))
	}
	// Encode single-return expression bodies when representable; otherwise clearly warn.
	bodyBound := false
	if sp.retType != "" {
		if retExpr := extractSingleReturnExpr(sp.body, lang); retExpr != nil {
			smtBody := exportExprSMT(retExpr, widths, lang, src, bitVec)
			if smtBody != "" && !strings.Contains(smtBody, "unsupported_expr") && !strings.Contains(smtBody, "overflow_literal") {
				fmt.Fprintf(&b, "(assert (= result %s))\n", smtBody)
				bodyBound = true
			}
		}
	}
	if !bodyBound && len(sp.ensures) > 0 {
		b.WriteString("; WARNING: function body is not encoded; 'result' is unconstrained (contract obligation stub)\n")
	}
	if len(sp.ensures) == 1 {
		fmt.Fprintf(&b, "(assert (not %s))\n", exportExprSMT(sp.ensures[0], widths, lang, src, bitVec))
	} else if len(sp.ensures) > 1 {
		parts := make([]string, 0, len(sp.ensures))
		for _, ens := range sp.ensures {
			parts = append(parts, exportExprSMT(ens, widths, lang, src, bitVec))
		}
		fmt.Fprintf(&b, "(assert (not (and %s)))\n", strings.Join(parts, " "))
	}
	b.WriteString("(check-sat)\n")
	return b.String()
}

// ExportStructInvariantLean4 exports a refined struct's where/invariant constraints as a Lean 4 Prop definition.
func ExportStructInvariantLean4(sp *structRefinementSpec, src []byte) string {
	if sp == nil {
		return ""
	}
	names := make([]string, 0, len(sp.fields))
	for f := range sp.fields {
		names = append(names, f)
	}
	sort.Strings(names)

	var conds []string
	for _, w := range sp.fieldWheres {
		conds = append(conds, "("+exportLeanExpr(exportNodeText(w, src))+")")
	}
	for _, inv := range sp.invariants {
		conds = append(conds, "("+exportLeanExpr(exportNodeText(inv, src))+")")
	}
	if len(conds) == 0 {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "def Valid_%s", safeProofName(sp.name))
	for _, f := range names {
		fmt.Fprintf(&b, " (%s : %s)", safeProofName(f), exportLeanType(sp.fields[f]))
	}
	fmt.Fprintf(&b, " : Prop :=\n  %s\n", strings.Join(conds, " ∧ "))
	return b.String()
}

// ExportStructInvariantSMTLIB2 exports a refined struct's field declarations and negated invariant check.
func ExportStructInvariantSMTLIB2(sp *structRefinementSpec, lang *gotreesitter.Language, src []byte, bitVec bool) string {
	if sp == nil {
		return ""
	}
	names := make([]string, 0, len(sp.fields))
	for f := range sp.fields {
		names = append(names, f)
	}
	sort.Strings(names)

	params := make([]proofParam, 0, len(names))
	types := make([]string, 0, len(names))
	for _, f := range names {
		ft := sp.fields[f]
		params = append(params, proofParam{name: f, typ: ft})
		types = append(types, ft)
	}
	widths := buildWidthMap(params, "")
	mode := string(OverflowUnboundedZ)
	if bitVec {
		mode = string(OverflowBV64)
	}

	var b strings.Builder
	b.WriteString("; NOTE: checks satisfiability of invariant negation over unconstrained fields (sat means invariant is not tautological)\n")
	fmt.Fprintf(&b, "; overflow-mode: %s\n(set-logic %s)\n", mode, exportSMTLogic(types, bitVec))
	for _, p := range params {
		fmt.Fprintf(&b, "(declare-const %s %s)\n", safeProofName(p.name), exportSMTType(p.typ, bitVec))
	}
	var conds []string
	for _, w := range sp.fieldWheres {
		conds = append(conds, exportExprSMT(w, widths, lang, src, bitVec))
	}
	for _, inv := range sp.invariants {
		conds = append(conds, exportExprSMT(inv, widths, lang, src, bitVec))
	}
	if len(conds) == 1 {
		fmt.Fprintf(&b, "(assert (not %s))\n", conds[0])
	} else if len(conds) > 1 {
		fmt.Fprintf(&b, "(assert (not (and %s)))\n", strings.Join(conds, " "))
	}
	b.WriteString("(check-sat)\n")
	return b.String()
}

func exportTheoremSMTLIB2BV(th theoremSpec, lang *gotreesitter.Language, src []byte) string {
	types := make([]string, 0, len(th.params))
	for _, p := range th.params {
		types = append(types, p.typ)
	}
	widths := buildWidthMap(th.params, "")
	var b strings.Builder
	fmt.Fprintf(&b, "; overflow-mode: %s\n(set-logic %s)\n", OverflowBV64, exportSMTLogic(types, true))
	for _, p := range th.params {
		fmt.Fprintf(&b, "(declare-const %s %s)\n", safeProofName(p.name), exportSMTType(p.typ, true))
	}
	for _, req := range th.requires {
		fmt.Fprintf(&b, "(assert %s)\n", ExprToSMTLIB2BV(req, widths, 64, lang, src))
	}
	fmt.Fprintf(&b, "(assert (not %s))\n(check-sat)\n", ExprToSMTLIB2BV(th.goal, widths, 64, lang, src))
	return b.String()
}

// ExportAllProofArtifacts exports Lean 4, SMT-LIB2 (unbounded-Z), and SMT-LIB2 (QF_BV)
// artifacts for theorems, function contracts (including impl blocks), and refined structs.
func ExportAllProofArtifacts(source []byte, opts ProofExportOptions) ([]ProofArtifact, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return nil, err
	}
	tree, err := gotreesitter.NewParser(lang).Parse(source)
	if err != nil {
		return nil, err
	}
	defer tree.Release()
	root := tree.RootNode()
	if root.HasError() {
		return nil, newParseErrorsError(root, lang, source, "")
	}

	overflowMode := string(OverflowUnboundedZ)
	if opts.BitVec {
		overflowMode = string(OverflowBV64)
	}

	var out []ProofArtifact
	usedNames := make(map[string]int)
	add := func(a ProofArtifact) {
		base := a.Name
		usedNames[base]++
		if usedNames[base] > 1 {
			a.Name = fmt.Sprintf("%s_%d", base, usedNames[base])
		}
		out = append(out, a)
	}

	var walk func(n *gotreesitter.Node, impl string)
	walk = func(n *gotreesitter.Node, impl string) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "theorem_declaration":
			if opts.IncludeTheorems {
				th := parseTheoremSpec(n, lang, source)
				safe := safeProofName(th.name)
				add(ProofArtifact{
					Kind:         "theorem",
					Name:         safe,
					DisplayName:  th.name,
					Lean4:        ExportLean4(th, source),
					SMT2:         "; overflow-mode: unbounded-Z\n" + ExportSMTLIB2(th, lang, source),
					SMT2BV:       exportTheoremSMTLIB2BV(th, lang, source),
					OverflowMode: overflowMode,
				})
			}
			return
		case "impl_block":
			nextImpl := impl
			if tn := n.ChildByFieldName("type", lang); tn != nil {
				nextImpl = exportNodeText(tn, source)
			}
			for _, item := range implBodyItems(n, lang) {
				walk(item, nextImpl)
			}
			return
		case "fn_declaration":
			if opts.IncludeContracts {
				nn := n.ChildByFieldName("name", lang)
				if nn != nil {
					display := exportNodeText(nn, source)
					if impl != "" {
						display = impl + "." + display
					}
					sp := &fnContractSpec{
						name:    display,
						node:    n,
						params:  extractProofParams(n.ChildByFieldName("parameters", lang), lang, source),
						retName: extractFirstReturnName(n, lang, source),
						body:    n.ChildByFieldName("body", lang),
					}
					if rn := n.ChildByFieldName("result", lang); rn != nil {
						sp.retType = exportNodeText(rn, source)
					}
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
					if len(sp.requires) > 0 || len(sp.ensures) > 0 {
						safe := "fn_" + safeProofName(display)
						add(ProofArtifact{
							Kind:         "fn_contract",
							Name:         safe,
							DisplayName:  display,
							Lean4:        ExportFnContractLean4(sp, source),
							SMT2:         ExportFnContractSMTLIB2(sp, lang, source, false),
							SMT2BV:       ExportFnContractSMTLIB2(sp, lang, source, true),
							OverflowMode: overflowMode,
						})
					}
				}
			}
		case "struct_declaration":
			if opts.IncludeStructs {
				nn := n.ChildByFieldName("name", lang)
				if nn != nil {
					sp := &structRefinementSpec{
						name:   exportNodeText(nn, source),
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
							f := ch.ChildByFieldName("name", lang)
							ft := ch.ChildByFieldName("type", lang)
							if f != nil && ft != nil {
								sp.fields[exportNodeText(f, source)] = exportNodeText(ft, source)
							}
							if w := ch.ChildByFieldName("where", lang); w != nil {
								sp.fieldWheres = append(sp.fieldWheres, w)
							}
						case "struct_invariant":
							if c := ch.ChildByFieldName("cond", lang); c != nil {
								sp.invariants = append(sp.invariants, c)
							}
						}
					}
					if len(sp.fieldWheres) > 0 || len(sp.invariants) > 0 {
						safe := "struct_" + safeProofName(sp.name)
						add(ProofArtifact{
							Kind:         "struct_invariant",
							Name:         safe,
							DisplayName:  sp.name,
							Lean4:        ExportStructInvariantLean4(sp, source),
							SMT2:         ExportStructInvariantSMTLIB2(sp, lang, source, false),
							SMT2BV:       ExportStructInvariantSMTLIB2(sp, lang, source, true),
							OverflowMode: overflowMode,
						})
					}
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i), impl)
		}
	}
	walk(root, "")
	return out, nil
}
