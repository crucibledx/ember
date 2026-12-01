//go:build e2e

package commands_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRunValidatesTheRenderedConfig(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	if res := ember.RunEnv(t, home, env, "setup", "--endpoint", "https://otlp.example.com"); res.ExitCode != 0 {
		t.Fatalf("setup: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "run", "validate"); res.ExitCode != 0 {
		t.Errorf("run validate: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "run", "validate", "--mode", "nope"); res.ExitCode != 1 || !strings.Contains(res.Stderr, `mode: "nope" is not one of agent, gateway`) {
		t.Errorf("run validate --mode nope: exit %d, want 1 naming mode\n%s", res.ExitCode, res.Stderr)
	}
}

func TestRunRefusesAnOpenGatewayWithoutTokenAndTLS(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	config := "mode: gateway\nlisten: {grpc: 0.0.0.0:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n" +
		"export: {endpoint: https://otlp.example.com}\nprivacy: {human_identity: off}\n"
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), config)
	res := ember.RunEnv(t, home, env, "run")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "listen.grpc: 0.0.0.0:0 is reachable from other machines, so the gateway needs gateway.token and gateway.tls") {
		t.Errorf("run: exit %d, want 1 naming listen.grpc and the fix\n%s", res.ExitCode, res.Stderr)
	}
}
