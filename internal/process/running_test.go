package process

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

func TestRunning(t *testing.T) {
	if !Running(os.Getpid()) {
		t.Error("Running is false for this test process")
	}
	if runtime.GOOS == "windows" {
		return // Windows gives a reaped child's pid to the next process at once, maybe one of go test's
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$") //nolint:gosec // this test binary
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if pid := cmd.Process.Pid; Running(pid) {
		t.Errorf("Running(%d) = true for a child that exited and was reaped", pid)
	}
}
