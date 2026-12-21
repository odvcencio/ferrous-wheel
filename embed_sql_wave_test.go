package ferrouswheel

import (
	"strings"
	"testing"
)

func TestSQLSchemaDBTagOmitemptyAndUnknownTableError(t *testing.T) {
	src := `package main

type User struct {
	ID    int    ` + "`db:\"id,omitempty\"`" + `
	Email string ` + "`db:\"email\"`" + `
}

fn demo() {
	let _ = sql` + "`SELECT id, email FROM User`" + `
}
`
	goCode, err := Transpile([]byte(src))
	if err != nil {
		t.Fatalf("expected db:\"id,omitempty\" tag to match column id, got err: %v", err)
	}
	if !strings.Contains(goCode, "SELECT id, email FROM User") {
		t.Fatalf("unexpected generated Go:\n%s", goCode)
	}

	bad := `package main

schema! {
	table users {
		id: int, pk
	}
}

fn demo() {
	let _ = sql` + "`SELECT id FROM nonexistent_table`" + `
}
`
	if _, err := Transpile([]byte(bad)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "nonexistent_table") {
		t.Fatalf("expected unknown table error mentioning nonexistent_table, got: %v", err)
	}
}

func TestSQLCommentsQualifiersOrderHavingAndQuestionSQL(t *testing.T) {
	// 1. Comments in extractSQLTemplateParams and tokenizeSQL (including {hole} inside comments).
	sqlSrc := `package main

schema! {
	table users {
		id: int, pk
		age: int
		name: string
	}
}

fn demo() {
	let name = "alice"
	let _ = sql` + "`SELECT /* {ignored} */ id FROM users -- {also_ignored}\nWHERE name = {name}`" + `
}
`
	if _, err := Transpile([]byte(sqlSrc)); err != nil {
		t.Fatalf("expected comments with braces to be ignored, got err: %v", err)
	}

	// 2. Unknown table qualifier must error.
	badQual := `package main

schema! {
	table users {
		id: int, pk
	}
}

fn demo() {
	let _ = sql` + "`SELECT bogus.id FROM users`" + `
}
`
	if _, err := Transpile([]byte(badQual)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "qualifier") {
		t.Fatalf("expected unknown table qualifier error, got: %v", err)
	}

	// 3. Unknown ORDER BY column must error; SELECT alias must pass.
	badOrder := `package main

schema! {
	table users {
		id: int, pk
	}
}

fn demo() {
	let _ = sql` + "`SELECT id FROM users ORDER BY missing_col`" + `
}
`
	if _, err := Transpile([]byte(badOrder)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "missing_col") {
		t.Fatalf("expected unknown ORDER BY column error, got: %v", err)
	}

	okOrderAlias := `package main

schema! {
	table users {
		id: int, pk
	}
}

fn demo() {
	let _ = sql` + "`SELECT COUNT(*) AS cnt FROM users ORDER BY cnt DESC`" + `
}
`
	if _, err := Transpile([]byte(okOrderAlias)); err != nil {
		t.Fatalf("expected ORDER BY alias to pass, got: %v", err)
	}

	// 4. Unknown HAVING column must error.
	badHaving := `package main

schema! {
	table users {
		id: int, pk
		age: int
	}
}

fn demo() {
	let _ = sql` + "`SELECT age FROM users GROUP BY age HAVING nope > 1`" + `
}
`
	if _, err := Transpile([]byte(badHaving)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "nope") {
		t.Fatalf("expected unknown HAVING column error, got: %v", err)
	}

	// 5. QuestionSQL must not rewrite $N inside strings/comments or corrupt $10.
	runFW := `package main

import "fmt"

fn main() {
	let q = _fwNewSQLQuery("SELECT '$1', 'it''s $1' /* $1 */ -- $1\n, $1, $10", "x")
	fmt.Println(q.QuestionSQL())
}
`
	// Invoke via real sql`...` template so helper is injected.
	runSQL := `package main

import "fmt"

fn main() {
	let a = "x"
	let q = sql` + "`SELECT id FROM users WHERE note = '$1' AND label = {a}`" + `
	let q2 = _fwSQLQuery{SQL: "SELECT '$1', 'it''s $1' /* $1 */ -- $1\n, $1, $10", Args: []any{a}}
	fmt.Println(q2.QuestionSQL())
	_ = q
}
`
	_ = runFW
	out, errStr := compileAndRunFW(t, runSQL)
	want := "SELECT '$1', 'it''s $1' /* $1 */ -- $1\n, ?, $10"
	if strings.TrimSpace(out) != want {
		t.Fatalf("QuestionSQL = %q (stderr=%q), want %q", out, errStr, want)
	}
}
