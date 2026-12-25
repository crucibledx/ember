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
// file is how Reap finds them.
func (s Stack) pidFile() string {
	return filepath.Join(s.Dir, "running.pids")
}

func (r *Running) record() error {
	lines := []string{strconv.Itoa(os.Getpid())}
	for _, p := range r.procs {
		lines = append(lines, strconv.Itoa(p.cmd.Process.Pid))
	}
	if err := os.WriteFile(r.pidFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return fmt.Errorf("record the stack's pids: %w", err)
	}
	return nil
}

// Reap stops the programs an earlier start recorded when the ember run that started them no longer runs: SIGTERM,
// then a kill after grace. It returns how many it stopped. A recorded pid counts only while its command line names
// Stack.Dir, so a pid the system has since given to another program is left alone.
func (s Stack) Reap(grace time.Duration) (int, error) {
	data, err := os.ReadFile(s.pidFile())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", s.pidFile(), err)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, s.removePIDFile()
	}
	if owner, err := strconv.Atoi(fields[0]); err == nil && owner > 0 && running(owner) {
		return 0, nil // that ember run still runs the stack
	}
	var pids []int
	for _, field := range fields[1:] {
		if pid, err := strconv.Atoi(field); err == nil && pid > 0 && s.runs(pid) {
			pids = append(pids, pid)
		}
	}
	stopPIDs(pids, grace)
	return len(pids), s.removePIDFile()
}

func (s Stack) removePIDFile() error {
	if err := os.Remove(s.pidFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", s.pidFile(), err)
	}
	return nil
}
