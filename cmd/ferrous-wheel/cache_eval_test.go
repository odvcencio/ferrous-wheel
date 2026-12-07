package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalFlagAndSubcommand(t *testing.T) {
	t.Setenv("FW_CACHE_DIR", t.TempDir())

	stdout, stderr, err := captureOutput(t, func() error {
		code := runCLI([]string{"ferrous-wheel", "-e", `fmt.Println(f"hi {os.Args[1]}")`, "world"}, os.Stderr)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutput: %v", err)
	}
	if strings.TrimSpace(stdout) != "hi world" {
		t.Fatalf("expected 'hi world', got stdout=%q stderr=%q", stdout, stderr)
	}

	stdout2, stderr2, err := captureOutput(t, func() error {
		code := runCLI([]string{"ferrous-wheel", "eval", `fmt.Println(2 + 40)`}, os.Stderr)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutput: %v", err)
	}
	if strings.TrimSpace(stdout2) != "42" {
		t.Fatalf("expected '42', got stdout=%q stderr=%q", stdout2, stderr2)
	}
}

func TestRunFromStdin(t *testing.T) {
	t.Setenv("FW_CACHE_DIR", t.TempDir())

	oldStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if _, err := w.WriteString(`fmt.Println("from stdin:", os.Args[1])` + "\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	w.Close()
	os.Stdin = r
	defer func() { os.Stdin = oldStdin }()

	stdout, stderr, err := captureOutput(t, func() error {
		code := runCLI([]string{"ferrous-wheel", "run", "-", "--", "ok"}, os.Stderr)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutput: %v", err)
	}
	if strings.TrimSpace(stdout) != "from stdin: ok" {
		t.Fatalf("expected 'from stdin: ok', got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestBinaryCacheHitAndClean(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("FW_CACHE_DIR", cacheDir)

	fw := writeFWFile(t, t.TempDir(), "cached.fw", `fmt.Println("cached-v1")`+"\n")

	// First run builds and populates cache.
	stdout1, stderr1, err := captureOutput(t, func() error { return run(fw) })
	if err != nil {
		t.Fatalf("first run: %v\nstderr:\n%s", err, stderr1)
	}
	if strings.TrimSpace(stdout1) != "cached-v1" {
		t.Fatalf("expected cached-v1, got %q", stdout1)
	}

	binDir := filepath.Join(cacheDir, "bin")
	entries, err := os.ReadDir(binDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 cached binary in %s, got entries=%v err=%v", binDir, entries, err)
	}
	cachedPath := filepath.Join(binDir, entries[0].Name())
	info1, err := os.Stat(cachedPath)
	if err != nil {
		t.Fatalf("stat cached binary: %v", err)
	}

	// Second run hits cache without rebuilding (same file modtime).
	stdout2, stderr2, err := captureOutput(t, func() error { return run(fw) })
	if err != nil {
		t.Fatalf("second run: %v\nstderr:\n%s", err, stderr2)
	}
	if strings.TrimSpace(stdout2) != "cached-v1" {
		t.Fatalf("expected cached-v1, got %q", stdout2)
	}
	info2, err := os.Stat(cachedPath)
	if err != nil {
		t.Fatalf("stat cached binary after hit: %v", err)
	}
	if !info1.ModTime().Equal(info2.ModTime()) {
		t.Fatalf("expected cache hit to keep binary untouched: %v != %v", info1.ModTime(), info2.ModTime())
	}

	// `cache dir` and `cache clean` subcommands work.
	var outBuf, errBuf bytes.Buffer
	if code := runCacheCLI([]string{"dir"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("cache dir exit %d: %s", code, errBuf.String())
	}
	if strings.TrimSpace(outBuf.String()) != binDir {
		t.Fatalf("expected cache dir %q, got %q", binDir, outBuf.String())
	}
	if code := runCacheCLI([]string{"clean"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("cache clean exit %d: %s", code, errBuf.String())
	}
	if _, err := os.Stat(binDir); !os.IsNotExist(err) {
		t.Fatalf("expected cache dir removed after clean, stat err=%v", err)
	}
}
