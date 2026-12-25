//go:build e2e

// Package harness builds the ember binary for the end-to-end tests and runs it with an isolated home directory.
package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const mainPackage = "github.com/crucibledx/ember/cmd/ember"

// Binary is an ember binary built for one test package.
type Binary struct {
	path string
	err  error
}

// Result is what one run of the binary printed and returned.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// PrebuiltEnv names a release binary to test instead of building one, so CI can hold a GoReleaser build to the
// same contracts (the SemVer version of AC-1, say).
const PrebuiltEnv = "EMBER_E2E_BINARY"

// Build compiles ember into a new temporary directory and returns a cleanup that removes it, or uses the binary
// PrebuiltEnv names. A build failure is reported by every Run instead of being returned, so TestMain always reaches
// m.Run and the cleanup.
func Build() (*Binary, func()) {
	if prebuilt := os.Getenv(PrebuiltEnv); prebuilt != "" {
		// go test runs in the package directory, so a relative path would not mean what the caller meant.
		if !filepath.IsAbs(prebuilt) {
			return &Binary{err: fmt.Errorf("%s must be an absolute path, got %q", PrebuiltEnv, prebuilt)}, func() {}
		}
		_, _ = fmt.Fprintf(os.Stderr, "e2e: testing %s from %s\n", prebuilt, PrebuiltEnv)
		return &Binary{path: prebuilt}, func() {}
	}
	dir, err := os.MkdirTemp("", "ember-e2e-")
	if err != nil {
		return &Binary{err: fmt.Errorf("create build directory: %w", err)}, func() {}
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	name := "ember"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	out, err := exec.Command("go", "build", "-o", path, mainPackage).CombinedOutput()
	if err != nil {
		return &Binary{err: fmt.Errorf("go build %s: %w\n%s", mainPackage, err, out)}, cleanup
	}
	return &Binary{path: path}, cleanup
}

// Run runs the binary with args in home, which is also its HOME and working directory, and returns its output and
// exit code. Nothing from the caller's environment reaches it except PATH (and SystemRoot on Windows).
func (b *Binary) Run(t testing.TB, home string, args ...string) Result {
	t.Helper()
	return b.RunEnv(t, home, nil, args...)
}

// RunEnv is Run with extra KEY=VALUE entries, which replace the isolated ones of the same key (PATH, say).
func (b *Binary) RunEnv(t testing.TB, home string, extra []string, args ...string) Result {
	t.Helper()
	if b.err != nil {
		t.Fatalf("build ember: %v", b.err)
	}
	cmd := exec.CommandContext(t.Context(), b.path, args...)
	cmd.Dir = home
	cmd.Env = append(isolatedEnv(home), extra...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	var exit *exec.ExitError
	switch err := cmd.Run(); {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		t.Fatalf("run ember %v: %v", args, err)
	}
	return Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: code}
}

// Process is a running ember started by Start; the test's cleanup stops it.
type Process struct {
	cmd    *exec.Cmd
	stderr lockedBuffer
	exited chan struct{}
	err    error
}

// Start runs the binary with args in home like Run, but returns while it keeps running. Stop it early with Stop;
// otherwise the test's cleanup kills it.
func (b *Binary) Start(t testing.TB, home string, args ...string) *Process {
	t.Helper()
	return b.StartEnv(t, home, nil, args...)
}

// StartEnv is Start with extra KEY=VALUE entries, as in RunEnv.
func (b *Binary) StartEnv(t testing.TB, home string, extra []string, args ...string) *Process {
	t.Helper()
	if b.err != nil {
		t.Fatalf("build ember: %v", b.err)
	}
	p := &Process{cmd: exec.Command(b.path, args...), exited: make(chan struct{})}
	p.cmd.Dir = home
	p.cmd.Env = append(isolatedEnv(home), extra...)
	p.cmd.Stdout = io.Discard
	p.cmd.Stderr = &p.stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("start ember %v: %v", args, err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(p.Stop)
	return p
}

// WaitFor waits until stderr contains text. It fails the test if the process exits or timeout passes first.
func (p *Process) WaitFor(t testing.TB, text string, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for !strings.Contains(p.Stderr(), text) {
		select {
		case <-p.exited:
			if strings.Contains(p.Stderr(), text) {
				return
			}
			t.Fatalf("ember exited (%v) before logging %q\nstderr: %s", p.err, text, p.Stderr())
		case <-deadline:
			t.Fatalf("ember did not log %q within %s\nstderr: %s", text, timeout, p.Stderr())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Wait waits for the process to exit by itself and returns its exit code. It fails the test if timeout passes first.
func (p *Process) Wait(t testing.TB, timeout time.Duration) int {
	t.Helper()
	select {
	case <-p.exited:
		return p.cmd.ProcessState.ExitCode()
	case <-time.After(timeout):
		t.Fatalf("ember still running after %s\nstderr: %s", timeout, p.Stderr())
		return -1
	}
}

// Stderr returns what the process has written to stderr so far.
func (p *Process) Stderr() string { return p.stderr.String() }

// Stop kills the process and waits for it to exit.
func (p *Process) Stop() {
	_ = p.cmd.Process.Kill()
	<-p.exited
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func isolatedEnv(home string) []string {
	env := []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"PATH=" + os.Getenv("PATH"),
	}
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return env
}
