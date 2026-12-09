package ferrouswheel

import (
	"errors"
	"strings"
	"testing"
)

// brokenByKeywordName uses a keyword as a variable name. The parser reports
// the token after the name, so the diagnostic must name the keyword itself.
const brokenByKeywordName = "guard := 3\nfmt.Println(guard)\n"

func TestLintAndFormatReportTheTranspilersParseError(t *testing.T) {
	source := []byte(brokenByKeywordName)
	_, transpileErr := Transpile(source)
	if transpileErr == nil {
		t.Fatal("transpile accepted a keyword used as a variable name")
	}
	var parseErr *ParseError
	if !errors.As(transpileErr, &parseErr) {
		t.Fatalf("transpile error is %T, want *ParseError: %v", transpileErr, transpileErr)
	}

	diags, lintErr := Lint(source)
	if !errors.As(lintErr, &parseErr) {
		t.Fatalf("Lint returned diagnostics %v and error %v, want *ParseError", diags, lintErr)
	}
	if lintErr.Error() != transpileErr.Error() {
		t.Fatalf("Lint and Transpile disagree:\nlint:      %v\ntranspile: %v", lintErr, transpileErr)
	}

	formatted, formatErr := Format(source)
	if !errors.As(formatErr, &parseErr) {
		t.Fatalf("Format returned %q and error %v, want *ParseError", formatted, formatErr)
	}
	if formatErr.Error() != transpileErr.Error() {
		t.Fatalf("Format and Transpile disagree:\nformat:    %v\ntranspile: %v", formatErr, transpileErr)
	}
}

func TestParseErrorNamesKeywordUsedAsName(t *testing.T) {
	cases := []struct {
		name    string
		source  string
		keyword string
	}{
		{"short declaration", "guard := 3\nfmt.Println(guard)\n", "guard"},
		{"let binding read later", "let match = 3\nfmt.Println(match)\n", "match"},
		{"parameter", "func f(match string) string {\n\treturn match\n}\nfmt.Println(f(\"a\"))\n", "match"},
		{"try", "try := 3\nfmt.Println(try)\n", "try"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Transpile([]byte(tc.source))
			if err == nil {
				t.Fatal("transpile accepted a keyword used as a name")
			}
			want := `hint: "` + tc.keyword + `" is a Ferrous Wheel keyword.`
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("diagnostic lacks %q:\n%v", want, err)
			}
			if strings.Count(err.Error(), "hint:") != 1 {
				t.Fatalf("the hint for one keyword must appear once:\n%v", err)
			}
		})
	}
}

func TestParseErrorGivesNoKeywordHintForOtherFaults(t *testing.T) {
	for _, source := range []string{
		"total := (1 + \nfmt.Println(total)\n",
		"if x := 3; x > {\n}\n",
		"names := []string{\"a\"\nfmt.Println(names)\n",
	} {
		_, err := Transpile([]byte(source))
		if err == nil {
			t.Fatalf("transpile accepted broken source:\n%s", source)
		}
		if strings.Contains(err.Error(), "hint:") {
			t.Fatalf("unexpected keyword hint for:\n%s\n%v", source, err)
		}
	}
}

// Every way a script can change a `let mut` binding counts as a write, so the
// rule does not advise `let` for a variable that the script does change.
func TestLintUnusedMutCountsEveryKindOfWrite(t *testing.T) {
	source := []byte(`let mut count = 0
count++
let mut left = 3
left--
let mut names = []string{}
json.Unmarshal([]byte("[]"), &names)
let mut box = struct{ N int }{}
fmt.Sscan("4", &box.N)
let mut last = 0
for last = range names {
	fmt.Println(last)
}
let mut idle = 1
let mut shadowed = 0
for shadowed := range names {
	fmt.Println(shadowed)
}
fmt.Println(count, left, names, box, last, idle, shadowed)
`)
	diags, err := Lint(source)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	var flagged []string
	for _, d := range diags {
		if d.Rule == "unused-mut" {
			flagged = append(flagged, d.Message)
		}
	}
	// `for shadowed := range` declares a new variable: the outer binding is
	// still never written.
	if len(flagged) != 2 || !strings.Contains(flagged[0], "'idle'") || !strings.Contains(flagged[1], "'shadowed'") {
		t.Fatalf("unused-mut must flag only 'idle' and 'shadowed', got %q", flagged)
	}
}
