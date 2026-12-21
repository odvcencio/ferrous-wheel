package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const maxSandboxOutputBytes = 64 << 10

var (
	unshareOnce sync.Once
	unshareOK   bool
)

// canUnshare checks once whether "unshare --net true" actually works.
func canUnshare() bool {
	unshareOnce.Do(func() {
		if _, err := exec.LookPath("unshare"); err != nil {
			return
		}
		// Probe with a trivial command.
		err := exec.Command("unshare", "--net", "true").Run()
		unshareOK = err == nil
	})
	return unshareOK
}

type boundedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newBoundedBuffer(limit int) *boundedBuffer {
	return &boundedBuffer{limit: limit}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	origLen := len(p)
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > remaining {
		b.buf.Write(p[:remaining])
		b.truncated = true
		return origLen, nil
	}
	b.buf.Write(p)
	return origLen, nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + "\n... (output truncated at 64 KiB)"
	}
	return b.buf.String()
}

func buildSandboxEnv(tmpDir, cacheDir, runTmpDir string) []string {
	pathVal := os.Getenv("PATH")
	if pathVal == "" {
		pathVal = "/usr/local/go/bin:/usr/bin:/bin"
	}
	env := []string{
		"PATH=" + pathVal,
		"HOME=" + tmpDir,
		"TMPDIR=" + runTmpDir,
		"GOCACHE=" + cacheDir,
		"GOPATH=" + filepath.Join(tmpDir, "gopath"),
		"GOMODCACHE=" + filepath.Join(tmpDir, "gomodcache"),
		"CGO_ENABLED=0",
		"GOPROXY=off",
		"GOFLAGS=-buildvcs=false",
	}
	if goroot := os.Getenv("GOROOT"); goroot != "" {
		env = append(env, "GOROOT="+goroot)
	}
	return env
}

// SandboxResult holds the output from a sandbox execution.
type SandboxResult struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Error  string `json:"error,omitempty"`
}

func runSandbox(code string) (*SandboxResult, error) {
	isolated := canUnshare()
	if !isolated && os.Getenv("FW_PLAYGROUND_ALLOW_UNISOLATED") != "1" {
		return nil, fmt.Errorf("sandbox isolation unavailable: set FW_PLAYGROUND_ALLOW_UNISOLATED=1 to allow unisolated local runs")
	}

	tmpDir, err := os.MkdirTemp("", "fw-playground-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	cacheDir := filepath.Join(tmpDir, "gocache")
	runTmpDir := filepath.Join(tmpDir, "tmp")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return nil, fmt.Errorf("create gocache dir: %w", err)
	}
	if err := os.MkdirAll(runTmpDir, 0700); err != nil {
		return nil, fmt.Errorf("create tmp dir: %w", err)
	}

	goMod := "module fwplay\n\ngo 1.25.0\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte(goMod), 0644); err != nil {
		return nil, fmt.Errorf("write go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "main.go"), []byte(code), 0644); err != nil {
		return nil, fmt.Errorf("write main.go: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Build the command. Don't use CommandContext for cancellation because
	// it only kills the top-level process; "go run" spawns a child that
	// would survive. Instead we manage the process group ourselves.
	var cmd *exec.Cmd
	if isolated {
		cmd = exec.Command("unshare", "--net", "go", "run", "-buildvcs=false", ".")
	} else {
		cmd = exec.Command("go", "run", "-buildvcs=false", ".")
	}
	cmd.Dir = tmpDir
	cmd.Env = buildSandboxEnv(tmpDir, cacheDir, runTmpDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdout := newBoundedBuffer(maxSandboxOutputBytes)
	stderr := newBoundedBuffer(maxSandboxOutputBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start command: %w", err)
	}

	// Wait for either the process to finish or the context to expire.
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- cmd.Wait()
	}()

	var runErr error
	select {
	case runErr = <-doneCh:
		// Process exited on its own.
	case <-ctx.Done():
		// Timeout: kill the entire process group.
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-doneCh // Reap the process.
		result := &SandboxResult{
			Stdout: stdout.String(),
			Stderr: stderr.String(),
			Error:  "execution timed out (5s limit)",
		}
		return result, nil
	}

	result := &SandboxResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if runErr != nil {
		result.Error = stderr.String()
	}
	return result, nil
}
