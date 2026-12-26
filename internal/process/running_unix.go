//go:build !windows

package process

import (
	"errors"
	"syscall"
)

// Running reports whether pid runs: signal 0 reaches it, or reaches it but may not signal it, and it has not exited.
// Signal 0 still reaches a process that has exited until its parent reaps it, which PID 1 in many containers never
// does.
func Running(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || errors.Is(err, syscall.EPERM)) && !exited(pid)
}
