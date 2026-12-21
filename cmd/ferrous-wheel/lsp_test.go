package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type testServer struct {
	*lspServer
}

func newTestServer() *testServer {
	var buf strings.Builder
	srv := newLSPServer(&buf)
	return &testServer{lspServer: srv}
}

func (ts *testServer) send(method string, id int, params interface{}) *jsonrpcMessage {
	data, _ := json.Marshal(params)
	rawID := json.RawMessage([]byte(fmt.Sprintf("%d", id)))
	msg := &jsonrpcMessage{
		JSONRPC: "2.0",
		ID:      &rawID,
		Method:  method,
		Params:  data,
	}
	return ts.handle(msg)
}

func (ts *testServer) sendNotification(method string, params interface{}) {
	data, _ := json.Marshal(params)
	msg := &jsonrpcMessage{JSONRPC: "2.0", Method: method, Params: data}
	ts.handle(msg)
}

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func TestLSPInitialize(t *testing.T) {
	srv := newTestServer()
	resp := srv.send("initialize", 1, map[string]interface{}{"capabilities": map[string]interface{}{}})
	if resp == nil {
		t.Fatal("no response")
	}
	var result initializeResult
	json.Unmarshal(resp.Result, &result)
	if !result.Capabilities.HoverProvider {
		t.Error("missing hoverProvider")
	}
	if !result.Capabilities.DefinitionProvider {
		t.Error("missing definitionProvider")
	}
	if !result.Capabilities.DocumentSymbolProvider {
		t.Error("missing documentSymbolProvider")
	}
	if result.Capabilities.TextDocumentSync != 1 {
		t.Errorf("expected textDocumentSync=1, got %d", result.Capabilities.TextDocumentSync)
	}
}

func TestLSPDiagnosticsCleanFile(t *testing.T) {
	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  "file:///test.fw",
			Text: "package main\n\nfunc main() {\n\tlet x = 42\n\t_ = x\n}\n",
		},
	})
	srv.mu.Lock()
	diags := srv.lastDiags["file:///test.fw"]
	srv.mu.Unlock()
	if len(diags) != 0 {
		t.Errorf("expected 0 diagnostics, got %d: %v", len(diags), diags)
	}
}

func TestLSPDiagnosticsOnChange(t *testing.T) {
	srv := newTestServer()
	uri := "file:///test.fw"
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  uri,
			Text: "package main\n\nfunc main() {\n\tlet x = 42\n\t_ = x\n}\n",
		},
	})

	// didChange marks the doc dirty but does not republish diagnostics.
	data, _ := json.Marshal(didChangeParams{
		TextDocument: struct {
			URI string `json:"uri"`
		}{URI: uri},
		ContentChanges: []struct {
			Text string `json:"text"`
		}{{Text: "package main\n\nfunc main() {\n\tlet x = \"hi\"\n\t_ = x\n}\n"}},
	})
	msg := &jsonrpcMessage{JSONRPC: "2.0", Method: "textDocument/didChange", Params: data}
	srv.handle(msg)

	srv.mu.Lock()
	diags := srv.lastDiags[uri]
	srv.mu.Unlock()
	if len(diags) != 0 {
		t.Errorf("expected 0 diagnostics after change, got %d", len(diags))
	}

	resp := srv.send("textDocument/hover", 7, hoverParams{
		TextDocument: struct{ URI string }{URI: uri},
		Position:     position{Line: 4, Character: 5},
	})
	if resp == nil {
		t.Fatal("no hover response")
	}
	var hover hoverResult
	if err := json.Unmarshal(resp.Result, &hover); err != nil {
		t.Fatalf("unmarshal hover: %v", err)
	}
	if !strings.Contains(hover.Contents.Value, "x string") {
		t.Fatalf("expected dirty hover rebuild to see updated string binding, got %q", hover.Contents.Value)
	}
}

func TestLSPDiagnosticsIncludeWarnings(t *testing.T) {
	srv := newTestServer()
	uri := "file:///test.fw"
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  uri,
			Text: "package main\n\nfunc main() {\n\tfallback := fn(v) v ?? \"fallback\"\n\t_ = fallback\n}\n",
		},
	})
	srv.sendNotification("textDocument/didSave", didSaveParams{
		TextDocument: struct {
			URI string `json:"uri"`
		}{URI: uri},
	})
	srv.mu.Lock()
	diags := srv.lastDiags[uri]
	srv.mu.Unlock()
	if len(diags) != 1 {
		t.Fatalf("expected 1 warning diagnostic, got %d: %+v", len(diags), diags)
	}
	if diags[0].Severity != 2 {
		t.Fatalf("expected warning severity 2, got %+v", diags[0])
	}
	if diags[0].Range.Start.Line != 3 {
		t.Fatalf("expected warning on line 3, got %+v", diags[0])
	}
	if !strings.Contains(diags[0].Message, "unresolved for ??") {
		t.Fatalf("unexpected warning diagnostic: %+v", diags[0])
	}
}

func TestLSPDocumentSymbols(t *testing.T) {
	dir := t.TempDir()
	otherPath := filepath.Join(dir, "other.fw")
	if err := os.WriteFile(otherPath, []byte("package main\n\nfunc sibling() {}\n"), 0644); err != nil {
		t.Fatalf("write sibling file: %v", err)
	}
	mainPath := filepath.Join(dir, "main.fw")
	mainURI := fileURI(mainPath)
	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  mainURI,
			Text: "package main\n\nfunc hello(\n\tname string,\n) string {\n\treturn name\n}\n",
		},
	})
	rawID := json.RawMessage([]byte("2"))
	resp := srv.handle(&jsonrpcMessage{
		JSONRPC: "2.0",
		ID:      &rawID,
		Method:  "textDocument/documentSymbol",
		Params:  json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q}}`, mainURI)),
	})
	if resp == nil {
		t.Fatal("no response")
	}
	var symbols []map[string]interface{}
	json.Unmarshal(resp.Result, &symbols)
	if len(symbols) != 1 {
		t.Errorf("expected 1 current-file symbol, got %d", len(symbols))
	}
	if len(symbols) > 0 {
		if symbols[0]["name"] != "hello" {
			t.Errorf("expected symbol 'hello', got %v", symbols[0]["name"])
		}
	}
}

func TestLSPDefinitionCrossFile(t *testing.T) {
	dir := t.TempDir()
	typesPath := filepath.Join(dir, "types.fw")
	if err := os.WriteFile(typesPath, []byte("package main\n\ntype User struct { Name string }\n"), 0644); err != nil {
		t.Fatalf("write types.fw: %v", err)
	}
	mainPath := filepath.Join(dir, "main.fw")
	mainURI := fileURI(mainPath)

	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  mainURI,
			Text: "package main\n\nfunc main() {\n\tlet user = User{}\n\t_ = user\n}\n",
		},
	})

	resp := srv.send("textDocument/definition", 9, map[string]interface{}{
		"textDocument": map[string]string{"uri": mainURI},
		"position":     map[string]int{"line": 3, "character": 13},
	})
	if resp == nil {
		t.Fatal("no response")
	}
	var loc locationResult
	if err := json.Unmarshal(resp.Result, &loc); err != nil {
		t.Fatalf("unmarshal location: %v", err)
	}
	if loc.URI != fileURI(typesPath) {
		t.Fatalf("expected definition in %s, got %+v", fileURI(typesPath), loc)
	}
	if loc.Range.Start.Line != 2 {
		t.Fatalf("expected struct definition on line 2, got %+v", loc)
	}
}

func TestLSPHoverLocalBinding(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.fw")
	mainURI := fileURI(mainPath)

	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  mainURI,
			Text: "package main\n\nfunc main() {\n\tlet name = \"\"\n\t_ = name\n}\n",
		},
	})

	resp := srv.send("textDocument/hover", 11, hoverParams{
		TextDocument: struct{ URI string }{URI: mainURI},
		Position:     position{Line: 4, Character: 6},
	})
	if resp == nil {
		t.Fatal("no response")
	}
	var hover hoverResult
	if err := json.Unmarshal(resp.Result, &hover); err != nil {
		t.Fatalf("unmarshal hover: %v", err)
	}
	if !strings.Contains(hover.Contents.Value, "name string") {
		t.Fatalf("expected local binding hover, got %q", hover.Contents.Value)
	}
}

func TestLSPCompletionForImportedAlias(t *testing.T) {
	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  "file:///test.fw",
			Text: "package main\n\nimport h \"net/http\"\n\nfunc f() {\n\th.Get\n}\n",
		},
	})

	resp := srv.send("textDocument/completion", 3, map[string]interface{}{
		"textDocument": map[string]string{"uri": "file:///test.fw"},
		"position":     map[string]int{"line": 5, "character": 3},
	})
	if resp == nil {
		t.Fatal("no response")
	}

	var items []completionItem
	if err := json.Unmarshal(resp.Result, &items); err != nil {
		t.Fatalf("unmarshal completions: %v", err)
	}

	for _, item := range items {
		if item.Label == "Get" {
			return
		}
	}
	t.Fatalf("expected imported package completion for Get, got %+v", items)
}

func TestLSPShutdown(t *testing.T) {
	srv := newTestServer()
	resp := srv.send("shutdown", 1, nil)
	if resp == nil {
		t.Fatal("no response to shutdown")
	}
}

func TestLSPUnknownMethod(t *testing.T) {
	srv := newTestServer()
	resp := srv.send("nonexistent/method", 1, nil)
	if resp == nil || resp.Error == nil {
		t.Fatal("expected error for unknown method")
	}
	if resp.Error.Code != -32601 {
		t.Errorf("expected -32601, got %d", resp.Error.Code)
	}
}

func TestLSPDidClose(t *testing.T) {
	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{
			URI:  "file:///test.fw",
			Text: "package main\n",
		},
	})
	srv.mu.Lock()
	_, exists := srv.docs["file:///test.fw"]
	srv.mu.Unlock()
	if !exists {
		t.Fatal("document not tracked after open")
	}

	// Close
	data, _ := json.Marshal(map[string]interface{}{
		"textDocument": map[string]string{"uri": "file:///test.fw"},
	})
	srv.handle(&jsonrpcMessage{JSONRPC: "2.0", Method: "textDocument/didClose", Params: data})

	srv.mu.Lock()
	_, exists = srv.docs["file:///test.fw"]
	srv.mu.Unlock()
	if exists {
		t.Error("document still tracked after close")
	}
}

func TestLSPHoverNoDocument(t *testing.T) {
	srv := newTestServer()
	resp := srv.send("textDocument/hover", 1, hoverParams{
		TextDocument: struct{ URI string }{URI: "file:///nonexistent.fw"},
		Position:     position{Line: 0, Character: 0},
	})
	if resp == nil {
		t.Fatal("expected response")
	}
	// Should return null result for unknown document
	if string(resp.Result) != "null" {
		t.Errorf("expected null result, got %s", resp.Result)
	}
}

func TestLSPNotificationNoResponse(t *testing.T) {
	srv := newTestServer()
	// Notifications without ID should not produce a response
	data, _ := json.Marshal(map[string]interface{}{})
	msg := &jsonrpcMessage{JSONRPC: "2.0", Method: "unknown/notification", Params: data}
	resp := srv.handle(msg)
	if resp != nil {
		t.Error("notification should not produce a response")
	}
}

func TestWordAtPosition(t *testing.T) {
	tests := []struct {
		line string
		col  int
		want string
	}{
		{"func hello() {", 5, "hello"},
		{"func hello() {", 7, "hello"},
		{"let x = 42", 4, "x"},
		{"let x = 42", 8, "42"},
		{"", 0, ""},
		{"  ", 1, ""},
		{"foo.bar", 0, "foo"},
		{"foo.bar", 4, "bar"},
	}
	for _, tt := range tests {
		got := wordAtPosition(tt.line, tt.col)
		if got != tt.want {
			t.Errorf("wordAtPosition(%q, %d) = %q, want %q", tt.line, tt.col, got, tt.want)
		}
	}
}

func TestExtractFuncName(t *testing.T) {
	tests := []struct {
		line string
		want string
	}{
		{"func hello() {", "hello"},
		{"func main() {", "main"},
		{"func (p *Point) getX() float64 {", "getX"},
		{"func () {", ""},
	}
	for _, tt := range tests {
		got := extractFuncName(tt.line)
		if got != tt.want {
			t.Errorf("extractFuncName(%q) = %q, want %q", tt.line, got, tt.want)
		}
	}
}

func TestLSPFormattingAndScriptingCompletions(t *testing.T) {
	srv := newTestServer()

	// 1. Formatting
	uri := "file:///tmp/fmt_test.fw"
	srv.openDoc(uri, "let   x   =   1\n")
	id := json.RawMessage(`1`)
	params, _ := json.Marshal(map[string]any{"textDocument": map[string]string{"uri": uri}})
	resp := srv.handle(&jsonrpcMessage{JSONRPC: "2.0", ID: &id, Method: "textDocument/formatting", Params: params})
	if resp == nil || resp.Error != nil {
		t.Fatalf("formatting error: %+v", resp)
	}
	var edits []textEdit
	if err := json.Unmarshal(resp.Result, &edits); err != nil {
		t.Fatalf("unmarshal edits: %v", err)
	}
	if len(edits) != 1 || edits[0].NewText != "let x = 1\n" {
		t.Fatalf("unexpected format edits: %+v", edits)
	}

	// 2. color.* completion
	colorURI := "file:///tmp/color_test.fw"
	srv.openDoc(colorURI, "fmt.Println(color.)\n")
	cResp := srv.completion(&id, colorURI, position{Line: 0, Character: 18})
	var cItems []completionItem
	if err := json.Unmarshal(cResp.Result, &cItems); err != nil {
		t.Fatalf("unmarshal color completions: %v", err)
	}
	hasGreen := false
	for _, it := range cItems {
		if it.Label == "green" {
			hasGreen = true
		}
	}
	if !hasGreen {
		t.Fatalf("expected color.green completion, got %+v", cItems)
	}

	// 3. $`...`. command completion
	cmdURI := "file:///tmp/cmd_test.fw"
	srv.openDoc(cmdURI, "let out = $`git status`.\n")
	cmdResp := srv.completion(&id, cmdURI, position{Line: 0, Character: 24})
	var cmdItems []completionItem
	if err := json.Unmarshal(cmdResp.Result, &cmdItems); err != nil {
		t.Fatalf("unmarshal cmd completions: %v", err)
	}
	hasLines := false
	for _, it := range cmdItems {
		if it.Label == "Lines" {
			hasLines = true
		}
	}
	if !hasLines {
		t.Fatalf("expected _fwCmd.Lines completion, got %+v", cmdItems)
	}

	// 4. Local struct variable completion
	varURI := "file:///tmp/var_test.fw"
	srv.openDoc(varURI, "package main\ntype User struct { Name string }\nfunc f(u *User) {\n\t_ = u.\n}\n")
	varResp := srv.completion(&id, varURI, position{Line: 3, Character: 7})
	var varItems []completionItem
	if err := json.Unmarshal(varResp.Result, &varItems); err != nil {
		t.Fatalf("unmarshal var completions: %v", err)
	}
	hasName := false
	for _, it := range varItems {
		if it.Label == "Name" {
			hasName = true
		}
	}
	if !hasName {
		t.Fatalf("expected User.Name completion on local variable u, got %+v", varItems)
	}
}

func TestParseDiagnosticPosition(t *testing.T) {
	line, col := parseDiagnosticPosition("parse errors in ferrous-wheel source:\nfoo.fw:12:5: unexpected syntax")
	if line != 11 || col != 4 {
		t.Fatalf("expected (11, 4), got (%d, %d)", line, col)
	}
	line2, col2 := parseDiagnosticPosition("line 3:9: cannot assign to immutable binding 'x'")
	if line2 != 2 || col2 != 8 {
		t.Fatalf("expected (2, 8), got (%d, %d)", line2, col2)
	}
}

func findPositionOf(src, needle string) position {
	idx := strings.Index(src, needle)
	if idx < 0 {
		return position{}
	}
	prefix := src[:idx]
	line := strings.Count(prefix, "\n")
	lastNL := strings.LastIndexByte(prefix, '\n')
	col := idx - (lastNL + 1)
	return position{Line: line, Character: col}
}

func TestLSPPolyglotAndProofHoversAndDiagnostics(t *testing.T) {
	src := `package main

theorem sq_pos(x: int) proves x*x >= 0 by algebra

fn runtime_parity(x: int) -> (res int)
	requires x >= 0
	ensures res%2 == 0
{
	if x%2 == 0 {
		return x
	}
	return x + 1
}

schema! {
	table users {
		id: int, pk
		name: text
		age: int
	}
}

island Badge(title: string) => gsx` + "`<span>{title}</span>`" + `

fn demo() {
	q := sql` + "`SELECT id, name FROM users WHERE age >= 20 ORDER BY id LIMIT 2`" + `
	sh := selena` + "`material M { param tint : vec3\nsurface(g) -> color { return vec4(tint, 1.0) } }`" + `
	k := elio` + "`@group(0) @binding(0) storage read_write dst: []f32;\n@workgroup(64) kernel k(gid: global_invocation_id) { dst[gid.x] = 1.0; }`" + `
	ui := gsx` + "`<div><b>ok</b></div>`" + `
	_, _, _, _ = q, sh, k, ui
}
`
	var out strings.Builder
	srv := newLSPServer(&out)
	uri := "file:///tmp/polyglot_lsp.fw"
	srv.openDoc(uri, src)

	checkHover := func(needle string, wants ...string) {
		t.Helper()
		pos := findPositionOf(src, needle)
		id := json.RawMessage("10")
		resp := srv.hover(&id, hoverParams{
			TextDocument: struct{ URI string }{URI: uri},
			Position:     pos,
		})
		if resp == nil || resp.Result == nil {
			t.Fatalf("hover(%q at %+v) returned nil", needle, pos)
		}
		var hr hoverResult
		if err := json.Unmarshal(resp.Result, &hr); err != nil {
			t.Fatalf("unmarshal hover(%q): %v", needle, err)
		}
		for _, want := range wants {
			if !strings.Contains(hr.Contents.Value, want) {
				t.Fatalf("hover(%q) missing %q in:\n%s", needle, want, hr.Contents.Value)
			}
		}
	}

	checkHover("sql`", "SQL Query Preview", "|")
	checkHover("selena`", "Selena Material", "Std140")
	checkHover("elio`", "Elio Compute Kernel", "Gather-Eligible")
	checkHover("gsx`<div>", "GoSX")
	checkHover("island Badge", "GoSX")
	checkHover("theorem sq_pos", "Proof Obligation", "proved")

	// Verify Severity 3 Info diagnostic emitted for runtime-guarded ensures
	srv.publishDiagnostics(uri)
	srv.mu.Lock()
	diags := srv.lastDiags[uri]
	srv.mu.Unlock()
	foundInfo := false
	for _, d := range diags {
		if d.Severity == 3 && strings.Contains(d.Message, "runtime_parity") {
			foundInfo = true
		}
	}
	if !foundInfo {
		t.Fatalf("expected Severity 3 runtime-fallback info diagnostic for runtime_parity, got %+v", diags)
	}

	// Verify schema! hover & dot-completions on q/ui/sh/k
	checkHover("schema!", "Embedded SQL Schema", "PRIMARY KEY")

	checkDotCompletion := func(lineNeedle string, wantLabels ...string) {
		t.Helper()
		lines := strings.Split(src, "\n")
		for lnIdx, ln := range lines {
			if strings.Contains(ln, lineNeedle) {
				// Use an updated copy of src with `q.` etc.
				mutSrc := strings.Replace(src, lineNeedle, strings.Replace(lineNeedle, "_", strings.Split(strings.TrimSpace(lineNeedle), " ")[0], 1), 1)
				_ = mutSrc
				_ = lnIdx
			}
		}
	}
	_ = checkDotCompletion

	compSrc := `package main

schema! {
	table users {
		id: int, pk
	}
}

component Panel(title: string) {
	return gsx` + "`<div>{title}</div>`" + `
}

fn demo() {
	let q = sql` + "`SELECT id FROM users`" + `
	let sh = selena` + "`material M { param s : float\nsurface(g) -> color { return vec4(s,s,s,1.0) } }`" + `
	let k = elio` + "`@group(0) @binding(0) storage read_write dst: []f32;\n@workgroup(8) kernel k(gid: global_invocation_id) { dst[gid.x] = 1.0; }`" + `
	let ui = gsx` + "`<span>hi</span>`" + `
	_ = q.
	_ = sh.
	_ = k.
	_ = ui.
}
`
	compURI := "file:///tmp/polyglot_comp_lsp.fw"
	srv.openDoc(compURI, compSrc)

	assertComp := func(needle, wantLabel string) {
		t.Helper()
		pos := findPositionOf(compSrc, needle)
		pos.Character += len(needle)
		id := json.RawMessage("99")
		resp := srv.completion(&id, compURI, pos)
		var items []completionItem
		if err := json.Unmarshal(resp.Result, &items); err != nil {
			t.Fatalf("unmarshal completion(%q): %v", needle, err)
		}
		for _, it := range items {
			if it.Label == wantLabel {
				return
			}
		}
		t.Fatalf("completion after %q missing %q, got %+v", needle, wantLabel, items)
	}
	assertComp("_ = q.", "QuestionSQL")
	assertComp("_ = sh.", "Pack")
	assertComp("_ = k.", "DispatchGroups")
	assertComp("_ = ui.", "Render")

	// DocumentSymbols on a valid file should include Panel, PanelProps, Badge, and demo from collectComponent
	symURI := fileURI(filepath.Join(t.TempDir(), "sym.fw"))
	srv.openDoc(symURI, `package main

island Badge(label: string) => gsx`+"`<span>{label}</span>`"+`

component Panel(title: string) {
	return gsx`+"`<div>{title}<Badge label=\"ok\"/></div>`"+`
}

fn demo() {
	_ = Panel(PanelProps{Title: "Hi"})
}
`)
	idSym := json.RawMessage("100")
	symResp := srv.documentSymbols(&idSym, symURI)
	if symResp == nil || !strings.Contains(string(symResp.Result), `"PanelProps"`) || !strings.Contains(string(symResp.Result), `"Panel"`) || !strings.Contains(string(symResp.Result), `"Badge"`) {
		t.Fatalf("expected Panel, PanelProps, and Badge in documentSymbols, got %s", string(symResp.Result))
	}
}

func TestLSPProofBoundedDiagnosticAndHover(t *testing.T) {
	srv := newTestServer()
	src := `package main

fn double(x: int) -> int => x + x
theorem sample_int(x: int) requires x >= 0 proves double(x) >= 0 by decide
`
	uri := fileURI(filepath.Join(t.TempDir(), "bounded.fw"))
	srv.openDoc(uri, src)
	srv.publishDiagnostics(uri)

	srv.mu.Lock()
	diags := srv.lastDiags[uri]
	srv.mu.Unlock()
	sawWarn := false
	for _, d := range diags {
		if d.Severity == 2 && strings.Contains(d.Message, "sample_int") {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatalf("expected warning diagnostic (severity=2) for ProofBounded theorem, got %+v", diags)
	}

	id := json.RawMessage("101")
	pos := findPositionOf(src, "theorem sample_int")
	hoverResp := srv.hover(&id, hoverParams{
		TextDocument: struct{ URI string }{URI: uri},
		Position:     pos,
	})
	if hoverResp == nil || !strings.Contains(string(hoverResp.Result), "bounded-tested") {
		t.Fatalf("expected bounded-tested hover badge, got %v", hoverResp)
	}
}

func TestLSPCodeActionInlayHintAndJSONCompletion(t *testing.T) {
	srv := newTestServer()
	src := `package main

fn double(x: int) -> int => x + x
theorem sample_int(x: int) requires x >= 0 proves double(x) >= 0 by decide

func demo() {
	let mut count = 42
	_ = count
}
`
	uri := fileURI(filepath.Join(t.TempDir(), "actions.fw"))
	srv.openDoc(uri, src)

	// codeAction should offer "Remove unused mut" when range omits filter or covers line 6
	caResp := srv.send("textDocument/codeAction", 201, map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
	})
	if caResp == nil || !strings.Contains(string(caResp.Result), "Remove unused mut") {
		t.Fatalf("expected Remove unused mut code action with omitted range, got %v", caResp)
	}
	caLineResp := srv.send("textDocument/codeAction", 203, map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"range": map[string]interface{}{
			"start": map[string]int{"line": 6, "character": 0},
			"end":   map[string]int{"line": 6, "character": 20},
		},
	})
	if caLineResp == nil || !strings.Contains(string(caLineResp.Result), "Remove unused mut") {
		t.Fatalf("expected Remove unused mut code action on line 6, got %v", caLineResp)
	}
	// Cursor at 0:0 must NOT dump line-6 actions
	caZeroResp := srv.send("textDocument/codeAction", 204, map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"range": map[string]interface{}{
			"start": map[string]int{"line": 0, "character": 0},
			"end":   map[string]int{"line": 0, "character": 0},
		},
	})
	if caZeroResp == nil || strings.Contains(string(caZeroResp.Result), "Remove unused mut") {
		t.Fatalf("expected 0:0 range not to include line-6 code action, got %s", string(caZeroResp.Result))
	}

	// inlayHint should include inferred type for `count` and proof badge for `sample_int`
	ihResp := srv.send("textDocument/inlayHint", 202, map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"range": map[string]interface{}{
			"start": map[string]int{"line": 0, "character": 0},
			"end":   map[string]int{"line": 10, "character": 0},
		},
	})
	if ihResp == nil {
		t.Fatal("nil inlayHint response")
	}
	ihStr := string(ihResp.Result)
	if !strings.Contains(ihStr, ": int") || !strings.Contains(ihStr, "bounded") {
		t.Fatalf("expected type and proof inlay hints, got %s", ihStr)
	}

	// cmd completion should document JSON(&dst) overload
	foundJSON := false
	for _, it := range fwCmdCompletionItems() {
		if it.Label == "JSON" && strings.Contains(it.Detail, "dst any") {
			foundJSON = true
		}
	}
	if !foundJSON {
		t.Fatalf("expected JSON(&dst) overload in fwCmdCompletionItems")
	}
}

func TestLSPHardeningRegressions(t *testing.T) {
	// 1. readLSPMessage: case-insensitive Content-Length and bounds checking.
	body, err := readLSPMessage(bufio.NewReader(strings.NewReader("content-length: 2\r\n\r\n{}")))
	if err != nil || string(body) != "{}" {
		t.Fatalf("case-insensitive readLSPMessage = (%q, %v)", body, err)
	}
	for _, bad := range []string{
		"Content-Length: 0\r\n\r\n",
		"Content-Length: -4\r\n\r\n",
		"Content-Length: abc\r\n\r\n",
		fmt.Sprintf("Content-Length: %d\r\n\r\n", maxLSPContentLength+1),
	} {
		if _, err := readLSPMessage(bufio.NewReader(strings.NewReader(bad))); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}

	// 2. UTF-16 <-> UTF-8 conversion and CRLF handling.
	src := []byte("let s = \"😀\"; foo\r\nbar\r\n")
	fooByte := uint32(strings.Index(string(src), "foo"))
	pos := offsetToPositionUTF16(src, fooByte)
	// "let s = \"" (9) + 😀 (2 UTF-16 units) + "\"; " (3) = 14
	if pos.Line != 0 || pos.Character != 14 {
		t.Fatalf("offsetToPositionUTF16 = %+v, want {Line:0 Character:14}", pos)
	}
	if back := positionUTF16ToByteOffset(src, pos); uint32(back) != fooByte {
		t.Fatalf("positionUTF16ToByteOffset = %d, want %d", back, fooByte)
	}
	if got := wordAt(string(src), pos); got != "foo" {
		t.Fatalf("wordAt UTF-16 pos = %q, want foo", got)
	}
	if got := wordAtPosition("abc\r", -1); got != "" {
		t.Fatalf("expected negative col to return empty string, got %q", got)
	}
	if got := wordAt(string(src), position{Line: -1, Character: 0}); got != "" {
		t.Fatalf("expected negative line to return empty string, got %q", got)
	}
	if got := nodeAtPosition(nil, position{Line: -1, Character: -1}); got != nil {
		t.Fatalf("expected nil for negative nodeAtPosition")
	}

	// 3. Windows URI round-trip.
	if got := uriForPath("C:\\work\\main.fw"); got != "file:///C:/work/main.fw" {
		t.Fatalf("uriForPath windows = %q", got)
	}
	wantPath := "C:/work/main.fw"
	if runtime.GOOS == "windows" {
		wantPath = `C:\work\main.fw`
	}
	if got := filePathForURI("file:///C:/work/main.fw"); got != wantPath {
		t.Fatalf("filePathForURI = %q, want %q", got, wantPath)
	}
	if got := filePathForURI("file:///c%3A/work/main.fw"); strings.ToLower(got) != strings.ToLower(wantPath) {
		t.Fatalf("filePathForURI encoded = %q, want %q", got, wantPath)
	}

	// 4. Clean didOpen emits [] (not null), didClose clears diagnostics & lastDiags,
	//    didChange uses last ContentChanges entry, and didChangeConfiguration accepts nested form.
	var wire strings.Builder
	srv := newLSPServer(&wire)
	uri := "file:///clean.fw"
	srv.handle(&jsonrpcMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/didOpen",
		Params:  json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q,"text":"package main\nfunc main(){}\n"}}`, uri)),
	})
	if strings.Contains(wire.String(), `"diagnostics":null`) || !strings.Contains(wire.String(), `"diagnostics":[]`) {
		t.Fatalf("expected empty diagnostics array (never null), got: %s", wire.String())
	}

	// didChange with multiple entries uses the last one.
	srv.handle(&jsonrpcMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/didChange",
		Params:  json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"contentChanges":[{"text":"BROKEN {{{"},{"text":"package main\nfunc ok(){}\n"}]}`, uri)),
	})
	srv.mu.Lock()
	docText := srv.docs[uri].text
	srv.mu.Unlock()
	if !strings.Contains(docText, "func ok()") {
		t.Fatalf("expected didChange to apply last entry, got %q", docText)
	}

	// Nested workspace/didChangeConfiguration updates mode and republishes open docs.
	wire.Reset()
	srv.handle(&jsonrpcMessage{
		JSONRPC: "2.0",
		Method:  "workspace/didChangeConfiguration",
		Params:  json.RawMessage(`{"settings":{"ferrous-wheel":{"verify":{"overflowMode":"bv64"}}}}`),
	})
	srv.mu.Lock()
	mode := srv.overflowMode
	srv.mu.Unlock()
	if mode != "bv64" {
		t.Fatalf("expected overflowMode=bv64 from nested settings, got %q", mode)
	}
	if !strings.Contains(wire.String(), "textDocument/publishDiagnostics") {
		t.Fatalf("expected diagnostics republished on config change, got %s", wire.String())
	}

	// Legacy flat settings.overflowMode also works.
	srv.handle(&jsonrpcMessage{
		JSONRPC: "2.0",
		Method:  "workspace/didChangeConfiguration",
		Params:  json.RawMessage(`{"settings":{"overflowMode":"checked"}}`),
	})
	srv.mu.Lock()
	mode = srv.overflowMode
	srv.mu.Unlock()
	if mode != "checked" {
		t.Fatalf("expected overflowMode=checked from flat settings, got %q", mode)
	}

	// didClose deletes lastDiags and emits empty diagnostics notification.
	wire.Reset()
	srv.handle(&jsonrpcMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/didClose",
		Params:  json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q}}`, uri)),
	})
	srv.mu.Lock()
	_, hasDiag := srv.lastDiags[uri]
	srv.mu.Unlock()
	if hasDiag {
		t.Fatal("expected lastDiags entry deleted on didClose")
	}
	if !strings.Contains(wire.String(), `"diagnostics":[]`) {
		t.Fatalf("expected clear diagnostics notification on didClose, got %s", wire.String())
	}

	// Completion with negative line/col returns empty list safely.
	id := json.RawMessage("300")
	srv.openDoc(uri, "package main\n")
	cResp := srv.completion(&id, uri, position{Line: -1, Character: -1})
	if cResp == nil || string(cResp.Result) != "[]" {
		t.Fatalf("expected [] for negative completion pos, got %+v", cResp)
	}
}

func TestLSPFrontierEmbeddedAndGenericCompletionsAndHover(t *testing.T) {
	srv := newTestServer()
	src := `package main

type Base struct {
	ID int
}

func (b Base) Tag() string {
	return "base"
}

type Derived struct {
	Base
	Label string
}

type Box[T any] struct {
	Value T
}

func demo(d Derived, b Box[string]) {
	_ = d.ID
	_ = d.Tag()
	_ = b.Value
	_ = d.
	_ = b.
}
`
	uri := fileURI(filepath.Join(t.TempDir(), "frontier.fw"))
	srv.openDoc(uri, src)

	id := json.RawMessage("401")
	findComp := func(needle string) []completionItem {
		t.Helper()
		pos := findPositionOf(src, needle)
		pos.Character += len(needle)
		resp := srv.completion(&id, uri, pos)
		var items []completionItem
		if err := json.Unmarshal(resp.Result, &items); err != nil {
			t.Fatalf("unmarshal completions for %q: %v", needle, err)
		}
		return items
	}

	// 1. Promoted embedded struct field & method completion.
	dItems := findComp("_ = d.")
	var sawID, sawTag, sawLabel bool
	for _, it := range dItems {
		switch it.Label {
		case "ID":
			if it.Kind == 5 && strings.Contains(it.Detail, "int") {
				sawID = true
			}
		case "Tag":
			if it.Kind == 2 && strings.Contains(it.Detail, "string") {
				sawTag = true
			}
		case "Label":
			if it.Kind == 5 && strings.Contains(it.Detail, "string") {
				sawLabel = true
			}
		}
	}
	if !sawID || !sawTag || !sawLabel {
		t.Fatalf("expected promoted field ID (Kind 5), method Tag (Kind 2), and own field Label on Derived, got %+v", dItems)
	}

	// 2. Promoted field hover.
	idPos := findPositionOf(src, "d.ID")
	idPos.Character += 2
	hResp := srv.hover(&id, hoverParams{
		TextDocument: struct{ URI string }{URI: uri},
		Position:     idPos,
	})
	var hRes hoverResult
	if hResp == nil || json.Unmarshal(hResp.Result, &hRes) != nil || !strings.Contains(hRes.Contents.Value, "int") {
		t.Fatalf("expected promoted hover d.ID to show int, got %+v", hResp)
	}

	// 3. Generic Box[string] field completion & hover showing substituted `string`.
	bItems := findComp("_ = b.")
	sawValueString := false
	for _, it := range bItems {
		if it.Label == "Value" && it.Kind == 5 && it.Detail == "string" {
			sawValueString = true
		}
	}
	if !sawValueString {
		t.Fatalf("expected Box[string].Value completion with detail 'string', got %+v", bItems)
	}

	valPos := findPositionOf(src, "b.Value")
	valPos.Character += 2
	bvResp := srv.hover(&id, hoverParams{
		TextDocument: struct{ URI string }{URI: uri},
		Position:     valPos,
	})
	var bvRes hoverResult
	if bvResp == nil || json.Unmarshal(bvResp.Result, &bvRes) != nil || !strings.Contains(bvRes.Contents.Value, "string") {
		t.Fatalf("expected hover b.Value on Box[string] to show substituted string, got %+v", bvResp)
	}
}

func TestLSPFrontierCrossFileProofDiagnosticsAndHover(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.fw")
	bPath := filepath.Join(dir, "b.fw")
	aSrc := "package main\n\nlocked fn lockA() {\n\tlockB()\n}\n"
	bSrc := "package main\n\nlocked fn lockB() {\n\tlockA()\n}\n"
	if err := os.WriteFile(aPath, []byte(aSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte(bSrc), 0644); err != nil {
		t.Fatal(err)
	}

	aURI := fileURI(aPath)
	bURI := fileURI(bPath)
	srv := newTestServer()
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{URI: aURI, Text: aSrc},
	})

	srv.mu.Lock()
	diags := srv.lastDiags[aURI]
	srv.mu.Unlock()
	sawCycle := false
	for _, d := range diags {
		if d.Severity == 1 && (strings.Contains(strings.ToLower(d.Message), "lock") || strings.Contains(strings.ToLower(d.Message), "cycle") || strings.Contains(strings.ToLower(d.Message), "deadlock")) {
			sawCycle = true
		}
	}
	if !sawCycle {
		t.Fatalf("expected cross-file lock-order cycle error diagnostic on a.fw, got %+v", diags)
	}

	// Updating b.fw to break the cycle should invalidate directory verify cache.
	srv.sendNotification("textDocument/didOpen", didOpenParams{
		TextDocument: textDocumentItem{URI: bURI, Text: "package main\n\nlocked fn lockB() {\n}\n"},
	})
	srv.publishDiagnostics(aURI)
	srv.mu.Lock()
	afterDiags := srv.lastDiags[aURI]
	srv.mu.Unlock()
	for _, d := range afterDiags {
		if d.Severity == 1 {
			t.Fatalf("expected cross-file lock cycle diagnostic to clear after b.fw edit, got %+v", afterDiags)
		}
	}
}
