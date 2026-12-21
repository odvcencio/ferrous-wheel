package ferrouswheel

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/odvcencio/gotreesitter"
)

func fwElioKernelPointerType() Type {
	return &PointerType{Elem: &NamedType{Name: "_fwElioKernel"}}
}

type elioField struct {
	name string
	typ  string
}

type elioStruct struct {
	name   string
	fields []elioField
}

type elioBinding struct {
	group   int
	binding int
	space   string // "uniform" | "storage"
	access  string // "read" | "read_write" | ""
	name    string
	typ     string
}

type elioKernelSpec struct {
	name          string
	workgroup     [3]uint32
	params        []elioField
	body          string
	structs       []elioStruct
	consts        []string
	bindings      []elioBinding
	gatherOK      bool
	gatherReasons []string
}

func extractElioBody(raw string) (string, error) {
	if strings.HasPrefix(raw, "elio`") && strings.HasSuffix(raw, "`") && len(raw) >= 6 {
		return raw[5 : len(raw)-1], nil
	}
	return "", fmt.Errorf("invalid elio kernel literal")
}

func parseElioSource(src string) (*elioKernelSpec, error) {
	p := &elioParser{s: src}
	var spec elioKernelSpec
	spec.workgroup = [3]uint32{1, 1, 1}
	usedSlots := make(map[string]string)
	foundKernel := false

	for {
		p.skipWSAndComments()
		if p.eof() {
			break
		}
		if p.consumeKeyword("struct") {
			st, err := p.parseStruct()
			if err != nil {
				return nil, err
			}
			spec.structs = append(spec.structs, st)
			continue
		}
		if p.consumeKeyword("const") {
			cStart := p.pos - len("const")
			for !p.eof() && p.s[p.pos] != ';' && p.s[p.pos] != '\n' {
				p.pos++
			}
			if !p.eof() && p.s[p.pos] == ';' {
				p.pos++
			}
			spec.consts = append(spec.consts, strings.TrimSpace(p.s[cStart:p.pos]))
			continue
		}
		if p.s[p.pos] == '@' {
			attrs, err := p.parseAttributes()
			if err != nil {
				return nil, err
			}
			p.skipWSAndComments()
			if attrs.hasWorkgroup {
				if err := p.expectKeyword("kernel"); err != nil {
					return nil, err
				}
				kName := p.readIdent()
				if kName == "" {
					return nil, fmt.Errorf("expected kernel name after 'kernel'")
				}
				paramsStr := p.readOptionalParens()
				body, err := p.readBracedBlock()
				if err != nil {
					return nil, err
				}
				spec.name = kName
				spec.workgroup = attrs.workgroup
				spec.params = parseElioKernelParams(paramsStr)
				spec.body = body
				foundKernel = true
				continue
			}
			if attrs.hasBinding {
				b, err := p.parseBindingDecl(attrs.group, attrs.binding)
				if err != nil {
					return nil, err
				}
				slotKey := fmt.Sprintf("%d:%d", b.group, b.binding)
				if prev, dup := usedSlots[slotKey]; dup {
					return nil, fmt.Errorf("duplicate @group(%d) @binding(%d): already used by %q", b.group, b.binding, prev)
				}
				usedSlots[slotKey] = b.name
				spec.bindings = append(spec.bindings, b)
				continue
			}
			return nil, fmt.Errorf("unexpected attribute at position %d in elio kernel", p.pos)
		}
		tok := p.peekWord()
		if tok == "" {
			return nil, fmt.Errorf("unexpected character %q in elio kernel", p.s[p.pos])
		}
		return nil, fmt.Errorf("unexpected top-level declaration %q in elio kernel", tok)
	}

	if !foundKernel {
		return nil, fmt.Errorf("elio block must declare a @workgroup(...) kernel")
	}
	analyzeElioGather(&spec)
	return &spec, nil
}

type elioAttrSet struct {
	hasBinding   bool
	group        int
	binding      int
	hasWorkgroup bool
	workgroup    [3]uint32
}

type elioParser struct {
	s   string
	pos int
}

func (p *elioParser) eof() bool {
	return p.pos >= len(p.s)
}

func (p *elioParser) skipWSAndComments() {
	for !p.eof() {
		ch := p.s[p.pos]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			p.pos++
			continue
		}
		if strings.HasPrefix(p.s[p.pos:], "//") {
			nl := strings.IndexByte(p.s[p.pos:], '\n')
			if nl < 0 {
				p.pos = len(p.s)
			} else {
				p.pos += nl + 1
			}
			continue
		}
		if strings.HasPrefix(p.s[p.pos:], "/*") {
			end := strings.Index(p.s[p.pos+2:], "*/")
			if end < 0 {
				p.pos = len(p.s)
			} else {
				p.pos += 2 + end + 2
			}
			continue
		}
		break
	}
}

func (p *elioParser) peekWord() string {
	p.skipWSAndComments()
	i := p.pos
	for i < len(p.s) && (unicode.IsLetter(rune(p.s[i])) || unicode.IsDigit(rune(p.s[i])) || p.s[i] == '_') {
		i++
	}
	return p.s[p.pos:i]
}

func (p *elioParser) readIdent() string {
	w := p.peekWord()
	p.pos += len(w)
	return w
}

func (p *elioParser) consumeKeyword(kw string) bool {
	p.skipWSAndComments()
	if strings.HasPrefix(p.s[p.pos:], kw) {
		end := p.pos + len(kw)
		if end == len(p.s) || (!unicode.IsLetter(rune(p.s[end])) && !unicode.IsDigit(rune(p.s[end])) && p.s[end] != '_') {
			p.pos = end
			return true
		}
	}
	return false
}

func (p *elioParser) expectKeyword(kw string) error {
	if !p.consumeKeyword(kw) {
		return fmt.Errorf("expected %q in elio kernel", kw)
	}
	return nil
}

func (p *elioParser) readOptionalParens() string {
	p.skipWSAndComments()
	if p.eof() || p.s[p.pos] != '(' {
		return ""
	}
	start := p.pos + 1
	p.pos++
	depth := 1
	for !p.eof() && depth > 0 {
		if p.s[p.pos] == '(' {
			depth++
		} else if p.s[p.pos] == ')' {
			depth--
			if depth == 0 {
				inner := strings.TrimSpace(p.s[start:p.pos])
				p.pos++
				return inner
			}
		}
		p.pos++
	}
	return ""
}

func (p *elioParser) readBracedBlock() (string, error) {
	p.skipWSAndComments()
	if p.eof() || p.s[p.pos] != '{' {
		return "", fmt.Errorf("expected '{' block in elio kernel")
	}
	start := p.pos + 1
	depth := 1
	p.pos++
	for !p.eof() && depth > 0 {
		if strings.HasPrefix(p.s[p.pos:], "//") {
			nl := strings.IndexByte(p.s[p.pos:], '\n')
			if nl < 0 {
				p.pos = len(p.s)
			} else {
				p.pos += nl + 1
			}
			continue
		}
		if strings.HasPrefix(p.s[p.pos:], "/*") {
			end := strings.Index(p.s[p.pos+2:], "*/")
			if end < 0 {
				p.pos = len(p.s)
			} else {
				p.pos += 2 + end + 2
			}
			continue
		}
		switch p.s[p.pos] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				body := strings.TrimSpace(p.s[start:p.pos])
				p.pos++
				return body, nil
			}
		case '"':
			p.pos++
			for !p.eof() && p.s[p.pos] != '"' {
				if p.s[p.pos] == '\\' && p.pos+1 < len(p.s) {
					p.pos += 2
					continue
				}
				p.pos++
			}
		}
		p.pos++
	}
	return "", fmt.Errorf("unclosed '{' block in elio kernel")
}

func (p *elioParser) parseStruct() (elioStruct, error) {
	var st elioStruct
	st.name = p.readIdent()
	if st.name == "" {
		return st, fmt.Errorf("expected struct name in elio kernel")
	}
	body, err := p.readBracedBlock()
	if err != nil {
		return st, err
	}
	for _, part := range strings.Split(body, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		colon := strings.IndexByte(part, ':')
		if colon < 0 {
			return st, fmt.Errorf("expected field: type in elio struct %s, got %q", st.name, part)
		}
		st.fields = append(st.fields, elioField{
			name: strings.TrimSpace(part[:colon]),
			typ:  strings.TrimSpace(part[colon+1:]),
		})
	}
	return st, nil
}

func (p *elioParser) parseAttributes() (elioAttrSet, error) {
	var res elioAttrSet
	res.workgroup = [3]uint32{1, 1, 1}
	seenGroup := false
	seenBind := false
	for {
		p.skipWSAndComments()
		if p.eof() || p.s[p.pos] != '@' {
			break
		}
		p.pos++
		attr := p.readIdent()
		args := p.readOptionalParens()
		switch attr {
		case "group":
			v, err := strconv.Atoi(strings.TrimSpace(args))
			if err != nil || v < 0 {
				return res, fmt.Errorf("invalid @group(%s) index", args)
			}
			seenGroup = true
			res.group = v
		case "binding":
			v, err := strconv.Atoi(strings.TrimSpace(args))
			if err != nil || v < 0 {
				return res, fmt.Errorf("invalid @binding(%s) index", args)
			}
			seenBind = true
			res.binding = v
		case "workgroup", "workgroup_size":
			parts := strings.Split(args, ",")
			if len(parts) < 1 || len(parts) > 3 {
				return res, fmt.Errorf("@workgroup requires 1..3 positive dimensions, got %q", args)
			}
			wg := [3]uint32{1, 1, 1}
			for i, pt := range parts {
				s := strings.TrimSpace(pt)
				v, err := strconv.ParseUint(s, 10, 64)
				if err != nil || v == 0 || v > math.MaxUint32 {
					return res, fmt.Errorf("invalid @workgroup dimension %q: must be in 1..%d", s, uint64(math.MaxUint32))
				}
				wg[i] = uint32(v)
			}
			res.hasWorkgroup = true
			res.workgroup = wg
		default:
			return res, fmt.Errorf("unknown attribute @%s in elio kernel", attr)
		}
	}
	res.hasBinding = seenGroup || seenBind
	if res.hasBinding && (!seenGroup || !seenBind) {
		return res, fmt.Errorf("binding declaration must specify both @group and @binding")
	}
	return res, nil
}

func (p *elioParser) parseBindingDecl(group, binding int) (elioBinding, error) {
	b := elioBinding{group: group, binding: binding}
	p.skipWSAndComments()
	kw := p.readIdent()
	switch kw {
	case "uniform":
		b.space = "uniform"
	case "storage":
		b.space = "storage"
		next := p.peekWord()
		if next == "read" || next == "read_write" {
			b.access = p.readIdent()
		} else {
			b.access = "read"
		}
	case "var":
		// Support WGSL-style var<storage, read_write> name: type;
		p.skipWSAndComments()
		if !p.eof() && p.s[p.pos] == '<' {
			end := strings.IndexByte(p.s[p.pos:], '>')
			if end < 0 {
				return b, fmt.Errorf("unclosed var<...> qualifier in elio binding")
			}
			qual := p.s[p.pos+1 : p.pos+end]
			p.pos += end + 1
			parts := strings.Split(qual, ",")
			b.space = strings.TrimSpace(parts[0])
			if len(parts) > 1 {
				b.access = strings.TrimSpace(parts[1])
			}
		}
	default:
		return b, fmt.Errorf("expected 'uniform' or 'storage' after @group/@binding, got %q", kw)
	}
	b.name = p.readIdent()
	if b.name == "" {
		return b, fmt.Errorf("expected binding name for @group(%d) @binding(%d)", group, binding)
	}
	p.skipWSAndComments()
	if p.eof() || p.s[p.pos] != ':' {
		return b, fmt.Errorf("expected ':' after binding name %s", b.name)
	}
	p.pos++
	p.skipWSAndComments()
	tStart := p.pos
	for !p.eof() && p.s[p.pos] != ';' && p.s[p.pos] != '\n' {
		p.pos++
	}
	b.typ = strings.TrimSpace(p.s[tStart:p.pos])
	if !p.eof() && p.s[p.pos] == ';' {
		p.pos++
	}
	if b.typ == "" {
		return b, fmt.Errorf("missing type for binding %s", b.name)
	}
	return b, nil
}

func parseElioKernelParams(s string) []elioField {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []elioField
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		colon := strings.IndexByte(part, ':')
		if colon > 0 {
			out = append(out, elioField{
				name: strings.TrimSpace(part[:colon]),
				typ:  strings.TrimSpace(part[colon+1:]),
			})
		}
	}
	return out
}

func analyzeElioGather(spec *elioKernelSpec) {
	var reasons []string
	var outputs []string
	for _, b := range spec.bindings {
		if b.space == "storage" && b.access == "read_write" {
			outputs = append(outputs, b.name)
		}
		if strings.Contains(b.typ, "atomic_") {
			reasons = append(reasons, fmt.Sprintf("binding %s uses atomic type %s", b.name, b.typ))
		}
	}
	if len(outputs) == 0 {
		reasons = append(reasons, "kernel declares no storage read_write output binding")
	} else if len(outputs) > 1 {
		reasons = append(reasons, fmt.Sprintf("kernel writes %d read_write buffers (%s); WebGL2 gather requires single output", len(outputs), strings.Join(outputs, ", ")))
	}

	// Strip // line comments and /* ... */ block comments before scanning so comment words don't trigger false positives.
	var stripped strings.Builder
	for i := 0; i < len(spec.body); {
		if i+1 < len(spec.body) && spec.body[i] == '/' && spec.body[i+1] == '/' {
			for i < len(spec.body) && spec.body[i] != '\n' {
				i++
			}
			continue
		}
		if i+1 < len(spec.body) && spec.body[i] == '/' && spec.body[i+1] == '*' {
			i += 2
			for i+1 < len(spec.body) && !(spec.body[i] == '*' && spec.body[i+1] == '/') {
				if spec.body[i] == '\n' {
					stripped.WriteByte('\n')
				}
				i++
			}
			if i+1 < len(spec.body) {
				i += 2
			} else {
				i = len(spec.body)
			}
			continue
		}
		stripped.WriteByte(spec.body[i])
		i++
	}
	body := stripped.String()
	for _, tok := range []string{"atomicAdd(", "atomicSub(", "atomicMin(", "atomicMax(", "atomicExchange(", "atomicCompareExchangeWeak("} {
		if strings.Contains(body, tok) {
			reasons = append(reasons, "uses atomic operation "+strings.TrimSuffix(tok, "("))
			break
		}
	}
	hasBarrier := strings.Contains(body, "workgroupBarrier(") || strings.Contains(body, "storageBarrier(") || strings.Contains(body, "barrier(")
	if !hasBarrier {
		for _, ln := range strings.Split(body, "\n") {
			t := strings.TrimSpace(ln)
			if t == "barrier;" || t == "barrier" {
				hasBarrier = true
				break
			}
		}
	}
	if hasBarrier {
		reasons = append(reasons, "uses workgroup synchronization barrier")
	}
	if strings.Contains(body, "workgroup<") || strings.Contains(body, "var<workgroup>") {
		reasons = append(reasons, "uses workgroup shared memory")
	}

	// Detect invocation-local index names (gid.x, gid.y, let idx = gid.x) vs scatter writes out[slot] = ...
	localIdxVars := map[string]bool{"gid": true, "gid.x": true, "gid.y": true, "gid.z": true}
	gidParam := "gid"
	for _, p := range spec.params {
		if strings.Contains(p.typ, "global_invocation_id") {
			gidParam = p.name
			localIdxVars[gidParam] = true
			localIdxVars[gidParam+".x"] = true
			localIdxVars[gidParam+".y"] = true
			localIdxVars[gidParam+".z"] = true
		}
	}
	lines := strings.Split(body, "\n")
	for _, ln := range lines {
		l := strings.TrimSpace(ln)
		if strings.HasPrefix(l, "let ") || strings.HasPrefix(l, "var ") {
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(l, "let "), "var "))
			if eq := strings.IndexByte(rest, '='); eq > 0 {
				lhs := strings.TrimSpace(rest[:eq])
				if colon := strings.IndexByte(lhs, ':'); colon > 0 {
					lhs = strings.TrimSpace(lhs[:colon])
				}
				rhs := strings.TrimSpace(strings.TrimSuffix(rest[eq+1:], ";"))
				// Restrict to direct aliases of gid / gid.x / gid.y / gid.z (no arithmetic/indexing).
				if localIdxVars[rhs] {
					localIdxVars[lhs] = true
				}
			}
		}
	}

	// Check LHS slice writes to outputs: out[slot] = ..., out[slot] += ..., out[slot].x = ...
	isIdentByte := func(c byte) bool {
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
	}
	if len(outputs) == 1 {
		outName := outputs[0]
		pat := outName + "["
		for _, ln := range lines {
			l := strings.TrimSpace(ln)
			if strings.HasPrefix(l, "let ") || strings.HasPrefix(l, "var ") {
				continue
			}
			// Find assignment operators (=, +=, -=, *=, /=) while skipping ==, !=, <=, >=
			eqIdx := -1
			for i := 0; i < len(l); i++ {
				if l[i] != '=' {
					continue
				}
				if i+1 < len(l) && l[i+1] == '=' {
					i++
					continue
				}
				if i > 0 && (l[i-1] == '!' || l[i-1] == '<' || l[i-1] == '>') {
					continue
				}
				eqIdx = i
				break
			}
			if eqIdx <= 0 {
				continue
			}
			lhs := strings.TrimSpace(l[:eqIdx])
			// Strip compound assign operator char (+, -, *, /, &, |, ^) if present.
			if len(lhs) > 0 && strings.ContainsRune("+-*/&|^", rune(lhs[len(lhs)-1])) {
				lhs = strings.TrimSpace(lhs[:len(lhs)-1])
			}
			// Match outName[...] with a word boundary before outName.
			searchStart := 0
			for {
				rel := strings.Index(lhs[searchStart:], pat)
				if rel < 0 {
					break
				}
				pos := searchStart + rel
				if pos > 0 && isIdentByte(lhs[pos-1]) {
					searchStart = pos + len(pat)
					continue
				}
				rest := lhs[pos+len(pat):]
				depth := 1
				end := -1
				for i := 0; i < len(rest); i++ {
					if rest[i] == '[' {
						depth++
					} else if rest[i] == ']' {
						depth--
						if depth == 0 {
							end = i
							break
						}
					}
				}
				if end > 0 {
					idxExpr := strings.TrimSpace(rest[:end])
					if strings.Contains(idxExpr, "[") || !localIdxVars[idxExpr] {
						reasons = append(reasons, fmt.Sprintf("scatter write %s[%s] does not index directly by %s", outName, idxExpr, gidParam))
					}
				}
				searchStart = pos + len(pat)
			}
		}
	}

	if len(reasons) == 0 {
		spec.gatherOK = true
		spec.gatherReasons = []string{"single storage output, no atomics/barriers, invocation-local indexing"}
	} else {
		spec.gatherOK = false
		spec.gatherReasons = reasons
	}
}

// --- Multi-target Compute Emitters (WGSL, GLSL Compute, Metal Compute) ---

func elioTypeToWGSL(typ string) string {
	t := strings.TrimSpace(typ)
	if strings.HasPrefix(t, "[]") {
		return "array<" + elioTypeToWGSL(t[2:]) + ">"
	}
	if strings.HasPrefix(t, "[") {
		if rb := strings.IndexByte(t, ']'); rb > 1 {
			n := t[1:rb]
			return fmt.Sprintf("array<%s, %s>", elioTypeToWGSL(t[rb+1:]), n)
		}
	}
	switch t {
	case "f32", "i32", "u32", "bool":
		return t
	case "atomic_u32":
		return "atomic<u32>"
	case "atomic_i32":
		return "atomic<i32>"
	case "vec2":
		return "vec2<f32>"
	case "vec3":
		return "vec3<f32>"
	case "vec4":
		return "vec4<f32>"
	case "vec2u":
		return "vec2<u32>"
	case "vec3u":
		return "vec3<u32>"
	case "vec4u":
		return "vec4<u32>"
	case "mat3":
		return "mat3x3<f32>"
	case "mat4":
		return "mat4x4<f32>"
	default:
		return t
	}
}

func elioTypeToGLSL(typ string) string {
	t := strings.TrimSpace(typ)
	if strings.HasPrefix(t, "[]") {
		return elioTypeToGLSL(t[2:]) + "[]"
	}
	if strings.HasPrefix(t, "[") {
		if rb := strings.IndexByte(t, ']'); rb > 1 {
			n := t[1:rb]
			return fmt.Sprintf("%s[%s]", elioTypeToGLSL(t[rb+1:]), n)
		}
	}
	switch t {
	case "f32":
		return "float"
	case "i32":
		return "int"
	case "u32", "atomic_u32":
		return "uint"
	case "atomic_i32":
		return "int"
	case "vec2", "vec3", "vec4", "mat3", "mat4", "bool":
		return t
	case "vec2u":
		return "uvec2"
	case "vec3u":
		return "uvec3"
	case "vec4u":
		return "uvec4"
	default:
		return t
	}
}

func elioTypeToMetal(typ string) string {
	t := strings.TrimSpace(typ)
	if strings.HasPrefix(t, "[]") {
		return elioTypeToMetal(t[2:]) + "*"
	}
	switch t {
	case "f32":
		return "float"
	case "i32":
		return "int"
	case "u32", "atomic_u32":
		return "uint"
	case "vec2":
		return "float2"
	case "vec3":
		return "float3"
	case "vec4":
		return "float4"
	case "mat3":
		return "float3x3"
	case "mat4":
		return "float4x4"
	default:
		return t
	}
}

func emitElioWGSL(s *elioKernelSpec) string {
	var b strings.Builder
	for _, c := range s.consts {
		if !strings.HasSuffix(c, ";") {
			c += ";"
		}
		fmt.Fprintf(&b, "%s\n", c)
	}
	if len(s.consts) > 0 {
		b.WriteByte('\n')
	}
	for _, st := range s.structs {
		fmt.Fprintf(&b, "struct %s {\n", st.name)
		for _, f := range st.fields {
			fmt.Fprintf(&b, "\t%s : %s,\n", f.name, elioTypeToWGSL(f.typ))
		}
		b.WriteString("};\n\n")
	}
	for _, bi := range s.bindings {
		if bi.space == "uniform" {
			fmt.Fprintf(&b, "@group(%d) @binding(%d) var<uniform> %s : %s;\n", bi.group, bi.binding, bi.name, elioTypeToWGSL(bi.typ))
		} else {
			acc := bi.access
			if acc == "" {
				acc = "read"
			}
			fmt.Fprintf(&b, "@group(%d) @binding(%d) var<storage, %s> %s : %s;\n", bi.group, bi.binding, acc, bi.name, elioTypeToWGSL(bi.typ))
		}
	}
	b.WriteByte('\n')
	var wgParams []string
	for _, p := range s.params {
		builtin := "global_invocation_id"
		if strings.Contains(p.typ, "local_invocation_id") {
			builtin = "local_invocation_id"
		} else if strings.Contains(p.typ, "workgroup_id") {
			builtin = "workgroup_id"
		}
		wgParams = append(wgParams, fmt.Sprintf("@builtin(%s) %s : vec3<u32>", builtin, p.name))
	}
	fmt.Fprintf(&b, "@compute @workgroup_size(%d, %d, %d)\nfn %s(%s) {\n", s.workgroup[0], s.workgroup[1], s.workgroup[2], s.name, strings.Join(wgParams, ", "))
	for _, ln := range strings.Split(s.body, "\n") {
		l := strings.TrimSpace(ln)
		if l == "" {
			continue
		}
		if l == "barrier;" || l == "barrier" {
			l = "workgroupBarrier();"
		}
		fmt.Fprintf(&b, "\t%s\n", l)
	}
	b.WriteString("}\n")
	return b.String()
}

func emitElioGLSL(s *elioKernelSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#version 450\nlayout(local_size_x = %d, local_size_y = %d, local_size_z = %d) in;\n\n", s.workgroup[0], s.workgroup[1], s.workgroup[2])
	for _, c := range s.consts {
		fmt.Fprintf(&b, "%s\n", rewriteElioConst(c, elioTypeToGLSL))
	}
	if len(s.consts) > 0 {
		b.WriteByte('\n')
	}
	for _, st := range s.structs {
		fmt.Fprintf(&b, "struct %s {\n", st.name)
		for _, f := range st.fields {
			fmt.Fprintf(&b, "\t%s %s;\n", elioTypeToGLSL(f.typ), f.name)
		}
		b.WriteString("};\n\n")
	}
	for _, bi := range s.bindings {
		qual := "readonly"
		if bi.access == "read_write" {
			qual = ""
		}
		if bi.space == "uniform" {
			fmt.Fprintf(&b, "layout(std140, set = %d, binding = %d) uniform _UBO_%s { %s %s; };\n", bi.group, bi.binding, bi.name, elioTypeToGLSL(bi.typ), bi.name)
		} else {
			fmt.Fprintf(&b, "layout(std430, set = %d, binding = %d) %s buffer _SSBO_%s { %s %s; };\n", bi.group, bi.binding, qual, bi.name, elioTypeToGLSL(bi.typ), bi.name)
		}
	}
	b.WriteString("\nvoid main() {\n")
	gidParam := "gid"
	for _, p := range s.params {
		switch p.typ {
		case "global_invocation_id":
			gidParam = p.name
			fmt.Fprintf(&b, "\tuvec3 %s = gl_GlobalInvocationID;\n", p.name)
		case "local_invocation_id":
			fmt.Fprintf(&b, "\tuvec3 %s = gl_LocalInvocationID;\n", p.name)
		case "workgroup_id":
			fmt.Fprintf(&b, "\tuvec3 %s = gl_WorkGroupID;\n", p.name)
		}
	}
	varTypes := make(map[string]string)
	for _, bi := range s.bindings {
		varTypes[bi.name] = elioTypeToGLSL(bi.typ)
	}
	for _, ln := range strings.Split(s.body, "\n") {
		l := strings.TrimSpace(ln)
		if l == "" {
			continue
		}
		if l == "barrier;" || l == "barrier" {
			l = "barrier();"
		}
		l = rewriteElioLineForGLSL(l, gidParam, varTypes)
		fmt.Fprintf(&b, "\t%s\n", l)
	}
	b.WriteString("}\n")
	return b.String()
}

func rewriteElioLineForGLSL(line, gidParam string, varTypes map[string]string) string {
	// Handle for (var p: i32 = 0; ...)
	if strings.HasPrefix(line, "for") {
		for _, kw := range []string{"var ", "let "} {
			if idx := strings.Index(line, kw); idx >= 0 {
				after := line[idx+len(kw):]
				if colon := strings.IndexByte(after, ':'); colon > 0 {
					eq := strings.IndexByte(after, '=')
					if eq > colon {
						name := strings.TrimSpace(after[:colon])
						typStr := elioTypeToGLSL(strings.TrimSpace(after[colon+1 : eq]))
						return line[:idx] + typStr + " " + name + " " + after[eq:]
					}
				}
			}
		}
		return line
	}
	isLet := strings.HasPrefix(line, "let ")
	isVar := strings.HasPrefix(line, "var ")
	if !isLet && !isVar {
		return line
	}
	rest := strings.TrimSpace(line[4:])
	eq := strings.IndexByte(rest, '=')
	if eq <= 0 {
		return line
	}
	lhs := strings.TrimSpace(rest[:eq])
	rhs := strings.TrimSpace(rest[eq+1:])
	glslType := ""
	name := lhs
	if colon := strings.IndexByte(lhs, ':'); colon > 0 {
		name = strings.TrimSpace(lhs[:colon])
		glslType = elioTypeToGLSL(strings.TrimSpace(lhs[colon+1:]))
	} else {
		glslType = inferElioGLSLType(rhs, gidParam, varTypes)
	}
	varTypes[name] = glslType
	return glslType + " " + name + " = " + rhs
}

func inferElioGLSLType(rhs, gidParam string, varTypes map[string]string) string {
	clean := strings.TrimSuffix(strings.TrimSpace(rhs), ";")
	switch {
	case strings.HasPrefix(clean, "vec2("):
		return "vec2"
	case strings.HasPrefix(clean, "vec3("):
		return "vec3"
	case strings.HasPrefix(clean, "vec4("):
		return "vec4"
	case strings.HasPrefix(clean, "mat3("):
		return "mat3"
	case strings.HasPrefix(clean, "mat4("):
		return "mat4"
	case clean == "true" || clean == "false":
		return "bool"
	case strings.HasSuffix(clean, ".xyz"):
		return "vec3"
	case strings.HasSuffix(clean, ".xy"):
		return "vec2"
	case strings.HasSuffix(clean, ".xyzw"):
		return "vec4"
	case strings.Contains(clean, gidParam+".") || clean == gidParam || strings.Contains(clean, "arrayLength(") || strings.Contains(clean, "atomicAdd("):
		return "uint"
	}
	// Check typed variable/buffer subscript lookups: src[i] -> base element type
	if lb := strings.IndexByte(clean, '['); lb > 0 {
		base := strings.TrimSpace(clean[:lb])
		if bt, ok := varTypes[base]; ok && strings.HasSuffix(bt, "[]") {
			return strings.TrimSuffix(bt, "[]")
		}
	}
	for _, op := range []string{"u ", "u;", "u)"} {
		if strings.Contains(clean, op) || strings.HasSuffix(clean, "u") {
			return "uint"
		}
	}
	if _, err := strconv.Atoi(clean); err == nil {
		return "int"
	}
	return "float"
}

// ExtractElioTarget compiles every elio`...` kernel in source to the given
// target language ("wgsl", "glsl", or "metal").
func ExtractElioTarget(source []byte, target string) (string, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return "", err
	}
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		return "", err
	}
	defer tree.Release()
	root := tree.RootNode()
	var kernels []*gotreesitter.Node
	var collect func(n *gotreesitter.Node)
	collect = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "elio_kernel" {
			kernels = append(kernels, n)
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collect(n.NamedChild(i))
		}
	}
	collect(root)
	if len(kernels) == 0 {
		return "", fmt.Errorf("no elio`...` kernels found")
	}
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		t = "wgsl"
	}
	var out []string
	for _, kn := range kernels {
		inner, err := extractElioBody(string(source[kn.StartByte():kn.EndByte()]))
		if err != nil {
			return "", err
		}
		spec, err := parseElioSource(inner)
		if err != nil {
			return "", err
		}
		switch t {
		case "wgsl":
			out = append(out, emitElioWGSL(spec))
		case "glsl":
			out = append(out, emitElioGLSL(spec))
		case "metal":
			out = append(out, emitElioMetal(spec))
		default:
			return "", fmt.Errorf("unknown elio target %q (expected wgsl, glsl, or metal)", target)
		}
	}
	return strings.Join(out, "\n"), nil
}

func rewriteElioConst(raw string, typeFn func(string) string) string {
	s := strings.TrimSuffix(strings.TrimSpace(raw), ";")
	if !strings.HasPrefix(s, "const ") {
		return s + ";"
	}
	rest := strings.TrimSpace(strings.TrimPrefix(s, "const "))
	eq := strings.IndexByte(rest, '=')
	if eq <= 0 {
		return s + ";"
	}
	lhs := strings.TrimSpace(rest[:eq])
	rhs := strings.TrimSpace(rest[eq+1:])
	if colon := strings.IndexByte(lhs, ':'); colon > 0 {
		name := strings.TrimSpace(lhs[:colon])
		typ := typeFn(strings.TrimSpace(lhs[colon+1:]))
		return "const " + typ + " " + name + " = " + rhs + ";"
	}
	typ := "float"
	if rhs == "true" || rhs == "false" {
		typ = "bool"
	} else if strings.HasSuffix(rhs, "u") {
		typ = "uint"
	} else if _, err := strconv.Atoi(rhs); err == nil {
		typ = "int"
	}
	return "const " + typ + " " + lhs + " = " + rhs + ";"
}

func rewriteElioLineForMetal(line string) string {
	if strings.HasPrefix(line, "for") {
		for _, kw := range []string{"var ", "let "} {
			if idx := strings.Index(line, kw); idx >= 0 {
				after := line[idx+len(kw):]
				if colon := strings.IndexByte(after, ':'); colon > 0 {
					eq := strings.IndexByte(after, '=')
					if eq > colon {
						name := strings.TrimSpace(after[:colon])
						typStr := elioTypeToMetal(strings.TrimSpace(after[colon+1 : eq]))
						return line[:idx] + typStr + " " + name + " " + after[eq:]
					}
				}
				return line[:idx] + "auto " + after
			}
		}
		return line
	}
	isLet := strings.HasPrefix(line, "let ")
	isVar := strings.HasPrefix(line, "var ")
	if !isLet && !isVar {
		return line
	}
	rest := strings.TrimSpace(line[4:])
	eq := strings.IndexByte(rest, '=')
	if eq <= 0 {
		return line
	}
	lhs := strings.TrimSpace(rest[:eq])
	rhs := strings.TrimSpace(rest[eq+1:])
	if colon := strings.IndexByte(lhs, ':'); colon > 0 {
		name := strings.TrimSpace(lhs[:colon])
		typStr := elioTypeToMetal(strings.TrimSpace(lhs[colon+1:]))
		return typStr + " " + name + " = " + rhs
	}
	return "auto " + lhs + " = " + rhs
}

func emitElioMetal(s *elioKernelSpec) string {
	var b strings.Builder
	b.WriteString("#include <metal_stdlib>\nusing namespace metal;\n\n")
	for _, c := range s.consts {
		fmt.Fprintf(&b, "%s\n", rewriteElioConst(c, elioTypeToMetal))
	}
	if len(s.consts) > 0 {
		b.WriteByte('\n')
	}
	for _, st := range s.structs {
		fmt.Fprintf(&b, "struct %s {\n", st.name)
		for _, f := range st.fields {
			fmt.Fprintf(&b, "\t%s %s;\n", elioTypeToMetal(f.typ), f.name)
		}
		b.WriteString("};\n\n")
	}
	var mParams []string
	for idx, bi := range s.bindings {
		if bi.space == "uniform" {
			mParams = append(mParams, fmt.Sprintf("constant %s& %s [[buffer(%d)]]", elioTypeToMetal(bi.typ), bi.name, idx))
		} else if bi.access == "read_write" {
			mParams = append(mParams, fmt.Sprintf("device %s %s [[buffer(%d)]]", elioTypeToMetal(bi.typ), bi.name, idx))
		} else {
			mParams = append(mParams, fmt.Sprintf("const device %s %s [[buffer(%d)]]", elioTypeToMetal(bi.typ), bi.name, idx))
		}
	}
	for _, p := range s.params {
		attr := "thread_position_in_grid"
		if strings.Contains(p.typ, "local_invocation_id") {
			attr = "thread_position_in_threadgroup"
		} else if strings.Contains(p.typ, "workgroup_id") {
			attr = "threadgroup_position_in_grid"
		}
		mParams = append(mParams, fmt.Sprintf("uint3 %s [[%s]]", p.name, attr))
	}
	fmt.Fprintf(&b, "kernel void %s(%s) {\n", s.name, strings.Join(mParams, ", "))
	for _, ln := range strings.Split(s.body, "\n") {
		l := strings.TrimSpace(ln)
		if l == "" {
			continue
		}
		if l == "barrier;" || l == "barrier" {
			l = "threadgroup_barrier(mem_flags::mem_threadgroup);"
		} else {
			l = rewriteElioLineForMetal(l)
		}
		fmt.Fprintf(&b, "\t%s\n", l)
	}
	b.WriteString("}\n")
	return b.String()
}

func (t *fwTranspiler) emitElioKernel(n *gotreesitter.Node) string {
	raw := t.text(n)
	inner, err := extractElioBody(raw)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}
	spec, err := parseElioSource(inner)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: elio error: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}

	wgsl := emitElioWGSL(spec)
	glsl := emitElioGLSL(spec)
	metal := emitElioMetal(spec)

	t.needsElioHelper = true

	var bindEntries []string
	for _, bi := range spec.bindings {
		bindEntries = append(bindEntries, fmt.Sprintf("{Group: %d, Binding: %d, Space: %s, Access: %s, Name: %s, Type: %s}",
			bi.group, bi.binding, strconv.Quote(bi.space), strconv.Quote(bi.access), strconv.Quote(bi.name), strconv.Quote(bi.typ)))
	}
	var reasonEntries []string
	for _, r := range spec.gatherReasons {
		reasonEntries = append(reasonEntries, strconv.Quote(r))
	}
	return fmt.Sprintf("&_fwElioKernel{Name: %s, Workgroup: [3]uint32{%d, %d, %d}, Bindings: []_fwElioBinding{%s}, GatherEligible: %v, GatherReasons: []string{%s}, WGSL: %s, GLSL: %s, Metal: %s}",
		strconv.Quote(spec.name),
		spec.workgroup[0], spec.workgroup[1], spec.workgroup[2],
		strings.Join(bindEntries, ", "),
		spec.gatherOK,
		strings.Join(reasonEntries, ", "),
		strconv.Quote(wgsl), strconv.Quote(glsl), strconv.Quote(metal),
	)
}

// --- LSP Hover Preview ---

// FormatElioHover produces a Markdown hover card showing workgroup size, bindings,
// Gather/WebGL2 eligibility, and WGSL compute preview.
func FormatElioHover(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if node == nil {
		return ""
	}
	raw := string(src[node.StartByte():node.EndByte()])
	inner, err := extractElioBody(raw)
	if err != nil {
		return fmt.Sprintf("### Elio Kernel Error\n\n`%v`", err)
	}
	spec, err := parseElioSource(inner)
	if err != nil {
		return fmt.Sprintf("### Elio Kernel Error\n\n`%v`", err)
	}
	var b strings.Builder
	gatherBadge := "Compute-only (WebGPU / Vulkan / Metal)"
	if spec.gatherOK {
		gatherBadge = "Gather-Eligible (WebGL2 Fragment Fallback Supported)"
	}
	fmt.Fprintf(&b, "### Elio Compute Kernel `%s`\n\n", spec.name)
	fmt.Fprintf(&b, "- **Workgroup Size:** `@workgroup(%d, %d, %d)`\n", spec.workgroup[0], spec.workgroup[1], spec.workgroup[2])
	fmt.Fprintf(&b, "- **Fallback Tier:** %s\n", gatherBadge)
	for _, r := range spec.gatherReasons {
		fmt.Fprintf(&b, "  - %s\n", r)
	}
	b.WriteByte('\n')
	if len(spec.bindings) > 0 {
		b.WriteString("| Group | Binding | Space | Access | Name | Type |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, bi := range spec.bindings {
			acc := bi.access
			if acc == "" {
				acc = "-"
			}
			fmt.Fprintf(&b, "| %d | %d | `%s` | `%s` | `%s` | `%s` |\n", bi.group, bi.binding, bi.space, acc, bi.name, bi.typ)
		}
		b.WriteByte('\n')
	}
	b.WriteString("**WGSL Preview:**\n```wgsl\n")
	b.WriteString(strings.TrimSpace(emitElioWGSL(spec)))
	b.WriteString("\n```\n")
	return b.String()
}
