//go:build e2e

package commands_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/crucibledx/ember/internal/harness"
)

func TestSetupStackAndHarness(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	for _, adapter := range harness.Adapters() {
		res := ember.RunEnv(t, home, env, "setup", "--dry-run", "--harness", adapter.Name(), "--endpoint", "https://otlp.example.com")
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, adapter.Name()+": ") {
			t.Errorf("--harness %s: exit %d\n%s%s", adapter.Name(), res.ExitCode, res.Stdout, res.Stderr)
		}
	}
	if res := ember.RunEnv(t, home, env, "setup", "--harness", "nope"); res.ExitCode != 1 || !strings.Contains(res.Stderr, "unknown harness") {
		t.Errorf("--harness nope: exit %d, want 1\n%s", res.ExitCode, res.Stderr)
	}
	if runtime.GOOS == "windows" {
		t.Skip("the local stack is not supported on Windows")
	}
	if res := ember.RunEnv(t, home, env, "setup", "--endpoint", "https://otlp.example.com"); res.ExitCode != 0 {
		t.Fatalf("setup --endpoint: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if res := ember.RunEnv(t, home, env, "setup", "--stack"); res.ExitCode != 0 {
		t.Fatalf("setup --stack: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	config := readFile(t, filepath.Join(home, ".ember", "config.yaml"))
	for _, endpoint := range []string{"http://127.0.0.1:14317", "http://127.0.0.1:19090/api/v1/otlp/v1/metrics", "http://127.0.0.1:13100/otlp/v1/logs"} {
		if !strings.Contains(config, endpoint) {
			t.Errorf("config.yaml after --stack lacks %s:\n%s", endpoint, config)
		}
	}
}

func TestSetupProfileEditsEachShell(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	emberHome := filepath.Join(home, ".ember")
	writeTestFile(t, filepath.Join(home, ".bash_profile"), "# mine\n")
	if err := os.MkdirAll(filepath.Join(home, ".config", "fish"), 0o700); err != nil {
		t.Fatal(err)
	}
	if res := ember.RunEnv(t, home, env, "setup", "--profile", "--endpoint", "https://otlp.example.com"); res.ExitCode != 0 {
		t.Fatalf("setup --profile: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	want := map[string]string{
		".zshrc":        ". '" + filepath.Join(emberHome, "env.sh") + "'",
		".bash_profile": ". '" + filepath.Join(emberHome, "env.sh") + "'",
		filepath.Join(".config", "fish", "conf.d", "ember.fish"): "source '",
	}
	if runtime.GOOS == "windows" {
		want = map[string]string{
			filepath.Join("Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1"): ". '" + filepath.Join(emberHome, "env.ps1") + "'",
		}
	}
	for name, line := range want {
		if got := readFile(t, filepath.Join(home, name)); !strings.Contains(got, line) {
			t.Errorf("%s lacks %q:\n%s", name, line, got)
		}
	}
}

func TestSetupHashKeyInputs(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	exportEnv := filepath.Join(home, ".ember", "export.env")
	args := []string{"setup", "--endpoint", "https://otlp.example.com"}
	if res := ember.RunEnv(t, home, append(env, "EMBER_HASH_KEY=key-from-env"), args...); res.ExitCode != 0 {
		t.Fatalf("EMBER_HASH_KEY: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if got := readFile(t, exportEnv); !strings.Contains(got, "EMBER_HASH_KEY=key-from-env\n") {
		t.Errorf("export.env does not hold EMBER_HASH_KEY's key:\n%s", got)
	}
	if res := ember.RunEnv(t, home, env, args...); res.ExitCode != 0 || !strings.Contains(res.Stdout, "Nothing to change") {
		t.Errorf("rerun without a key: exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	keyFile := filepath.Join(home, "key.txt")
	writeTestFile(t, keyFile, "key-from-file\n")
	for name, extra := range map[string][]string{
		"EMBER_HASH_KEY":  append(env, "EMBER_HASH_KEY=other-key-from-env"),
		"--hash-key-file": env,
	} {
		res := ember.RunEnv(t, home, extra, append(args, "--hash-key-file", keyFile)...)
		if res.ExitCode != 2 || !strings.Contains(res.Stderr, "EMBER_HASH_KEY") || strings.Contains(res.Stdout+res.Stderr, "key-from-") {
			t.Errorf("a different key from %s: exit %d, want 2 naming EMBER_HASH_KEY without the key\n%s", name, res.ExitCode, res.Stderr)
		}
	}
	other, otherEnv := setupHome(t, "127.0.0.1:0")
	if res := ember.RunEnv(t, other, otherEnv, append(args, "--hash-key-file", keyFile)...); res.ExitCode != 0 {
		t.Fatalf("--hash-key-file: exit %d\n%s", res.ExitCode, res.Stderr)
	}
	if got := readFile(t, filepath.Join(other, ".ember", "export.env")); !strings.Contains(got, "EMBER_HASH_KEY=key-from-file\n") {
		t.Errorf("export.env does not hold --hash-key-file's key:\n%s", got)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
