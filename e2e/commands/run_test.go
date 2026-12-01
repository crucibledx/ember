//go:build e2e

package commands_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
