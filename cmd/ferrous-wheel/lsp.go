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
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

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
	CodeActionProvider         bool `json:"codeActionProvider"`
	InlayHintProvider          bool `json:"inlayHintProvider"`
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
	uri          string
	path         string
	dir          string
	text         string
	env          *ferrouswheel.TypeEnv
	tree         *gotreesitter.Tree
	lang         *gotreesitter.Language
	src          []byte
	dirty        bool
	verifyReport *ferrouswheel.ProofReport
	verifyText   string
	verifyMode   string
}

type directoryState struct {
	env           *ferrouswheel.TypeEnv
	dirty         bool
	version       uint64
	verifyReport  *ferrouswheel.ProofReport
	verifyMode    string
	verifyVersion uint64
	verifyMulti   bool
	verifyChecked bool
}

// --- Server ---

type lspServer struct {
	mu           sync.Mutex
	docs         map[string]*document
	dirs         map[string]*directoryState
	writer       io.Writer
	lastDiags    map[string][]diagnostic
	overflowMode string
}

func newLSPServer(w io.Writer) *lspServer {
	return &lspServer{
		docs:         make(map[string]*document),
		dirs:         make(map[string]*directoryState),
		writer:       w,
		lastDiags:    make(map[string][]diagnostic),
		overflowMode: "unbounded-Z",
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
			CodeActionProvider:         true,
			InlayHintProvider:          true,
			CompletionProvider: &struct {
				TriggerChars []string `json:"triggerCharacters,omitempty"`
			}{TriggerChars: []string{"."}},
		}
		return s.respond(msg.ID, initializeResult{Capabilities: caps})

	case "initialized":
		return nil

	case "workspace/didChangeConfiguration":
		var p struct {
			Settings struct {
				OverflowMode string `json:"overflowMode"`
				FerrousWheel struct {
					Verify struct {
						OverflowMode string `json:"overflowMode"`
					} `json:"verify"`
				} `json:"ferrous-wheel"`
			} `json:"settings"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		mode := p.Settings.FerrousWheel.Verify.OverflowMode
		if mode == "" {
			mode = p.Settings.OverflowMode
		}
		if mode == "unbounded-Z" || mode == "bv64" || mode == "checked" {
			s.mu.Lock()
			changed := s.overflowMode != mode
			s.overflowMode = mode
			var openURIs []string
			if changed {
				for _, state := range s.dirs {
					state.verifyReport = nil
					state.verifyChecked = false
				}
				openURIs = make([]string, 0, len(s.docs))
				for uri := range s.docs {
					openURIs = append(openURIs, uri)
				}
			}
			s.mu.Unlock()
			for _, uri := range openURIs {
				s.publishDiagnostics(uri)
			}
		}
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
		s.publishDiagnostics(p.TextDocument.URI)
		return nil

	case "textDocument/didChange":
		var p didChangeParams
		json.Unmarshal(msg.Params, &p)
		if len(p.ContentChanges) > 0 {
			s.updateDoc(p.TextDocument.URI, p.ContentChanges[len(p.ContentChanges)-1].Text)
			s.publishDiagnostics(p.TextDocument.URI)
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

	case "textDocument/codeAction":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
			Range        *lspRange            `json:"range"`
		}
		json.Unmarshal(msg.Params, &p)
		return s.codeAction(msg.ID, p.TextDocument.URI, p.Range)

	case "textDocument/inlayHint":
		var p struct {
			TextDocument struct{ URI string } `json:"textDocument"`
			Range        *lspRange            `json:"range"`
		}
		json.Unmarshal(msg.Params, &p)
		return s.inlayHint(msg.ID, p.TextDocument.URI, p.Range)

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

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func filePathForURI(uri string) string {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return ""
	}
	p := parsed.Path
	// Handle Windows drive-letter URIs like file:///C:/dir/file.fw (and %3A).
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		p = p[1:]
		if runtime.GOOS == "windows" {
			return filepath.FromSlash(p)
		}
		return p
	}
	if runtime.GOOS == "windows" {
		if parsed.Host != "" {
			return `\\` + parsed.Host + filepath.FromSlash(p)
		}
		return filepath.FromSlash(p)
	}
	return p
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
	slash := filepath.ToSlash(path)
	if (len(path) >= 3 && isASCIIAlpha(path[0]) && path[1] == ':' && (path[2] == '\\' || path[2] == '/')) || strings.HasPrefix(path, `\\`) {
		slash = strings.ReplaceAll(path, `\`, "/")
	}
	if len(slash) >= 2 && isASCIIAlpha(slash[0]) && slash[1] == ':' {
		slash = "/" + slash
	} else if strings.HasPrefix(slash, "//") {
		rest := strings.TrimPrefix(slash, "//")
		host, p, _ := strings.Cut(rest, "/")
		return (&url.URL{Scheme: "file", Host: host, Path: "/" + p}).String()
	}
	return (&url.URL{Scheme: "file", Path: slash}).String()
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
	state := s.directoryStateLocked(dir)
	state.dirty = true
	state.version++
	state.verifyReport = nil
	state.verifyChecked = false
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
		for _, doc := range s.docs {
			if doc.dir == dir {
				if fallback, fallbackErr := ferrouswheel.CollectTypes(doc.src); fallbackErr == nil {
					return fallback
				}
			}
		}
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
	delete(s.lastDiags, uri)
	s.mu.Unlock()
	s.notify("textDocument/publishDiagnostics", map[string]interface{}{
		"uri":         uri,
		"diagnostics": []diagnostic{},
	})
}

func filterProofReportForFile(report *ferrouswheel.ProofReport, path string) *ferrouswheel.ProofReport {
	if report == nil {
		return nil
	}
	cleanPath := filepath.Clean(path)
	filtered := make([]ferrouswheel.ProofItem, 0, len(report.Items))
	for _, it := range report.Items {
		if it.File == "" || filepath.Clean(it.File) == cleanPath {
			filtered = append(filtered, it)
		}
	}
	return &ferrouswheel.ProofReport{
		Items:          filtered,
		ErasedRequires: report.ErasedRequires,
		OverflowMode:   report.OverflowMode,
		OverflowRisks:  report.OverflowRisks,
		TCB:            report.TCB,
	}
}

func (s *lspServer) verifyDocLocked(doc *document) *ferrouswheel.ProofReport {
	if doc == nil {
		return nil
	}
	if doc.dir != "" {
		dirState := s.directoryStateLocked(doc.dir)
		if dirState.verifyChecked && dirState.verifyMode == s.overflowMode && dirState.verifyVersion == dirState.version {
			if dirState.verifyMulti && dirState.verifyReport != nil {
				return filterProofReportForFile(dirState.verifyReport, doc.path)
			}
		} else {
			files := s.gatherDirSourcesLocked(doc.dir)
			if len(files) > 1 {
				report, err := ferrouswheel.VerifyPackage(files, ferrouswheel.PackageVerifyOptions{
					VerifyOptions: ferrouswheel.VerifyOptions{OverflowMode: s.overflowMode},
					HasGoSiblings: dirHasNonTestGoFiles(doc.dir),
				})
				if err != nil {
					return nil
				}
				dirState.verifyReport = report
				dirState.verifyMode = s.overflowMode
				dirState.verifyVersion = dirState.version
				dirState.verifyMulti = true
				dirState.verifyChecked = true
				return filterProofReportForFile(report, doc.path)
			}
			dirState.verifyReport = nil
			dirState.verifyMode = s.overflowMode
			dirState.verifyVersion = dirState.version
			dirState.verifyMulti = false
			dirState.verifyChecked = true
		}
	}
	if doc.verifyText == doc.text && doc.verifyMode == s.overflowMode && doc.verifyReport != nil {
		return doc.verifyReport
	}
	src := []byte(doc.text)
	report, err := ferrouswheel.VerifySource(src, ferrouswheel.VerifyOptions{OverflowMode: s.overflowMode})
	if err != nil {
		return nil
	}
	doc.verifyReport = report
	doc.verifyText = doc.text
	doc.verifyMode = s.overflowMode
	return report
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func utf16ColToByteCol(line string, utf16Col int) int {
	if utf16Col <= 0 {
		return 0
	}
	units := 0
	for i, r := range line {
		if units >= utf16Col {
			return i
		}
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
		if units > utf16Col {
			return i
		}
	}
	return len(line)
}

func byteColToUTF16Col(line string, byteCol int) int {
	if byteCol <= 0 {
		return 0
	}
	if byteCol > len(line) {
		byteCol = len(line)
	}
	for byteCol > 0 && !utf8.RuneStart(line[byteCol]) {
		byteCol--
	}
	return utf16Len(line[:byteCol])
}

func offsetToPositionUTF16(src []byte, offset uint32) position {
	if int(offset) > len(src) {
		offset = uint32(len(src))
	}
	line := 0
	lineStart := 0
	for i := uint32(0); i < offset; i++ {
		if src[i] == '\n' {
			line++
			lineStart = int(i) + 1
		}
	}
	seg := strings.TrimSuffix(string(src[lineStart:offset]), "\r")
	return position{Line: line, Character: utf16Len(seg)}
}

func positionUTF16ToByteOffset(src []byte, pos position) int {
	if pos.Line < 0 {
		return 0
	}
	line := 0
	lineStart := 0
	for i := 0; i < len(src) && line < pos.Line; i++ {
		if src[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	if line < pos.Line {
		return len(src)
	}
	lineEnd := lineStart
	for lineEnd < len(src) && src[lineEnd] != '\n' {
		lineEnd++
	}
	lineStr := strings.TrimSuffix(string(src[lineStart:lineEnd]), "\r")
	return lineStart + utf16ColToByteCol(lineStr, pos.Character)
}

func offsetToPosition(src []byte, offset uint32) position {
	return offsetToPositionUTF16(src, offset)
}

func rangesOverlap(a, b lspRange) bool {
	if a.End.Line < b.Start.Line || (a.End.Line == b.Start.Line && a.End.Character < b.Start.Character) {
		return false
	}
	if b.End.Line < a.Start.Line || (b.End.Line == a.Start.Line && b.End.Character < a.Start.Character) {
		return false
	}
	return true
}

type lspCodeAction struct {
	Title string            `json:"title"`
	Kind  string            `json:"kind,omitempty"`
	Edit  *lspWorkspaceEdit `json:"edit,omitempty"`
}

type lspWorkspaceEdit struct {
	Changes map[string][]textEdit `json:"changes,omitempty"`
}

func (s *lspServer) codeAction(id *json.RawMessage, uri string, reqRange *lspRange) *jsonrpcMessage {
	s.mu.Lock()
	doc, ok := s.docs[uri]
	text := ""
	if ok {
		text = doc.text
	}
	s.mu.Unlock()
	if !ok {
		return s.respond(id, []lspCodeAction{})
	}
	src := []byte(text)
	diags, err := ferrouswheel.Lint(src)
	if err != nil {
		return s.respond(id, []lspCodeAction{})
	}
	actions := make([]lspCodeAction, 0)
	for _, d := range diags {
		if d.Fix == nil || d.Fix.StartByte > d.Fix.EndByte || int(d.Fix.EndByte) > len(src) {
			continue
		}
		editRange := lspRange{
			Start: offsetToPosition(src, d.Fix.StartByte),
			End:   offsetToPosition(src, d.Fix.EndByte),
		}
		if reqRange != nil && !rangesOverlap(editRange, *reqRange) {
			continue
		}
		actions = append(actions, lspCodeAction{
			Title: d.Fix.Title,
			Kind:  "quickfix",
			Edit: &lspWorkspaceEdit{
				Changes: map[string][]textEdit{
					uri: {{Range: editRange, NewText: d.Fix.Replacement}},
				},
			},
		})
	}
	return s.respond(id, actions)
}

type lspInlayHint struct {
	Position    position `json:"position"`
	Label       string   `json:"label"`
	Kind        int      `json:"kind,omitempty"`
	PaddingLeft bool     `json:"paddingLeft,omitempty"`
}

func (s *lspServer) inlayHint(id *json.RawMessage, uri string, reqRange *lspRange) *jsonrpcMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, ok := s.ensureDocBuiltLocked(uri)
	if !ok || doc.tree == nil || doc.lang == nil {
		return s.respond(id, []lspInlayHint{})
	}
	hints := make([]lspInlayHint, 0)
	lines := strings.Split(doc.text, "\n")
	root := doc.tree.RootNode()
	inRange := func(line int) bool {
		if reqRange == nil {
			return true
		}
		return line >= reqRange.Start.Line && line <= reqRange.End.Line
	}
	if doc.env != nil {
		var walk func(n *gotreesitter.Node)
		walk = func(n *gotreesitter.Node) {
			if n == nil {
				return
			}
			if n.Type(doc.lang) == "let_declaration" && n.ChildByFieldName("type_annotation", doc.lang) == nil {
				nameNode := n.ChildByFieldName("name", doc.lang)
				valNode := n.ChildByFieldName("value", doc.lang)
				if nameNode != nil && valNode != nil {
					pt := nameNode.EndPoint()
					line := int(pt.Row)
					if inRange(line) {
						if typ, err := doc.env.ResolveAt(root, valNode, doc.lang, doc.src); err == nil && typ != nil {
							label := strings.TrimPrefix(typ.String(), "untyped ")
							char := int(pt.Column)
							if line >= 0 && line < len(lines) {
								lineStr := strings.TrimSuffix(lines[line], "\r")
								char = byteColToUTF16Col(lineStr, int(pt.Column))
							}
							hints = append(hints, lspInlayHint{
								Position: position{Line: line, Character: char},
								Label:    ": " + label,
								Kind:     1, // Type
							})
						}
					}
				}
			}
			for i := 0; i < int(n.NamedChildCount()); i++ {
				walk(n.NamedChild(i))
			}
		}
		walk(root)
	}
	if report := s.verifyDocLocked(doc); report != nil {
		seenLine := make(map[int]bool)
		for _, it := range report.Items {
			line := it.Line - 1
			if line < 0 || line >= len(lines) || seenLine[line] || !inRange(line) {
				continue
			}
			var badge string
			switch it.Status {
			case ferrouswheel.ProofProved:
				badge = "✓ proved"
			case ferrouswheel.ProofBounded:
				badge = "~ bounded"
			case ferrouswheel.ProofRuntime:
				badge = "• runtime"
			case ferrouswheel.ProofDisproved:
				badge = "✗ disproved"
			default:
				continue
			}
			seenLine[line] = true
			lineStr := strings.TrimSuffix(lines[line], "\r")
			hints = append(hints, lspInlayHint{
				Position:    position{Line: line, Character: utf16Len(lineStr)},
				Label:       badge,
				Kind:        2,
				PaddingLeft: true,
			})
		}
	}
	return s.respond(id, hints)
}

func (s *lspServer) publishDiagnostics(uri string) {
	diags := make([]diagnostic, 0)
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
		var report *ferrouswheel.ProofReport
		s.mu.Lock()
		if doc, ok := s.docs[uri]; ok {
			if len(doc.src) == 0 && text != "" {
				doc.src = []byte(text)
			}
			report = s.verifyDocLocked(doc)
		}
		s.mu.Unlock()
		if report != nil {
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
	node := nodeAtPositionInSrc(root, doc.src, p.Position)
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
				if report := s.verifyDocLocked(doc); report != nil {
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
			if report := s.verifyDocLocked(doc); report != nil {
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
	if pos.Line < 0 || pos.Character < 0 || pos.Line >= len(lines) {
		return s.respond(id, []completionItem{})
	}
	line := strings.TrimSuffix(lines[pos.Line], "\r")
	col := utf16ColToByteCol(line, pos.Character)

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
			// Check if it's a struct type name - offer fields and methods
			if len(items) == 0 {
				if st, err := doc.env.LookupStruct(prefix); err == nil {
					items = appendStructFieldCompletions(items, doc.env, st)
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

	symbols := make([]map[string]interface{}, 0)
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
	line = strings.TrimSuffix(line, "\r")
	if col < 0 || col >= len(line) {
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
	if pos.Line < 0 || pos.Character < 0 || pos.Line >= len(lines) {
		return ""
	}
	line := strings.TrimSuffix(lines[pos.Line], "\r")
	return wordAtPosition(line, utf16ColToByteCol(line, pos.Character))
}

func nodeAtPositionInSrc(root *gotreesitter.Node, src []byte, pos position) *gotreesitter.Node {
	if root == nil || pos.Line < 0 || pos.Character < 0 {
		return nil
	}
	line := 0
	lineStart := 0
	for i := 0; i < len(src) && line < pos.Line; i++ {
		if src[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	if line < pos.Line {
		return nil
	}
	lineEnd := lineStart
	for lineEnd < len(src) && src[lineEnd] != '\n' {
		lineEnd++
	}
	lineStr := strings.TrimSuffix(string(src[lineStart:lineEnd]), "\r")
	byteCol := utf16ColToByteCol(lineStr, pos.Character)
	return nodeAtPosition(root, position{Line: pos.Line, Character: byteCol})
}

func nodeAtPosition(root *gotreesitter.Node, pos position) *gotreesitter.Node {
	if root == nil || pos.Line < 0 || pos.Character < 0 {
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
	endChar := utf16Len(strings.TrimSuffix(lines[endLine], "\r"))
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
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		seen[it.Label] = true
	}
	visited := make(map[string]bool)
	return appendStructFieldCompletionsSeen(items, env, typ, seen, visited)
}

func appendStructFieldCompletionsSeen(items []completionItem, env *ferrouswheel.TypeEnv, typ ferrouswheel.Type, seen, visited map[string]bool) []completionItem {
	for {
		ptr, ok := typ.(*ferrouswheel.PointerType)
		if !ok {
			break
		}
		typ = ptr.Elem
	}
	emitStruct := func(st *ferrouswheel.StructType, subst map[string]ferrouswheel.Type) {
		if st == nil {
			return
		}
		var fields map[string]ferrouswheel.Type
		var methods map[string]*ferrouswheel.FuncType
		if env != nil {
			fields = env.AllStructFields(st)
			methods = env.AllStructMethods(st)
		} else {
			fields = st.Fields
		}
		fieldNames := make([]string, 0, len(fields))
		for fname := range fields {
			fieldNames = append(fieldNames, fname)
		}
		sort.Strings(fieldNames)
		for _, fname := range fieldNames {
			if seen[fname] {
				continue
			}
			seen[fname] = true
			ft := fields[fname]
			if len(subst) > 0 && ft != nil {
				ft = ferrouswheel.SubstituteTypeParams(ft, subst)
			}
			detail := ""
			if ft != nil {
				detail = ft.String()
			}
			items = append(items, completionItem{Label: fname, Kind: 5, Detail: detail})
		}
		methodNames := make([]string, 0, len(methods))
		for mname := range methods {
			methodNames = append(methodNames, mname)
		}
		sort.Strings(methodNames)
		for _, mname := range methodNames {
			if seen[mname] {
				continue
			}
			seen[mname] = true
			mt := methods[mname]
			detail := ""
			if mt != nil {
				if len(subst) > 0 {
					detail = ferrouswheel.SubstituteTypeParams(mt, subst).String()
				} else {
					detail = mt.String()
				}
			}
			items = append(items, completionItem{Label: mname, Kind: 2, Detail: detail})
		}
	}
	switch t := typ.(type) {
	case *ferrouswheel.StructType:
		emitStruct(t, nil)
	case *ferrouswheel.NamedType:
		if visited[t.Name] {
			return items
		}
		visited[t.Name] = true
		if env != nil {
			if st, err := env.LookupStruct(t.Name); err == nil && st != nil {
				emitStruct(st, nil)
			}
		}
		if t.Underlying != nil {
			return appendStructFieldCompletionsSeen(items, env, t.Underlying, seen, visited)
		}
	case *ferrouswheel.GenericType:
		if env != nil {
			if st, err := env.LookupStruct(t.Name); err == nil && st != nil {
				n := len(st.TypeParams)
				if len(t.TypeParams) < n {
					n = len(t.TypeParams)
				}
				var subst map[string]ferrouswheel.Type
				if n > 0 {
					subst = make(map[string]ferrouswheel.Type, n)
					for i := 0; i < n; i++ {
						if st.TypeParams[i] != "" && t.TypeParams[i] != nil {
							subst[st.TypeParams[i]] = t.TypeParams[i]
						}
					}
				}
				emitStruct(st, subst)
			}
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
		{"JSON", "func() (map[string]any, error) | func(dst any) error — decode JSON stdout (object or typed dst)"},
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

const maxLSPContentLength = 16 << 20

func readLSPMessage(reader *bufio.Reader) ([]byte, error) {
	hasLength := false
	contentLength := 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if idx := strings.IndexByte(line, ':'); idx > 0 {
			if strings.EqualFold(strings.TrimSpace(line[:idx]), "Content-Length") {
				val := strings.TrimSpace(line[idx+1:])
				n, convErr := strconv.Atoi(val)
				if convErr != nil || n <= 0 || n > maxLSPContentLength {
					return nil, fmt.Errorf("invalid Content-Length: %q", val)
				}
				contentLength = n
				hasLength = true
			}
		}
	}
	if !hasLength {
		return nil, nil
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}
	return body, nil
}

func runLSP() int {
	srv := newLSPServer(os.Stdout)
	reader := bufio.NewReader(os.Stdin)

	for {
		body, err := readLSPMessage(reader)
		if err != nil {
			if err == io.EOF {
				return 0
			}
			return 1
		}
		if body == nil {
			continue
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
