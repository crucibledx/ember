//go:build !linux && !windows

package stack

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
)

// commandLine asks ps for pid's command line; found is false when no such process runs.
func commandLine(pid int) (string, bool, error) {
	out, err := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return "", false, nil // ps exits 1 when no process has that pid
	}
	if err != nil {
		return "", false, fmt.Errorf("ask ps for the command line of pid %d: %w", pid, err)
	}
	return string(out), true, nil
}

// zombie is false: on macOS launchd reaps orphans at once.
func zombie(int) bool { return false }
