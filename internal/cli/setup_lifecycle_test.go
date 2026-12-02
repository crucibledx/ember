package cli

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/setup"
)

func TestSetupLifecycle(t *testing.T) {
	t.Run("writes with backups and a manifest, reruns clean", func(t *testing.T) {
		home := droidHome(t)
		daemonEnv := filepath.Join(home, filepath.FromSlash(".config/droid/daemon.env"))
		writeFile(t, daemonEnv, "# mine\n")
		ts := newTestSystem(t, home)
		if r := ts.run("--factory-app"); r.code != 0 {
			t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
		}
		envSh := readFile(t, filepath.Join(home, ".ember", "env.sh"))
		mustContain(t, "env.sh", envSh, "export OTEL_TELEMETRY_ENDPOINT='http://127.0.0.1:4318'", "export OTEL_TELEMETRY_FORMAT='genai'")
		mustContain(t, "daemon.env", readFile(t, daemonEnv), "# mine\n", "OTEL_TELEMETRY_ENDPOINT=http://127.0.0.1:4318\n")

		manifest := latestManifest(t, home)
		for _, f := range manifest.Files {
			if got := digestOf(t, f.Path); got != f.After {
				t.Errorf("manifest after_sha256 of %s = %s, file has %s", f.Path, f.After, got)
			}
			if f.Path != daemonEnv {
				continue
			}
			backup := filepath.Join(home, ".ember", "backups", "20261201T120000.000Z", f.Backup)
			if !f.Existed || f.Before != digestOfText("# mine\n") || readFile(t, backup) != "# mine\n" {
				t.Errorf("manifest entry for daemon.env = %+v, want existed with the original hash and copy", f)
			}
		}

		if r := ts.run("--factory-app"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun: exit %d, want nothing to change\n%s", r.code, r.stdout)
		}
	})

	t.Run("an existing endpoint exits 2 naming file, key, values and --force; --force overwrites", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://otlp.corp.example"
		r := ts.run()
		if r.code != 2 {
			t.Fatalf("exit %d, want 2\n%s", r.code, r.stderr)
		}
		mustContain(t, "stderr", r.stderr, "environment variable OTEL_TELEMETRY_ENDPOINT", "key:     OTEL_TELEMETRY_ENDPOINT",
			"current: https://otlp.corp.example", "ember:   http://127.0.0.1:4318", "--force")
		if _, err := os.Stat(filepath.Join(home, ".ember")); !os.IsNotExist(err) {
			t.Errorf("a conflict wrote EMBER_HOME (err %v)", err)
		}
		if r := ts.run("--force"); r.code != 0 {
			t.Fatalf("--force: exit %d\n%s", r.code, r.stderr)
		}
		mustContain(t, "env.sh", readFile(t, filepath.Join(home, ".ember", "env.sh")), "OTEL_TELEMETRY_ENDPOINT='http://127.0.0.1:4318'")
	})

	t.Run("an existing endpoint in a harness file exits 2 naming the file", func(t *testing.T) {
		home := droidHome(t)
		var daemonEnv string
		for _, adapter := range harness.Adapters() {
			for _, c := range adapter.Setup(harness.Env{Home: home}, harness.SetupOptions{FactoryApp: true, ListenHTTP: "x"}) {
				if c.Target == harness.EnvFile && c.Exclusive {
					daemonEnv = c.Path
				}
			}
		}
		writeFile(t, daemonEnv, "OTEL_TELEMETRY_ENDPOINT=https://otlp.corp.example\n")
		ts := newTestSystem(t, home)
		before := snapshot(t, home)
		r := ts.run("--factory-app")
		if r.code != 2 {
			t.Fatalf("exit %d, want 2\n%s", r.code, r.stderr)
		}
		mustContain(t, "stderr", r.stderr, "conflict: "+daemonEnv, "key:     OTEL_TELEMETRY_ENDPOINT",
			"current: https://otlp.corp.example", "ember:   http://127.0.0.1:4318", "--force")
		if after := snapshot(t, home); !maps.Equal(after, before) {
			t.Errorf("a conflict changed the home directory:\nbefore %v\nafter  %v", before, after)
		}
	})

	t.Run("a taken listen port exits 2", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.taken = true
		r := ts.run()
		if r.code != 2 {
			t.Fatalf("exit %d, want 2\n%s", r.code, r.stderr)
		}
		mustContain(t, "stderr", r.stderr, filepath.Join(home, ".ember", "config.yaml"), "key:     listen.http",
			"127.0.0.1:4318 is in use", "create that file with listen: {http: 127.0.0.1:<free port>}", "--force")
	})

	t.Run("--stack writes the per-signal endpoints", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		if r := ts.run("--endpoint", "https://otlp.example.com"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		if r := ts.run("--stack"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		cfg := decodeConfig(t, filepath.Join(home, ".ember", "config.yaml"))
		e := cfg.Export
		if !cfg.Stack || e.Traces.Endpoint != "http://127.0.0.1:14317" || e.Traces.Protocol != "grpc" ||
			e.Metrics.Endpoint != "http://127.0.0.1:19090/api/v1/otlp/v1/metrics" || e.Metrics.Protocol != "http/protobuf" ||
			e.Logs.Endpoint != "http://127.0.0.1:13100/otlp/v1/logs" || e.Logs.Protocol != "http/protobuf" {
			t.Errorf("stack export = %+v", e)
		}
	})

	t.Run("JSON key order is kept", func(t *testing.T) {
		home := t.TempDir()
		settings := filepath.Join(home, ".fake", "settings.json")
		writeFile(t, settings, `{"zeta": 1, "telemetry": {"beta": true}, "alpha": "a&b"}`)
		ts := newTestSystem(t, home)
		ts.env["FAKE_INSTALLED"] = "1"
		if r := ts.run("--harness", "fake"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		got := readFile(t, settings)
		orderOf(t, got, `"zeta"`, `"telemetry"`, `"beta"`, `"content": "false"`, `"alpha": "a&b"`)
	})

	t.Run("--harness limits setup and rejects unknown names", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.env["FAKE_INSTALLED"] = "1"
		if r := ts.run("--harness", "fake"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		envSh := readFile(t, filepath.Join(home, ".ember", "env.sh"))
		if strings.Contains(envSh, "OTEL_TELEMETRY") || !strings.Contains(envSh, "FAKE_OTEL_ENDPOINT") {
			t.Errorf("env.sh with --harness fake:\n%s", envSh)
		}
		r := ts.run("--harness", "nope")
		if r.code != 1 || !strings.Contains(r.stderr, "--harness nope: unknown harness; known: droid, fake") {
			t.Errorf("unknown harness: exit %d\n%s", r.code, r.stderr)
		}
	})

	t.Run("a rerun after --force reports nothing to change", func(t *testing.T) {
		home := droidHome(t)
		writeFile(t, filepath.Join(home, ".zshrc"), "export OTEL_TELEMETRY_ENDPOINT=https://otlp.corp.example\n")
		ts := newTestSystem(t, home)
		ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://otlp.corp.example"
		if r := ts.run("--force"); r.code != 0 {
			t.Fatalf("--force: exit %d\n%s", r.code, r.stderr)
		}
		if r := ts.run(); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("a hand-edited config.yaml keeps its bytes when nothing changes", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		if r := ts.run("--endpoint", "https://otlp.example.com"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		configPath := filepath.Join(home, ".ember", "config.yaml")
		edited := "# exports to the team backend\n" + strings.Replace(readFile(t, configPath), "mode: agent", "mode: agent # or gateway", 1)
		writeFile(t, configPath, edited)
		if r := ts.run(); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if got := readFile(t, configPath); got != edited {
			t.Errorf("config.yaml rewritten:\n%s", got)
		}
	})

	t.Run("a readable export.env is made private", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no POSIX file modes")
		}
		home := droidHome(t)
		exportEnv := filepath.Join(home, ".ember", "export.env")
		writeFile(t, exportEnv, "EMBER_HASH_KEY=copied-from-another-machine\n")
		if err := os.Chmod(exportEnv, 0o644); err != nil {
			t.Fatal(err)
		}
		ts := newTestSystem(t, home)
		if r := ts.run(); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		if info, err := os.Stat(exportEnv); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("export.env mode %v (err %v), want 0600", info.Mode(), err)
		}
		mustContain(t, "export.env", readFile(t, exportEnv), "EMBER_HASH_KEY=copied-from-another-machine\n")
	})

	t.Run("an edited file keeps its mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no POSIX file modes")
		}
		home := droidHome(t)
		configPath := filepath.Join(home, ".ember", "config.yaml")
		writeFile(t, configPath, "listen: {http: 127.0.0.1:4318}\n")
		if err := os.Chmod(configPath, 0o664); err != nil {
			t.Fatal(err)
		}
		ts := newTestSystem(t, home)
		if r := ts.run("--endpoint", "https://otlp.example.com"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0o664 {
			t.Errorf("config.yaml mode %v (err %v), want 0664", info.Mode(), err)
		}
		if r := ts.run("--endpoint", "https://otlp.example.com"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun: exit %d\n%s", r.code, r.stdout)
		}
	})

	t.Run("on Windows the next step sources env.ps1", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.OS = "windows"
		r := ts.run("--endpoint", "https://otlp.example.com")
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		mustContain(t, "next steps", r.stdout, "run . '"+filepath.Join(home, ".ember", "env.ps1")+"' in each shell")
		if _, step, _ := strings.Cut(r.stdout, "1. Restart:"); strings.Contains(step, "env.sh") || strings.Contains(step, "env.fish") {
			t.Errorf("windows next steps name a POSIX script:\n%s", r.stdout)
		}
	})

	t.Run("--factory-app prints the adapter's restart note", func(t *testing.T) {
		home := t.TempDir()
		ts := newTestSystem(t, home)
		ts.env["FAKE_INSTALLED"] = "1"
		r := ts.run("--harness", "fake", "--factory-app")
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		mustContain(t, "next steps", r.stdout, "restart the fake daemon")
	})

	t.Run("--endpoint and --stack together exit 1", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		before := snapshot(t, home)
		if r := ts.run("--endpoint", "https://otlp.example.com", "--stack"); r.code != 1 || !strings.Contains(r.stderr, "none of the others can be") {
			t.Errorf("exit %d\n%s", r.code, r.stderr)
		}
		if after := snapshot(t, home); !maps.Equal(after, before) {
			t.Errorf("a rejected command changed the home directory")
		}
	})

	t.Run("bad destinations exit 1 naming the flag", func(t *testing.T) {
		ts := newTestSystem(t, droidHome(t))
		if r := ts.run("--endpoint", "otlp.example.com"); r.code != 1 || !strings.Contains(r.stderr, "--endpoint") {
			t.Errorf("bad URL: exit %d\n%s", r.code, r.stderr)
		}
		ts.OS = "windows"
		if r := ts.run(); r.code != 1 || !strings.Contains(r.stderr, "pass --endpoint URL") {
			t.Errorf("windows without a destination: exit %d\n%s", r.code, r.stderr)
		}
	})
}

func latestManifest(t *testing.T, home string) setup.Manifest {
	t.Helper()
	dir := filepath.Join(home, ".ember", "backups", "20261201T120000.000Z")
	var manifest setup.Manifest
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "manifest.json"))), &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func digestOf(t *testing.T, path string) string {
	t.Helper()
	return digestOfText(readFile(t, path))
}
