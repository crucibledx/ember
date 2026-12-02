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
// the given fakeRun mode. What up started is killed when the test ends.
func upHome(t *testing.T, mode string) (System, string, string) {
	t.Helper()
	home := t.TempDir()
	emberHome := filepath.Join(home, ".ember")
	status := freeAddr(t)
	writeUpConfig(t, emberHome, status)
	t.Setenv("EMBER_HOME", emberHome)
	t.Setenv(fakeRunEnv, mode)
	sys := System{
		OS: runtime.GOOS, UserHomeDir: func() (string, error) { return home, nil },
		Getenv: os.Getenv, LookupEnv: os.LookupEnv,
		Setenv:     func(key, value string) error { t.Setenv(key, value); return nil },
		Files:      osFiles{},
		Executable: os.Executable, DaemonTimeout: 5 * time.Second,
	}
	t.Cleanup(func() { stopConfirmed(emberHome) })
	return sys, emberHome, status
}

func writeUpConfig(t *testing.T, emberHome, status string) {
	t.Helper()
	writeFile(t, filepath.Join(emberHome, "config.yaml"), fmt.Sprintf("listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: %q}\n"+
		"export: {endpoint: https://otlp.example.com}\nprivacy: {human_identity: off}\n", status))
}

// stopConfirmed kills the pid in the pid file only when the status address recorded with it reports that pid, so the
// cleanup never kills a process that a test did not start.
func stopConfirmed(emberHome string) {
	data, err := os.ReadFile(daemon.PathsIn(emberHome).PID)
	fields := strings.Fields(string(data))
	if err != nil || len(fields) != 2 {
		return
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil {
		return
	}
	if st, err := daemon.FetchStatus(context.Background(), fields[1]); err == nil && st.PID == pid {
		killProcess(pid)
	}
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

// hangingAddr is an address that accepts connections but never answers them.
func hangingAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().String()
}

func pidInFile(emberHome string) (int, bool) {
	data, err := os.ReadFile(daemon.PathsIn(emberHome).PID)
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, false
	}
	pid, err := strconv.Atoi(fields[0])
	return pid, err == nil
}

// writeOldPIDFile writes a pid file dated an hour ago, older than any up could still be starting.
func writeOldPIDFile(t *testing.T, path, content string) {
	t.Helper()
	writeFile(t, path, content)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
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

func noFile(t *testing.T, path, why string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Errorf("%s exists: %s", path, why)
	}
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
		if log := readFile(t, daemon.PathsIn(emberHome).Log); !strings.Contains(log, "fake run: starting with args run\n") {
			t.Errorf("log lacks the run's output: %q", log)
		}
	})

	t.Run("up resolves a listen.status reference and passes --rescan on", func(t *testing.T) {
		sys, emberHome, _ := upHome(t, "serve")
		status := freeAddr(t)
		t.Setenv("EMBER_TEST_STATUS", status)
		writeUpConfig(t, emberHome, "${env:EMBER_TEST_STATUS}")
		res := runEmber(sys, "up", "--rescan", "24h")
		if res.code != 0 || !strings.Contains(res.stdout, "Status: http://"+status+"/status") {
			t.Fatalf("up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if got := readFile(t, daemon.PathsIn(emberHome).PID); !strings.HasSuffix(got, "\n"+status+"\n") {
			t.Errorf("pid file %q does not record %s", got, status)
		}
		if log := readFile(t, daemon.PathsIn(emberHome).Log); !strings.Contains(log, "fake run: starting with args run --rescan 24h0m0s\n") {
			t.Errorf("the run did not get --rescan 24h0m0s: %q", log)
		}
		if res := runEmber(sys, "down"); res.code != 0 || !strings.HasPrefix(res.stdout, "Stopped Ember") {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("up refuses a negative --rescan as run does", func(t *testing.T) {
		sys, emberHome, _ := upHome(t, "serve")
		if res := runEmber(sys, "up", "--rescan", "-1h"); res.code != 1 || !strings.Contains(res.stderr, "--rescan: must not be negative") {
			t.Errorf("up: exit %d\n%s", res.code, res.stderr)
		}
		noFile(t, daemon.PathsIn(emberHome).Log, "up started a run")
	})

	t.Run("up exits 1 with the log tail when /status does not answer in time", func(t *testing.T) {
		sys, emberHome, status := upHome(t, "silent")
		sys.DaemonTimeout = time.Second
		res := runEmber(sys, "up")
		want := fmt.Sprintf("ember run did not answer on http://%s/status within 1s; stopped it", status)
		if res.code != 1 || !strings.Contains(res.stderr, want) || !strings.Contains(res.stderr, "fake run: starting") {
			t.Errorf("up: exit %d, want 1 with %q and the log tail\n%s", res.code, want, res.stderr)
		}
		noFile(t, daemon.PathsIn(emberHome).PID, "a failed up left the pid file")
	})

	t.Run("up exits 1 at once when ember run exits", func(t *testing.T) {
		sys, _, _ := upHome(t, "fail")
		start := time.Now()
		res := runEmber(sys, "up")
		if res.code != 1 || !strings.Contains(res.stderr, "ember run exited before answering") || !strings.Contains(res.stderr, "fake run: cannot listen") {
			t.Errorf("up: exit %d, want 1 with the log tail\n%s", res.code, res.stderr)
		}
		if strings.Contains(res.stderr, "<nil>") {
			t.Errorf("up printed <nil>:\n%s", res.stderr)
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

	t.Run("up and down wait 10 s by default", func(t *testing.T) {
		if daemon.DefaultTimeout != 10*time.Second || NewSystem().DaemonTimeout != 0 {
			t.Errorf("default timeout %s, system %s; want 10s and the default", daemon.DefaultTimeout, NewSystem().DaemonTimeout)
		}
	})
}
