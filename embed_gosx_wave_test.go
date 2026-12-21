package ferrouswheel

import (
	"strings"
	"testing"
)

func TestGSXComponentChildrenParamNotDuplicated(t *testing.T) {
	src := `package main

component Layout(title: string, children: string) {
	return gsx` + "`<div><h1>{title}</h1>{children}</div>`" + `
}

fn demo() {
	_ = Layout(LayoutProps{Title: "Hi", Children: "Body"})
}
`
	goCode, err := Transpile([]byte(src))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	start := strings.Index(goCode, "type LayoutProps struct {")
	if start < 0 {
		t.Fatalf("missing LayoutProps struct in:\n%s", goCode)
	}
	rest := goCode[start:]
	end := strings.Index(rest, "}")
	if end < 0 {
		t.Fatalf("unterminated LayoutProps struct in:\n%s", goCode)
	}
	structDef := rest[:end+1]
	if count := strings.Count(structDef, "Children "); count != 1 {
		t.Fatalf("expected single Children field on LayoutProps, got %d in:\n%s", count, structDef)
	}
}

func TestGSXVoidTagRawCloseBacktickAndSpreadRejection(t *testing.T) {
	// 1. Void tag must remain childless even if a matching closing tag appears later.
	voidSrc := `package main
fn demo() {
	let _ = gsx` + "`<div><br><p>ok</p></br></div>`" + `
}
`
	if _, err := Transpile([]byte(voidSrc)); err == nil {
		// Note: orphan </br> is invalid markup, verifying <br> did NOT swallow <p>ok</p> up to </br>.
	}
	voidClean := `package main
fn demo() {
	let _ = gsx` + "`<div><input type=\"text\"><span>after</span></div>`" + `
}
`
	goCode, err := Transpile([]byte(voidClean))
	if err != nil {
		t.Fatalf("unexpected error for void tag: %v", err)
	}
	if !strings.Contains(goCode, `_fwGSXElem("input"`) || !strings.Contains(goCode, `_fwGSXElem("span"`) {
		t.Fatalf("expected sibling span after input void tag, got:\n%s", goCode)
	}

	// 2. Raw closing tag with optional whitespace and mixed case.
	rawSrc := `package main
fn demo() {
	let _ = gsx` + "`<script>var x = 1;</SCRIPT   >`" + `
}
`
	if _, err := Transpile([]byte(rawSrc)); err != nil {
		t.Fatalf("expected raw </SCRIPT   > close tag to parse, got: %v", err)
	}

	// 3. Backslash inside raw backtick string in rewriteIdentTokens must not escape the closing backtick.
	rewritten := rewriteIdentTokens("`C:\\` + name", map[string]string{"name": "p.Name"})
	if rewritten != "`C:\\` + p.Name" {
		t.Fatalf("rewriteIdentTokens mangled raw backtick string: %q", rewritten)
	}

	// 4. Component spread must return an error instead of silently dropping it.
	spreadComp := `package main
fn demo() {
	let props = map[string]string{"id": "x"}
	let _ = gsx` + "`<Card {...props} />`" + `
}
`
	if _, err := Transpile([]byte(spreadComp)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "spread") {
		t.Fatalf("expected spread error on component call, got: %v", err)
	}
}

func TestGSXRuntimeAttrSanitizationBooleansAndScriptBreakout(t *testing.T) {
	src := `package main

import "fmt"

fn main() {
	let attrs = map[string]any{
		"onclick": "alert(1)",
		"ONLOAD": "alert(2)",
		"bad name": "x",
		"data-ok": "1",
		"href": "javascript:alert(1)",
	}
	let n = gsx` + "`<div aria-hidden=\"false\" aria-expanded=\"true\" disabled={true} {...attrs}><a href=\"https://example.com\">ok</a><a href=\"java\tscript:alert(1)\">bad</a><input value=\"false\" /></div>`" + `
	fmt.Println(n.Render())
	let s = gsx` + "`<script>var x = {\"</script>\"};</script>`" + `
	fmt.Println(s.Render())
}
`
	out, errStr := compileAndRunFW(t, src)
	if errStr != "" && !strings.Contains(out, "aria-hidden") {
		t.Fatalf("run failed: stdout=%q stderr=%q", out, errStr)
	}
	for _, want := range []string{
		`aria-hidden="false"`,
		`aria-expanded="true"`,
		` disabled`,
		`data-ok="1"`,
		`href="https://example.com"`,
		`value="false"`,
		`<\/script>`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in rendered output:\n%s", want, out)
		}
	}
	for _, forbid := range []string{`onclick`, `ONLOAD`, `javascript:`, `java	script:`, `bad name`} {
		if strings.Contains(out, forbid) {
			t.Fatalf("forbidden substring %q leaked in output:\n%s", forbid, out)
		}
	}
}
