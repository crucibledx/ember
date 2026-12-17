//go:build linux

package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/daemon"
)

// TestDownStopsAnEmberThatTurnsZombie covers the orphaned Ember of ember up: its new parent is PID 1, which in many
// containers never reaps it, so after SIGTERM it stays a zombie that signal 0 still reaches. This test process plays
// that parent: it starts the fake run itself and does not wait for it until cleanup.
func TestDownStopsAnEmberThatTurnsZombie(t *testing.T) {
	ctx := context.Background()
	sys, emberHome, status := upHome(t, "serve")
	run := exec.Command(os.Args[0], "run")
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = run.Process.Kill()
		_ = run.Wait() // reaps it
	})
	pid := run.Process.Pid
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if st, err := daemon.FetchStatus(ctx, status); err == nil && st.PID == pid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake run (pid %d) did not answer on %s", pid, status)
		}
	}
	pidFile := daemon.PathsIn(emberHome).PID
	writeFile(t, pidFile, fmt.Sprintf("%d\n%s\n", pid, status))

	began := time.Now()
	res := runEmber(sys, "down")
	if res.code != 0 || res.stdout != fmt.Sprintf("Stopped Ember (pid %d).\n", pid) {
		t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	if took := time.Since(began); took >= sys.DaemonTimeout {
		t.Errorf("down took %s; a zombie has stopped, so it should not wait out the %s grace", took, sys.DaemonTimeout)
	}
	noFile(t, pidFile, "down kept the pid file of an Ember that stopped")
	if stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err != nil || !strings.Contains(string(stat), ") Z ") {
		t.Errorf("pid %d is not a zombie after down (%q, %v); the test did not cover one", pid, stat, err)
	}
}
