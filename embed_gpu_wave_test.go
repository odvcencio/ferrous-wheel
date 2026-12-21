package ferrouswheel

import (
	"strings"
	"testing"
)

func TestElioGatherRejectsIndirectScatterAndIgnoresCommentWords(t *testing.T) {
	indirect := `package main

fn demo() {
	let k = elio` + "`@group(0) @binding(0) storage read table: []i32;\n@group(0) @binding(1) storage read_write out: []f32;\n@workgroup(64) kernel scatter(gid: global_invocation_id) {\n\t// atomic barrier shared mentions in comment must not trigger false positives\n\tlet slot = table[gid.x];\n\tout[slot] = 1.0;\n}`" + `
	_ = k
}
`
	goCode, err := Transpile([]byte(indirect))
	if err != nil {
		t.Fatalf("Transpile indirect elio failed: %v", err)
	}
	if strings.Contains(goCode, "GatherEligible: true") {
		t.Fatalf("expected indirect scatter write to be GatherEligible: false, got:\n%s", goCode)
	}
	if strings.Contains(goCode, "uses atomic operation") || strings.Contains(goCode, "workgroup synchronization barrier") {
		t.Fatalf("comment text should not trigger gather rejection:\n%s", goCode)
	}
}

func TestElioHardeningBarriersAliasesConstsMetalAndDispatch(t *testing.T) {
	// 1. barrier; shorthand and block comments and arithmetic alias (gid.x * 3) % n
	spec, err := parseElioSource(`
const SCALE: f32 = 2.0;
@group(0) @binding(0) storage read_write out: []f32;
@group(1) @binding(0) storage read src: []f32;
@workgroup(64) kernel k(gid: global_invocation_id) {
	/* atomicAdd( block comment ignored */
	let idx = (gid.x * 3) % 16;
	barrier;
	out[idx] = src[gid.x] * SCALE;
}
`)
	if err != nil {
		t.Fatalf("parseElioSource failed: %v", err)
	}
	if spec.gatherOK {
		t.Fatalf("expected barrier; + arithmetic alias to fail gather analysis")
	}
	joined := strings.Join(spec.gatherReasons, "; ")
	if strings.Contains(joined, "atomicAdd") {
		t.Fatalf("block comment atomicAdd should be ignored: %s", joined)
	}
	if !strings.Contains(joined, "barrier") || !strings.Contains(joined, "scatter write") {
		t.Fatalf("expected barrier and scatter write reasons, got: %s", joined)
	}
	wgsl := emitElioWGSL(spec)
	if !strings.Contains(wgsl, "const SCALE: f32 = 2.0;") {
		t.Fatalf("expected WGSL const, got:\n%s", wgsl)
	}
	metal := emitElioMetal(spec)
	if !strings.Contains(metal, "[[buffer(0)]]") || !strings.Contains(metal, "[[buffer(1)]]") {
		t.Fatalf("expected sequential unique Metal buffer indices, got:\n%s", metal)
	}
	if !strings.Contains(metal, "const float SCALE = 2.0;") {
		t.Fatalf("expected Metal const, got:\n%s", metal)
	}

	// 2. Word-boundary outName[ matching: myout[slot] must not trigger out[ scatter.
	wbSpec, err := parseElioSource(`
@group(0) @binding(0) storage read_write out: []f32;
@workgroup(16) kernel ok(gid: global_invocation_id) {
	var p: i32 = 0;
	myout[slot] = 1.0;
	out[gid.x] = 2.0;
}
`)
	if err != nil {
		t.Fatalf("parseElioSource wb failed: %v", err)
	}
	if !wbSpec.gatherOK {
		t.Fatalf("expected word-boundary match to allow gather, got reasons: %v", wbSpec.gatherReasons)
	}
	wbMetal := emitElioMetal(wbSpec)
	if !strings.Contains(wbMetal, "int p = 0;") {
		t.Fatalf("expected Metal typed var syntax 'int p = 0;', got:\n%s", wbMetal)
	}

	// 3. @workgroup overflow rejected.
	if _, err := parseElioSource(`
@workgroup(4294967296) kernel bad(gid: global_invocation_id) {
}
`); err == nil {
		t.Fatal("expected @workgroup uint32 overflow error")
	}

	// 4. ValidateDispatch rejects any zero axis; DispatchGroups avoids uint32 overflow.
	rtSrc := `package main

import (
	"fmt"
	"math"
)

fn main() {
	let k = elio` + "`@group(0) @binding(0) storage read_write out: []f32;\n@workgroup(64) kernel k(gid: global_invocation_id) { out[gid.x] = 1.0; }`" + `
	let err = k.ValidateDispatch(10, 0, 1)
	let g = k.DispatchGroups(math.MaxUint32, 1, 1)
	fmt.Printf("err=%v g0=%d\n", err != nil, g[0])
}
`
	out, errStr := compileAndRunFW(t, rtSrc)
	if !strings.Contains(out, "err=true g0=67108864") {
		t.Fatalf("unexpected Elio runtime output stdout=%q stderr=%q", out, errStr)
	}
}

func TestSelenaHardeningMetalGLSLAndStd140Pack(t *testing.T) {
	shSrc := `
material Base {
	param flag: bool = true;
	param count: int = 7;
	param pos: vec3 = vec3(1.0, 2.0, 3.0);
	param m: mat3;

	fn helper(x: float) -> float {
		/* comment with } brace */
		return x * 2.0;
	}
	vertex(v) -> vec4 {
		return vec4(0.0, 0.0, 0.0, 1.0);
	}
	surface(n) -> color {
		let a = helper(1.0);
		if a > 1.0 { return color(1.0, 0.0, 0.0, 1.0); }
		return color(0.0, 1.0, 0.0, 1.0);
	}
}
material Child extends Base {
	surface(g) -> color {
		return super.surface(g);
	}
}
`
	unit, err := parseSelenaSource(shSrc)
	if err != nil {
		t.Fatalf("parseSelenaSource failed: %v", err)
	}
	metal := emitSelenaMetal(unit.primary)
	for _, want := range []string{"packed_float3 pos;", "uint flag;", "float helper(float x)", "vertex float4 vs_main("} {
		if !strings.Contains(metal, want) {
			t.Fatalf("expected %q in Metal output:\n%s", want, metal)
		}
	}
	glsl := emitSelenaGLSL(unit.primary, false)
	if strings.Contains(glsl, "vec3<f32>") {
		t.Fatalf("WGSL type leaked into GLSL output:\n%s", glsl)
	}
	mainIdx := strings.Index(glsl, "void main()")
	if mainIdx < 0 {
		t.Fatalf("missing void main() in GLSL output:\n%s", glsl)
	}
	mainBody := glsl[mainIdx:]
	if strings.Contains(mainBody, "return color(") || strings.Contains(mainBody, "return vec4(") || !strings.Contains(mainBody, "fragColor = ") {
		t.Fatalf("expected all return statements rewritten in GLSL main():\n%s", glsl)
	}

	// Runtime std140 Pack checks: int/uint/bool defaults, bool(false) overwrite, mat3 slice padding, unknown key & bad length errors.
	rtSrc := `package main

import (
	"encoding/binary"
	"fmt"
	"math"
)

fn main() {
	let sh = selena` + "`material M {\n\tparam count: int = 7\n\tparam flag: bool = true\n\tparam mask: uint = 9\n\tparam m: mat3\n\tsurface(n) -> color { return color(1.0, 1.0, 1.0, 1.0) }\n}`" + `
	let (b, err) = sh.Pack(map[string]any{
		"flag": false,
		"mask": uint32(42),
		"m": []float32{1, 2, 3, 4, 5, 6, 7, 8, 9},
	})
	if err != nil { panic(err) }
	let count = binary.LittleEndian.Uint32(b[0:4])
	let flag = binary.LittleEndian.Uint32(b[4:8])
	let mask = binary.LittleEndian.Uint32(b[8:12])
	// mat3 starts at offset 16 (aligned to 16); col0=[1,2,3,0], col1=[4,5,6,0]
	let col1x = math.Float32frombits(binary.LittleEndian.Uint32(b[32:36]))
	let (_, badKeyErr) = sh.Pack(map[string]any{"nope": 1})
	let (_, badLenErr) = sh.Pack(map[string]any{"m": []float32{1, 2, 3}})
	fmt.Printf("count=%d flag=%d mask=%d col1x=%.0f badKey=%v badLen=%v\n", count, flag, mask, col1x, badKeyErr != nil, badLenErr != nil)
}
`
	out, errStr := compileAndRunFW(t, rtSrc)
	if !strings.Contains(out, "count=7 flag=0 mask=42 col1x=4 badKey=true badLen=true") {
		t.Fatalf("unexpected Selena Pack output stdout=%q stderr=%q", out, errStr)
	}
}
