package ferrouswheel

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// IntWidth describes a Go machine-integer type's bit width and signedness.
type IntWidth struct {
	Bits   int
	Signed bool
	Name   string
}

// LookupIntWidth maps a Go integer type name to its machine-integer width.
func LookupIntWidth(goType string) (IntWidth, bool) {
	t := strings.TrimSpace(goType)
	switch t {
	case "int8":
		return IntWidth{Bits: 8, Signed: true, Name: "int8"}, true
	case "int16":
		return IntWidth{Bits: 16, Signed: true, Name: "int16"}, true
	case "int32":
		return IntWidth{Bits: 32, Signed: true, Name: "int32"}, true
	case "rune":
		return IntWidth{Bits: 32, Signed: true, Name: "rune"}, true
	case "int64":
		return IntWidth{Bits: 64, Signed: true, Name: "int64"}, true
	case "int":
		return IntWidth{Bits: 64, Signed: true, Name: "int"}, true
	case "uint8":
		return IntWidth{Bits: 8, Signed: false, Name: "uint8"}, true
	case "byte":
		return IntWidth{Bits: 8, Signed: false, Name: "byte"}, true
	case "uint16":
		return IntWidth{Bits: 16, Signed: false, Name: "uint16"}, true
	case "uint32":
		return IntWidth{Bits: 32, Signed: false, Name: "uint32"}, true
	case "uint64":
		return IntWidth{Bits: 64, Signed: false, Name: "uint64"}, true
	case "uint":
		return IntWidth{Bits: 64, Signed: false, Name: "uint"}, true
	case "uintptr":
		return IntWidth{Bits: 64, Signed: false, Name: "uintptr"}, true
	default:
		return IntWidth{}, false
	}
}

// Min returns the minimum signed value representable by w.
func (w IntWidth) Min() (int64, bool) {
	if !w.Signed || w.Bits < 2 || w.Bits > 64 {
		return 0, false
	}
	if w.Bits == 64 {
		return -1 << 63, true
	}
	return -(int64(1) << (w.Bits - 1)), true
}

// SignedMax returns the maximum value for a signed IntWidth (0 for unsigned).
func (w IntWidth) SignedMax() int64 {
	if !w.Signed || w.Bits < 2 || w.Bits > 64 {
		return 0
	}
	if w.Bits == 64 {
		return (1 << 63) - 1
	}
	return (int64(1) << (w.Bits - 1)) - 1
}

// Max returns the maximum value representable by w.
func (w IntWidth) Max() (uint64, bool) {
	if w.Bits < 1 || w.Bits > 64 {
		return 0, false
	}
	if w.Signed {
		return uint64(w.SignedMax()), true
	}
	if w.Bits == 64 {
		return ^uint64(0), true
	}
	return (uint64(1) << w.Bits) - 1, true
}

func (w IntWidth) bigBounds() (*big.Int, *big.Int) {
	if w.Signed {
		lo, _ := w.Min()
		return big.NewInt(lo), big.NewInt(w.SignedMax())
	}
	hi, _ := w.Max()
	return big.NewInt(0), new(big.Int).SetUint64(hi)
}

// SMTType returns the SMT-LIB2 bitvector sort for w.
func (w IntWidth) SMTType() string {
	bits := w.Bits
	if bits <= 0 {
		bits = 64
	}
	return fmt.Sprintf("(_ BitVec %d)", bits)
}

// LeanType returns the Lean 4 fixed-width integer type name for w.
func (w IntWidth) LeanType() string {
	switch w.Bits {
	case 8:
		if w.Signed {
			return "Int8"
		}
		return "UInt8"
	case 16:
		if w.Signed {
			return "Int16"
		}
		return "UInt16"
	case 32:
		if w.Signed {
			return "Int32"
		}
		return "UInt32"
	case 64:
		if w.Signed {
			return "Int64"
		}
		return "UInt64"
	default:
		return "Int"
	}
}

// OverflowMode describes how arithmetic overflow is modeled during verification.
type OverflowMode string

const (
	OverflowUnboundedZ OverflowMode = "unbounded-Z"
	OverflowBV64       OverflowMode = "bv64"
	OverflowChecked    OverflowMode = "checked"
)

// NormalizeOverflowMode validates and normalizes a CLI/API overflow mode string.
func NormalizeOverflowMode(mode string) (OverflowMode, error) {
	switch strings.TrimSpace(mode) {
	case "", string(OverflowUnboundedZ):
		return OverflowUnboundedZ, nil
	case string(OverflowBV64):
		return OverflowBV64, nil
	case string(OverflowChecked):
		return OverflowChecked, nil
	default:
		return "", fmt.Errorf("invalid overflow mode %q (expected unbounded-Z, bv64, or checked)", mode)
	}
}

// OverflowObligation captures a potential machine-integer overflow site.
type OverflowObligation struct {
	Kind             string   `json:"kind"`
	Expr             string   `json:"expr"`
	Type             string   `json:"type"`
	Width            IntWidth `json:"width"`
	Line             int      `json:"line"`
	Col              int      `json:"col"`
	ProvenNoOverflow bool     `json:"provenNoOverflow"`
	Counterexample   string   `json:"counterexample,omitempty"`
	SideCondition    string   `json:"sideCondition"`
}

func bvNodeText(n *gotreesitter.Node, src []byte) string {
	if n == nil || int(n.EndByte()) > len(src) || n.StartByte() > n.EndByte() {
		return ""
	}
	return strings.TrimSpace(string(src[n.StartByte():n.EndByte()]))
}

func parseBigIntLit(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (*big.Int, bool) {
	if n == nil {
		return nil, false
	}
	n = unwrapParensNode(n, lang)
	if n == nil {
		return nil, false
	}
	switch n.Type(lang) {
	case "int_literal":
		raw := strings.ReplaceAll(bvNodeText(n, src), "_", "")
		v, ok := new(big.Int).SetString(raw, 0)
		return v, ok
	case "unary_expression":
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		operand := n.ChildByFieldName("operand", lang)
		if op == "-" {
			if v, ok := parseBigIntLit(operand, lang, src); ok {
				return v.Neg(v), true
			}
		}
		if op == "+" {
			return parseBigIntLit(operand, lang, src)
		}
	}
	return nil, false
}

func inferOperandWidth(n *gotreesitter.Node, widths map[string]IntWidth, lang *gotreesitter.Language, src []byte) (IntWidth, bool) {
	if n == nil {
		return IntWidth{}, false
	}
	n = unwrapParensNode(n, lang)
	if n == nil {
		return IntWidth{}, false
	}
	switch n.Type(lang) {
	case "identifier":
		w, ok := widths[bvNodeText(n, src)]
		return w, ok
	case "unary_expression":
		return inferOperandWidth(n.ChildByFieldName("operand", lang), widths, lang, src)
	case "binary_expression":
		if w, ok := inferOperandWidth(n.ChildByFieldName("left", lang), widths, lang, src); ok {
			return w, true
		}
		return inferOperandWidth(n.ChildByFieldName("right", lang), widths, lang, src)
	}
	return IntWidth{}, false
}

// bigInterval returns [lo, hi] for n over exact arbitrary-precision integers using dom and param widths.
func bigInterval(n *gotreesitter.Node, widths map[string]IntWidth, dom *boundsDomain, lang *gotreesitter.Language, src []byte) (*big.Int, *big.Int, bool) {
	if n == nil {
		return nil, nil, false
	}
	n = unwrapParensNode(n, lang)
	if n == nil {
		return nil, nil, false
	}
	if v, ok := parseBigIntLit(n, lang, src); ok {
		return new(big.Int).Set(v), new(big.Int).Set(v), true
	}
	if n.Type(lang) == "identifier" {
		name := bvNodeText(n, src)
		w, hasW := widths[name]
		var lo, hi *big.Int
		if hasW {
			lo, hi = w.bigBounds()
		}
		if dom != nil {
			dmin, hasMin, dmax, hasMax := dom.interval(n, lang, src)
			if hasMin {
				bmin := big.NewInt(dmin)
				if lo == nil || bmin.Cmp(lo) > 0 {
					lo = bmin
				}
			}
			if hasMax {
				bmax := big.NewInt(dmax)
				if hi == nil || bmax.Cmp(hi) < 0 {
					hi = bmax
				}
			}
		}
		if lo != nil && hi != nil {
			return lo, hi, true
		}
		return nil, nil, false
	}
	if dom != nil {
		dmin, hasMin, dmax, hasMax := dom.interval(n, lang, src)
		if hasMin && hasMax {
			return big.NewInt(dmin), big.NewInt(dmax), true
		}
	}
	return nil, nil, false
}

func bigMinMax(vals ...*big.Int) (*big.Int, *big.Int) {
	lo := new(big.Int).Set(vals[0])
	hi := new(big.Int).Set(vals[0])
	for _, v := range vals[1:] {
		if v.Cmp(lo) < 0 {
			lo.Set(v)
		}
		if v.Cmp(hi) > 0 {
			hi.Set(v)
		}
	}
	return lo, hi
}

func bigTwosComplementWrap(v *big.Int, w IntWidth) *big.Int {
	mod := new(big.Int).Lsh(big.NewInt(1), uint(w.Bits))
	r := new(big.Int).Mod(v, mod)
	if w.Signed {
		half := new(big.Int).Lsh(big.NewInt(1), uint(w.Bits-1))
		if r.Cmp(half) >= 0 {
			r.Sub(r, mod)
		}
	}
	return r
}

func checkOpOverflow(op string, left, right *gotreesitter.Node, widths map[string]IntWidth, dom *boundsDomain, lang *gotreesitter.Language, src []byte) (OverflowObligation, bool) {
	w, ok := inferOperandWidth(left, widths, lang, src)
	if !ok {
		if right != nil {
			w, ok = inferOperandWidth(right, widths, lang, src)
		}
	}
	if !ok {
		// Only inspect literals-only ops or typed integer expressions when no width is known.
		if _, isLit := parseBigIntLit(left, lang, src); !isLit {
			return OverflowObligation{}, false
		}
		w, _ = LookupIntWidth("int")
	}

	loW, hiW := w.bigBounds()
	var kind, sideCond string
	var resLo, resHi, witnessVal *big.Int
	var witnessExpr string
	lText := bvNodeText(left, src)
	rText := bvNodeText(right, src)

	if right == nil { // unary '-'
		kind = "neg"
		sideCond = fmt.Sprintf("no_overflow_neg_%s(%s)", w.Name, lText)
		lLo, lHi, lOK := bigInterval(left, widths, dom, lang, src)
		if !lOK {
			lLo, lHi = new(big.Int).Set(loW), new(big.Int).Set(hiW)
		}
		resLo = new(big.Int).Neg(lHi)
		resHi = new(big.Int).Neg(lLo)
		if resLo.Cmp(loW) < 0 {
			witnessVal = resLo
			witnessExpr = fmt.Sprintf("%s=%s", lText, lHi.String())
		} else if resHi.Cmp(hiW) > 0 {
			witnessVal = resHi
			witnessExpr = fmt.Sprintf("%s=%s", lText, lLo.String())
		}
	} else {
		lLo, lHi, lOK := bigInterval(left, widths, dom, lang, src)
		if !lOK {
			lLo, lHi = new(big.Int).Set(loW), new(big.Int).Set(hiW)
		}
		rLo, rHi, rOK := bigInterval(right, widths, dom, lang, src)
		if !rOK {
			rLo, rHi = new(big.Int).Set(loW), new(big.Int).Set(hiW)
		}
		switch op {
		case "+":
			kind = "add"
			sideCond = fmt.Sprintf("no_overflow_add_%s(%s, %s)", w.Name, lText, rText)
			resLo = new(big.Int).Add(lLo, rLo)
			resHi = new(big.Int).Add(lHi, rHi)
			if resHi.Cmp(hiW) > 0 {
				witnessVal = resHi
				if lText != "" && rText != "" && lOK && lLo.Cmp(lHi) != 0 {
					witnessExpr = fmt.Sprintf("%s=%s", lText, lHi.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lHi.String(), rText, rHi.String())
				}
			} else if resLo.Cmp(loW) < 0 {
				witnessVal = resLo
				witnessExpr = fmt.Sprintf("%s=%s", lText, lLo.String())
			}
		case "-":
			kind = "sub"
			sideCond = fmt.Sprintf("no_overflow_sub_%s(%s, %s)", w.Name, lText, rText)
			resLo = new(big.Int).Sub(lLo, rHi)
			resHi = new(big.Int).Sub(lHi, rLo)
			if resLo.Cmp(loW) < 0 {
				witnessVal = resLo
				witnessExpr = fmt.Sprintf("%s=%s", lText, lLo.String())
			} else if resHi.Cmp(hiW) > 0 {
				witnessVal = resHi
				witnessExpr = fmt.Sprintf("%s=%s", lText, lHi.String())
			}
		case "*":
			kind = "mul"
			sideCond = fmt.Sprintf("no_overflow_mul_%s(%s, %s)", w.Name, lText, rText)
			p1 := new(big.Int).Mul(lLo, rLo)
			p2 := new(big.Int).Mul(lLo, rHi)
			p3 := new(big.Int).Mul(lHi, rLo)
			p4 := new(big.Int).Mul(lHi, rHi)
			resLo, resHi = bigMinMax(p1, p2, p3, p4)
			if resHi.Cmp(hiW) > 0 {
				witnessVal = resHi
				witnessExpr = fmt.Sprintf("%s=%s", lText, lHi.String())
				if lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lHi.String(), rText, rHi.String())
				}
			} else if resLo.Cmp(loW) < 0 {
				witnessVal = resLo
				witnessExpr = fmt.Sprintf("%s=%s", lText, lLo.String())
				if lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lLo.String(), rText, rHi.String())
				}
			}
		default:
			return OverflowObligation{}, false
		}
	}

	safe := resLo.Cmp(loW) >= 0 && resHi.Cmp(hiW) <= 0
	ce := ""
	if !safe && witnessVal != nil {
		wrapped := bigTwosComplementWrap(witnessVal, w)
		ce = fmt.Sprintf("%s (%s overflow wraps %s -> %s)", witnessExpr, w.Name, witnessVal.String(), wrapped.String())
	}

	return OverflowObligation{
		Kind:             kind,
		Type:             w.Name,
		Width:            w,
		ProvenNoOverflow: safe,
		Counterexample:   ce,
		SideCondition:    sideCond,
	}, true
}

// CheckExprOverflow walks arithmetic subexpressions inside node and reports overflow obligations.
func CheckExprOverflow(node *gotreesitter.Node, params []proofParam, dom *boundsDomain, lang *gotreesitter.Language, src []byte) []OverflowObligation {
	if node == nil || lang == nil {
		return nil
	}
	widths := make(map[string]IntWidth, len(params))
	for _, p := range params {
		if w, ok := LookupIntWidth(p.typ); ok {
			widths[p.name] = w
		}
	}

	var out []OverflowObligation
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		typ := n.Type(lang)
		switch typ {
		case "binary_expression":
			op := bvNodeText(n.ChildByFieldName("operator", lang), src)
			if op == "+" || op == "-" || op == "*" {
				left := n.ChildByFieldName("left", lang)
				right := n.ChildByFieldName("right", lang)
				if ob, ok := checkOpOverflow(op, left, right, widths, dom, lang, src); ok {
					pt := n.StartPoint()
					ob.Expr = bvNodeText(n, src)
					ob.Line = int(pt.Row) + 1
					ob.Col = int(pt.Column) + 1
					out = append(out, ob)
				}
			}
		case "unary_expression":
			op := bvNodeText(n.ChildByFieldName("operator", lang), src)
			if op == "-" {
				operand := n.ChildByFieldName("operand", lang)
				// Skip negative integer literals like -5; only check negated vars/exprs.
				unwrapped := unwrapParensNode(operand, lang)
				if unwrapped != nil && unwrapped.Type(lang) != "int_literal" {
					if ob, ok := checkOpOverflow("-", operand, nil, widths, dom, lang, src); ok {
						pt := n.StartPoint()
						ob.Expr = bvNodeText(n, src)
						ob.Line = int(pt.Row) + 1
						ob.Col = int(pt.Column) + 1
						out = append(out, ob)
					}
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(node)
	return out
}

// CheckFnOverflow checks arithmetic inside a function's ensures clauses and body against param widths and requires bounds.
func CheckFnOverflow(sp *fnContractSpec, lang *gotreesitter.Language, src []byte) []OverflowObligation {
	if sp == nil || lang == nil {
		return nil
	}
	dom := newBoundsDomain()
	for _, req := range sp.requires {
		dom.assumeExpr(req, lang, src, true)
	}
	var out []OverflowObligation
	for _, ens := range sp.ensures {
		out = append(out, CheckExprOverflow(ens, sp.params, dom, lang, src)...)
	}
	if sp.body != nil {
		out = append(out, CheckExprOverflow(sp.body, sp.params, dom, lang, src)...)
	}
	return out
}

// FormatOverflowModeReport formats overflow obligations for the active overflow mode.
func FormatOverflowModeReport(obs []OverflowObligation, mode OverflowMode) string {
	var b strings.Builder
	fmt.Fprintf(&b, "overflow mode: %s\n", mode)
	risks := 0
	for _, ob := range obs {
		if ob.ProvenNoOverflow {
			fmt.Fprintf(&b, "  ✓ line %d: [%s] %s (%s)\n", ob.Line, ob.Kind, ob.Expr, ob.SideCondition)
		} else {
			risks++
			fmt.Fprintf(&b, "  ! line %d: [%s] %s (%s)", ob.Line, ob.Kind, ob.Expr, ob.SideCondition)
			if ob.Counterexample != "" {
				fmt.Fprintf(&b, " | counterexample: %s", ob.Counterexample)
			}
			b.WriteByte('\n')
		}
	}
	fmt.Fprintf(&b, "overflow summary: %d checked, %d potential overflow(s)\n", len(obs), risks)
	return b.String()
}

// ExprToSMTLIB2BV translates a CST expression into SMT-LIB2 bitvector syntax using operand widths.
func ExprToSMTLIB2BV(n *gotreesitter.Node, widths map[string]IntWidth, defaultBits int, lang *gotreesitter.Language, src []byte) string {
	if defaultBits <= 0 {
		defaultBits = 64
	}
	if n == nil || lang == nil {
		return "true"
	}
	n = unwrapParensNode(n, lang)
	if n == nil {
		return "true"
	}
	switch n.Type(lang) {
	case "true", "false", "identifier":
		return bvNodeText(n, src)
	case "int_literal":
		raw := strings.ReplaceAll(bvNodeText(n, src), "_", "")
		if v, err := strconv.ParseInt(raw, 0, 64); err == nil {
			if v < 0 {
				return fmt.Sprintf("(bvneg (_ bv%d %d))", -v, defaultBits)
			}
			return fmt.Sprintf("(_ bv%d %d)", v, defaultBits)
		}
		if v, ok := new(big.Int).SetString(raw, 0); ok {
			if v.Sign() < 0 {
				return fmt.Sprintf("(bvneg (_ bv%s %d))", new(big.Int).Abs(v).String(), defaultBits)
			}
			return fmt.Sprintf("(_ bv%s %d)", v.String(), defaultBits)
		}
		return fmt.Sprintf("(_ bv%s %d)", raw, defaultBits)
	case "unary_expression":
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		operand := n.ChildByFieldName("operand", lang)
		bits := defaultBits
		if w, ok := inferOperandWidth(operand, widths, lang, src); ok {
			bits = w.Bits
		}
		if op == "!" {
			return "(not " + ExprToSMTLIB2BV(operand, widths, bits, lang, src) + ")"
		}
		if op == "-" {
			return "(bvneg " + ExprToSMTLIB2BV(operand, widths, bits, lang, src) + ")"
		}
	case "binary_expression":
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		left := n.ChildByFieldName("left", lang)
		right := n.ChildByFieldName("right", lang)
		signed := true
		bits := defaultBits
		if w, ok := inferOperandWidth(left, widths, lang, src); ok {
			signed = w.Signed
			bits = w.Bits
		} else if w, ok := inferOperandWidth(right, widths, lang, src); ok {
			signed = w.Signed
			bits = w.Bits
		}
		l := ExprToSMTLIB2BV(left, widths, bits, lang, src)
		r := ExprToSMTLIB2BV(right, widths, bits, lang, src)
		switch op {
		case "&&":
			return fmt.Sprintf("(and %s %s)", l, r)
		case "||":
			return fmt.Sprintf("(or %s %s)", l, r)
		case "==":
			return fmt.Sprintf("(= %s %s)", l, r)
		case "!=":
			return fmt.Sprintf("(distinct %s %s)", l, r)
		case "+":
			return fmt.Sprintf("(bvadd %s %s)", l, r)
		case "-":
			return fmt.Sprintf("(bvsub %s %s)", l, r)
		case "*":
			return fmt.Sprintf("(bvmul %s %s)", l, r)
		case ">":
			if signed {
				return fmt.Sprintf("(bvsgt %s %s)", l, r)
			}
			return fmt.Sprintf("(bvugt %s %s)", l, r)
		case ">=":
			if signed {
				return fmt.Sprintf("(bvsge %s %s)", l, r)
			}
			return fmt.Sprintf("(bvuge %s %s)", l, r)
		case "<":
			if signed {
				return fmt.Sprintf("(bvslt %s %s)", l, r)
			}
			return fmt.Sprintf("(bvult %s %s)", l, r)
		case "<=":
			if signed {
				return fmt.Sprintf("(bvsle %s %s)", l, r)
			}
			return fmt.Sprintf("(bvule %s %s)", l, r)
		}
	}
	return bvNodeText(n, src)
}
