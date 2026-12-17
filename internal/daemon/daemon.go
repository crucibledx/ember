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
	"strings"
	"time"
)

// DefaultTimeout is how long up waits for the status endpoint and down waits for the process to exit.
const DefaultTimeout = 10 * time.Second

const (
	tailLines = 20
	tailBytes = 64 << 10
)

// Paths are the files up writes under EMBER_HOME. Lock is the lifecycle lock that up and down hold while they read
// and change the pid file.
type Paths struct {
	PID, Log, Lock string
}

// PathsIn returns run/ember.pid, logs/ember.log and run/ember.lock under emberHome.
func PathsIn(emberHome string) Paths {
	return Paths{
		PID:  filepath.Join(emberHome, "run", "ember.pid"),
		Log:  filepath.Join(emberHome, "logs", "ember.log"),
		Lock: filepath.Join(emberHome, "run", "ember.lock"),
	}
}

// Start is the command up runs and where it answers once it is ready.
type Start struct {
	Path string
	Args []string
	// Env is added to this process's environment for the child.
	Env        []string
	StatusAddr string
	// Wait is how long to wait for the status endpoint; zero means DefaultTimeout.
	Wait time.Duration
}

func (s Start) wait() time.Duration {
	if s.Wait <= 0 {
		return DefaultTimeout
	}
	return s.Wait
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
// answering, whether up started it or not, is left running when it is the current user's; anything else holding
// the status address is an error. A start that fails is stopped again. It holds the lifecycle lock throughout.
func Up(ctx context.Context, paths Paths, s Start) (Started, error) {
	unlock, err := lockLifecycle(ctx, paths.Lock, "up", lifecycleWait(s.wait()))
	if err != nil {
		return Started{}, err
	}
	defer unlock()
	if started, done, err := recorded(ctx, paths, s.wait()); done || err != nil {
		return started, err
	}
	st, err := probe(ctx, s.StatusAddr)
	if err == nil && st.User == "" {
		err = errors.New("the answer names no user")
	}
	switch {
	case err == nil && st.Mine():
		return Started{PID: st.PID, Already: true}, nil
	case err == nil:
		return Started{}, fmt.Errorf("the Ember of user %q (pid %d) already answers on http://%s/status; stop it, or set "+
			"another listen.status in config.yaml", st.User, st.PID, s.StatusAddr)
	case !refused(err):
		return Started{}, fmt.Errorf("something that is not Ember holds %s (%v); stop it, or set another listen.status "+
			"in config.yaml", s.StatusAddr, err)
	}
	return start(ctx, paths, s)
}

// recorded settles an existing pid file for up: done when it names this user's running Ember, an error when it names
// a process that cannot be confirmed or an up still starting, and removed when stale.
func recorded(ctx context.Context, paths Paths, wait time.Duration) (Started, bool, error) {
	rec, err := readPID(paths.PID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Started{}, false, nil
	case errors.Is(err, errEmptyPID):
		if fresh(paths.PID, wait) {
			return Started{}, false, startingError(paths.PID, "up")
		}
		return Started{}, false, removeStale(paths.PID)
	case err != nil:
		return Started{}, false, err
	}
	switch inspect(ctx, rec) {
	case verdictOwned:
		return Started{PID: rec.pid, Already: true}, true, nil
	case verdictRefused:
		if fresh(paths.PID, wait) {
			return Started{}, false, startingError(paths.PID, "up")
		}
		return Started{}, false, removeStale(paths.PID)
	case verdictExited:
		return Started{}, false, removeStale(paths.PID)
	}
	return Started{}, false, fmt.Errorf("%s names pid %d, which is running but does not answer as your Ember on "+
		"http://%s/status; if it is Ember, stop it yourself, otherwise delete %s", paths.PID, rec.pid, rec.statusAddr, paths.PID)
}

func start(ctx context.Context, paths Paths, s Start) (Started, error) {
	for _, dir := range []string{filepath.Dir(paths.PID), filepath.Dir(paths.Log)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Started{}, fmt.Errorf("create %s: %w", dir, err)
		}
	}
	lock, err := lockPID(paths.PID)
	if err != nil {
		return Started{}, err
	}
	cmd, offset, err := launch(paths.Log, s)
	if err != nil {
		_ = lock.Close()
		_ = os.Remove(paths.PID) // still our empty lock: a fresh one is never taken for stale
		return Started{}, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the exit is reported through the status endpoint and the log
		close(exited)
	}()
	pid := cmd.Process.Pid
	err = fillPID(lock, paths.PID, pidRecord{pid: pid, statusAddr: s.StatusAddr})
	if err == nil {
		err = waitReady(ctx, pid, s, exited)
	}
	if err == nil {
		return Started{PID: pid}, nil
	}
	_ = cmd.Process.Kill() // ours, and it never became ready
	<-exited
	removeIfNames(paths.PID, pid)
	return Started{}, &StartError{Reason: err.Error(), Log: paths.Log, Tail: tail(paths.Log, offset)}
}

// launch starts s detached with its output appended to the log, and returns where in the log its output begins.
func launch(logPath string, s Start) (*exec.Cmd, int64, error) {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("open the log: %w", err)
	}
	defer func() { _ = log.Close() }() // the child has its own handle
	offset, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, 0, fmt.Errorf("seek to the end of %s: %w", logPath, err)
	}
	cmd, err := startDetached(func() *exec.Cmd {
		cmd := exec.Command(s.Path, s.Args...) //nolint:gosec // the path is this binary, from os.Executable
		cmd.Stdout, cmd.Stderr = log, log
		if len(s.Env) > 0 {
			cmd.Env = append(os.Environ(), s.Env...)
		}
		return cmd
	})
	if err != nil {
		return nil, 0, fmt.Errorf("start %s: %w", s.Path, err)
	}
	return cmd, offset, nil
}

func waitReady(ctx context.Context, pid int, s Start, exited <-chan struct{}) error {
	wait := s.wait()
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

// tail returns the last lines the log got after offset, reading at most its last tailBytes.
func tail(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	if info.Size() < offset {
		return "(the log is shorter than when ember up started; something truncated it)"
	}
	from := max(offset, info.Size()-tailBytes)
	data := make([]byte, info.Size()-from)
	if _, err := f.ReadAt(data, from); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	text := string(data)
	if from > offset {
		_, text, _ = strings.Cut(text, "\n") // the read began mid-line
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return strings.Join(lines, "\n")
}
