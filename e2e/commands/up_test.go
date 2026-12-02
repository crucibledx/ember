//go:build e2e

package commands_test

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDownWithNothingRunning(t *testing.T) {
	home := t.TempDir()
	if res := ember.Run(t, home, "down"); res.ExitCode != 0 || res.Stdout != "Ember is not running.\n" {
		t.Errorf("down: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestUpWithoutConfig(t *testing.T) {
	home := t.TempDir()
	if res := ember.Run(t, home, "up"); res.ExitCode != 1 || !strings.Contains(res.Stderr, "does not exist; run ember setup") {
		t.Errorf("up: exit %d, want 1 naming setup\n%s", res.ExitCode, res.Stderr)
	}
}

// other starts a process that no ember command started and returns its pid and whether it has exited.
func other(t *testing.T) (int, func() bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), sleepEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	return cmd.Process.Pid, func() bool {
		select {
		case <-exited:
			return true
		case <-time.After(300 * time.Millisecond):
			return false
		}
	}
}

// writeOldPIDFile writes home's pid file dated an hour ago, so no ember up could still be starting it.
func writeOldPIDFile(t *testing.T, home string, pid int, addr string) string {
	t.Helper()
	pidFile := filepath.Join(home, ".ember", "run", "ember.pid")
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, pidFile, fmt.Sprintf("%d\n%s\n", pid, addr))
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(pidFile, old, old); err != nil {
		t.Fatal(err)
	}
	return pidFile
}

// A pid file can outlive the Ember that wrote it, and the pid can be reused; down must not stop that process.
func TestDownRefusesAProcessItDidNotStart(t *testing.T) {
	home := t.TempDir()
	pid, exited := other(t)
	// Accepts connections but never answers, as a busy or unrelated program might.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	pidFile := writeOldPIDFile(t, home, pid, l.Addr().String())

	res := ember.Run(t, home, "down")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "not stopping it") {
		t.Errorf("down: exit %d, want 1 refusing\n%s", res.ExitCode, res.Stderr)
	}
	if exited() {
		t.Fatal("down stopped a process ember up did not start")
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Errorf("down removed the pid file of a running process: %v", err)
	}
}

// After a reboot the pid file names a pid that may now be another program, and nothing listens on its address.
func TestDownRemovesAStalePIDFileWithoutStopping(t *testing.T) {
	home := t.TempDir()
	pid, exited := other(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := l.Addr().String()
	_ = l.Close()
	pidFile := writeOldPIDFile(t, home, pid, refused)

	res := ember.Run(t, home, "down")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "removed the stale pid file of pid") {
		t.Errorf("down: exit %d, want 0 removing the pid file\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if exited() {
		t.Fatal("down stopped the pid of a stale pid file")
	}
	if _, err := os.Stat(pidFile); err == nil {
		t.Error("down kept the stale pid file")
	}
}
