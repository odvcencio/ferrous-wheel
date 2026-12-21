package ferrouswheel

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func compileAndRunFW(t *testing.T, fwSrc string, args ...string) (stdout, stderr string) {
	t.Helper()
	goCode, err := Transpile([]byte(fwSrc))
	if err != nil {
		t.Fatalf("Transpile failed: %v\nSource:\n%s", err, fwSrc)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fwtest\n\ngo 1.25.0\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(goCode), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	bin := filepath.Join(dir, "prog")
	buildCmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	buildCmd.Dir = dir
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s\nGenerated Go:\n%s", err, out, goCode)
	}
	runCmd := exec.Command(bin, args...)
	var outBuf, errBuf strings.Builder
	runCmd.Stdout = &outBuf
	runCmd.Stderr = &errBuf
	if err := runCmd.Run(); err != nil {
		t.Fatalf("run failed: %v\nstdout:\n%s\nstderr:\n%s\nGenerated Go:\n%s", err, outBuf.String(), errBuf.String(), goCode)
	}
	return outBuf.String(), errBuf.String()
}

func TestShellCommandArgvSafetyAndMethods(t *testing.T) {
	fw := `#!/usr/bin/env ferrous-wheel
// Injection payload must arrive as a single literal argument, never shell-expanded.
let payload = "hello; echo INJECTED $(uname)"
let echoed = $` + "`" + `printf '%s' {payload}` + "`" + `?
fmt.Println("ECHO:" + echoed)

// Spread arguments
let extra = ["alpha", "beta"]
let joined = $` + "`" + `printf '%s|%s' {...extra}` + "`" + `.Text()?
fmt.Println("SPREAD:" + joined)

// Lines + StdinString + Env
let lines = $` + "`" + `cat` + "`" + `.StdinString("one\ntwo\nthree\n").Lines()?
fmt.Println(f"LINES:{len(lines)}:{lines[1]}")

// Ok() and fallback ` + "`or`" + `
let okTrue = $` + "`" + `true` + "`" + `.Ok()
let okFalse = $` + "`" + `false` + "`" + `.Ok()
let fallback = $` + "`" + `false` + "`" + ` or "recovered"
fmt.Println(f"OK:{okTrue}:{okFalse}:{fallback}")

// Standalone statement shorthand
$` + "`" + `true` + "`" + `?

// JSON Decode
type item struct {
	Name  string ` + "`json:\"name\"`" + `
	Count int    ` + "`json:\"count\"`" + `
}
var decoded item
$` + "`" + `printf '%s' '{"name":"wheel","count":7}'` + "`" + `.Decode(&decoded)?
fmt.Println(f"JSON:{decoded.Name}:{decoded.Count}")

// Double-quoted $"..." form, raw double-quoted interpolation, and single-quoted literal
let msg = "world"
let dq = $"printf '%s' {msg}"
let dqOut = dq.Text()?
fmt.Println("DQ:" + dqOut)
let rawDQ = $` + "`" + `printf '%s' "hi {msg}"` + "`" + `.Text()?
fmt.Println("RAWDQ:" + rawDQ)
let sqOut = $` + "`" + `printf '%s' 'literal {nointerp}'` + "`" + `.Text()?
fmt.Println("SQ:" + sqOut)
`
	// Verify lint has zero unused-let or redundant-try warnings for $`...`?
	diags, err := Lint([]byte(fw))
	if err != nil {
		t.Fatalf("Lint failed: %v", err)
	}
	for _, d := range diags {
		if d.Rule == "unused-let" || d.Rule == "redundant-try" {
			t.Fatalf("unexpected lint warning: %+v", d)
		}
	}

	stdout, _ := compileAndRunFW(t, fw)
	for _, want := range []string{
		"ECHO:hello; echo INJECTED $(uname)",
		"SPREAD:alpha|beta",
		"LINES:3:two",
		"OK:true:false:recovered",
		"JSON:wheel:7",
		"DQ:world",
		"RAWDQ:hi world",
		"SQ:literal {nointerp}",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("expected stdout to contain %q, got:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\nINJECTED") {
		t.Fatalf("shell injection occurred! stdout:\n%s", stdout)
	}
}

func TestShellCommandCwdAndEnv(t *testing.T) {
	tmp := t.TempDir()
	fw := `let out = $` + "`" + `pwd` + "`" + `.Cwd(os.Args[1]).Text()?
let envOut = $` + "`" + `env` + "`" + `.Env("FW_TEST_VAR", "magic42").Lines()?
let found = [l for l in envOut if l == "FW_TEST_VAR=magic42"]
fmt.Println(f"PWD:{out}")
fmt.Println(f"ENV:{len(found)}")
`
	stdout, _ := compileAndRunFW(t, fw, tmp)
	realTmp, _ := filepath.EvalSymlinks(tmp)
	if !strings.Contains(stdout, "PWD:"+realTmp) && !strings.Contains(stdout, "PWD:"+tmp) {
		t.Fatalf("expected PWD %q (or %q), got:\n%s", realTmp, tmp, stdout)
	}
	if !strings.Contains(stdout, "ENV:1") {
		t.Fatalf("expected ENV:1, got:\n%s", stdout)
	}
}

func TestShellCommandStreamTeeCombinedJSONAndDig(t *testing.T) {
	fw := `let payload = "{\"meta\":{\"name\":\"pod-7\"},\"items\":[{\"replicas\":3},{\"replicas\":5}]}"
let obj = $` + "`printf %s {payload}`" + `.JSON()?
let firstName = $` + "`printf %s {payload}`" + `.DigString("meta", "name")?
let secondRep = $` + "`printf %s {payload}`" + `.DigInt("items", 1, "replicas")?
let comb = $` + "`sh -c 'echo out_line; echo err_line >&2'`" + `.Combined()?
let teeRes = $` + "`printf tee_ok`" + `.Tee()?
$` + "`printf stream_ok\\\\n`" + `.Stream()?
fmt.Println("jsonName:", obj["meta"] != nil)
fmt.Println("dig:", firstName, secondRep)
fmt.Println("combHasBoth:", strings.Contains(comb, "out_line") && strings.Contains(comb, "err_line"))
fmt.Println("tee:", teeRes.Stdout)
`
	stdout, stderr := compileAndRunFW(t, fw)
	if !strings.Contains(stdout, "jsonName: true") {
		t.Fatalf("expected jsonName: true in stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stdout, "dig: pod-7 5") {
		t.Fatalf("expected dig: pod-7 5 in stdout=%q", stdout)
	}
	if !strings.Contains(stdout, "combHasBoth: true") {
		t.Fatalf("expected combHasBoth: true in stdout=%q", stdout)
	}
	if !strings.Contains(stdout, "tee: tee_ok") || !strings.Contains(stdout, "tee_ok") || !strings.Contains(stdout, "stream_ok") {
		t.Fatalf("expected tee/stream output in stdout=%q", stdout)
	}
}

func TestFlagsBlockDeclarativeAndLoggingHook(t *testing.T) {
	fw := `flags! {
	dry_run: bool = false, short: "n", "preview actions"
	port: int = 8080, short: "p", "listen port"
	host: string = "localhost", "bind host"
	tags: []string, short: "t", "repeatable tag"
	timeout: time.Duration = 5 * time.Second, "timeout"
	verbose: bool = false, short: "v", "verbose logging"
}

debug "debug-visible", port: port
fmt.Println(f"dry_run={dry_run} port={port} host={host} tags={strings.Join(tags, ",")} timeout={timeout} rest={strings.Join(flag.Args(), ",")}")
`
	stdout, stderr := compileAndRunFW(t, fw, "--dry-run", "-p", "9090", "-t", "a", "--tags", "b", "-v", "pos1")
	wantOut := "dry_run=true port=9090 host=localhost tags=a,b timeout=5s rest=pos1"
	if strings.TrimSpace(stdout) != wantOut {
		t.Fatalf("expected stdout %q, got %q", wantOut, strings.TrimSpace(stdout))
	}
	if !strings.Contains(stderr, "debug-visible") || !strings.Contains(stderr, "port=9090") {
		t.Fatalf("expected verbose flag to enable debug logging on stderr, got:\n%s", stderr)
	}
}

func TestFlagsBlockFormatterIdempotent(t *testing.T) {
	src := "flags! {\n\tdry_run :  bool  =  false ,  short : \"n\" ,  \"preview\"\n\tport:int=8080,\"listen\"\n}\n"
	formatted, err := Format([]byte(src))
	if err != nil {
		t.Fatalf("Format failed: %v", err)
	}
	want := "flags! {\n\tdry_run: bool = false, short: \"n\", \"preview\"\n\tport: int = 8080, \"listen\"\n}\n"
	if string(formatted) != want {
		t.Fatalf("unexpected formatted flags!:\ngot:\n%s\nwant:\n%s", formatted, want)
	}
	again, err := Format(formatted)
	if err != nil {
		t.Fatalf("second Format failed: %v", err)
	}
	if string(again) != string(formatted) {
		t.Fatalf("formatter not idempotent:\nfirst:\n%s\nsecond:\n%s", formatted, again)
	}
}

func TestLogConfigFormatJSONAndTimeModes(t *testing.T) {
	t.Run("json format", func(t *testing.T) {
		fw := `log.config!(level: .debug, format: .json, time: .none)
debug "hello json", count: 3
`
		_, stderr := compileAndRunFW(t, fw)
		line := strings.TrimSpace(stderr)
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("expected valid JSON log line, got %q: %v", line, err)
		}
		if rec["msg"] != "hello json" || rec["level"] != "DEBUG" {
			t.Fatalf("unexpected JSON record: %+v", rec)
		}
		if _, hasTime := rec["time"]; hasTime {
			t.Fatalf("expected time omitted with time: .none, got %+v", rec)
		}
	})

	t.Run("wall clock time", func(t *testing.T) {
		fw := `log.config!(level: .info, format: .pretty, time: .wall)
info "wall msg"
`
		_, stderr := compileAndRunFW(t, fw)
		if !regexp.MustCompile(`^\d{2}:\d{2}:\d{2}  INFO   wall msg`).MatchString(strings.TrimSpace(stderr)) {
			t.Fatalf("expected HH:MM:SS prefix, got %q", stderr)
		}
	})

	t.Run("no time prefix", func(t *testing.T) {
		fw := `log.config!(level: .info, time: .none)
info "clean msg"
`
		_, stderr := compileAndRunFW(t, fw)
		if !strings.HasPrefix(strings.TrimSpace(stderr), "INFO   clean msg") {
			t.Fatalf("expected no timestamp prefix, got %q", stderr)
		}
	})

	t.Run("invalid option rejected", func(t *testing.T) {
		if _, err := Transpile([]byte("log.config!(format: .xml)\ninfo \"x\"\n")); err == nil {
			t.Fatal("expected error for invalid log.config! format")
		}
	})
}

func TestMapComprehensionsTyped(t *testing.T) {
	fw := `let squares = map{n: n * n for n in 1..=4}
let words = ["go", "rust", "wheel"]
let lengths = map{w: len(w) for w in words if len(w) > 2}
let indexed = map{i: w for i, w in words}
let inverted = map{v: k for k, v in lengths}
fmt.Println(f"{squares[3]} {lengths["wheel"]} {indexed[1]} {inverted[4]}")
`
	goCode, err := Transpile([]byte(fw))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	for _, wantType := range []string{"map[int]int", "map[string]int", "map[int]string"} {
		if !strings.Contains(goCode, wantType) {
			t.Errorf("expected concrete type %q in generated Go:\n%s", wantType, goCode)
		}
	}
	if strings.Contains(goCode, "map[any]") {
		t.Errorf("unexpected untyped map[any] in generated Go:\n%s", goCode)
	}
	stdout, _ := compileAndRunFW(t, fw)
	if strings.TrimSpace(stdout) != "9 5 rust rust" {
		t.Fatalf("expected '9 5 rust rust', got %q", strings.TrimSpace(stdout))
	}
}

func TestDebugFStrings(t *testing.T) {
	fw := `let count = 42
let a = 3
let b = 4
let ratio = 0.75
fmt.Println(f"{count=} | {a + b = } | {ratio=:.2f} | eq={a == b} neq={a != b}")
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "count=42 | a + b = 7 | ratio=0.75 | eq=false neq=true"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("expected %q, got %q", want, strings.TrimSpace(stdout))
	}
}

func TestNotInMembershipOperator(t *testing.T) {
	fw := `let nums = [1, 2, 3]
let m = map{"a": 1, "b": 2}
let out = [x for x in 1..=5 if x !in nums]
fmt.Println(f"{4 !in nums} {2 !in nums} {"c" !in m} {"a" !in m} {"z" !in "abc"} {10 !in 1..=5} len={len(out)}")
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "true false true false true true len=2"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("expected %q, got %q", want, strings.TrimSpace(stdout))
	}
}

func TestIfLetVariantAndResultOptionMatchTry(t *testing.T) {
	fw := `enum Color {
	Red,
	Green,
	Blue(int),
}

fn parsePositive(n: int) -> Result[int] {
	if n <= 0 {
		return Err[int](errors.New("must be positive"))
	}
	return Ok(n * 10)
}

fn doublePositive(n: int) -> Result[int] {
	let v = parsePositive(n)?
	return Ok(v * 2)
}

fn lookup(key: string) -> Option[string] {
	if key == "fw" {
		return Some("ferrous-wheel")
	}
	return None[string]()
}

fn classifyExt(ext: string) -> string => match ext {
	".go" | ".fw" => "code"
	".md" | ".txt" => "docs"
	_ => "other"
}

// Result ? in Result-returning fn and script-level error-returning fn
let r1 = doublePositive(3)
let r2 = doublePositive(-1)
let direct = parsePositive(4)?

let m1 = match r1 {
	Ok(v) => f"ok:{v}"
	Err(e) => f"err:{e}"
}
let m2 = match r2 {
	Ok(v) => f"ok:{v}"
	Err(e) => f"err:{e}"
}

// Option match & if let Some(v)
let o1 = lookup("fw")
let o2 = lookup("none")
let om1 = match o1 {
	Some(v) => f"some:{v}"
	None => "none"
}
let om2 = match o2 {
	Some(v) => f"some:{v}"
	None => "none"
}

let mut gotSome = ""
if let Some(v) = o1 {
	gotSome = v
}
let mut gotErr = ""
if let Err(e) = r2 {
	gotErr = e.Error()
}

// Enum if let & multi-pattern match
let c = Blue(42)
let mut gotBlue = 0
if let Blue(n) = c {
	gotBlue = n
}
let colorKind = match c {
	Red | Green => "warm-or-mid"
	Blue(n) => f"blue:{n}"
}

fmt.Println(f"{direct}|{m1}|{m2}|{om1}|{om2}|{gotSome}|{gotErr}|{gotBlue}|{colorKind}|{classifyExt(".fw")}|{classifyExt(".md")}|{classifyExt(".png")}")
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "40|ok:60|err:must be positive|some:ferrous-wheel|none|ferrous-wheel|must be positive|42|blue:42|code|docs|other"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("expected %q, got %q", want, strings.TrimSpace(stdout))
	}
}

func TestVoidMatchIfChainNoFallthroughAndBuiltinTypes(t *testing.T) {
	fw := `fn lookup(id: int) -> Option[string] {
	if id == 1 {
		return Some("alpha")
	}
	return None[string]()
}

fn check(n: int) -> Result[int] {
	if n > 0 {
		return Ok(n * 2)
	}
	return Err[int](errors.New("bad"))
}

var out = make([]string, 0)

fn record(s: string) {
	out = append(out, s)
}

let _ = len(out)

match lookup(1) {
	Some(v) => {
		let tag = "some:" + v
		record(tag)
	}
	None => record("none")
}

match lookup(999) {
	Some(v) => record("some:" + v)
	None => { record("none") }
}

match check(5) {
	Ok(v) => { out = append(out, f"ok:{v}") }
	Err(e) => { out = append(out, f"err:{e.Error()}") }
}

match check(-1) {
	Ok(v) => { out = append(out, f"ok:{v}") }
	Err(e) => { out = append(out, f"err:{e.Error()}") }
}

let copied = match true {
	true => append([]string(nil), out...)
	false => make([]string, 0)
}

fmt.Println(strings.Join(copied, "|"))
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "some:alpha|none|ok:10|err:bad"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("expected %q, got %q", want, strings.TrimSpace(stdout))
	}
}

func TestShellCommandPostfixSpreadAndJSONOverload(t *testing.T) {
	fw := `package main

import (
	"fmt"
	"strings"
)

type runItem struct {
	ID int ` + "`json:\"id\"`" + `
}

fn runAll() -> error {
	extra := []string{"-n", "hello world"}
	gotPost := $` + "`echo {extra...}`" + `.Text()?
	gotPre := $` + "`echo {...extra}`" + `.Text()?
	if gotPost != gotPre || gotPost != "hello world" {
		return fmt.Errorf("spread mismatch: post=%q pre=%q", gotPost, gotPre)
	}
	var runs []runItem
	$` + "`printf '[{\"id\":42}]'`" + `.Cwd(".").JSON(&runs)?
	if len(runs) != 1 || runs[0].ID != 42 {
		return fmt.Errorf("unexpected runs: %+v", runs)
	}
	raw, err := $` + "`printf '{\"ok\":true}'`" + `.JSON()
	if err != nil || raw["ok"] != true {
		return fmt.Errorf("unexpected raw map: %v err=%v", raw, err)
	}
	$` + "`echo streamed`" + `.Stream()?
	fmt.Println(strings.Join([]string{gotPost, fmt.Sprintf("%d", runs[0].ID)}, "|"))
	return nil
}

fn main() {
	if err := runAll(); err != nil {
		panic(err)
	}
}
`
	stdout, _ := compileAndRunFW(t, fw)
	if !strings.Contains(stdout, "streamed") || !strings.Contains(stdout, "hello world|42") {
		t.Fatalf("unexpected stdout: %q", stdout)
	}

	// Reject postfix spread inside quotes just like prefix spread.
	_, err := Transpile([]byte(`_ = $` + "`echo \"{extra...}\"`" + `.Text()`))
	if err == nil || !strings.Contains(err.Error(), "cannot appear inside quotes") {
		t.Fatalf("expected quoted spread error, got %v", err)
	}
}

func TestFlagsCamelCaseKebabAliases(t *testing.T) {
	cases := map[string]string{
		"dryRun":        "dry-run",
		"skipLocalGate": "skip-local-gate",
		"httpURL":       "http-url",
		"URLPath":       "url-path",
		"dry_run":       "dry-run",
		"port":          "port",
	}
	for in, want := range cases {
		if got := camelToKebab(in); got != want {
			t.Errorf("camelToKebab(%q) = %q, want %q", in, got, want)
		}
	}

	fw := `flags! {
	dryRun: bool = false, short: "n", "preview actions"
	skipLocalGate: bool = false, "skip local test gate"
	httpURL: string = "", "target URL"
	extraTags: []string, "repeatable tags"
}

fmt.Println(f"dryRun={dryRun} skip={skipLocalGate} url={httpURL} tags={strings.Join(extraTags, ",")}")
`
	// Kebab-case CLI flags
	outKebab, _ := compileAndRunFW(t, fw, "--dry-run", "--skip-local-gate", "--http-url", "https://example.com", "--extra-tags", "a", "--extra-tags", "b")
	want := "dryRun=true skip=true url=https://example.com tags=a,b"
	if strings.TrimSpace(outKebab) != want {
		t.Fatalf("kebab flags: got %q, want %q", strings.TrimSpace(outKebab), want)
	}
	// Legacy camelCase aliases still work
	outCamel, _ := compileAndRunFW(t, fw, "--dryRun", "--skipLocalGate", "--httpURL", "https://example.com", "--extraTags", "a", "--extraTags", "b")
	if strings.TrimSpace(outCamel) != want {
		t.Fatalf("camel flags: got %q, want %q", strings.TrimSpace(outCamel), want)
	}
}

func TestContextualMatchIdentifier(t *testing.T) {
	fw := `package main

import (
	"fmt"
	"strings"
)

type box struct {
	match string
}

fn echoMatch(match: string) -> string => match
func echoGo(match string) string { return match }

fn classify(n: int) -> string {
	return match n {
		1 => "one"
		_ => "other"
	}
}

fn main() {
	match := "short"
	match = "assigned"
	let other = match
	var declared string = "var"
	b := box{match: "field"}
	items := []string{"item"}
	var loopVal string
	for match in items {
		loopVal = match
	}
	parts := []string{other, declared, echoMatch("fn"), echoGo("go"), b.match, loopVal, classify(1), classify(2)}
	fmt.Println(strings.Join(parts, "|"))
}
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "assigned|var|fn|go|field|item|one|other"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}
}

func TestScriptModeTopLevelGuardReturnError(t *testing.T) {
	fw := `guard len(os.Args) > 1 else { return fmt.Errorf("missing target arg") }
fmt.Println(f"target={os.Args[1]}")
`
	stdout, _ := compileAndRunFW(t, fw, "prod")
	if strings.TrimSpace(stdout) != "target=prod" {
		t.Fatalf("expected target=prod, got %q", strings.TrimSpace(stdout))
	}

	goCode, err := Transpile([]byte(fw))
	if err != nil {
		t.Fatalf("Transpile error: %v", err)
	}
	if !strings.Contains(goCode, "func _fwScript()") || !strings.Contains(goCode, "os.Exit(1)") {
		t.Fatalf("expected top-level guard return error to wrap in _fwScript(), got:\n%s", goCode)
	}

	// Nested fn returning error must not trigger _fwScript() at top level.
	nested := `fn helper(x: int) -> error {
	guard x > 0 else { return fmt.Errorf("bad") }
	return nil
}
fmt.Println(helper(1))
`
	nestedGo, err := Transpile([]byte(nested))
	if err != nil {
		t.Fatalf("nested Transpile error: %v", err)
	}
	if strings.Contains(nestedGo, "func _fwScript()") {
		t.Fatalf("nested fn return must not wrap script in _fwScript(), got:\n%s", nestedGo)
	}
}
