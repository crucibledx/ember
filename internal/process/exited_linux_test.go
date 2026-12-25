//go:build linux

package process

import (
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestExitedStat(t *testing.T) {
	tests := []struct {
		name, stat string
		exited     bool
	}{
		{"running", "4242 (loki) S 1 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 12 0 9000 0 0", false},
		{"zombie", "4242 (loki) Z 1 4242 4242 0 -1 4194564 100 0 0 0 1 2 0 0 20 0 1 0 9000 0 0", true},
		{"dead", "4242 (loki) X 1 4242 4242 0 -1 4194564 100 0 0 0 1 2 0 0 20 0 1 0 9000 0 0", true},
		{"dead, being released", "4242 (loki) X 1 4242 4242 0 -1 4194564 100 0 0 0 1 2 0 0 20 0 0 0 9000 0 0", true},
		{"leader zombie, threads left", "4242 (loki) Z 1 4242 4242 0 -1 4194564 100 0 0 0 1 2 0 0 20 0 7 0 9000 0 0", false},
		{"name with spaces and parentheses", "4242 (a) b) (c) Z 1 4242 4242 0 -1 4194564 100 0 0 0 1 2 0 0 20 0 1 0 9000", true},
		{"cut short", "4242 (loki) Z 1 4242", false},
		{"no name", "4242 loki Z", false},
		{"empty", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := exitedStat([]byte(tc.stat)); got != tc.exited {
				t.Errorf("exitedStat(%q) = %v, want %v", tc.stat, got, tc.exited)
			}
		})
	}
}

// leaderExitEnv makes this test binary end its main thread alone, so that it stays a zombie thread group leader while
// the runtime's other threads run on.
const leaderExitEnv = "EMBER_PROCESS_LEADER_EXIT"

func init() {
	if os.Getenv(leaderExitEnv) == "" {
		return
	}
	go func() {
		time.Sleep(time.Minute)
		os.Exit(3)
	}()
	// Only package init is sure to run on the main thread, the leader: the runtime unlocks the main goroutine from it
	// before main, and so before TestMain. This is why init, not TestMain, ends it, with SYS_EXIT, which unlike
	// exit_group ends one thread alone.
	_, _, _ = syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
}

// TestRunningWhileThreadsOutliveTheLeader is the case a stopped program's port was still bound in: its leader thread
// had exited, so its state read Z, while other threads were still to go.
func TestRunningWhileThreadsOutliveTheLeader(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$") //nolint:gosec // this test binary
	// With one P, the timeout goroutine would wait for the dead main thread's P forever.
	cmd.Env = append(os.Environ(), leaderExitEnv+"=1", "GOMAXPROCS=2")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	waitStat(t, pid, "the leader to exit", func(state byte, _ bool) bool { return state == 'Z' })
	if !Running(pid) {
		t.Errorf("Running(%d) = false while its other threads run", pid)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitStat(t, pid, "all threads to exit", func(_ byte, exited bool) bool { return exited })
	if Running(pid) {
		t.Errorf("Running(%d) = true for a zombie", pid)
	}
}

func waitStat(t *testing.T, pid int, what string, done func(state byte, exited bool) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			t.Fatal(err)
		}
		if i := bytes.LastIndex(stat, []byte(") ")); i >= 0 && i+2 < len(stat) && done(stat[i+2], exitedStat(stat)) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d: timed out waiting for %s: %s", pid, what, stat)
		}
	}
}

// TestRunningIsFalseForAZombie starts a child that exits at once and is not reaped until cleanup, so it stays a zombie.
func TestRunningIsFalseForAZombie(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$") //nolint:gosec // this test binary
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	// Z alone is not enough: the leader can read Z while the runtime's other threads are still exiting.
	waitStat(t, pid, "the child to exit", func(_ byte, exited bool) bool { return exited })
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("signal 0 does not reach the zombie: %v", err)
	}
	if Running(pid) {
		t.Errorf("Running(%d) = true for a zombie", pid)
	}
}
