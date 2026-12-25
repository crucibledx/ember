//go:build !windows

package stack

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ownGroup starts the program in a process group of its own; see pidFile.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// running reports whether pid runs, or runs as another user, and is no zombie.
func running(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || errors.Is(err, syscall.EPERM)) && !zombie(pid)
}

// runs reports whether pid runs with a command line that names Stack.Dir, as every program of the stack does.
func (s Stack) runs(pid int) (bool, error) {
	args, found, err := commandLine(pid)
	if err != nil || !found {
		return false, err
	}
	return strings.Contains(args, s.Dir+string(filepath.Separator)), nil
}

func stopPIDs(pids []int, grace time.Duration) {
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM) // an error means it exited already
	}
	if waitGone(pids, grace) {
		return
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL) // an error means it exited already
	}
	waitGone(pids, time.Second)
}

func waitGone(pids []int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		gone := true
		for _, pid := range pids {
			gone = gone && !running(pid)
		}
		if gone || time.Now().After(deadline) {
			return gone
		}
		time.Sleep(50 * time.Millisecond)
	}
}
