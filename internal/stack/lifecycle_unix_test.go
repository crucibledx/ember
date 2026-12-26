//go:build !windows

package stack

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crucibledx/ember/dashboards"
)

func TestStackStartExitsAtOnce(t *testing.T) {
	s := fakeStack(t)
	writeExit(t, s.Parts[1].Executable(s.Dir)+".exit")
	report := &lockedBuffer{}
	_, err := s.Start(context.Background(), dashboards.Files(), report)
	if err == nil || !strings.Contains(err.Error(), "the local stack's Tempo exited at once (exit status 2); see "+s.log("tempo")) {
		t.Fatalf("err = %v, want Tempo's exit and log", err)
	}
	portsFreed(t, s)
	if _, err := os.Stat(s.pidFile()); err == nil {
		t.Errorf("%s left after a failed start", s.pidFile())
	}
	if report.String() != "" {
		t.Errorf("report %q; the error already says it", report.String())
	}
}

func TestStackReap(t *testing.T) {
	s := fakeStack(t)
	first, err := s.Start(context.Background(), dashboards.Files(), &lockedBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Stop(time.Second) })
	for _, p := range first.procs {
		// Ctrl-C on ember run reaches its own group only, so the programs outlive it until it stops them.
		if pgid, err := syscall.Getpgid(p.cmd.Process.Pid); err != nil || pgid != p.cmd.Process.Pid {
			t.Errorf("%s: process group %d (%v), want its own", p.title, pgid, err)
		}
	}

	t.Run("programs of an ember run that still runs are left alone", func(t *testing.T) {
		if n, err := s.Reap(time.Second); n != 0 || err != nil {
			t.Fatalf("Reap = %d, %v; the owner (this test) still runs", n, err)
		}
		for _, p := range first.procs {
			select {
			case <-p.exited:
				t.Errorf("%s stopped", p.title)
			default:
			}
		}
	})

	t.Run("programs of a killed ember run are stopped by the next start", func(t *testing.T) {
		first.unlock() // as the OS does when the ember run holding it is killed
		second, err := s.Start(context.Background(), dashboards.Files(), &lockedBuffer{})
		if err != nil {
			t.Fatal(err)
		}
		defer second.Stop(time.Second)
		for _, p := range first.procs {
			if !exited(p) {
				t.Errorf("%s of the killed ember run still runs", p.title)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.Wait(ctx, http.DefaultClient); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a pid that no longer names the stack is left alone", func(t *testing.T) {
		other := exec.Command("sleep", "30")
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
		content := fmt.Sprintf("%d\n%d\n", deadPID(t), other.Process.Pid)
		if err := os.WriteFile(s.pidFile(), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, err := s.Reap(time.Second); n != 0 || err != nil {
			t.Errorf("Reap = %d, %v, want 0", n, err)
		}
		if err := other.Process.Signal(syscall.Signal(0)); err != nil {
			t.Errorf("Reap stopped another program: %v", err)
		}
		if _, err := os.Stat(s.pidFile()); err == nil {
			t.Errorf("%s left after Reap", s.pidFile())
		}
	})
}

func TestStackInstallKeepsVersionsWhileRunning(t *testing.T) {
	s := fakeStack(t)
	first, err := s.Start(context.Background(), dashboards.Files(), &lockedBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Stop(time.Second) })
	newer := slices.Clone(s.Parts)
	for i := range newer {
		newer[i].Version = "10"
	}
	old := []string{"grafana-9", "loki-9", "prometheus-9", "tempo-9"}
	kept := "Kept " + strings.Join(old, ", ") + " in " + s.Dir + " while the local stack runs"
	install := func(t *testing.T, want string) {
		t.Helper()
		out := &lockedBuffer{}
		if err := Install(context.Background(), http.DefaultClient, s.Dir, newer, out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q, want %q", out.String(), want)
		}
		for _, p := range newer {
			if _, err := os.Stat(p.Executable(s.Dir)); err != nil {
				t.Error(err)
			}
		}
	}

	t.Run("while an ember run runs the stack", func(t *testing.T) {
		install(t, kept)
		assertDirs(t, s.Dir, old, true)
	})
	t.Run("while programs a killed ember run left run", func(t *testing.T) {
		first.unlock() // as the OS does when the ember run holding it is killed
		install(t, kept)
		assertDirs(t, s.Dir, old, true)
	})
	t.Run("once the stack stopped", func(t *testing.T) {
		first.Stop(time.Second)
		install(t, "Removed "+strings.Join(old, ", ")+" from "+s.Dir)
		assertDirs(t, s.Dir, old, false)
	})
}

// assertDirs fails unless each of names is (exist) or is not a directory in dir.
func assertDirs(t *testing.T, dir string, names []string, exist bool) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != exist {
			t.Errorf("%s: exists %v (%v), want %v", name, err == nil, err, exist)
		}
	}
}

func exited(p *proc) bool {
	select {
	case <-p.exited:
		return true
	case <-time.After(2 * time.Second):
		return false
	}
}

// deadPID is the pid of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func writeExit(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func portsFreed(t *testing.T, s Stack) {
	t.Helper()
	for _, o := range s.Ports.all() {
		l, err := net.Listen("tcp", loopback(o.port))
		if err != nil {
			t.Errorf("%s still held: %v", loopback(o.port), err)
			continue
		}
		_ = l.Close()
	}
}
