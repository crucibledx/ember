package cli

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/privacy"
	"github.com/crucibledx/ember/internal/setup"
)

func TestSetupLifecycle(t *testing.T) {
	t.Run("writes with backups and a manifest, reruns clean, undoes", func(t *testing.T) {
		home := droidHome(t)
		bashrc := filepath.Join(home, ".bashrc")
		writeFile(t, bashrc, "alias ll='ls -l'\n")
		ts := newTestSystem(t, home)
		if r := ts.run("--profile", "--factory-app"); r.code != 0 {
			t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
		}
		envSh := readFile(t, filepath.Join(home, ".ember", "env.sh"))
		mustContain(t, "env.sh", envSh, "export OTEL_TELEMETRY_ENDPOINT='http://127.0.0.1:4318'", "export OTEL_TELEMETRY_FORMAT='genai'")
		daemonEnv := filepath.Join(home, filepath.FromSlash(".config/droid/daemon.env"))
		mustContain(t, "daemon.env", readFile(t, daemonEnv), "OTEL_TELEMETRY_ENDPOINT=http://127.0.0.1:4318\n")
		sourceLine := ". '" + filepath.Join(home, ".ember", "env.sh") + "' # ember setup"
		mustContain(t, ".bashrc", readFile(t, bashrc), "alias ll='ls -l'\n", sourceLine)
		mustContain(t, ".zshrc", readFile(t, filepath.Join(home, ".zshrc")), sourceLine)

		manifest := latestManifest(t, home)
		for _, f := range manifest.Files {
			if got := digestOf(t, f.Path); got != f.After {
				t.Errorf("manifest after_sha256 of %s = %s, file has %s", f.Path, f.After, got)
			}
			if f.Path == bashrc && (!f.Existed || f.Before != digestOfText("alias ll='ls -l'\n")) {
				t.Errorf("manifest entry for .bashrc = %+v, want existed with the original hash", f)
			}
		}

		if r := ts.run("--profile", "--factory-app"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun: exit %d, want nothing to change\n%s", r.code, r.stdout)
		}
		if r := ts.run("--undo"); r.code != 0 {
			t.Fatalf("undo: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if got := readFile(t, bashrc); got != "alias ll='ls -l'\n" {
			t.Errorf(".bashrc after undo = %q", got)
		}
		for _, created := range []string{daemonEnv, filepath.Join(home, ".zshrc"), filepath.Join(home, ".ember", "config.yaml")} {
			if _, err := os.Stat(created); !os.IsNotExist(err) {
				t.Errorf("%s still exists after undo (err %v)", created, err)
			}
		}
		if r := ts.run("--undo"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to undo") {
			t.Errorf("second undo: exit %d\n%s", r.code, r.stdout)
		}
	})

	t.Run("an existing endpoint exits 2 naming file, key, values and both options; --force overwrites", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://otlp.corp.example"
		r := ts.run()
		if r.code != 2 {
			t.Fatalf("exit %d, want 2\n%s", r.code, r.stderr)
		}
		mustContain(t, "stderr", r.stderr, "environment variable OTEL_TELEMETRY_ENDPOINT", "key:     OTEL_TELEMETRY_ENDPOINT",
			"current: https://otlp.corp.example", "ember:   http://127.0.0.1:4318", "--adopt-existing", "--force")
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
			"current: https://otlp.corp.example", "ember:   http://127.0.0.1:4318", "--adopt-existing", "--force")
		if after := snapshot(t, home); !maps.Equal(after, before) {
			t.Errorf("a conflict changed the home directory:\nbefore %v\nafter  %v", before, after)
		}
	})

	t.Run("--adopt-existing with a real harness exports to its endpoint and points it at Ember", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://otlp.corp.example"
		if r := ts.run("--adopt-existing"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		cfg := decodeConfig(t, filepath.Join(home, ".ember", "config.yaml"))
		if cfg.Stack || cfg.Export.Endpoint != "https://otlp.corp.example" || cfg.Export.Protocol != "http/protobuf" {
			t.Errorf("export = %+v, stack %v", cfg.Export, cfg.Stack)
		}
		mustContain(t, "env.sh", readFile(t, filepath.Join(home, ".ember", "env.sh")), "export OTEL_TELEMETRY_ENDPOINT='http://127.0.0.1:4318'")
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

	t.Run("--adopt-existing moves the endpoint to export and its headers to export.env", func(t *testing.T) {
		home := t.TempDir()
		ts := newTestSystem(t, home)
		ts.env["FAKE_INSTALLED"] = "1"
		ts.env["FAKE_OTEL_ENDPOINT"] = "https://otlp.corp.example:4317"
		ts.env["FAKE_OTEL_HEADERS"] = "Authorization=Bearer%20planted-secret"
		ts.env["FAKE_OTEL_PROTOCOL"] = "grpc"
		if r := ts.run("--harness", "fake", "--adopt-existing"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		configPath := filepath.Join(home, ".ember", "config.yaml")
		cfg := decodeConfig(t, configPath)
		if cfg.Stack || cfg.Export.Endpoint != "https://otlp.corp.example:4317" || cfg.Export.Protocol != "grpc" ||
			cfg.Export.Headers["Authorization"] != "${env:EMBER_EXPORT_AUTHORIZATION}" {
			t.Errorf("export = %+v, stack %v", cfg.Export, cfg.Stack)
		}
		if strings.Contains(readFile(t, configPath), "planted-secret") {
			t.Error("config.yaml holds the header secret")
		}
		exportEnv := filepath.Join(home, ".ember", "export.env")
		mustContain(t, "export.env", readFile(t, exportEnv), "EMBER_EXPORT_AUTHORIZATION=Bearer planted-secret\n")
		if info, err := os.Stat(exportEnv); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("export.env mode: %v %v, want 0600", info.Mode(), err)
		}
		if r := ts.run("--harness", "fake"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun with the adopted value still in the environment: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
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

	t.Run("--undo restores unchanged files and refuses edited ones naming the backup", func(t *testing.T) {
		home := droidHome(t)
		bashrc := filepath.Join(home, ".bashrc")
		writeFile(t, bashrc, "# mine\n")
		ts := newTestSystem(t, home)
		if r := ts.run("--profile"); r.code != 0 {
			t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
		}
		writeFile(t, bashrc, readFile(t, bashrc)+"# edited after setup\n")
		r := ts.run("--undo")
		backup := filepath.Join(home, ".ember", "backups", "20261201T120000.000Z")
		if r.code != 2 {
			t.Fatalf("undo: exit %d, want 2\n%s", r.code, r.stdout)
		}
		mustContain(t, "undo output", r.stdout, bashrc+" (pre-setup copy: "+filepath.Join(backup, ""), "Restored")
		mustContain(t, ".bashrc", readFile(t, bashrc), "# edited after setup")
		if _, err := os.Stat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
			t.Errorf(".zshrc was not restored (err %v)", err)
		}
		if r := ts.run("--undo", "--force"); r.code != 0 {
			t.Fatalf("undo --force: exit %d\n%s", r.code, r.stdout)
		}
		if got := readFile(t, bashrc); got != "# mine\n" {
			t.Errorf(".bashrc after --undo --force = %q", got)
		}
	})

	t.Run("--undo --keep-edited keeps edited files and the next --undo goes on to older setups", func(t *testing.T) {
		home := droidHome(t)
		bashrc, zshrc := filepath.Join(home, ".bashrc"), filepath.Join(home, ".zshrc")
		writeFile(t, bashrc, "# mine\n")
		ts := newTestSystem(t, home)
		if r := ts.run(); r.code != 0 {
			t.Fatalf("first setup: exit %d\n%s", r.code, r.stderr)
		}
		ts.Now = func() time.Time { return setupNow.Add(time.Hour) }
		if r := ts.run("--profile"); r.code != 0 {
			t.Fatalf("second setup: exit %d\n%s", r.code, r.stderr)
		}
		edited := readFile(t, bashrc) + "# edited after setup\n"
		writeFile(t, bashrc, edited)
		for range 2 {
			r := ts.run("--undo")
			if r.code != 2 {
				t.Fatalf("undo: exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
			}
			mustContain(t, "undo error", r.stderr, "run ember setup --undo --keep-edited to keep them as they are and go on to older setups")
		}
		r := ts.run("--undo", "--keep-edited")
		if r.code != 0 {
			t.Fatalf("undo --keep-edited: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		backup := filepath.Join(home, ".ember", "backups", "20261201T130000.000Z")
		mustContain(t, "undo output", r.stdout, "Kept as they are, edited since setup", bashrc+" (pre-setup copy: "+backup)
		if got := readFile(t, bashrc); got != edited {
			t.Errorf(".bashrc after --keep-edited = %q, want it as edited", got)
		}
		if _, err := os.Stat(zshrc); !os.IsNotExist(err) {
			t.Errorf(".zshrc, unchanged since setup created it, was kept (err %v)", err)
		}
		if r := ts.run("--undo"); r.code != 0 || !strings.Contains(r.stdout, "20261201T120000.000Z") {
			t.Fatalf("undo of the first setup: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if _, err := os.Stat(filepath.Join(home, ".ember", "config.yaml")); !os.IsNotExist(err) {
			t.Errorf("config.yaml of the first setup still exists (err %v)", err)
		}
		if r := ts.run("--undo"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to undo") {
			t.Errorf("last undo: exit %d\n%s", r.code, r.stdout)
		}
	})
	t.Run("--undo restores a file's mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no POSIX file modes")
		}
		home := droidHome(t)
		bashrc := filepath.Join(home, ".bashrc")
		writeFile(t, bashrc, "# mine\n")
		if err := os.Chmod(bashrc, 0o664); err != nil {
			t.Fatal(err)
		}
		ts := newTestSystem(t, home)
		if r := ts.run("--profile"); r.code != 0 {
			t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
		}
		if info, err := os.Stat(bashrc); err != nil || info.Mode().Perm() != 0o664 {
			t.Errorf(".bashrc mode after setup %v (err %v), want 0664", info.Mode(), err)
		}
		if err := os.Chmod(bashrc, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := ts.run("--undo"); r.code != 0 {
			t.Fatalf("undo: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if info, err := os.Stat(bashrc); err != nil || info.Mode().Perm() != 0o664 || readFile(t, bashrc) != "# mine\n" {
			t.Errorf(".bashrc after undo: mode %v (err %v), want 0664 and the original content", info.Mode(), err)
		}
	})

	t.Run("--undo keeps removed files, refuses an edited created file and skips stray backup entries", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		if r := ts.run(); r.code != 0 {
			t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
		}
		envSh := filepath.Join(home, ".ember", "env.sh")
		writeFile(t, envSh, readFile(t, envSh)+"# mine\n")
		writeFile(t, filepath.Join(home, ".ember", "backups", ".DS_Store"), "")
		r := ts.run("--undo")
		if r.code != 2 {
			t.Fatalf("undo: exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
		}
		mustContain(t, "undo output", r.stdout, envSh+" (setup created it; delete it by hand)")
		exportEnv := filepath.Join(home, ".ember", "export.env")
		if _, err := os.Stat(exportEnv); !os.IsNotExist(err) {
			t.Errorf("export.env was kept (err %v)", err)
		}
		copyPath := filepath.Join(home, ".ember", "backups", "20261201T120000.000Z", "2.removed")
		mustContain(t, "undo output", r.stdout, exportEnv+" (removed; its content is kept in "+copyPath+")")
		mustContain(t, "kept copy", readFile(t, copyPath), "EMBER_HASH_KEY=")
		if r := ts.run("--undo", "--force"); r.code != 0 {
			t.Fatalf("undo --force: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if r := ts.run("--undo"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to undo") {
			t.Errorf("undo with only a stray entry left: exit %d\n%s%s", r.code, r.stdout, r.stderr)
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
		if r.code != 1 || !strings.Contains(r.stderr, "--harness nope: unknown harness; known: claude-code, droid, fake") {
			t.Errorf("unknown harness: exit %d\n%s", r.code, r.stderr)
		}
	})

	t.Run("--profile edits every shell's profile", func(t *testing.T) {
		for _, goos := range []string{"darwin", "linux", "windows"} {
			home := droidHome(t)
			writeFile(t, filepath.Join(home, ".bash_profile"), "")
			if err := os.MkdirAll(filepath.Join(home, ".config", "fish"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(home, ".config", "powershell"), 0o700); err != nil {
				t.Fatal(err)
			}
			ts := newTestSystem(t, home)
			ts.OS = goos
			r := ts.run("--profile", "--endpoint", "https://otlp.example.com")
			if r.code != 0 {
				t.Fatalf("%s: exit %d\n%s", goos, r.code, r.stderr)
			}
			emberHome := filepath.Join(home, ".ember")
			if goos == "windows" {
				mustContain(t, "windows next steps", r.stdout, "run . '"+filepath.Join(emberHome, "env.ps1")+"'")
			}
			want := map[string]string{
				filepath.Join("Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1"): ". '" + filepath.Join(emberHome, "env.ps1") + "' }",
			}
			absent := []string{".zshrc", filepath.Join(".config", "fish", "conf.d", "ember.fish"), filepath.Join("Documents", "PowerShell")}
			if goos != "windows" {
				want = map[string]string{
					".zshrc":        ". '" + filepath.Join(emberHome, "env.sh") + "'",
					".bash_profile": ". '" + filepath.Join(emberHome, "env.sh") + "'",
					filepath.Join(".config", "fish", "conf.d", "ember.fish"):                   "source '" + strings.ReplaceAll(filepath.Join(emberHome, "env.fish"), "\\", "\\\\") + "'",
					filepath.Join(".config", "powershell", "Microsoft.PowerShell_profile.ps1"): ". '" + filepath.Join(emberHome, "env.ps1") + "' }",
				}
				absent = []string{".bashrc"}
			}
			for name, line := range want {
				mustContain(t, goos+" "+name, readFile(t, filepath.Join(home, name)), line)
			}
			for _, name := range absent {
				if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
					t.Errorf("%s: %s was written (err %v)", goos, name, err)
				}
			}
		}
	})

	t.Run("hash key from EMBER_HASH_KEY or --hash-key-file, kept on rerun, conflict when different", func(t *testing.T) {
		home := droidHome(t)
		exportEnv := filepath.Join(home, ".ember", "export.env")
		ts := newTestSystem(t, home)
		ts.env["EMBER_HASH_KEY"] = "key-from-env"
		if r := ts.run(); r.code != 0 || !strings.Contains(r.stdout, privacy.KeyID("key-from-env")) {
			t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		mustContain(t, "export.env", readFile(t, exportEnv), "EMBER_HASH_KEY=key-from-env\n")
		delete(ts.env, "EMBER_HASH_KEY")
		if r := ts.run(); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
			t.Errorf("rerun without a key: exit %d\n%s", r.code, r.stdout)
		}
		keyFile := filepath.Join(home, "key.txt")
		writeFile(t, keyFile, "key-from-file\n")
		r := ts.run("--hash-key-file", keyFile)
		if r.code != 2 {
			t.Fatalf("different key: exit %d, want 2\n%s", r.code, r.stderr)
		}
		mustContain(t, "stderr", r.stderr, "key:     EMBER_HASH_KEY", "key id "+privacy.KeyID("key-from-env"), "key id "+privacy.KeyID("key-from-file"))
		if strings.Contains(r.stderr+r.stdout, "key-from-") {
			t.Error("output reveals a hash key")
		}
		ts.env["EMBER_HASH_KEY"] = "other-key-from-env"
		if r := ts.run(); r.code != 2 || !strings.Contains(r.stderr, "key id "+privacy.KeyID("other-key-from-env")) {
			t.Errorf("different EMBER_HASH_KEY: exit %d, want 2 naming its key id\n%s", r.code, r.stderr)
		}
		mustContain(t, "export.env", readFile(t, exportEnv), "EMBER_HASH_KEY=key-from-env\n")
		delete(ts.env, "EMBER_HASH_KEY")
		other := droidHome(t)
		writeFile(t, filepath.Join(other, "key.txt"), "key-from-file\n")
		ts = newTestSystem(t, other)
		if r := ts.run("--hash-key-file", filepath.Join(other, "key.txt")); r.code != 0 {
			t.Fatalf("--hash-key-file: exit %d\n%s", r.code, r.stderr)
		}
		mustContain(t, "export.env", readFile(t, filepath.Join(other, ".ember", "export.env")), "EMBER_HASH_KEY=key-from-file\n")
	})

	t.Run("EMBER_HASH_KEY wins over --hash-key-file; --force replaces a different persisted key", func(t *testing.T) {
		home := droidHome(t)
		exportEnv := filepath.Join(home, ".ember", "export.env")
		keyFile := filepath.Join(home, "key.txt")
		writeFile(t, keyFile, "key-from-file\n")
		ts := newTestSystem(t, home)
		ts.env["EMBER_HASH_KEY"] = "key-from-env"
		if r := ts.run("--hash-key-file", keyFile); r.code != 0 || !strings.Contains(r.stdout, privacy.KeyID("key-from-env")) {
			t.Fatalf("both sources: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		mustContain(t, "export.env", readFile(t, exportEnv), "EMBER_HASH_KEY=key-from-env\n")
		delete(ts.env, "EMBER_HASH_KEY")
		if r := ts.run("--hash-key-file", keyFile, "--force"); r.code != 0 || !strings.Contains(r.stdout, privacy.KeyID("key-from-file")) {
			t.Fatalf("--force with a different key: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		got := readFile(t, exportEnv)
		mustContain(t, "export.env", got, "EMBER_HASH_KEY=key-from-file\n")
		if strings.Contains(got, "key-from-env") {
			t.Errorf("export.env still holds the replaced key:\n%s", got)
		}
	})

	t.Run("PowerShell profiles come from each edition's $PROFILE", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		ts.OS = "windows"
		moved := filepath.Join(home, "OneDrive", "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1")
		ts.LookPath = func(name string) (string, error) {
			if name == "pwsh" {
				return name, nil
			}
			return "", errors.New(name + " not found")
		}
		ts.Command = func(_ context.Context, name string, _ ...string) (string, error) {
			if name == "pwsh" {
				return moved + "\r\n", nil
			}
			return "", errors.New("unexpected command " + name)
		}
		if r := ts.run("--profile", "--endpoint", "https://otlp.example.com"); r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		line := ". '" + filepath.Join(home, ".ember", "env.ps1") + "' }"
		mustContain(t, "pwsh profile", readFile(t, moved), line)
		mustContain(t, "Windows PowerShell profile", readFile(t, filepath.Join(home, "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")), line)
	})

	t.Run("a rerun after --force reports nothing to change", func(t *testing.T) {
		home := droidHome(t)
		writeFile(t, filepath.Join(home, ".zshrc"), "export OTEL_TELEMETRY_ENDPOINT=https://otlp.corp.example\n")
		ts := newTestSystem(t, home)
		ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://otlp.corp.example"
		if r := ts.run("--force", "--profile"); r.code != 0 {
			t.Fatalf("--force: exit %d\n%s", r.code, r.stderr)
		}
		if r := ts.run("--profile"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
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
		if r := ts.run("--undo"); r.code != 0 || !strings.Contains(r.stdout, exportEnv) {
			t.Fatalf("--undo: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if info, err := os.Stat(exportEnv); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("export.env mode after --undo %v (err %v), want 0644", info.Mode(), err)
		}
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
		mustContain(t, "next steps", r.stdout, "run . '"+filepath.Join(home, ".ember", "env.ps1")+"' in each open one")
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

	t.Run("conflicting flags and bad hash keys exit 1", func(t *testing.T) {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		if r := ts.run(); r.code != 0 {
			t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
		}
		before := snapshot(t, home)
		for _, args := range [][]string{{"--undo", "--dry-run"}, {"--undo", "--profile"}, {"--endpoint", "https://otlp.example.com", "--stack"},
			{"--undo", "--keep-edited", "--force"}} {
			if r := ts.run(args...); r.code != 1 || !strings.Contains(r.stderr, "none of the others can be") {
				t.Errorf("%v: exit %d\n%s", args, r.code, r.stderr)
			}
		}
		if r := ts.run("--keep-edited"); r.code != 1 || !strings.Contains(r.stderr, "--keep-edited works only with --undo") {
			t.Errorf("--keep-edited alone: exit %d\n%s", r.code, r.stderr)
		}
		ts.env["EMBER_HASH_KEY"] = "two words"
		if r := ts.run(); r.code != 1 || !strings.Contains(r.stderr, "EMBER_HASH_KEY: a hash key must not contain spaces or quotes") {
			t.Errorf("key with a space: exit %d\n%s", r.code, r.stderr)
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
