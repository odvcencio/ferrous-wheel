// Package policy checks selected source-level operations before a Ferrous Wheel
// build. It is a build policy, not a runtime sandbox. It does not follow
// symlinks, constrain dependencies, or intercept calls made through reflection.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
	ferrouswheel "m31labs.dev/ferrous-wheel"
)

// Config enables checks independently. A nil AllowedImports or FileRoots
// allows that category without restriction. An empty, nonnil list denies all
// imports or direct filesystem calls in that category. Import names match
// exactly. File roots are absolute paths for the machine that checks the code.
// Direct filesystem calls require literal absolute paths inside a listed root.
type Config struct {
	AllowedImports []string `json:"allowedImports"`
	DenyProcess    bool     `json:"denyProcess"`
	DenyNetwork    bool     `json:"denyNetwork"`
	FileRoots      []string `json:"fileRoots"`
}

// Diagnostic names a source location and the policy rule that denied it.
type Diagnostic struct {
	File    string
	Line    int
	Column  int
	Kind    string
	Message string
}

func (d Diagnostic) Error() string {
	return fmt.Sprintf("%s:%d:%d: policy: %s", d.File, d.Line, d.Column, d.Message)
}

// ParseConfig reads one strict JSON policy document. Unknown keys and trailing
// data are errors, so a misspelled rule cannot silently disable a check.
func ParseConfig(data []byte) (Config, error) {
	var config Config
	if len(bytes.TrimSpace(data)) == 0 || bytes.TrimSpace(data)[0] != '{' {
		return config, errors.New("policy: expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return Config{}, fmt.Errorf("policy: decode config: %w", err)
	}
	seen := make(map[string]bool)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return Config{}, fmt.Errorf("policy: decode config key: %w", err)
		}
		key := keyToken.(string)
		if seen[key] {
			return Config{}, fmt.Errorf("policy: duplicate rule %q", key)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return Config{}, fmt.Errorf("policy: decode rule %q: %w", key, err)
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return Config{}, fmt.Errorf("policy: rule %q must not be null", key)
		}
		switch key {
		case "allowedImports":
			err = json.Unmarshal(raw, &config.AllowedImports)
		case "denyProcess":
			err = json.Unmarshal(raw, &config.DenyProcess)
		case "denyNetwork":
			err = json.Unmarshal(raw, &config.DenyNetwork)
		case "fileRoots":
			err = json.Unmarshal(raw, &config.FileRoots)
		default:
			return Config{}, fmt.Errorf("policy: unknown rule %q", key)
		}
		if err != nil {
			return Config{}, fmt.Errorf("policy: decode rule %q: %w", key, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return Config{}, fmt.Errorf("policy: close config: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Config{}, errors.New("policy: trailing JSON value")
		}
		return Config{}, fmt.Errorf("policy: trailing data: %w", err)
	}
	if err := config.validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (config Config) validate() error {
	seen := make(map[string]bool)
	for _, name := range config.AllowedImports {
		if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\x00\\") || seen[name] {
			return fmt.Errorf("policy: invalid or duplicate allowed import %q", name)
		}
		seen[name] = true
	}
	clear(seen)
	for _, root := range config.FileRoots {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root || seen[root] {
			return fmt.Errorf("policy: filesystem root must be unique, absolute, and clean: %q", root)
		}
		seen[root] = true
	}
	return nil
}

func (config Config) active() bool {
	return config.AllowedImports != nil || config.DenyProcess || config.DenyNetwork || config.FileRoots != nil
}

type sourceImport struct {
	path  string
	alias string
	node  *gotreesitter.Node
	deny  bool
	used  bool
}

// Check reports every visible policy violation in source order. It examines
// original source nodes before module resolution or code generation.
// Named imports and direct package calls are checked. Dynamic paths and
// indirect filesystem function references are denied when FileRoots is set.
// To constrain calls through other packages, use AllowedImports as an explicit
// allowlist. A successful check does not grant runtime confinement.
func Check(source []byte, sourceFile string, config Config) ([]Diagnostic, error) {
	if sourceFile == "" {
		return nil, errors.New("policy: source filename is required")
	}
	if err := config.validate(); err != nil {
		return nil, err
	}
	if !config.active() {
		return nil, nil
	}
	lang, err := ferrouswheel.GetFWLanguage()
	if err != nil {
		return nil, fmt.Errorf("policy: load language: %w", err)
	}
	tree, err := gotreesitter.NewParser(lang).Parse(source)
	if err != nil {
		return nil, fmt.Errorf("policy: parse source: %w", err)
	}
	root := tree.RootNode()
	if root == nil || root.HasError() {
		return nil, errors.New("policy: source has parse errors")
	}
	checker := sourceChecker{
		source: source, file: sourceFile, config: config, language: lang,
		imports: make(map[string]*sourceImport),
	}
	checker.walk(root, checker.collectImport)
	checker.collectScriptAutoImports(root)
	checker.walk(root, checker.collectImplicitConstructImports)
	checker.walk(root, checker.checkCommentDirectives)
	checker.walk(root, checker.checkSelector)
	checker.walk(root, checker.checkLanguageConstruct)
	checker.walk(root, checker.checkInterpolations)
	checker.checkImportFallbacks()
	sort.SliceStable(checker.diagnostics, func(i, j int) bool {
		a, b := checker.diagnostics[i], checker.diagnostics[j]
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Kind < b.Kind
	})
	return checker.diagnostics, nil
}

type sourceChecker struct {
	source      []byte
	file        string
	config      Config
	language    *gotreesitter.Language
	imports     map[string]*sourceImport
	allImports  []*sourceImport
	diagnostics []Diagnostic
}

func (c *sourceChecker) walk(node *gotreesitter.Node, visit func(*gotreesitter.Node)) {
	if node == nil {
		return
	}
	visit(node)
	for i := 0; i < node.NamedChildCount(); i++ {
		c.walk(node.NamedChild(i), visit)
	}
}

func (c *sourceChecker) text(node *gotreesitter.Node) string {
	return string(c.source[node.StartByte():node.EndByte()])
}

func (c *sourceChecker) add(node *gotreesitter.Node, kind, message string) {
	point := node.StartPoint()
	c.diagnostics = append(c.diagnostics, Diagnostic{
		File: c.file, Line: int(point.Row) + 1, Column: int(point.Column) + 1,
		Kind: kind, Message: message,
	})
}

func (c *sourceChecker) collectImport(node *gotreesitter.Node) {
	if node.Type(c.language) != "import_spec" {
		return
	}
	pathNode := node.ChildByFieldName("path", c.language)
	if pathNode == nil {
		return
	}
	importPath, err := strconv.Unquote(c.text(pathNode))
	if err != nil {
		c.add(pathNode, "import", "invalid import path")
		return
	}
	alias := path.Base(importPath)
	if name := node.ChildByFieldName("name", c.language); name != nil {
		alias = c.text(name)
	}
	ref := &sourceImport{path: importPath, alias: alias, node: node}
	c.allImports = append(c.allImports, ref)
	if alias != "_" && alias != "." {
		c.imports[alias] = ref
	}
	if c.config.AllowedImports != nil && !contains(c.config.AllowedImports, importPath) {
		c.add(pathNode, "import", fmt.Sprintf("import %q is not allowed", importPath))
		ref.deny = true
	}
	if alias == "." && (c.config.DenyProcess || c.config.DenyNetwork || c.config.FileRoots != nil) && !ref.deny {
		c.add(node, "import", fmt.Sprintf("dot import %q cannot be checked", importPath))
		ref.deny = true
	}
}

func (c *sourceChecker) collectScriptAutoImports(root *gotreesitter.Node) {
	autoPaths := ferrouswheel.DetectScriptAutoImports(root, c.language, c.source)
	if len(autoPaths) == 0 {
		return
	}
	autoByPath := make(map[string]string, len(autoPaths))
	for ident, pkgPath := range ferrouswheel.ScriptAutoStdlibPackages() {
		autoByPath[pkgPath] = ident
	}
	firstRef := make(map[string]*gotreesitter.Node)
	c.walk(root, func(node *gotreesitter.Node) {
		if node.Type(c.language) == "selector_expression" {
			if op := node.ChildByFieldName("operand", c.language); op != nil && op.Type(c.language) == "identifier" {
				alias := c.text(op)
				if _, seen := firstRef[alias]; !seen {
					firstRef[alias] = node
				}
			}
		}
	})
	for _, pkgPath := range autoPaths {
		alias := autoByPath[pkgPath]
		if alias == "" {
			alias = path.Base(pkgPath)
		}
		if _, exists := c.imports[alias]; exists {
			continue
		}
		anchor := firstRef[alias]
		if anchor == nil {
			anchor = root
		}
		ref := &sourceImport{path: pkgPath, alias: alias, node: anchor}
		c.allImports = append(c.allImports, ref)
		c.imports[alias] = ref
		if c.config.AllowedImports != nil && !contains(c.config.AllowedImports, pkgPath) {
			c.add(anchor, "import", fmt.Sprintf("implicit script import %q is not allowed", pkgPath))
			ref.deny = true
		}
		// If the package was only referenced inside a template interpolation (no CST
		// selector_expression), fail closed for filesystem/process/network policies.
		if firstRef[alias] == nil && !ref.deny {
			if c.config.FileRoots != nil && isFileSystemPackage(pkgPath) {
				c.add(anchor, "filesystem", fmt.Sprintf("interpolated call to %q cannot be checked against file roots", pkgPath))
				ref.used = true
			}
			if c.config.DenyProcess && isProcessPackage(pkgPath) {
				c.add(anchor, "process", fmt.Sprintf("interpolated call to %q is denied", pkgPath))
				ref.used = true
			}
			if c.config.DenyNetwork && networkImport(pkgPath) {
				c.add(anchor, "network", fmt.Sprintf("interpolated call to %q is denied", pkgPath))
				ref.used = true
			}
		}
	}
}

func isProcessPackage(pkgPath string) bool {
	switch pkgPath {
	case "os/exec", "syscall", "os", "m31labs.dev/ferrous-wheel/ops":
		return true
	default:
		return strings.HasPrefix(pkgPath, "golang.org/x/sys/")
	}
}

func implicitConstructImports(kind string, node *gotreesitter.Node, lang *gotreesitter.Language, text func(*gotreesitter.Node) string) []string {
	switch kind {
	case "unsafe_cast", "arena_block":
		return []string{"unsafe"}
	case "packed_annotation":
		return []string{"unsafe", "fmt"}
	case "mmap_block":
		return []string{"os", "syscall"}
	case "pin_statement", "unpin_statement":
		return []string{"runtime"}
	case "sql_query":
		return []string{"database/sql"}
	case "gsx_template", "component_declaration":
		return []string{"html", "io", "sort", "strings"}
	case "selena_shader":
		return []string{"encoding/binary", "math"}
	case "flags_block":
		return []string{"flag"}
	case "log_config", "color_call":
		return []string{"os", "log/slog"}
	case "shell_command":
		return []string{"os/exec", "os", "encoding/json", "bytes", "io"}
	case "fn_declaration":
		if node.Parent() != nil && node.Parent().Type(lang) != "source_file" {
			return nil
		}
		if name := node.ChildByFieldName("name", lang); name != nil && text(name) == "main" {
			if res := node.ChildByFieldName("result", lang); res != nil {
				rt := strings.TrimSpace(text(res))
				if rt == "error" || strings.Contains(rt, "!") {
					return []string{"fmt", "os"}
				}
			}
		}
	}
	return nil
}

func (c *sourceChecker) addImplicitImport(node *gotreesitter.Node, pkgPath string) *sourceImport {
	alias := path.Base(pkgPath)
	if existing, ok := c.imports[alias]; ok && existing.path == pkgPath {
		return existing
	}
	ref := &sourceImport{path: pkgPath, alias: alias, node: node}
	c.allImports = append(c.allImports, ref)
	if _, exists := c.imports[alias]; !exists {
		c.imports[alias] = ref
	}
	return ref
}

func (c *sourceChecker) collectImplicitConstructImports(node *gotreesitter.Node) {
	kind := node.Type(c.language)
	imps := implicitConstructImports(kind, node, c.language, c.text)
	for _, imp := range imps {
		c.addImplicitImport(node, imp)
	}
}

func (c *sourceChecker) checkCommentDirectives(node *gotreesitter.Node) {
	if node.Type(c.language) != "comment" {
		return
	}
	raw := strings.TrimSpace(c.text(node))
	if strings.HasPrefix(raw, "//go:linkname ") || strings.HasPrefix(raw, "//go:linkname\t") || raw == "//go:linkname" {
		c.add(node, "import", "compiler directive //go:linkname is denied by policy")
		return
	}
	if c.config.FileRoots != nil && (strings.HasPrefix(raw, "//go:embed ") || strings.HasPrefix(raw, "//go:embed\t") || raw == "//go:embed") {
		c.add(node, "filesystem", "compiler directive //go:embed cannot be checked against file roots")
	}
}

func (c *sourceChecker) checkInterpolations(node *gotreesitter.Node) {
	kind := node.Type(c.language)
	if kind != "fstring" && kind != "shell_command" {
		return
	}
	holes := extractTemplateHoles(c.text(node))
	if len(holes) == 0 {
		return
	}
	parser := gotreesitter.NewParser(c.language)
	for _, hole := range holes {
		hole = strings.TrimSpace(hole)
		if hole == "" {
			continue
		}
		wrapped := []byte("package main\nvar _ = " + hole + "\n")
		tree, err := parser.Parse(wrapped)
		if err != nil || tree == nil || tree.RootNode() == nil || tree.RootNode().HasError() {
			c.add(node, "import", fmt.Sprintf("unparseable interpolation %q in %s cannot be checked by policy", hole, kind))
			if tree != nil {
				tree.Release()
			}
			continue
		}
		sub := sourceChecker{
			source:     wrapped,
			file:       c.file,
			config:     c.config,
			language:   c.language,
			imports:    c.imports,
			allImports: c.allImports,
		}
		subRoot := tree.RootNode()
		sub.walk(subRoot, sub.checkSelector)
		sub.walk(subRoot, sub.checkLanguageConstruct)
		sub.walk(subRoot, sub.checkInterpolations)
		tree.Release()
		pt := node.StartPoint()
		for _, d := range sub.diagnostics {
			d.Line = int(pt.Row) + 1
			d.Column = int(pt.Column) + 1
			c.diagnostics = append(c.diagnostics, d)
		}
	}
}

func extractTemplateHoles(raw string) []string {
	if len(raw) < 3 {
		return nil
	}
	inner := raw[2 : len(raw)-1]
	rawMode := raw[1] == '`'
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
			end := findHoleEnd(inner, i+1, rawMode)
			if end < 0 {
				holes = append(holes, unescapeHole(inner[i+1:], rawMode))
				break
			}
			holes = append(holes, unescapeHole(inner[i+1:end], rawMode))
			i = end + 1
			continue
		}
		i++
	}
	return holes
}

func unescapeHole(hole string, rawMode bool) string {
	if rawMode || !strings.ContainsRune(hole, '\\') {
		return hole
	}
	var b strings.Builder
	b.Grow(len(hole))
	for i := 0; i < len(hole); i++ {
		if hole[i] == '\\' && i+1 < len(hole) && hole[i+1] == '"' {
			b.WriteByte('"')
			i++
			continue
		}
		b.WriteByte(hole[i])
	}
	return b.String()
}

func findHoleEnd(s string, start int, rawMode bool) int {
	depth := 1
	for i := start; i < len(s); i++ {
		if !rawMode && s[i] == '\\' && i+1 < len(s) && s[i+1] == '"' {
			i += 2
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					if s[i+1] == '"' {
						i++
						break
					}
					i += 2
					continue
				}
				i++
			}
			continue
		}
		switch s[i] {
		case '"', '\'':
			q := s[i]
			i++
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				if s[i] == q {
					break
				}
				i++
			}
		case '`':
			i++
			for i < len(s) && s[i] != '`' {
				i++
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isFileSystemPackage(pkgPath string) bool {
	switch pkgPath {
	case "os", "path/filepath", "io/ioutil", "m31labs.dev/ferrous-wheel/hostfs", "m31labs.dev/ferrous-wheel/ops":
		return true
	default:
		return false
	}
}

func (c *sourceChecker) markImplicitHandled(pkgPath string) {
	for _, ref := range c.allImports {
		if ref.path == pkgPath {
			ref.used = true
		}
	}
}

func (c *sourceChecker) checkLanguageConstruct(node *gotreesitter.Node) {
	kind := node.Type(c.language)
	imps := implicitConstructImports(kind, node, c.language, c.text)
	for _, imp := range imps {
		if kind == "shell_command" && imp == "os/exec" {
			continue
		}
		if c.config.AllowedImports != nil && !contains(c.config.AllowedImports, imp) {
			c.add(node, "import", fmt.Sprintf("language construct requires implicit import %q which is not allowed", imp))
			c.markImplicitDenied(imp)
		}
		if c.config.FileRoots != nil && rawSystemImport(imp) {
			c.add(node, "filesystem", fmt.Sprintf("raw system import %q cannot be checked against file roots", imp))
			c.markImplicitHandled(imp)
		}
		if c.config.DenyProcess && processOnlyImport(imp) && kind != "shell_command" {
			c.add(node, "process", fmt.Sprintf("process-capable implicit import %q is denied", imp))
			c.markImplicitHandled(imp)
		}
		if c.config.DenyNetwork && networkImport(imp) {
			c.add(node, "network", fmt.Sprintf("network-capable implicit import %q is denied", imp))
			c.markImplicitHandled(imp)
		}
		if c.config.DenyNetwork && rawSystemImport(imp) {
			c.add(node, "network", fmt.Sprintf("raw system import %q can bypass network checks", imp))
			c.markImplicitHandled(imp)
		}
	}
	switch kind {
	case "shell_command":
		if c.config.DenyProcess {
			c.add(node, "process", "command template executes a subprocess and is denied")
			c.markImplicitHandled("os/exec")
		}
		if c.config.AllowedImports != nil && !contains(c.config.AllowedImports, "os/exec") {
			c.add(node, "import", `command template requires implicit import "os/exec" which is not allowed`)
			c.markImplicitDenied("os/exec")
		}
	case "mmap_block":
		if c.config.FileRoots != nil {
			pathNode := node.ChildByFieldName("path", c.language)
			if pathNode == nil {
				c.add(node, "filesystem", "mmap file has no path argument")
			} else {
				c.checkPath(pathNode, "mmap file")
			}
		}
	}
}

func (c *sourceChecker) markImplicitDenied(pkgPath string) {
	for _, ref := range c.allImports {
		if ref.path == pkgPath && ref.node != nil && ref.node.Type(c.language) != "import_spec" {
			ref.deny = true
		}
	}
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (c *sourceChecker) checkSelector(node *gotreesitter.Node) {
	if node.Type(c.language) != "selector_expression" {
		return
	}
	operand := node.ChildByFieldName("operand", c.language)
	field := node.ChildByFieldName("field", c.language)
	if operand == nil || field == nil || operand.Type(c.language) != "identifier" {
		return
	}
	alias, method := c.text(operand), c.text(field)
	call := c.directCall(node)
	// Method-based .Static(prefix, dir) calls on web routers can serve arbitrary directories.
	if c.config.FileRoots != nil && method == "Static" && c.hasImportPath("m31labs.dev/ferrous-wheel/web") {
		if call == nil {
			c.add(node, "filesystem", fmt.Sprintf("indirect filesystem call %s.%s cannot be checked", alias, method))
			return
		}
		arguments := call.ChildByFieldName("arguments", c.language)
		if arguments == nil || 1 >= arguments.NamedChildCount() {
			c.add(node, "filesystem", fmt.Sprintf("filesystem call %s.%s has no path argument", alias, method))
			return
		}
		c.checkPath(arguments.NamedChild(1), alias+"."+method)
		return
	}
	ref := c.imports[alias]
	if ref == nil || ref.deny {
		return
	}
	if c.config.DenyProcess && processSelector(ref.path, method) {
		action := "use"
		if call != nil {
			action = "call"
		}
		c.add(node, "process", fmt.Sprintf("process %s %s.%s is denied", action, alias, method))
		ref.used = true
		return
	}
	if c.config.DenyNetwork && networkImport(ref.path) && call != nil {
		c.add(node, "network", fmt.Sprintf("network call %s.%s is denied", alias, method))
		ref.used = true
		return
	}
	if c.config.FileRoots != nil {
		if pathArgs, ok := filePathArgs(ref.path, method); ok {
			if call == nil {
				c.add(node, "filesystem", fmt.Sprintf("indirect filesystem call %s.%s cannot be checked", alias, method))
				return
			}
			arguments := call.ChildByFieldName("arguments", c.language)
			for _, position := range pathArgs {
				if arguments == nil || position >= arguments.NamedChildCount() {
					c.add(node, "filesystem", fmt.Sprintf("filesystem call %s.%s has no path argument", alias, method))
					continue
				}
				c.checkPath(arguments.NamedChild(position), alias+"."+method)
			}
		}
	}
}

func (c *sourceChecker) directCall(selector *gotreesitter.Node) *gotreesitter.Node {
	parent := selector.Parent()
	if parent == nil || parent.Type(c.language) != "call_expression" {
		return nil
	}
	function := parent.ChildByFieldName("function", c.language)
	if function != nil && function.StartByte() == selector.StartByte() && function.EndByte() == selector.EndByte() {
		return parent
	}
	return nil
}

func (c *sourceChecker) hasImportPath(pkgPath string) bool {
	for _, ref := range c.allImports {
		if ref.path == pkgPath && !ref.deny {
			return true
		}
	}
	return false
}

func (c *sourceChecker) checkPath(node *gotreesitter.Node, call string) {
	literal := c.text(node)
	value, err := strconv.Unquote(literal)
	if err != nil || (len(literal) > 0 && literal[0] != '"' && literal[0] != '`') || !filepath.IsAbs(value) {
		c.add(node, "filesystem", fmt.Sprintf("filesystem call %s requires a literal absolute path", call))
		return
	}
	clean := filepath.Clean(value)
	if clean != value {
		c.add(node, "filesystem", fmt.Sprintf("filesystem path %q must be clean (got %q)", value, clean))
		return
	}
	for _, root := range c.config.FileRoots {
		if inside(clean, root) {
			return
		}
	}
	c.add(node, "filesystem", fmt.Sprintf("filesystem path %q is outside allowed roots", value))
}

func inside(name, root string) bool {
	relative, err := filepath.Rel(root, name)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func (c *sourceChecker) checkImportFallbacks() {
	for _, ref := range c.allImports {
		if ref.deny || ref.used {
			continue
		}
		if c.config.FileRoots != nil && rawSystemImport(ref.path) {
			c.add(ref.node, "filesystem", fmt.Sprintf("raw system import %q cannot be checked against file roots", ref.path))
			continue
		}
		if c.config.DenyNetwork && rawSystemImport(ref.path) {
			c.add(ref.node, "network", fmt.Sprintf("raw system import %q can bypass network checks", ref.path))
			continue
		}
		if c.config.DenyProcess && processOnlyImport(ref.path) {
			c.add(ref.node, "process", fmt.Sprintf("process-capable import %q is denied", ref.path))
			continue
		}
		if c.config.DenyNetwork && networkImport(ref.path) {
			c.add(ref.node, "network", fmt.Sprintf("network-capable import %q is denied", ref.path))
		}
	}
}

func processSelector(importPath, method string) bool {
	switch importPath {
	case "os/exec":
		return true
	case "os":
		return method == "StartProcess"
	case "syscall":
		return method == "Exec" || method == "ForkExec" || method == "StartProcess" || method == "Syscall"
	case "m31labs.dev/ferrous-wheel/ops":
		return method == "Run" || method == "Output" || method == "JSON"
	default:
		return false
	}
}

func processOnlyImport(importPath string) bool {
	return importPath == "os/exec" || importPath == "syscall" ||
		importPath == "C" || importPath == "plugin" || importPath == "runtime/cgo" ||
		strings.HasPrefix(importPath, "golang.org/x/sys/")
}

func rawSystemImport(importPath string) bool {
	return importPath == "unsafe" || importPath == "syscall" ||
		importPath == "C" || importPath == "plugin" || importPath == "runtime/cgo" ||
		strings.HasPrefix(importPath, "golang.org/x/sys/")
}

func networkImport(importPath string) bool {
	return importPath == "net" || importPath == "net/http" || strings.HasPrefix(importPath, "net/http/") ||
		importPath == "net/rpc" || strings.HasPrefix(importPath, "net/rpc/") || importPath == "net/smtp" ||
		importPath == "net/textproto" || importPath == "crypto/tls" || importPath == "golang.org/x/net" ||
		strings.HasPrefix(importPath, "golang.org/x/net/") || importPath == "google.golang.org/grpc" ||
		strings.HasPrefix(importPath, "google.golang.org/grpc/") ||
		importPath == "m31labs.dev/ferrous-wheel/web"
}

func filePathArgs(importPath, method string) ([]int, bool) {
	switch importPath {
	case "os":
		switch method {
		case "Open", "OpenFile", "OpenRoot", "OpenInRoot", "ReadFile", "Readlink", "WriteFile", "Create", "CreateTemp", "CopyFS",
			"Mkdir", "MkdirAll", "MkdirTemp", "Remove", "RemoveAll", "Stat", "Lstat", "ReadDir",
			"Chdir", "Chmod", "Chown", "Lchown", "Chtimes", "Truncate", "DirFS":
			return []int{0}, true
		case "Rename", "Link", "Symlink":
			return []int{0, 1}, true
		}
	case "path/filepath":
		switch method {
		case "Walk", "WalkDir", "Glob", "EvalSymlinks":
			return []int{0}, true
		}
	case "io/ioutil":
		switch method {
		case "ReadFile", "WriteFile", "ReadDir", "TempDir", "TempFile":
			return []int{0}, true
		}
	case "m31labs.dev/ferrous-wheel/hostfs":
		if method == "Open" || method == "OpenReal" {
			return []int{0}, true
		}
	case "m31labs.dev/ferrous-wheel/ops":
		if method == "AppendFile" {
			return []int{0}, true
		}
	case "m31labs.dev/ferrous-wheel/web":
		if method == "Static" {
			return []int{1}, true
		}
	case "net/http":
		switch method {
		case "Dir":
			return []int{0}, true
		case "ServeFile":
			return []int{2}, true
		}
	}
	return nil, false
}
