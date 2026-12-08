package ferrouswheel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

func TestEmbeddedSQLSchemaValidationParameterizationAndSimulator(t *testing.T) {
	fw := `package main

import "fmt"

schema! {
	table users {
		id: int, pk
		name: text
		role: text
		age: int
	}
	table orders {
		id: int, pk
		user_id: int, fk: "users.id"
		amount: float
	}
}

fn main() {
	role := "admin"
	minAge := 21
	q := sql` + "`SELECT u.id, u.name, COUNT(o.id) AS total FROM users u LEFT JOIN orders o ON u.id = o.user_id WHERE u.role = {role} AND u.age >= {minAge} GROUP BY u.id, u.name HAVING COUNT(o.id) >= 1 ORDER BY total DESC LIMIT 5`" + `
	fmt.Println("sql:", q.SQL)
	fmt.Println("qsql:", q.QuestionSQL())
	fmt.Println("args:", len(q.Args), q.Args[0], q.Args[1])
}
`
	out, stderr := compileAndRunFW(t, fw)
	if !strings.Contains(out, "WHERE u.role = $1 AND u.age >= $2") {
		t.Fatalf("expected $1/$2 parameterization in stdout=%q stderr=%q", out, stderr)
	}
	if !strings.Contains(out, "qsql: SELECT u.id, u.name, COUNT(o.id) AS total FROM users u LEFT JOIN orders o ON u.id = o.user_id WHERE u.role = ? AND u.age >= ?") {
		t.Fatalf("expected ? conversion from QuestionSQL, got stdout=%q", out)
	}
	if !strings.Contains(out, "args: 2 admin 21") {
		t.Fatalf("expected captured args, got stdout=%q", out)
	}

	// Verify hover simulator works across SELECT/JOIN/GROUP BY/HAVING/ORDER BY/LIMIT and mutations.
	lang, err := getFWLanguage()
	if err != nil {
		t.Fatalf("getFWLanguage: %v", err)
	}
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse([]byte(fw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer tree.Release()
	sqlNode := findFirstChildType(tree.RootNode(), lang, "sql_query")
	if sqlNode == nil {
		t.Fatalf("expected sql_query CST node")
	}
	hoverMD := PreviewSQLAtNode(tree.RootNode(), sqlNode, lang, []byte(fw), nil)
	if !strings.Contains(hoverMD, "| id | name | total |") || !strings.Contains(hoverMD, "Simulated sample result:") {
		t.Fatalf("expected Markdown result table preview in hover, got:\n%s", hoverMD)
	}
	// Verify literal query populates simulated sample rows
	litSim := SimulateSQLQuery("sql`SELECT id, name, age FROM users WHERE age >= 20 ORDER BY id LIMIT 2`", CollectSQLSchemas(tree.RootNode(), lang, []byte(fw)))
	if litSim.Err != nil || len(litSim.Rows) == 0 {
		t.Fatalf("expected populated sample rows, got %+v", litSim)
	}

	// Check invalid column compile-time rejection
	badCol := `package main

schema! {
	table users {
		id: int, pk
		name: text
	}
}

fn main() {
	_ = sql` + "`SELECT nonexistent_col FROM users`" + `
}
`
	if _, _, err := TranspileWithOptions([]byte(badCol), TranspileOptions{}); err == nil || !strings.Contains(err.Error(), "nonexistent_col") {
		t.Fatalf("expected unknown column compile-time error, got err=%v", err)
	}

	// Check simulator handles INSERT, UPDATE, DELETE previews without panicking
	schemas := CollectSQLSchemas(tree.RootNode(), lang, []byte(fw))
	for _, q := range []string{
		"INSERT INTO users (id, name, role, age) VALUES (99, 'Grace', 'admin', 35)",
		"UPDATE users SET role = 'owner' WHERE id = 1",
		"DELETE FROM users WHERE age < 18",
	} {
		sim := SimulateSQLQuery("sql`"+q+"`", schemas)
		if sim.Err != nil {
			t.Fatalf("SimulateSQLQuery(%q) error: %v", q, sim.Err)
		}
		if len(sim.Columns) == 0 || len(sim.Rows) == 0 {
			t.Fatalf("SimulateSQLQuery(%q) empty output: %+v", q, sim)
		}
	}
}

func TestEmbeddedGoSXComponentsEscapingComprehensionsAndTranspileToGSX(t *testing.T) {
	fw := `package main

import "fmt"

island CounterBadge(label: string, count: int) => gsx` + "`<button class=\"badge\" data-count={count}>{label}: {count}</button>`" + `

component UserList(title: string, items: []string) {
	return gsx` + "`<section class=\"panel\"><h1>{title}</h1><ul>{[<li>{item}</li> for item in items]}</ul><CounterBadge label=\"clicks\" count={42} /></section>`" + `
}

fn main() {
	node := UserList(UserListProps{
		Title: "<script>alert(1)</script>",
		Items: []string{"Alpha & Omega", "Beta"},
	})
	fmt.Println(node.Render())
}
`
	out, stderr := compileAndRunFW(t, fw)
	if !strings.Contains(out, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("expected HTML escaping of XSS title, got stdout=%q stderr=%q", out, stderr)
	}
	if !strings.Contains(out, "<li>Alpha &amp; Omega</li><li>Beta</li>") {
		t.Fatalf("expected rendered comprehension list items, got stdout=%q", out)
	}
	if !strings.Contains(out, `<button class="badge" data-count="42">clicks: 42</button>`) {
		t.Fatalf("expected rendered island child component, got stdout=%q", out)
	}

	// Verify native .gsx emission and validate with /home/draco/go/bin/gosx if present
	gsxCode, err := TranspileToGSX([]byte(fw))
	if err != nil {
		t.Fatalf("TranspileToGSX error: %v", err)
	}
	if !strings.Contains(gsxCode, "//gosx:island") || !strings.Contains(gsxCode, "component CounterBadge(props: CounterBadgeProps)") {
		t.Fatalf("unexpected TranspileToGSX output:\n%s", gsxCode)
	}

	// Test mismatched closing tag compile-time error
	badGSX := `package main
fn main() {
	_ = gsx` + "`<div><span>bad</div></span>`" + `
}
`
	if _, _, err := TranspileWithOptions([]byte(badGSX), TranspileOptions{}); err == nil || !strings.Contains(err.Error(), "mismatched") {
		t.Fatalf("expected GSX tag mismatch error, got err=%v", err)
	}

	gosxBin := "/home/draco/go/bin/gosx"
	if _, statErr := os.Stat(gosxBin); statErr == nil {
		// Emit a clean single-file component example without FW comprehension syntax and check with `gosx check`
		pureCompFW := `package main

island CounterCard(initial: int) => gsx` + "`<div class=\"counter\"><span>{initial}</span></div>`" + `
`
		nativeGSX, err := TranspileToGSX([]byte(pureCompFW))
		if err != nil {
			t.Fatalf("TranspileToGSX(pureCompFW): %v", err)
		}
		tmpDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module gsxcheck\n\ngo 1.24\n"), 0o644); err != nil {
			t.Fatalf("write go.mod: %v", err)
		}
		tmpGSX := filepath.Join(tmpDir, "counter.gsx")
		if err := os.WriteFile(tmpGSX, []byte(nativeGSX), 0o644); err != nil {
			t.Fatalf("write temp gsx: %v", err)
		}
		cmd := exec.Command(gosxBin, "compile", tmpGSX)
		cmd.Dir = tmpDir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		compileOut, checkErr := cmd.CombinedOutput()
		if checkErr != nil {
			t.Fatalf("gosx compile failed: %v\noutput:\n%s\nngsx:\n%s", checkErr, string(compileOut), nativeGSX)
		}
		outStr := string(compileOut)
		if !strings.Contains(outStr, `gosx.El("div"`) || !strings.Contains(outStr, "//gosx:island") {
			t.Fatalf("unexpected gosx compile output:\n%s", outStr)
		}
	}
}

func TestEmbeddedSelenaStd140PackAndTargets(t *testing.T) {
	fw := `package main

import "fmt"

fn main() {
	sh := selena` + "`" + `
material Hologram {
	param intensity : float = 1.0
	param tint      : vec3
	param baseColor : color

	surface(geo) -> color {
		let n = normalize(geo.worldNormal)
		return baseColor * intensity + vec4(tint * max(n.y, 0.0), 1.0)
	}
}
` + "`" + `
	let (packed, err) = sh.Pack(map[string]any{
		"intensity": float32(2.5),
		"tint":      [3]float32{0.2, 0.4, 0.8},
		"baseColor": [4]float32{1.0, 0.5, 0.25, 1.0},
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("len=%d wgsl=%v glsl=%v metal=%v gles=%v\n",
		len(packed),
		len(sh.WGSL) > 0,
		len(sh.GLSL) > 0,
		len(sh.Metal) > 0,
		len(sh.GLES) > 0,
	)
	for _, p := range sh.Params {
		fmt.Printf("%s:%d:%d\n", p.Name, p.Offset, p.Size)
	}
}
`
	out, stderr := compileAndRunFW(t, fw)
	// std140 offsets: float(offset=0, size=4), vec3(align=16 => offset=16, size=12 => ends 28), color/vec4(align=16 => offset=32, size=16 => ends 48)
	if !strings.Contains(out, "len=48 wgsl=true glsl=true metal=true gles=true") {
		t.Fatalf("unexpected Selena output stdout=%q stderr=%q", out, stderr)
	}
	if !strings.Contains(out, "intensity:0:4") || !strings.Contains(out, "tint:16:12") || !strings.Contains(out, "baseColor:32:16") {
		t.Fatalf("unexpected std140 offsets in stdout=%q", out)
	}

	// Reject unknown Selena param type at compile time
	badSelena := `package main
fn main() {
	_ = selena` + "`material Bad { param foo : unknown_type }`" + `
}
`
	if _, _, err := TranspileWithOptions([]byte(badSelena), TranspileOptions{}); err == nil {
		t.Fatalf("expected compile-time error for invalid Selena param type")
	}
}

func TestEmbeddedElioComputeGatherAndValidation(t *testing.T) {
	fw := `package main

import "fmt"

fn main() {
	gather := elio` + "`" + `
@group(0) @binding(0) uniform count: u32;
@group(0) @binding(1) storage read src: []f32;
@group(0) @binding(2) storage read_write dst: []f32;

@workgroup(64) kernel scale(gid: global_invocation_id) {
	let i = gid.x;
	if i >= count { return; }
	dst[i] = src[i] * 2.0;
}
` + "`" + `
	scatter := elio` + "`" + `
@group(0) @binding(0) storage read src: []f32;
@group(0) @binding(1) storage read_write counter: []atomic_u32;

@workgroup(32) kernel count_nz(gid: global_invocation_id) {
	let i = gid.x;
	if src[i] > 0.0 {
		let _ = atomicAdd(&counter[0], 1u);
	}
}
` + "`" + `
	groups := gather.DispatchGroups(200, 1, 1)
	fmt.Printf("gather=%v groups=%v wgsl=%v glsl=%v metal=%v\n",
		gather.GatherEligible, groups, len(gather.WGSL) > 0, len(gather.GLSL) > 0, len(gather.Metal) > 0)
	fmt.Printf("scatter_gather=%v\n", scatter.GatherEligible)
}
`
	out, stderr := compileAndRunFW(t, fw)
	if !strings.Contains(out, "gather=true groups=[4 1 1] wgsl=true glsl=true metal=true") {
		t.Fatalf("unexpected Elio gather output stdout=%q stderr=%q", out, stderr)
	}
	if !strings.Contains(out, "scatter_gather=false") {
		t.Fatalf("expected scatter kernel GatherEligible=false, got stdout=%q", out)
	}

	// Duplicate binding must fail at compile time
	dupElio := `package main
fn main() {
	_ = elio` + "`@group(0) @binding(0) uniform a: u32;\n@group(0) @binding(0) storage read b: []f32;\n@workgroup(1) kernel k(gid: global_invocation_id) {}`" + `
}
`
	if _, _, err := TranspileWithOptions([]byte(dupElio), TranspileOptions{}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate @group/@binding error, got err=%v", err)
	}
}
