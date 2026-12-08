package ferrouswheel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDurationAndSizeLiterals(t *testing.T) {
	fw := `fn show() -> string {
	let d0 = 500ns
	let d1 = 2us
	let d2 = 3µs
	let d3 = 1_000ms
	let d4 = 1.5s
	let d5 = 2m
	let d6 = 1h
	let d7 = 2d
	let ms = (250ms).Milliseconds()

	let s0 = 512B
	let s1 = 64KB
	let s2 = 2KiB
	let s3 = 1.5MB
	let s4 = 1MiB
	let s5 = 1GB

	let h = 0x1d
	let b = 0B101
	var sum = 0
	for i in 0..3 { sum += i }

	retry 2 delay 5ms {
		_ = d0
	}
	breaker "dur-test" threshold 3 cooldown 20ms {
		_ = d1
	}

	var timedOut = false
	let markTimedOut = fn() -> bool {
		timedOut = true
		true
	}
	select! {
		timeout 5ms => markTimedOut()
	}

	var arenaSum = 0
	arena scratch 4KB {
		let p = _arenaAlloc_scratch(2KB)
		if p != nil { arenaSum = 1 }
	}

	f"{d1.Microseconds()}|{d2.Microseconds()}|{d3.Milliseconds()}|{d4.Milliseconds()}|{d5.Minutes()}|{d6.Hours()}|{d7.Hours()}|{ms}|{s0}|{s1}|{s2}|{s3}|{s4}|{s5}|{h}|{b}|{sum}|{timedOut}|{arenaSum}"
}

flags! {
	tout: time.Duration = 250ms, "timeout flag"
}

fmt.Println(f"{show()}|{tout.Milliseconds()}")
`
	stdout, goCode := compileAndRunFW(t, fw)
	if strings.Contains(goCode, "time.Duration(1000) * time.Second") {
		t.Fatalf("unexpected wrong duration scaling: %s", goCode)
	}
	want := "2|3|1000|1500|2|1|48|250|512|65536|2048|1572864|1048576|1073741824|29|5|3|true|1|250"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}
}

func TestMemoAndCachedFunctionsAndMethods(t *testing.T) {
	fw := `import (
	"sync"
	"sync/atomic"
	"time"
)

var fibCalls int64

memo fn fib(n: int) -> int {
	fibCalls += 1
	if n < 2 { return n }
	fib(n - 1) + fib(n - 2)
}

var ttlCalls int
cached(ttl: 40ms) fn getStamp(k: string) -> string {
	ttlCalls += 1
	f"{k}:{ttlCalls}"
}

var maxCalls int
cached(max: 2) fn byKey(k: int) -> int {
	maxCalls += 1
	k * 10
}

var sfCalls atomic.Int32
cached(singleflight) fn slowCompute(k: string) -> string {
	sfCalls.Add(1)
	time.Sleep(25ms)
	"val:" + k
}

var failCalls int
cached(max: 8) fn mayFail(flag: bool) -> (string, error) {
	failCalls += 1
	if !flag { return "", errors.New("boom") }
	f"ok:{failCalls}"
}

var resFailCalls int
cached fn mayRes(flag: bool) -> Result[int] {
	resFailCalls += 1
	if !flag { return Err(errors.New("nope")) }
	Ok(resFailCalls * 100)
}

struct Counter {
	base: int
	hits: int
}

cached locked impl Counter {
	fn calc(mut self, x: int) -> int {
		self.hits += 1
		self.base + x
	}
}

let f20 = fib(20)
let fc = fibCalls

let t1 = getStamp("a")
let t2 = getStamp("a")
time.Sleep(55ms)
let t3 = getStamp("a")

let m1 = byKey(1)
let m2 = byKey(2)
let m3 = byKey(3)
let _ = m1
let _ = m2
let _ = m3
let mcAfterFill = maxCalls
let _ = byKey(3)
let mcHitRecent = maxCalls

var wg sync.WaitGroup
var results = make([]string, 12)
for i in 0..12 {
	wg.Add(1)
	go func(idx int) {
		defer wg.Done()
		results[idx] = slowCompute("shared")
	}(i)
}
wg.Wait()
let sfCount = sfCalls.Load()
let sfAllSame = results[0] == "val:shared" && results[11] == "val:shared"

let (failStr, err1) = mayFail(false)
let (ok1, err2) = mayFail(true)
let (ok2, err3) = mayFail(true)
let _ = failStr
let mayFailErrs = f"{err1 != nil},{err2 == nil},{err3 == nil}"

let rf1 = mayRes(false)
let ro1 = mayRes(true)
let ro2 = mayRes(true)
let _ = rf1

let c1 = &Counter{base: 10}
let c2 = &Counter{base: 20}
let c1a = c1.calc(5)
let c1b = c1.calc(5)
let c2a = c2.calc(5)

fmt.Println(f"{f20}|{fc}|{t1}|{t2}|{t3}|{mcAfterFill}|{mcHitRecent}|{sfCount}|{sfAllSame}|{mayFailErrs}|{ok1}|{ok2}|{ro1.Unwrap()}|{ro2.Unwrap()}|{c1a},{c1b},{c1.hits}|{c2a},{c2.hits}")
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "6765|21|a:1|a:1|a:2|3|3|1|true|true,true,true|ok:2|ok:2|200|200|15,15,1|25,1"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}
}

func TestParallelComprehensionAndConcurrentExpression(t *testing.T) {
	fw := `import (
	"sync/atomic"
	"time"
)

var inflight atomic.Int32
var peak atomic.Int32

fn work(n: int) -> (int, error) {
	let cur = inflight.Add(1)
	for {
		let prev = peak.Load()
		if cur <= prev || peak.CompareAndSwap(prev, cur) {
			break
		}
	}
	time.Sleep(15ms)
	inflight.Add(-1)
	if n < 0 { return 0, errors.New("neg") }
	return n * n, nil
}

fn runOk() -> (string, error) {
	let inputs = [1, 2, 3, 4, 5, 6]
	let sq = parallel(3) [work(x)? for x in inputs if x != 99]?
	let doubled = parallel [i * 10 + x for i, x in [10, 20, 30]]
	let (s1, s2) = concurrent(fmt.Sprintf("a=%d", sq[0]), fmt.Sprintf("b=%d", sq[5]))
	let (w2, w3) = concurrent(work(2)?, work(3)?)?
	f"{len(sq)}:{sq[0]},{sq[5]}|peak={peak.Load() <= 3}|{doubled[1]}|{s1},{s2}|{w2},{w3}"
}

fn runErr() -> (string, error) {
	let inputs = [1, -5, 3]
	let res = parallel(2) [work(x)? for x in inputs]?
	f"{len(res)}"
}

fn runConcErr() -> (string, error) {
	let (a, b) = concurrent(work(2)?, work(-1)?)?
	f"{a},{b}"
}

let s = runOk()?
let (_, e1) = runErr()
let (_, e2) = runConcErr()
fmt.Println(f"{s}|{e1.Error()}|{e2.Error()}")
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "6:1,36|peak=true|30|a=1,b=36|4,9|neg|neg"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}

	// Verify concurrent_block still rejects try/declarations identically to existing contract.
	_, err := Transpile([]byte(`package main
func load() (string, error) { return "", nil }
func f() error {
	var x string
	concurrent {
		x = try load()
		_ = x
	}
	return nil
}
`))
	if err == nil || !strings.Contains(err.Error(), "try is not supported directly inside concurrent_block") {
		t.Fatalf("expected concurrent_block try error, got: %v", err)
	}
}

func TestShellPipelines(t *testing.T) {
	fw := `fn run() -> error {
	let payload = "canary\nalpha\nbravo\n"
	let top = ($` + "`printf {payload}`" + ` | $` + "`sort`" + ` | $` + "`head -2`" + `)?
	let lines = ($` + "`printf {payload}`" + ` | $` + "`sort -r`" + `).Lines()?
	let pipedOk = ($` + "`echo hi`" + ` | $` + "`cat`" + `).Ok()
	let stdinRes = ($` + "`sort`" + `.StdinString("b\na\n") | $` + "`head -1`" + `)?
	let failRes = ($` + "`false`" + ` | $` + "`cat`" + `) or "pipefailed"
	let bad = "safe; echo PWNED"
	let safeOut = ($` + "`printf %s {bad}`" + ` | $` + "`cat`" + `)?

	fmt.Println(f"{strings.ReplaceAll(top, "\n", ",")}|{strings.Join(lines, ",")}|{pipedOk}|{stdinRes}|{failRes}|{safeOut}")
	nil
}

run()?
`
	stdout, _ := compileAndRunFW(t, fw)
	want := "alpha,bravo|canary,bravo,alpha|true|a|pipefailed|safe; echo PWNED"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}
}

func TestHoistedRegexAndMatchCaptures(t *testing.T) {
	fw := `fn classify(line: string) -> string => match line {
	r` + "`^(?P<level>INFO|WARN)\\s+\\[(?P<id>\\d+)\\]\\s+(?P<msg>.+)$`" + ` if id != "0" => f"{level}#{id}={msg}"
	r` + "`^ERR`" + ` | r` + "`^FATAL`" + ` => "critical"
	_ => "other"
}

let a = classify("INFO [42] ready")
let b = classify("WARN [0] skipped")
let c = classify("FATAL disk full")
let d = classify("debug line")
let direct = r` + "`[0-9]+`" + `.FindString("port=8080")
let reUse = r` + "`[0-9]+`" + `.MatchString("123")
fmt.Println(f"{a}|{b}|{c}|{d}|{direct}|{reUse}")
`
	goCode, err := Transpile([]byte(fw))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	if strings.Count(goCode, `regexp.MustCompile("[0-9]+")`) != 1 {
		t.Fatalf("expected deduplicated hoisted regexp.MustCompile, got:\n%s", goCode)
	}
	stdout, _ := compileAndRunFW(t, fw)
	want := "INFO#42=ready|other|critical|other|8080|true"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(stdout), want)
	}

	_, err = Transpile([]byte("package main\nfunc main() {\n\t_ = r`[unclosed`\n}\n"))
	if err == nil || !strings.Contains(err.Error(), "invalid regex literal") {
		t.Fatalf("expected compile-time invalid regex literal error, got: %v", err)
	}
}

func TestPowertoolExampleBuildsAndRunsOffline(t *testing.T) {
	repoDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	srcBytes, err := os.ReadFile(filepath.Join(repoDir, "examples", "powertool.fw"))
	if err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	fwBin := filepath.Join(tmpDir, "fw")
	buildCLI := exec.Command("go", "build", "-buildvcs=false", "-o", fwBin, "./cmd/ferrous-wheel")
	buildCLI.Dir = repoDir
	buildCLI.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildCLI.CombinedOutput(); err != nil {
		t.Fatalf("build CLI failed: %v\n%s", err, out)
	}

	scriptPath := filepath.Join(tmpDir, "powertool.fw")
	if err := os.WriteFile(scriptPath, srcBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(tmpDir, "powertool-bin")
	buildScript := exec.Command(fwBin, "build", "-o", binPath, scriptPath)
	buildScript.Dir = tmpDir
	buildScript.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildScript.CombinedOutput(); err != nil {
		t.Fatalf("fw build failed: %v\n%s", err, out)
	}

	out, err := exec.Command(binPath).CombinedOutput()
	if err != nil {
		t.Fatalf("running built powertool binary failed: %v\n%s", err, out)
	}
	want := "fib=610|alpha\nmid|alpha#1==alpha#1|calls=1|INFO:10:boot,WARN:22:slow-io|buf=65536|win=150ms"
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(string(out)), want)
	}
}
