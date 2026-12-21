package ferrouswheel

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/odvcencio/gotreesitter"
)

func fwSelenaShaderPointerType() Type {
	return &PointerType{Elem: &NamedType{Name: "_fwSelenaShader"}}
}

type selenaParam struct {
	name          string
	typ           string
	defaultVal    string
	defaultFloats []float32
	offset        int
	size          int
	align         int
	isSampler     bool
}

type selenaFn struct {
	name       string
	params     string
	returnType string
	body       string
}

type selenaMaterial struct {
	name        string
	extends     string
	params      []selenaParam
	funcs       []selenaFn
	surfaceArg  string
	surfaceBody string
	vertexArg   string
	vertexBody  string
	uniformSize int
}

type selenaUnit struct {
	materials []selenaMaterial
	primary   selenaMaterial
}

func extractSelenaBody(raw string) (string, error) {
	if strings.HasPrefix(raw, "selena`") && strings.HasSuffix(raw, "`") && len(raw) >= 8 {
		return raw[7 : len(raw)-1], nil
	}
	return "", fmt.Errorf("invalid selena shader literal")
}

func selenaTypeLayout(typ string) (size, align int, isSampler bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "float", "f32", "int", "i32", "uint", "u32", "bool":
		return 4, 4, false, true
	case "vec2", "float2", "f32x2", "vec2<f32>":
		return 8, 8, false, true
	case "vec3", "float3", "f32x3", "vec3<f32>":
		return 12, 16, false, true
	case "vec4", "float4", "f32x4", "vec4<f32>", "color":
		return 16, 16, false, true
	case "mat3", "float3x3", "mat3x3<f32>":
		return 48, 16, false, true
	case "mat4", "float4x4", "mat4x4<f32>":
		return 64, 16, false, true
	case "sampler2d", "texture2d", "sampler":
		return 0, 0, true, true
	default:
		// Allow user struct types (PascalCase) with default vec4 alignment (16 bytes)
		trimmed := strings.TrimSpace(typ)
		if len(trimmed) > 0 && unicode.IsUpper(rune(trimmed[0])) && isValidSelenaIdent(trimmed) {
			return 16, 16, false, true
		}
		return 0, 0, false, false
	}
}

func isValidSelenaIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 && !unicode.IsLetter(r) && r != '_' {
			return false
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func parseSelenaSource(src string) (*selenaUnit, error) {
	p := &selenaParser{s: src}
	var mats []selenaMaterial
	matByName := make(map[string]selenaMaterial)

	for {
		p.skipWSAndComments()
		if p.eof() {
			break
		}
		if p.consumeKeyword("material") {
			mat, err := p.parseMaterial()
			if err != nil {
				return nil, err
			}
			// Inherit parent params/methods when extends is specified
			if mat.extends != "" {
				base, ok := matByName[mat.extends]
				if !ok {
					return nil, fmt.Errorf("material %s extends unknown material %q", mat.name, mat.extends)
				}
				var merged []selenaParam
				idxByName := make(map[string]int)
				for _, bp := range base.params {
					idxByName[bp.name] = len(merged)
					merged = append(merged, bp)
				}
				for _, cp := range mat.params {
					if idx, exists := idxByName[cp.name]; exists {
						// Child param declaration overrides parent default/metadata.
						merged[idx] = cp
					} else {
						idxByName[cp.name] = len(merged)
						merged = append(merged, cp)
					}
				}
				mat.params = merged
				// Inherit base helper functions not redefined on child
				if len(base.funcs) > 0 {
					childFns := make(map[string]bool, len(mat.funcs))
					for _, fn := range mat.funcs {
						childFns[fn.name] = true
					}
					var mergedFns []selenaFn
					for _, bfn := range base.funcs {
						if !childFns[bfn.name] {
							mergedFns = append(mergedFns, bfn)
						}
					}
					mat.funcs = append(mergedFns, mat.funcs...)
				}
				if mat.surfaceBody == "" && base.surfaceBody != "" {
					mat.surfaceArg = base.surfaceArg
					mat.surfaceBody = base.surfaceBody
				} else if base.surfaceBody != "" && strings.Contains(mat.surfaceBody, "super.surface(") {
					applySelenaSuperSurface(&mat, base)
				}
				if mat.vertexBody == "" && base.vertexBody != "" {
					mat.vertexArg = base.vertexArg
					mat.vertexBody = base.vertexBody
				}
			}
			computeSelenaStd140(&mat)
			mats = append(mats, mat)
			matByName[mat.name] = mat
			continue
		}
		tok := p.peekWord()
		if tok == "" {
			return nil, fmt.Errorf("unexpected token %q in selena shader", p.s[p.pos])
		}
		return nil, fmt.Errorf("expected 'material' declaration in selena shader, got %q", tok)
	}
	if len(mats) == 0 {
		return nil, fmt.Errorf("selena shader block must define at least one material")
	}
	return &selenaUnit{
		materials: mats,
		primary:   mats[len(mats)-1],
	}, nil
}

func computeSelenaStd140(m *selenaMaterial) {
	offset := 0
	hasUniforms := false
	for i := range m.params {
		if m.params[i].isSampler {
			continue
		}
		hasUniforms = true
		align := m.params[i].align
		if align > 0 {
			offset = (offset + align - 1) &^ (align - 1)
		}
		m.params[i].offset = offset
		offset += m.params[i].size
	}
	if hasUniforms {
		m.uniformSize = (offset + 15) &^ 15
		if m.uniformSize == 0 {
			m.uniformSize = 16
		}
	}
}

type selenaParser struct {
	s   string
	pos int
}

func (p *selenaParser) eof() bool {
	return p.pos >= len(p.s)
}

func (p *selenaParser) skipWSAndComments() {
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

func (p *selenaParser) peekWord() string {
	p.skipWSAndComments()
	i := p.pos
	for i < len(p.s) && (unicode.IsLetter(rune(p.s[i])) || unicode.IsDigit(rune(p.s[i])) || p.s[i] == '_') {
		i++
	}
	return p.s[p.pos:i]
}

func (p *selenaParser) readIdent() string {
	w := p.peekWord()
	p.pos += len(w)
	return w
}

func (p *selenaParser) consumeKeyword(kw string) bool {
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

func (p *selenaParser) expectChar(c byte) error {
	p.skipWSAndComments()
	if p.eof() || p.s[p.pos] != c {
		return fmt.Errorf("expected %q in selena shader", c)
	}
	p.pos++
	return nil
}

func (p *selenaParser) readBracedBlock() (string, error) {
	p.skipWSAndComments()
	if p.eof() || p.s[p.pos] != '{' {
		return "", fmt.Errorf("expected '{' block in selena shader")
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
	return "", fmt.Errorf("unclosed '{' block in selena shader")
}

func (p *selenaParser) parseMaterial() (selenaMaterial, error) {
	var mat selenaMaterial
	mat.name = p.readIdent()
	if mat.name == "" {
		return mat, fmt.Errorf("expected material name in selena shader")
	}
	if p.consumeKeyword("extends") {
		mat.extends = p.readIdent()
		if mat.extends == "" {
			return mat, fmt.Errorf("expected base material name after 'extends'")
		}
	}
	if err := p.expectChar('{'); err != nil {
		return mat, err
	}
	seenParams := make(map[string]bool)
	for {
		p.skipWSAndComments()
		if p.eof() {
			return mat, fmt.Errorf("unclosed material %s block", mat.name)
		}
		if p.s[p.pos] == '}' {
			p.pos++
			break
		}
		kw := p.peekWord()
		switch kw {
		case "param":
			p.readIdent()
			pname := p.readIdent()
			if pname == "" {
				return mat, fmt.Errorf("expected parameter name in material %s", mat.name)
			}
			if seenParams[pname] {
				return mat, fmt.Errorf("duplicate param %q in material %s", pname, mat.name)
			}
			seenParams[pname] = true
			if err := p.expectChar(':'); err != nil {
				return mat, err
			}
			p.skipWSAndComments()
			typeStart := p.pos
			for !p.eof() && p.s[p.pos] != '=' && p.s[p.pos] != '\n' && p.s[p.pos] != ';' && p.s[p.pos] != '}' && p.s[p.pos] != ' ' && p.s[p.pos] != '\t' {
				p.pos++
			}
			ptype := strings.TrimSpace(p.s[typeStart:p.pos])
			sz, al, isSamp, ok := selenaTypeLayout(ptype)
			if !ok {
				return mat, fmt.Errorf("unknown param type %q for %s in material %s", ptype, pname, mat.name)
			}
			p.skipWSAndComments()
			defVal := ""
			if !p.eof() && p.s[p.pos] == '=' {
				p.pos++
				p.skipWSAndComments()
				dStart := p.pos
				for !p.eof() && p.s[p.pos] != '\n' && p.s[p.pos] != ';' && p.s[p.pos] != '}' {
					p.pos++
				}
				defVal = strings.TrimSpace(p.s[dStart:p.pos])
			}
			if !p.eof() && p.s[p.pos] == ';' {
				p.pos++
			}
			mat.params = append(mat.params, selenaParam{
				name:          pname,
				typ:           ptype,
				defaultVal:    defVal,
				defaultFloats: parseSelenaDefaultFloats(defVal),
				size:          sz,
				align:         al,
				isSampler:     isSamp,
			})
		case "fn":
			p.readIdent()
			fnName := p.readIdent()
			if fnName == "" {
				return mat, fmt.Errorf("expected function name in material %s", mat.name)
			}
			paramsStr := p.readOptionalParens()
			retType := p.readOptionalArrowType()
			body, err := p.readBracedBlock()
			if err != nil {
				return mat, err
			}
			mat.funcs = append(mat.funcs, selenaFn{name: fnName, params: paramsStr, returnType: retType, body: body})
		case "surface":
			p.readIdent()
			mat.surfaceArg = p.readOptionalParens()
			_ = p.readOptionalArrowType()
			body, err := p.readBracedBlock()
			if err != nil {
				return mat, err
			}
			mat.surfaceBody = body
		case "vertex":
			p.readIdent()
			mat.vertexArg = p.readOptionalParens()
			_ = p.readOptionalArrowType()
			body, err := p.readBracedBlock()
			if err != nil {
				return mat, err
			}
			mat.vertexBody = body
		default:
			return mat, fmt.Errorf("unexpected member %q in material %s", kw, mat.name)
		}
	}
	return mat, nil
}

func (p *selenaParser) readOptionalParens() string {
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

func (p *selenaParser) readOptionalArrowType() string {
	p.skipWSAndComments()
	if !strings.HasPrefix(p.s[p.pos:], "->") {
		return ""
	}
	p.pos += 2
	p.skipWSAndComments()
	return p.readIdent()
}

// --- Multi-target Code Generation (WGSL, GLSL, Metal, GLES) ---

func selenaTypeToWGSL(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "float", "f32":
		return "f32"
	case "int", "i32":
		return "i32"
	case "uint", "u32":
		return "u32"
	case "bool":
		return "u32"
	case "vec2", "float2":
		return "vec2<f32>"
	case "vec3", "float3":
		return "vec3<f32>"
	case "vec4", "float4", "color":
		return "vec4<f32>"
	case "mat3", "float3x3":
		return "mat3x3<f32>"
	case "mat4", "float4x4":
		return "mat4x4<f32>"
	default:
		return typ
	}
}

func selenaTypeToGLSL(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "float", "f32":
		return "float"
	case "int", "i32":
		return "int"
	case "uint", "u32":
		return "uint"
	case "bool":
		return "bool"
	case "vec2", "float2":
		return "vec2"
	case "vec3", "float3":
		return "vec3"
	case "vec4", "float4", "color":
		return "vec4"
	case "mat3", "float3x3":
		return "mat3"
	case "mat4", "float4x4":
		return "mat4"
	default:
		return typ
	}
}

func selenaTypeToMetal(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "float", "f32":
		return "float"
	case "int", "i32":
		return "int"
	case "uint", "u32":
		return "uint"
	case "bool":
		return "bool"
	case "vec2", "float2":
		return "float2"
	case "vec3", "float3":
		return "float3"
	case "vec4", "float4", "color":
		return "float4"
	case "mat3", "float3x3":
		return "float3x3"
	case "mat4", "float4x4":
		return "float4x4"
	default:
		return typ
	}
}

func selenaTypeToMetalUniform(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "bool":
		return "uint"
	case "vec3", "float3", "f32x3", "vec3<f32>":
		return "packed_float3"
	default:
		return selenaTypeToMetal(typ)
	}
}

func formatSelenaFnParams(params, target string) string {
	trimmed := strings.TrimSpace(params)
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, pt := range parts {
		pt = strings.TrimSpace(pt)
		if pt == "" {
			continue
		}
		colon := strings.IndexByte(pt, ':')
		if colon < 0 {
			out = append(out, pt)
			continue
		}
		name := strings.TrimSpace(pt[:colon])
		typ := strings.TrimSpace(pt[colon+1:])
		switch target {
		case "wgsl":
			out = append(out, name+" : "+selenaTypeToWGSL(typ))
		case "glsl":
			out = append(out, selenaTypeToGLSL(typ)+" "+name)
		case "metal":
			out = append(out, selenaTypeToMetal(typ)+" "+name)
		default:
			out = append(out, pt)
		}
	}
	return strings.Join(out, ", ")
}

func translateSelenaBody(body string, params []selenaParam, prefix string, toWGSL, toMetal bool) string {
	lines := strings.Split(body, "\n")
	var out []string
	paramNames := make(map[string]string, len(params))
	for _, p := range params {
		paramNames[p.name] = prefix + p.name
	}
	for _, line := range lines {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		if toWGSL {
			if strings.HasPrefix(l, "let ") {
				// WGSL uses `let` without semicolon restriction, ensure trailing semicolon
			}
			l = strings.ReplaceAll(l, "color(", "vec4<f32>(")
			if !strings.HasSuffix(l, ";") && !strings.HasSuffix(l, "{") && !strings.HasSuffix(l, "}") {
				l += ";"
			}
		} else {
			if strings.HasPrefix(l, "let ") {
				l = "float " + strings.TrimPrefix(l, "let ")
				if strings.Contains(l, "vec3(") || strings.Contains(l, "normalize(") {
					l = strings.Replace(l, "float ", "vec3 ", 1)
				} else if strings.Contains(l, "vec4(") || strings.Contains(l, "color(") {
					l = strings.Replace(l, "float ", "vec4 ", 1)
				}
			}
			if toMetal {
				l = strings.ReplaceAll(l, "vec2(", "float2(")
				l = strings.ReplaceAll(l, "vec3(", "float3(")
				l = strings.ReplaceAll(l, "vec4(", "float4(")
				l = strings.ReplaceAll(l, "color(", "float4(")
				l = strings.ReplaceAll(l, "float ", "auto ")
			} else {
				l = strings.ReplaceAll(l, "color(", "vec4(")
			}
			if !strings.HasSuffix(l, ";") && !strings.HasSuffix(l, "{") && !strings.HasSuffix(l, "}") {
				l += ";"
			}
		}
		if len(paramNames) > 0 {
			l = rewriteIdentTokens(l, paramNames)
		}
		out = append(out, "\t"+l)
	}
	return strings.Join(out, "\n")
}

func emitSelenaWGSL(m selenaMaterial) string {
	var b strings.Builder
	var uniforms []selenaParam
	for _, p := range m.params {
		if !p.isSampler {
			uniforms = append(uniforms, p)
		}
	}
	if len(uniforms) > 0 {
		fmt.Fprintf(&b, "struct %sUniforms {\n", m.name)
		for _, p := range uniforms {
			fmt.Fprintf(&b, "\t%s : %s,\n", p.name, selenaTypeToWGSL(p.typ))
		}
		b.WriteString("};\n\n")
		fmt.Fprintf(&b, "@group(0) @binding(0) var<uniform> u : %sUniforms;\n\n", m.name)
	}
	for _, fn := range m.funcs {
		ret := ""
		if fn.returnType != "" {
			ret = " -> " + selenaTypeToWGSL(fn.returnType)
		}
		fmt.Fprintf(&b, "fn %s(%s)%s {\n%s\n}\n\n", fn.name, formatSelenaFnParams(fn.params, "wgsl"), ret, translateSelenaBody(fn.body, m.params, "u.", true, false))
	}
	if m.vertexBody != "" {
		fmt.Fprintf(&b, "@vertex\nfn vs_main(@builtin(vertex_index) idx : u32) -> @builtin(position) vec4<f32> {\n%s\n}\n\n",
			translateSelenaBody(m.vertexBody, m.params, "u.", true, false))
	}
	body := "return vec4<f32>(1.0, 1.0, 1.0, 1.0);"
	if m.surfaceBody != "" {
		body = translateSelenaBody(m.surfaceBody, m.params, "u.", true, false)
	}
	fmt.Fprintf(&b, "@fragment\nfn fs_main(@location(0) worldNormal : vec3<f32>) -> @location(0) vec4<f32> {\n%s\n}\n", body)
	return b.String()
}

func emitSelenaGLSL(m selenaMaterial, gles bool) string {
	var b strings.Builder
	if gles {
		b.WriteString("#version 300 es\nprecision highp float;\n\n")
	} else {
		b.WriteString("#version 450\n\n")
	}
	var uniforms []selenaParam
	for _, p := range m.params {
		if !p.isSampler {
			uniforms = append(uniforms, p)
		}
	}
	if len(uniforms) > 0 {
		if gles {
			fmt.Fprintf(&b, "layout(std140) uniform %sUniforms {\n", m.name)
		} else {
			fmt.Fprintf(&b, "layout(std140, binding = 0) uniform %sUniforms {\n", m.name)
		}
		for _, p := range uniforms {
			fmt.Fprintf(&b, "\t%s u_%s;\n", selenaTypeToGLSL(p.typ), p.name)
		}
		b.WriteString("};\n\n")
	}
	b.WriteString("in vec3 worldNormal;\nout vec4 fragColor;\n\n")
	for _, fn := range m.funcs {
		ret := selenaTypeToGLSL(fn.returnType)
		if ret == "" {
			ret = "void"
		}
		fmt.Fprintf(&b, "%s %s(%s) {\n%s\n}\n\n", ret, fn.name, formatSelenaFnParams(fn.params, "glsl"), translateSelenaBody(fn.body, m.params, "u_", false, false))
	}
	body := "\tfragColor = vec4(1.0);\n"
	if m.surfaceBody != "" {
		tr := translateSelenaBody(m.surfaceBody, m.params, "u_", false, false)
		trLines := strings.Split(tr, "\n")
		for i, line := range trLines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "return ") {
				indent := line[:strings.Index(line, trimmed)]
				expr := strings.TrimSpace(strings.TrimPrefix(trimmed, "return "))
				if !strings.HasSuffix(expr, ";") {
					expr += ";"
				}
				trLines[i] = indent + "fragColor = " + expr + " return;"
			}
		}
		body = strings.Join(trLines, "\n")
	}
	fmt.Fprintf(&b, "void main() {\n%s\n}\n", body)
	return b.String()
}

func emitSelenaMetal(m selenaMaterial) string {
	var b strings.Builder
	b.WriteString("#include <metal_stdlib>\nusing namespace metal;\n\n")
	var uniforms []selenaParam
	for _, p := range m.params {
		if !p.isSampler {
			uniforms = append(uniforms, p)
		}
	}
	if len(uniforms) > 0 {
		fmt.Fprintf(&b, "struct %sUniforms {\n", m.name)
		cursor := 0
		padIdx := 0
		for _, p := range uniforms {
			if p.offset > cursor {
				gap := p.offset - cursor
				for gap >= 4 {
					fmt.Fprintf(&b, "\tfloat _pad%d;\n", padIdx)
					padIdx++
					gap -= 4
					cursor += 4
				}
				for gap > 0 {
					fmt.Fprintf(&b, "\tuint8_t _padb%d;\n", padIdx)
					padIdx++
					gap--
					cursor++
				}
			}
			fmt.Fprintf(&b, "\t%s %s;\n", selenaTypeToMetalUniform(p.typ), p.name)
			cursor += p.size
		}
		if m.uniformSize > cursor {
			gap := m.uniformSize - cursor
			for gap >= 4 {
				fmt.Fprintf(&b, "\tfloat _pad%d;\n", padIdx)
				padIdx++
				gap -= 4
				cursor += 4
			}
		}
		b.WriteString("};\n\n")
	}
	for _, fn := range m.funcs {
		ret := selenaTypeToMetal(fn.returnType)
		if ret == "" {
			ret = "void"
		}
		fmt.Fprintf(&b, "%s %s(%s) {\n%s\n}\n\n", ret, fn.name, formatSelenaFnParams(fn.params, "metal"), translateSelenaBody(fn.body, m.params, "u.", false, true))
	}
	if m.vertexBody != "" {
		vBody := translateSelenaBody(m.vertexBody, m.params, "u.", false, true)
		if len(uniforms) > 0 {
			fmt.Fprintf(&b, "vertex float4 vs_main(uint idx [[vertex_id]], constant %sUniforms& u [[buffer(0)]]) {\n%s\n}\n\n", m.name, vBody)
		} else {
			fmt.Fprintf(&b, "vertex float4 vs_main(uint idx [[vertex_id]]) {\n%s\n}\n\n", vBody)
		}
	}
	body := "\treturn float4(1.0, 1.0, 1.0, 1.0);"
	if m.surfaceBody != "" {
		body = translateSelenaBody(m.surfaceBody, m.params, "u.", false, true)
	}
	if len(uniforms) > 0 {
		fmt.Fprintf(&b, "fragment float4 fs_main(constant %sUniforms& u [[buffer(0)]]) {\n%s\n}\n", m.name, body)
	} else {
		fmt.Fprintf(&b, "fragment float4 fs_main() {\n%s\n}\n", body)
	}
	return b.String()
}

func (t *fwTranspiler) emitSelenaShader(n *gotreesitter.Node) string {
	raw := t.text(n)
	inner, err := extractSelenaBody(raw)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}
	unit, err := parseSelenaSource(inner)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: selena error: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}

	m := unit.primary
	wgsl := emitSelenaWGSL(m)
	glsl := emitSelenaGLSL(m, false)
	gles := emitSelenaGLSL(m, true)
	metal := emitSelenaMetal(m)

	t.needsSelenaHelper = true
	t.needsMath = true
	t.needsBinary = true
	t.needsFmt = true

	var paramEntries []string
	for _, p := range m.params {
		var defPart string
		if len(p.defaultFloats) > 0 {
			fs := make([]string, len(p.defaultFloats))
			for i, fv := range p.defaultFloats {
				fs[i] = strconv.FormatFloat(float64(fv), 'g', -1, 32)
			}
			defPart = ", Defaults: []float32{" + strings.Join(fs, ", ") + "}"
		}
		paramEntries = append(paramEntries, fmt.Sprintf("{Name: %s, Type: %s, Offset: %d, Size: %d, Align: %d%s}",
			strconv.Quote(p.name), strconv.Quote(p.typ), p.offset, p.size, p.align, defPart))
	}
	return fmt.Sprintf("&_fwSelenaShader{Name: %s, WGSL: %s, GLSL: %s, Metal: %s, GLES: %s, UniformSize: %d, Params: []_fwSelenaParam{%s}}",
		strconv.Quote(m.name), strconv.Quote(wgsl), strconv.Quote(glsl), strconv.Quote(metal), strconv.Quote(gles), m.uniformSize, strings.Join(paramEntries, ", "))
}

func parseSelenaDefaultFloats(def string) []float32 {
	trim := strings.TrimSpace(def)
	if trim == "" {
		return nil
	}
	if trim == "true" {
		return []float32{1}
	}
	if trim == "false" {
		return []float32{0}
	}
	if f, err := strconv.ParseFloat(trim, 32); err == nil {
		return []float32{float32(f)}
	}
	open := strings.IndexByte(trim, '(')
	closeIdx := strings.LastIndexByte(trim, ')')
	if open > 0 && closeIdx > open {
		inner := trim[open+1 : closeIdx]
		parts := strings.Split(inner, ",")
		out := make([]float32, 0, len(parts))
		for _, pt := range parts {
			f, err := strconv.ParseFloat(strings.TrimSpace(pt), 32)
			if err != nil {
				return nil
			}
			out = append(out, float32(f))
		}
		return out
	}
	return nil
}

func applySelenaSuperSurface(child *selenaMaterial, base selenaMaterial) {
	lines := strings.Split(strings.TrimSpace(base.surfaceBody), "\n")
	var nonEmpty []string
	for _, l := range lines {
		if tr := strings.TrimSpace(l); tr != "" {
			nonEmpty = append(nonEmpty, tr)
		}
	}
	if len(nonEmpty) == 1 && strings.HasPrefix(nonEmpty[0], "return ") {
		expr := strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(nonEmpty[0], "return ")), ";")
		matBody := child.surfaceBody
		for {
			idx := strings.Index(matBody, "super.surface(")
			if idx < 0 {
				break
			}
			end := strings.IndexByte(matBody[idx:], ')')
			if end < 0 {
				break
			}
			callArg := strings.TrimSpace(matBody[idx+len("super.surface(") : idx+end])
			inlined := expr
			if base.surfaceArg != "" && callArg != "" && base.surfaceArg != callArg {
				inlined = rewriteIdentTokens(inlined, map[string]string{base.surfaceArg: callArg})
			}
			matBody = matBody[:idx] + "(" + inlined + ")" + matBody[idx+end+1:]
		}
		child.surfaceBody = matBody
		return
	}
	helperName := "_super_" + base.name + "_surface"
	argDecl := ""
	if base.surfaceArg != "" {
		argDecl = base.surfaceArg + " : vec3"
	}
	child.funcs = append(child.funcs, selenaFn{
		name:       helperName,
		params:     argDecl,
		returnType: "color",
		body:       base.surfaceBody,
	})
	child.surfaceBody = strings.ReplaceAll(child.surfaceBody, "super.surface(", helperName+"(")
}

// ExtractSelenaTarget compiles every selena`...` shader in source to the given
// target language ("wgsl", "glsl", "metal", or "gles").
func ExtractSelenaTarget(source []byte, target string) (string, error) {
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
	var shaders []*gotreesitter.Node
	var collect func(n *gotreesitter.Node)
	collect = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "selena_shader" {
			shaders = append(shaders, n)
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collect(n.NamedChild(i))
		}
	}
	collect(root)
	if len(shaders) == 0 {
		return "", fmt.Errorf("no selena`...` shader blocks found")
	}
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		t = "wgsl"
	}
	var out []string
	for _, sh := range shaders {
		inner, err := extractSelenaBody(string(source[sh.StartByte():sh.EndByte()]))
		if err != nil {
			return "", err
		}
		unit, err := parseSelenaSource(inner)
		if err != nil {
			return "", err
		}
		m := unit.primary
		switch t {
		case "wgsl":
			out = append(out, emitSelenaWGSL(m))
		case "glsl":
			out = append(out, emitSelenaGLSL(m, false))
		case "gles":
			out = append(out, emitSelenaGLSL(m, true))
		case "metal":
			out = append(out, emitSelenaMetal(m))
		default:
			return "", fmt.Errorf("unknown selena target %q (expected wgsl, glsl, metal, or gles)", target)
		}
	}
	return strings.Join(out, "\n"), nil
}

// --- LSP Hover Preview ---

// FormatSelenaHover produces a Markdown hover card with std140 byte layout and WGSL preview.
func FormatSelenaHover(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if node == nil {
		return ""
	}
	raw := string(src[node.StartByte():node.EndByte()])
	inner, err := extractSelenaBody(raw)
	if err != nil {
		return fmt.Sprintf("### Selena Shader Error\n\n`%v`", err)
	}
	unit, err := parseSelenaSource(inner)
	if err != nil {
		return fmt.Sprintf("### Selena Shader Error\n\n`%v`", err)
	}
	m := unit.primary
	var b strings.Builder
	fmt.Fprintf(&b, "### Selena Material `%s`", m.name)
	if m.extends != "" {
		fmt.Fprintf(&b, " (extends `%s`)", m.extends)
	}
	fmt.Fprintf(&b, "\n\n**Std140 Uniform Size:** `%d` bytes\n\n", m.uniformSize)
	if len(m.params) > 0 {
		b.WriteString("| Param | Type | Offset | Size | Align |\n| --- | --- | --- | --- | --- |\n")
		for _, p := range m.params {
			fmt.Fprintf(&b, "| `%s` | `%s` | `%d` | `%d` | `%d` |\n", p.name, p.typ, p.offset, p.size, p.align)
		}
		b.WriteByte('\n')
	}
	b.WriteString("**WGSL Preview:**\n```wgsl\n")
	b.WriteString(strings.TrimSpace(emitSelenaWGSL(m)))
	b.WriteString("\n```\n")
	return b.String()
}
