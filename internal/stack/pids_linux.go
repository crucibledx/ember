//go:build linux

package stack

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
)

// commandLine reads pid's command line from /proc; found is false when no such process runs.
func commandLine(pid int) (string, bool, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the command line of pid %d: %w", pid, err)
	}
	return string(bytes.ReplaceAll(data, []byte{0}, []byte{' '})), true, nil
}

// zombie reports whether pid has exited and waits for its parent to reap it, which PID 1 in many containers never
// does; signal 0 still reaches it.
func zombie(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// The state follows the command name, which is in parentheses and may itself hold spaces and parentheses.
	i := bytes.LastIndex(stat, []byte(") "))
	return i >= 0 && i+2 < len(stat) && (stat[i+2] == 'Z' || stat[i+2] == 'X')
}
