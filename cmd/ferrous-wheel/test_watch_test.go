package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFWTestSubcommandRunsFWTests(t *testing.T) {
	dir := t.TempDir()

	writeFWFile(t, dir, "math.fw", `package calc

fn Add(a: int, b: int) -> int => a + b
`)
	writeFWFile(t, dir, "math_test.fw", `package calc

import "testing"

fn inc(a: int, by: int = 10) -> int => a + by

fn TestAdd(t: *testing.T) {
	if Add(2, 3) != 5 {
		t.Fatalf("expected 5, got %d", Add(2, 3))
	}
	if inc(5) != 15 {
		t.Fatalf("expected 15, got %d", inc(5))
	}
}
`)

	var stderr bytes.Buffer
	stdout, _, err := captureOutput(t, func() error {
		code := runCLI([]string{"ferrous-wheel", "test", dir, "-v"}, &stderr)
		if code != 0 {
			t.Fatalf("expected test exit 0, got %d; stderr:\n%s", code, stderr.String())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutput: %v", err)
	}
	if !strings.Contains(stdout, "--- PASS: TestAdd") {
		t.Fatalf("expected TestAdd PASS output, got:\n%s", stdout)
	}
}

func TestFWTestSubcommandFailingTestReturnsNonZero(t *testing.T) {
	dir := t.TempDir()
	writeFWFile(t, dir, "fail_test.fw", `package failpkg

import "testing"

fn TestAlwaysFails(t: *testing.T) {
	t.Fatal("boom")
}
`)

	var stderr bytes.Buffer
	stdout, _, err := captureOutput(t, func() error {
		code := runCLI([]string{"ferrous-wheel", "test", dir}, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit code for failing test")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutput: %v", err)
	}
	if !strings.Contains(stdout, "FAIL") {
		t.Fatalf("expected FAIL in output, got:\n%s", stdout)
	}
}

func TestSnapshotAndStampsChanged(t *testing.T) {
	dir := t.TempDir()
	p := writeFWFile(t, dir, "a.fw", "let x = 1\n")
	s1 := snapshotFWPath(dir)
	s2 := snapshotFWPath(dir)
	if stampsChanged(s1, s2) {
		t.Fatal("expected unchanged snapshot")
	}
	if err := os.WriteFile(p, []byte("let x = 12345\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s3 := snapshotFWPath(dir)
	if !stampsChanged(s1, s3) {
		t.Fatal("expected changed snapshot after edit")
	}
	// Adding a second .fw file also triggers change
	writeFWFile(t, dir, filepath.Base("b.fw"), "let y = 2\n")
	s4 := snapshotFWPath(dir)
	if !stampsChanged(s3, s4) {
		t.Fatal("expected changed snapshot after new file")
	}
}
