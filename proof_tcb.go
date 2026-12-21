package ferrouswheel

import (
	"fmt"
	"path"
	"sort"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// TCBEffect records an unverified side effect or external dependency outside the proof boundary.
type TCBEffect struct {
	Category string `json:"category"`
	Symbol   string `json:"symbol"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
}

// TCBSummary summarizes counts across the unified TCB report.
type TCBSummary struct {
	Proved         int `json:"proved"`
	Bounded        int `json:"bounded"`
	RuntimeGuarded int `json:"runtimeGuarded"`
	Disproved      int `json:"disproved"`
	Skipped        int `json:"skipped"`
	ErasedRequires int `json:"erasedRequires"`
	OverflowRisks  int `json:"overflowRisks"`
	Effects        int `json:"effects"`
}

// TCBReport unifies static proofs, bounded checks, runtime guards, erased preconditions,
// overflow assumptions, and unverified side effects/imports.
type TCBReport struct {
	OverflowMode   string      `json:"overflowMode"`
	Summary        TCBSummary  `json:"summary"`
	Proved         []ProofItem `json:"proved,omitempty"`
	Bounded        []ProofItem `json:"bounded,omitempty"`
	RuntimeGuarded []ProofItem `json:"runtimeGuarded,omitempty"`
	Disproved      []ProofItem `json:"disproved,omitempty"`
	Skipped        []ProofItem `json:"skipped,omitempty"`
	ErasedRequires []string    `json:"erasedRequires,omitempty"`
	Effects        []TCBEffect `json:"effects,omitempty"`
	Assumptions    []string    `json:"assumptions"`
}

// BuildTCBReport builds a TCB report from source AST effects and an optional ProofReport.
func BuildTCBReport(source []byte, proof *ProofReport, overflowMode string, overflowRisks int) (*TCBReport, error) {
	lang, err := getFWLanguage()
	if err != nil {
		return nil, err
	}
	tree, err := gotreesitter.NewParser(lang).Parse(source)
	if err != nil {
		return nil, err
	}
	defer tree.Release()
	root := tree.RootNode()
	if root.HasError() {
		return nil, newParseErrorsError(root, lang, source, "")
	}

	if overflowMode == "" {
		overflowMode = string(OverflowUnboundedZ)
	}
	r := &TCBReport{OverflowMode: overflowMode}

	if proof != nil {
		for _, item := range proof.Items {
			switch item.Status {
			case ProofProved:
				r.Proved = append(r.Proved, item)
			case ProofBounded:
				r.Bounded = append(r.Bounded, item)
			case ProofRuntime:
				r.RuntimeGuarded = append(r.RuntimeGuarded, item)
			case ProofDisproved:
				r.Disproved = append(r.Disproved, item)
			case ProofSkipped:
				r.Skipped = append(r.Skipped, item)
			}
		}
		for name := range proof.ErasedRequires {
			r.ErasedRequires = append(r.ErasedRequires, name)
		}
		sort.Strings(r.ErasedRequires)
	}

	// Map import aliases -> import paths for accurate selector classification.
	imports := make(map[string]string)
	var collectImports func(n *gotreesitter.Node)
	collectImports = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.Type(lang) == "import_spec" {
			var alias, impPath string
			if pNode := n.ChildByFieldName("path", lang); pNode != nil {
				impPath = strings.Trim(exportNodeText(pNode, source), "\"`")
			} else {
				raw := strings.TrimSpace(exportNodeText(n, source))
				fields := strings.Fields(raw)
				if len(fields) == 2 {
					alias = fields[0]
					impPath = strings.Trim(fields[1], "\"`")
				} else if len(fields) == 1 {
					impPath = strings.Trim(fields[0], "\"`")
				}
			}
			if aNode := n.ChildByFieldName("name", lang); aNode != nil {
				alias = strings.TrimSpace(exportNodeText(aNode, source))
			}
			if impPath != "" && alias != "_" && alias != "." {
				key := alias
				if key == "" {
					key = path.Base(impPath)
				}
				imports[key] = impPath
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collectImports(n.NamedChild(i))
		}
	}
	collectImports(root)

	seen := make(map[string]bool)
	addEffect := func(n *gotreesitter.Node, category, symbol string) {
		pt := n.StartPoint()
		line := int(pt.Row) + 1
		col := int(pt.Column) + 1
		key := fmt.Sprintf("%s|%s|%d|%d", category, symbol, line, col)
		if seen[key] {
			return
		}
		seen[key] = true
		r.Effects = append(r.Effects, TCBEffect{
			Category: category,
			Symbol:   symbol,
			Line:     line,
			Col:      col,
		})
	}

	var walkEffects func(n *gotreesitter.Node)
	walkEffects = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		typ := n.Type(lang)
		switch typ {
		case "comment":
			raw := strings.TrimSpace(exportNodeText(n, source))
			if strings.HasPrefix(raw, "//go:linkname ") || strings.HasPrefix(raw, "//go:linkname\t") || raw == "//go:linkname" {
				addEffect(n, "linkname", raw)
			}
		case "shell_command":
			addEffect(n, "raw_shell", exportNodeText(n, source))
			scanTCBInterpolations(n, lang, source, imports, addEffect)
		case "fstring":
			scanTCBInterpolations(n, lang, source, imports, addEffect)
		case "mmap_block":
			addEffect(n, "filesystem", "mmap_block")
			addEffect(n, "unsafe", "syscall.Mmap")
		case "unsafe_cast":
			addEffect(n, "unsafe", "unsafe_cast")
		case "arena_block":
			addEffect(n, "unsafe", "arena_block")
		case "packed_annotation":
			addEffect(n, "unsafe", "packed_annotation")
		case "sql_query":
			addEffect(n, "database", "sql_query")
		case "import_spec":
			var alias, impPath string
			if pNode := n.ChildByFieldName("path", lang); pNode != nil {
				impPath = strings.Trim(exportNodeText(pNode, source), "\"`")
			} else {
				fields := strings.Fields(strings.TrimSpace(exportNodeText(n, source)))
				if len(fields) == 2 {
					alias = fields[0]
					impPath = strings.Trim(fields[1], "\"`")
				} else if len(fields) == 1 {
					impPath = strings.Trim(fields[0], "\"`")
				}
			}
			if aNode := n.ChildByFieldName("name", lang); aNode != nil {
				alias = strings.TrimSpace(exportNodeText(aNode, source))
			}
			if alias == "." && impPath != "" {
				addEffect(n, "external_import", "dot-import "+impPath)
			} else if alias == "_" && impPath != "" {
				addEffect(n, "external_import", "side-effect-import "+impPath)
			}
			switch {
			case impPath == "unsafe":
				addEffect(n, "unsafe", impPath)
			case impPath == "reflect":
				addEffect(n, "reflect", impPath)
			case impPath == "plugin":
				addEffect(n, "plugin", impPath)
			case impPath == "C", impPath == "runtime/cgo":
				addEffect(n, "cgo", impPath)
			case impPath == "database/sql":
				addEffect(n, "database", impPath)
			case impPath == "crypto/tls", impPath == "net/textproto":
				addEffect(n, "network", impPath)
			case strings.Contains(strings.Split(impPath, "/")[0], "."):
				addEffect(n, "external_import", impPath)
			}
		case "selector_expression":
			operand := exportNodeText(n.ChildByFieldName("operand", lang), source)
			field := exportNodeText(n.ChildByFieldName("field", lang), source)
			if operand == "" || field == "" {
				break
			}
			if impPath, ok := imports[operand]; ok {
				switch impPath {
				case "os/exec", "syscall", "m31labs.dev/ferrous-wheel/ops":
					addEffect(n, "process", impPath+"."+field)
				case "net", "net/http", "net/rpc", "net/smtp", "net/textproto", "crypto/tls", "m31labs.dev/ferrous-wheel/web":
					addEffect(n, "network", impPath+"."+field)
				case "os", "io/fs", "path/filepath", "io/ioutil", "m31labs.dev/ferrous-wheel/hostfs":
					addEffect(n, "filesystem", impPath+"."+field)
				case "database/sql":
					addEffect(n, "database", impPath+"."+field)
				case "plugin":
					addEffect(n, "plugin", impPath+"."+field)
				case "unsafe":
					addEffect(n, "unsafe", impPath+"."+field)
				case "reflect":
					addEffect(n, "reflect", impPath+"."+field)
				}
			} else {
				classifyAutoSelector(operand, field, func(cat, sym string) {
					addEffect(n, cat, sym)
				})
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walkEffects(n.NamedChild(i))
		}
	}
	walkEffects(root)

	sort.SliceStable(r.Effects, func(i, j int) bool {
		if r.Effects[i].Line != r.Effects[j].Line {
			return r.Effects[i].Line < r.Effects[j].Line
		}
		if r.Effects[i].Col != r.Effects[j].Col {
			return r.Effects[i].Col < r.Effects[j].Col
		}
		return r.Effects[i].Category < r.Effects[j].Category
	})

	r.Summary = TCBSummary{
		Proved:         len(r.Proved),
		Bounded:        len(r.Bounded),
		RuntimeGuarded: len(r.RuntimeGuarded),
		Disproved:      len(r.Disproved),
		Skipped:        len(r.Skipped),
		ErasedRequires: len(r.ErasedRequires),
		OverflowRisks:  overflowRisks,
		Effects:        len(r.Effects),
	}

	r.Assumptions = []string{
		"Go compiler and runtime semantics are trusted",
		fmt.Sprintf("Integer arithmetic overflow mode: %s", overflowMode),
	}
	if r.Summary.Bounded > 0 {
		r.Assumptions = append(r.Assumptions, "Bounded-tested decide obligations are not universal proofs")
	}
	if r.Summary.RuntimeGuarded > 0 {
		r.Assumptions = append(r.Assumptions, "Runtime-guarded contracts depend on emitted runtime checks executing")
	}
	if r.Summary.ErasedRequires > 0 {
		r.Assumptions = append(r.Assumptions, "Erased helper requires clauses assume all callers are within this verified unit")
	}
	if r.Summary.OverflowRisks > 0 {
		r.Assumptions = append(r.Assumptions, fmt.Sprintf("%d arithmetic operation(s) may overflow machine integer bounds unless constrained", r.Summary.OverflowRisks))
	}
	if r.Summary.Effects > 0 {
		r.Assumptions = append(r.Assumptions, "External packages and unverified effects are outside the verifier proof boundary")
	}
	return r, nil
}

// FormatText renders a human-readable TCB / explicit assumptions report.
func classifyAutoSelector(operand, field string, emit func(category, symbol string)) {
	switch operand {
	case "ops":
		emit("process", "ops."+field)
	case "exec":
		emit("process", "os/exec."+field)
	case "syscall":
		emit("process", "syscall."+field)
	case "unsafe":
		emit("unsafe", "unsafe."+field)
	case "reflect":
		emit("reflect", "reflect."+field)
	case "plugin":
		emit("plugin", "plugin."+field)
	case "sql":
		emit("database", "database/sql."+field)
	case "hostfs":
		emit("filesystem", "hostfs."+field)
	case "filepath":
		emit("filesystem", "path/filepath."+field)
	case "web":
		emit("network", "web."+field)
	case "net":
		emit("network", "net."+field)
	case "http":
		switch field {
		case "Dir", "ServeFile":
			emit("filesystem", "http."+field)
		case "Get", "Post", "PostForm", "Head", "Do", "ListenAndServe", "ListenAndServeTLS",
			"Client", "Transport", "NewRequest", "NewRequestWithContext", "DefaultClient":
			emit("network", "http."+field)
		}
	case "os":
		switch field {
		case "Open", "OpenFile", "OpenRoot", "OpenInRoot", "ReadFile", "WriteFile", "Readlink",
			"ReadDir", "Remove", "RemoveAll", "Rename", "Link", "Symlink", "Create", "CreateTemp",
			"CopyFS", "Mkdir", "MkdirAll", "MkdirTemp", "Stat", "Lstat", "Chdir", "Chmod",
			"Chown", "Lchown", "Chtimes", "Truncate", "DirFS", "StartProcess", "Setenv",
			"Unsetenv", "Exit":
			emit("filesystem", "os."+field)
		}
	}
}

func scanTCBInterpolations(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, imports map[string]string, addEffect func(*gotreesitter.Node, string, string)) {
	raw := exportNodeText(n, source)
	if len(raw) < 3 {
		return
	}
	inner := raw[2 : len(raw)-1]
	rawMode := raw[1] == '`'
	parser := gotreesitter.NewParser(lang)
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
			hole := strings.TrimSpace(inner[i+1 : end])
			if !rawMode && strings.Contains(hole, `\"`) {
				hole = strings.ReplaceAll(hole, `\"`, `"`)
			}
			i = end + 1
			if hole == "" {
				continue
			}
			wrapped := []byte("package main\nvar _ = " + hole + "\n")
			tree, err := parser.Parse(wrapped)
			if err != nil || tree == nil {
				continue
			}
			var walkHole func(h *gotreesitter.Node)
			walkHole = func(h *gotreesitter.Node) {
				if h == nil {
					return
				}
				if h.Type(lang) == "selector_expression" {
					op := exportNodeText(h.ChildByFieldName("operand", lang), wrapped)
					fld := exportNodeText(h.ChildByFieldName("field", lang), wrapped)
					if op != "" && fld != "" {
						if impPath, ok := imports[op]; ok {
							switch impPath {
							case "os/exec", "syscall", "m31labs.dev/ferrous-wheel/ops":
								addEffect(n, "process", impPath+"."+fld)
							case "net", "net/http", "net/rpc", "net/smtp", "net/textproto", "crypto/tls", "m31labs.dev/ferrous-wheel/web":
								addEffect(n, "network", impPath+"."+fld)
							case "os", "io/fs", "path/filepath", "io/ioutil", "m31labs.dev/ferrous-wheel/hostfs":
								addEffect(n, "filesystem", impPath+"."+fld)
							case "database/sql":
								addEffect(n, "database", impPath+"."+fld)
							case "plugin":
								addEffect(n, "plugin", impPath+"."+fld)
							case "unsafe":
								addEffect(n, "unsafe", impPath+"."+fld)
							case "reflect":
								addEffect(n, "reflect", impPath+"."+fld)
							}
						} else {
							classifyAutoSelector(op, fld, func(cat, sym string) {
								addEffect(n, cat, sym)
							})
						}
					}
				}
				for j := 0; j < int(h.NamedChildCount()); j++ {
					walkHole(h.NamedChild(j))
				}
			}
			walkHole(tree.RootNode())
			tree.Release()
			continue
		}
		i++
	}
}

func (r *TCBReport) FormatText() string {
	if r == nil {
		return "TCB Report\n(no report)\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "TCB Report (overflow-mode: %s)\n", r.OverflowMode)
	fmt.Fprintf(&b, "  proved: %d | bounded: %d | runtime-guarded: %d | disproved: %d | skipped: %d\n",
		r.Summary.Proved, r.Summary.Bounded, r.Summary.RuntimeGuarded, r.Summary.Disproved, r.Summary.Skipped)
	fmt.Fprintf(&b, "  erased requires: %d | overflow risks: %d | unverified effects: %d\n",
		r.Summary.ErasedRequires, r.Summary.OverflowRisks, r.Summary.Effects)
	if len(r.ErasedRequires) > 0 {
		fmt.Fprintf(&b, "Erased requires: %s\n", strings.Join(r.ErasedRequires, ", "))
	}
	if len(r.Effects) > 0 {
		b.WriteString("Unverified effects:\n")
		for _, eff := range r.Effects {
			fmt.Fprintf(&b, "  - line %d:%d [%s] %s\n", eff.Line, eff.Col, eff.Category, eff.Symbol)
		}
	}
	b.WriteString("Assumptions:\n")
	for _, a := range r.Assumptions {
		fmt.Fprintf(&b, "  - %s\n", a)
	}
	return b.String()
}
