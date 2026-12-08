package ferrouswheel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStructDeclarationAndTags(t *testing.T) {
	fw := `struct Box[T any] {
	Value: T ` + "`json:\"value\"`" + `
}

struct Pair {
	Name:  string ` + "`json:\"name\"`" + `
	Count: int    ` + "`json:\"count\"`" + `
}

let b = Box[Pair]{Value: Pair{Name: "alpha", Count: 3}}
let data = json.Marshal(b)?
fmt.Println(string(data))
`
	stdout, _ := compileAndRunFW(t, fw)
	want := `{"value":{"name":"alpha","count":3}}`
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}
}

func TestLockedImplAutoSynthesizedAndExplicitMutexConcurrency(t *testing.T) {
	fw := `struct AutoCounter {
	n: int
}

locked impl AutoCounter {
	fn get(self) -> int => self.n
	fn inc(mut self, d: int) -> int {
		self.n += d
		return self.n
	}
}

type ExplicitCounter struct {
	mu sync.Mutex
	n  int
}

impl ExplicitCounter {
	locked fn inc(mut self) {
		self.n += 1
	}

	locked fn val(self) -> int => self.n
}

locked fn nextSeq(cur: int) -> int => cur + 1

let a = &AutoCounter{}
let e = &ExplicitCounter{}

var wg sync.WaitGroup
for _ in 0..20 {
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _ in 0..25 {
			a.inc(1)
			e.inc()
		}
	}()
}
wg.Wait()
fmt.Println(f"{a.get()}|{e.val()}|{nextSeq(41)}")
`
	goCode, err := Transpile([]byte(fw))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	stdout, _ := compileAndRunFW(t, fw)
	if !strings.Contains(goCode, "_fwMu sync.RWMutex") {
		t.Fatalf("expected synthesized _fwMu in Go output:\n%s", goCode)
	}
	if !strings.Contains(goCode, "self._fwMu.RLock()") || !strings.Contains(goCode, "self._fwMu.Lock()") {
		t.Fatalf("expected RLock and Lock on synthesized mutex:\n%s", goCode)
	}
	if !strings.Contains(goCode, "self.mu.Lock()") {
		t.Fatalf("expected explicit self.mu.Lock():\n%s", goCode)
	}
	if !strings.Contains(goCode, "_fwMu_nextSeq.Lock()") {
		t.Fatalf("expected standalone _fwMu_nextSeq.Lock():\n%s", goCode)
	}
	if strings.TrimSpace(stdout) != "500|500|42" {
		t.Fatalf("got %q, want 500|500|42", strings.TrimSpace(stdout))
	}
}

func TestLockedSelfDeadlockRejectedAtCompileTime(t *testing.T) {
	_, err := Transpile([]byte(`package main
struct S { x: int }
locked impl S {
	fn helper(self) -> int => self.x
	fn caller(mut self) -> int => self.helper()
}
`))
	if err == nil || !strings.Contains(err.Error(), "would deadlock") {
		t.Fatalf("expected compile-time deadlock error for locked self call, got: %v", err)
	}

	_, err = Transpile([]byte(`package main
locked fn recurse(n: int) -> int {
	if n <= 0 { return 0 }
	return recurse(n - 1)
}
`))
	if err == nil || !strings.Contains(err.Error(), "would deadlock") {
		t.Fatalf("expected compile-time deadlock error for locked recursion, got: %v", err)
	}
}

func TestImportedMethodOrAndContextualHTTPMuxLambdas(t *testing.T) {
	fw := `let mux = http.NewServeMux()
mux.HandleFunc("POST /echo", fn(w, r) {
	var body struct { Msg string ` + "`json:\"msg\"`" + ` }
	json.NewDecoder(r.Body).Decode(&body) or err => {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, f"bad:{err != nil}")
		return
	}
	fmt.Fprint(w, body.Msg)
})

let handler = http.HandlerFunc(fn(w, r) {
	mux.ServeHTTP(w, r)
})

let _ = handler
let _ = mux
fmt.Println("contextual-ok")
`
	goCode, err := Transpile([]byte(fw))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	stdout, _ := compileAndRunFW(t, fw)
	if !strings.Contains(goCode, "func(w http.ResponseWriter, r *http.Request)") {
		t.Fatalf("expected contextual http handler signature in generated Go:\n%s", goCode)
	}
	if strings.TrimSpace(stdout) != "contextual-ok" {
		t.Fatalf("got %q, want contextual-ok", strings.TrimSpace(stdout))
	}
}

func TestWebserverExampleBuildsOfflineOutsideModule(t *testing.T) {
	src, err := os.ReadFile("examples/webserver.fw")
	if err != nil {
		t.Fatalf("read examples/webserver.fw: %v", err)
	}

	cliDir := t.TempDir()
	fwBin := filepath.Join(cliDir, "ferrous-wheel")
	buildCLI := exec.Command("go", "build", "-buildvcs=false", "-o", fwBin, "./cmd/ferrous-wheel")
	buildCLI.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildCLI.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}

	// Copy script outside the repo tree (zero parent go.mod) and compile offline.
	outsideDir, err := os.MkdirTemp("", "fw-offline-web-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outsideDir) })

	scriptPath := filepath.Join(outsideDir, "server.fw")
	if err := os.WriteFile(scriptPath, src, 0o600); err != nil {
		t.Fatal(err)
	}
	outBin := filepath.Join(outsideDir, "server")

	cmd := exec.Command(fwBin, "build", "-o", outBin, scriptPath)
	cmd.Dir = outsideDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("offline build failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(outBin); err != nil {
		t.Fatalf("expected compiled binary at %s: %v", outBin, err)
	}
}

func TestWebLambdaTailMatchReturnsHTTPError(t *testing.T) {
	fw := `let app = web.New(web.WithoutLogging())

fn lookup(id: int) -> Option[string] {
	if id == 1 { return Some("found") }
	return None[string]()
}

app.Get("/items/{id}", fn(c) {
	let id = c.ParamInt("id")?
	match lookup(id) {
		Some(v) => c.JSON(map{"id": id, "val": v})
		None    => c.NotFound(f"item {id} not found")
	}
})

let r1 = httptest.NewRequest(http.MethodGet, "/items/1", nil)
let w1 = httptest.NewRecorder()
app.ServeHTTP(w1, r1)

let r2 = httptest.NewRequest(http.MethodGet, "/items/999", nil)
let w2 = httptest.NewRecorder()
app.ServeHTTP(w2, r2)

fmt.Println(f"{w1.Code}|{strings.TrimSpace(w1.Body.String())}|{w2.Code}|{strings.TrimSpace(w2.Body.String())}")
`
	src := `import (
	"net/http"
	"net/http/httptest"
)

` + fw
	goCode, err := Transpile([]byte(src))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	if !strings.Contains(goCode, "return func() error {") {
		t.Fatalf("expected tail match return in lambda:\n%s", goCode)
	}

	repoDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goMod := "module fwtest\n\ngo 1.25.0\n\nrequire m31labs.dev/ferrous-wheel v0.0.0\nreplace m31labs.dev/ferrous-wheel => " + repoDir + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(goCode), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "prog")
	buildCmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	buildCmd.Dir = dir
	buildCmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s\nGenerated Go:\n%s", err, out, goCode)
	}
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("run failed: %v\n%s", err, out)
	}
	want := `200|{"id":1,"val":"found"}|404|{"error":"item 999 not found"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(string(out)), want)
	}
}

func TestGuardLetErgonomics(t *testing.T) {
	fw := `enum Color { Red, Blue(int) }

struct Boxed { val: int }

fn findOpt(ok: bool) -> Option[string] {
	if ok { return Some("hit") }
	None()
}

fn checkRes(n: int) -> Result[int] {
	if n > 0 { return Ok(n * 3) }
	Err(errors.New("neg"))
}

fn findPtr(ok: bool) -> *Boxed {
	if ok { return &Boxed{val: 10} }
	nil
}

fn useOpt(ok: bool) -> string {
	guard let Some(v) = findOpt(ok) else return "opt-miss"
	f"opt:{v}"
}

fn useRes(n: int) -> string {
	guard let Ok(v) = checkRes(n) else {
		return "res-err"
	}
	f"res:{v}"
}

fn useErr(n: int) -> string {
	guard let Err(e) = checkRes(n) else return "not-err"
	f"err:{e.Error()}"
}

fn useEnum(c: Color) -> string {
	guard let Blue(n) = c else return "not-blue"
	f"blue:{n}"
}

fn usePtr(ok: bool) -> int {
	guard let mut p = findPtr(ok) else return -1
	p.val += 5
	p.val
}

fn useMap(m: map[string]int, k: string) -> int {
	guard let v = m[k] else return -9
	v * 2
}

let scores = map{"alpha": 7}
fmt.Println(f"{useOpt(true)}|{useOpt(false)}|{useRes(4)}|{useRes(-1)}|{useErr(-1)}|{useEnum(Blue(9))}|{useEnum(Red())}|{usePtr(true)}|{usePtr(false)}|{useMap(scores, "alpha")}|{useMap(scores, "beta")}")
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "opt:hit|opt-miss|res:12|res-err|err:neg|blue:9|not-blue|15|-1|14|-9"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}

	_, err := Transpile([]byte(`package main
fn bad() {
	guard let Some(v) = Some(1) else return
	v = 2
	_ = v
}
`))
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("expected immutability error on non-mut guard let binding, got: %v", err)
	}

	fwWhere := `import "strings"

struct Item { val: int }

fn optNum(ok: bool, v: int) -> Option[int] {
	if ok { return Some(v) }
	None()
}

fn ptrItem(ok: bool, v: int) -> *Item {
	if ok { return &Item{val: v} }
	nil
}

fn clean(s: string) -> string {
	guard let trimmed = strings.TrimSpace(s) where trimmed != "" else return "empty"
	trimmed
}

fn posOpt(ok: bool, v: int) -> int {
	guard let Some(n) = optNum(ok, v) where n > 0 else return -1
	n
}

fn posPtr(ok: bool, v: int) -> int {
	guard let p = ptrItem(ok, v) where p.val > 0 else return -2
	p.val
}

fmt.Println(f"{clean("  hi  ")}|{clean("   ")}|{posOpt(true, 9)}|{posOpt(true, -3)}|{posOpt(false, 9)}|{posPtr(true, 7)}|{posPtr(true, 0)}|{posPtr(false, 7)}")
`
	stdoutWhere, _ := compileAndRunFW(t, fwWhere)
	if strings.TrimSpace(stdoutWhere) != "hi|empty|9|-1|-1|7|-2|-2" {
		t.Fatalf("guard let where got %q", strings.TrimSpace(stdoutWhere))
	}
}

func TestFnImplicitReturnAndContextualNoneErrAndWebBatteries(t *testing.T) {
	fw := `fn getTask(id: int) -> Option[string] {
	if id == 1 { return Some("task-1") }
	None()
}

fn divide(a: int, b: int) -> Result[int] {
	if b == 0 {
		Err(errors.New("zero"))
	} else {
		Ok(a / b)
	}
}

let app = web.New(web.WithoutLogging(), web.WithCORS())

let api = app.Group("/api", web.BearerAuth(fn(tok) => tok == "secret"))
api.Get("/tasks/{id}", fn(c) {
	let id = c.ParamInt("id")?
	let name = getTask(id).OkOr(web.Err(http.StatusNotFound, "missing"))?
	c.JSON(map{"id": id, "name": name})
})

app.Get("/events", fn(c) {
	c.SSE(fn(send) {
		send("ping", "ok")?
		send("done", map{"n": 1})
	})
})

let r1 = httptest.NewRequest(http.MethodGet, "/api/tasks/1", nil)
r1.Header.Set("Authorization", "Bearer secret")
let w1 = httptest.NewRecorder()
app.ServeHTTP(w1, r1)

let r2 = httptest.NewRequest(http.MethodGet, "/api/tasks/9", nil)
r2.Header.Set("Authorization", "Bearer secret")
let w2 = httptest.NewRecorder()
app.ServeHTTP(w2, r2)

let r3 = httptest.NewRequest(http.MethodGet, "/api/tasks/1", nil)
let w3 = httptest.NewRecorder()
app.ServeHTTP(w3, r3)

let r4 = httptest.NewRequest(http.MethodGet, "/events", nil)
let w4 = httptest.NewRecorder()
app.ServeHTTP(w4, r4)

let fallbackVal = getTask(99).UnwrapOrElse(fn() => "lazy-default")
let errFallback = divide(10, 0).UnwrapOrElse(fn(e) => -len(e.Error()))
let divOk = divide(12, 3).UnwrapOr(0)

fmt.Println(f"{w1.Code}:{strings.TrimSpace(w1.Body.String())}|{w2.Code}|{w3.Code}|{w4.Code}:{strings.TrimSpace(w4.Body.String())}|{fallbackVal}|{errFallback}|{divOk}")
`
	src := `import (
	"net/http"
	"net/http/httptest"
)

` + fw
	goCode, err := Transpile([]byte(src))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	if !strings.Contains(goCode, "None[string]()") || !strings.Contains(goCode, "Err[int](") {
		t.Fatalf("expected inferred None[string]() and Err[int](...):\n%s", goCode)
	}
	repoDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goMod := "module fwtest\n\ngo 1.25.0\n\nrequire m31labs.dev/ferrous-wheel v0.0.0\nreplace m31labs.dev/ferrous-wheel => " + repoDir + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(goCode), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "prog")
	buildCmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	buildCmd.Dir = dir
	buildCmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s\nGenerated Go:\n%s", err, out, goCode)
	}
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("run failed: %v\n%s", err, out)
	}
	want := `200:{"id":1,"name":"task-1"}|404|401|200:event: ping` + "\n" + `data: ok` + "\n\n" + `event: done` + "\n" + `data: {"n":1}|lazy-default|-4|4`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(string(out)), want)
	}
}
