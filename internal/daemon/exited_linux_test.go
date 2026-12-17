//go:build linux

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestProcState(t *testing.T) {
	tests := []struct {
		stat  string
		state byte
		ok    bool
	}{
		{stat: "4242 (ember) S 1 4242 4242 0 -1", state: 'S', ok: true},
		{stat: "4242 (ember) Z 1 4242 4242 0 -1", state: 'Z', ok: true},
		{stat: "4242 (a) b) (c) X 1 0", state: 'X', ok: true},
		{stat: "4242 (ember)", ok: false},
		{stat: "", ok: false},
	}
	for _, tc := range tests {
		state, ok := procState([]byte(tc.stat))
		if state != tc.state || ok != tc.ok {
			t.Errorf("procState(%q) = %q, %v; want %q, %v", tc.stat, state, ok, tc.state, tc.ok)
		}
	}
}

// TestAliveIsFalseForAZombie starts a child that exits at once and is not reaped until cleanup, so it stays a zombie.
func TestAliveIsFalseForAZombie(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if state, ok := procState(stat); err == nil && ok && state == 'Z' {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d did not become a zombie", pid)
		}
	}
	if alive(pid) {
		t.Errorf("alive(%d) = true for a zombie", pid)
	}
	if !alive(os.Getpid()) {
		t.Error("alive is false for this test process")
	}
}
