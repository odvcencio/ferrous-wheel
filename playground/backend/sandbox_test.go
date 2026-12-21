package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSandboxHelloWorld(t *testing.T) {
	t.Setenv("FW_PLAYGROUND_ALLOW_UNISOLATED", "1")
	code := `package main

import "fmt"

func main() {
	fmt.Println("hello from sandbox")
}
`
	result, err := runSandbox(code)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	if !strings.Contains(result.Stdout, "hello from sandbox") {
		t.Errorf("expected hello output, got stdout=%q stderr=%q", result.Stdout, result.Stderr)
	}
}

func TestSandboxTimeout(t *testing.T) {
	t.Setenv("FW_PLAYGROUND_ALLOW_UNISOLATED", "1")
	code := `package main

func main() {
	for {}
}
`
	result, err := runSandbox(code)
	if err != nil {
		t.Fatalf("sandbox error: %v", err)
	}
	if result.Error == "" {
		t.Error("expected timeout error")
	}
}

func TestSandboxCompileError(t *testing.T) {
	t.Setenv("FW_PLAYGROUND_ALLOW_UNISOLATED", "1")
	code := `package main

func main() {
	x :=
}
`
	result, err := runSandbox(code)
	if err != nil {
		t.Fatalf("sandbox should handle compile failures: %v", err)
	}
	if result.Stderr == "" && result.Error == "" {
		t.Error("expected compile error in stderr or error field")
	}
}

func TestBoundedBufferCapsOutput(t *testing.T) {
	b := newBoundedBuffer(maxSandboxOutputBytes)
	chunk := bytes.Repeat([]byte("a"), maxSandboxOutputBytes+100)
	if _, err := b.Write(chunk); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	out := b.String()
	if !strings.Contains(out, "truncated") {
		t.Fatalf("expected truncation notice, got len=%d", len(out))
	}
	if len(out) > maxSandboxOutputBytes+128 {
		t.Fatalf("bounded buffer exceeded cap: len=%d", len(out))
	}
}

func TestHandleRunRejectsOversizedBodyWith413(t *testing.T) {
	oversized := bytes.Repeat([]byte("x"), maxRunBodyBytes+10)
	req := httptest.NewRequest(http.MethodPost, "/api/run", bytes.NewReader(oversized))
	req.RemoteAddr = "198.51.100.10:1234"
	rec := httptest.NewRecorder()
	handleRun(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}

func TestNewServerHasTimeouts(t *testing.T) {
	srv := newServer(":0")
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 {
		t.Fatalf("expected non-zero server timeouts, got %+v", srv)
	}
}

func TestSandboxRefusesUnisolatedWithoutOptIn(t *testing.T) {
	if canUnshare() {
		t.Skip("unshare isolation is available in this environment")
	}
	t.Setenv("FW_PLAYGROUND_ALLOW_UNISOLATED", "")
	if _, err := runSandbox("package main\nfunc main(){}\n"); err == nil {
		t.Fatal("expected error when unshare unavailable and FW_PLAYGROUND_ALLOW_UNISOLATED is unset")
	}
}
