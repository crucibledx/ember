//go:build windows

package stack

import (
	"os/exec"
	"time"
)

// The local stack does not run on Windows (Parts has no archives for it), so there is nothing to group or reap.

func ownGroup(*exec.Cmd) {}

func (Stack) runs(int) (bool, error) { return false, nil }

func stopPIDs([]int, time.Duration) {}
