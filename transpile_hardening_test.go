package ferrouswheel

import (
	"strings"
	"testing"
)

func TestTranspileHardeningLoggingGuards(t *testing.T) {
	source := []byte(`package main
func f(name string) {
	with req: "1" {
		time f"{name}" {
			info "inside"
		}
		time "second" {
			info "again"
		}
	}
}
`)
	goCode, err := Transpile(source)
	if err != nil {
		t.Fatalf("transpile: %v", err)
	}
	if !strings.Contains(goCode, "_fwWithDone") {
		t.Errorf("expected guarded defer flag in with block, got:\n%s", goCode)
	}
	if !strings.Contains(goCode, "_fwTimeDone0") || !strings.Contains(goCode, "_fwTimeName0 := ") {
		t.Errorf("expected single-eval name and guarded defer flag in time block, got:\n%s", goCode)
	}
	if strings.Count(goCode, "_fwlogDepth.Add(-1)") != 4 {
		t.Errorf("expected 4 _fwlogDepth.Add(-1) sites (2 blocks * (defer + normal exit)), got %d\n%s", strings.Count(goCode, "_fwlogDepth.Add(-1)"), goCode)
	}
}

func TestTranspileHardeningGuardLetAndDiscard(t *testing.T) {
	source := []byte(`package main
func check(p *int) error {
	guard let _ = p else { return nil }
	return nil
}
`)
	goCode, err := Transpile(source)
	if err != nil {
		t.Fatalf("transpile: %v", err)
	}
	if strings.Contains(goCode, "_ :=") || strings.Contains(goCode, "_ == nil") {
		t.Errorf("guard let _ must use temp var, got:\n%s", goCode)
	}
	if !strings.Contains(goCode, "_fwGuardDiscard") {
		t.Errorf("expected _fwGuardDiscard temp var, got:\n%s", goCode)
	}
}

func TestTranspileHardeningConcurrencyFixes(t *testing.T) {
	// 1. Breaker preserves exact key without lossy replacement.
	brkSrc := []byte(`package main
func f() {
	breaker "api-v1" {
		_ = 1
	}
	breaker "api_v1" {
		_ = 2
	}
}
`)
	goCode, err := Transpile(brkSrc)
	if err != nil {
		t.Fatalf("transpile breaker: %v", err)
	}
	if !strings.Contains(goCode, `_fwBreakerDo("api-v1"`) || !strings.Contains(goCode, `_fwBreakerDo("api_v1"`) {
		t.Errorf("expected distinct breaker keys for api-v1 and api_v1, got:\n%s", goCode)
	}

	// 2. Throttle site ID includes sanitized filename.
	thrSrc := []byte(`package main
func f() {
	throttle 10 {
		_ = 1
	}
}
`)
	goCode, _, err = TranspileWithOptions(thrSrc, TranspileOptions{SourceFile: "pkg/foo-bar.fw"})
	if err != nil {
		t.Fatalf("transpile throttle: %v", err)
	}
	if !strings.Contains(goCode, "_fwThrottleWait(\"throttle_") || !strings.Contains(goCode, "foo_bar_fw") {
		t.Errorf("expected file-scoped throttleSiteID, got:\n%s", goCode)
	}

	// 3. Fan-out wraps in block and evaluates count once.
	fanSrc := []byte(`package main
func getCount() int { return 3 }
func f() {
	fan out workers, getCount() {
		_ = 1
	}
}
`)
	goCode, err = Transpile(fanSrc)
	if err != nil {
		t.Fatalf("transpile fan out: %v", err)
	}
	if !strings.Contains(goCode, "_fanCount := getCount()") || strings.Count(goCode, "getCount()") != 2 {
		t.Errorf("expected fan out count evaluated once into _fanCount (plus decl), got:\n%s", goCode)
	}

	// 4. Retry caps delay below math.MaxInt64/2.
	retSrc := []byte(`package main
func f() error {
	retry 3 delay 10ms backoff 2 {
		_ = 1
	}
	return nil
}
`)
	goCode, err = Transpile(retSrc)
	if err != nil {
		t.Fatalf("transpile retry: %v", err)
	}
	if !strings.Contains(goCode, "_retryMaxDelay") {
		t.Errorf("expected retry delay cap _retryMaxDelay, got:\n%s", goCode)
	}

	// 5. Select uses time.NewTimer + defer Stop before select (not inside closure or time.After).
	selSrc := []byte(`package main
func f(ch chan int) {
	select! {
		v from ch => fmt.Println(v),
		timeout 10ms => fmt.Println(0)
	}
}
`)
	goCode, err = Transpile(selSrc)
	if err != nil {
		t.Fatalf("transpile select: %v", err)
	}
	if strings.Contains(goCode, "time.After(") {
		t.Errorf("expected time.NewTimer instead of time.After, got:\n%s", goCode)
	}
	if !strings.Contains(goCode, "time.NewTimer(") || !strings.Contains(goCode, ".Stop()") {
		t.Errorf("expected time.NewTimer + Stop(), got:\n%s", goCode)
	}
	if strings.Contains(goCode, "case <-func()") {
		t.Errorf("timer must be created before select, not in a returning closure:\n%s", goCode)
	}
}

func TestTranspileHardeningMemoryBlocks(t *testing.T) {
	// Two arena blocks and two mmap blocks in the same function must each be wrapped in { ... }.
	source := []byte(`package main
func f() {
	arena a 64 {
		_ = _arenaAlloc_a(8)
	}
	arena b 64 {
		_ = _arenaAlloc_b(8)
	}
	mmap file "a.bin" as d1 []byte {
		_ = d1
	}
	mmap file "b.bin" as d2 []byte {
		_ = d2
	}
}
`)
	goCode, err := Transpile(source)
	if err != nil {
		t.Fatalf("transpile memory blocks: %v", err)
	}
	if strings.Count(goCode, "_fwArenaDone") < 2 {
		t.Errorf("expected guarded cleanup for both arena blocks, got:\n%s", goCode)
	}
	if strings.Count(goCode, "_fwMmapClosed") < 2 || strings.Count(goCode, "_fwMmapUnmapped") < 2 {
		t.Errorf("expected guarded cleanup for both mmap blocks, got:\n%s", goCode)
	}
}

func TestTranspileHardeningCacheAndParallel(t *testing.T) {
	// 1. Disambiguate method vs free function cacheID.
	source := []byte(`package main
type S struct { v int }
impl S {
	cached fn foo(x: int) -> int => x + self.v
}
cached fn foo(x: int) -> int => x * 2
`)
	goCode, err := Transpile(source)
	if err != nil {
		t.Fatalf("transpile cached collision: %v", err)
	}
	if !strings.Contains(goCode, "_fwCacheKey_m_S_foo") || !strings.Contains(goCode, "_fwCacheKey_f_foo") {
		t.Errorf("expected disambiguated m_ and f_ cache keys, got:\n%s", goCode)
	}
	if !strings.Contains(goCode, "defer _fwCacheMu_f_foo.RUnlock()") {
		t.Errorf("expected defer RUnlock in cache lookup closure, got:\n%s", goCode)
	}

	// 2. Reject non-comparable slice parameter on cached fn.
	badSlice := []byte(`package main
cached fn sum(xs: []int) -> int => len(xs)
`)
	if _, err := Transpile(badSlice); err == nil {
		t.Errorf("expected error for cached fn with non-comparable []int parameter")
	}

	// 3. Reject cached method on generic impl receiver.
	badGen := []byte(`package main
struct Box[T any] { v T }
impl Box[T] {
	cached fn get(x: int) -> int => x
}
`)
	if _, err := Transpile(badGen); err == nil {
		t.Errorf("expected error for cached method on generic impl receiver")
	}

	// 4. TTL sweep runs even when max: is omitted.
	ttlOnly := []byte(`package main
cached(ttl: 1m) fn fetch(x: int) -> int => x
`)
	goCode, err = Transpile(ttlOnly)
	if err != nil {
		t.Fatalf("transpile ttl-only cached fn: %v", err)
	}
	if !strings.Contains(goCode, "delete(_fwCacheMap_f_fetch, _k)") || !strings.Contains(goCode, "if _ttl <= 0 { _shouldCache = false }") {
		t.Errorf("expected TTL sweep and _ttl <= 0 guard, got:\n%s", goCode)
	}

	// 5. Parallel comprehension captures and re-panics worker panics.
	parSrc := []byte(`package main
func f(m map[string]int) []string {
	return parallel [k for k in m]
}
`)
	goCode, err = Transpile(parSrc)
	if err != nil {
		t.Fatalf("transpile parallel map keys: %v", err)
	}
	if !strings.Contains(goCode, "if _hasPanic { panic(_panicVal) }") {
		t.Errorf("expected panic capture & re-panic in parallel comprehension, got:\n%s", goCode)
	}
	if !strings.Contains(goCode, "func() []string {") {
		t.Errorf("expected single-var map parallel comprehension to infer []string from key type, got:\n%s", goCode)
	}
}

func TestTranspileHardeningFStringAndShellAndFlags(t *testing.T) {
	// 1. splitFStringFormatSpec handles postfix `?` + binary op + `:spec`.
	expr, spec := splitFStringFormatSpec("fetch()? + 1:.2f")
	if expr != "fetch()? + 1" || spec != ".2f" {
		t.Errorf("splitFStringFormatSpec(\"fetch()? + 1:.2f\") = (%q, %q), want (\"fetch()? + 1\", \".2f\")", expr, spec)
	}
	// Ternary must NOT be falsely split.
	expr, spec = splitFStringFormatSpec("ok ? x : d")
	if expr != "ok ? x : d" || spec != "" {
		t.Errorf("splitFStringFormatSpec(\"ok ? x : d\") = (%q, %q), want (\"ok ? x : d\", \"\")", expr, spec)
	}

	// 2. scanInterpolationEnd handles escaped \" outside quotes.
	s := `foo(\"}\")}`
	if got := scanInterpolationEnd(s, 0); got != len(s)-1 {
		t.Errorf("scanInterpolationEnd(%q, 0) = %d, want %d", s, got, len(s)-1)
	}

	// 3. validateTryUsage rejects `?` inside fstring in void function.
	badFStr := []byte(`package main
func fetch() (int, error) { return 1, nil }
func f() {
	_ = f"{fetch()?}"
}
`)
	if _, err := Transpile(badFStr); err == nil {
		t.Errorf("expected error for `?` inside fstring in void function")
	}

	// 4. tokenizeShellTemplate rejects `""{args...}`.
	tr := &fwTranspiler{}
	if _, err := tr.tokenizeShellTemplate(`echo ""{args...}`, true); err == nil {
		t.Errorf("expected error for spread mixed with empty quotes in shell template")
	}

	// 5. flags! rejects duplicate flag names across fields and invalid short names.
	dupFlags := []byte(`package main
flags! {
	port: int = 8080, short: "p", "port"
	peer: int = 9090, short: "p", "peer"
}
`)
	if _, err := Transpile(dupFlags); err == nil {
		t.Errorf("expected error for duplicate short flag name in flags!")
	}
	badShort := []byte(`package main
flags! {
	port: int = 8080, short: "---", "port"
}
`)
	if _, err := Transpile(badShort); err == nil {
		t.Errorf("expected error for empty-after-trim short flag name")
	}
}

func TestTranspileHardeningTypeNilSafety(t *testing.T) {
	if got := parseTypeString("map[string][]"); got != nil {
		t.Errorf("expected nil for malformed map type, got %v", got)
	}
	if got := parseTypeString("*"); got != nil {
		t.Errorf("expected nil for malformed pointer type, got %v", got)
	}
	if got := parseTypeString("[]"); got != nil {
		t.Errorf("expected nil for malformed slice type, got %v", got)
	}
	if got := (&PointerType{}).String(); got != "*<nil>" {
		t.Errorf("PointerType{}.String() = %q", got)
	}
	if got := (&SliceType{}).String(); got != "[]<nil>" {
		t.Errorf("SliceType{}.String() = %q", got)
	}
	if got := (&MapType{}).String(); got != "map[<nil>]<nil>" {
		t.Errorf("MapType{}.String() = %q", got)
	}
	if got := (&ChanType{}).String(); got != "chan <nil>" {
		t.Errorf("ChanType{}.String() = %q", got)
	}
	if got := (&GenericType{Name: "Box", TypeParams: []Type{nil}}).String(); got != "Box[<nil>]" {
		t.Errorf("GenericType.String() = %q", got)
	}
}
