package daemon

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// exitedPID returns the pid of a process that has already exited: this test binary, run with no tests.
func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func refusedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// TestUpAndDownWaitForTheLifecycleLock checks that up and down neither read nor change a stale pid file while another
// up or down holds the lock, and go on once it is released.
func TestUpAndDownWaitForTheLifecycleLock(t *testing.T) {
	ctx := context.Background()
	commands := map[string]func(Paths, string) error{
		"down": func(paths Paths, _ string) error {
			stopped, err := Down(ctx, paths, time.Second)
			if err == nil && !stopped.Stale {
				err = fmt.Errorf("down = %+v, want the stale pid file removed", stopped)
			}
			return err
		},
		"up": func(paths Paths, addr string) error {
			_, err := Up(ctx, paths, Start{Path: filepath.Join(t.TempDir(), "missing"), StatusAddr: addr, Wait: time.Second})
			if err == nil || !strings.Contains(err.Error(), "missing") {
				return fmt.Errorf("up err = %w, want the missing binary named", err)
			}
			return nil
		},
	}
	for name, command := range commands {
		t.Run(name, func(t *testing.T) {
			paths := PathsIn(t.TempDir())
			addr := refusedAddr(t)
			stale := fmt.Sprintf("%d\n%s\n", exitedPID(t), addr)
			if err := os.MkdirAll(filepath.Dir(paths.PID), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(paths.PID, []byte(stale), 0o600); err != nil {
				t.Fatal(err)
			}
			unlock, err := lockLifecycle(ctx, paths.Lock, "test", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- command(paths, addr) }()
			select {
			case err := <-done:
				unlock()
				t.Fatalf("%s returned while the lock was held: %v", name, err)
			case <-time.After(300 * time.Millisecond):
			}
			if got, err := os.ReadFile(paths.PID); err != nil || string(got) != stale {
				t.Errorf("pid file changed under the lock: %q, %v", got, err)
			}
			unlock()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(paths.PID); !os.IsNotExist(err) {
				t.Errorf("pid file after %s: %v, want it removed", name, err)
			}
		})
	}
}

func TestLockLifecycleGivesUp(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run", "ember.lock")
	unlock, err := lockLifecycle(ctx, path, "up", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	_, err = lockLifecycle(ctx, path, "down", 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "still holds "+path) || !strings.Contains(err.Error(), "run ember down again") {
		t.Errorf("err = %v, want the lock named and down suggested", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := lockLifecycle(cancelled, path, "down", time.Minute); err == nil {
		t.Error("a cancelled wait for the lock succeeded")
	}
}
