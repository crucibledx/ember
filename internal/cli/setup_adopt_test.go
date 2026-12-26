package cli

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSetupAdoptRefusesTwoDestinations(t *testing.T) {
	home := droidHome(t)
	daemonEnv := filepath.Join(home, filepath.FromSlash(".config/droid/daemon.env"))
	writeFile(t, daemonEnv, "OTEL_TELEMETRY_ENDPOINT=https://b.example.com\n")
	ts := newTestSystem(t, home)
	ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://a.example.com"
	before := snapshot(t, home)
	r := ts.run("--factory-app", "--adopt-existing")
	if r.code != 2 {
		t.Fatalf("exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
	}
	mustContain(t, "stderr", r.stderr, "conflict: "+daemonEnv, "current: https://b.example.com",
		"https://a.example.com, adopted from environment variable OTEL_TELEMETRY_ENDPOINT", "same backend")
	if after := snapshot(t, home); !maps.Equal(after, before) {
		t.Errorf("a conflict changed the home directory")
	}

	writeFile(t, daemonEnv, "OTEL_TELEMETRY_ENDPOINT=https://a.example.com\n")
	if r := ts.run("--factory-app", "--adopt-existing"); r.code != 0 {
		t.Fatalf("one destination in both places: exit %d\n%s", r.code, r.stderr)
	}
	if cfg := decodeConfig(t, filepath.Join(home, ".ember", "config.yaml")); cfg.Export.Endpoint != "https://a.example.com" {
		t.Errorf("export endpoint %q", cfg.Export.Endpoint)
	}
}

func TestSetupAdoptRefusesToMoveTheCurrentExport(t *testing.T) {
	home := droidHome(t)
	ts := newTestSystem(t, home)
	ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://a.example.com"
	if r := ts.run("--adopt-existing"); r.code != 0 {
		t.Fatalf("adopt the shell's endpoint: exit %d\n%s", r.code, r.stderr)
	}
	daemonEnv := filepath.Join(home, filepath.FromSlash(".config/droid/daemon.env"))
	writeFile(t, daemonEnv, "OTEL_TELEMETRY_ENDPOINT=https://b.example.com\n")
	before := snapshot(t, home)
	r := ts.run("--factory-app", "--adopt-existing")
	if r.code != 2 {
		t.Fatalf("exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
	}
	mustContain(t, "stderr", r.stderr, "conflict: "+daemonEnv, "current: https://b.example.com", "https://a.example.com, adopted from environment variable")
	if after := snapshot(t, home); !maps.Equal(after, before) {
		t.Errorf("a conflict changed the home directory")
	}
}

func TestSetupConflictsWhenOnlySomeSignalsReachTheEndpoint(t *testing.T) {
	home := droidHome(t)
	writeFile(t, filepath.Join(home, ".ember", "config.yaml"),
		"export: {endpoint: \"https://a.example.com\", traces: {endpoint: \"https://b.example.com\"}}\n")
	ts := newTestSystem(t, home)
	ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://a.example.com"
	before := snapshot(t, home)
	r := ts.run()
	if r.code != 2 {
		t.Fatalf("exit %d, want 2: Ember sends Droid's traces to b, not a\n%s%s", r.code, r.stdout, r.stderr)
	}
	mustContain(t, "stderr", r.stderr, "conflict: environment variable OTEL_TELEMETRY_ENDPOINT", "current: https://a.example.com")
	if after := snapshot(t, home); !maps.Equal(after, before) {
		t.Errorf("a conflict changed the home directory")
	}
	if r := ts.run("--adopt-existing"); r.code != 0 {
		t.Fatalf("--adopt-existing: exit %d\n%s", r.code, r.stderr)
	}
	if e := decodeConfig(t, filepath.Join(home, ".ember", "config.yaml")).Export; e.Endpoint != "https://a.example.com" || e.Traces.Endpoint != "" {
		t.Errorf("export = %+v, want every signal sent to a", e)
	}
}

func TestSetupAdoptAfterForce(t *testing.T) {
	home := droidHome(t)
	ts := newTestSystem(t, home)
	ts.env["OTEL_TELEMETRY_ENDPOINT"] = "https://a.example.com"
	if r := ts.run("--force", "--endpoint", "https://b.example.com"); r.code != 0 {
		t.Fatalf("--force: exit %d\n%s", r.code, r.stderr)
	}
	if r := ts.run("--adopt-existing"); r.code != 0 {
		t.Fatalf("--adopt-existing: exit %d\n%s", r.code, r.stderr)
	}
	if e := decodeConfig(t, filepath.Join(home, ".ember", "config.yaml")).Export; e.Endpoint != "https://a.example.com" {
		t.Errorf("export = %+v, want the adopted https://a.example.com", e)
	}
}

func TestSetupAdoptRefusesAValueEmberCannotRun(t *testing.T) {
	for _, c := range []struct {
		name, config, endpoint, protocol string
		args                             []string
		want                             []string
	}{
		{
			name: "grpc endpoint without a port", endpoint: "https://otlp.corp.example", protocol: "grpc",
			want: []string{"conflict: environment variable FAKE_OTEL_ENDPOINT", "key:     FAKE_OTEL_ENDPOINT", "current: https://otlp.corp.example",
				`export.endpoint: "https://otlp.corp.example" is not host:port for grpc`},
		},
		{
			name: "with --force too", endpoint: "https://otlp.corp.example", protocol: "grpc", args: []string{"--force"},
			want: []string{"key:     FAKE_OTEL_ENDPOINT", `export.endpoint: "https://otlp.corp.example" is not host:port for grpc`},
		},
		{
			name: "the same value an earlier setup wrote", endpoint: "https://otlp.corp.example", protocol: "grpc",
			config: "export: {endpoint: \"https://otlp.corp.example\", protocol: grpc}\n",
			want:   []string{"key:     FAKE_OTEL_ENDPOINT", `export.endpoint: "https://otlp.corp.example" is not host:port for grpc`},
		},
		{
			name: "a protocol Ember does not take", endpoint: "https://otlp.corp.example", protocol: "http/json",
			want: []string{"conflict: environment variable FAKE_OTEL_PROTOCOL", "key:     FAKE_OTEL_PROTOCOL", "current: http/json",
				`export.protocol: "http/json" is not one of http/protobuf, grpc`},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if c.config != "" {
				writeFile(t, filepath.Join(home, ".ember", "config.yaml"), c.config)
			}
			ts := newTestSystem(t, home)
			ts.env["FAKE_INSTALLED"] = "1"
			ts.env["FAKE_OTEL_ENDPOINT"] = c.endpoint
			ts.env["FAKE_OTEL_PROTOCOL"] = c.protocol
			before := snapshot(t, home)
			r := ts.run(append([]string{"--harness", "fake", "--adopt-existing"}, c.args...)...)
			if r.code != 2 {
				t.Fatalf("exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
			}
			mustContain(t, "stderr", r.stderr, append(c.want, "correct it there and rerun, or pass --endpoint URL instead of --adopt-existing",
				"nothing was written")...)
			if strings.Count(r.stderr, "conflict: ") != 1 {
				t.Errorf("want one conflict:\n%s", r.stderr)
			}
			if after := snapshot(t, home); !maps.Equal(after, before) {
				t.Errorf("a conflict changed the home directory")
			}
		})
	}
}

func TestSetupAdoptIgnoresEarlierConfigProblems(t *testing.T) {
	for name, config := range map[string]string{
		"another key":                     "work_id: {branch_patterns: [{match: \"(\", id: x}]}\n",
		"a header adoption did not write": "export: {endpoint: \"https://otlp.corp.example\", headers: {X-Foo: bar}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			configPath := filepath.Join(home, ".ember", "config.yaml")
			writeFile(t, configPath, config)
			ts := newTestSystem(t, home)
			ts.env["FAKE_INSTALLED"] = "1"
			ts.env["FAKE_OTEL_ENDPOINT"] = "https://otlp.corp.example"
			if r := ts.run("--harness", "fake", "--adopt-existing"); r.code != 0 {
				t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
			}
			if e := decodeConfig(t, configPath).Export; e.Endpoint != "https://otlp.corp.example" {
				t.Errorf("export = %+v, want the adopted endpoint", e)
			}
		})
	}
}

func TestSetupAdoptAgainTakesRotatedHeaders(t *testing.T) {
	home := t.TempDir()
	ts := newTestSystem(t, home)
	ts.env["FAKE_INSTALLED"] = "1"
	ts.env["FAKE_OTEL_ENDPOINT"] = "https://otlp.corp.example"
	for _, token := range []string{"old", "new"} {
		ts.env["FAKE_OTEL_HEADERS"] = "Authorization=" + token
		if r := ts.run("--harness", "fake", "--adopt-existing"); r.code != 0 {
			t.Fatalf("adopt with token %s: exit %d\n%s", token, r.code, r.stderr)
		}
	}
	mustContain(t, "export.env", readFile(t, filepath.Join(home, ".ember", "export.env")), "EMBER_EXPORT_AUTHORIZATION=new\n")
}

func TestSetupAdoptReconcilesTheCurrentDestination(t *testing.T) {
	for _, protocol := range []string{"grpc", ""} {
		t.Run("protocol "+protocol, func(t *testing.T) {
			endpoint := "https://otlp.corp.example"
			if protocol == "grpc" {
				endpoint += ":4317"
			}
			home := t.TempDir()
			configPath := filepath.Join(home, ".ember", "config.yaml")
			writeFile(t, configPath, "export: {endpoint: \""+endpoint+"\", compression: none}\n")
			ts := newTestSystem(t, home)
			ts.env["FAKE_INSTALLED"] = "1"
			ts.env["FAKE_OTEL_ENDPOINT"] = endpoint
			ts.env["FAKE_OTEL_HEADERS"] = "Authorization=Basic%20ab+c"
			ts.env["FAKE_OTEL_PROTOCOL"] = protocol
			if r := ts.run("--harness", "fake", "--adopt-existing"); r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stderr)
			}
			e := decodeConfig(t, configPath).Export
			if e.Endpoint != endpoint || e.Protocol != cmp.Or(protocol, "http/protobuf") || e.Compression != "none" ||
				e.Headers["Authorization"] != "${env:EMBER_EXPORT_AUTHORIZATION}" {
				t.Errorf("export = %+v, want the same endpoint with the harness's protocol and headers and its own compression", e)
			}
			mustContain(t, "export.env", readFile(t, filepath.Join(home, ".ember", "export.env")), "EMBER_EXPORT_AUTHORIZATION=Basic ab+c\n")
		})
	}
}

// utf16LE encodes text as Windows PowerShell's Out-File does: UTF-16LE with a byte order mark.
func utf16LE(text string) []byte {
	out := []byte{0xff, 0xfe}
	for _, unit := range utf16.Encode([]rune(text)) {
		out = binary.LittleEndian.AppendUint16(out, unit)
	}
	return out
}

func TestSetupReadsTheProfilePowerShellNames(t *testing.T) {
	home := droidHome(t)
	moved := filepath.Join(home, "OneDrive", "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")
	writeFile(t, moved, string(utf16LE("# mine\r\n$env:OTEL_TELEMETRY_ENDPOINT = 'https://otlp.corp.example'\r\n")))
	ts := newTestSystem(t, home)
	ts.OS = "windows"
	ts.LookPath = func(name string) (string, error) {
		if name == "powershell" {
			return name, nil
		}
		return "", errors.New(name + " not found")
	}
	ts.Command = func(context.Context, string, ...string) (string, error) { return moved + "\r\n", nil }
	r := ts.run("--endpoint", "https://otlp.example.com")
	if r.code != 2 {
		t.Fatalf("exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
	}
	mustContain(t, "stderr", r.stderr, "conflict: "+moved, "current: https://otlp.corp.example")
}

func TestSetupProfileKeepsAUTF16Profile(t *testing.T) {
	home := droidHome(t)
	ps := filepath.Join(home, "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")
	writeFile(t, ps, string(utf16LE("# mine\r\n")))
	ts := newTestSystem(t, home)
	ts.OS = "windows"
	if r := ts.run("--profile", "--endpoint", "https://otlp.example.com"); r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	line := "if (Test-Path -LiteralPath '" + filepath.Join(home, ".ember", "env.ps1") + "') { . '" +
		filepath.Join(home, ".ember", "env.ps1") + "' } # ember setup"
	if got, want := readFile(t, ps), string(utf16LE("# mine\r\n"+line+"\r\n")); got != want {
		t.Errorf("profile = %q, want the line appended in UTF-16LE: %q", got, want)
	}
}

func TestSetupUndoKeepsADanglingProfileLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	home := droidHome(t)
	target := filepath.Join(home, "dotfiles", "zshrc")
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.Symlink(target, zshrc); err != nil {
		t.Fatal(err)
	}
	ts := newTestSystem(t, home)
	if r := ts.run("--profile", "--endpoint", "https://otlp.example.com"); r.code != 0 {
		t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
	}
	mustContain(t, "link target", readFile(t, target), "# ember setup")
	if r := ts.run("--undo"); r.code != 0 {
		t.Fatalf("undo: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if info, err := os.Lstat(zshrc); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("~/.zshrc is no longer a symlink (err %v)", err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the target setup created is still there (err %v)", err)
	}
}

func TestSetupAdoptGivesEachHeaderItsOwnVariable(t *testing.T) {
	home := t.TempDir()
	ts := newTestSystem(t, home)
	ts.env["FAKE_INSTALLED"] = "1"
	ts.env["FAKE_OTEL_ENDPOINT"] = "https://otlp.corp.example"
	ts.env["FAKE_OTEL_HEADERS"] = "x-api-key=first,x_api_key=second"
	if r := ts.run("--harness", "fake", "--adopt-existing"); r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	headers := decodeConfig(t, filepath.Join(home, ".ember", "config.yaml")).Export.Headers
	exportEnv := readFile(t, filepath.Join(home, ".ember", "export.env"))
	dash, underscore := headers["x-api-key"], headers["x_api_key"]
	if dash != "${env:EMBER_EXPORT_X_API_KEY}" || underscore == dash || !strings.HasPrefix(underscore, "${env:EMBER_EXPORT_X_API_KEY_") {
		t.Fatalf("header references %q and %q", dash, underscore)
	}
	variable := strings.TrimSuffix(strings.TrimPrefix(underscore, "${env:"), "}")
	mustContain(t, "export.env", exportEnv, "EMBER_EXPORT_X_API_KEY=first\n", variable+"=second\n")
}

func TestSetupProfileKeepsUserContent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fish profiles are not written on Windows")
	}
	home := droidHome(t)
	emberFish := filepath.Join(home, ".config", "fish", "conf.d", "ember.fish")
	writeFile(t, emberFish, "set -gx MY_SETTING 1\n")
	ts := newTestSystem(t, home)
	ts.env["EMBER_HOME"] = filepath.Join(home, "ember[dev]")
	if r := ts.run("--profile", "--endpoint", "https://otlp.example.com"); r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	mustContain(t, "ember.fish", readFile(t, emberFish), "set -gx MY_SETTING 1\n", "; and source ")
	ps := filepath.Join(home, ".config", "powershell", "Microsoft.PowerShell_profile.ps1")
	if _, err := os.Stat(filepath.Dir(ps)); err == nil {
		t.Fatalf("unexpected PowerShell directory")
	}
	if err := os.MkdirAll(filepath.Dir(ps), 0o700); err != nil {
		t.Fatal(err)
	}
	if r := ts.run("--profile", "--endpoint", "https://otlp.example.com"); r.code != 0 {
		t.Fatalf("rerun: exit %d\n%s", r.code, r.stderr)
	}
	mustContain(t, "ember.fish", readFile(t, emberFish), "set -gx MY_SETTING 1\n")
	if strings.Count(readFile(t, emberFish), "# ember setup") != 1 {
		t.Errorf("ember.fish has the source line more than once:\n%s", readFile(t, emberFish))
	}
	mustContain(t, "PowerShell profile", readFile(t, ps), "Test-Path -LiteralPath '"+filepath.Join(home, "ember[dev]", "env.ps1")+"'")
}
