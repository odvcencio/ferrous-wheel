package ferrouswheel

import (
	"fmt"
	"math/big"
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
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		switch op {
		case "&&", "||", "==", "!=", "<", "<=", ">", ">=":
			return IntWidth{}, false
		}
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
	if n.Type(lang) == "unary_expression" {
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		if op == "-" {
			olo, ohi, ook := bigInterval(n.ChildByFieldName("operand", lang), widths, dom, lang, src)
			if ook {
				return new(big.Int).Neg(ohi), new(big.Int).Neg(olo), true
			}
			return nil, nil, false
		}
		if op == "+" {
			return bigInterval(n.ChildByFieldName("operand", lang), widths, dom, lang, src)
		}
	}
	if n.Type(lang) == "binary_expression" {
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		if op == "+" || op == "-" || op == "*" {
			llo, lhi, lok := bigInterval(n.ChildByFieldName("left", lang), widths, dom, lang, src)
			rlo, rhi, rok := bigInterval(n.ChildByFieldName("right", lang), widths, dom, lang, src)
			if lok && rok {
				switch op {
				case "+":
					return new(big.Int).Add(llo, rlo), new(big.Int).Add(lhi, rhi), true
				case "-":
					return new(big.Int).Sub(llo, rhi), new(big.Int).Sub(lhi, rlo), true
				case "*":
					lo, hi := bigMinMax(new(big.Int).Mul(llo, rlo), new(big.Int).Mul(llo, rhi), new(big.Int).Mul(lhi, rlo), new(big.Int).Mul(lhi, rhi))
					return lo, hi, true
				}
			}
		}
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
				if lText != "" && rText != "" && lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lHi.String(), rText, rHi.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s", lText, lHi.String())
				}
			} else if resLo.Cmp(loW) < 0 {
				witnessVal = resLo
				if lText != "" && rText != "" && lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lLo.String(), rText, rLo.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s", lText, lLo.String())
				}
			}
		case "-":
			kind = "sub"
			sideCond = fmt.Sprintf("no_overflow_sub_%s(%s, %s)", w.Name, lText, rText)
			resLo = new(big.Int).Sub(lLo, rHi)
			resHi = new(big.Int).Sub(lHi, rLo)
			if resLo.Cmp(loW) < 0 {
				witnessVal = resLo
				if lText != "" && rText != "" && lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lLo.String(), rText, rHi.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s", lText, lLo.String())
				}
			} else if resHi.Cmp(hiW) > 0 {
				witnessVal = resHi
				if lText != "" && rText != "" && lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lHi.String(), rText, rLo.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s", lText, lHi.String())
				}
			}
		case "*":
			kind = "mul"
			sideCond = fmt.Sprintf("no_overflow_mul_%s(%s, %s)", w.Name, lText, rText)
			type mulCorner struct {
				lv, rv, prod *big.Int
			}
			corners := []mulCorner{
				{lLo, rLo, new(big.Int).Mul(lLo, rLo)},
				{lLo, rHi, new(big.Int).Mul(lLo, rHi)},
				{lHi, rLo, new(big.Int).Mul(lHi, rLo)},
				{lHi, rHi, new(big.Int).Mul(lHi, rHi)},
			}
			minC, maxC := corners[0], corners[0]
			for _, c := range corners[1:] {
				if c.prod.Cmp(minC.prod) < 0 {
					minC = c
				}
				if c.prod.Cmp(maxC.prod) > 0 {
					maxC = c
				}
			}
			resLo, resHi = minC.prod, maxC.prod
			if resHi.Cmp(hiW) > 0 {
				witnessVal = resHi
				if lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, maxC.lv.String(), rText, maxC.rv.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s", lText, maxC.lv.String())
				}
			} else if resLo.Cmp(loW) < 0 {
				witnessVal = resLo
				if lText != rText {
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, minC.lv.String(), rText, minC.rv.String())
				} else {
					witnessExpr = fmt.Sprintf("%s=%s", lText, minC.lv.String())
				}
			}
		case "/":
			kind = "div"
			sideCond = fmt.Sprintf("no_overflow_div_%s(%s, %s)", w.Name, lText, rText)
			zero := big.NewInt(0)
			if rLo.Cmp(zero) <= 0 && rHi.Cmp(zero) >= 0 {
				return OverflowObligation{
					Kind:             kind,
					Type:             w.Name,
					Width:            w,
					ProvenNoOverflow: false,
					Counterexample:   fmt.Sprintf("%s=0 (division by zero)", rText),
					SideCondition:    sideCond,
				}, true
			}
			if w.Signed {
				negOne := big.NewInt(-1)
				if lLo.Cmp(loW) <= 0 && rLo.Cmp(negOne) <= 0 && rHi.Cmp(negOne) >= 0 {
					return OverflowObligation{
						Kind:             kind,
						Type:             w.Name,
						Width:            w,
						ProvenNoOverflow: false,
						Counterexample:   fmt.Sprintf("%s=%s, %s=-1 (%s signed division overflow)", lText, loW.String(), rText, w.Name),
						SideCondition:    sideCond,
					}, true
				}
			}
			return OverflowObligation{
				Kind:             kind,
				Type:             w.Name,
				Width:            w,
				ProvenNoOverflow: true,
				SideCondition:    sideCond,
			}, true
		case "%":
			kind = "rem"
			sideCond = fmt.Sprintf("no_zero_rem_%s(%s, %s)", w.Name, lText, rText)
			zero := big.NewInt(0)
			if rLo.Cmp(zero) <= 0 && rHi.Cmp(zero) >= 0 {
				return OverflowObligation{
					Kind:             kind,
					Type:             w.Name,
					Width:            w,
					ProvenNoOverflow: false,
					Counterexample:   fmt.Sprintf("%s=0 (modulo by zero)", rText),
					SideCondition:    sideCond,
				}, true
			}
			return OverflowObligation{
				Kind:             kind,
				Type:             w.Name,
				Width:            w,
				ProvenNoOverflow: true,
				SideCondition:    sideCond,
			}, true
		case "<<", ">>":
			kind = "shr"
			if op == "<<" {
				kind = "shl"
			}
			sideCond = fmt.Sprintf("valid_shift_%s(%s, %s)", w.Name, lText, rText)
			zero := big.NewInt(0)
			maxShift := big.NewInt(int64(w.Bits))
			if rLo.Cmp(zero) < 0 {
				return OverflowObligation{
					Kind:             kind,
					Type:             w.Name,
					Width:            w,
					ProvenNoOverflow: false,
					Counterexample:   fmt.Sprintf("%s=%s (negative shift count panics)", rText, rLo.String()),
					SideCondition:    sideCond,
				}, true
			}
			if rHi.Cmp(maxShift) >= 0 {
				return OverflowObligation{
					Kind:             kind,
					Type:             w.Name,
					Width:            w,
					ProvenNoOverflow: false,
					Counterexample:   fmt.Sprintf("%s=%s (shift >= %d bits for %s)", rText, rHi.String(), w.Bits, w.Name),
					SideCondition:    sideCond,
				}, true
			}
			if op == "<<" {
				shLo := uint(rLo.Int64())
				shHi := uint(rHi.Int64())
				resLo, resHi = bigMinMax(
					new(big.Int).Lsh(lLo, shLo),
					new(big.Int).Lsh(lLo, shHi),
					new(big.Int).Lsh(lHi, shLo),
					new(big.Int).Lsh(lHi, shHi),
				)
				if resHi.Cmp(hiW) > 0 {
					witnessVal = resHi
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lHi.String(), rText, rHi.String())
				} else if resLo.Cmp(loW) < 0 {
					witnessVal = resLo
					witnessExpr = fmt.Sprintf("%s=%s, %s=%s", lText, lLo.String(), rText, rHi.String())
				}
			} else {
				return OverflowObligation{
					Kind:             kind,
					Type:             w.Name,
					Width:            w,
					ProvenNoOverflow: true,
					SideCondition:    sideCond,
				}, true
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

func checkIncDecOverflow(op string, target *gotreesitter.Node, widths map[string]IntWidth, dom *boundsDomain, lang *gotreesitter.Language, src []byte) (OverflowObligation, bool) {
	if target == nil {
		return OverflowObligation{}, false
	}
	w, ok := inferOperandWidth(target, widths, lang, src)
	if !ok {
		return OverflowObligation{}, false
	}
	loW, hiW := w.bigBounds()
	lLo, lHi, lOK := bigInterval(target, widths, dom, lang, src)
	if !lOK {
		lLo, lHi = new(big.Int).Set(loW), new(big.Int).Set(hiW)
	}
	one := big.NewInt(1)
	lText := bvNodeText(target, src)
	var kind, sideCond, ce string
	var resLo, resHi *big.Int
	if op == "++" {
		kind = "add"
		sideCond = fmt.Sprintf("no_overflow_add_%s(%s, 1)", w.Name, lText)
		resLo = new(big.Int).Add(lLo, one)
		resHi = new(big.Int).Add(lHi, one)
		if resHi.Cmp(hiW) > 0 {
			wrapped := bigTwosComplementWrap(resHi, w)
			ce = fmt.Sprintf("%s=%s (%s overflow wraps %s -> %s)", lText, lHi.String(), w.Name, resHi.String(), wrapped.String())
		}
	} else {
		kind = "sub"
		sideCond = fmt.Sprintf("no_overflow_sub_%s(%s, 1)", w.Name, lText)
		resLo = new(big.Int).Sub(lLo, one)
		resHi = new(big.Int).Sub(lHi, one)
		if resLo.Cmp(loW) < 0 {
			wrapped := bigTwosComplementWrap(resLo, w)
			ce = fmt.Sprintf("%s=%s (%s overflow wraps %s -> %s)", lText, lLo.String(), w.Name, resLo.String(), wrapped.String())
		}
	}
	safe := resLo.Cmp(loW) >= 0 && resHi.Cmp(hiW) <= 0
	return OverflowObligation{
		Kind:             kind,
		Type:             w.Name,
		Width:            w,
		ProvenNoOverflow: safe,
		Counterexample:   ce,
		SideCondition:    sideCond,
	}, true
}

func compoundAssignBaseOp(op string) (string, bool) {
	switch op {
	case "+=":
		return "+", true
	case "-=":
		return "-", true
	case "*=":
		return "*", true
	case "/=":
		return "/", true
	case "%=":
		return "%", true
	case "<<=":
		return "<<", true
	case ">>=":
		return ">>", true
	default:
		return "", false
	}
}

func checkExprOverflowWithWidths(node *gotreesitter.Node, widths map[string]IntWidth, dom *boundsDomain, lang *gotreesitter.Language, src []byte) []OverflowObligation {
	if node == nil || lang == nil {
		return nil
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
			if op == "+" || op == "-" || op == "*" || op == "/" || op == "%" || op == "<<" || op == ">>" {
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
		case "inc_statement", "dec_statement":
			if n.NamedChildCount() > 0 {
				op := "++"
				if typ == "dec_statement" {
					op = "--"
				}
				if ob, ok := checkIncDecOverflow(op, n.NamedChild(0), widths, dom, lang, src); ok {
					pt := n.StartPoint()
					ob.Expr = bvNodeText(n, src)
					ob.Line = int(pt.Row) + 1
					ob.Col = int(pt.Column) + 1
					out = append(out, ob)
				}
			}
		case "assignment_statement":
			op := bvNodeText(n.ChildByFieldName("operator", lang), src)
			if baseOp, ok := compoundAssignBaseOp(op); ok {
				left := irExtractFirstExpr(n.ChildByFieldName("left", lang), lang)
				right := irExtractFirstExpr(n.ChildByFieldName("right", lang), lang)
				if ob, ok2 := checkOpOverflow(baseOp, left, right, widths, dom, lang, src); ok2 {
					pt := n.StartPoint()
					ob.Expr = bvNodeText(n, src)
					ob.Line = int(pt.Row) + 1
					ob.Col = int(pt.Column) + 1
					out = append(out, ob)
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
	return checkExprOverflowWithWidths(node, widths, dom, lang, src)
}

func cloneWidthsMap(in map[string]IntWidth) map[string]IntWidth {
	out := make(map[string]IntWidth, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// CheckFnOverflow checks arithmetic inside a function's requires clauses, ensures clauses, and body
// against param widths, return width, typed locals, and path-sensitive requires/mutation bounds.
func CheckFnOverflow(sp *fnContractSpec, lang *gotreesitter.Language, src []byte) []OverflowObligation {
	if sp == nil || lang == nil {
		return nil
	}
	widths := make(map[string]IntWidth, len(sp.params)+2)
	for _, p := range sp.params {
		if w, ok := LookupIntWidth(p.typ); ok {
			widths[p.name] = w
		}
	}
	if sp.retType != "" {
		if w, ok := LookupIntWidth(sp.retType); ok {
			widths["result"] = w
			if sp.retName != "" {
				widths[sp.retName] = w
			}
		}
	}
	dom := newBoundsDomain()
	var out []OverflowObligation
	for _, req := range sp.requires {
		out = append(out, checkExprOverflowWithWidths(req, widths, dom, lang, src)...)
		dom.assumeExpr(req, lang, src, true)
	}
	for _, ens := range sp.ensures {
		out = append(out, checkExprOverflowWithWidths(ens, widths, dom, lang, src)...)
	}
	if sp.body != nil {
		var walkBody func(n *gotreesitter.Node, curDom *boundsDomain, curWidths map[string]IntWidth)
		walkBody = func(n *gotreesitter.Node, curDom *boundsDomain, curWidths map[string]IntWidth) {
			if n == nil {
				return
			}
			if n.Type(lang) != "block" && n.Type(lang) != "statement_list" {
				out = append(out, checkExprOverflowWithWidths(n, curWidths, curDom, lang, src)...)
				return
			}
			stmts := irFirstStmtList(n, lang)
			for _, st := range stmts {
				if st == nil {
					continue
				}
				switch st.Type(lang) {
				case "let_declaration":
					nn := st.ChildByFieldName("name", lang)
					tn := st.ChildByFieldName("type", lang)
					vn := st.ChildByFieldName("value", lang)
					if vn != nil {
						out = append(out, checkExprOverflowWithWidths(vn, curWidths, curDom, lang, src)...)
					}
					if nn != nil {
						name := bvNodeText(nn, src)
						var lo, hi int64
						var hasLo, hasHi bool
						if vn != nil {
							lo, hasLo, hi, hasHi = curDom.interval(vn, lang, src)
						}
						curDom.forgetVar(name)
						if tn != nil {
							if w, ok := LookupIntWidth(bvNodeText(tn, src)); ok {
								curWidths[name] = w
							}
						} else if vn != nil {
							if w, ok := inferOperandWidth(vn, curWidths, lang, src); ok {
								curWidths[name] = w
							}
						}
						if hasLo {
							curDom.addDiff(boundsZeroNode, name, -lo)
						}
						if hasHi {
							curDom.addDiff(name, boundsZeroNode, hi)
						}
					}
				case "short_var_declaration":
					left := st.ChildByFieldName("left", lang)
					right := st.ChildByFieldName("right", lang)
					if right != nil {
						out = append(out, checkExprOverflowWithWidths(right, curWidths, curDom, lang, src)...)
					}
					if left != nil {
						lhs := irExtractFirstExpr(left, lang)
						if lhs != nil && lhs.Type(lang) == "identifier" {
							name := bvNodeText(lhs, src)
							var lo, hi int64
							var hasLo, hasHi bool
							rhs := irExtractFirstExpr(right, lang)
							if rhs != nil {
								lo, hasLo, hi, hasHi = curDom.interval(rhs, lang, src)
							}
							curDom.forgetVar(name)
							if rhs != nil {
								if w, ok := inferOperandWidth(rhs, curWidths, lang, src); ok {
									curWidths[name] = w
								}
							}
							if hasLo {
								curDom.addDiff(boundsZeroNode, name, -lo)
							}
							if hasHi {
								curDom.addDiff(name, boundsZeroNode, hi)
							}
						}
					}
				case "assignment_statement":
					out = append(out, checkExprOverflowWithWidths(st, curWidths, curDom, lang, src)...)
					for name := range collectMutatedVars(st, lang, src) {
						curDom.forgetVar(name)
					}
				case "inc_statement", "dec_statement":
					out = append(out, checkExprOverflowWithWidths(st, curWidths, curDom, lang, src)...)
					for name := range collectMutatedVars(st, lang, src) {
						curDom.forgetVar(name)
					}
				case "if_statement":
					if init := st.ChildByFieldName("initializer", lang); init != nil {
						out = append(out, checkExprOverflowWithWidths(init, curWidths, curDom, lang, src)...)
						for name := range collectMutatedVars(init, lang, src) {
							curDom.forgetVar(name)
						}
					}
					cond := st.ChildByFieldName("condition", lang)
					if cond != nil {
						out = append(out, checkExprOverflowWithWidths(cond, curWidths, curDom, lang, src)...)
					}
					tDom := curDom.clone()
					if cond != nil {
						tDom.assumeExpr(cond, lang, src, true)
					}
					walkBody(st.ChildByFieldName("consequence", lang), tDom, cloneWidthsMap(curWidths))
					if alt := st.ChildByFieldName("alternative", lang); alt != nil {
						fDom := curDom.clone()
						if cond != nil {
							fDom.assumeExpr(cond, lang, src, false)
						}
						walkBody(alt, fDom, cloneWidthsMap(curWidths))
					}
					for name := range collectMutatedVars(st, lang, src) {
						curDom.forgetVar(name)
					}
				case "guard_statement":
					cond := st.ChildByFieldName("condition", lang)
					if cond != nil {
						out = append(out, checkExprOverflowWithWidths(cond, curWidths, curDom, lang, src)...)
					}
					elseDom := curDom.clone()
					if cond != nil {
						elseDom.assumeExpr(cond, lang, src, false)
					}
					walkBody(st.ChildByFieldName("body", lang), elseDom, cloneWidthsMap(curWidths))
					if cond != nil {
						curDom.assumeExpr(cond, lang, src, true)
					}
				case "for_statement", "for_in_statement", "for_in_index_statement":
					for name := range collectMutatedVars(st, lang, src) {
						curDom.forgetVar(name)
					}
					out = append(out, checkExprOverflowWithWidths(st, curWidths, curDom, lang, src)...)
				default:
					out = append(out, checkExprOverflowWithWidths(st, curWidths, curDom, lang, src)...)
				}
			}
		}
		walkBody(sp.body, dom.clone(), curWidthsCopy(widths))
	}
	return out
}

func curWidthsCopy(w map[string]IntWidth) map[string]IntWidth {
	return cloneWidthsMap(w)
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

func formatBVLiteral(v *big.Int, bits int, signed bool) string {
	if bits <= 0 {
		bits = 64
	}
	if signed {
		half := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
		lo := new(big.Int).Neg(half)
		hi := new(big.Int).Sub(half, big.NewInt(1))
		if v.Cmp(lo) < 0 || v.Cmp(hi) > 0 {
			return fmt.Sprintf("(_ overflow_literal_%s_for_i%d)", v.String(), bits)
		}
	} else {
		hi := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(bits)), big.NewInt(1))
		if v.Sign() < 0 || v.Cmp(hi) > 0 {
			return fmt.Sprintf("(_ overflow_literal_%s_for_u%d)", v.String(), bits)
		}
	}
	if v.Sign() < 0 {
		return fmt.Sprintf("(bvneg (_ bv%s %d))", new(big.Int).Abs(v).String(), bits)
	}
	return fmt.Sprintf("(_ bv%s %d)", v.String(), bits)
}

// ExprToSMTLIB2BV translates a CST expression into SMT-LIB2 bitvector syntax using operand widths.
func ExprToSMTLIB2BV(n *gotreesitter.Node, widths map[string]IntWidth, defaultBits int, lang *gotreesitter.Language, src []byte) string {
	return exprToSMTLIB2BVMode(n, widths, defaultBits, true, false, lang, src)
}

func exprToSMTLIB2BVMode(n *gotreesitter.Node, widths map[string]IntWidth, defaultBits int, defaultSigned bool, signKnown bool, lang *gotreesitter.Language, src []byte) string {
	if defaultBits <= 0 {
		defaultBits = 64
	}
	if n == nil || lang == nil {
		return "(unsupported_expr)"
	}
	n = unwrapParensNode(n, lang)
	if n == nil {
		return "(unsupported_expr)"
	}
	switch n.Type(lang) {
	case "true", "false", "identifier":
		return bvNodeText(n, src)
	case "int_literal":
		raw := strings.ReplaceAll(bvNodeText(n, src), "_", "")
		if v, ok := new(big.Int).SetString(raw, 0); ok {
			if signKnown {
				return formatBVLiteral(v, defaultBits, defaultSigned)
			}
			// When signedness isn't inferred, accept values representable in either signed or unsigned bits.
			maxU := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(defaultBits)), big.NewInt(1))
			minS := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), uint(defaultBits-1)))
			if v.Cmp(minS) < 0 || v.Cmp(maxU) > 0 {
				return fmt.Sprintf("(_ overflow_literal_%s_for_bv%d)", v.String(), defaultBits)
			}
			if v.Sign() < 0 {
				return fmt.Sprintf("(bvneg (_ bv%s %d))", new(big.Int).Abs(v).String(), defaultBits)
			}
			return fmt.Sprintf("(_ bv%s %d)", v.String(), defaultBits)
		}
		return "(unsupported_expr)"
	case "unary_expression":
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		operand := n.ChildByFieldName("operand", lang)
		bits := defaultBits
		signed := defaultSigned
		sk := signKnown
		if w, ok := inferOperandWidth(operand, widths, lang, src); ok {
			bits = w.Bits
			signed = w.Signed
			sk = true
		}
		if op == "!" {
			return "(not " + exprToSMTLIB2BVMode(operand, widths, bits, signed, sk, lang, src) + ")"
		}
		if op == "-" {
			if v, ok := parseBigIntLit(n, lang, src); ok && sk {
				return formatBVLiteral(v, bits, signed)
			}
			return "(bvneg " + exprToSMTLIB2BVMode(operand, widths, bits, signed, sk, lang, src) + ")"
		}
		return "(unsupported_expr)"
	case "binary_expression":
		op := bvNodeText(n.ChildByFieldName("operator", lang), src)
		left := n.ChildByFieldName("left", lang)
		right := n.ChildByFieldName("right", lang)
		if op == "&&" || op == "||" {
			l := exprToSMTLIB2BVMode(left, widths, defaultBits, defaultSigned, false, lang, src)
			r := exprToSMTLIB2BVMode(right, widths, defaultBits, defaultSigned, false, lang, src)
			if op == "&&" {
				return fmt.Sprintf("(and %s %s)", l, r)
			}
			return fmt.Sprintf("(or %s %s)", l, r)
		}
		signed := defaultSigned
		bits := defaultBits
		sk := signKnown
		if w, ok := inferOperandWidth(left, widths, lang, src); ok {
			signed = w.Signed
			bits = w.Bits
			sk = true
		} else if w, ok := inferOperandWidth(right, widths, lang, src); ok {
			signed = w.Signed
			bits = w.Bits
			sk = true
		}
		l := exprToSMTLIB2BVMode(left, widths, bits, signed, sk, lang, src)
		r := exprToSMTLIB2BVMode(right, widths, bits, signed, sk, lang, src)
		switch op {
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
		case "/":
			if signed {
				return fmt.Sprintf("(bvsdiv %s %s)", l, r)
			}
			return fmt.Sprintf("(bvudiv %s %s)", l, r)
		case "%":
			if signed {
				return fmt.Sprintf("(bvsrem %s %s)", l, r)
			}
			return fmt.Sprintf("(bvurem %s %s)", l, r)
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
		case "<<":
			return fmt.Sprintf("(bvshl %s %s)", l, r)
		case ">>":
			if signed {
				return fmt.Sprintf("(bvashr %s %s)", l, r)
			}
			return fmt.Sprintf("(bvlshr %s %s)", l, r)
		}
		return "(unsupported_expr)"
	}
	return "(unsupported_expr)"
}
