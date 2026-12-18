package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	gotreesitter "github.com/odvcencio/gotreesitter"
	ferrouswheel "m31labs.dev/ferrous-wheel"
)

// --- JSON-RPC 2.0 types ---

type jsonrpcMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *jsonrpcError    `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// --- LSP types (minimal subset) ---

type initializeResult struct {
	Capabilities serverCapabilities `json:"capabilities"`
}

type serverCapabilities struct {
	TextDocumentSync   int  `json:"textDocumentSync"`
	HoverProvider      bool `json:"hoverProvider"`
	CompletionProvider *struct {
		TriggerChars []string `json:"triggerCharacters,omitempty"`
	} `json:"completionProvider,omitempty"`
	DefinitionProvider         bool `json:"definitionProvider"`
	DocumentSymbolProvider     bool `json:"documentSymbolProvider"`
	DocumentFormattingProvider bool `json:"documentFormattingProvider"`
}

type textEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type textDocumentItem struct {
	URI  string `json:"uri"`
	Text string `json:"text"`
}

type didOpenParams struct {
	TextDocument textDocumentItem `json:"textDocument"`
}

type didChangeParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	ContentChanges []struct {
		Text string `json:"text"`
	} `json:"contentChanges"`
}

type didSaveParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

type hoverParams struct {
	TextDocument struct{ URI string } `json:"textDocument"`
	Position     position             `json:"position"`
}

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type hoverResult struct {
	Contents markupContent `json:"contents"`
}

type markupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type diagnostic struct {
	Range    lspRange `json:"range"`
	Message  string   `json:"message"`
	Severity int      `json:"severity"`
}

type lspRange struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

// --- Document state ---

type document struct {
	uri   string
	path  string
	dir   string
	text  string
	env   *ferrouswheel.TypeEnv
	tree  *gotreesitter.Tree
	lang  *gotreesitter.Language
	src   []byte
	dirty bool
}

type directoryState struct {
	env   *ferrouswheel.TypeEnv
	dirty bool
}

// --- Server ---

type lspServer struct {
	mu        sync.Mutex
	docs      map[string]*document
	dirs      map[string]*directoryState
	writer    io.Writer
	lastDiags map[string][]diagnostic
}

func newLSPServer(w io.Writer) *lspServer {
	return &lspServer{
		docs:      make(map[string]*document),
		dirs:      make(map[string]*directoryState),
		writer:    w,
		lastDiags: make(map[string][]diagnostic),
	}
}

func (s *lspServer) handle(msg *jsonrpcMessage) *jsonrpcMessage {
	switch msg.Method {
	case "initialize":
		caps := serverCapabilities{
			TextDocumentSync:           1, // full sync
			HoverProvider:              true,
			DefinitionProvider:         true,
			DocumentSymbolProvider:     true,
			DocumentFormattingProvider: true,
			CompletionProvider: &struct {
				TriggerChars []string `json:"triggerCharacters,omitempty"`
			}{TriggerChars: []string{"."}},
		}
		return s.respond(msg.ID, initializeResult{Capabilities: caps})

	case "initialized":
		return nil

	case "shutdown":
		return s.respond(msg.ID, nil)

	case "exit":
		os.Exit(0)
		return nil

	case "textDocument/didOpen":
		var p didOpenParams
		json.Unmarshal(msg.Params, &p)
		s.openDoc(p.TextDocument.URI, p.TextDocument.Text)
		return nil

	case "textDocument/didChange":
		var p didChangeParams
		json.Unmarshal(msg.Params, &p)
		if len(p.ContentChanges) > 0 {
			s.updateDoc(p.TextDocument.URI, p.ContentChanges[0].Text)
		}
		return nil

	case "textDocument/didSave":
		var p didSaveParams
		json.Unmarshal(msg.Params, &p)
		s.saveDoc(p.TextDocument.URI)
		return nil

	case "textDocument/didClose":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
		}
		json.Unmarshal(msg.Params, &p)
		s.closeDoc(p.TextDocument.URI)
		return nil

	case "textDocument/hover":
		var p hoverParams
		json.Unmarshal(msg.Params, &p)
		return s.hover(msg.ID, p)

	case "textDocument/completion":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
			Position     position             `json:"position"`
		}
		json.Unmarshal(msg.Params, &p)
		return s.completion(msg.ID, p.TextDocument.URI, p.Position)

	case "textDocument/definition":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
			Position     position             `json:"position"`
		}
		json.Unmarshal(msg.Params, &p)
		return s.definition(msg.ID, p.TextDocument.URI, p.Position)

	case "textDocument/documentSymbol":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
		}
		json.Unmarshal(msg.Params, &p)
		return s.documentSymbols(msg.ID, p.TextDocument.URI)

	case "textDocument/formatting":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
		}
		json.Unmarshal(msg.Params, &p)
		return s.formatting(msg.ID, p.TextDocument.URI)

	default:
		if msg.ID != nil {
			return s.respondError(msg.ID, -32601, "method not found: "+msg.Method)
		}
		return nil
	}
}

func (s *lspServer) openDoc(uri, text string) {
	s.mu.Lock()
	if previous := s.docs[uri]; previous != nil {
		previous.tree.Release()
	}
	s.docs[uri] = &document{
		uri:   uri,
		path:  filePathForURI(uri),
		dir:   dirForURI(uri),
		text:  text,
		dirty: true,
	}
	s.markDirDirtyLocked(dirForURI(uri))
	s.mu.Unlock()
}

func (s *lspServer) updateDoc(uri, text string) {
	s.mu.Lock()
	if doc, ok := s.docs[uri]; ok {
		doc.text = text
		doc.dirty = true
		s.markDirDirtyLocked(doc.dir)
	} else {
		s.docs[uri] = &document{
			uri:   uri,
			path:  filePathForURI(uri),
			dir:   dirForURI(uri),
			text:  text,
			dirty: true,
		}
		s.markDirDirtyLocked(dirForURI(uri))
	}
	s.mu.Unlock()
}

func (s *lspServer) saveDoc(uri string) {
	s.publishDiagnostics(uri)
}

func filePathForURI(uri string) string {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return ""
	}
	return parsed.Path
}

func dirForURI(uri string) string {
	path := filePathForURI(uri)
	if path == "" {
		return ""
	}
	return filepath.Dir(path)
}

func uriForPath(path string) string {
	if path == "" {
		return ""
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func parseDocument(text string) (*gotreesitter.Tree, *gotreesitter.Language, []byte, error) {
	lang, err := ferrouswheel.GetFWLanguage()
	if err != nil {
		return nil, nil, nil, err
	}
	src := []byte(text)
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(src)
	if err != nil {
		return nil, nil, nil, err
	}
	return tree, lang, src, nil
}

func (s *lspServer) directoryStateLocked(dir string) *directoryState {
	state, ok := s.dirs[dir]
	if !ok {
		state = &directoryState{dirty: true}
		s.dirs[dir] = state
	}
	return state
}

func (s *lspServer) markDirDirtyLocked(dir string) {
	s.directoryStateLocked(dir).dirty = true
}

func (s *lspServer) gatherDirSourcesLocked(dir string) map[string][]byte {
	files := make(map[string][]byte)
	if dir != "" {
		matches, err := filepath.Glob(filepath.Join(dir, "*.fw"))
		if err == nil {
			for _, match := range matches {
				src, readErr := os.ReadFile(match)
				if readErr == nil {
					files[match] = src
				}
			}
		}
	}
	for _, doc := range s.docs {
		if doc.dir != dir || doc.path == "" {
			continue
		}
		files[doc.path] = []byte(doc.text)
	}
	return files
}

func (s *lspServer) buildDirEnvLocked(dir string) *ferrouswheel.TypeEnv {
	files := s.gatherDirSourcesLocked(dir)
	if len(files) == 0 {
		return ferrouswheel.NewTypeEnv()
	}
	env, err := ferrouswheel.CollectTypesMulti(files)
	if err != nil {
		return ferrouswheel.NewTypeEnv()
	}
	moduleDir := ""
	if dir != "" {
		moduleDir = ferrouswheel.FindModuleDir(filepath.Join(dir, "dummy.fw"))
	}
	if err := env.LoadCollectedImports(moduleDir); err != nil {
		return env
	}
	return env
}

func (s *lspServer) ensureDocBuiltLocked(uri string) (*document, bool) {
	doc, ok := s.docs[uri]
	if !ok {
		return nil, false
	}
	if doc.dirty || doc.tree == nil {
		doc.tree.Release()
		doc.tree, doc.lang, doc.src, _ = parseDocument(doc.text)
	}
	dirState := s.directoryStateLocked(doc.dir)
	if dirState.dirty || dirState.env == nil || doc.env == nil {
		dirState.env = s.buildDirEnvLocked(doc.dir)
		dirState.dirty = false
		for _, sibling := range s.docs {
			if sibling.dir == doc.dir {
				sibling.env = dirState.env
			}
		}
	}
	doc.env = dirState.env
	if doc.tree != nil && doc.lang != nil && doc.env != nil {
		if autoImports := ferrouswheel.DetectScriptAutoImports(doc.tree.RootNode(), doc.lang, doc.src); len(autoImports) > 0 {
			moduleDir := ""
			if doc.dir != "" {
				moduleDir = ferrouswheel.FindModuleDir(filepath.Join(doc.dir, "dummy.fw"))
			}
			_ = doc.env.LoadImports(autoImports, moduleDir)
		}
	}
	doc.dirty = false
	return doc, true
}

func (s *lspServer) closeDoc(uri string) {
	s.mu.Lock()
	if doc, ok := s.docs[uri]; ok {
		doc.tree.Release()
		delete(s.docs, uri)
		s.markDirDirtyLocked(doc.dir)
	}
	s.mu.Unlock()
}

func (s *lspServer) publishDiagnostics(uri string) {
	var diags []diagnostic
	s.mu.Lock()
	doc, ok := s.docs[uri]
	if !ok {
		s.mu.Unlock()
		return
	}
	text := doc.text
	path := doc.path
	s.mu.Unlock()

	// Run lint and collect diagnostics
	lintDiags, lintErr := ferrouswheel.Lint([]byte(text))
	if lintErr == nil {
		for _, ld := range lintDiags {
			line := ld.Line - 1
			col := ld.Col - 1
			if line < 0 {
				line = 0
			}
			if col < 0 {
				col = 0
			}
			sev := 3 // info
			switch ld.Severity {
			case ferrouswheel.LintError:
				sev = 1
			case ferrouswheel.LintWarning:
				sev = 2
			}
			diags = append(diags, diagnostic{
				Range: lspRange{
					Start: position{Line: line, Character: col},
					End:   position{Line: line, Character: col + 1},
				},
				Message:  fmt.Sprintf("[%s] %s", ld.Rule, ld.Message),
				Severity: sev,
			})
		}
	}

	_, warnings, err := ferrouswheel.TranspileWithOptions([]byte(text), ferrouswheel.TranspileOptions{
		SourceFile: path,
		LintRan:    true,
	})
	if err != nil {
		line, col := parseDiagnosticPosition(err.Error())
		diags = append(diags, diagnostic{
			Range:    lspRange{Start: position{line, col}, End: position{line, col + 1}},
			Message:  err.Error(),
			Severity: 1,
		})
	} else {
		for _, warning := range warnings {
			line := warning.Line - 1
			col := warning.Col - 1
			if line < 0 {
				line = 0
			}
			if col < 0 {
				col = 0
			}
			diags = append(diags, diagnostic{
				Range: lspRange{
					Start: position{Line: line, Character: col},
					End:   position{Line: line, Character: col + 1},
				},
				Message:  warning.Message,
				Severity: 2,
			})
		}
		if report, verr := ferrouswheel.VerifySource([]byte(text), ferrouswheel.VerifyOptions{}); verr == nil && report != nil {
			for _, it := range report.Items {
				if it.Status != ferrouswheel.ProofRuntime && it.Status != ferrouswheel.ProofDisproved && it.Status != ferrouswheel.ProofBounded {
					continue
				}
				line := it.Line - 1
				col := it.Col - 1
				if line < 0 {
					line = 0
				}
				if col < 0 {
					col = 0
				}
				sev := 3 // Information hint for runtime fallback
				msg := fmt.Sprintf("[%s] %s: %s (%s)", it.Kind, it.Name, it.Detail, it.Tactic)
				if it.Status == ferrouswheel.ProofBounded {
					sev = 2 // Warning for bounded-tested (non-universal) proof
				}
				if it.Status == ferrouswheel.ProofDisproved {
					sev = 1
					if it.Counterexample != "" {
						msg += fmt.Sprintf(" [counterexample: %s]", it.Counterexample)
					}
				}
				diags = append(diags, diagnostic{
					Range: lspRange{
						Start: position{Line: line, Character: col},
						End:   position{Line: line, Character: col + 1},
					},
					Message:  msg,
					Severity: sev,
				})
			}
		}
	}
	s.mu.Lock()
	s.lastDiags[uri] = diags
	s.mu.Unlock()

	params := map[string]interface{}{
		"uri":         uri,
		"diagnostics": diags,
	}
	s.notify("textDocument/publishDiagnostics", params)
}

func (s *lspServer) hover(id *json.RawMessage, p hoverParams) *jsonrpcMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, ok := s.ensureDocBuiltLocked(p.TextDocument.URI)
	if !ok {
		return s.respond(id, nil)
	}

	var root *gotreesitter.Node
	if doc.tree != nil {
		root = doc.tree.RootNode()
	}
	node := nodeAtPosition(root, p.Position)
	if node != nil && doc.lang != nil {
		for cur := node; cur != nil; cur = cur.Parent() {
			switch cur.Type(doc.lang) {
			case "sql_query":
				if preview := ferrouswheel.PreviewSQLAtNode(root, cur, doc.lang, doc.src, doc.env); preview != "" {
					return s.respond(id, hoverResult{
						Contents: markupContent{Kind: "markdown", Value: preview},
					})
				}
			case "schema_block", "schema_table":
				if preview := ferrouswheel.FormatSchemaHover(cur, doc.lang, doc.src); preview != "" {
					return s.respond(id, hoverResult{
						Contents: markupContent{Kind: "markdown", Value: preview},
					})
				}
			case "selena_shader":
				if preview := ferrouswheel.FormatSelenaHover(cur, doc.lang, doc.src); preview != "" {
					return s.respond(id, hoverResult{
						Contents: markupContent{Kind: "markdown", Value: preview},
					})
				}
			case "elio_kernel":
				if preview := ferrouswheel.FormatElioHover(cur, doc.lang, doc.src); preview != "" {
					return s.respond(id, hoverResult{
						Contents: markupContent{Kind: "markdown", Value: preview},
					})
				}
			case "gsx_template":
				if preview := ferrouswheel.FormatGSXHover(cur, doc.lang, doc.src); preview != "" {
					return s.respond(id, hoverResult{
						Contents: markupContent{Kind: "markdown", Value: preview},
					})
				}
			case "component_declaration":
				if p.Position.Line == int(cur.StartPoint().Row) {
					if preview := ferrouswheel.FormatGSXHover(cur, doc.lang, doc.src); preview != "" {
						return s.respond(id, hoverResult{
							Contents: markupContent{Kind: "markdown", Value: preview},
						})
					}
				}
			case "theorem_declaration", "decreases_clause", "loop_invariant_clause", "invariant_statement":
				if report, verr := ferrouswheel.VerifySource(doc.src, ferrouswheel.VerifyOptions{}); verr == nil && report != nil {
					if md := report.FormatHoverForLine(int(cur.StartPoint().Row) + 1); md != "" {
						return s.respond(id, hoverResult{
							Contents: markupContent{Kind: "markdown", Value: "### Proof Obligation\n\n" + md},
						})
					}
				}
			}
		}
	}
	if node != nil && doc.env != nil && doc.lang != nil {
		typ, err := doc.env.ResolveAt(root, node, doc.lang, doc.src)
		if err == nil && typ != nil {
			label := nodeTextAt(doc.src, hoverLabelNode(node, doc.lang))
			if label == "" {
				label = nodeTextAt(doc.src, node)
			}
			val := fmt.Sprintf("```go\n%s %s\n```", label, typ.String())
			if report, verr := ferrouswheel.VerifySource(doc.src, ferrouswheel.VerifyOptions{}); verr == nil && report != nil {
				if md := report.FormatHoverForLine(p.Position.Line + 1); md != "" {
					val += "\n\n**Verification:**\n" + md
				}
			}
			return s.respond(id, hoverResult{
				Contents: markupContent{Kind: "markdown", Value: val},
			})
		}
	}

	if doc.env != nil {
		word := wordAt(doc.text, p.Position)
		if word != "" {
			if symbol, ok := doc.env.FindSymbol(word); ok && symbol.Type != nil {
				return s.respond(id, hoverResult{
					Contents: markupContent{Kind: "markdown", Value: fmt.Sprintf("```go\n%s %s\n```", word, symbol.Type.String())},
				})
			}
		}
	}

	return s.respond(id, nil)
}

// completionItem represents a single LSP completion suggestion.
type completionItem struct {
	Label  string `json:"label"`
	Kind   int    `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

func (s *lspServer) completion(id *json.RawMessage, uri string, pos position) *jsonrpcMessage {
	s.mu.Lock()
	doc, ok := s.ensureDocBuiltLocked(uri)
	s.mu.Unlock()
	if !ok {
		return s.respond(id, []completionItem{})
	}

	lines := strings.Split(doc.text, "\n")
	if pos.Line >= len(lines) {
		return s.respond(id, []completionItem{})
	}
	line := lines[pos.Line]
	col := pos.Character

	var items []completionItem

	// Check if the character before cursor is '.' for member completion
	if col > 0 && col <= len(line) && line[col-1] == '.' {
		// Detect command template receiver: $`...`. or $"...".
		if col >= 2 && (line[col-2] == '`' || line[col-2] == '"') && strings.Contains(line[:col-1], "$") {
			return s.respond(id, fwCmdCompletionItems())
		}

		// Find the word before the dot
		dotPos := col - 1
		start := dotPos
		for start > 0 && isIdentChar(line[start-1]) {
			start--
		}
		prefix := line[start:dotPos]

		if prefix == "color" {
			return s.respond(id, fwColorCompletionItems())
		}

		if doc.env != nil && prefix != "" {
			// Check if prefix is a local variable or expression at cursor position
			if doc.tree != nil && doc.lang != nil {
				if prevNode := nodeAtPosition(doc.tree.RootNode(), position{Line: pos.Line, Character: max(0, dotPos-1)}); prevNode != nil {
					if typ, err := doc.env.ResolveAt(doc.tree.RootNode(), prevNode, doc.lang, doc.src); err == nil && typ != nil {
						if isFWCmdType(typ) {
							return s.respond(id, fwCmdCompletionItems())
						}
						if polyItems := fwPolyglotCompletionItems(typ); len(polyItems) > 0 {
							return s.respond(id, polyItems)
						}
						items = appendStructFieldCompletions(items, doc.env, typ)
					}
				}
			}
			// Check if it's a struct type name - offer fields
			if len(items) == 0 {
				if st, err := doc.env.LookupStruct(prefix); err == nil {
					for fname := range st.Fields {
						items = append(items, completionItem{
							Label:  fname,
							Kind:   5, // Field
							Detail: st.Fields[fname].String(),
						})
					}
				}
			}
			// Check if it's an imported (or script auto-imported) package - offer exports
			imports := doc.env.Imports()
			if imp, ok := imports[prefix]; ok {
				for name, fn := range imp.Funcs {
					items = append(items, completionItem{
						Label:  name,
						Kind:   3, // Function
						Detail: fn.String(),
					})
				}
				for name, typ := range imp.Types {
					items = append(items, completionItem{
						Label:  name,
						Kind:   22, // Struct
						Detail: typ.String(),
					})
				}
			}
		}
		return s.respond(id, items)
	}

	// Default: offer all known functions, structs, and enums
	if doc.env != nil {
		for name, fn := range doc.env.Funcs() {
			items = append(items, completionItem{
				Label:  name,
				Kind:   3, // Function
				Detail: fn.String(),
			})
		}
		for name := range doc.env.Structs() {
			items = append(items, completionItem{
				Label: name,
				Kind:  22, // Struct
			})
		}
		for name := range doc.env.Enums() {
			items = append(items, completionItem{
				Label: name,
				Kind:  13, // Enum
			})
		}
	}

	return s.respond(id, items)
}

// locationResult represents an LSP Location for go-to-definition.
type locationResult struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

func (s *lspServer) definition(id *json.RawMessage, uri string, pos position) *jsonrpcMessage {
	s.mu.Lock()
	doc, ok := s.ensureDocBuiltLocked(uri)
	s.mu.Unlock()
	if !ok {
		return s.respond(id, nil)
	}

	word := wordAt(doc.text, pos)
	if word == "" {
		return s.respond(id, nil)
	}
	if doc.env != nil {
		if symbol, ok := doc.env.FindSymbol(word); ok {
			targetURI := uri
			if symbol.Location.File != "" {
				targetURI = uriForPath(symbol.Location.File)
			}
			return s.respond(id, locationResult{
				URI:   targetURI,
				Range: lspRangeFromSource(symbol.Location),
			})
		}
	}

	return s.respond(id, nil)
}

func (s *lspServer) documentSymbols(id *json.RawMessage, uri string) *jsonrpcMessage {
	s.mu.Lock()
	doc, ok := s.ensureDocBuiltLocked(uri)
	s.mu.Unlock()
	if !ok {
		return s.respond(id, []interface{}{})
	}

	var symbols []map[string]interface{}
	if doc.env != nil {
		for _, symbol := range doc.env.FindFileSymbols(doc.path) {
			symbols = append(symbols, map[string]interface{}{
				"name":           symbolLabel(symbol),
				"kind":           lspSymbolKind(symbol.Kind),
				"range":          lspRangeFromSource(symbol.Location),
				"selectionRange": lspRangeFromSource(symbol.Location),
			})
		}
	}
	return s.respond(id, symbols)
}

func extractFuncName(line string) string {
	line = strings.TrimPrefix(line, "func ")
	if strings.HasPrefix(line, "(") {
		idx := strings.Index(line, ")")
		if idx < 0 {
			return ""
		}
		line = strings.TrimSpace(line[idx+1:])
	}
	idx := strings.IndexByte(line, '(')
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(line[:idx])
}

func wordAtPosition(line string, col int) string {
	if col >= len(line) {
		return ""
	}
	start, end := col, col
	for start > 0 && isIdentChar(line[start-1]) {
		start--
	}
	for end < len(line) && isIdentChar(line[end]) {
		end++
	}
	if start == end {
		return ""
	}
	return line[start:end]
}

func wordAt(text string, pos position) string {
	lines := strings.Split(text, "\n")
	if pos.Line < 0 || pos.Line >= len(lines) {
		return ""
	}
	return wordAtPosition(lines[pos.Line], pos.Character)
}

func nodeAtPosition(root *gotreesitter.Node, pos position) *gotreesitter.Node {
	if root == nil {
		return nil
	}
	point := gotreesitter.Point{Row: uint32(pos.Line), Column: uint32(pos.Character)}
	cursor := gotreesitter.NewTreeCursor(root, nil)
	for {
		if cursor.GotoFirstChildForPoint(point) < 0 {
			break
		}
	}
	node := cursor.CurrentNode()
	for node != nil && !node.IsNamed() {
		node = node.Parent()
	}
	return node
}

func hoverLabelNode(node *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if node == nil {
		return nil
	}
	parent := node.Parent()
	if parent == nil {
		return node
	}
	switch parent.Type(lang) {
	case "selector_expression", "safe_navigation":
		field := parent.ChildByFieldName("field", lang)
		if field != nil {
			return field
		}
	}
	return node
}

func nodeTextAt(src []byte, node *gotreesitter.Node) string {
	if node == nil {
		return ""
	}
	return string(src[node.StartByte():node.EndByte()])
}

func lspRangeFromSource(loc ferrouswheel.SourceRange) lspRange {
	startLine := loc.StartRow
	startCol := loc.StartCol
	endLine := loc.EndRow
	endCol := loc.EndCol
	if endLine < startLine || (endLine == startLine && endCol <= startCol) {
		endLine = startLine
		endCol = startCol + 1
	}
	return lspRange{
		Start: position{Line: startLine, Character: startCol},
		End:   position{Line: endLine, Character: endCol},
	}
}

func lspSymbolKind(kind ferrouswheel.SymbolKind) int {
	switch kind {
	case ferrouswheel.SymFunc:
		return 12
	case ferrouswheel.SymStruct:
		return 23
	case ferrouswheel.SymEnum:
		return 10
	case ferrouswheel.SymVar:
		return 13
	case ferrouswheel.SymConst:
		return 14
	case ferrouswheel.SymImpl:
		return 6
	default:
		return 13
	}
}

func symbolLabel(symbol ferrouswheel.SymbolInfo) string {
	return symbol.Name
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

var diagLineColRe = regexp.MustCompile(`(?:line\s+|:)(\d+):(\d+)`)

func parseDiagnosticPosition(msg string) (line, col int) {
	m := diagLineColRe.FindStringSubmatch(msg)
	if len(m) < 3 {
		return 0, 0
	}
	l, err1 := strconv.Atoi(m[1])
	c, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil || l <= 0 {
		return 0, 0
	}
	if c <= 0 {
		c = 1
	}
	return l - 1, c - 1
}

func (s *lspServer) formatting(id *json.RawMessage, uri string) *jsonrpcMessage {
	s.mu.Lock()
	doc, ok := s.docs[uri]
	text := ""
	if ok {
		text = doc.text
	}
	s.mu.Unlock()
	if !ok {
		return s.respond(id, []textEdit{})
	}
	formatted, err := ferrouswheel.Format([]byte(text))
	if err != nil || string(formatted) == text {
		return s.respond(id, []textEdit{})
	}
	lines := strings.Split(text, "\n")
	endLine := len(lines) - 1
	endChar := len(lines[endLine])
	return s.respond(id, []textEdit{{
		Range: lspRange{
			Start: position{Line: 0, Character: 0},
			End:   position{Line: endLine, Character: endChar},
		},
		NewText: string(formatted),
	}})
}

func isFWCmdType(typ ferrouswheel.Type) bool {
	if ptr, ok := typ.(*ferrouswheel.PointerType); ok {
		if named, ok := ptr.Elem.(*ferrouswheel.NamedType); ok && named.Name == "_fwCmd" {
			return true
		}
	}
	return false
}

func appendStructFieldCompletions(items []completionItem, env *ferrouswheel.TypeEnv, typ ferrouswheel.Type) []completionItem {
	for {
		ptr, ok := typ.(*ferrouswheel.PointerType)
		if !ok {
			break
		}
		typ = ptr.Elem
	}
	switch t := typ.(type) {
	case *ferrouswheel.StructType:
		for fname, ftype := range t.Fields {
			items = append(items, completionItem{Label: fname, Kind: 5, Detail: ftype.String()})
		}
	case *ferrouswheel.NamedType:
		if st, err := env.LookupStruct(t.Name); err == nil {
			for fname, ftype := range st.Fields {
				items = append(items, completionItem{Label: fname, Kind: 5, Detail: ftype.String()})
			}
		} else if t.Underlying != nil {
			return appendStructFieldCompletions(items, env, t.Underlying)
		}
	}
	return items
}

func fwCmdCompletionItems() []completionItem {
	methods := []struct{ name, detail string }{
		{"Text", "func() (string, error) — trimmed stdout"},
		{"Lines", "func() ([]string, error) — stdout lines"},
		{"Bytes", "func() ([]byte, error) — stdout bytes"},
		{"Raw", "func() (string, error) — untrimmed stdout"},
		{"Output", "func() (_fwCmdResult, error) — stdout, stderr, exit code"},
		{"Decode", "func(dst any) error — unmarshal JSON stdout"},
		{"Run", "func() error — stream to terminal"},
		{"Stream", "func() error — stream stdout and stderr live"},
		{"Tee", "func() (_fwCmdResult, error) — stream live and capture output"},
		{"Combined", "func() (string, error) — capture trimmed stdout and stderr"},
		{"JSON", "func() (map[string]any, error) — decode JSON stdout object"},
		{"Dig", "func(path ...any) (any, error) — traverse JSON stdout path"},
		{"DigString", "func(path ...any) (string, error) — extract string at JSON path"},
		{"DigInt", "func(path ...any) (int, error) — extract integer at JSON path"},
		{"Quiet", "func() error — discard output"},
		{"Ok", "func() bool — true iff exit code 0"},
		{"Cwd", "func(dir string) *_fwCmd — set working directory"},
		{"Dir", "func(dir string) *_fwCmd — alias for Cwd"},
		{"Env", "func(key, val string) *_fwCmd — set env variable"},
		{"Stdin", "func(r io.Reader) *_fwCmd — set stdin reader"},
		{"StdinString", "func(s string) *_fwCmd — pass string to stdin"},
		{"Timeout", "func(d time.Duration) *_fwCmd — set command timeout"},
	}
	items := make([]completionItem, 0, len(methods))
	for _, m := range methods {
		items = append(items, completionItem{Label: m.name, Kind: 2, Detail: m.detail})
	}
	return items
}

func fwPolyglotCompletionItems(typ ferrouswheel.Type) []completionItem {
	if ptr, ok := typ.(*ferrouswheel.PointerType); ok {
		typ = ptr.Elem
	}
	named, ok := typ.(*ferrouswheel.NamedType)
	if !ok || named.Pkg != "" {
		return nil
	}
	type entry struct {
		label, detail string
	}
	var entries []entry
	switch named.Name {
	case "_fwSQLQuery":
		entries = []entry{
			{"SQL", "string — parameterized SQL ($1, $2, ...)"},
			{"Args", "[]any — bound parameter slice"},
			{"QuestionSQL", "func() string — convert $1..$N to ?"},
			{"Explain", "func() string — query + args summary"},
			{"Query", "func(db *sql.DB) (*sql.Rows, error)"},
			{"QueryContext", "func(ctx context.Context, db *sql.DB) (*sql.Rows, error)"},
			{"QueryRow", "func(db *sql.DB) *sql.Row"},
			{"QueryRowContext", "func(ctx context.Context, db *sql.DB) *sql.Row"},
			{"Exec", "func(db *sql.DB) (sql.Result, error)"},
			{"ExecContext", "func(ctx context.Context, db *sql.DB) (sql.Result, error)"},
		}
	case "_fwGSXNode":
		entries = []entry{
			{"Tag", "string — element tag name"},
			{"Attrs", "[][2]string — element attributes"},
			{"Children", "[]*_fwGSXNode — child nodes"},
			{"Render", "func() string — render escaped HTML"},
			{"WriteTo", "func(w io.Writer) (int64, error) — stream HTML"},
			{"String", "func() string — alias for Render"},
		}
	case "_fwSelenaShader":
		entries = []entry{
			{"Name", "string — material name"},
			{"WGSL", "string — compiled WGSL shader"},
			{"GLSL", "string — compiled GLSL 450 shader"},
			{"Metal", "string — compiled Metal MSL shader"},
			{"GLES", "string — compiled GLES 300 es shader"},
			{"UniformSize", "int — std140 uniform buffer size in bytes"},
			{"Params", "[]_fwSelenaParam — std140 uniform layout metadata"},
			{"Pack", "func(values map[string]any) ([]byte, error) — pack std140 uniform bytes"},
		}
	case "_fwElioKernel":
		entries = []entry{
			{"Name", "string — compute kernel name"},
			{"Workgroup", "[3]uint32 — workgroup dimensions"},
			{"Bindings", "[]_fwElioBinding — resource bindings"},
			{"GatherEligible", "bool — WebGL2 gather fallback eligibility"},
			{"GatherReasons", "[]string — gather analysis reasons"},
			{"WGSL", "string — compiled WGSL compute kernel"},
			{"GLSL", "string — compiled GLSL 450 compute shader"},
			{"Metal", "string — compiled Metal compute kernel"},
			{"DispatchGroups", "func(x, y, z uint32) [3]uint32 — ceil-divided group counts"},
			{"ValidateDispatch", "func(x, y, z uint32) error — check workgroup & grid bounds"},
		}
	default:
		return nil
	}
	out := make([]completionItem, 0, len(entries))
	for _, e := range entries {
		k := 5
		if strings.HasPrefix(e.detail, "func(") {
			k = 2
		}
		out = append(out, completionItem{Label: e.label, Kind: k, Detail: e.detail})
	}
	return out
}

func fwColorCompletionItems() []completionItem {
	styles := []string{"red", "green", "yellow", "blue", "magenta", "cyan", "gray", "bold", "dim", "italic", "underline"}
	items := make([]completionItem, 0, len(styles))
	for _, st := range styles {
		items = append(items, completionItem{Label: st, Kind: 3, Detail: "func(v any) string — ANSI " + st})
	}
	return items
}

// --- JSON-RPC helpers ---

func (s *lspServer) respond(id *json.RawMessage, result interface{}) *jsonrpcMessage {
	data, _ := json.Marshal(result)
	return &jsonrpcMessage{JSONRPC: "2.0", ID: id, Result: data}
}

func (s *lspServer) respondError(id *json.RawMessage, code int, msg string) *jsonrpcMessage {
	return &jsonrpcMessage{JSONRPC: "2.0", ID: id, Error: &jsonrpcError{Code: code, Message: msg}}
}

func (s *lspServer) notify(method string, params interface{}) {
	data, _ := json.Marshal(params)
	msg := jsonrpcMessage{JSONRPC: "2.0", Method: method, Params: data}
	s.writeMessage(&msg)
}

func (s *lspServer) writeMessage(msg *jsonrpcMessage) {
	data, _ := json.Marshal(msg)
	fmt.Fprintf(s.writer, "Content-Length: %d\r\n\r\n%s", len(data), data)
}

// --- Main loop ---

func runLSP() int {
	srv := newLSPServer(os.Stdout)
	reader := bufio.NewReader(os.Stdin)

	for {
		var contentLength int
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return 0
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if strings.HasPrefix(line, "Content-Length:") {
				val := strings.TrimSpace(strings.TrimPrefix(line, "Content-Length:"))
				contentLength, _ = strconv.Atoi(val)
			}
		}

		if contentLength == 0 {
			continue
		}

		body := make([]byte, contentLength)
		_, err := io.ReadFull(reader, body)
		if err != nil {
			return 1
		}

		var msg jsonrpcMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}

		resp := srv.handle(&msg)
		if resp != nil {
			srv.writeMessage(resp)
		}
	}
}
