//go:build e2e

package commands_test

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDownWithNothingRunning(t *testing.T) {
	home := t.TempDir()
	if res := ember.Run(t, home, "down"); res.ExitCode != 0 || res.Stdout != "Ember is not running.\n" {
		t.Errorf("down: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestUpWithoutConfig(t *testing.T) {
	home := t.TempDir()
	if res := ember.Run(t, home, "up"); res.ExitCode != 1 || !strings.Contains(res.Stderr, "does not exist; run ember setup") {
		t.Errorf("up: exit %d, want 1 naming setup\n%s", res.ExitCode, res.Stderr)
	}
}

// statusOf fetches /status from addr and decodes it.
func statusOf(t *testing.T, addr string) map[string]any {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + addr + "/status")
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var status map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /status: status %d, decode error %v", resp.StatusCode, err)
	}
	return status
}

// unknownRunSpan is one Droid span (service.name cli) of a session no session file describes.
func unknownRunSpan() string {
	now := time.Now().UnixNano()
	return fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"cli"}}]},
"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"invoke_agent droid",
"kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"session.id","value":{"stringValue":"unknown-run"}}]}]}]}]}`,
		now, now+int64(time.Millisecond))
}

func TestUpStatusDown(t *testing.T) {
	httpAddr, statusAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t)), fmt.Sprintf("127.0.0.1:%d", freePort(t))
	home, env := setupHome(t, httpAddr)
	// Port 9 (discard) on loopback: nothing leaves the machine.
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"),
		"listen: {grpc: 127.0.0.1:0, http: "+httpAddr+", status: "+statusAddr+"}\nexport: {endpoint: http://127.0.0.1:9}\n")
	if res := ember.RunEnv(t, home, env, "setup", "--endpoint", "http://127.0.0.1:9"); res.ExitCode != 0 {
		t.Fatalf("setup: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	// A relative ca_file resolves from the directory up runs in, as it does for ember run; the exporter reads it at start.
	ca := httptest.NewTLSServer(http.NotFoundHandler())
	ca.Close()
	if err := os.MkdirAll(filepath.Join(home, "certs"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(home, "certs", "ca.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw})))
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: 127.0.0.1:0, http: "+httpAddr+", status: "+statusAddr+
		"}\nexport: {endpoint: http://127.0.0.1:9, tls: {ca_file: certs/ca.pem}}\n")
	pidFile := filepath.Join(home, ".ember", "run", "ember.pid")
	t.Cleanup(func() {
		// Only if down failed: the pid file in this test's home names the Ember this test started.
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.SplitN(string(data), "\n", 2)[0]); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	// A relative EMBER_HOME names the same directory from the test's working directory, home.
	res := ember.RunEnv(t, home, append(env, "EMBER_HOME=.ember"), "up")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "Ember is running (pid ") {
		t.Fatalf("up: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if again := ember.RunEnv(t, home, env, "up"); again.ExitCode != 0 || !strings.Contains(again.Stdout, "Ember is already running") {
		t.Errorf("second up: exit %d, want 0 saying it already runs\n%s%s", again.ExitCode, again.Stdout, again.Stderr)
	}
	status := statusOf(t, statusAddr)
	for _, key := range []string{"version", "mode", "pid", "user", "uptime_s", "hash_key_id", "hash_key_mismatch", "harnesses", "unresolved", "dropped"} {
		if _, ok := status[key]; !ok {
			t.Errorf("/status has no %q: %v", key, status)
		}
	}
	if want := fmt.Sprintf("(pid %v)", status["pid"]); !strings.Contains(res.Stdout, want) {
		t.Errorf("up printed %q, /status says pid %v", res.Stdout, status["pid"])
	}

	resp, err := http.Post("http://"+httpAddr+"/v1/traces", "application/json", strings.NewReader(unknownRunSpan()))
	if err != nil {
		t.Fatalf("send a span: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("send a span: status %d", resp.StatusCode)
	}
	deadline := time.Now().Add(30 * time.Second)
	for status["unresolved"] != float64(1) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		status = statusOf(t, statusAddr)
	}
	if status["unresolved"] != float64(1) {
		t.Errorf("/status unresolved = %v after a span of an unknown run, want 1", status["unresolved"])
	}

	if down := ember.RunEnv(t, home, env, "down"); down.ExitCode != 0 || !strings.Contains(down.Stdout, "Stopped Ember (pid ") {
		t.Fatalf("down: exit %d\n%s%s", down.ExitCode, down.Stdout, down.Stderr)
	}
	if conn, err := net.DialTimeout("tcp", statusAddr, time.Second); err == nil {
		_ = conn.Close()
		t.Error("the status endpoint still answers after down")
	}
	if down := ember.RunEnv(t, home, env, "down"); down.ExitCode != 0 || down.Stdout != "Ember is not running.\n" {
		t.Errorf("second down: exit %d\n%s%s", down.ExitCode, down.Stdout, down.Stderr)
	}
}

// other starts a process that no ember command started and returns its pid and whether it has exited.
func other(t *testing.T) (int, func() bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), sleepEnv+"=1")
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
		case <-time.After(300 * time.Millisecond):
			return false
		}
	}
}

// writeOldPIDFile writes home's pid file dated an hour ago, so no ember up could still be starting it.
func writeOldPIDFile(t *testing.T, home string, pid int, addr string) string {
	t.Helper()
	pidFile := filepath.Join(home, ".ember", "run", "ember.pid")
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, pidFile, fmt.Sprintf("%d\n%s\n", pid, addr))
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(pidFile, old, old); err != nil {
		t.Fatal(err)
	}
	return pidFile
}

// A pid file can outlive the Ember that wrote it, and the pid can be reused; down must not stop that process.
func TestDownRefusesAProcessItDidNotStart(t *testing.T) {
	home := t.TempDir()
	pid, exited := other(t)
	// Accepts connections but never answers, as a busy or unrelated program might.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	pidFile := writeOldPIDFile(t, home, pid, l.Addr().String())

	res := ember.Run(t, home, "down")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "not stopping it") {
		t.Errorf("down: exit %d, want 1 refusing\n%s", res.ExitCode, res.Stderr)
	}
	if exited() {
		t.Fatal("down stopped a process ember up did not start")
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Errorf("down removed the pid file of a running process: %v", err)
	}
}

// After a reboot the pid file names a pid that may now be another program, and nothing listens on its address.
func TestDownRemovesAStalePIDFileWithoutStopping(t *testing.T) {
	home := t.TempDir()
	pid, exited := other(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := l.Addr().String()
	_ = l.Close()
	pidFile := writeOldPIDFile(t, home, pid, refused)

	res := ember.Run(t, home, "down")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "removed the stale pid file of pid") {
		t.Errorf("down: exit %d, want 0 removing the pid file\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if exited() {
		t.Fatal("down stopped the pid of a stale pid file")
	}
	if _, err := os.Stat(pidFile); err == nil {
		t.Error("down kept the stale pid file")
	}
}
