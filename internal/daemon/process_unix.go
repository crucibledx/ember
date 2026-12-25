//go:build !windows

package daemon

import (
	"errors"
	"os/exec"
	"syscall"
)

// startDetached starts the child in its own session, so closing the terminal that ran `ember up` does not stop it.
func startDetached(newCmd func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

// alive reports whether pid runs: signal 0 reaches it, or reaches it but may not signal it, and it is not a zombie.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || errors.Is(err, syscall.EPERM)) && !exited(pid)
}

func terminate(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

// kill kills pid's process group first: up starts ember run as a session leader, so the group holds the local
// stack's programs too, which would otherwise outlive an ember run killed before it could stop them.
func kill(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}

// refused reports whether err is a connection that nothing listened for.
func refused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
