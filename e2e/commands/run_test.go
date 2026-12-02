//go:build e2e

package commands_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validConfig = `receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:4318
processors:
  batch:
exporters:
  debug:
service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [debug]
`

func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "collector.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunValidate(t *testing.T) {
	home := t.TempDir()
	res := ember.Run(t, home, "run", "validate", "--config", writeConfig(t, home, validConfig))
	if res.ExitCode != 0 {
		t.Errorf("ember run validate: exit %d\nstderr: %s", res.ExitCode, res.Stderr)
	}
}

func TestRunValidateRejectsUnknownComponent(t *testing.T) {
	home := t.TempDir()
	config := strings.ReplaceAll(validConfig, "debug", "nonexistent")
	res := ember.Run(t, home, "run", "validate", "--config", writeConfig(t, home, config))
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "nonexistent") {
		t.Errorf("ember run validate with an unknown exporter: exit %d, want 1 naming it\nstderr: %s", res.ExitCode, res.Stderr)
	}
}

func TestRunValidatesTheRenderedConfig(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	if res := ember.RunEnv(t, home, env, "setup", "--endpoint", "https://otlp.example.com"); res.ExitCode != 0 {
		t.Fatalf("setup: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "run", "validate"); res.ExitCode != 0 {
		t.Errorf("run validate: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "run", "validate", "--mode", "nope"); res.ExitCode != 1 || !strings.Contains(res.Stderr, `--mode: "nope" is not one of agent, gateway`) {
		t.Errorf("run validate --mode nope: exit %d, want 1 naming mode\n%s", res.ExitCode, res.Stderr)
	}
}

func TestRunRenderedConfigTurnsInternalMetricsOff(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	// Port 9 (discard) on loopback: nothing leaves the machine.
	if res := ember.RunEnv(t, home, env, "setup", "--endpoint", "http://127.0.0.1:9"); res.ExitCode != 0 {
		t.Fatalf("setup: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	run := ember.Start(t, home, "run")
	run.WaitFor(t, "Everything is ready", 30*time.Second)
	if !strings.Contains(run.Stderr(), "Internal metrics telemetry disabled") {
		t.Errorf("the rendered config did not turn internal metrics off\nstderr: %s", run.Stderr())
	}
}

func TestRunKeepsSessionStateInEmberHome(t *testing.T) {
	// Port 9 (discard) on loopback: nothing leaves the machine.
	config := "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n" +
		"export: {endpoint: http://127.0.0.1:9}\nprivacy: {human_identity: off}\n"
	for name, custom := range map[string]bool{"default": false, "EMBER_HOME": true} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			emberHome, env := filepath.Join(home, ".ember"), []string(nil)
			if custom {
				emberHome = filepath.Join(home, "custom")
				env = []string{"EMBER_HOME=" + emberHome}
			}
			if err := os.MkdirAll(emberHome, 0o700); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(emberHome, "config.yaml"), config)
			run := ember.StartEnv(t, home, env, "run")
			run.WaitFor(t, "Everything is ready", 30*time.Second)
			state := filepath.Join(emberHome, "state", "sessions.json")
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				if _, err := os.Stat(state); err == nil {
					break
				} else if time.Now().After(deadline) {
					t.Fatalf("%s: %v\nstderr: %s", state, err, run.Stderr())
				}
			}
			if _, err := os.Stat(filepath.Join(home, "state")); err == nil {
				t.Errorf("ember run wrote session state under the user's home, not EMBER_HOME")
			}
		})
	}
}

func TestRunRefusesAnOpenGatewayWithoutTokenAndTLS(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	config := "mode: gateway\nlisten: {grpc: 0.0.0.0:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n" +
		"export: {endpoint: https://otlp.example.com}\nprivacy: {human_identity: off}\n"
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), config)
	res := ember.RunEnv(t, home, env, "run")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, `listen.grpc: "0.0.0.0:0" is reachable from other machines, so the gateway needs gateway.token and gateway.tls`) {
		t.Errorf("run: exit %d, want 1 naming listen.grpc and the fix\n%s", res.ExitCode, res.Stderr)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// otlpConfig receives OTLP on port and prints it; telemetry is inserted under service.
func otlpConfig(port int, telemetry string) string {
	return fmt.Sprintf(`receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:%d
exporters:
  debug:
service:
%s  pipelines:
    traces:
      receivers: [otlp]
      exporters: [debug]
`, port, telemetry)
}

// metricsTelemetry is the collector's standard setting that serves its own metrics for Prometheus on port.
func metricsTelemetry(port int) string {
	return fmt.Sprintf(`  telemetry:
    metrics:
      level: normal
      readers:
        - pull:
            exporter:
              prometheus:
                host: 127.0.0.1
                port: %d
`, port)
}

// Upstream, the collector serves its own metrics on localhost:8888 unless configured otherwise, so a second
// collector on the machine stopped ember from starting. Ember turns them off unless the config asks for them.
func TestRunInstancesSideBySide(t *testing.T) {
	if held, err := net.Listen("tcp", "localhost:8888"); err == nil {
		t.Cleanup(func() { _ = held.Close() })
	} else if conn, dialErr := net.Dial("tcp", "localhost:8888"); dialErr == nil {
		_ = conn.Close()
	} else {
		t.Fatalf("localhost:8888 is neither free (%v) nor in use (%v)", err, dialErr)
	}
	metricsPort := freePort(t)
	quietHome, exposedHome := t.TempDir(), t.TempDir()
	quiet := ember.Start(t, quietHome, "run", "--config", writeConfig(t, quietHome, otlpConfig(freePort(t), "")))
	exposed := ember.Start(t, exposedHome, "run", "--config",
		writeConfig(t, exposedHome, otlpConfig(freePort(t), metricsTelemetry(metricsPort))))
	quiet.WaitFor(t, "Everything is ready", 30*time.Second)
	exposed.WaitFor(t, "Everything is ready", 30*time.Second)
	if !strings.Contains(quiet.Stderr(), "Internal metrics telemetry disabled") {
		t.Errorf("default config did not turn internal metrics off\nstderr: %s", quiet.Stderr())
	}

	client := http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", metricsPort))
	if err != nil {
		t.Fatalf("internal metrics endpoint: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "otelcol_process_uptime") {
		t.Errorf("internal metrics endpoint: status %d, err %v, want collector metrics\nbody: %.500s", resp.StatusCode, err, body)
	}

	conflictHome := t.TempDir()
	conflict := ember.Start(t, conflictHome, "run", "--config",
		writeConfig(t, conflictHome, otlpConfig(freePort(t), metricsTelemetry(metricsPort))))
	if code := conflict.Wait(t, 30*time.Second); code != 1 || !strings.Contains(conflict.Stderr(), "failed to create meter provider") {
		t.Errorf("explicit metrics address already in use: exit %d, want 1 naming the meter provider\nstderr: %s", code, conflict.Stderr())
	}
}
