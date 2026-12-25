//go:build linux

package stack

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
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
	return err == nil && exitedStat(stat)
}

// exitedStat reports whether a /proc/<pid>/stat is that of a process with no thread left. Its state is the thread group
// leader's, which turns Z as soon as the leader thread exits, while the other threads may still hold the process's
// files and listening ports; num_threads counts the zombie leader alone only once they are gone. X comes after all
// threads, with num_threads read as 0 while the process is released.
func exitedStat(stat []byte) bool {
	// The fields follow the command name, which is in parentheses and may itself hold spaces and parentheses.
	i := bytes.LastIndex(stat, []byte(") "))
	if i < 0 {
		return false
	}
	fields := strings.Fields(string(stat[i+2:]))
	// fields[0] is the state, field 3 of proc(5); fields[17] num_threads, field 20.
	return len(fields) > 17 && (fields[0] == "X" || fields[0] == "Z" && fields[17] == "1")
}
