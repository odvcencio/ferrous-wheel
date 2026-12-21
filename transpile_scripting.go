package ferrouswheel

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

type fwParamMeta struct {
	name        string
	defaultNode *gotreesitter.Node
	variadic    bool
}

type fwFnSig struct {
	params   []fwParamMeta
	isFnDecl bool
}

var scriptAutoStdlibPackages = map[string]string{
	"bufio":    "bufio",
	"bytes":    "bytes",
	"context":  "context",
	"errors":   "errors",
	"exec":     "os/exec",
	"filepath": "path/filepath",
	"flag":     "flag",
	"fmt":      "fmt",
	"hostfs":   "m31labs.dev/ferrous-wheel/hostfs",
	"http":     "net/http",
	"io":       "io",
	"json":     "encoding/json",
	"maps":     "maps",
	"math":     "math",
	"ops":      "m31labs.dev/ferrous-wheel/ops",
	"os":       "os",
	"regexp":   "regexp",
	"slices":   "slices",
	"sort":     "sort",
	"strconv":  "strconv",
	"strings":  "strings",
	"sync":     "sync",
	"time":     "time",
	"url":      "net/url",
	"web":      "m31labs.dev/ferrous-wheel/web",
}

var inlineSelectorIdentRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\.[A-Z]`)

var printfSpecRe = regexp.MustCompile(`^[+\-# 0]*(\*|[0-9]+)?(\.(\*|[0-9]+))?[vTtbcdoqxXUeEfFgGsp]$`)

func (t *fwTranspiler) nextTempName(prefix string) string {
	name := fmt.Sprintf("_fw%s%d", prefix, t.tempCounter)
	t.tempCounter++
	return name
}

// rangeUpperOp returns "<=" for inclusive ranges (..=) and "<" for half-open ranges (..).
func rangeUpperOp(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if n == nil || lang == nil {
		return "<"
	}
	start := n.ChildByFieldName("start", lang)
	end := n.ChildByFieldName("end", lang)
	if start == nil || end == nil || start.EndByte() >= end.StartByte() || int(end.StartByte()) > len(src) {
		return "<"
	}
	between := stripLineComments(src[start.EndByte():end.StartByte()])
	if bytes.Contains(between, []byte("..=")) {
		return "<="
	}
	return "<"
}

func stripLineComments(b []byte) []byte {
	var out []byte
	for i := 0; i < len(b); i++ {
		if i+1 < len(b) && b[i] == '/' && b[i+1] == '/' {
			for i < len(b) && b[i] != '\n' {
				i++
			}
			continue
		}
		if i+1 < len(b) && b[i] == '/' && b[i+1] == '*' {
			i += 2
			for i+1 < len(b) && !(b[i] == '*' && b[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		out = append(out, b[i])
	}
	return out
}

func isErrorType(typ Type) bool {
	if typ == nil {
		return false
	}
	if p, ok := typ.(Primitive); ok && p == Primitive("error") {
		return true
	}
	if n, ok := typ.(*NamedType); ok && n.Name == "error" {
		return true
	}
	return false
}

func isBoolType(typ Type) bool {
	p, ok := typ.(Primitive)
	return ok && p == Primitive("bool")
}

func (t *fwTranspiler) zeroExprForType(typ Type) string {
	if typ == nil {
		return "nil"
	}
	if u, ok := typ.(*UntypedConstType); ok {
		typ = u.Default()
	}
	if typ == nil {
		return "nil"
	}
	if z, err := ZeroExpr(typ); err == nil {
		return z
	}
	return fmt.Sprintf("*new(%s)", typ.String())
}

func substituteSelfType(typeText, receiver string) string {
	if receiver == "" || !strings.Contains(typeText, "Self") {
		return typeText
	}
	var out strings.Builder
	for i := 0; i < len(typeText); {
		if strings.HasPrefix(typeText[i:], "Self") {
			prevOK := i == 0 || !isIdentByte(typeText[i-1])
			nextIdx := i + len("Self")
			nextOK := nextIdx >= len(typeText) || !isIdentByte(typeText[nextIdx])
			if prevOK && nextOK {
				out.WriteString(receiver)
				i = nextIdx
				continue
			}
		}
		out.WriteByte(typeText[i])
		i++
	}
	return out.String()
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isSimpleIdent(s string) bool {
	if s == "" {
		return false
	}
	if (s[0] < 'a' || s[0] > 'z') && (s[0] < 'A' || s[0] > 'Z') && s[0] != '_' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentByte(s[i]) {
			return false
		}
	}
	return true
}

// ScriptAutoStdlibPackages returns a copy of the identifier-to-import-path map
// that script mode auto-imports on reference.
func ScriptAutoStdlibPackages() map[string]string {
	out := make(map[string]string, len(scriptAutoStdlibPackages))
	for k, v := range scriptAutoStdlibPackages {
		out[k] = v
	}
	return out
}

// IsScriptMode reports whether root represents a package-less Ferrous Wheel script.
func IsScriptMode(root *gotreesitter.Node, lang *gotreesitter.Language) bool {
	return isScriptMode(root, lang)
}

// DetectScriptAutoImports returns the sorted Go import paths that script mode
// would auto-import for root.
func DetectScriptAutoImports(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []string {
	if !isScriptMode(root, lang) {
		return nil
	}
	return detectScriptStdlibImports(root, lang, src)
}

// detectScriptStdlibImports finds unimported common Go stdlib package qualifiers
// used in a package-less Ferrous Wheel script (e.g. fmt.Println, os.ReadFile).
func detectScriptStdlibImports(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []string {
	if root == nil || lang == nil {
		return nil
	}
	text := func(n *gotreesitter.Node) string {
		return string(src[n.StartByte():n.EndByte()])
	}

	declared := make(map[string]bool)
	imported := make(map[string]bool)
	referenced := make(map[string]string)

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		nt := n.Type(lang)
		switch nt {
		case "import_spec":
			nameNode := n.ChildByFieldName("name", lang)
			pathNode := n.ChildByFieldName("path", lang)
			if nameNode != nil {
				imported[text(nameNode)] = true
			} else if pathNode != nil {
				if p, err := strconv.Unquote(text(pathNode)); err == nil {
					parts := strings.Split(p, "/")
					imported[parts[len(parts)-1]] = true
				}
			}
		case "function_declaration", "fn_declaration":
			if name := n.ChildByFieldName("name", lang); name != nil {
				declared[text(name)] = true
			}
			if params := n.ChildByFieldName("parameters", lang); params != nil {
				collectParamDeclNames(params, lang, src, declared)
			}
		case "let_declaration":
			if name := n.ChildByFieldName("name", lang); name != nil {
				declared[text(name)] = true
			}
		case "let_multi_declaration":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				c := n.NamedChild(i)
				if c == nil {
					continue
				}
				switch c.Type(lang) {
				case "identifier":
					declared[text(c)] = true
				case "let_typed_binding":
					if name := c.ChildByFieldName("name", lang); name != nil {
						declared[text(name)] = true
					}
				}
			}
		case "let_struct_declaration":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				c := n.NamedChild(i)
				if c != nil && c.Type(lang) == "let_struct_field" {
					if alias := c.ChildByFieldName("alias", lang); alias != nil {
						declared[text(alias)] = true
					} else if f := c.ChildByFieldName("field", lang); f != nil {
						declared[text(f)] = true
					}
				}
			}
		case "let_slice_declaration":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				c := n.NamedChild(i)
				if c == nil {
					continue
				}
				if c.Type(lang) == "identifier" {
					declared[text(c)] = true
				} else if c.Type(lang) == "let_slice_rest" {
					if name := c.ChildByFieldName("name", lang); name != nil {
						declared[text(name)] = true
					}
				}
			}
		case "var_spec", "const_spec", "type_spec":
			for i := 0; i < int(n.ChildCount()); i++ {
				if n.FieldNameForChild(i, lang) == "name" {
					if c := n.Child(i); c != nil {
						declared[text(c)] = true
					}
				}
			}
		case "short_var_declaration":
			if left := n.ChildByFieldName("left", lang); left != nil {
				for i := 0; i < int(left.NamedChildCount()); i++ {
					if c := left.NamedChild(i); c != nil && c.Type(lang) == "identifier" {
						declared[text(c)] = true
					}
				}
			}
		case "for_in_statement", "for_in_index_statement":
			if v := n.ChildByFieldName("var", lang); v != nil {
				declared[text(v)] = true
			}
			if idx := n.ChildByFieldName("index", lang); idx != nil {
				declared[text(idx)] = true
			}
		case "selector_expression":
			if op := n.ChildByFieldName("operand", lang); op != nil && op.Type(lang) == "identifier" {
				ident := text(op)
				if pkgPath, ok := scriptAutoStdlibPackages[ident]; ok {
					referenced[ident] = pkgPath
				}
			}
		case "fstring", "shell_command":
			scanTemplateStdlibRefs(text(n), referenced)
		case "flags_block":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				c := n.NamedChild(i)
				if c != nil && c.Type(lang) == "flag_field" {
					if name := c.ChildByFieldName("name", lang); name != nil {
						declared[text(name)] = true
					}
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)

	var out []string
	for ident, pkgPath := range referenced {
		if imported[ident] || declared[ident] {
			continue
		}
		out = append(out, pkgPath)
	}
	sort.Strings(out)
	return out
}

// scanTemplateStdlibRefs scans { ... } interpolation holes inside f-strings and
// command templates for unimported package qualifiers (e.g. os.Args[1]).
func scanTemplateStdlibRefs(raw string, referenced map[string]string) {
	if len(raw) < 3 {
		return
	}
	inner := raw[2 : len(raw)-1]
	rawMode := raw[1] == '`'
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
				i++
				continue
			}
			hole := inner[i+1 : end]
			for _, m := range inlineSelectorIdentRe.FindAllStringSubmatch(hole, -1) {
				if len(m) >= 2 {
					if pkgPath, ok := scriptAutoStdlibPackages[m[1]]; ok {
						referenced[m[1]] = pkgPath
					}
				}
			}
			i = end + 1
			continue
		}
		i++
	}
}

func collectParamDeclNames(params *gotreesitter.Node, lang *gotreesitter.Language, src []byte, out map[string]bool) {
	text := func(n *gotreesitter.Node) string {
		return string(src[n.StartByte():n.EndByte()])
	}
	for i := 0; i < int(params.NamedChildCount()); i++ {
		p := params.NamedChild(i)
		if p == nil {
			continue
		}
		nt := p.Type(lang)
		if nt == "fn_parameter" && p.NamedChildCount() > 0 {
			p = p.NamedChild(0)
			nt = p.Type(lang)
		}
		switch nt {
		case "fn_typed_param", "variadic_parameter_declaration":
			if name := p.ChildByFieldName("name", lang); name != nil {
				out[text(name)] = true
			}
		case "fn_go_param":
			for j := 0; j < int(p.NamedChildCount()); j++ {
				if gc := p.NamedChild(j); gc != nil && gc.Type(lang) == "parameter_declaration" {
					for k := 0; k < int(gc.ChildCount()); k++ {
						if gc.FieldNameForChild(k, lang) == "name" {
							if nm := gc.Child(k); nm != nil {
								out[text(nm)] = true
							}
						}
					}
				}
			}
		case "parameter_declaration":
			for k := 0; k < int(p.ChildCount()); k++ {
				if p.FieldNameForChild(k, lang) == "name" {
					if nm := p.Child(k); nm != nil {
						out[text(nm)] = true
					}
				}
			}
		}
	}
}

func (t *fwTranspiler) preScanLocksAndStructs(root *gotreesitter.Node) {
	t.structMutexInfo = make(map[string]structLockMeta)
	t.lockedMethods = make(map[string]map[string]bool)
	t.lockedFuncs = make(map[string]bool)
	if root == nil {
		return
	}

	type mutexCand struct {
		fieldName string
		isRW      bool
	}
	structCands := make(map[string][]mutexCand)
	definedStructs := make(map[string]bool)

	checkMutexType := func(typeText string) (isMutex bool, isRW bool) {
		s := strings.TrimSpace(strings.TrimPrefix(typeText, "*"))
		switch s {
		case "sync.RWMutex":
			return true, true
		case "sync.Mutex":
			return true, false
		default:
			return false, false
		}
	}

	var scanStructs func(n *gotreesitter.Node)
	scanStructs = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch t.nodeType(n) {
		case "struct_declaration":
			nn := t.childByField(n, "name")
			if nn != nil {
				name := t.text(nn)
				definedStructs[name] = true
				for i := 0; i < int(n.NamedChildCount()); i++ {
					ch := n.NamedChild(i)
					if ch == nil || t.nodeType(ch) != "struct_field_decl" {
						continue
					}
					fn := t.childByField(ch, "name")
					ft := t.childByField(ch, "type")
					if fn != nil && ft != nil {
						if isMu, isRW := checkMutexType(t.text(ft)); isMu {
							structCands[name] = append(structCands[name], mutexCand{fieldName: t.text(fn), isRW: isRW})
						}
					}
				}
			}
			return
		case "type_declaration":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				spec := n.NamedChild(i)
				if spec == nil || t.nodeType(spec) != "type_spec" {
					continue
				}
				nn := t.childByField(spec, "name")
				tn := t.childByField(spec, "type")
				if nn == nil || tn == nil || t.nodeType(tn) != "struct_type" {
					continue
				}
				name := t.text(nn)
				definedStructs[name] = true
				for j := 0; j < int(tn.NamedChildCount()); j++ {
					fl := tn.NamedChild(j)
					if fl == nil || t.nodeType(fl) != "field_declaration_list" {
						continue
					}
					for k := 0; k < int(fl.NamedChildCount()); k++ {
						fd := fl.NamedChild(k)
						if fd == nil || t.nodeType(fd) != "field_declaration" {
							continue
						}
						ftNode := t.childByField(fd, "type")
						if ftNode == nil {
							continue
						}
						if isMu, isRW := checkMutexType(t.text(ftNode)); isMu {
							for m := 0; m < int(fd.NamedChildCount()); m++ {
								ch := fd.NamedChild(m)
								if ch != nil && t.nodeType(ch) == "field_identifier" {
									structCands[name] = append(structCands[name], mutexCand{fieldName: t.text(ch), isRW: isRW})
								}
							}
						}
					}
				}
			}
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			scanStructs(n.NamedChild(i))
		}
	}
	scanStructs(root)

	needsStructLock := make(map[string]bool)
	var scanLocks func(n *gotreesitter.Node)
	scanLocks = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch t.nodeType(n) {
		case "impl_block":
			tn := t.childByField(n, "type")
			if tn == nil {
				return
			}
			base := t.text(tn)
			if idx := strings.IndexByte(base, '['); idx >= 0 {
				base = base[:idx]
			}
			blockLocked := t.childByField(n, "locked") != nil
			for _, item := range implBodyItems(n, t.lang) {
				if t.nodeType(item) != "fn_declaration" {
					continue
				}
				if blockLocked || t.childByField(item, "locked") != nil {
					needsStructLock[base] = true
					if mn := t.childByField(item, "name"); mn != nil {
						if t.lockedMethods[base] == nil {
							t.lockedMethods[base] = make(map[string]bool)
						}
						t.lockedMethods[base][t.text(mn)] = true
					}
				}
			}
			return
		case "fn_declaration":
			if t.childByField(n, "locked") != nil {
				if nn := t.childByField(n, "name"); nn != nil {
					t.lockedFuncs[t.text(nn)] = true
				}
			}
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			scanLocks(n.NamedChild(i))
		}
	}
	scanLocks(root)

	for base := range needsStructLock {
		cands := structCands[base]
		switch {
		case len(cands) > 1:
			t.structMutexInfo[base] = structLockMeta{
				multipleErr: fmt.Sprintf("struct %s has multiple mutex fields; keep a single sync.Mutex or sync.RWMutex field for locked methods", base),
			}
		case len(cands) == 1:
			t.structMutexInfo[base] = structLockMeta{
				fieldName: cands[0].fieldName,
				isRW:      cands[0].isRW,
			}
		case definedStructs[base]:
			t.structMutexInfo[base] = structLockMeta{
				fieldName:  "_fwMu",
				isRW:       true,
				synthesize: true,
			}
		default:
			t.structMutexInfo[base] = structLockMeta{}
		}
	}
}

func (t *fwTranspiler) emitStructDecl(n *gotreesitter.Node) string {
	directive := t.emitLineDirective(n)
	nameNode := t.childByField(n, "name")
	if nameNode == nil {
		return t.text(n)
	}
	name := t.text(nameNode)
	typeParams := ""
	if tp := t.childByField(n, "type_parameters"); tp != nil {
		typeParams = t.text(tp)
	}
	var b strings.Builder
	b.WriteString(directive)
	fmt.Fprintf(&b, "type %s%s struct {\n", name, typeParams)
	for i := 0; i < int(n.NamedChildCount()); i++ {
		ch := n.NamedChild(i)
		if ch == nil || t.nodeType(ch) != "struct_field_decl" {
			continue
		}
		fn := t.childByField(ch, "name")
		ft := t.childByField(ch, "type")
		if fn == nil || ft == nil {
			continue
		}
		fmt.Fprintf(&b, "\t%s %s", t.text(fn), t.text(ft))
		if tag := t.childByField(ch, "tag"); tag != nil {
			fmt.Fprintf(&b, " %s", t.text(tag))
		}
		b.WriteByte('\n')
	}
	if meta := t.structMutexInfo[name]; meta.synthesize {
		t.needsSync = true
		b.WriteString("\t_fwMu sync.RWMutex\n")
	}
	b.WriteByte('}')
	b.WriteString(t.emitStructRefinementValidator(n, name, typeParams, t.structMutexInfo[name].synthesize))
	return b.String()
}

func (t *fwTranspiler) emitTypeDecl(n *gotreesitter.Node) string {
	out := t.emitDefault(n)
	for i := 0; i < int(n.NamedChildCount()); i++ {
		spec := n.NamedChild(i)
		if spec == nil || t.nodeType(spec) != "type_spec" {
			continue
		}
		nn := t.childByField(spec, "name")
		tn := t.childByField(spec, "type")
		if nn == nil || tn == nil || t.nodeType(tn) != "struct_type" {
			continue
		}
		meta := t.structMutexInfo[t.text(nn)]
		if !meta.synthesize {
			continue
		}
		t.needsSync = true
		// Insert `_fwMu sync.RWMutex` cleanly inside this struct_type block.
		specText := t.emitDefault(spec)
		if braceIdx := strings.IndexByte(specText, '{'); braceIdx >= 0 {
			updatedSpec := specText[:braceIdx+1] + "\n\t_fwMu sync.RWMutex\n" + strings.TrimPrefix(specText[braceIdx+1:], "\n")
			out = strings.Replace(out, specText, updatedSpec, 1)
		}
	}
	return out
}

func (t *fwTranspiler) checkLockedDeadlocks(fnNode *gotreesitter.Node, baseName, methodName string, isMethod bool) {
	body := t.childByField(fnNode, "body")
	if body == nil {
		return
	}
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		nt := t.nodeType(n)
		if n != body && (nt == "func_literal" || nt == "lambda_expression") {
			return
		}
		if nt == "call_expression" {
			fn := t.childByField(n, "function")
			if isMethod && fn != nil && t.nodeType(fn) == "selector_expression" {
				op := t.childByField(fn, "operand")
				fld := t.childByField(fn, "field")
				if op != nil && fld != nil && t.text(op) == "self" {
					targetMethod := t.text(fld)
					if t.lockedMethods[baseName][targetMethod] {
						pos := n.StartPoint()
						t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
							"line %d:%d: locked method %s.%s cannot call locked method %s.%s on self (Go mutexes are not reentrant and would deadlock)",
							pos.Row+1, pos.Column+1, baseName, methodName, baseName, targetMethod))
					}
				}
			} else if !isMethod && fn != nil && t.nodeType(fn) == "identifier" && t.text(fn) == methodName {
				pos := n.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
					"line %d:%d: locked fn %s cannot call itself recursively (Go mutexes are not reentrant and would deadlock)",
					pos.Row+1, pos.Column+1, methodName))
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(body)
}

func (t *fwTranspiler) collectFnSignatures(root *gotreesitter.Node) {
	if root == nil {
		return
	}
	if t.fnSignatures == nil {
		t.fnSignatures = make(map[string]fwFnSig)
	}
	var walk func(n *gotreesitter.Node, implType string)
	walk = func(n *gotreesitter.Node, implType string) {
		if n == nil {
			return
		}
		nt := t.nodeType(n)
		switch nt {
		case "impl_block":
			tn := t.childByField(n, "type")
			nextImpl := implType
			if tn != nil {
				nextImpl = t.text(tn)
			}
			for _, item := range implBodyItems(n, t.lang) {
				walk(item, nextImpl)
			}
			return
		case "fn_declaration", "function_declaration":
			nameNode := t.childByField(n, "name")
			if nameNode != nil {
				name := t.text(nameNode)
				metas, _ := t.extractFnParams(n)
				sig := fwFnSig{params: metas, isFnDecl: nt == "fn_declaration"}
				if implType != "" {
					t.fnSignatures[implType+"."+name] = sig
				} else {
					t.fnSignatures[name] = sig
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i), implType)
		}
	}
	walk(root, "")
}

func (t *fwTranspiler) extractFnParams(n *gotreesitter.Node) (metas []fwParamMeta, receiverMode string) {
	params := t.childByField(n, "parameters")
	if params == nil {
		return nil, ""
	}
	for i := 0; i < int(params.NamedChildCount()); i++ {
		child := params.NamedChild(i)
		if child == nil {
			continue
		}
		nt := t.nodeType(child)
		if nt == "fn_parameter" && child.NamedChildCount() > 0 {
			child = child.NamedChild(0)
			nt = t.nodeType(child)
		}
		if i == 0 {
			if rk, ok := t.selfReceiverMode(child, nt); ok {
				receiverMode = rk
				continue
			}
		}
		switch nt {
		case "fn_typed_param":
			nameNode := t.childByField(child, "name")
			if nameNode != nil {
				metas = append(metas, fwParamMeta{
					name:        t.text(nameNode),
					defaultNode: t.childByField(child, "default"),
					variadic:    t.childByField(child, "variadic") != nil,
				})
			}
		case "fn_go_param":
			defNode := t.childByField(child, "default")
			for j := 0; j < int(child.NamedChildCount()); j++ {
				gc := child.NamedChild(j)
				if gc != nil && t.nodeType(gc) == "parameter_declaration" {
					t.appendGoParamMetas(gc, defNode, &metas)
				}
			}
		case "parameter_declaration":
			t.appendGoParamMetas(child, nil, &metas)
		case "variadic_parameter_declaration":
			nameNode := t.childByField(child, "name")
			name := ""
			if nameNode != nil {
				name = t.text(nameNode)
			}
			metas = append(metas, fwParamMeta{name: name, variadic: true})
		}
	}
	return metas, receiverMode
}

func (t *fwTranspiler) appendGoParamMetas(paramDecl, defNode *gotreesitter.Node, metas *[]fwParamMeta) {
	hasName := false
	for j := 0; j < int(paramDecl.ChildCount()); j++ {
		if paramDecl.FieldNameForChild(j, t.lang) == "name" {
			if nm := paramDecl.Child(j); nm != nil {
				hasName = true
				*metas = append(*metas, fwParamMeta{
					name:        t.text(nm),
					defaultNode: defNode,
				})
			}
		}
	}
	if !hasName {
		*metas = append(*metas, fwParamMeta{defaultNode: defNode})
	}
}

func (t *fwTranspiler) selfReceiverMode(param *gotreesitter.Node, _ string) (string, bool) {
	param = unwrapFnParamNode(param, t.lang)
	if param == nil {
		return "", false
	}
	nt := t.nodeType(param)
	if nt == "fn_mut_self_param" {
		rn := t.childByField(param, "name")
		if rn != nil && t.text(rn) == "self" {
			return "mut", true
		}
		return "", false
	}
	if nt == "parameter_declaration" {
		for j := 0; j < int(param.ChildCount()); j++ {
			if param.FieldNameForChild(j, t.lang) == "name" {
				return "", false
			}
		}
		tn := t.childByField(param, "type")
		if tn != nil {
			txt := strings.TrimSpace(t.text(tn))
			switch txt {
			case "*self":
				return "mut", true
			case "self":
				return "value", true
			}
		}
	}
	return "", false
}

// emitSourceFile handles both standard package files and package-less script mode.
func (t *fwTranspiler) emitSourceFile(n *gotreesitter.Node) string {
	if !isScriptMode(n, t.lang) {
		return t.emitDefault(n)
	}

	var importParts []string
	var declParts []string
	var stmtNodes []*gotreesitter.Node
	var pendingComments []*gotreesitter.Node

	flushComments := func(dest *[]string) {
		for _, cn := range pendingComments {
			*dest = append(*dest, t.text(cn))
		}
		pendingComments = nil
	}

	cc := n.ChildCount()
	for i := 0; i < cc; i++ {
		child := n.Child(i)
		if child == nil || !child.IsNamed() {
			continue
		}
		nt := t.nodeType(child)
		switch nt {
		case "shebang":
			continue
		case "comment":
			pendingComments = append(pendingComments, child)
		case "import_declaration":
			flushComments(&importParts)
			importParts = append(importParts, t.emit(child))
		case "type_declaration", "const_declaration", "var_declaration",
			"struct_declaration", "enum_declaration", "derive_declaration", "impl_block",
			"function_declaration", "fn_declaration", "method_declaration",
			"packed_annotation", "log_config",
			"theorem_declaration", "schema_block", "component_declaration":
			flushComments(&declParts)
			declParts = append(declParts, t.emit(child))
		default:
			if len(pendingComments) > 0 {
				stmtNodes = append(stmtNodes, pendingComments...)
				pendingComments = nil
			}
			stmtNodes = append(stmtNodes, child)
		}
	}

	var out strings.Builder
	out.WriteString("package main\n\n")
	if len(importParts) > 0 {
		out.WriteString(strings.Join(importParts, "\n"))
		out.WriteString("\n\n")
	}
	if len(declParts) > 0 {
		out.WriteString(strings.Join(declParts, "\n\n"))
		out.WriteString("\n\n")
	}

	if len(stmtNodes) > 0 {
		usesErrorFlow := false
		for _, sn := range stmtNodes {
			if t.nodeType(sn) == "comment" {
				continue
			}
			if t.containsNodeType(sn, "postfix_try") ||
				t.containsNodeType(sn, "error_propagation") ||
				t.containsNodeType(sn, "defer_error") ||
				t.containsNodeType(sn, "error_or_expression") ||
				t.containsInterpolationErrorFlow(sn) ||
				t.containsTopLevelValueReturn(sn) {
				usesErrorFlow = true
				break
			}
		}

		emitBody := func(scriptReturn bool) string {
			return t.withTypeScope(nil, func() string {
				var body strings.Builder
				emitAll := func() {
					for _, sn := range stmtNodes {
						var code string
						if t.nodeType(sn) == "comment" {
							code = t.text(sn)
						} else {
							code = t.withStatementHoist(func() string {
								return t.emit(sn)
							})
						}
						if code == "" {
							continue
						}
						// Without a directive per statement, the Go compiler
						// and panic traces count lines from the last
						// declaration above the script body, which names a
						// line that has nothing to do with the statement.
						// The directive must start in column 1.
						if t.nodeType(sn) != "comment" {
							body.WriteString(t.emitLineDirective(sn))
						}
						for _, line := range strings.Split(code, "\n") {
							body.WriteByte('\t')
							body.WriteString(line)
							body.WriteByte('\n')
						}
					}
				}
				if scriptReturn {
					t.withTryTarget(tryTarget{kind: tryTargetFunction, returnTypes: []string{"error"}}, func() string {
						emitAll()
						return ""
					})
				} else {
					emitAll()
				}
				return body.String()
			})
		}

		if usesErrorFlow {
			bodyText := emitBody(true)
			t.needsFmt = true
			t.needsOS = true
			out.WriteString("func _fwScript() (" + scriptErrName + " error) {\n")
			out.WriteString(bodyText)
			out.WriteString("\treturn nil\n}\n\n")
			out.WriteString("func main() {\n\tif err := _fwScript(); err != nil {\n\t\tfmt.Fprintf(os.Stderr, \"%v\\n\", err)\n\t\tos.Exit(1)\n\t}\n}\n")
		} else {
			bodyText := emitBody(false)
			out.WriteString("func main() {\n")
			out.WriteString(bodyText)
			out.WriteString("}\n")
		}
	} else if len(pendingComments) > 0 {
		for _, cn := range pendingComments {
			out.WriteString(t.text(cn))
			out.WriteByte('\n')
		}
	}

	return out.String()
}

// emitFnDecl emits concise fn declarations:
//
//	fn add(a: int, b: int = 10) -> int => a + b
//	fn main { ... }
//	impl Counter { fn Inc(mut self, delta: int = 1) { ... } }
func (t *fwTranspiler) emitFnDecl(n *gotreesitter.Node) string {
	directive := t.emitLineDirective(n)
	nameNode := t.childByField(n, "name")
	if nameNode == nil {
		return t.text(n)
	}
	name := t.text(nameNode)
	typeParamsDecl, _ := t.typeParameterDeclAndArgs(t.childByField(n, "type_parameters"))
	_, receiverMode := t.extractFnParams(n)
	cacheNode := t.childByField(n, "cache")
	cacheInherited := false
	if cacheNode == nil && t.implReceiver != "" && t.implCacheNode != nil {
		cacheNode = t.implCacheNode
		cacheInherited = true
	}
	cacheCfg, cacheValid := t.parseFnCacheConfigNode(cacheNode)
	isCached := cacheCfg.enabled
	isLocked := t.childByField(n, "locked") != nil || (t.implLocked && t.implReceiver != "")

	var recvPrefix string
	var selfType Type
	baseName := ""
	if t.implReceiver != "" {
		baseName = t.implReceiver
		if idx := strings.IndexByte(baseName, '['); idx >= 0 {
			baseName = baseName[:idx]
		}
		if t.typeEnv != nil {
			if st, err := t.typeEnv.LookupStruct(baseName); err == nil {
				selfType = st
			} else if en, err := t.typeEnv.LookupEnum(baseName); err == nil {
				selfType = en
			} else {
				selfType = &NamedType{Name: t.implReceiver}
			}
		}
		// Locked or cached methods always use pointer receivers so mutexes aren't copied and *self is comparable.
		if receiverMode == "mut" || isLocked || isCached {
			recvPrefix = "(self *" + t.implReceiver + ") "
			if selfType != nil {
				selfType = &PointerType{Elem: selfType}
			}
		} else {
			recvPrefix = "(self " + t.implReceiver + ") "
		}
	}

	var lockPrefix string
	var muDeclPrefix string
	if isLocked {
		if t.implReceiver != "" {
			meta := t.structMutexInfo[baseName]
			if meta.multipleErr != "" {
				pos := n.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: %s", pos.Row+1, pos.Column+1, meta.multipleErr))
			} else if meta.fieldName == "" {
				pos := n.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
					"line %d:%d: locked method %s.%s requires %s to be declared in the same file or contain a sync.Mutex / sync.RWMutex field",
					pos.Row+1, pos.Column+1, baseName, name, baseName))
			} else {
				lockMethod, unlockMethod := "Lock", "Unlock"
				if meta.isRW && receiverMode != "mut" {
					lockMethod, unlockMethod = "RLock", "RUnlock"
				}
				lockPrefix = fmt.Sprintf("\tself.%s.%s()\n\tdefer self.%s.%s()\n", meta.fieldName, lockMethod, meta.fieldName, unlockMethod)
				t.checkLockedDeadlocks(n, baseName, name, true)
			}
		} else {
			t.needsSync = true
			muVar := "_fwMu_" + name
			muDeclPrefix = fmt.Sprintf("var %s sync.Mutex\n", muVar)
			lockPrefix = fmt.Sprintf("\t%s.Lock()\n\tdefer %s.Unlock()\n", muVar, muVar)
			t.checkLockedDeadlocks(n, "", name, false)
		}
	}

	// Build Go parameter list string
	goParams := t.emitFnParamList(t.childByField(n, "parameters"))
	if t.implReceiver != "" {
		goParams = substituteSelfType(goParams, t.implReceiver)
	}

	resultNode := t.childByField(n, "result")
	bodyNode := t.childByField(n, "body")
	if bodyNode == nil {
		return t.text(n)
	}

	resultText := ""
	if resultNode != nil {
		resultText = t.text(resultNode)
		if t.implReceiver != "" {
			resultText = substituteSelfType(resultText, t.implReceiver)
		}
	}

	// Special case: top-level `fn main() -> error { ... }` wraps in Go `func main()`
	isMainErrWrapper := t.implReceiver == "" && name == "main" && strings.TrimSpace(resultText) == "error"

	bodyCode := t.withTypeScope(func() {
		if selfType != nil {
			t.registerBinding("self", selfType)
		}
		t.registerFnParameterList(t.childByField(n, "parameters"), t.implReceiver)
		if resultNode != nil && t.nodeType(resultNode) == "parameter_list" {
			t.registerFnParameterList(resultNode, t.implReceiver)
		}
	}, func() string {
		// Infer return type for single-expression `=> expr` without explicit return type.
		inferredReturnType := Type(nil)
		shouldReturnExpr := false
		if t.nodeType(bodyNode) != "block" {
			if resultText != "" {
				shouldReturnExpr = true
			} else if t.typeEnv != nil && !t.isVoidCallExpr(bodyNode) {
				if rt, err := t.typeEnv.Resolve(bodyNode, t.lang, t.src); err == nil {
					rt = t.normalizeBindingType(rt)
					if rt != nil {
						if tup, ok := rt.(*TupleType); ok {
							if len(tup.Elems) > 0 {
								inferredReturnType = tup
								shouldReturnExpr = true
							}
						} else {
							inferredReturnType = rt
							shouldReturnExpr = true
						}
					}
				}
			}
			if resultText == "" && shouldReturnExpr && inferredReturnType != nil {
				if tup, ok := inferredReturnType.(*TupleType); ok {
					parts := make([]string, len(tup.Elems))
					res := make([]Type, len(tup.Elems))
					for i, el := range tup.Elems {
						nt := t.normalizeBindingType(el)
						parts[i] = nt.String()
						res[i] = nt
					}
					resultText = "(" + strings.Join(parts, ", ") + ")"
					if ft, err := t.typeEnv.LookupFunc(name); err == nil {
						t.typeEnv.RegisterFunc(name, &FuncType{Params: ft.Params, Results: res})
					}
				} else {
					resultText = inferredReturnType.String()
					fnKey := name
					if t.implReceiver != "" {
						fnKey = t.implReceiver + "." + name
					}
					if ft, err := t.typeEnv.LookupFunc(fnKey); err == nil {
						t.typeEnv.RegisterFunc(fnKey, &FuncType{Params: ft.Params, Results: []Type{inferredReturnType}})
					}
				}
			}
		}

		emitFnBody := func() string {
			if t.nodeType(bodyNode) == "block" {
				if resultText != "" && resultNode != nil && !blockEndsWithReturn(bodyNode, t.lang) {
					if t.nodeType(resultNode) != "parameter_list" {
						var expectedRet Type
						if t.typeEnv != nil {
							rtText := strings.TrimSpace(resultText)
							if t.implReceiver != "" {
								rtText = substituteSelfType(rtText, t.implReceiver)
							}
							if parsed := parseTypeString(rtText); parsed != nil {
								expectedRet = t.typeEnv.bindType(parsed)
							} else {
								expectedRet = t.resolvedTypeExpr(resultNode)
							}
						}
						prevExp := t.expectedType
						if out, ok := t.emitBlockWithTailReturn(bodyNode, expectedRet); ok {
							t.expectedType = prevExp
							return out
						}
						t.expectedType = prevExp
					} else {
						retTypes := t.extractFnReturnTypeTexts(resultNode, resultText, t.implReceiver)
						if len(retTypes) == 2 && retTypes[1] == "error" {
							var expectedRet0 Type
							if t.typeEnv != nil {
								if parsed := parseTypeString(retTypes[0]); parsed != nil {
									expectedRet0 = t.typeEnv.bindType(parsed)
								}
							}
							prevExp := t.expectedType
							if out, ok := t.emitBlockWithTailReturnSuffix(bodyNode, expectedRet0, ", nil"); ok {
								t.expectedType = prevExp
								return out
							}
							t.expectedType = prevExp
						}
					}
				}
				blockOut := t.emitBlock(bodyNode)
				if (isMainErrWrapper || strings.TrimSpace(resultText) == "error") && !blockEndsWithReturn(bodyNode, t.lang) {
					if idx := strings.LastIndexByte(blockOut, '}'); idx >= 0 {
						blockOut = blockOut[:idx] + "\treturn nil\n" + blockOut[idx:]
					}
				}
				return blockOut
			}
			// Expression body (`=> expr`): hoist any inner `?` or `or` into the generated block.
			prevExpected := t.expectedType
			if resultNode != nil && t.typeEnv != nil {
				t.expectedType = t.resolvedTypeExpr(resultNode)
			} else {
				t.expectedType = nil
			}
			t.hoistTryStack = append(t.hoistTryStack, nil)
			var exprOut string
			if t.nodeType(bodyNode) == "if_statement" {
				exprOut = t.emitIfExpression(bodyNode)
			} else {
				exprOut = t.emit(bodyNode)
			}
			t.expectedType = prevExpected
			top := len(t.hoistTryStack) - 1
			hoisted := t.hoistTryStack[top]
			t.hoistTryStack = t.hoistTryStack[:top]

			if len(hoisted) == 0 && !strings.Contains(exprOut, "\n") {
				if shouldReturnExpr {
					return fmt.Sprintf("{\n\treturn %s\n}", exprOut)
				}
				return fmt.Sprintf("{\n\t%s\n}", exprOut)
			}
			var b strings.Builder
			b.WriteString("{\n")
			for _, h := range hoisted {
				for _, hLine := range strings.Split(h, "\n") {
					b.WriteByte('\t')
					b.WriteString(hLine)
					b.WriteByte('\n')
				}
			}
			exprLines := strings.Split(exprOut, "\n")
			for i, ln := range exprLines {
				b.WriteByte('\t')
				if i == 0 && shouldReturnExpr {
					b.WriteString("return ")
				}
				b.WriteString(ln)
				b.WriteByte('\n')
			}
			b.WriteByte('}')
			return b.String()
		}

		if target, ok := t.callableTryTarget(n); ok {
			return t.withTryTarget(target, emitFnBody)
		}
		return emitFnBody()
	})

	bodyCode = t.wrapFnWithContract(n, resultNode, resultText, bodyCode)

	if lockPrefix != "" {
		if idx := strings.IndexByte(bodyCode, '{'); idx >= 0 {
			rest := strings.TrimPrefix(bodyCode[idx+1:], "\n")
			bodyCode = bodyCode[:idx+1] + "\n" + lockPrefix + rest
		}
	}

	if cacheInherited && isCached && strings.TrimSpace(resultText) == "" {
		// Void methods in a `cached impl` block cannot meaningfully cache results.
		isCached = false
		cacheCfg = fnCacheConfig{}
	}

	if isCached && cacheValid {
		if isMainErrWrapper {
			pos := n.StartPoint()
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: cached/memo cannot be used on main()", pos.Row+1, pos.Column+1))
		} else {
			cacheDecls, wrappedBody := t.wrapFnWithCache(n, cacheCfg, baseName, t.implReceiver, name, resultNode, resultText, bodyCode)
			muDeclPrefix += cacheDecls
			bodyCode = wrappedBody
		}
	}

	if isMainErrWrapper {
		t.needsFmt = true
		t.needsOS = true
		return fmt.Sprintf("%s%sfunc _fwUserMain() error %s\n\nfunc main() {\n\tif err := _fwUserMain(); err != nil {\n\t\tfmt.Fprintf(os.Stderr, \"%%v\\n\", err)\n\t\tos.Exit(1)\n\t}\n}", muDeclPrefix, directive, bodyCode)
	}

	var sig strings.Builder
	sig.WriteString(muDeclPrefix)
	sig.WriteString(directive)
	sig.WriteString("func ")
	sig.WriteString(recvPrefix)
	sig.WriteString(name)
	sig.WriteString(typeParamsDecl)
	sig.WriteByte('(')
	sig.WriteString(goParams)
	sig.WriteByte(')')
	if resultText != "" {
		sig.WriteByte(' ')
		sig.WriteString(resultText)
	}
	sig.WriteByte(' ')
	sig.WriteString(bodyCode)
	return sig.String()
}

func blockEndsWithReturn(block *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if block == nil {
		return false
	}
	list := block
	for i := 0; i < int(block.NamedChildCount()); i++ {
		if c := block.NamedChild(i); c != nil && c.Type(lang) == "statement_list" {
			list = c
			break
		}
	}
	for i := int(list.NamedChildCount()) - 1; i >= 0; i-- {
		c := list.NamedChild(i)
		if c == nil || c.Type(lang) == "comment" {
			continue
		}
		return c.Type(lang) == "return_statement"
	}
	return false
}

func (t *fwTranspiler) isVoidCallExpr(n *gotreesitter.Node) bool {
	if n == nil || t.typeEnv == nil {
		return false
	}
	if t.nodeType(n) == "call_expression" {
		if fn := t.childByField(n, "function"); fn != nil {
			if fnType, err := t.typeEnv.Resolve(fn, t.lang, t.src); err == nil {
				if ft, ok := fnType.(*FuncType); ok {
					return len(ft.Results) == 0
				}
			}
		}
	}
	return false
}

func (t *fwTranspiler) emitFnParamList(params *gotreesitter.Node) string {
	if params == nil {
		return ""
	}
	var parts []string
	for i := 0; i < int(params.NamedChildCount()); i++ {
		child := params.NamedChild(i)
		if child == nil {
			continue
		}
		nt := t.nodeType(child)
		if nt == "fn_parameter" && child.NamedChildCount() > 0 {
			child = child.NamedChild(0)
			nt = t.nodeType(child)
		}
		if i == 0 {
			if _, ok := t.selfReceiverMode(child, nt); ok {
				continue
			}
		}
		switch nt {
		case "fn_typed_param":
			nameNode := t.childByField(child, "name")
			typeNode := t.childByField(child, "type")
			if nameNode != nil && typeNode != nil {
				prefix := ""
				if t.childByField(child, "variadic") != nil {
					prefix = "..."
				}
				parts = append(parts, fmt.Sprintf("%s %s%s", t.text(nameNode), prefix, t.text(typeNode)))
			}
		case "fn_go_param":
			for j := 0; j < int(child.NamedChildCount()); j++ {
				gc := child.NamedChild(j)
				if gc != nil && t.nodeType(gc) == "parameter_declaration" {
					parts = append(parts, t.emit(gc))
				}
			}
		case "parameter_declaration", "variadic_parameter_declaration":
			parts = append(parts, t.emit(child))
		}
	}
	return strings.Join(parts, ", ")
}

func (t *fwTranspiler) registerFnParameterList(params *gotreesitter.Node, receiver string) {
	if t.typeEnv == nil || params == nil {
		return
	}
	for i := 0; i < int(params.NamedChildCount()); i++ {
		param := params.NamedChild(i)
		if param == nil {
			continue
		}
		nt := t.nodeType(param)
		if nt == "fn_parameter" && param.NamedChildCount() > 0 {
			param = param.NamedChild(0)
			nt = t.nodeType(param)
		}
		if i == 0 {
			if _, ok := t.selfReceiverMode(param, nt); ok {
				continue
			}
		}
		switch nt {
		case "fn_typed_param":
			nameNode := t.childByField(param, "name")
			typeNode := t.childByField(param, "type")
			if nameNode == nil || typeNode == nil {
				continue
			}
			pt := t.resolveTypeWithSelf(typeNode, receiver)
			if pt == nil {
				continue
			}
			if t.childByField(param, "variadic") != nil {
				t.registerBinding(t.text(nameNode), &SliceType{Elem: pt})
			} else {
				t.registerBinding(t.text(nameNode), pt)
			}
		case "fn_go_param":
			for j := 0; j < int(param.NamedChildCount()); j++ {
				gc := param.NamedChild(j)
				if gc != nil && t.nodeType(gc) == "parameter_declaration" {
					t.registerSingleGoParam(gc, receiver)
				}
			}
		case "parameter_declaration":
			t.registerSingleGoParam(param, receiver)
		case "variadic_parameter_declaration":
			nameNode := t.childByField(param, "name")
			elemType := t.resolveTypeWithSelf(t.childByField(param, "type"), receiver)
			if nameNode != nil && elemType != nil {
				t.registerBinding(t.text(nameNode), &SliceType{Elem: elemType})
			}
		}
	}
}

func (t *fwTranspiler) registerSingleGoParam(param *gotreesitter.Node, receiver string) {
	paramType := t.resolveTypeWithSelf(t.childByField(param, "type"), receiver)
	if paramType == nil {
		return
	}
	for j := 0; j < int(param.ChildCount()); j++ {
		if param.FieldNameForChild(j, t.lang) == "name" {
			if nm := param.Child(j); nm != nil {
				t.registerBinding(t.text(nm), paramType)
			}
		}
	}
}

func (t *fwTranspiler) resolveTypeWithSelf(typeNode *gotreesitter.Node, receiver string) Type {
	if typeNode == nil {
		return nil
	}
	if receiver != "" && t.text(typeNode) == "Self" {
		if typ := parseTypeString(receiver); typ != nil {
			if st, err := t.typeEnv.LookupStruct(receiver); err == nil {
				return st
			}
			if en, err := t.typeEnv.LookupEnum(receiver); err == nil {
				return en
			}
			return typ
		}
	}
	return t.resolvedTypeExpr(typeNode)
}

func (t *fwTranspiler) lookupCallSignature(fnNode *gotreesitter.Node) (fwFnSig, bool) {
	if fnNode == nil || len(t.fnSignatures) == 0 {
		return fwFnSig{}, false
	}
	switch t.nodeType(fnNode) {
	case "identifier":
		name := t.text(fnNode)
		if t.implReceiver != "" {
			base := t.implReceiver
			if idx := strings.IndexByte(base, '['); idx >= 0 {
				base = base[:idx]
			}
			if sig, ok := t.fnSignatures[base+"."+name]; ok {
				return sig, true
			}
		}
		sig, ok := t.fnSignatures[name]
		return sig, ok
	case "selector_expression", "safe_navigation":
		var objNode, fieldNode *gotreesitter.Node
		if t.nodeType(fnNode) == "safe_navigation" {
			objNode = t.childByField(fnNode, "object")
			fieldNode = t.childByField(fnNode, "field")
		} else {
			objNode = t.childByField(fnNode, "operand")
			fieldNode = t.childByField(fnNode, "field")
		}
		if objNode == nil || fieldNode == nil || t.typeEnv == nil {
			return fwFnSig{}, false
		}
		objType := t.resolvedType(objNode)
		if objType == nil {
			return fwFnSig{}, false
		}
		if ptr, ok := objType.(*PointerType); ok {
			objType = ptr.Elem
		}
		typeName := objType.String()
		if idx := strings.IndexByte(typeName, '['); idx >= 0 {
			typeName = typeName[:idx]
		}
		sig, ok := t.fnSignatures[typeName+"."+t.text(fieldNode)]
		return sig, ok
	}
	return fwFnSig{}, false
}

func (t *fwTranspiler) resolveCalleeParamTypes(fnNode *gotreesitter.Node) []Type {
	if t.typeEnv == nil || fnNode == nil {
		return nil
	}
	fnType, err := t.typeEnv.Resolve(fnNode, t.lang, t.src)
	if err != nil || fnType == nil {
		return nil
	}
	if ft, ok := fnType.(*FuncType); ok {
		return ft.Params
	}
	if namedFT := unwrapFuncType(fnType); namedFT != nil {
		return []Type{fnType}
	}
	return nil
}

func (t *fwTranspiler) emitWithExpectedType(n *gotreesitter.Node, expected Type) string {
	prev := t.expectedType
	t.expectedType = expected
	defer func() { t.expectedType = prev }()
	return t.emit(n)
}

func (t *fwTranspiler) emitArgsWithExpectedTypes(argsNode *gotreesitter.Node, paramTypes []Type) string {
	if len(paramTypes) == 0 {
		return t.emit(argsNode)
	}
	rawArgs := collectArgNodes(argsNode)
	hasLambda := false
	for _, a := range rawArgs {
		if a != nil && t.nodeType(a) == "lambda_expression" {
			hasLambda = true
			break
		}
	}
	if !hasLambda {
		return t.emit(argsNode)
	}
	parts := make([]string, 0, len(rawArgs))
	for i, arg := range rawArgs {
		var exp Type
		if i < len(paramTypes) {
			exp = paramTypes[i]
		}
		parts = append(parts, t.emitWithExpectedType(arg, exp))
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// resolveCallArgList resolves named arguments and default parameter values for calls and pipelines.
func (t *fwTranspiler) resolveCallArgList(fnNode *gotreesitter.Node, rawArgs []*gotreesitter.Node, prependedFirst string, sig *fwFnSig) (string, bool) {
	hasNamed := false
	for _, a := range rawArgs {
		if a != nil && t.nodeType(a) == "named_argument" {
			hasNamed = true
			break
		}
	}

	var resolvedSig fwFnSig
	hasSig := false
	if sig != nil {
		resolvedSig = *sig
		hasSig = true
	} else {
		resolvedSig, hasSig = t.lookupCallSignature(fnNode)
	}

	if !hasNamed && !hasSig {
		return "", false
	}

	if !hasSig {
		pos := fnNode.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
			"line %d:%d: named arguments require a declared function with parameter names in the same file",
			pos.Row+1, pos.Column+1))
		return "", false
	}

	// Only rewrite when named args appear or omitted trailing defaulted parameters exist.
	hasDefaults := false
	for _, p := range resolvedSig.params {
		if p.defaultNode != nil {
			hasDefaults = true
			break
		}
	}
	totalProvided := len(rawArgs)
	if prependedFirst != "" {
		totalProvided++
	}
	if !hasNamed && (!hasDefaults || totalProvided >= len(resolvedSig.params)) {
		return "", false
	}
	if hasVariadic := len(resolvedSig.params) > 0 && resolvedSig.params[len(resolvedSig.params)-1].variadic; hasVariadic && !hasNamed && totalProvided >= len(resolvedSig.params)-1 {
		return "", false
	}

	slots := make([]string, len(resolvedSig.params))
	filled := make([]bool, len(resolvedSig.params))
	posIdx := 0

	if prependedFirst != "" {
		if len(slots) == 0 {
			return "", false
		}
		slots[0] = prependedFirst
		filled[0] = true
		posIdx = 1
	}

	calleeParamTypes := t.resolveCalleeParamTypes(fnNode)
	expectedForSlot := func(idx int) Type {
		if idx >= 0 && idx < len(calleeParamTypes) {
			return calleeParamTypes[idx]
		}
		return nil
	}

	seenNamed := false
	var extraVariadic []string
	for _, arg := range rawArgs {
		if arg == nil {
			continue
		}
		if t.nodeType(arg) == "named_argument" {
			seenNamed = true
			nameNode := t.childByField(arg, "name")
			valNode := t.childByField(arg, "value")
			if nameNode == nil || valNode == nil {
				continue
			}
			argName := t.text(nameNode)
			paramIdx := -1
			for idx, pm := range resolvedSig.params {
				if pm.name == argName {
					paramIdx = idx
					break
				}
			}
			if paramIdx < 0 {
				pos := nameNode.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
					"line %d:%d: unknown named argument %q in call to %s",
					pos.Row+1, pos.Column+1, argName, t.text(fnNode)))
				return "", true
			}
			if filled[paramIdx] {
				pos := nameNode.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
					"line %d:%d: argument %q provided more than once in call to %s",
					pos.Row+1, pos.Column+1, argName, t.text(fnNode)))
				return "", true
			}
			slots[paramIdx] = t.emitWithExpectedType(valNode, expectedForSlot(paramIdx))
			filled[paramIdx] = true
			continue
		}

		if seenNamed {
			pos := arg.StartPoint()
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
				"line %d:%d: positional argument cannot appear after named argument",
				pos.Row+1, pos.Column+1))
			return "", true
		}

		if posIdx < len(resolvedSig.params) {
			if resolvedSig.params[posIdx].variadic {
				extraVariadic = append(extraVariadic, t.emit(arg))
				filled[posIdx] = true
				continue
			}
			slots[posIdx] = t.emitWithExpectedType(arg, expectedForSlot(posIdx))
			filled[posIdx] = true
			posIdx++
			continue
		}
		if len(resolvedSig.params) > 0 && resolvedSig.params[len(resolvedSig.params)-1].variadic {
			extraVariadic = append(extraVariadic, t.emit(arg))
			continue
		}
		pos := arg.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
			"line %d:%d: too many arguments in call to %s",
			pos.Row+1, pos.Column+1, t.text(fnNode)))
		return "", true
	}

	var outArgs []string
	for i, pm := range resolvedSig.params {
		if pm.variadic {
			if filled[i] && slots[i] != "" {
				outArgs = append(outArgs, slots[i])
			} else if len(extraVariadic) > 0 {
				outArgs = append(outArgs, extraVariadic...)
			}
			continue
		}
		if filled[i] {
			outArgs = append(outArgs, slots[i])
			continue
		}
		if pm.defaultNode != nil {
			outArgs = append(outArgs, t.emit(pm.defaultNode))
			continue
		}
		pos := fnNode.StartPoint()
		label := pm.name
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
			"line %d:%d: missing required argument %q in call to %s",
			pos.Row+1, pos.Column+1, label, t.text(fnNode)))
		return "", true
	}

	return "(" + strings.Join(outArgs, ", ") + ")", true
}

func (t *fwTranspiler) emitCall(n *gotreesitter.Node) string {
	fnNode := t.childByField(n, "function")
	typeArgsNode := t.childByField(n, "type_arguments")
	argsNode := t.childByField(n, "arguments")
	if fnNode == nil || argsNode == nil {
		return t.emitDefault(n)
	}

	rawArgs := collectArgNodes(argsNode)
	sig, hasSig := t.lookupCallSignature(fnNode)
	var sigPtr *fwFnSig
	if hasSig {
		sigPtr = &sig
	}

	argListText := ""
	prevExpected := t.expectedType
	t.expectedType = nil
	if rewritten, ok := t.resolveCallArgList(fnNode, rawArgs, "", sigPtr); ok {
		argListText = rewritten
	} else {
		argListText = t.emitArgsWithExpectedTypes(argsNode, t.resolveCalleeParamTypes(fnNode))
	}
	t.expectedType = prevExpected

	// Safe method invocation: obj?.Method(args...)
	if t.nodeType(fnNode) == "safe_navigation" {
		return t.emitSafeMethodCall(n, fnNode, typeArgsNode, argListText)
	}

	// Ergonomic overload: cmd.JSON(&dst) -> cmd.Decode(&dst) while keeping cmd.JSON() -> (map[string]any, error).
	if t.isCmdJSONDecodeCall(n) {
		operand := t.childByField(fnNode, "operand")
		return t.emit(operand) + ".Decode" + argListText
	}

	fnText := t.emit(fnNode)
	if typeArgsNode != nil {
		fnText += t.text(typeArgsNode)
	} else if t.nodeType(fnNode) == "identifier" && prevExpected != nil {
		switch t.text(fnNode) {
		case "None":
			if inner, ok := isOptionType(prevExpected); ok && inner != nil {
				fnText = fmt.Sprintf("None[%s]", inner.String())
			}
		case "Err":
			if inner, ok := isResultType(prevExpected); ok && inner != nil {
				fnText = fmt.Sprintf("Err[%s]", inner.String())
			}
		}
	}
	return fnText + argListText
}

// isCmdExpr reports whether n is a command literal, pipeline, fluent _fwCmd
// builder chain, or an expression typed as _fwCmd / *_fwCmd.
func (t *fwTranspiler) isCmdExpr(n *gotreesitter.Node) bool {
	if n == nil {
		return false
	}
	if t.isFWCmdExpr(n) {
		return true
	}
	for n != nil && t.nodeType(n) == "parenthesized_expression" && n.NamedChildCount() > 0 {
		n = n.NamedChild(0)
	}
	if n != nil && t.nodeType(n) == "call_expression" {
		fn := t.childByField(n, "function")
		if fn != nil && t.nodeType(fn) == "selector_expression" {
			field := t.childByField(fn, "field")
			op := t.childByField(fn, "operand")
			if field != nil && op != nil {
				switch t.text(field) {
				case "Cwd", "Dir", "Env", "Stdin", "StdinString", "Timeout", "Pipe":
					return t.isCmdExpr(op)
				}
			}
		}
	}
	return false
}

// isCmdJSONDecodeCall reports whether n is `cmd.JSON(dst)` (1-arg overload of
// `_fwCmd.JSON()`), which lowers to `cmd.Decode(dst)` returning `error`.
func (t *fwTranspiler) isCmdJSONDecodeCall(n *gotreesitter.Node) bool {
	if n == nil || t.nodeType(n) != "call_expression" {
		return false
	}
	fn := t.childByField(n, "function")
	args := t.childByField(n, "arguments")
	if fn == nil || args == nil || t.nodeType(fn) != "selector_expression" {
		return false
	}
	if len(collectArgNodes(args)) != 1 {
		return false
	}
	field := t.childByField(fn, "field")
	operand := t.childByField(fn, "operand")
	return field != nil && operand != nil && t.text(field) == "JSON" && t.isCmdExpr(operand)
}

// containsTopLevelValueReturn reports whether n contains a `return <expr>`
// statement in the current script body (stopping at nested function boundaries).
func (t *fwTranspiler) containsTopLevelValueReturn(n *gotreesitter.Node) bool {
	if n == nil {
		return false
	}
	switch t.nodeType(n) {
	case "fn_declaration", "function_declaration", "method_declaration", "func_literal", "lambda_expression":
		return false
	case "return_statement":
		return n.NamedChildCount() > 0
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if t.containsTopLevelValueReturn(n.NamedChild(i)) {
			return true
		}
	}
	return false
}

// emitBlockWithTailReturn emits a block as `{ stmts...; return lastExpr }` when its
// last non-comment element is a returnable value expression.
func (t *fwTranspiler) emitBlockWithTailReturn(body *gotreesitter.Node, expectedRet Type) (string, bool) {
	return t.emitBlockWithTailReturnSuffix(body, expectedRet, "")
}

func (t *fwTranspiler) emitBlockWithTailReturnSuffix(body *gotreesitter.Node, expectedRet Type, suffix string) (string, bool) {
	lastExpr := t.blockLastExpr(body)
	if lastExpr == nil || t.isVoidCallExpr(lastExpr) || t.isMultiReturnStmtCall(lastExpr) || t.isDivergingCall(lastExpr) {
		return "", false
	}
	switch t.nodeType(lastExpr) {
	case "postfix_try", "error_propagation", "error_or_expression":
		return "", false
	case "if_statement":
		if t.childByField(lastExpr, "alternative") == nil {
			return "", false
		}
	}
	var prefixBuf strings.Builder
	var stmtList *gotreesitter.Node
	for i := 0; i < int(body.NamedChildCount()); i++ {
		if c := body.NamedChild(i); c != nil && t.nodeType(c) == "statement_list" {
			stmtList = c
			break
		}
	}
	prevExpected := t.expectedType
	defer func() { t.expectedType = prevExpected }()

	t.expectedType = nil
	if stmtList != nil {
		lastIdx := int(stmtList.NamedChildCount()) - 1
		for lastIdx >= 0 && t.nodeType(stmtList.NamedChild(lastIdx)) == "comment" {
			lastIdx--
		}
		for i := 0; i < lastIdx; i++ {
			c := stmtList.NamedChild(i)
			stmtOut := t.withStatementHoist(func() string {
				return t.emit(c)
			})
			if strings.TrimSpace(stmtOut) != "" {
				prefixBuf.WriteString(indentLines(stmtOut, "\t") + "\n")
			}
		}
	}
	t.expectedType = expectedRet
	tailVal := t.emitExprValue(lastExpr)
	return "{\n" + prefixBuf.String() + fmt.Sprintf("\treturn %s%s\n}", tailVal, suffix), true
}

func collectArgNodes(argsNode *gotreesitter.Node) []*gotreesitter.Node {
	if argsNode == nil {
		return nil
	}
	out := make([]*gotreesitter.Node, 0, int(argsNode.NamedChildCount()))
	for i := 0; i < int(argsNode.NamedChildCount()); i++ {
		c := argsNode.NamedChild(i)
		if c != nil {
			out = append(out, c)
		}
	}
	return out
}

func (t *fwTranspiler) emitSafeMethodCall(callNode, safeNav, typeArgsNode *gotreesitter.Node, argListText string) string {
	obj := t.childByField(safeNav, "object")
	methodNode := t.childByField(safeNav, "field")
	if obj == nil || methodNode == nil {
		return t.emitDefault(callNode)
	}
	methodName := t.text(methodNode)
	typeArgs := ""
	if typeArgsNode != nil {
		typeArgs = t.text(typeArgsNode)
	}

	if t.typeEnv != nil {
		if objType, err := t.typeEnv.Resolve(obj, t.lang, t.src); err == nil {
			if t.inferCtx != nil {
				objType = t.inferCtx.Apply(objType)
			}
			if !isSafeNavNilableTypeInEnv(t.typeEnv, objType) {
				return fmt.Sprintf("%s.%s%s%s", t.emit(obj), methodName, typeArgs, argListText)
			}
			if methodType, merr := t.typeEnv.ResolveFieldAccess(objType, methodName); merr == nil {
				if ft, ok := methodType.(*FuncType); ok {
					oExpr := t.emit(obj)
					objVar := oExpr
					bind := ""
					if t.nodeType(obj) != "identifier" {
						objVar = t.nextTempName("SafeObj")
						bind = fmt.Sprintf("%s := %s; ", objVar, oExpr)
					}
					switch len(ft.Results) {
					case 0:
						return fmt.Sprintf("func() { %sif %s != nil { %s.%s%s%s } }()",
							bind, objVar, objVar, methodName, typeArgs, argListText)
					case 1:
						rt := t.normalizeBindingType(ft.Results[0])
						return fmt.Sprintf("func() %s { %sif %s == nil { return %s }; return %s.%s%s%s }()",
							rt.String(), bind, objVar, t.zeroExprForType(rt), objVar, methodName, typeArgs, argListText)
					default:
						retTypes := make([]string, len(ft.Results))
						zeroVals := make([]string, len(ft.Results))
						for i, r := range ft.Results {
							nr := t.normalizeBindingType(r)
							retTypes[i] = nr.String()
							zeroVals[i] = t.zeroExprForType(nr)
						}
						return fmt.Sprintf("func() (%s) { %sif %s == nil { return %s }; return %s.%s%s%s }()",
							strings.Join(retTypes, ", "), bind, objVar, strings.Join(zeroVals, ", "), objVar, methodName, typeArgs, argListText)
					}
				}
			}
		}
	}

	// Fallback if receiver or method signature could not be resolved statically.
	oExpr := t.emit(obj)
	return fmt.Sprintf("func() interface{} { _o := %s; if _o == nil { return nil }; return _o.%s%s%s }()",
		oExpr, methodName, typeArgs, argListText)
}

func (t *fwTranspiler) emitLetStruct(n *gotreesitter.Node) string {
	value := t.childByField(n, "value")
	if value == nil {
		return t.text(n)
	}
	isMut := t.childByField(n, "mutable") != nil

	type fieldBinding struct {
		fieldName string
		bindName  string
	}
	var bindings []fieldBinding
	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if c == nil || t.nodeType(c) != "let_struct_field" {
			continue
		}
		fn := t.childByField(c, "field")
		if fn == nil {
			continue
		}
		fieldName := t.text(fn)
		bindName := fieldName
		if al := t.childByField(c, "alias"); al != nil {
			bindName = t.text(al)
		}
		bindings = append(bindings, fieldBinding{fieldName: fieldName, bindName: bindName})
	}
	if len(bindings) == 0 {
		return t.text(n)
	}

	var b strings.Builder
	srcExpr := ""
	var valType Type

	if t.nodeType(value) == "error_propagation" || t.nodeType(value) == "postfix_try" {
		inner := t.childByField(value, "expr")
		if inner == nil {
			return t.text(n)
		}
		tmp := t.nextTempName("Struct")
		b.WriteString(t.emitTryAssignment([]string{tmp}, ":=", value))
		b.WriteByte('\n')
		srcExpr = tmp
		valType = t.resolvedType(value)
	} else if t.nodeType(value) == "identifier" {
		srcExpr = t.emit(value)
		valType = t.resolvedType(value)
	} else {
		tmp := t.nextTempName("Struct")
		fmt.Fprintf(&b, "%s := %s\n", tmp, t.emit(value))
		srcExpr = tmp
		valType = t.resolvedType(value)
	}

	var lhs []string
	var rhs []string
	for _, fb := range bindings {
		if fb.bindName == "_" {
			continue
		}
		lhs = append(lhs, fb.bindName)
		rhs = append(rhs, srcExpr+"."+fb.fieldName)
		var ft Type
		if t.typeEnv != nil && valType != nil {
			ft, _ = t.typeEnv.ResolveFieldAccess(valType, fb.fieldName)
		}
		t.registerLetBinding(fb.bindName, ft, isMut)
	}

	if len(lhs) == 0 {
		fmt.Fprintf(&b, "_ = %s", srcExpr)
	} else {
		fmt.Fprintf(&b, "%s := %s", strings.Join(lhs, ", "), strings.Join(rhs, ", "))
	}
	return b.String()
}

func (t *fwTranspiler) emitLetSlice(n *gotreesitter.Node) string {
	value := t.childByField(n, "value")
	if value == nil {
		return t.text(n)
	}
	isMut := t.childByField(n, "mutable") != nil

	var positional []string
	restName := ""
	restIdx := -1
	elemIdx := 0
	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if c == nil || c == value {
			continue
		}
		nt := t.nodeType(c)
		if nt == "let_slice_rest" {
			if restIdx >= 0 {
				pos := c.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
					"line %d:%d: multiple rest patterns are not supported in slice destructuring",
					pos.Row+1, pos.Column+1))
				return t.text(n)
			}
			restIdx = elemIdx
			if nm := t.childByField(c, "name"); nm != nil {
				restName = t.text(nm)
			}
			elemIdx++
		} else if nt == "identifier" {
			if restIdx >= 0 {
				pos := c.StartPoint()
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf(
					"line %d:%d: rest pattern '...%s' must be the last element in slice destructuring",
					pos.Row+1, pos.Column+1, restName))
				return t.text(n)
			}
			positional = append(positional, t.text(c))
			elemIdx++
		}
	}

	var b strings.Builder
	sliceVar := t.nextTempName("Slice")
	var valType Type

	if t.nodeType(value) == "error_propagation" || t.nodeType(value) == "postfix_try" {
		b.WriteString(t.emitTryAssignment([]string{sliceVar}, ":=", value))
		b.WriteByte('\n')
		valType = t.resolvedType(value)
	} else {
		fmt.Fprintf(&b, "%s := %s\n", sliceVar, t.emit(value))
		valType = t.resolvedType(value)
	}

	var elemType Type
	switch vt := valType.(type) {
	case *SliceType:
		elemType = vt.Elem
	case Primitive:
		if vt == Primitive("string") {
			elemType = Primitive("byte")
		}
	}

	if len(positional) > 0 {
		t.needsFmt = true
		fmt.Fprintf(&b, "if len(%s) < %d {\n\tpanic(fmt.Sprintf(\"cannot destructure slice of length %%d into %d elements\", len(%s)))\n}\n",
			sliceVar, len(positional), len(positional), sliceVar)
	}

	var lhs []string
	var rhs []string
	for idx, nm := range positional {
		if nm == "_" {
			continue
		}
		lhs = append(lhs, nm)
		rhs = append(rhs, fmt.Sprintf("%s[%d]", sliceVar, idx))
		t.registerLetBinding(nm, elemType, isMut)
	}
	if restName != "" && restName != "_" {
		lhs = append(lhs, restName)
		rhs = append(rhs, fmt.Sprintf("%s[%d:]", sliceVar, len(positional)))
		var restType Type
		if elemType != nil {
			restType = &SliceType{Elem: elemType}
		} else {
			restType = valType
		}
		t.registerLetBinding(restName, restType, isMut)
	}

	if len(lhs) == 0 {
		fmt.Fprintf(&b, "_ = %s", sliceVar)
	} else {
		fmt.Fprintf(&b, "%s := %s", strings.Join(lhs, ", "), strings.Join(rhs, ", "))
	}
	return b.String()
}

func (t *fwTranspiler) emitListLiteral(n *gotreesitter.Node) string {
	var elems []*gotreesitter.Node
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if c := n.NamedChild(i); c != nil {
			elems = append(elems, c)
		}
	}

	var elemType Type
	var expectedElem Type
	if expSlice, ok := t.expectedType.(*SliceType); ok {
		expectedElem = t.normalizeBindingType(expSlice.Elem)
	}

	if len(elems) == 0 {
		if expectedElem != nil {
			return fmt.Sprintf("[]%s{}", expectedElem.String())
		}
		return "[]any{}"
	}

	prevExpected := t.expectedType
	if expectedElem != nil {
		elemType = expectedElem
	} else if t.typeEnv != nil {
		var unified Type
		allOK := true
		for _, el := range elems {
			et, err := t.typeEnv.Resolve(el, t.lang, t.src)
			if err != nil {
				allOK = false
				break
			}
			if unified == nil {
				unified = et
				continue
			}
			u, uerr := UnifyWithContext(t.inferCtx, unified, et)
			if uerr != nil {
				allOK = false
				break
			}
			unified = u
		}
		if allOK && unified != nil {
			elemType = t.normalizeBindingType(unified)
		}
	}

	elemStrs := make([]string, len(elems))
	t.expectedType = elemType
	for i, el := range elems {
		elemStrs[i] = t.emit(el)
	}
	t.expectedType = prevExpected

	elemTypeStr := "any"
	if elemType != nil {
		elemTypeStr = elemType.String()
	}
	return fmt.Sprintf("[]%s{%s}", elemTypeStr, strings.Join(elemStrs, ", "))
}

func (t *fwTranspiler) emitMapLiteral(n *gotreesitter.Node) string {
	var entries []*gotreesitter.Node
	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if c != nil && t.nodeType(c) == "map_literal_entry" {
			entries = append(entries, c)
		}
	}

	var keyType, valType Type
	if expMap, ok := t.expectedType.(*MapType); ok {
		keyType = t.normalizeBindingType(expMap.Key)
		valType = t.normalizeBindingType(expMap.Value)
	}

	if len(entries) == 0 {
		ktStr, vtStr := "any", "any"
		if keyType != nil {
			ktStr = keyType.String()
		}
		if valType != nil {
			vtStr = valType.String()
		}
		return fmt.Sprintf("map[%s]%s{}", ktStr, vtStr)
	}

	if (keyType == nil || valType == nil) && t.typeEnv != nil {
		var uKey, uVal Type
		okKey, okVal := true, true
		for _, entry := range entries {
			kn := t.childByField(entry, "key")
			vn := t.childByField(entry, "value")
			if okKey && kn != nil {
				if kt, err := t.typeEnv.Resolve(kn, t.lang, t.src); err == nil {
					if uKey == nil {
						uKey = kt
					} else if u, uerr := UnifyWithContext(t.inferCtx, uKey, kt); uerr == nil {
						uKey = u
					} else {
						okKey = false
					}
				} else {
					okKey = false
				}
			}
			if okVal && vn != nil {
				if vt, err := t.typeEnv.Resolve(vn, t.lang, t.src); err == nil {
					if uVal == nil {
						uVal = vt
					} else if u, uerr := UnifyWithContext(t.inferCtx, uVal, vt); uerr == nil {
						uVal = u
					} else {
						okVal = false
					}
				} else {
					okVal = false
				}
			}
		}
		if keyType == nil && okKey && uKey != nil {
			keyType = t.normalizeBindingType(uKey)
		}
		if valType == nil && okVal && uVal != nil {
			valType = t.normalizeBindingType(uVal)
		}
	}

	ktStr, vtStr := "any", "any"
	if keyType != nil {
		ktStr = keyType.String()
	}
	if valType != nil {
		vtStr = valType.String()
	}

	prevExpected := t.expectedType
	pairStrs := make([]string, 0, len(entries))
	for _, entry := range entries {
		kn := t.childByField(entry, "key")
		vn := t.childByField(entry, "value")
		if kn == nil || vn == nil {
			continue
		}
		t.expectedType = keyType
		kExpr := t.emit(kn)
		t.expectedType = valType
		vExpr := t.emit(vn)
		pairStrs = append(pairStrs, kExpr+": "+vExpr)
	}
	t.expectedType = prevExpected

	return fmt.Sprintf("map[%s]%s{%s}", ktStr, vtStr, strings.Join(pairStrs, ", "))
}

func (t *fwTranspiler) emitInExpression(n *gotreesitter.Node) string {
	elem := t.childByField(n, "elem")
	container := t.childByField(n, "container")
	if elem == nil || container == nil {
		return t.text(n)
	}
	negated := inExprIsNegated(n, t.lang, t.src)
	wrap := func(res string) string {
		if negated {
			return "!(" + res + ")"
		}
		return res
	}

	if t.nodeType(container) == "range_expression" {
		start := t.childByField(container, "start")
		end := t.childByField(container, "end")
		if start != nil && end != nil {
			op := rangeUpperOp(container, t.lang, t.src)
			elemText := t.emit(elem)
			startText := t.emit(start)
			endText := t.emit(end)
			if t.nodeType(elem) == "identifier" || strings.HasSuffix(t.nodeType(elem), "_literal") {
				return wrap(fmt.Sprintf("(%s >= %s && %s %s %s)", elemText, startText, elemText, op, endText))
			}
			return wrap(fmt.Sprintf("func() bool { _inV := %s; return _inV >= %s && _inV %s %s }()",
				elemText, startText, op, endText))
		}
	}

	elemExpr := t.emit(elem)
	contExpr := t.emit(container)

	if t.typeEnv != nil {
		contType := t.resolvedType(container)
		if t.inferCtx != nil && contType != nil {
			contType = t.inferCtx.Apply(contType)
		}
		switch ct := contType.(type) {
		case *MapType:
			return wrap(fmt.Sprintf("func() bool { _, _ok := %s[%s]; return _ok }()", contExpr, elemExpr))
		case *SliceType:
			t.needsSlices = true
			return wrap(fmt.Sprintf("slices.Contains(%s, %s)", contExpr, elemExpr))
		case Primitive:
			if ct == Primitive("string") {
				t.needsStrings = true
				elemType := t.resolvedType(elem)
				if elemType == Primitive("rune") || t.nodeType(elem) == "rune_literal" {
					return wrap(fmt.Sprintf("strings.ContainsRune(%s, %s)", contExpr, elemExpr))
				}
				return wrap(fmt.Sprintf("strings.Contains(%s, %s)", contExpr, elemExpr))
			}
		}
	}

	t.needsContainsHelper = true
	t.needsReflect = true
	t.needsStrings = true
	return wrap(fmt.Sprintf("_fwContains(%s, %s)", contExpr, elemExpr))
}

func (t *fwTranspiler) withStatementHoist(emitStmt func() string) string {
	t.hoistTryStack = append(t.hoistTryStack, nil)
	out := emitStmt()
	top := len(t.hoistTryStack) - 1
	hoisted := t.hoistTryStack[top]
	t.hoistTryStack = t.hoistTryStack[:top]
	if len(hoisted) == 0 {
		return out
	}
	return strings.Join(hoisted, "\n") + "\n" + out
}

func (t *fwTranspiler) appendHoist(stmt string) bool {
	if len(t.hoistTryStack) == 0 {
		return false
	}
	top := len(t.hoistTryStack) - 1
	t.hoistTryStack[top] = append(t.hoistTryStack[top], stmt)
	return true
}

func (t *fwTranspiler) emitStatementList(n *gotreesitter.Node) string {
	cc := int(n.ChildCount())
	if cc == 0 {
		return t.text(n)
	}
	var b strings.Builder
	prev := n.StartByte()
	for i := 0; i < cc; i++ {
		c := n.Child(i)
		if c == nil {
			continue
		}
		if c.StartByte() > prev {
			b.Write(t.src[prev:c.StartByte()])
		}
		if c.IsNamed() && t.nodeType(c) != "comment" {
			b.WriteString(t.withStatementHoist(func() string {
				return t.emit(c)
			}))
		} else {
			b.WriteString(t.emit(c))
		}
		prev = c.EndByte()
	}
	if n.EndByte() > prev {
		b.Write(t.src[prev:n.EndByte()])
	}
	return b.String()
}

// tryHoistPostfix emits a postfix_try (`expr?`) used in expression position inside
// an enclosing statement, hoisting the nil-check before the enclosing statement.
func (t *fwTranspiler) tryHoistPostfix(n *gotreesitter.Node) string {
	expr := t.childByField(n, "expr")
	if expr == nil {
		return t.text(n)
	}

	callText := t.emit(expr)
	typ := t.resolvedType(expr)
	if _, isRes := isResultType(typ); isRes {
		resVar := t.nextTempName("TryRes")
		valName := t.nextTempName("TryVal")
		stmt := fmt.Sprintf("%s := %s\nif %s.IsErr() {\n\t%s\n}\n%s := %s.Unwrap()",
			resVar, callText, resVar, t.tryReturnStatement(resVar+".UnwrapErr()"), valName, resVar)
		if t.appendHoist(stmt) {
			return valName
		}
		return callText
	}
	if t.isFWCmdExpr(expr) {
		callText += ".Text()"
	}
	errName := t.nextTryErrName()

	if tup, ok := typ.(*TupleType); ok && len(tup.Elems) > 2 {
		valNames := make([]string, len(tup.Elems)-1)
		for i := range valNames {
			valNames[i] = t.nextTempName("TryVal")
		}
		stmt := fmt.Sprintf("%s, %s := %s\nif %s != nil {\n\t%s\n}",
			strings.Join(valNames, ", "), errName, callText, errName, t.tryReturnStatement(errName))
		if t.appendHoist(stmt) {
			return strings.Join(valNames, ", ")
		}
	}

	valName := t.nextTempName("TryVal")
	stmt := fmt.Sprintf("%s, %s := %s\nif %s != nil {\n\t%s\n}",
		valName, errName, callText, errName, t.tryReturnStatement(errName))
	if t.appendHoist(stmt) {
		return valName
	}
	return callText
}

// emitErrorOr lowers `expr or fallback` / `expr or err => handler`.
// Supports `(T, error)` calls, single-`error` calls in statement position,
// map lookups `m[k] or default`, and `(T, bool)` calls.
func (t *fwTranspiler) emitErrorOr(n *gotreesitter.Node) string {
	expr := t.childByField(n, "expr")
	fallback := t.childByField(n, "fallback")
	if expr == nil || fallback == nil {
		return t.text(n)
	}

	isStmtPos := isStatementContextNode(n.Parent(), t.lang)

	// Detect error handler variable name (explicit `err => ...` or implicit `err` read)
	handlerVar := ""
	fallbackBody := fallback
	switch t.nodeType(fallback) {
	case "error_or_handler":
		if ev := t.childByField(fallback, "err"); ev != nil {
			handlerVar = t.text(ev)
		}
		if bd := t.childByField(fallback, "body"); bd != nil {
			fallbackBody = bd
		}
	default:
		if t.nodeContainsIdent(fallback, "err") {
			handlerVar = "err"
		}
	}

	exprType := t.resolvedType(expr)
	isSingleError := isErrorType(exprType)
	isMapLookup := false
	isCommaBool := false
	if t.nodeType(expr) == "index_expression" && t.typeEnv != nil {
		if obj := t.childByField(expr, "operand"); obj != nil {
			if _, ok := t.resolvedType(obj).(*MapType); ok {
				isMapLookup = true
			}
		}
	}
	if tup, ok := exprType.(*TupleType); ok && len(tup.Elems) == 2 && isBoolType(tup.Elems[1]) {
		isCommaBool = true
	}

	valExpr := t.emit(expr)
	if t.isFWCmdExpr(expr) {
		if isStmtPos {
			valExpr += ".Run()"
			isSingleError = true
		} else {
			valExpr += ".Text()"
		}
	}
	valVar := t.nextTempName("OrVal")
	errVar := t.nextTempName("OrErr")

	emitFallback := func(assignVal bool, checkVar string) string {
		return t.withTypeScope(func() {
			if handlerVar != "" && handlerVar != "_" {
				if isMapLookup || isCommaBool {
					t.registerBinding(handlerVar, Primitive("bool"))
				} else {
					t.registerBinding(handlerVar, Primitive("error"))
				}
			}
		}, func() string {
			var lines []string
			if handlerVar != "" && handlerVar != "_" {
				lines = append(lines, fmt.Sprintf("%s := %s", handlerVar, checkVar))
				lines = append(lines, fmt.Sprintf("_ = %s", handlerVar))
			}

			switch t.nodeType(fallbackBody) {
			case "return_statement", "break_statement", "continue_statement":
				lines = append(lines, t.emit(fallbackBody))
			case "block":
				lastExpr := t.blockLastExpr(fallbackBody)
				if assignVal && lastExpr != nil && !t.isVoidCallExpr(lastExpr) && !t.isDivergingCall(lastExpr) {
					prefix := t.emitBlockWithoutLast(fallbackBody)
					if prefix != "" {
						lines = append(lines, strings.TrimSpace(prefix))
					}
					lines = append(lines, fmt.Sprintf("%s = %s", valVar, t.emitExprValue(lastExpr)))
				} else {
					lines = append(lines, stripOuterBraces(t.emitBlock(fallbackBody)))
				}
			default:
				if t.nodeType(fallbackBody) == "if_statement" {
					if assignVal {
						lines = append(lines, fmt.Sprintf("%s = %s", valVar, t.emitIfExpression(fallbackBody)))
					} else {
						lines = append(lines, t.emit(fallbackBody))
					}
				} else if assignVal && !t.isDivergingCall(fallbackBody) && !t.isVoidCallExpr(fallbackBody) {
					lines = append(lines, fmt.Sprintf("%s = %s", valVar, t.emit(fallbackBody)))
				} else {
					lines = append(lines, t.emit(fallbackBody))
				}
			}
			var b strings.Builder
			for _, ln := range lines {
				for _, sub := range strings.Split(strings.TrimRight(ln, "\n"), "\n") {
					if strings.TrimSpace(sub) == "" {
						continue
					}
					b.WriteByte('\t')
					b.WriteString(sub)
					b.WriteByte('\n')
				}
			}
			return b.String()
		})
	}

	// Map lookup / (T, bool) comma-ok form
	if isMapLookup || isCommaBool {
		if isStmtPos {
			fb := emitFallback(false, errVar)
			return fmt.Sprintf("if _, %s := %s; !%s {\n%s}", errVar, valExpr, errVar, fb)
		}
		fb := emitFallback(true, errVar)
		stmt := fmt.Sprintf("%s, %s := %s\nif !%s {\n%s}", valVar, errVar, valExpr, errVar, fb)
		if t.appendHoist(stmt) {
			return valVar
		}
		return fmt.Sprintf("func() any { _v, _ok := %s; if _ok { return _v }; return %s }()", valExpr, t.emit(fallbackBody))
	}

	// Single error return in statement position (e.g. `os.WriteFile(...) or return err`)
	if isSingleError {
		fb := emitFallback(false, errVar)
		return fmt.Sprintf("if %s := %s; %s != nil {\n%s}", errVar, valExpr, errVar, fb)
	}

	// Statement position for (T, error) or unknown call
	if isStmtPos {
		fb := emitFallback(false, errVar)
		return fmt.Sprintf("if _, %s := %s; %s != nil {\n%s}", errVar, valExpr, errVar, fb)
	}

	// Expression position for (T, error)
	fb := emitFallback(true, errVar)
	stmt := fmt.Sprintf("%s, %s := %s\nif %s != nil {\n%s}", valVar, errVar, valExpr, errVar, fb)
	if t.appendHoist(stmt) {
		return valVar
	}
	return fmt.Sprintf("func() any { _v, _err := %s; if _err == nil { return _v }; return %s }()", valExpr, t.emit(fallbackBody))
}

func stripOuterBraces(blockText string) string {
	trimmed := strings.TrimSpace(blockText)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		return strings.Trim(trimmed[1:len(trimmed)-1], "\n\r")
	}
	return blockText
}

func (t *fwTranspiler) nodeContainsIdent(n *gotreesitter.Node, ident string) bool {
	if n == nil {
		return false
	}
	if t.nodeType(n) == "identifier" && t.text(n) == ident {
		return true
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if t.nodeContainsIdent(n.NamedChild(i), ident) {
			return true
		}
	}
	return false
}

// emitFString handles f"hello {name}" and raw multiline f`...{expr:.2f}...`,
// with {{ / }} escaped braces, %% auto-escaping, format specifiers, and inner FW transpilation.
func (t *fwTranspiler) emitFString(n *gotreesitter.Node) string {
	raw := t.text(n)
	if len(raw) < 3 || raw[0] != 'f' {
		return raw
	}
	rawMode := false
	switch raw[1] {
	case '"':
		if raw[len(raw)-1] != '"' {
			return raw
		}
	case '`':
		rawMode = true
		if raw[len(raw)-1] != '`' {
			return raw
		}
	default:
		return raw
	}

	inner := raw[2 : len(raw)-1]

	type chunk struct {
		isArg bool
		text  string
	}
	var chunks []chunk
	var args []string
	var lit strings.Builder

	flushLit := func() {
		if lit.Len() > 0 {
			chunks = append(chunks, chunk{text: lit.String()})
			lit.Reset()
		}
	}

	for i := 0; i < len(inner); {
		if !rawMode && inner[i] == '\\' && i+1 < len(inner) {
			lit.WriteByte(inner[i])
			lit.WriteByte(inner[i+1])
			i += 2
			continue
		}
		if inner[i] == '{' {
			if i+1 < len(inner) && inner[i+1] == '{' {
				lit.WriteByte('{')
				i += 2
				continue
			}
			end := scanInterpolationEnd(inner, i+1)
			if end < 0 {
				lit.WriteByte(inner[i])
				i++
				continue
			}
			flushLit()
			rawHole := inner[i+1 : end]
			debugPrefix, holeAfterDebug, isDebug := splitFStringDebugEquals(rawHole)
			if isDebug {
				escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(debugPrefix)
				chunks = append(chunks, chunk{text: escaped})
			}
			hole := strings.TrimSpace(holeAfterDebug)
			exprSrc, spec := splitFStringFormatSpec(hole)
			if transpiled, err := t.transpileInlineFWExpr(exprSrc); err == nil {
				exprSrc = transpiled
			}
			verb := "%v"
			if spec != "" {
				verb = "%" + spec
			}
			chunks = append(chunks, chunk{isArg: true, text: verb})
			args = append(args, exprSrc)
			i = end + 1
			continue
		}
		if inner[i] == '}' && i+1 < len(inner) && inner[i+1] == '}' {
			lit.WriteByte('}')
			i += 2
			continue
		}
		ch := inner[i]
		if rawMode {
			switch ch {
			case '\\':
				lit.WriteString(`\\`)
			case '"':
				lit.WriteString(`\"`)
			case '\n':
				lit.WriteString(`\n`)
			case '\r':
				lit.WriteString(`\r`)
			case '\t':
				lit.WriteString(`\t`)
			default:
				lit.WriteByte(ch)
			}
		} else {
			lit.WriteByte(ch)
		}
		i++
	}
	flushLit()

	if len(args) == 0 {
		var s strings.Builder
		s.WriteByte('"')
		for _, c := range chunks {
			s.WriteString(c.text)
		}
		s.WriteByte('"')
		return s.String()
	}

	t.needsFmt = true
	var formatStr strings.Builder
	for _, c := range chunks {
		if c.isArg {
			formatStr.WriteString(c.text)
			continue
		}
		formatStr.WriteString(strings.ReplaceAll(c.text, "%", "%%"))
	}
	return fmt.Sprintf("fmt.Sprintf(\"%s\", %s)", formatStr.String(), strings.Join(args, ", "))
}

func scanInterpolationEnd(s string, start int) int {
	depth := 1
	inDQ := false
	inDQEscaped := false
	inSQ := false
	inBQ := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		switch {
		case inDQ:
			if inDQEscaped {
				if ch == '\\' && i+1 < len(s) && s[i+1] == '"' {
					inDQ = false
					inDQEscaped = false
					i++
				} else if ch == '\\' {
					i++
				}
			} else if ch == '\\' {
				i++
			} else if ch == '"' {
				inDQ = false
			}
		case inSQ:
			if ch == '\\' {
				i++
			} else if ch == '\'' {
				inSQ = false
			}
		case inBQ:
			if ch == '`' {
				inBQ = false
			}
		default:
			switch ch {
			case '\\':
				if i+1 < len(s) && s[i+1] == '"' {
					inDQ = true
					inDQEscaped = true
					i++
				} else if i+1 < len(s) && s[i+1] == '\\' {
					i++
				}
			case '"':
				inDQ = true
				inDQEscaped = false
			case '\'':
				inSQ = true
			case '`':
				inBQ = true
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}

func splitFStringFormatSpec(hole string) (expr, spec string) {
	paren, brack, brace := 0, 0, 0
	inDQ, inSQ, inBQ := false, false, false
	ternaryDepth := 0
	colonIdx := -1
	lastColonIdx := -1
	for i := 0; i < len(hole); i++ {
		ch := hole[i]
		switch {
		case inDQ:
			if ch == '\\' {
				i++
			} else if ch == '"' {
				inDQ = false
			}
		case inSQ:
			if ch == '\\' {
				i++
			} else if ch == '\'' {
				inSQ = false
			}
		case inBQ:
			if ch == '`' {
				inBQ = false
			}
		default:
			switch ch {
			case '\\':
				if i+1 < len(hole) && (hole[i+1] == '"' || hole[i+1] == '\\') {
					i++
				}
			case '"':
				inDQ = true
			case '\'':
				inSQ = true
			case '`':
				inBQ = true
			case '(':
				paren++
			case ')':
				if paren > 0 {
					paren--
				}
			case '[':
				brack++
			case ']':
				if brack > 0 {
					brack--
				}
			case '{':
				brace++
			case '}':
				if brace > 0 {
					brace--
				}
			case '?':
				if paren == 0 && brack == 0 && brace == 0 {
					// Do not treat `?.` (safe nav), `??` (null coalesce), or postfix `?`
					// immediately before `:` (format spec) as a ternary opener.
					next := byte(0)
					if i+1 < len(hole) {
						next = hole[i+1]
					}
					prev := byte(0)
					if i > 0 {
						prev = hole[i-1]
					}
					if next == '.' || next == '?' || prev == '?' {
						continue
					}
					// Skip whitespace after `?` to see if `:` immediately follows (postfix `?` + format spec).
					j := i + 1
					for j < len(hole) && (hole[j] == ' ' || hole[j] == '\t') {
						j++
					}
					if j < len(hole) && hole[j] == ':' {
						continue
					}
					ternaryDepth++
				}
			case ':':
				if paren == 0 && brack == 0 && brace == 0 {
					lastColonIdx = i
					if ternaryDepth > 0 {
						ternaryDepth--
					} else {
						colonIdx = i
					}
				}
			}
		}
	}
	if colonIdx > 0 && colonIdx+1 < len(hole) {
		candSpec := strings.TrimSpace(hole[colonIdx+1:])
		if printfSpecRe.MatchString(candSpec) {
			return strings.TrimSpace(hole[:colonIdx]), candSpec
		}
		return hole, ""
	}
	if lastColonIdx > 0 && lastColonIdx+1 < len(hole) {
		candSpec := strings.TrimSpace(hole[lastColonIdx+1:])
		if printfSpecRe.MatchString(candSpec) {
			specPrefix := candSpec[0]
			looksLikeFormatSpec := specPrefix == '.' || specPrefix == '+' || specPrefix == '-' ||
				specPrefix == '#' || specPrefix == ' ' || specPrefix == '*' || (specPrefix >= '0' && specPrefix <= '9')
			if looksLikeFormatSpec || (!inlineExprParsesCleanly(hole) && inlineExprParsesCleanly(hole[:lastColonIdx])) {
				return strings.TrimSpace(hole[:lastColonIdx]), candSpec
			}
		}
	}
	return hole, ""
}

func inlineExprParsesCleanly(exprText string) bool {
	lang, err := getFWLanguage()
	if err != nil {
		return false
	}
	wrapped := []byte("package _fwf\nfunc _fw() {\n\t_ = " + exprText + "\n}\n")
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(wrapped)
	if err != nil {
		return false
	}
	defer tree.Release()
	return !tree.RootNode().HasError()
}

func (t *fwTranspiler) containsInterpolationErrorFlow(n *gotreesitter.Node) bool {
	if n == nil || t.lang == nil {
		return false
	}
	nt := t.nodeType(n)
	if nt == "fstring" || nt == "shell_command" {
		for _, hole := range extractTemplateInterpolations(nt, t.text(n)) {
			wrapped := []byte("package _fwf\nvar _ = (" + hole + "\n)\n")
			parser := gotreesitter.NewParser(t.lang)
			tree, err := parser.Parse(wrapped)
			if err != nil {
				continue
			}
			root := tree.RootNode()
			found := !root.HasError() && (nodeTreeContainsType(root, t.lang, "postfix_try") ||
				nodeTreeContainsType(root, t.lang, "error_propagation") ||
				nodeTreeContainsType(root, t.lang, "error_or_expression"))
			tree.Release()
			if found {
				return true
			}
		}
		return false
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if t.containsInterpolationErrorFlow(n.NamedChild(i)) {
			return true
		}
	}
	return false
}

func extractTemplateInterpolations(kind, raw string) []string {
	var inner string
	rawMode := false
	switch kind {
	case "fstring":
		if len(raw) < 3 || raw[0] != 'f' || (raw[1] != '"' && raw[1] != '`') {
			return nil
		}
		rawMode = raw[1] == '`'
		inner = raw[2 : len(raw)-1]
	case "shell_command":
		if len(raw) < 3 || raw[0] != '$' || (raw[1] != '"' && raw[1] != '`') {
			return nil
		}
		rawMode = raw[1] == '`'
		inner = raw[2 : len(raw)-1]
	default:
		return nil
	}
	var holes []string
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
			rawHole := inner[i+1 : end]
			if kind == "fstring" {
				_, holeAfterDebug, _ := splitFStringDebugEquals(rawHole)
				exprPart, _ := splitFStringFormatSpec(strings.TrimSpace(holeAfterDebug))
				if s := strings.TrimSpace(exprPart); s != "" {
					holes = append(holes, s)
				}
			} else {
				hole := strings.TrimSpace(rawHole)
				hole = strings.TrimSpace(strings.TrimPrefix(hole, "..."))
				hole = strings.TrimSpace(strings.TrimSuffix(hole, "..."))
				if hole != "" {
					holes = append(holes, hole)
				}
			}
			i = end + 1
			continue
		}
		i++
	}
	return holes
}

func (t *fwTranspiler) transpileInlineFWExpr(exprText string) (string, error) {
	if isSimpleIdent(exprText) {
		return exprText, nil
	}
	if t.lang == nil {
		return exprText, nil
	}
	wrapped := []byte("package _fwf\nfunc _fw() {\n\t_ = (" + exprText + "\n)\n}\n")
	parser := gotreesitter.NewParser(t.lang)
	tree, err := parser.Parse(wrapped)
	if err != nil {
		return exprText, err
	}
	defer tree.Release()
	root := tree.RootNode()
	if root.HasError() {
		return exprText, fmt.Errorf("inline expr parse error")
	}

	var exprNode *gotreesitter.Node
	var find func(n *gotreesitter.Node)
	find = func(n *gotreesitter.Node) {
		if n == nil || exprNode != nil {
			return
		}
		if t.nodeType(n) == "parenthesized_expression" {
			if n.NamedChildCount() > 0 {
				exprNode = n.NamedChild(0)
			}
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			find(n.NamedChild(i))
		}
	}
	find(root)
	if exprNode == nil {
		return exprText, fmt.Errorf("no inner expr")
	}

	prevSrc := t.src
	t.src = wrapped
	emitted := t.emit(exprNode)
	t.src = prevSrc
	return emitted, nil
}

// emitMatch upgrades match_expression to handle:
// - Wildcard `_ => ...` cleanly without panic or duplicate default
// - Variable binders (`n if n > 0 => ...`, `other => ...`)
// - Enum variant patterns & payload destructuring (`Blue(n) => ...`, `Red => ...`)
// - Multi-statement block bodies
// - Statement-position void matches (`match cmd { "a" => run(), ... }`)
func (t *fwTranspiler) emitMatch(n *gotreesitter.Node) string {
	subject := t.childByField(n, "subject")
	if subject == nil {
		return t.text(n)
	}

	type regexCapture struct {
		name string
		idx  int
	}
	type parsedArm struct {
		node          *gotreesitter.Node
		pattern       *gotreesitter.Node
		orPatterns    []*gotreesitter.Node
		guard         *gotreesitter.Node
		body          *gotreesitter.Node
		isWildcard    bool
		isBinder      bool
		binderName    string
		isEnum        bool
		enumTag       string
		enumFieldPfx  string
		enumBindings  []string
		enumTypes     []Type
		resOptKind    string // "Ok", "Err", "Some", "None"
		resOptBind    string
		resOptType    Type
		isRegex       bool
		regexVar      string
		regexCaptures []regexCapture
	}

	var subjectType Type
	var enumType *EnumType
	var resultInner Type
	var optionInner Type
	isResultSubj := false
	isOptionSubj := false
	if t.typeEnv != nil {
		if st, err := t.typeEnv.Resolve(subject, t.lang, t.src); err == nil {
			if t.inferCtx != nil {
				st = t.inferCtx.Apply(st)
			}
			subjectType = t.normalizeBindingType(st)
			enumType = t.typeEnv.resolveEnumForType(subjectType)
			resultInner, isResultSubj = isResultType(subjectType)
			optionInner, isOptionSubj = isOptionType(subjectType)
		}
		// Fallback: infer enum type from arm variant patterns when subject type wasn't resolved.
		if enumType == nil {
			for i := 0; i < int(n.NamedChildCount()) && enumType == nil; i++ {
				c := n.NamedChild(i)
				if c == nil || t.nodeType(c) != "match_arm" {
					continue
				}
				pat := t.childByField(c, "pattern")
				if pat == nil {
					continue
				}
				for _, part := range flattenOrPatterns(pat, t.lang, t.src) {
					var vName string
					if t.nodeType(part) == "call_expression" {
						if fn := t.childByField(part, "function"); fn != nil {
							vName = t.text(fn)
						}
					} else if t.nodeType(part) == "identifier" {
						vName = t.text(part)
					}
					if vName == "" || vName == "_" {
						continue
					}
					for _, e := range t.typeEnv.Enums() {
						if _, ok := e.Variants[vName]; ok {
							enumType = e
							break
						}
					}
					if enumType != nil {
						break
					}
				}
			}
		}
	}

	var arms []parsedArm
	needsIfChain := false
	seenPatterns := make(map[string]bool)

	for i := 0; i < int(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if c == nil || t.nodeType(c) != "match_arm" {
			continue
		}
		pattern := t.childByField(c, "pattern")
		guard := t.childByField(c, "guard")
		body := t.childByField(c, "body")
		if pattern == nil || body == nil {
			continue
		}
		arm := parsedArm{node: c, pattern: pattern, guard: guard, body: body}
		pText := t.text(pattern)
		pt := t.nodeType(pattern)

		if pText == "_" {
			arm.isWildcard = true
			if guard != nil {
				needsIfChain = true
			}
		} else if pt == "regex_literal" {
			pat, ok := extractRegexLiteralPattern(pText)
			if ok {
				re, rerr := regexp.Compile(pat)
				if rerr != nil {
					pos := pattern.StartPoint()
					t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: invalid regex pattern in match: %v", pos.Row+1, pos.Column+1, rerr))
				} else {
					reVar := t.hoistRegex(pattern, pat)
					arm.isRegex = true
					arm.regexVar = reVar
					needsIfChain = true
					seenCap := make(map[string]bool)
					for idx, capName := range re.SubexpNames() {
						if idx == 0 || capName == "" {
							continue
						}
						if seenCap[capName] {
							pos := pattern.StartPoint()
							t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: duplicate regex capture group %q in match arm", pos.Row+1, pos.Column+1, capName))
							break
						}
						seenCap[capName] = true
						arm.regexCaptures = append(arm.regexCaptures, regexCapture{name: capName, idx: idx})
					}
				}
			}
		} else if enumType != nil && pt == "call_expression" {
			fn := t.childByField(pattern, "function")
			args := t.childByField(pattern, "arguments")
			if fn != nil {
				vName := t.text(fn)
				if payloadTypes, ok := enumType.Variants[vName]; ok {
					arm.isEnum = true
					arm.enumTag = enumType.Name + vName
					arm.enumFieldPfx = strings.ToLower(vName)
					arm.enumTypes = payloadTypes
					needsIfChain = true
					if args != nil {
						for j := 0; j < int(args.NamedChildCount()); j++ {
							arg := args.NamedChild(j)
							if arg != nil && t.nodeType(arg) == "identifier" {
								arm.enumBindings = append(arm.enumBindings, t.text(arg))
							} else {
								arm.enumBindings = append(arm.enumBindings, "_")
							}
						}
					}
				}
			}
		} else if enumType != nil && pt == "identifier" {
			if _, ok := enumType.Variants[pText]; ok {
				arm.isEnum = true
				arm.enumTag = enumType.Name + pText
				needsIfChain = true
			}
		}

		// Built-in Result[T] (Ok(v)/Err(e)) and Option[T] (Some(v)/None) patterns
		if !arm.isWildcard && !arm.isEnum {
			if pt == "call_expression" {
				fn := t.childByField(pattern, "function")
				args := t.childByField(pattern, "arguments")
				if fn != nil {
					vName := t.text(fn)
					switch vName {
					case "Ok":
						if isResultSubj || subjectType == nil {
							arm.resOptKind = "Ok"
							arm.resOptType = resultInner
							needsIfChain = true
						}
					case "Err":
						if isResultSubj || subjectType == nil {
							arm.resOptKind = "Err"
							arm.resOptType = Primitive("error")
							needsIfChain = true
						}
					case "Some":
						if isOptionSubj || subjectType == nil {
							arm.resOptKind = "Some"
							arm.resOptType = optionInner
							needsIfChain = true
						}
					case "None":
						if isOptionSubj || subjectType == nil {
							arm.resOptKind = "None"
							needsIfChain = true
						}
					}
					if arm.resOptKind != "" && arm.resOptKind != "None" && args != nil && args.NamedChildCount() > 0 {
						arg := args.NamedChild(0)
						if arg != nil && t.nodeType(arg) == "identifier" {
							arm.resOptBind = t.text(arg)
						}
					}
				}
			} else if pt == "identifier" && pText == "None" && (isOptionSubj || subjectType == nil) {
				arm.resOptKind = "None"
				needsIfChain = true
			}
		}

		// Multi-pattern OR arms: `"a" | "b" => ...`, `1 | 2 | 3 => ...`, `Red | Green => ...`, `r`^a` | r`^b` => ...`
		if !arm.isWildcard && !arm.isEnum && arm.resOptKind == "" && !arm.isRegex {
			if parts := flattenOrPatterns(pattern, t.lang, t.src); len(parts) > 1 {
				arm.orPatterns = parts
				for _, op := range parts {
					if t.nodeType(op) == "regex_literal" {
						needsIfChain = true
					}
				}
				if enumType != nil {
					needsIfChain = true
				}
			}
		}

		if !arm.isWildcard && !arm.isEnum && arm.resOptKind == "" && !arm.isRegex && len(arm.orPatterns) == 0 && pt == "identifier" {
			knownSymbol := false
			if t.typeEnv != nil {
				if _, err := t.typeEnv.LookupVar(pText); err == nil {
					knownSymbol = true
				}
			}
			if !knownSymbol {
				arm.isBinder = true
				arm.binderName = pText
				needsIfChain = true
			}
		}

		if !arm.isWildcard && !arm.isEnum && arm.resOptKind == "" && !arm.isRegex && !arm.isBinder {
			if len(arm.orPatterns) > 0 {
				for _, op := range arm.orPatterns {
					key := t.text(op)
					if seenPatterns[key] {
						needsIfChain = true
					}
					seenPatterns[key] = true
				}
			} else {
				if seenPatterns[pText] {
					needsIfChain = true
				}
				seenPatterns[pText] = true
			}
		}
		arms = append(arms, arm)
	}

	if len(arms) == 0 {
		loc := newParseErrorLocation(t.src, n.StartPoint(), "match expression requires at least one arm")
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("%s", loc.format(t.sourceFile)))
		return ""
	}

	matchExpected := t.expectedType
	t.expectedType = nil
	defer func() { t.expectedType = matchExpected }()

	isStmtPos := isStatementContextNode(n.Parent(), t.lang) && !t.inValueExpr && matchExpected == nil

	isVoidArmBody := func(body *gotreesitter.Node) bool {
		if body == nil {
			return false
		}
		if t.nodeType(body) == "block" {
			last := t.blockLastExpr(body)
			if last == nil {
				return true
			}
			return t.isVoidCallExpr(last) || t.isMultiReturnStmtCall(last)
		}
		return t.isVoidCallExpr(body) || t.isMultiReturnStmtCall(body)
	}

	// Resolve unified return type across all arms
	returnType := "interface{}"
	isVoidMatch := false
	if isStmtPos {
		allVoid := true
		for _, arm := range arms {
			if t.nodeType(arm.body) == "block" {
				last := t.blockLastExpr(arm.body)
				if last == nil {
					continue
				}
				if t.nodeType(last) == "match_expression" {
					nestedVoid := true
					for k := 0; k < int(last.NamedChildCount()); k++ {
						nc := last.NamedChild(k)
						if nc != nil && t.nodeType(nc) == "match_arm" && !isVoidArmBody(t.childByField(nc, "body")) {
							nestedVoid = false
							break
						}
					}
					if nestedVoid {
						continue
					}
				}
				if !t.isVoidCallExpr(last) && !t.isMultiReturnStmtCall(last) {
					allVoid = false
					break
				}
			} else if !isVoidArmBody(arm.body) {
				allVoid = false
				break
			}
		}
		if allVoid {
			isVoidMatch = true
		}
	}

	if !isVoidMatch && t.typeEnv != nil {
		var armTypes []Type
		allResolved := true
		for _, arm := range arms {
			t.typeEnv.PushScope()
			if arm.isBinder && subjectType != nil {
				t.typeEnv.RegisterVar(arm.binderName, subjectType)
			} else if arm.resOptKind != "" && arm.resOptBind != "" && arm.resOptBind != "_" && arm.resOptType != nil {
				t.typeEnv.RegisterVar(arm.resOptBind, arm.resOptType)
			} else if arm.isRegex {
				for _, rc := range arm.regexCaptures {
					t.typeEnv.RegisterVar(rc.name, Primitive("string"))
				}
			} else if arm.isEnum {
				for idx, bn := range arm.enumBindings {
					if bn != "_" && idx < len(arm.enumTypes) {
						t.typeEnv.RegisterVar(bn, arm.enumTypes[idx])
					}
				}
			}
			var bt Type
			var err error
			if t.nodeType(arm.body) == "block" {
				bt, err = t.typeEnv.resolveBlockValueType(arm.body, t.lang, t.src)
			} else {
				bt, err = t.typeEnv.Resolve(arm.body, t.lang, t.src)
			}
			t.typeEnv.PopScope()
			if err != nil {
				allResolved = false
				break
			}
			armTypes = append(armTypes, bt)
		}
		if allResolved && len(armTypes) > 0 {
			unified := armTypes[0]
			for _, at := range armTypes[1:] {
				u, uerr := UnifyWithContext(t.inferCtx, unified, at)
				if uerr != nil {
					unified = nil
					break
				}
				unified = u
			}
			if unified != nil {
				if u, ok := unified.(*UntypedConstType); ok {
					unified = u.Default()
				}
				returnType = unified.String()
			}
		}
	}
	if !isVoidMatch && returnType == "interface{}" && matchExpected != nil {
		if u, ok := matchExpected.(*UntypedConstType); ok {
			matchExpected = u.Default()
		}
		returnType = matchExpected.String()
	}

	emitArmBody := func(body *gotreesitter.Node) string {
		if t.nodeType(body) == "block" {
			if isVoidMatch {
				inner := strings.TrimSpace(stripOuterBraces(t.emitBlock(body)))
				if blockEndsWithReturn(body, t.lang) {
					return inner
				}
				if inner == "" {
					return "return"
				}
				return inner + "\nreturn"
			}
			if blockEndsWithReturn(body, t.lang) {
				prevExp := t.expectedType
				t.expectedType = matchExpected
				out := strings.TrimSpace(stripOuterBraces(t.emitBlock(body)))
				t.expectedType = prevExp
				return out
			}
			lastExpr := t.blockLastExpr(body)
			prefix := t.emitBlockWithoutLast(body)
			if lastExpr != nil {
				prevExp := t.expectedType
				t.expectedType = matchExpected
				val := t.emitExprValue(lastExpr)
				t.expectedType = prevExp
				if prefix != "" {
					return strings.TrimSpace(prefix) + "\nreturn " + val
				}
				return "return " + val
			}
			return strings.TrimSpace(stripOuterBraces(t.emitBlock(body)))
		}
		prevExp := t.expectedType
		if !isVoidMatch {
			t.expectedType = matchExpected
		}
		exprOut := t.emitExprValue(body)
		t.expectedType = prevExp
		if isVoidMatch {
			if exprOut == "" {
				return "return"
			}
			return exprOut + "\nreturn"
		}
		return "return " + exprOut
	}

	funcHeader := fmt.Sprintf("func() %s", returnType)
	if isVoidMatch {
		funcHeader = "func()"
	}

	subjectText := t.emit(subject)

	// Fast/classic Go switch path when no binders, enum payload destructuring, or duplicate/guarded wildcards
	if !needsIfChain {
		var b strings.Builder
		fmt.Fprintf(&b, "%s { switch %s {\n", funcHeader, subjectText)
		hasCatchAll := false
		for _, arm := range arms {
			bodyOut := emitArmBody(arm.body)
			if arm.isWildcard {
				hasCatchAll = true
				fmt.Fprintf(&b, "default:\n%s\n", indentLines(bodyOut, "\t"))
				continue
			}
			patText := t.emit(arm.pattern)
			if len(arm.orPatterns) > 0 {
				parts := make([]string, len(arm.orPatterns))
				for idx, op := range arm.orPatterns {
					parts[idx] = t.emit(op)
				}
				patText = strings.Join(parts, ", ")
			}
			if arm.guard != nil {
				fmt.Fprintf(&b, "case %s:\n\tif %s {\n%s\n\t}\n", patText, t.emit(arm.guard), indentLines(bodyOut, "\t\t"))
			} else {
				fmt.Fprintf(&b, "case %s:\n%s\n", patText, indentLines(bodyOut, "\t"))
			}
		}
		if !hasCatchAll {
			t.needsFmt = true
			if isVoidMatch {
				fmt.Fprintf(&b, "default:\n\tpanic(fmt.Sprintf(\"non-exhaustive match: no arm matched value %%v\", %s))\n", subjectText)
			} else {
				fmt.Fprintf(&b, "default:\n\tpanic(fmt.Sprintf(\"non-exhaustive match: no arm matched value %%v\", %s))\n", subjectText)
			}
		}
		b.WriteString("}\n}()")
		return b.String()
	}

	// Flexible if/else chain supporting binders, guarded wildcards, enum payload destructuring, and duplicate patterns
	var b strings.Builder
	subjVar := t.nextTempName("Match")
	fmt.Fprintf(&b, "%s {\n\t%s := %s\n\t_ = %s\n", funcHeader, subjVar, subjectText, subjVar)
	hasUnguardedCatchAll := false

	for _, arm := range arms {
		if hasUnguardedCatchAll {
			break
		}
		cond := ""
		var preBind []string
		scopeRegister := func() {}

		switch {
		case arm.isWildcard:
			if arm.guard != nil {
				cond = t.emit(arm.guard)
			} else {
				hasUnguardedCatchAll = true
			}
		case arm.resOptKind != "":
			switch arm.resOptKind {
			case "Ok":
				cond = fmt.Sprintf("%s.IsOk()", subjVar)
				if arm.resOptBind != "" && arm.resOptBind != "_" {
					preBind = append(preBind, fmt.Sprintf("%s := %s.Unwrap()", arm.resOptBind, subjVar))
					preBind = append(preBind, fmt.Sprintf("_ = %s", arm.resOptBind))
				}
			case "Err":
				cond = fmt.Sprintf("%s.IsErr()", subjVar)
				if arm.resOptBind != "" && arm.resOptBind != "_" {
					preBind = append(preBind, fmt.Sprintf("%s := %s.UnwrapErr()", arm.resOptBind, subjVar))
					preBind = append(preBind, fmt.Sprintf("_ = %s", arm.resOptBind))
				}
			case "Some":
				cond = fmt.Sprintf("%s.IsSome()", subjVar)
				if arm.resOptBind != "" && arm.resOptBind != "_" {
					preBind = append(preBind, fmt.Sprintf("%s := %s.Unwrap()", arm.resOptBind, subjVar))
					preBind = append(preBind, fmt.Sprintf("_ = %s", arm.resOptBind))
				}
			case "None":
				cond = fmt.Sprintf("%s.IsNone()", subjVar)
			}
			scopeRegister = func() {
				if arm.resOptBind != "" && arm.resOptBind != "_" && arm.resOptType != nil {
					t.registerBinding(arm.resOptBind, arm.resOptType)
				}
			}
		case arm.isRegex:
			if len(arm.regexCaptures) == 0 {
				cond = fmt.Sprintf("%s.MatchString(%s)", arm.regexVar, subjVar)
			} else {
				subVar := t.nextTempName("Sub")
				cond = fmt.Sprintf("%s := %s.FindStringSubmatch(%s); %s != nil", subVar, arm.regexVar, subjVar, subVar)
				for _, rc := range arm.regexCaptures {
					preBind = append(preBind, fmt.Sprintf("%s := %s[%d]", rc.name, subVar, rc.idx))
					preBind = append(preBind, fmt.Sprintf("_ = %s", rc.name))
				}
				scopeRegister = func() {
					for _, rc := range arm.regexCaptures {
						t.registerBinding(rc.name, Primitive("string"))
					}
				}
			}
		case arm.isEnum:
			cond = fmt.Sprintf("%s.tag == %s", subjVar, arm.enumTag)
			for idx, bn := range arm.enumBindings {
				if bn != "_" {
					preBind = append(preBind, fmt.Sprintf("%s := %s.%s%d", bn, subjVar, arm.enumFieldPfx, idx))
					preBind = append(preBind, fmt.Sprintf("_ = %s", bn))
				}
			}
			scopeRegister = func() {
				for idx, bn := range arm.enumBindings {
					if bn != "_" && idx < len(arm.enumTypes) {
						t.registerBinding(bn, arm.enumTypes[idx])
					}
				}
			}
		case arm.isBinder:
			preBind = append(preBind, fmt.Sprintf("%s := %s", arm.binderName, subjVar))
			preBind = append(preBind, fmt.Sprintf("_ = %s", arm.binderName))
			scopeRegister = func() {
				if subjectType != nil {
					t.registerBinding(arm.binderName, subjectType)
				}
			}
			if arm.guard == nil {
				hasUnguardedCatchAll = true
			}
		default:
			if len(arm.orPatterns) > 0 {
				checks := make([]string, 0, len(arm.orPatterns))
				for _, op := range arm.orPatterns {
					if t.nodeType(op) == "regex_literal" {
						checks = append(checks, fmt.Sprintf("%s.MatchString(%s)", t.emitRegexLiteral(op), subjVar))
						continue
					}
					if enumType != nil && t.nodeType(op) == "identifier" {
						if _, ok := enumType.Variants[t.text(op)]; ok {
							checks = append(checks, fmt.Sprintf("%s.tag == %s%s", subjVar, enumType.Name, t.text(op)))
							continue
						}
					}
					checks = append(checks, fmt.Sprintf("%s == %s", subjVar, t.emit(op)))
				}
				cond = "(" + strings.Join(checks, " || ") + ")"
			} else {
				cond = fmt.Sprintf("%s == %s", subjVar, t.emit(arm.pattern))
			}
			if arm.guard != nil {
				cond = fmt.Sprintf("(%s) && (%s)", cond, t.emit(arm.guard))
			}
		}

		var armBody string
		var guardExpr string
		t.withTypeScope(scopeRegister, func() string {
			if (arm.isBinder || arm.isEnum || arm.resOptKind != "" || arm.isRegex) && arm.guard != nil {
				guardExpr = t.emit(arm.guard)
			}
			armBody = emitArmBody(arm.body)
			return ""
		})

		if hasUnguardedCatchAll && len(preBind) == 0 && guardExpr == "" {
			b.WriteString(indentLines(armBody, "\t"))
			b.WriteByte('\n')
		} else if arm.isBinder {
			if guardExpr != "" {
				b.WriteString("\t{\n")
				for _, pb := range preBind {
					b.WriteString("\t\t" + pb + "\n")
				}
				fmt.Fprintf(&b, "\t\tif %s {\n%s\n\t\t}\n", guardExpr, indentLines(armBody, "\t\t\t"))
				b.WriteString("\t}\n")
			} else {
				for _, pb := range preBind {
					b.WriteString("\t" + pb + "\n")
				}
				b.WriteString(indentLines(armBody, "\t"))
				b.WriteByte('\n')
			}
		} else {
			fmt.Fprintf(&b, "\tif %s {\n", cond)
			for _, pb := range preBind {
				b.WriteString("\t\t" + pb + "\n")
			}
			if guardExpr != "" {
				fmt.Fprintf(&b, "\t\tif %s {\n%s\n\t\t}\n", guardExpr, indentLines(armBody, "\t\t\t"))
			} else {
				b.WriteString(indentLines(armBody, "\t\t"))
				b.WriteByte('\n')
			}
			b.WriteString("\t}\n")
		}
	}

	if !hasUnguardedCatchAll {
		t.needsFmt = true
		fmt.Fprintf(&b, "\tpanic(fmt.Sprintf(\"non-exhaustive match: no arm matched value %%v\", %s))\n", subjVar)
	}
	b.WriteString("}()")
	return b.String()
}

func (t *fwTranspiler) isMultiReturnStmtCall(n *gotreesitter.Node) bool {
	if n == nil || t.typeEnv == nil {
		return false
	}
	if typ, err := t.typeEnv.Resolve(n, t.lang, t.src); err == nil {
		if tup, ok := typ.(*TupleType); ok && len(tup.Elems) > 1 {
			return true
		}
	}
	return false
}

func (t *fwTranspiler) emitReturn(n *gotreesitter.Node) string {
	var fnNode *gotreesitter.Node
	for cur := n.Parent(); cur != nil; cur = cur.Parent() {
		switch t.nodeType(cur) {
		case "fn_declaration", "function_declaration", "method_declaration", "func_literal", "lambda_expression":
			fnNode = cur
		}
		if fnNode != nil {
			break
		}
	}
	if fnNode != nil && t.typeEnv != nil {
		var resNode *gotreesitter.Node
		if t.nodeType(fnNode) == "lambda_expression" {
			resNode = t.childByField(fnNode, "return_type")
		} else {
			resNode = t.childByField(fnNode, "result")
		}
		if resNode != nil && t.nodeType(resNode) != "parameter_list" {
			prevExpected := t.expectedType
			if t.implReceiver != "" && strings.Contains(t.text(resNode), "Self") {
				if parsed := parseTypeString(substituteSelfType(t.text(resNode), t.implReceiver)); parsed != nil {
					t.expectedType = t.typeEnv.bindType(parsed)
				} else {
					t.expectedType = t.resolvedTypeExpr(resNode)
				}
			} else {
				t.expectedType = t.resolvedTypeExpr(resNode)
			}
			out := t.emitDefault(n)
			t.expectedType = prevExpected
			return out
		}
	}
	return t.emitDefault(n)
}

func (t *fwTranspiler) isDivergingCall(n *gotreesitter.Node) bool {
	if n == nil || t.nodeType(n) != "call_expression" {
		return false
	}
	fn := t.childByField(n, "function")
	if fn == nil {
		return false
	}
	switch t.text(fn) {
	case "panic", "os.Exit", "log.Fatal", "log.Fatalf", "log.Fatalln":
		return true
	}
	return false
}

func isStatementContextNode(parent *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if parent == nil || lang == nil {
		return false
	}
	switch parent.Type(lang) {
	case "expression_statement", "statement_list", "block", "source_file":
		return true
	}
	return false
}

func indentLines(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if strings.TrimSpace(ln) != "" {
			lines[i] = prefix + ln
		}
	}
	return strings.Join(lines, "\n")
}
