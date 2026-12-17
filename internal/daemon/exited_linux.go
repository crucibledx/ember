//go:build linux

package daemon

import (
	"bytes"
	"os"
	"strconv"
)

// exited reports whether pid is a zombie or dead. Signal 0 still reaches a zombie, which stays until its parent reaps
// it, and the parent of up's orphaned Ember is PID 1, which in many containers never does.
func exited(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false // without /proc, the signal's answer stands
	}
	state, ok := procState(stat)
	return ok && (state == 'Z' || state == 'X')
}

// procState returns the state field of /proc/<pid>/stat. It follows the command name, which is in parentheses and may
// itself hold spaces and parentheses, so it is the first character after the last ") ".
func procState(stat []byte) (byte, bool) {
	i := bytes.LastIndex(stat, []byte(") "))
	if i < 0 || i+2 >= len(stat) {
		return 0, false
	}
	return stat[i+2], true
}
