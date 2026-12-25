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
