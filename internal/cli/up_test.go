package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/otelcol"

	"github.com/crucibledx/ember/internal/buildinfo"
	"github.com/crucibledx/ember/internal/daemon"
)

// upHome is a temp EMBER_HOME whose config listens on free loopback ports, with this test binary as `ember run` in
// the given fakeRun mode. Whatever up started is killed when the test ends.
func upHome(t *testing.T, mode string) (System, string, string) {
	t.Helper()
	home := t.TempDir()
	emberHome := filepath.Join(home, ".ember")
	status := freeAddr(t)
	writeFile(t, filepath.Join(emberHome, "config.yaml"), fmt.Sprintf("listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: %s}\n"+
		"export: {endpoint: https://otlp.example.com}\nprivacy: {human_identity: off}\n", status))
	t.Setenv("EMBER_HOME", emberHome)
	t.Setenv(fakeRunEnv, mode)
	sys := System{
		OS: runtime.GOOS, UserHomeDir: func() (string, error) { return home, nil },
		Getenv: os.Getenv, LookupEnv: os.LookupEnv,
		Setenv:     func(key, value string) error { t.Setenv(key, value); return nil },
		Files:      osFiles{},
		Executable: os.Executable, DaemonTimeout: 5 * time.Second,
	}
	t.Cleanup(func() {
		if pid, ok := pidInFile(emberHome); ok {
			killProcess(pid)
		}
	})
	return sys, emberHome, status
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func pidInFile(emberHome string) (int, bool) {
	data, err := os.ReadFile(daemon.PathsIn(emberHome).PID)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.Fields(string(data))[0])
	return pid, err == nil
}

func killProcess(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
		if runtime.GOOS == "windows" {
			_, _ = p.Wait() // releases the log file before the temp directory is removed
		}
	}
}

func runEmber(sys System, args ...string) result {
	root := NewRootCommand(buildinfo.Info{}, otelcol.CollectorSettings{}, sys)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	return result{stdout: stdout.String(), stderr: stderr.String(), code: ExitCode(err)}
}

// foreign starts this test binary as a process ember up did not start and returns its pid and whether it has exited.
func foreign(t *testing.T) (int, func() bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fakeRunEnv+"=silent")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	return cmd.Process.Pid, func() bool {
		select {
		case <-exited:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
}

func statusServer(t *testing.T, pid int, user string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"pid": pid, "user": user})
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestUpDown(t *testing.T) {
	ctx := context.Background()
	t.Run("up returns once /status answers, says when already running, and down stops it", func(t *testing.T) {
		sys, emberHome, status := upHome(t, "serve")
		res := runEmber(sys, "up")
		pid, ok := pidInFile(emberHome)
		if res.code != 0 || !ok || !strings.Contains(res.stdout, fmt.Sprintf("Ember is running (pid %d). Status: http://%s/status", pid, status)) {
			t.Fatalf("up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if st, err := daemon.FetchStatus(ctx, status); err != nil || st.PID != pid {
			t.Errorf("status after up = %+v, %v; want pid %d", st, err, pid)
		}
		if res := runEmber(sys, "up"); res.code != 0 || res.stdout != fmt.Sprintf("Ember is already running (pid %d).\n", pid) {
			t.Errorf("second up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != fmt.Sprintf("Stopped Ember (pid %d).\n", pid) {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if _, err := daemon.FetchStatus(ctx, status); err == nil {
			t.Error("status still answers after down")
		}
		if _, ok := pidInFile(emberHome); ok {
			t.Error("down left the pid file")
		}
		if log := readFile(t, daemon.PathsIn(emberHome).Log); !strings.Contains(log, "fake run: starting") {
			t.Errorf("log lacks the run's output: %q", log)
		}
	})

	t.Run("up exits 1 with the log tail when /status does not answer in time", func(t *testing.T) {
		sys, emberHome, status := upHome(t, "silent")
		sys.DaemonTimeout = time.Second
		res := runEmber(sys, "up")
		want := fmt.Sprintf("ember run did not answer on http://%s/status within 1s; stopped it", status)
		if res.code != 1 || !strings.Contains(res.stderr, want) || !strings.Contains(res.stderr, "fake run: starting") {
			t.Errorf("up: exit %d, want 1 with %q and the log tail\n%s", res.code, want, res.stderr)
		}
		if _, ok := pidInFile(emberHome); ok {
			t.Error("a failed up left the pid file")
		}
	})

	t.Run("up exits 1 at once when ember run exits", func(t *testing.T) {
		sys, _, _ := upHome(t, "fail")
		start := time.Now()
		res := runEmber(sys, "up")
		if res.code != 1 || !strings.Contains(res.stderr, "ember run exited before answering") || !strings.Contains(res.stderr, "fake run: cannot listen") {
			t.Errorf("up: exit %d, want 1 with the log tail\n%s", res.code, res.stderr)
		}
		if waited := time.Since(start); waited > 4*time.Second {
			t.Errorf("up waited %s for a run that had exited", waited)
		}
	})

	t.Run("down kills after the grace period", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no SIGTERM; down kills at once")
		}
		sys, emberHome, _ := upHome(t, "stubborn")
		sys.DaemonTimeout = time.Second
		if res := runEmber(sys, "up"); res.code != 0 {
			t.Fatalf("up: exit %d\n%s", res.code, res.stderr)
		}
		pid, _ := pidInFile(emberHome)
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != fmt.Sprintf("Ember (pid %d) did not stop within 1s; killed it.\n", pid) {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("down with nothing running exits 0", func(t *testing.T) {
		sys, _, _ := upHome(t, "serve")
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != "Ember is not running.\n" {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("down refuses a pid that /status does not confirm", func(t *testing.T) {
		me, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		pid, exited := foreign(t)
		for name, addr := range map[string]string{
			"nothing answers": freeAddr(t),
			"another pid":     statusServer(t, pid+1, me.Username),
			"another user":    statusServer(t, pid, me.Username+"-other"),
		} {
			sys, emberHome, _ := upHome(t, "serve")
			writeFile(t, daemon.PathsIn(emberHome).PID, fmt.Sprintf("%d\n%s\n", pid, addr))
			res := runEmber(sys, "down")
			if res.code != 1 || !strings.Contains(res.stderr, fmt.Sprintf("pid %d from %s does not answer as your Ember", pid, daemon.PathsIn(emberHome).PID)) ||
				!strings.Contains(res.stderr, "not stopping it") {
				t.Errorf("%s: down: exit %d, want 1 refusing\n%s", name, res.code, res.stderr)
			}
			if exited() {
				t.Fatalf("%s: down stopped a process ember up did not start", name)
			}
			if _, ok := pidInFile(emberHome); !ok {
				t.Errorf("%s: down removed the pid file of a running process", name)
			}
			if err := os.Remove(daemon.PathsIn(emberHome).PID); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("a stale pid file is removed by down and replaced by up", func(t *testing.T) {
		sys, emberHome, _ := upHome(t, "serve")
		gone := exec.Command(os.Args[0])
		gone.Env = append(os.Environ(), fakeRunEnv+"=fail")
		_ = gone.Run() // exits 1 by design
		pidFile := daemon.PathsIn(emberHome).PID
		stale := fmt.Sprintf("%d\n%s\n", gone.Process.Pid, freeAddr(t))
		writeFile(t, pidFile, stale)
		want := fmt.Sprintf("Ember is not running; removed the pid file of pid %d, which had exited.\n", gone.Process.Pid)
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != want {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		writeFile(t, pidFile, stale)
		if res := runEmber(sys, "up"); res.code != 0 || !strings.Contains(res.stdout, "Ember is running") {
			t.Errorf("up over a stale pid file: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if res := runEmber(sys, "down"); res.code != 0 {
			t.Errorf("down: exit %d\n%s", res.code, res.stderr)
		}
		writeFile(t, pidFile, "garbage")
		if res := runEmber(sys, "down"); res.code != 1 || !strings.Contains(res.stderr, "is not a pid file from ember up") {
			t.Errorf("down with a malformed pid file: exit %d\n%s", res.code, res.stderr)
		}
	})

	t.Run("up and down wait 10 s by default", func(t *testing.T) {
		if daemon.DefaultTimeout != 10*time.Second || NewSystem().DaemonTimeout != 0 {
			t.Errorf("default timeout %s, system %s; want 10s and the default", daemon.DefaultTimeout, NewSystem().DaemonTimeout)
		}
	})
}
