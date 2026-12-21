package ferrouswheel

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

type SQLColumnSchema struct {
	Name   string
	GoType string
	PK     bool
	FK     string // e.g. "users.id"
}

type SQLTableSchema struct {
	Name    string
	Columns []SQLColumnSchema
	ColMap  map[string]SQLColumnSchema
}

type SQLSimulationResult struct {
	ParameterizedSQL string
	Args             []string
	BoundParams      []string
	Plan             []string
	Columns          []string
	Rows             [][]string
	Note             string
	Err              error
}

func (r *SQLSimulationResult) FormatHoverMarkdown() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("### SQL Query Preview\n```sql\n")
	b.WriteString(r.ParameterizedSQL)
	b.WriteString("\n```\n")
	if len(r.BoundParams) > 0 {
		fmt.Fprintf(&b, "- **Params**: `%s`\n", strings.Join(r.BoundParams, "`, `"))
	} else if len(r.Args) > 0 {
		fmt.Fprintf(&b, "- **Params**: `%s`\n", strings.Join(r.Args, "`, `"))
	}
	if r.Err != nil {
		fmt.Fprintf(&b, "- **Validation error**: `%s`\n", r.Err.Error())
		return b.String()
	}
	if len(r.Plan) > 0 {
		fmt.Fprintf(&b, "- **Plan**: `%s`\n", strings.Join(r.Plan, " → "))
	}
	if len(r.Columns) > 0 {
		b.WriteString("\n**Simulated sample result:**\n\n| ")
		b.WriteString(strings.Join(r.Columns, " | "))
		b.WriteString(" |\n|")
		for range r.Columns {
			b.WriteString(" --- |")
		}
		b.WriteByte('\n')
		for _, row := range r.Rows {
			b.WriteString("| ")
			b.WriteString(strings.Join(row, " | "))
			b.WriteString(" |\n")
		}
	}
	if r.Note != "" {
		fmt.Fprintf(&b, "\n_%s_\n", r.Note)
	}
	return b.String()
}

func fwSQLQueryPointerType() Type {
	t := &NamedType{
		Name: "_fwSQLQuery",
		Underlying: &StructType{
			Name: "_fwSQLQuery",
			Fields: map[string]Type{
				"SQL":  Primitive("string"),
				"Args": &SliceType{Elem: Primitive("any")},
			},
		},
		Methods: map[string]*FuncType{
			"QuestionSQL":     {Results: []Type{Primitive("string")}},
			"Explain":         {Results: []Type{Primitive("string")}},
			"Query":           {Params: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Rows"}}, Primitive("error")}},
			"QueryContext":    {Params: []Type{&NamedType{Pkg: "context", Name: "Context"}, &PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Rows"}}, Primitive("error")}},
			"QueryRow":        {Params: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Row"}}}},
			"QueryRowContext": {Params: []Type{&NamedType{Pkg: "context", Name: "Context"}, &PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}}, Results: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "Row"}}}},
			"Exec":            {Params: []Type{&PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}}, Results: []Type{&NamedType{Pkg: "sql", Name: "Result"}, Primitive("error")}},
			"ExecContext":     {Params: []Type{&NamedType{Pkg: "context", Name: "Context"}, &PointerType{Elem: &NamedType{Pkg: "sql", Name: "DB"}}}, Results: []Type{&NamedType{Pkg: "sql", Name: "Result"}, Primitive("error")}},
		},
	}
	return &PointerType{Elem: t}
}

func toSnakeCase(name string) string {
	var b strings.Builder
	for i, r := range name {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := rune(name[i-1])
				if unicode.IsLower(prev) || (i+1 < len(name) && unicode.IsLower(rune(name[i+1]))) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func CollectSQLSchemas(root *gotreesitter.Node, lang *gotreesitter.Language, src []byte) map[string]*SQLTableSchema {
	schemas := make(map[string]*SQLTableSchema)
	if root == nil || lang == nil {
		return schemas
	}
	text := func(n *gotreesitter.Node) string {
		if n == nil {
			return ""
		}
		return string(src[n.StartByte():n.EndByte()])
	}

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "schema_table":
			kind := text(n.ChildByFieldName("kind", lang))
			name := text(n.ChildByFieldName("name", lang))
			if kind == "table" && name != "" {
				tbl := &SQLTableSchema{
					Name:   strings.ToLower(name),
					ColMap: make(map[string]SQLColumnSchema),
				}
				for i := 0; i < int(n.NamedChildCount()); i++ {
					colNode := n.NamedChild(i)
					if colNode == nil || colNode.Type(lang) != "schema_column" {
						continue
					}
					cn := colNode.ChildByFieldName("name", lang)
					ct := colNode.ChildByFieldName("type", lang)
					if cn == nil || ct == nil {
						continue
					}
					col := SQLColumnSchema{
						Name:   strings.ToLower(text(cn)),
						GoType: strings.TrimSpace(text(ct)),
					}
					for j := 0; j < int(colNode.NamedChildCount()); j++ {
						opt := colNode.NamedChild(j)
						if opt == nil || opt.Type(lang) != "schema_col_opt" {
							continue
						}
						if flag := opt.ChildByFieldName("flag", lang); flag != nil && text(flag) == "pk" {
							col.PK = true
						}
						if k := opt.ChildByFieldName("key", lang); k != nil && text(k) == "fk" {
							if v := opt.ChildByFieldName("value", lang); v != nil {
								if unq, err := strconv.Unquote(text(v)); err == nil {
									col.FK = strings.ToLower(unq)
								}
							}
						}
					}
					tbl.Columns = append(tbl.Columns, col)
					tbl.ColMap[col.Name] = col
				}
				schemas[tbl.Name] = tbl
			}
		case "struct_declaration":
			nn := n.ChildByFieldName("name", lang)
			if nn == nil {
				break
			}
			tname := strings.ToLower(toSnakeCase(text(nn)))
			if !strings.HasSuffix(tname, "s") {
				tname += "s"
			}
			if _, exists := schemas[tname]; !exists {
				tbl := &SQLTableSchema{Name: tname, ColMap: make(map[string]SQLColumnSchema)}
				for i := 0; i < int(n.NamedChildCount()); i++ {
					f := n.NamedChild(i)
					if f == nil || f.Type(lang) != "struct_field_decl" {
						continue
					}
					fn := f.ChildByFieldName("name", lang)
					ft := f.ChildByFieldName("type", lang)
					if fn == nil || ft == nil {
						continue
					}
					cname := strings.ToLower(toSnakeCase(text(fn)))
					if tag := f.ChildByFieldName("tag", lang); tag != nil {
						rawTag := strings.Trim(text(tag), "`")
						if unq, err := strconv.Unquote(rawTag); err == nil {
							rawTag = unq
						}
						if idx := strings.Index(rawTag, `db:"`); idx >= 0 {
							rest := rawTag[idx+4:]
							if end := strings.IndexByte(rest, '"'); end > 0 {
								colPart := strings.Split(rest[:end], ",")[0]
								colPart = strings.TrimSpace(colPart)
								if colPart != "" && colPart != "-" {
									cname = strings.ToLower(colPart)
								}
							}
						}
					}
					col := SQLColumnSchema{Name: cname, GoType: strings.TrimSpace(text(ft)), PK: cname == "id"}
					tbl.Columns = append(tbl.Columns, col)
					tbl.ColMap[col.Name] = col
				}
				if len(tbl.Columns) > 0 {
					schemas[tname] = tbl
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return schemas
}

func extractSQLTemplateParams(raw string) (sqlText string, args []string, err error) {
	if len(raw) < 5 || !strings.HasPrefix(raw, "sql") {
		return "", nil, fmt.Errorf("invalid sql literal")
	}
	rawMode := raw[3] == '`'
	if (raw[3] != '`' && raw[3] != '"') || raw[len(raw)-1] != raw[3] {
		return "", nil, fmt.Errorf("malformed sql literal delimiter")
	}
	inner := raw[4 : len(raw)-1]
	var out strings.Builder
	inSQ := false
	argNum := 0
	for i := 0; i < len(inner); {
		ch := inner[i]
		if !rawMode && ch == '\\' && i+1 < len(inner) {
			switch inner[i+1] {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case '"', '\\':
				out.WriteByte(inner[i+1])
			default:
				out.WriteByte('\\')
				out.WriteByte(inner[i+1])
			}
			i += 2
			continue
		}
		if !inSQ && ch == '-' && i+1 < len(inner) && inner[i+1] == '-' {
			start := i
			i += 2
			for i < len(inner) && inner[i] != '\n' {
				i++
			}
			out.WriteString(inner[start:i])
			continue
		}
		if !inSQ && ch == '/' && i+1 < len(inner) && inner[i+1] == '*' {
			start := i
			i += 2
			for i+1 < len(inner) && !(inner[i] == '*' && inner[i+1] == '/') {
				i++
			}
			if i+1 < len(inner) {
				i += 2
			} else {
				i = len(inner)
			}
			out.WriteString(inner[start:i])
			continue
		}
		if ch == '\'' {
			if inSQ && i+1 < len(inner) && inner[i+1] == '\'' {
				out.WriteString("''")
				i += 2
				continue
			}
			inSQ = !inSQ
			out.WriteByte(ch)
			i++
			continue
		}
		if !inSQ && ch == '{' {
			if i+1 < len(inner) && inner[i+1] == '{' {
				out.WriteByte('{')
				i += 2
				continue
			}
			end := scanInterpolationEnd(inner, i+1)
			if end < 0 {
				return "", nil, fmt.Errorf("unclosed interpolation { ... } in sql template")
			}
			hole := strings.TrimSpace(inner[i+1 : end])
			if hole == "" {
				return "", nil, fmt.Errorf("empty interpolation in sql template")
			}
			argNum++
			fmt.Fprintf(&out, "$%d", argNum)
			args = append(args, hole)
			i = end + 1
			continue
		}
		if !inSQ && ch == '}' && i+1 < len(inner) && inner[i+1] == '}' {
			out.WriteByte('}')
			i += 2
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return strings.TrimSpace(out.String()), args, nil
}

// --- Pure-Go SQL Tokenizer & Parser ---

type sqlTokKind int

const (
	sqlTokEOF sqlTokKind = iota
	sqlTokWord
	sqlTokNum
	sqlTokStr
	sqlTokParam
	sqlTokOp
	sqlTokComma
	sqlTokDot
	sqlTokLParen
	sqlTokRParen
	sqlTokStar
	sqlTokSemi
)

type sqlTok struct {
	kind sqlTokKind
	val  string
}

func tokenizeSQL(q string) ([]sqlTok, error) {
	var toks []sqlTok
	for i := 0; i < len(q); {
		ch := q[i]
		if unicode.IsSpace(rune(ch)) {
			i++
			continue
		}
		if ch == '-' && i+1 < len(q) && q[i+1] == '-' {
			for i < len(q) && q[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < len(q) && q[i+1] == '*' {
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return nil, fmt.Errorf("unterminated SQL block comment")
			}
			i += 2 + end + 2
			continue
		}
		switch ch {
		case ',':
			toks = append(toks, sqlTok{kind: sqlTokComma, val: ","})
			i++
		case '.':
			toks = append(toks, sqlTok{kind: sqlTokDot, val: "."})
			i++
		case '(':
			toks = append(toks, sqlTok{kind: sqlTokLParen, val: "("})
			i++
		case ')':
			toks = append(toks, sqlTok{kind: sqlTokRParen, val: ")"})
			i++
		case '*':
			toks = append(toks, sqlTok{kind: sqlTokStar, val: "*"})
			i++
		case ';':
			toks = append(toks, sqlTok{kind: sqlTokSemi, val: ";"})
			i++
		case '\'':
			j := i + 1
			var sb strings.Builder
			closed := false
			for j < len(q) {
				if q[j] == '\'' {
					if j+1 < len(q) && q[j+1] == '\'' {
						sb.WriteByte('\'')
						j += 2
						continue
					}
					closed = true
					j++
					break
				}
				sb.WriteByte(q[j])
				j++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated SQL string literal")
			}
			toks = append(toks, sqlTok{kind: sqlTokStr, val: sb.String()})
			i = j
		case '$':
			j := i + 1
			for j < len(q) && q[j] >= '0' && q[j] <= '9' {
				j++
			}
			if j == i+1 {
				return nil, fmt.Errorf("unexpected '$'")
			}
			toks = append(toks, sqlTok{kind: sqlTokParam, val: q[i:j]})
			i = j
		case '?':
			toks = append(toks, sqlTok{kind: sqlTokParam, val: "?"})
			i++
		case '<', '>', '!', '=':
			if i+1 < len(q) && ((ch == '<' && (q[i+1] == '=' || q[i+1] == '>')) || ((ch == '>' || ch == '!') && q[i+1] == '=')) {
				toks = append(toks, sqlTok{kind: sqlTokOp, val: q[i : i+2]})
				i += 2
			} else if ch == '!' {
				return nil, fmt.Errorf("unexpected '!' in SQL")
			} else {
				toks = append(toks, sqlTok{kind: sqlTokOp, val: q[i : i+1]})
				i++
			}
		case '+', '-', '/':
			toks = append(toks, sqlTok{kind: sqlTokOp, val: q[i : i+1]})
			i++
		default:
			if ch >= '0' && ch <= '9' {
				j := i + 1
				dotSeen := false
				for j < len(q) && ((q[j] >= '0' && q[j] <= '9') || (!dotSeen && q[j] == '.')) {
					if q[j] == '.' {
						dotSeen = true
					}
					j++
				}
				toks = append(toks, sqlTok{kind: sqlTokNum, val: q[i:j]})
				i = j
			} else if unicode.IsLetter(rune(ch)) || ch == '_' {
				j := i + 1
				for j < len(q) && (unicode.IsLetter(rune(q[j])) || unicode.IsDigit(rune(q[j])) || q[j] == '_') {
					j++
				}
				toks = append(toks, sqlTok{kind: sqlTokWord, val: q[i:j]})
				i = j
			} else {
				return nil, fmt.Errorf("unexpected character %q in SQL", ch)
			}
		}
	}
	toks = append(toks, sqlTok{kind: sqlTokEOF})
	return toks, nil
}

type sqlSelectItem struct {
	star  bool
	table string // for t.*
	agg   string // "", "COUNT", "SUM", "AVG", "MIN", "MAX"
	arg   string // "*", "col", "t.col"
	col   string // column name for non-agg
	alias string
}

type sqlJoin struct {
	joinType string // "INNER", "LEFT"
	table    string
	alias    string
	leftCol  string
	rightCol string
}

type sqlOrderTerm struct {
	col  string
	desc bool
}

type sqlExpr interface {
	isSQLExpr()
}

type sqlBinaryExpr struct {
	op    string
	left  sqlExpr
	right sqlExpr
}

type sqlNotExpr struct {
	inner sqlExpr
}

type sqlIsNullExpr struct {
	col string
	not bool
}

type sqlInListExpr struct {
	col  string
	vals []sqlExpr
}

type sqlColRefExpr struct {
	table string
	col   string
	isAgg bool
	arg   string
}

type sqlLitExpr struct {
	kind string // "num", "str", "bool", "null", "param"
	val  string
}

func (sqlBinaryExpr) isSQLExpr() {}
func (sqlNotExpr) isSQLExpr()    {}
func (sqlIsNullExpr) isSQLExpr() {}
func (sqlInListExpr) isSQLExpr() {}
func (sqlColRefExpr) isSQLExpr() {}
func (sqlLitExpr) isSQLExpr()    {}

type parsedSQLStmt struct {
	kind       string // "SELECT", "INSERT", "UPDATE", "DELETE"
	distinct   bool
	items      []sqlSelectItem
	fromTable  string
	fromAlias  string
	joins      []sqlJoin
	where      sqlExpr
	groupBy    []string
	having     sqlExpr
	orderBy    []sqlOrderTerm
	limit      int
	offset     int
	hasLimit   bool
	insertCols []string
	setCols    []string
}

type sqlParser struct {
	toks []sqlTok
	pos  int
}

func (p *sqlParser) peek() sqlTok {
	if p.pos >= len(p.toks) {
		return sqlTok{kind: sqlTokEOF}
	}
	return p.toks[p.pos]
}

func (p *sqlParser) peekKW(kw string) bool {
	t := p.peek()
	return t.kind == sqlTokWord && strings.EqualFold(t.val, kw)
}

func (p *sqlParser) next() sqlTok {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *sqlParser) consumeKW(kw string) bool {
	if p.peekKW(kw) {
		p.pos++
		return true
	}
	return false
}

func parseSQLStatement(query string) (*parsedSQLStmt, error) {
	toks, err := tokenizeSQL(query)
	if err != nil {
		return nil, err
	}
	p := &sqlParser{toks: toks}
	stmt := &parsedSQLStmt{limit: -1}
	switch {
	case p.consumeKW("SELECT"):
		stmt.kind = "SELECT"
		if p.consumeKW("DISTINCT") {
			stmt.distinct = true
		}
		items, err := p.parseSelectItems()
		if err != nil {
			return nil, err
		}
		stmt.items = items
		if !p.consumeKW("FROM") {
			return nil, fmt.Errorf("SELECT statement requires FROM clause")
		}
		t := p.next()
		if t.kind != sqlTokWord {
			return nil, fmt.Errorf("expected table name after FROM, got %q", t.val)
		}
		stmt.fromTable = strings.ToLower(t.val)
		if p.peek().kind == sqlTokWord && !isSQLClauseStarter(p.peek().val) {
			if p.consumeKW("AS") {
				al := p.next()
				if al.kind != sqlTokWord {
					return nil, fmt.Errorf("expected table alias after AS")
				}
				stmt.fromAlias = strings.ToLower(al.val)
			} else {
				stmt.fromAlias = strings.ToLower(p.next().val)
			}
		} else {
			stmt.fromAlias = stmt.fromTable
		}

		for p.peekKW("JOIN") || p.peekKW("INNER") || p.peekKW("LEFT") {
			jType := "INNER"
			if p.consumeKW("LEFT") {
				jType = "LEFT"
				p.consumeKW("OUTER")
			} else {
				p.consumeKW("INNER")
			}
			if !p.consumeKW("JOIN") {
				return nil, fmt.Errorf("expected JOIN")
			}
			jt := p.next()
			if jt.kind != sqlTokWord {
				return nil, fmt.Errorf("expected join table name")
			}
			jTbl := strings.ToLower(jt.val)
			jAlias := jTbl
			if p.peek().kind == sqlTokWord && !isSQLClauseStarter(p.peek().val) && !p.peekKW("ON") {
				if p.consumeKW("AS") {
					al := p.next()
					if al.kind == sqlTokWord {
						jAlias = strings.ToLower(al.val)
					}
				} else {
					jAlias = strings.ToLower(p.next().val)
				}
			}
			if !p.consumeKW("ON") {
				return nil, fmt.Errorf("JOIN requires ON condition")
			}
			lc, err := p.parseColRefText()
			if err != nil {
				return nil, err
			}
			op := p.next()
			if op.kind != sqlTokOp || op.val != "=" {
				return nil, fmt.Errorf("JOIN ON expects '=' condition")
			}
			rc, err := p.parseColRefText()
			if err != nil {
				return nil, err
			}
			stmt.joins = append(stmt.joins, sqlJoin{
				joinType: jType,
				table:    jTbl,
				alias:    jAlias,
				leftCol:  strings.ToLower(lc),
				rightCol: strings.ToLower(rc),
			})
		}

		if p.consumeKW("WHERE") {
			w, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			stmt.where = w
		}
		if p.consumeKW("GROUP") {
			if !p.consumeKW("BY") {
				return nil, fmt.Errorf("expected BY after GROUP")
			}
			for {
				col, err := p.parseColRefText()
				if err != nil {
					return nil, err
				}
				stmt.groupBy = append(stmt.groupBy, strings.ToLower(col))
				if p.peek().kind != sqlTokComma {
					break
				}
				p.next()
			}
		}
		if p.consumeKW("HAVING") {
			h, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			stmt.having = h
		}
		if p.consumeKW("ORDER") {
			if !p.consumeKW("BY") {
				return nil, fmt.Errorf("expected BY after ORDER")
			}
			for {
				col, err := p.parseColRefText()
				if err != nil {
					return nil, err
				}
				desc := false
				if p.consumeKW("DESC") {
					desc = true
				} else {
					p.consumeKW("ASC")
				}
				stmt.orderBy = append(stmt.orderBy, sqlOrderTerm{col: strings.ToLower(col), desc: desc})
				if p.peek().kind != sqlTokComma {
					break
				}
				p.next()
			}
		}
		if p.consumeKW("LIMIT") {
			nt := p.next()
			if nt.kind == sqlTokNum {
				stmt.limit, _ = strconv.Atoi(nt.val)
				stmt.hasLimit = true
			} else if nt.kind == sqlTokParam {
				stmt.limit = 5
				stmt.hasLimit = true
			} else {
				return nil, fmt.Errorf("expected number or param after LIMIT")
			}
		}
		if p.consumeKW("OFFSET") {
			nt := p.next()
			if nt.kind == sqlTokNum {
				stmt.offset, _ = strconv.Atoi(nt.val)
			} else if nt.kind != sqlTokParam {
				return nil, fmt.Errorf("expected number after OFFSET")
			}
		}
	case p.consumeKW("INSERT"):
		stmt.kind = "INSERT"
		if !p.consumeKW("INTO") {
			return nil, fmt.Errorf("INSERT requires INTO")
		}
		tn := p.next()
		if tn.kind != sqlTokWord {
			return nil, fmt.Errorf("expected table name after INSERT INTO")
		}
		stmt.fromTable = strings.ToLower(tn.val)
		stmt.fromAlias = stmt.fromTable
		if p.peek().kind == sqlTokLParen {
			p.next()
			for p.peek().kind != sqlTokRParen && p.peek().kind != sqlTokEOF {
				c := p.next()
				if c.kind == sqlTokWord {
					stmt.insertCols = append(stmt.insertCols, strings.ToLower(c.val))
				}
				if p.peek().kind == sqlTokComma {
					p.next()
				} else {
					break
				}
			}
			if p.peek().kind != sqlTokRParen {
				return nil, fmt.Errorf("unclosed column list in INSERT")
			}
			p.next()
		}
		if !p.consumeKW("VALUES") {
			return nil, fmt.Errorf("INSERT requires VALUES")
		}
	case p.consumeKW("UPDATE"):
		stmt.kind = "UPDATE"
		tn := p.next()
		if tn.kind != sqlTokWord {
			return nil, fmt.Errorf("expected table name after UPDATE")
		}
		stmt.fromTable = strings.ToLower(tn.val)
		stmt.fromAlias = stmt.fromTable
		if !p.consumeKW("SET") {
			return nil, fmt.Errorf("UPDATE requires SET")
		}
		for {
			c := p.next()
			if c.kind != sqlTokWord {
				return nil, fmt.Errorf("expected column name in SET")
			}
			stmt.setCols = append(stmt.setCols, strings.ToLower(c.val))
			if op := p.next(); op.val != "=" {
				return nil, fmt.Errorf("expected '=' in SET")
			}
			if _, err := p.parsePrimaryExpr(); err != nil {
				return nil, err
			}
			if p.peek().kind != sqlTokComma {
				break
			}
			p.next()
		}
		if p.consumeKW("WHERE") {
			w, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			stmt.where = w
		}
	case p.consumeKW("DELETE"):
		stmt.kind = "DELETE"
		if !p.consumeKW("FROM") {
			return nil, fmt.Errorf("DELETE requires FROM")
		}
		tn := p.next()
		if tn.kind != sqlTokWord {
			return nil, fmt.Errorf("expected table name after DELETE FROM")
		}
		stmt.fromTable = strings.ToLower(tn.val)
		stmt.fromAlias = stmt.fromTable
		if p.consumeKW("WHERE") {
			w, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			stmt.where = w
		}
	default:
		return nil, fmt.Errorf("unsupported or malformed SQL statement starting at %q", p.peek().val)
	}
	return stmt, nil
}

func isSQLClauseStarter(w string) bool {
	switch strings.ToUpper(w) {
	case "WHERE", "JOIN", "INNER", "LEFT", "RIGHT", "ON", "GROUP", "HAVING", "ORDER", "LIMIT", "OFFSET", "VALUES", "SET":
		return true
	}
	return false
}

func (p *sqlParser) parseSelectItems() ([]sqlSelectItem, error) {
	var items []sqlSelectItem
	for {
		tok := p.peek()
		if tok.kind == sqlTokStar {
			p.next()
			items = append(items, sqlSelectItem{star: true})
		} else if tok.kind == sqlTokWord {
			up := strings.ToUpper(tok.val)
			if (up == "COUNT" || up == "SUM" || up == "AVG" || up == "MIN" || up == "MAX") &&
				p.pos+1 < len(p.toks) && p.toks[p.pos+1].kind == sqlTokLParen {
				p.next()
				p.next()
				arg := "*"
				if p.peek().kind == sqlTokStar {
					p.next()
				} else {
					ref, err := p.parseColRefText()
					if err != nil {
						return nil, err
					}
					arg = strings.ToLower(ref)
				}
				if p.peek().kind != sqlTokRParen {
					return nil, fmt.Errorf("expected ')' after %s(...)", up)
				}
				p.next()
				alias := strings.ToLower(up)
				if arg != "*" {
					alias += "_" + strings.ReplaceAll(arg, ".", "_")
				}
				if p.consumeKW("AS") {
					if al := p.next(); al.kind == sqlTokWord {
						alias = al.val
					}
				}
				items = append(items, sqlSelectItem{agg: up, arg: arg, alias: alias})
			} else {
				first := strings.ToLower(p.next().val)
				if p.peek().kind == sqlTokDot {
					p.next()
					if p.peek().kind == sqlTokStar {
						p.next()
						items = append(items, sqlSelectItem{star: true, table: first})
					} else {
						c2 := p.next()
						if c2.kind != sqlTokWord {
							return nil, fmt.Errorf("expected column after '.'")
						}
						col := first + "." + strings.ToLower(c2.val)
						alias := strings.ToLower(c2.val)
						if p.consumeKW("AS") {
							if al := p.next(); al.kind == sqlTokWord {
								alias = al.val
							}
						}
						items = append(items, sqlSelectItem{col: col, alias: alias})
					}
				} else {
					alias := first
					if p.consumeKW("AS") {
						if al := p.next(); al.kind == sqlTokWord {
							alias = al.val
						}
					}
					items = append(items, sqlSelectItem{col: first, alias: alias})
				}
			}
		} else {
			return nil, fmt.Errorf("unexpected token %q in SELECT list", tok.val)
		}
		if p.peek().kind != sqlTokComma {
			break
		}
		p.next()
	}
	return items, nil
}

func (p *sqlParser) parseColRefText() (string, error) {
	t := p.next()
	if t.kind != sqlTokWord {
		return "", fmt.Errorf("expected identifier, got %q", t.val)
	}
	if p.peek().kind == sqlTokDot {
		p.next()
		c := p.next()
		if c.kind != sqlTokWord {
			return "", fmt.Errorf("expected column after '.'")
		}
		return t.val + "." + c.val, nil
	}
	return t.val, nil
}

func (p *sqlParser) parseExpr() (sqlExpr, error) {
	return p.parseOr()
}

func (p *sqlParser) parseOr() (sqlExpr, error) {
	l, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.consumeKW("OR") {
		r, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		l = sqlBinaryExpr{op: "OR", left: l, right: r}
	}
	return l, nil
}

func (p *sqlParser) parseAnd() (sqlExpr, error) {
	l, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.consumeKW("AND") {
		r, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		l = sqlBinaryExpr{op: "AND", left: l, right: r}
	}
	return l, nil
}

func (p *sqlParser) parseNot() (sqlExpr, error) {
	if p.consumeKW("NOT") {
		in, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return sqlNotExpr{inner: in}, nil
	}
	return p.parseCmp()
}

func (p *sqlParser) parseCmp() (sqlExpr, error) {
	l, err := p.parsePrimaryExpr()
	if err != nil {
		return nil, err
	}
	if p.consumeKW("IS") {
		not := p.consumeKW("NOT")
		if !p.consumeKW("NULL") {
			return nil, fmt.Errorf("expected NULL after IS")
		}
		if col, ok := l.(sqlColRefExpr); ok {
			name := col.col
			if col.table != "" {
				name = col.table + "." + col.col
			}
			return sqlIsNullExpr{col: name, not: not}, nil
		}
	}
	if p.consumeKW("IN") {
		if p.peek().kind != sqlTokLParen {
			return nil, fmt.Errorf("expected '(' after IN")
		}
		p.next()
		var vals []sqlExpr
		for p.peek().kind != sqlTokRParen && p.peek().kind != sqlTokEOF {
			v, err := p.parsePrimaryExpr()
			if err != nil {
				return nil, err
			}
			vals = append(vals, v)
			if p.peek().kind == sqlTokComma {
				p.next()
			} else {
				break
			}
		}
		if p.peek().kind == sqlTokRParen {
			p.next()
		}
		if col, ok := l.(sqlColRefExpr); ok {
			name := col.col
			if col.table != "" {
				name = col.table + "." + col.col
			}
			return sqlInListExpr{col: name, vals: vals}, nil
		}
	}
	if p.consumeKW("LIKE") {
		r, err := p.parsePrimaryExpr()
		if err != nil {
			return nil, err
		}
		return sqlBinaryExpr{op: "LIKE", left: l, right: r}, nil
	}
	if p.peek().kind == sqlTokOp {
		op := p.next().val
		r, err := p.parsePrimaryExpr()
		if err != nil {
			return nil, err
		}
		return sqlBinaryExpr{op: op, left: l, right: r}, nil
	}
	return l, nil
}

func (p *sqlParser) parsePrimaryExpr() (sqlExpr, error) {
	tok := p.peek()
	switch tok.kind {
	case sqlTokLParen:
		p.next()
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind == sqlTokRParen {
			p.next()
		}
		return e, nil
	case sqlTokNum:
		p.next()
		return sqlLitExpr{kind: "num", val: tok.val}, nil
	case sqlTokStr:
		p.next()
		return sqlLitExpr{kind: "str", val: tok.val}, nil
	case sqlTokParam:
		p.next()
		return sqlLitExpr{kind: "param", val: tok.val}, nil
	case sqlTokWord:
		up := strings.ToUpper(tok.val)
		if up == "TRUE" || up == "FALSE" {
			p.next()
			return sqlLitExpr{kind: "bool", val: strings.ToLower(up)}, nil
		}
		if up == "NULL" {
			p.next()
			return sqlLitExpr{kind: "null", val: "NULL"}, nil
		}
		// Aggregate in HAVING (e.g. HAVING COUNT(*) > 1)
		if (up == "COUNT" || up == "SUM" || up == "AVG" || up == "MIN" || up == "MAX") &&
			p.pos+1 < len(p.toks) && p.toks[p.pos+1].kind == sqlTokLParen {
			p.next()
			p.next()
			arg := "*"
			if p.peek().kind == sqlTokStar {
				p.next()
			} else {
				ref, err := p.parseColRefText()
				if err != nil {
					return nil, err
				}
				arg = strings.ToLower(ref)
			}
			if p.peek().kind == sqlTokRParen {
				p.next()
			}
			name := strings.ToLower(up)
			if arg != "*" {
				name += "_" + strings.ReplaceAll(arg, ".", "_")
			}
			return sqlColRefExpr{col: name, isAgg: true, arg: arg}, nil
		}
		p.next()
		first := strings.ToLower(tok.val)
		if p.peek().kind == sqlTokDot {
			p.next()
			c := p.next()
			if c.kind != sqlTokWord {
				return nil, fmt.Errorf("expected column after '.'")
			}
			return sqlColRefExpr{table: first, col: strings.ToLower(c.val)}, nil
		}
		return sqlColRefExpr{col: first}, nil
	}
	return nil, fmt.Errorf("unexpected token %q in SQL expression", tok.val)
}

func validateSQLAgainstSchemas(stmt *parsedSQLStmt, schemas map[string]*SQLTableSchema) error {
	if len(schemas) == 0 {
		return nil
	}
	aliasToTable := make(map[string]*SQLTableSchema)
	if stmt.fromTable != "" {
		if tbl, ok := schemas[stmt.fromTable]; ok {
			aliasToTable[stmt.fromTable] = tbl
			if stmt.fromAlias != "" {
				aliasToTable[stmt.fromAlias] = tbl
			}
		} else {
			return fmt.Errorf("unknown table %q", stmt.fromTable)
		}
	}
	for _, j := range stmt.joins {
		if tbl, ok := schemas[j.table]; ok {
			aliasToTable[j.table] = tbl
			if j.alias != "" {
				aliasToTable[j.alias] = tbl
			}
		} else {
			return fmt.Errorf("unknown joined table %q", j.table)
		}
	}
	if len(aliasToTable) == 0 {
		return nil
	}

	checkCol := func(ref string) error {
		if ref == "" || ref == "*" {
			return nil
		}
		if dot := strings.IndexByte(ref, '.'); dot >= 0 {
			ta := ref[:dot]
			co := ref[dot+1:]
			tbl, ok := aliasToTable[ta]
			if !ok {
				return fmt.Errorf("unknown table qualifier %q", ta)
			}
			if _, exists := tbl.ColMap[co]; !exists {
				return fmt.Errorf("unknown column %q on table %q", co, tbl.Name)
			}
			return nil
		}
		if len(stmt.joins) == 0 {
			if tbl, ok := aliasToTable[stmt.fromTable]; ok {
				if _, exists := tbl.ColMap[ref]; !exists {
					return fmt.Errorf("unknown column %q on table %q", ref, tbl.Name)
				}
			}
		} else {
			found := false
			for _, tbl := range aliasToTable {
				if _, exists := tbl.ColMap[ref]; exists {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("unknown column %q in joined query", ref)
			}
		}
		return nil
	}

	for _, it := range stmt.items {
		if it.star {
			continue
		}
		if it.col != "" {
			if err := checkCol(it.col); err != nil {
				return err
			}
		}
		if it.arg != "" && it.arg != "*" {
			if err := checkCol(it.arg); err != nil {
				return err
			}
		}
	}
	for _, j := range stmt.joins {
		if err := checkCol(j.leftCol); err != nil {
			return err
		}
		if err := checkCol(j.rightCol); err != nil {
			return err
		}
	}
	for _, gb := range stmt.groupBy {
		if err := checkCol(gb); err != nil {
			return err
		}
	}
	selectAliases := make(map[string]bool, len(stmt.items))
	for _, it := range stmt.items {
		if it.alias != "" {
			selectAliases[strings.ToLower(it.alias)] = true
		}
	}
	for _, ob := range stmt.orderBy {
		if selectAliases[ob.col] {
			continue
		}
		if err := checkCol(ob.col); err != nil {
			return err
		}
	}
	for _, c := range stmt.insertCols {
		if err := checkCol(c); err != nil {
			return err
		}
	}
	for _, c := range stmt.setCols {
		if err := checkCol(c); err != nil {
			return err
		}
	}
	if err := validateSQLExprCols(stmt.having, func(ref string) error {
		if selectAliases[strings.ToLower(ref)] {
			return nil
		}
		return checkCol(ref)
	}); err != nil {
		return err
	}
	return validateSQLExprCols(stmt.where, checkCol)
}

func validateSQLExprCols(e sqlExpr, checkCol func(string) error) error {
	if e == nil {
		return nil
	}
	switch v := e.(type) {
	case sqlBinaryExpr:
		if err := validateSQLExprCols(v.left, checkCol); err != nil {
			return err
		}
		return validateSQLExprCols(v.right, checkCol)
	case sqlNotExpr:
		return validateSQLExprCols(v.inner, checkCol)
	case sqlIsNullExpr:
		return checkCol(v.col)
	case sqlInListExpr:
		return checkCol(v.col)
	case sqlColRefExpr:
		if v.isAgg {
			if v.arg == "" || v.arg == "*" {
				return nil
			}
			return checkCol(v.arg)
		}
		name := v.col
		if v.table != "" {
			name = v.table + "." + v.col
		}
		return checkCol(name)
	}
	return nil
}

// --- In-Memory Sample Relational Simulator ---

type simVal struct {
	null   bool
	num    float64
	isNum  bool
	str    string
	b      bool
	isBool bool
}

func (v simVal) display() string {
	if v.null {
		return "NULL"
	}
	if v.isBool {
		return strconv.FormatBool(v.b)
	}
	if v.isNum {
		if v.num == float64(int64(v.num)) {
			return strconv.FormatInt(int64(v.num), 10)
		}
		return fmt.Sprintf("%.2f", v.num)
	}
	return v.str
}

type simRow map[string]simVal

func buildSampleTable(name string, schema *SQLTableSchema) ([]string, []simRow) {
	var cols []string
	if schema != nil && len(schema.Columns) > 0 {
		for _, c := range schema.Columns {
			cols = append(cols, c.Name)
		}
	} else {
		cols = []string{"id", "name", "status", "amount"}
	}
	rows := make([]simRow, 4)
	names := []string{"alice", "bob", "carol", "dave"}
	statuses := []string{"active", "active", "pending", "closed"}
	titles := []string{"ship wave 2", "add sql hover", "prove bounds", "polish docs"}
	for idx := 0; idx < 4; idx++ {
		r := make(simRow, len(cols))
		for cIdx, cName := range cols {
			colType := ""
			if schema != nil {
				colType = schema.ColMap[cName].GoType
			}
			r[cName] = sampleCellValue(cName, colType, idx, cIdx, names, statuses, titles)
		}
		rows[idx] = r
	}
	return cols, rows
}

func sampleCellValue(cName, colType string, rowIdx, _ int, names, statuses, titles []string) simVal {
	low := strings.ToLower(cName)
	idVal := float64(rowIdx + 1)
	switch {
	case low == "id":
		return simVal{isNum: true, num: idVal}
	case strings.HasSuffix(low, "_id"):
		fkID := float64((rowIdx % 3) + 1)
		return simVal{isNum: true, num: fkID}
	case colType == "bool" || low == "done" || low == "active" || strings.HasPrefix(low, "is_"):
		return simVal{isBool: true, b: rowIdx%2 == 0}
	case strings.Contains(colType, "int") || strings.Contains(colType, "float") ||
		low == "amount" || low == "total" || low == "price" || low == "count" || low == "age" || low == "port":
		if low == "age" {
			return simVal{isNum: true, num: float64(22 + rowIdx*7)}
		}
		if strings.Contains(colType, "float") || low == "amount" || low == "total" || low == "price" {
			return simVal{isNum: true, num: float64((rowIdx + 1) * 25)}
		}
		return simVal{isNum: true, num: idVal * 10}
	case low == "name" || low == "user" || low == "author":
		return simVal{str: names[rowIdx%len(names)]}
	case low == "email":
		return simVal{str: names[rowIdx%len(names)] + "@m31.dev"}
	case low == "role":
		roles := []string{"admin", "member", "admin", "viewer"}
		return simVal{str: roles[rowIdx%len(roles)]}
	case low == "status":
		return simVal{str: statuses[rowIdx%len(statuses)]}
	case low == "title":
		return simVal{str: titles[rowIdx%len(titles)]}
	default:
		return simVal{str: fmt.Sprintf("%s_%d", low, rowIdx+1)}
	}
}

func inferSampleParamValues(args []string) map[string]simVal {
	out, _ := inferSampleParamValuesWithBindings(args, nil)
	return out
}

func inferSampleParamValuesWithBindings(args []string, bindings map[string]simVal) (map[string]simVal, []string) {
	out := make(map[string]simVal, len(args))
	bound := make([]string, 0, len(args))
	for i, arg := range args {
		pname := fmt.Sprintf("$%d", i+1)
		trim := strings.TrimSpace(arg)
		if bv, ok := bindings[trim]; ok {
			out[pname] = bv
			if bv.isNum || bv.isBool {
				bound = append(bound, fmt.Sprintf("%s=%s", trim, bv.display()))
			} else {
				bound = append(bound, fmt.Sprintf("%s=%q", trim, bv.str))
			}
			continue
		}
		bound = append(bound, trim)
		if v, err := strconv.ParseFloat(trim, 64); err == nil {
			out[pname] = simVal{isNum: true, num: v}
			continue
		}
		if unq, err := strconv.Unquote(trim); err == nil {
			out[pname] = simVal{str: unq}
			continue
		}
		if trim == "true" || trim == "false" {
			out[pname] = simVal{isBool: true, b: trim == "true"}
			continue
		}
		low := strings.ToLower(trim)
		switch {
		case strings.Contains(low, "id") || strings.Contains(low, "limit") || strings.Contains(low, "min") || strings.Contains(low, "max") || strings.Contains(low, "count") || strings.Contains(low, "age"):
			out[pname] = simVal{isNum: true, num: 1}
		case strings.Contains(low, "role"):
			out[pname] = simVal{str: "admin"}
		case strings.Contains(low, "status"):
			out[pname] = simVal{str: "active"}
		case strings.Contains(low, "name"):
			out[pname] = simVal{str: "alice"}
		default:
			out[pname] = simVal{str: "active", isNum: true, num: 1}
		}
	}
	return out, bound
}

func parseLiteralSimVal(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (simVal, bool) {
	if n == nil || lang == nil {
		return simVal{}, false
	}
	txt := strings.TrimSpace(string(src[n.StartByte():n.EndByte()]))
	switch n.Type(lang) {
	case "interpreted_string_literal", "raw_string_literal":
		if u, err := strconv.Unquote(txt); err == nil {
			return simVal{str: u}, true
		}
	case "int_literal", "float_literal":
		if f, err := strconv.ParseFloat(strings.ReplaceAll(txt, "_", ""), 64); err == nil {
			return simVal{isNum: true, num: f}, true
		}
	case "unary_expression":
		if strings.HasPrefix(txt, "-") {
			if f, err := strconv.ParseFloat(strings.TrimSpace(txt), 64); err == nil {
				return simVal{isNum: true, num: f}, true
			}
		}
	case "true":
		return simVal{isBool: true, b: true}, true
	case "false":
		return simVal{isBool: true, b: false}, true
	}
	return simVal{}, false
}

func collectLocalSQLBindings(root, sqlNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) map[string]simVal {
	if root == nil || sqlNode == nil || lang == nil {
		return nil
	}
	cutoff := sqlNode.StartByte()
	bindings := make(map[string]simVal)
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || n.StartByte() >= cutoff {
			return
		}
		switch n.Type(lang) {
		case "let_declaration":
			nameN := n.ChildByFieldName("name", lang)
			valN := n.ChildByFieldName("value", lang)
			if nameN != nil && valN != nil {
				if sv, ok := parseLiteralSimVal(valN, lang, src); ok {
					bindings[strings.TrimSpace(string(src[nameN.StartByte():nameN.EndByte()]))] = sv
				}
			}
		case "short_var_declaration", "var_spec", "const_spec":
			left := n.ChildByFieldName("left", lang)
			right := n.ChildByFieldName("right", lang)
			if left == nil {
				left = n.ChildByFieldName("name", lang)
			}
			if right == nil {
				right = n.ChildByFieldName("value", lang)
			}
			if left != nil && right != nil {
				lv := right
				if lv.Type(lang) == "expression_list" && lv.NamedChildCount() == 1 {
					lv = lv.NamedChild(0)
				}
				if sv, ok := parseLiteralSimVal(lv, lang, src); ok {
					lname := strings.TrimSpace(string(src[left.StartByte():left.EndByte()]))
					if isSimpleIdent(lname) {
						bindings[lname] = sv
					}
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return bindings
}

func SimulateSQLQuery(rawSQLToken string, schemas map[string]*SQLTableSchema) *SQLSimulationResult {
	return SimulateSQLQueryWithBindings(rawSQLToken, schemas, nil)
}

func SimulateSQLQueryWithBindings(rawSQLToken string, schemas map[string]*SQLTableSchema, bindings map[string]simVal) *SQLSimulationResult {
	paramSQL, args, err := extractSQLTemplateParams(rawSQLToken)
	res := &SQLSimulationResult{ParameterizedSQL: paramSQL, Args: args}
	if err != nil {
		res.Err = err
		return res
	}
	stmt, err := parseSQLStatement(paramSQL)
	if err != nil {
		res.Err = err
		return res
	}
	if err := validateSQLAgainstSchemas(stmt, schemas); err != nil {
		res.Err = err
		return res
	}
	paramVals, boundParams := inferSampleParamValuesWithBindings(args, bindings)
	res.BoundParams = boundParams

	if stmt.kind != "SELECT" {
		cols, rows := buildSampleTable(stmt.fromTable, schemas[stmt.fromTable])
		res.Plan = []string{stmt.kind + " " + stmt.fromTable}
		matched := 0
		for _, r := range rows {
			if stmt.where == nil || evalSQLPredicate(stmt.where, r, paramVals) {
				matched++
			}
		}
		if stmt.kind == "INSERT" {
			matched = 1
		}
		res.Columns = cols
		if len(rows) > 0 {
			res.Rows = make([][]string, 0, min(len(rows), 2))
			for i := 0; i < min(len(rows), 2); i++ {
				rowStr := make([]string, len(cols))
				for j, c := range cols {
					rowStr[j] = rows[i][c].display()
				}
				res.Rows = append(res.Rows, rowStr)
			}
		}
		res.Note = fmt.Sprintf("Simulated %s on sample `%s`: ~%d row(s) affected", stmt.kind, stmt.fromTable, matched)
		return res
	}

	// SELECT simulation
	fromCols, fromRows := buildSampleTable(stmt.fromTable, schemas[stmt.fromTable])
	res.Plan = append(res.Plan, "Scan "+stmt.fromTable)

	type joinedRow struct {
		vals simRow
	}
	var current []simRow
	allCols := make([]string, 0, len(fromCols))
	for _, c := range fromCols {
		allCols = append(allCols, stmt.fromAlias+"."+c)
	}
	for _, r := range fromRows {
		nr := make(simRow, len(r)*2)
		for k, v := range r {
			nr[k] = v
			nr[stmt.fromAlias+"."+k] = v
		}
		current = append(current, nr)
	}

	for _, j := range stmt.joins {
		jCols, jRows := buildSampleTable(j.table, schemas[j.table])
		joinKind := strings.ToLower(j.joinType)
		if len(joinKind) > 0 {
			joinKind = strings.ToUpper(joinKind[:1]) + joinKind[1:]
		}
		res.Plan = append(res.Plan, fmt.Sprintf("%sJoin %s", joinKind, j.table))
		for _, c := range jCols {
			allCols = append(allCols, j.alias+"."+c)
		}
		var next []simRow
		for _, lr := range current {
			matchedAny := false
			for _, rr := range jRows {
				rPrefixed := make(simRow, len(lr)+len(rr)*2)
				for k, v := range lr {
					rPrefixed[k] = v
				}
				for k, v := range rr {
					if _, exists := rPrefixed[k]; !exists {
						rPrefixed[k] = v
					}
					rPrefixed[j.alias+"."+k] = v
				}
				lv := lookupRowCol(rPrefixed, j.leftCol)
				rv := lookupRowCol(rPrefixed, j.rightCol)
				if !lv.null && !rv.null && sqlValsEqual(lv, rv) {
					matchedAny = true
					next = append(next, rPrefixed)
				}
			}
			if !matchedAny && j.joinType == "LEFT" {
				cp := make(simRow, len(lr)+len(jCols))
				for k, v := range lr {
					cp[k] = v
				}
				for _, c := range jCols {
					cp[j.alias+"."+c] = simVal{null: true}
				}
				next = append(next, cp)
			}
		}
		current = next
	}

	if stmt.where != nil {
		res.Plan = append(res.Plan, "Filter")
		var filtered []simRow
		for _, r := range current {
			if evalSQLPredicate(stmt.where, r, paramVals) {
				filtered = append(filtered, r)
			}
		}
		current = filtered
	}

	hasAgg := false
	for _, it := range stmt.items {
		if it.agg != "" {
			hasAgg = true
			break
		}
	}

	var outCols []string
	var outRows []simRow

	if hasAgg || len(stmt.groupBy) > 0 {
		if len(stmt.groupBy) > 0 {
			res.Plan = append(res.Plan, "GroupBy")
		} else {
			res.Plan = append(res.Plan, "Aggregate")
		}
		type grp struct {
			key  string
			rows []simRow
		}
		var groups []*grp
		grpMap := make(map[string]*grp)
		for _, r := range current {
			var kb strings.Builder
			for _, gb := range stmt.groupBy {
				kb.WriteString(lookupRowCol(r, gb).display())
				kb.WriteByte('|')
			}
			key := kb.String()
			g, ok := grpMap[key]
			if !ok {
				g = &grp{key: key}
				grpMap[key] = g
				groups = append(groups, g)
			}
			g.rows = append(g.rows, r)
		}
		if len(groups) == 0 && len(stmt.groupBy) == 0 {
			groups = append(groups, &grp{})
		}
		for _, it := range stmt.items {
			if it.alias != "" {
				outCols = append(outCols, it.alias)
			} else if it.col != "" {
				outCols = append(outCols, it.col)
			} else {
				outCols = append(outCols, "col")
			}
		}
		for _, g := range groups {
			outR := make(simRow)
			for idx, it := range stmt.items {
				colName := outCols[idx]
				if it.agg != "" {
					val := evalSQLAggregate(it.agg, it.arg, g.rows)
					outR[colName] = val
					aggKey := strings.ToLower(it.agg)
					if it.arg != "*" {
						aggKey += "_" + strings.ReplaceAll(it.arg, ".", "_")
					}
					outR[aggKey] = val
				} else if len(g.rows) > 0 {
					outR[colName] = lookupRowCol(g.rows[0], it.col)
				}
			}
			if stmt.having == nil || evalSQLPredicate(stmt.having, outR, paramVals) {
				outRows = append(outRows, outR)
			}
		}
	} else {
		// Projection
		for _, it := range stmt.items {
			if it.star {
				if it.table != "" {
					for _, fc := range allCols {
						if strings.HasPrefix(fc, it.table+".") {
							outCols = append(outCols, strings.TrimPrefix(fc, it.table+"."))
						}
					}
				} else if len(stmt.joins) == 0 {
					outCols = append(outCols, fromCols...)
				} else {
					outCols = append(outCols, allCols...)
				}
			} else {
				name := it.alias
				if name == "" {
					name = it.col
				}
				outCols = append(outCols, name)
			}
		}
		for _, r := range current {
			outR := make(simRow, len(outCols))
			for _, it := range stmt.items {
				if it.star {
					if it.table != "" {
						for _, fc := range allCols {
							if strings.HasPrefix(fc, it.table+".") {
								short := strings.TrimPrefix(fc, it.table+".")
								outR[short] = lookupRowCol(r, fc)
							}
						}
					} else if len(stmt.joins) == 0 {
						for _, c := range fromCols {
							outR[c] = lookupRowCol(r, c)
						}
					} else {
						for _, fc := range allCols {
							outR[fc] = lookupRowCol(r, fc)
						}
					}
				} else {
					name := it.alias
					if name == "" {
						name = it.col
					}
					outR[name] = lookupRowCol(r, it.col)
				}
			}
			outRows = append(outRows, outR)
		}
	}

	if stmt.distinct {
		res.Plan = append(res.Plan, "Distinct")
		seen := make(map[string]bool)
		var uniq []simRow
		for _, r := range outRows {
			var kb strings.Builder
			for _, c := range outCols {
				kb.WriteString(r[c].display())
				kb.WriteByte('|')
			}
			if !seen[kb.String()] {
				seen[kb.String()] = true
				uniq = append(uniq, r)
			}
		}
		outRows = uniq
	}

	if len(stmt.orderBy) > 0 {
		res.Plan = append(res.Plan, "Sort")
		sort.SliceStable(outRows, func(i, j int) bool {
			for _, ot := range stmt.orderBy {
				lv := lookupRowCol(outRows[i], ot.col)
				rv := lookupRowCol(outRows[j], ot.col)
				cmp := compareSimVals(lv, rv)
				if cmp == 0 {
					continue
				}
				if ot.desc {
					return cmp > 0
				}
				return cmp < 0
			}
			return false
		})
	}

	if stmt.offset > 0 && stmt.offset < len(outRows) {
		outRows = outRows[stmt.offset:]
	} else if stmt.offset >= len(outRows) {
		outRows = nil
	}
	if stmt.hasLimit && stmt.limit >= 0 {
		res.Plan = append(res.Plan, fmt.Sprintf("Limit(%d)", stmt.limit))
		if stmt.limit < len(outRows) {
			outRows = outRows[:stmt.limit]
		}
	}

	res.Columns = outCols
	for _, r := range outRows {
		rowStrs := make([]string, len(outCols))
		for idx, c := range outCols {
			rowStrs[idx] = r[c].display()
		}
		res.Rows = append(res.Rows, rowStrs)
	}
	return res
}

func evalSQLAggregate(agg, arg string, rows []simRow) simVal {
	switch agg {
	case "COUNT":
		if arg == "*" {
			return simVal{isNum: true, num: float64(len(rows))}
		}
		cnt := 0
		for _, r := range rows {
			if !lookupRowCol(r, arg).null {
				cnt++
			}
		}
		return simVal{isNum: true, num: float64(cnt)}
	case "SUM", "AVG":
		sum := 0.0
		cnt := 0
		for _, r := range rows {
			v := lookupRowCol(r, arg)
			if !v.null && v.isNum {
				sum += v.num
				cnt++
			}
		}
		if agg == "AVG" && cnt > 0 {
			return simVal{isNum: true, num: sum / float64(cnt)}
		}
		return simVal{isNum: true, num: sum}
	case "MIN", "MAX":
		var best simVal
		has := false
		for _, r := range rows {
			v := lookupRowCol(r, arg)
			if v.null {
				continue
			}
			if !has {
				best = v
				has = true
				continue
			}
			cmp := compareSimVals(v, best)
			if (agg == "MIN" && cmp < 0) || (agg == "MAX" && cmp > 0) {
				best = v
			}
		}
		if !has {
			return simVal{null: true}
		}
		return best
	}
	return simVal{null: true}
}

func lookupRowCol(r simRow, name string) simVal {
	if v, ok := r[name]; ok {
		return v
	}
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		if v, ok := r[name[dot+1:]]; ok {
			return v
		}
	}
	for k, v := range r {
		if dot := strings.LastIndexByte(k, '.'); dot >= 0 && k[dot+1:] == name {
			return v
		}
	}
	return simVal{null: true}
}

func evalSQLExprVal(e sqlExpr, r simRow, params map[string]simVal) simVal {
	switch v := e.(type) {
	case sqlColRefExpr:
		name := v.col
		if v.table != "" {
			name = v.table + "." + v.col
		}
		return lookupRowCol(r, name)
	case sqlLitExpr:
		switch v.kind {
		case "num":
			n, _ := strconv.ParseFloat(v.val, 64)
			return simVal{isNum: true, num: n}
		case "str":
			return simVal{str: v.val}
		case "bool":
			return simVal{isBool: true, b: v.val == "true"}
		case "null":
			return simVal{null: true}
		case "param":
			if pv, ok := params[v.val]; ok {
				return pv
			}
			return simVal{str: "active", isNum: true, num: 1}
		}
	}
	return simVal{null: true}
}

func sqlValsEqual(a, b simVal) bool {
	if a.null || b.null {
		return false
	}
	if a.isBool && b.isBool {
		return a.b == b.b
	}
	if a.isNum && b.isNum {
		return a.num == b.num
	}
	return a.display() == b.display()
}

func compareSimVals(a, b simVal) int {
	if a.isNum && b.isNum {
		if a.num < b.num {
			return -1
		}
		if a.num > b.num {
			return 1
		}
		return 0
	}
	as, bs := a.display(), b.display()
	return strings.Compare(as, bs)
}

func evalSQLPredicate(e sqlExpr, r simRow, params map[string]simVal) bool {
	if e == nil {
		return true
	}
	switch v := e.(type) {
	case sqlNotExpr:
		return !evalSQLPredicate(v.inner, r, params)
	case sqlIsNullExpr:
		val := lookupRowCol(r, v.col)
		if v.not {
			return !val.null
		}
		return val.null
	case sqlInListExpr:
		lv := lookupRowCol(r, v.col)
		for _, item := range v.vals {
			if sqlValsEqual(lv, evalSQLExprVal(item, r, params)) {
				return true
			}
		}
		return false
	case sqlBinaryExpr:
		switch v.op {
		case "AND":
			return evalSQLPredicate(v.left, r, params) && evalSQLPredicate(v.right, r, params)
		case "OR":
			return evalSQLPredicate(v.left, r, params) || evalSQLPredicate(v.right, r, params)
		}
		lv := evalSQLExprVal(v.left, r, params)
		rv := evalSQLExprVal(v.right, r, params)
		if lv.null || rv.null {
			return false
		}
		switch v.op {
		case "=":
			return sqlValsEqual(lv, rv)
		case "!=", "<>":
			return !sqlValsEqual(lv, rv)
		case "<":
			return compareSimVals(lv, rv) < 0
		case "<=":
			return compareSimVals(lv, rv) <= 0
		case ">":
			return compareSimVals(lv, rv) > 0
		case ">=":
			return compareSimVals(lv, rv) >= 0
		case "LIKE":
			pat := strings.ReplaceAll(rv.display(), "%", "")
			return strings.Contains(lv.display(), pat)
		}
	}
	return false
}

// PreviewSQLAtNode simulates a sql_query node for LSP hover using schemas and
// nearby literal bindings from the AST.
func PreviewSQLAtNode(root, sqlNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte, _ *TypeEnv) string {
	if sqlNode == nil || lang == nil {
		return ""
	}
	schemas := CollectSQLSchemas(root, lang, src)
	bindings := collectLocalSQLBindings(root, sqlNode, lang, src)
	sim := SimulateSQLQueryWithBindings(string(src[sqlNode.StartByte():sqlNode.EndByte()]), schemas, bindings)
	return sim.FormatHoverMarkdown()
}

// FormatSchemaHover renders Markdown column/key documentation for a schema! block or table.
func FormatSchemaHover(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if node == nil || lang == nil {
		return ""
	}
	schemas := CollectSQLSchemas(node, lang, src)
	if len(schemas) == 0 {
		return ""
	}
	names := make([]string, 0, len(schemas))
	for k := range schemas {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("### Embedded SQL Schema\n\n")
	for _, name := range names {
		tbl := schemas[name]
		fmt.Fprintf(&b, "**Table `%s`**\n\n| Column | Type | Constraint |\n| --- | --- | --- |\n", tbl.Name)
		for _, c := range tbl.Columns {
			var cons []string
			if c.PK {
				cons = append(cons, "PRIMARY KEY")
			}
			if c.FK != "" {
				cons = append(cons, "FK → `"+c.FK+"`")
			}
			cStr := "-"
			if len(cons) > 0 {
				cStr = strings.Join(cons, ", ")
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %s |\n", c.Name, c.GoType, cStr)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (t *fwTranspiler) collectSQLSchemasOnce() map[string]*SQLTableSchema {
	if t.sqlSchemas != nil {
		return t.sqlSchemas
	}
	// Walk from root parent
	root := t.srcRoot
	t.sqlSchemas = CollectSQLSchemas(root, t.lang, t.src)
	return t.sqlSchemas
}

func (t *fwTranspiler) emitSchemaBlock(n *gotreesitter.Node) string {
	var names []string
	for i := 0; i < int(n.NamedChildCount()); i++ {
		ch := n.NamedChild(i)
		if ch == nil || t.nodeType(ch) != "schema_table" {
			continue
		}
		kind := t.childByField(ch, "kind")
		name := t.childByField(ch, "name")
		if kind == nil || t.text(kind) != "table" {
			pos := ch.StartPoint()
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: expected 'table' inside schema!, got %q", pos.Row+1, pos.Column+1, t.text(kind)))
			return ""
		}
		if name != nil {
			names = append(names, t.text(name))
		}
	}
	return "// schema! tables: " + strings.Join(names, ", ")
}

func (t *fwTranspiler) emitSQLQuery(n *gotreesitter.Node) string {
	raw := t.text(n)
	paramSQL, args, err := extractSQLTemplateParams(raw)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}
	stmt, err := parseSQLStatement(paramSQL)
	if err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: invalid SQL: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}
	schemas := t.collectSQLSchemasOnce()
	if err := validateSQLAgainstSchemas(stmt, schemas); err != nil {
		pos := n.StartPoint()
		t.transpileErrors = append(t.transpileErrors, fmt.Errorf("line %d:%d: SQL schema error: %v", pos.Row+1, pos.Column+1, err))
		return raw
	}

	t.needsSQLHelper = true
	t.needsSQL = true
	t.needsContext = true
	t.needsStrings = true
	t.needsFmt = true

	var callArgs []string
	callArgs = append(callArgs, strconv.Quote(paramSQL))
	for _, a := range args {
		if transpiled, err := t.transpileInlineFWExpr(a); err == nil {
			callArgs = append(callArgs, transpiled)
		} else {
			callArgs = append(callArgs, a)
		}
	}
	return fmt.Sprintf("_fwNewSQLQuery(%s)", strings.Join(callArgs, ", "))
}
