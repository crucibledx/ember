// Package daemon starts `ember run` in the background for `ember up` and stops it for `ember down`.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultTimeout is how long up waits for the status endpoint and down waits for the process to exit.
const DefaultTimeout = 10 * time.Second

const tailLines = 20

// Paths are the files up writes under EMBER_HOME.
type Paths struct {
	PID, Log string
}

// PathsIn returns run/ember.pid and logs/ember.log under emberHome.
func PathsIn(emberHome string) Paths {
	return Paths{PID: filepath.Join(emberHome, "run", "ember.pid"), Log: filepath.Join(emberHome, "logs", "ember.log")}
}

// Start is the command up runs and where it answers once it is ready.
type Start struct {
	Path       string
	Args       []string
	StatusAddr string
	// Wait is how long to wait for the status endpoint; zero means DefaultTimeout.
	Wait time.Duration
}

// Started is what up found or started.
type Started struct {
	PID     int
	Already bool
}

// StartError is an `ember run` that exited or did not answer in time, with the end of what it logged.
type StartError struct {
	Reason, Log, Tail string
}

func (e *StartError) Error() string {
	return fmt.Sprintf("%s\nlast lines of %s:\n%s", e.Reason, e.Log, e.Tail)
}

// Up starts s detached, logging to paths.Log, and returns once its status endpoint reports its pid. An Ember already
// started from paths.PID that still answers is left running. A start that fails is stopped again.
func Up(ctx context.Context, paths Paths, s Start) (Started, error) {
	rec, err := readPID(paths.PID)
	switch {
	case err == nil && owned(ctx, rec):
		return Started{PID: rec.pid, Already: true}, nil
	case err == nil && alive(rec.pid):
		return Started{}, fmt.Errorf("%s names pid %d, which is running but does not answer as your Ember on http://%s/status; "+
			"if it is Ember, stop it yourself, otherwise delete %s", paths.PID, rec.pid, rec.statusAddr, paths.PID)
	case err == nil:
		if err := os.Remove(paths.PID); err != nil {
			return Started{}, fmt.Errorf("remove the stale pid file: %w", err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return Started{}, err
	}
	return start(ctx, paths, s)
}

func start(ctx context.Context, paths Paths, s Start) (Started, error) {
	for _, dir := range []string{filepath.Dir(paths.PID), filepath.Dir(paths.Log)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Started{}, err
		}
	}
	log, err := os.OpenFile(paths.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return Started{}, err
	}
	offset, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		_ = log.Close() // the seek already failed
		return Started{}, err
	}
	cmd := exec.Command(s.Path, s.Args...) //nolint:gosec // the path is this binary, from os.Executable
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = log, log, detached()
	err = cmd.Start()
	_ = log.Close() // the child has its own handle
	if err != nil {
		return Started{}, fmt.Errorf("start %s: %w", s.Path, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the exit is reported through the status endpoint and the log
		close(exited)
	}()
	pid := cmd.Process.Pid
	err = writePID(paths.PID, pidRecord{pid: pid, statusAddr: s.StatusAddr})
	if err == nil {
		err = waitReady(ctx, pid, s, exited)
	}
	if err == nil {
		return Started{PID: pid}, nil
	}
	_ = cmd.Process.Kill() // ours, and it never became ready
	<-exited
	_ = os.Remove(paths.PID) // it names a process that no longer runs
	return Started{}, &StartError{Reason: err.Error(), Log: paths.Log, Tail: tail(paths.Log, offset)}
}

func waitReady(ctx context.Context, pid int, s Start, exited <-chan struct{}) error {
	wait := s.Wait
	if wait <= 0 {
		wait = DefaultTimeout
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if st, err := FetchStatus(ctx, s.StatusAddr); err == nil && st.PID == pid {
			return nil
		}
		select {
		case <-exited:
			return fmt.Errorf("ember run exited before answering on http://%s/status", s.StatusAddr)
		case <-deadline.C:
			return fmt.Errorf("ember run did not answer on http://%s/status within %s; stopped it", s.StatusAddr, wait)
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// Stopped is what down found and did. A zero PID means nothing was running.
type Stopped struct {
	PID int
	// Stale is a pid file naming a process that had already exited.
	Stale bool
	// Killed is a process that did not exit within the grace period after SIGTERM.
	Killed bool
}

// Down stops the Ember that Up started. It only signals the pid in paths.PID when that pid's recorded status endpoint
// reports the same pid and the current user, so a reused pid or another program is never stopped. After SIGTERM it
// waits grace (zero means DefaultTimeout), then kills; on Windows it kills at once.
func Down(ctx context.Context, paths Paths, grace time.Duration) (Stopped, error) {
	if grace <= 0 {
		grace = DefaultTimeout
	}
	rec, err := readPID(paths.PID)
	if errors.Is(err, fs.ErrNotExist) {
		return Stopped{}, nil
	}
	if err != nil {
		return Stopped{}, err
	}
	if !alive(rec.pid) {
		return Stopped{PID: rec.pid, Stale: true}, os.Remove(paths.PID)
	}
	if !owned(ctx, rec) {
		return Stopped{}, fmt.Errorf("pid %d from %s does not answer as your Ember on http://%s/status; not stopping it. "+
			"If it is Ember, stop it yourself; otherwise delete %s", rec.pid, paths.PID, rec.statusAddr, paths.PID)
	}
	if err := terminate(rec.pid); err != nil {
		return Stopped{}, fmt.Errorf("stop pid %d: %w", rec.pid, err)
	}
	stopped := Stopped{PID: rec.pid}
	if !waitExit(rec.pid, grace) {
		if err := kill(rec.pid); err != nil {
			return stopped, fmt.Errorf("kill pid %d: %w", rec.pid, err)
		}
		stopped.Killed = true
		if !waitExit(rec.pid, DefaultTimeout) {
			return stopped, fmt.Errorf("pid %d is still running after kill", rec.pid)
		}
	}
	return stopped, os.Remove(paths.PID)
}

func waitExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for alive(pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// owned reports whether rec's status endpoint answers as this user's Ember with rec's pid.
func owned(ctx context.Context, rec pidRecord) bool {
	st, err := FetchStatus(ctx, rec.statusAddr)
	return err == nil && st.PID == rec.pid && st.Mine()
}

// pidRecord is the pid file: the pid on the first line and the status address it answers on on the second.
type pidRecord struct {
	pid        int
	statusAddr string
}

func readPID(path string) (pidRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return pidRecord{}, err
	}
	lines := strings.Fields(string(data))
	if len(lines) == 2 {
		if pid, err := strconv.Atoi(lines[0]); err == nil && pid > 0 {
			return pidRecord{pid: pid, statusAddr: lines[1]}, nil
		}
	}
	return pidRecord{}, fmt.Errorf("%s is not a pid file from ember up; check that Ember is not running and delete it", path)
}

func writePID(path string, rec pidRecord) error {
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n%s\n", rec.pid, rec.statusAddr)), 0o600)
}

// tail returns the last lines the log got after offset.
func tail(path string, offset int64) string {
	data, err := os.ReadFile(path)
	if err != nil || offset > int64(len(data)) {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	lines := strings.Split(strings.TrimRight(string(data[offset:]), "\n"), "\n")
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return strings.Join(lines, "\n")
}
