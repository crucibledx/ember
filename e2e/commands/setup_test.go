//go:build e2e

package commands_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupHome is a temp home with Droid's directory and a config whose listen address is free, so setup never probes
// the machine's default ports. PATH is an empty directory, so no real harness binary runs.
func setupHome(t *testing.T, listen string) (string, []string) {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{filepath.Join(home, ".factory"), filepath.Join(home, ".ember"), filepath.Join(home, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := "listen: {grpc: 127.0.0.1:0, http: " + listen + ", status: 127.0.0.1:0}\n"
	if err := os.WriteFile(filepath.Join(home, ".ember", "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, []string{"PATH=" + filepath.Join(home, "bin")}
}

func TestSetupDryRunApplyUndo(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	dry := ember.RunEnv(t, home, env, "setup", "--dry-run")
	if dry.ExitCode != 0 || !strings.Contains(dry.Stdout, "droid: detected") || !strings.Contains(dry.Stdout, "nothing is written") {
		t.Fatalf("setup --dry-run: exit %d\n%s%s", dry.ExitCode, dry.Stdout, dry.Stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".ember", "env.sh")); !os.IsNotExist(err) {
		t.Fatalf("--dry-run wrote env.sh (err %v)", err)
	}
	res := ember.RunEnv(t, home, env, "setup")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "2. Start Ember: ember up") {
		t.Fatalf("setup: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "setup"); res.ExitCode != 0 || !strings.Contains(res.Stdout, "Nothing to change") {
		t.Errorf("rerun: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "setup", "--undo"); res.ExitCode != 0 {
		t.Fatalf("undo: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".ember", "env.sh")); !os.IsNotExist(err) {
		t.Errorf("undo left env.sh (err %v)", err)
	}
}

func TestSetupTakenPortExitsTwo(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	home, env := setupHome(t, listener.Addr().String())
	res := ember.RunEnv(t, home, env, "setup")
	if res.ExitCode != 2 || !strings.Contains(res.Stderr, "listen.http") || !strings.Contains(res.Stderr, "nothing was written") {
		t.Errorf("setup with a taken port: exit %d, want 2 naming listen.http\n%s", res.ExitCode, res.Stderr)
	}
}

func TestSetupBadEndpointExitsOne(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	res := ember.RunEnv(t, home, env, "setup", "--endpoint", "not a url")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "--endpoint") {
		t.Errorf("exit %d, want 1 naming --endpoint\n%s", res.ExitCode, res.Stderr)
	}
}
