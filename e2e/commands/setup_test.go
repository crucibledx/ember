//go:build e2e

package commands_test

import (
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// setupHome is a temp home with Droid's directory and a config whose listen address is free, so setup never probes
// the machine's default ports, and whose export endpoint is set, so setup runs the same on Windows, which has no local
// stack to default to. PATH is an empty directory, so no real harness binary runs.
func setupHome(t *testing.T, listen string) (string, []string) {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{filepath.Join(home, ".factory"), filepath.Join(home, ".ember"), filepath.Join(home, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := "listen: {grpc: 127.0.0.1:0, http: " + listen + ", status: 127.0.0.1:0}\nexport: {endpoint: https://otlp.example.com}\n"
	if err := os.WriteFile(filepath.Join(home, ".ember", "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, []string{"PATH=" + filepath.Join(home, "bin")}
}

func TestSetupDryRunApplyUndo(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	// A profile --profile edits on this OS.
	zshrc := filepath.Join(home, ".zshrc")
	if runtime.GOOS == "windows" {
		zshrc = filepath.Join(home, "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")
		if err := os.MkdirAll(filepath.Dir(zshrc), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(zshrc, []byte("# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, home)
	dry := ember.RunEnv(t, home, env, "setup", "--dry-run", "--profile")
	if dry.ExitCode != 0 || !strings.Contains(dry.Stdout, "droid: detected") || !strings.Contains(dry.Stdout, "nothing is written") {
		t.Fatalf("setup --dry-run: exit %d\n%s%s", dry.ExitCode, dry.Stdout, dry.Stderr)
	}
	if after := tree(t, home); !maps.Equal(after, before) {
		t.Fatalf("--dry-run changed the home directory:\nbefore %v\nafter  %v", before, after)
	}
	res := ember.RunEnv(t, home, env, "setup", "--profile")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "2. Start Ember: ember up") {
		t.Fatalf("setup: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	backups, err := filepath.Glob(filepath.Join(home, ".ember", "backups", "*", "manifest.json"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("want one backup manifest, got %v (err %v)", backups, err)
	}
	if res := ember.RunEnv(t, home, env, "setup", "--profile"); res.ExitCode != 0 || !strings.Contains(res.Stdout, "Nothing to change") {
		t.Errorf("rerun: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	edited, err := os.ReadFile(zshrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zshrc, append(edited, "# edited after setup\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := ember.RunEnv(t, home, env, "setup", "--undo")
	if refused.ExitCode != 2 || !strings.Contains(refused.Stdout, filepath.Dir(backups[0])) {
		t.Fatalf("undo of an edited file: exit %d, want 2 naming the backup\n%s%s", refused.ExitCode, refused.Stdout, refused.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "setup", "--undo", "--force"); res.ExitCode != 0 {
		t.Fatalf("undo --force: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if got, err := os.ReadFile(zshrc); err != nil || string(got) != "# mine\n" {
		t.Errorf("%s after undo = %q (err %v)", zshrc, got, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".ember", "env.sh")); !os.IsNotExist(err) {
		t.Errorf("undo left env.sh (err %v)", err)
	}
}

func TestSetupExistingEndpointExitsTwo(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	env = append(env, "OTEL_TELEMETRY_ENDPOINT=https://otlp.corp.example")
	res := ember.RunEnv(t, home, env, "setup")
	for _, part := range []string{"OTEL_TELEMETRY_ENDPOINT", "https://otlp.corp.example", "--adopt-existing", "--force"} {
		if res.ExitCode != 2 || !strings.Contains(res.Stderr, part) {
			t.Fatalf("exit %d, want 2 naming %q\n%s", res.ExitCode, part, res.Stderr)
		}
	}
	if res := ember.RunEnv(t, home, env, "setup", "--adopt-existing"); res.ExitCode != 0 {
		t.Fatalf("--adopt-existing: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	config, err := os.ReadFile(filepath.Join(home, ".ember", "config.yaml"))
	if err != nil || !strings.Contains(string(config), "https://otlp.corp.example") {
		t.Errorf("config.yaml does not export to the adopted endpoint (err %v):\n%s", err, config)
	}
}

// tree maps every directory and file under dir to its mode and, for files, content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries[path] = info.Mode().String()
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entries[path] += " " + string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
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
