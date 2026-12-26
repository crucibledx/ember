//go:build windows

package process

import (
	"errors"
	"syscall"
)

const processQueryLimitedInformation = 0x1000

// Running reports whether pid runs: its process handle is not signalled yet, or it runs as a user this one may not
// open.
func Running(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation|syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	event, err := syscall.WaitForSingleObject(h, 0)
	return err != nil || event == syscall.WAIT_TIMEOUT
}
