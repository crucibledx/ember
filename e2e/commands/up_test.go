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

// A pid file can outlive the Ember that wrote it, and the pid can be reused; down must not stop that process.
func TestDownRefusesAProcessItDidNotStart(t *testing.T) {
	home := t.TempDir()
	other := exec.Command(os.Args[0])
	other.Env = append(os.Environ(), sleepEnv+"=1")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = other.Wait(); close(exited) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-exited })

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	silent := l.Addr().String()
	_ = l.Close()
	pidFile := filepath.Join(home, ".ember", "run", "ember.pid")
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, pidFile, fmt.Sprintf("%d\n%s\n", other.Process.Pid, silent))

	res := ember.Run(t, home, "down")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "not stopping it") {
		t.Errorf("down: exit %d, want 1 refusing\n%s", res.ExitCode, res.Stderr)
	}
	select {
	case <-exited:
		t.Fatal("down stopped a process ember up did not start")
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Errorf("down removed the pid file of a running process: %v", err)
	}
}
