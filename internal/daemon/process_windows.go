//go:build windows

package daemon

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

const (
	detachedProcess                = 0x00000008
	createBreakawayFromJob         = 0x01000000
	processQueryLimitedInformation = 0x1000
	// wsaECONNREFUSED is the Winsock error for a refused connection; syscall.ECONNREFUSED there is a value Go invented.
	wsaECONNREFUSED = 10061
)

// startDetached starts the child without a console, in its own process group and outside the job of the console
// that ran `ember up`, so closing that console does not stop it. A job that forbids breaking away makes the start
// fail with access denied; the child then starts inside it.
func startDetached(newCmd func() *exec.Cmd) (*exec.Cmd, error) {
	flags := uint32(syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess)
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | createBreakawayFromJob}
	err := cmd.Start()
	if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		cmd = newCmd()
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		err = cmd.Start()
	}
	return cmd, err
}

func alive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation|syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	event, err := syscall.WaitForSingleObject(h, 0)
	return err != nil || event == syscall.WAIT_TIMEOUT
}

// terminate kills: Windows has no SIGTERM for a process without a console.
func terminate(pid int) error {
	return kill(pid)
}

func kill(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

// refused reports whether err is a connection that nothing listened for.
func refused(err error) bool {
	return errors.Is(err, syscall.Errno(wsaECONNREFUSED))
}
