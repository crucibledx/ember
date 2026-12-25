package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/crucibledx/ember/internal/process"
)

// Stopped is what down found and did. A zero PID means nothing was running.
type Stopped struct {
	PID        int
	StatusAddr string
	// Grace is how long down waited after SIGTERM before killing.
	Grace time.Duration
	// Stale is a pid file naming a process that had exited, or whose status address nothing listens on.
	Stale bool
	// Refused tells the second kind of Stale: nothing listens on StatusAddr.
	Refused bool
	// Killed is a process that did not exit within Grace after SIGTERM.
	Killed bool
}

// Down stops the Ember that Up started. It only signals the pid in paths.PID when that pid's recorded status endpoint
// reports the same pid and the current user, so a reused pid or another program is never stopped. A pid file whose
// process has exited, or whose status address refuses connections (after a reboot, say), is removed without
// signalling anything. After SIGTERM it waits grace (zero means DefaultTimeout), then kills; on Windows it kills at
// once. It holds the lifecycle lock from reading the pid file to removing it.
func Down(ctx context.Context, paths Paths, grace time.Duration) (Stopped, error) {
	if grace <= 0 {
		grace = DefaultTimeout
	}
	stopped := Stopped{Grace: grace}
	// Without a pid file there is nothing to settle, and no reason to create the lock; an up that writes one now comes
	// after this down.
	if _, err := os.Stat(paths.PID); errors.Is(err, fs.ErrNotExist) {
		return stopped, nil
	}
	unlock, err := lockLifecycle(ctx, paths.Lock, "down", lifecycleWait(grace))
	if err != nil {
		return stopped, err
	}
	defer unlock()
	rec, err := readPID(paths.PID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return stopped, nil
	case errors.Is(err, errEmptyPID):
		if fresh(paths.PID, grace) {
			return stopped, startingError(paths.PID, "down")
		}
		return stopped, removeStale(paths.PID)
	case err != nil:
		return stopped, err
	}
	stopped.PID, stopped.StatusAddr = rec.pid, rec.statusAddr
	switch inspect(ctx, rec) {
	case verdictExited:
		stopped.Stale = true
		return stopped, removeStale(paths.PID)
	case verdictRefused:
		if fresh(paths.PID, grace) {
			return Stopped{}, startingError(paths.PID, "down")
		}
		stopped.Stale, stopped.Refused = true, true
		return stopped, removeStale(paths.PID)
	case verdictOther:
		return Stopped{}, fmt.Errorf("pid %d from %s does not answer as your Ember on http://%s/status; not stopping it. "+
			"If it is Ember, stop it yourself; otherwise delete %s", rec.pid, paths.PID, rec.statusAddr, paths.PID)
	}
	return stop(paths, stopped)
}

func stop(paths Paths, stopped Stopped) (Stopped, error) {
	pid := stopped.PID
	// An error from a process that exited meanwhile (ESRCH) is the outcome down wants.
	if err := terminate(pid); err != nil && process.Running(pid) {
		return stopped, fmt.Errorf("stop pid %d: %w", pid, err)
	}
	if !waitExit(pid, stopped.Grace) {
		if err := kill(pid); err != nil && process.Running(pid) {
			return stopped, fmt.Errorf("kill pid %d: %w", pid, err)
		}
		stopped.Killed = true
		if !waitExit(pid, DefaultTimeout) {
			return stopped, fmt.Errorf("pid %d is still running after kill", pid)
		}
	}
	return stopped, removeStale(paths.PID)
}

func waitExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for process.Running(pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}
