package stack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// pidFile names the ember run that started the stack, then each program it started, one pid per line. The
// programs run in process groups of their own, so that Ctrl-C on a foreground ember run reaches only it and it stops
// them after the collector has flushed; an ember run killed before it could stop them leaves them running, and this
// file is how Reap finds them. A program started just before such a kill, and not yet recorded, is not found.
func (s Stack) pidFile() string {
	return filepath.Join(s.Dir, "running.pids")
}

// runLock is held by the ember run that runs the stack, from before it reaps until its Stop. The OS releases it when
// that ember run exits, also when it is killed or stays a zombie, so a free lock means the recorded programs have no
// ember run left to stop them.
func (s Stack) runLock() string {
	return filepath.Join(s.Dir, "running.lock")
}

// lockRun takes runLock without waiting; ok is false when another ember run holds it.
func (s Stack) lockRun() (unlock func(), ok bool, err error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, false, fmt.Errorf("create %s: %w", s.Dir, err)
	}
	f, err := os.OpenFile(s.runLock(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", s.runLock(), err)
	}
	locked, err := tryLock(f)
	if !locked || err != nil {
		_ = f.Close()
		if err != nil {
			return nil, false, fmt.Errorf("lock %s: %w", s.runLock(), err)
		}
		return nil, false, nil
	}
	return func() { _ = f.Close() }, true, nil
}

func (r *Running) record() error {
	lines := []string{strconv.Itoa(os.Getpid())}
	for _, p := range r.procs {
		lines = append(lines, strconv.Itoa(p.cmd.Process.Pid))
	}
	// A new file renamed over the old one, so a kill mid-write leaves the previous list rather than a truncated one.
	tmp, err := os.CreateTemp(filepath.Dir(r.pidFile), ".running.pids-*")
	if err != nil {
		return fmt.Errorf("record the stack's pids: %w", err)
	}
	_, err = tmp.WriteString(strings.Join(lines, "\n") + "\n")
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), r.pidFile)
	}
	if err != nil {
		_ = os.Remove(tmp.Name()) // a failed record leaves nothing behind
		return fmt.Errorf("record the stack's pids: %w", err)
	}
	return nil
}

// Reap stops the programs an earlier start recorded when the ember run that started them no longer runs: SIGTERM,
// then a kill after grace. It returns how many it stopped. A recorded pid counts only while its command line names
// Stack.Dir, so a pid the system has since given to another program is left alone.
func (s Stack) Reap(grace time.Duration) (int, error) {
	if _, err := os.Stat(s.pidFile()); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	unlock, ok, err := s.lockRun()
	if err != nil || !ok {
		return 0, err // !ok: an ember run still runs the stack
	}
	defer unlock()
	return s.reap(grace)
}

// reap is Reap for a caller that holds runLock.
func (s Stack) reap(grace time.Duration) (int, error) {
	pids, err := s.recorded()
	if err != nil {
		return 0, err
	}
	stopPIDs(pids, grace)
	if err := os.Remove(s.pidFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return len(pids), fmt.Errorf("remove %s: %w", s.pidFile(), err)
	}
	return len(pids), nil
}

// recorded returns the programs in pidFile that still run, for a caller that holds runLock.
func (s Stack) recorded() ([]int, error) {
	data, err := os.ReadFile(s.pidFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.pidFile(), err)
	}
	var pids []int
	for i, field := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(field)
		if i == 0 || err != nil || pid <= 0 {
			continue // the first is the ember run that started them
		}
		ours, err := s.runs(pid)
		if err != nil {
			// The file stays, so a later Reap can still find them.
			return nil, fmt.Errorf("check the stack programs in %s that a killed ember run left: %w", s.pidFile(), err)
		}
		if ours {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
