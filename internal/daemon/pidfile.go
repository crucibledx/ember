package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/process"
)

// pidRecord is the pid file: the pid on the first line and the status address it answers on on the second.
type pidRecord struct {
	pid        int
	statusAddr string
}

// errEmptyPID is a pid file that up created as its lock and has not filled in yet.
var errEmptyPID = errors.New("empty pid file")

func readPID(path string) (pidRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return pidRecord{}, fmt.Errorf("read %s: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return pidRecord{}, errEmptyPID
	}
	lines := strings.Fields(string(data))
	if len(lines) == 2 {
		if pid, err := strconv.Atoi(lines[0]); err == nil && pid > 0 {
			return pidRecord{pid: pid, statusAddr: lines[1]}, nil
		}
	}
	return pidRecord{}, fmt.Errorf("%s is not a pid file from ember up; check that Ember is not running and delete it", path)
}

// lockPID creates the pid file, empty, failing when it exists, so of two concurrent ups only one starts a child.
func lockPID(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, startingError(path, "up")
	}
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", path, err)
	}
	return f, nil
}

// fillPID writes rec into the locked pid file in one write and closes it.
func fillPID(lock *os.File, path string, rec pidRecord) error {
	_, err := fmt.Fprintf(lock, "%d\n%s\n", rec.pid, rec.statusAddr)
	if closeErr := lock.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// removeIfNames removes the pid file only while it names pid: once it went stale another up may have replaced it.
func removeIfNames(path string, pid int) {
	if rec, err := readPID(path); err == nil && rec.pid == pid {
		_ = os.Remove(path) // best effort; the start already failed
	}
}

func removeStale(path string) error {
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove the stale pid file: %w", err)
	}
	return nil
}

// fresh reports whether the pid file was written within d: an up that is still starting its child.
func fresh(path string, d time.Duration) bool {
	info, err := os.Stat(path)
	return err == nil && time.Since(info.ModTime()) < d
}

func startingError(path, command string) error {
	return fmt.Errorf("%s belongs to an ember up that is still starting Ember; run ember %s again once it finishes",
		path, command)
}

type verdict int

const (
	verdictOwned   verdict = iota // answers as the current user's Ember with the recorded pid
	verdictExited                 // the recorded pid no longer runs
	verdictRefused                // nothing listens on the recorded status address
	verdictOther                  // anything else: another pid or user, not Ember, or no answer in time
)

func inspect(ctx context.Context, rec pidRecord) verdict {
	if !process.Running(rec.pid) {
		return verdictExited
	}
	st, err := probe(ctx, rec.statusAddr)
	switch {
	case err == nil && st.PID == rec.pid && st.Mine():
		return verdictOwned
	case err != nil && refused(err):
		return verdictRefused
	default:
		return verdictOther
	}
}
