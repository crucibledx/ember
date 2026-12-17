package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/daemon"
)

// TestConcurrentUpAndDown runs up and down at the same time over a pid file whose process exited: neither may remove
// the pid file of the Ember the other started.
func TestConcurrentUpAndDown(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (daemon.Paths, daemon.Start, string) {
		t.Helper()
		_, emberHome, status := upHome(t, "serve")
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		gone := exec.Command(os.Args[0])
		gone.Env = append(os.Environ(), fakeRunEnv+"=fail")
		_ = gone.Run() // exits 1 by design
		paths := daemon.PathsIn(emberHome)
		writeFile(t, paths.PID, fmt.Sprintf("%d\n%s\n", gone.Process.Pid, freeAddr(t)))
		start := daemon.Start{Path: exe, Args: []string{"run"}, Env: []string{"EMBER_HOME=" + emberHome}, StatusAddr: status, Wait: 5 * time.Second}
		return paths, start, emberHome
	}

	t.Run("two ups start one Ember", func(t *testing.T) {
		paths, start, emberHome := setup(t)
		results := make(chan daemon.Started, 2)
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				started, err := daemon.Up(ctx, paths, start)
				results <- started
				errs <- err
			}()
		}
		a, b := <-results, <-results
		for range 2 {
			if err := <-errs; err != nil {
				t.Errorf("up: %v", err)
			}
		}
		pid, ok := pidInFile(emberHome)
		if a.PID != b.PID || a.Already == b.Already || !ok || pid != a.PID {
			t.Errorf("ups = %+v and %+v, pid file %d; want one start and one already running, both the pid file's", a, b, pid)
		}
		if st, err := daemon.FetchStatus(ctx, start.StatusAddr); err != nil || st.PID != pid {
			t.Errorf("status = %+v, %v; want pid %d", st, err, pid)
		}
	})

	// The delays put down before, during and after up's start.
	for _, delay := range []time.Duration{0, 10 * time.Millisecond, 50 * time.Millisecond, 200 * time.Millisecond} {
		t.Run(fmt.Sprintf("up and down, down %s later", delay), func(t *testing.T) {
			paths, start, emberHome := setup(t)
			errs := make(chan error, 2)
			go func() {
				_, err := daemon.Up(ctx, paths, start)
				errs <- err
			}()
			go func() {
				time.Sleep(delay)
				_, err := daemon.Down(ctx, paths, 5*time.Second)
				errs <- err
			}()
			for range 2 {
				if err := <-errs; err != nil {
					t.Errorf("up or down: %v", err)
				}
			}
			st, err := daemon.FetchStatus(ctx, start.StatusAddr)
			pid, ok := pidInFile(emberHome)
			switch {
			case err == nil && (!ok || pid != st.PID):
				t.Errorf("Ember pid %d runs, but the pid file names %d (found %v): down cannot stop it", st.PID, pid, ok)
			case err != nil && ok:
				t.Errorf("nothing runs, but the pid file names %d", pid)
			}
		})
	}
}
