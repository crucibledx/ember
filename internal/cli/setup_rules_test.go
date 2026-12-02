package cli

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/otelcol"

	"github.com/crucibledx/ember/internal/buildinfo"
	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/setup"
)

// fakeSession writes the fake adapter's session file with records from start to end, and gives the file mtime.
func fakeSession(t *testing.T, home string, start, end, mtime time.Time) {
	t.Helper()
	path := filepath.Join(home, "session.json")
	writeFile(t, path, `{"SessionID":"session-1","StartedAt":"`+start.Format(time.RFC3339)+`","EndedAt":"`+end.Format(time.RFC3339)+`"}`)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestSetupBackfillCountsWhatTheReceiverExports(t *testing.T) {
	lookback := 168 * time.Hour
	cases := []struct {
		name  string
		write func(t *testing.T, home string)
		want  string
	}{
		{"records in the lookback, old mtime", func(t *testing.T, home string) {
			fakeSession(t, home, setupNow.Add(-2*time.Hour), setupNow.Add(-time.Hour), setupNow.Add(-30*24*time.Hour))
		}, "exports 1 sessions"},
		{"last record exactly at the cutoff", func(t *testing.T, home string) {
			fakeSession(t, home, setupNow.Add(-lookback-time.Hour), setupNow.Add(-lookback), setupNow)
		}, "exports 1 sessions"},
		{"old records, recent mtime", func(t *testing.T, home string) {
			fakeSession(t, home, setupNow.Add(-lookback-2*time.Hour), setupNow.Add(-lookback-time.Hour), setupNow)
		}, "exports 0 sessions"},
		{"malformed session", func(t *testing.T, home string) {
			writeFile(t, filepath.Join(home, "session.json"), "{}")
		}, "exports 0 sessions"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			c.write(t, home)
			ts := newTestSystem(t, home)
			ts.env["FAKE_INSTALLED"] = "1"
			r := ts.run("--harness", "fake", "--dry-run")
			if r.code != 0 || !strings.Contains(r.stdout, "Backfill: the first run "+c.want) {
				t.Errorf("exit %d, want %q:\n%s%s", r.code, c.want, r.stdout, r.stderr)
			}
		})
	}
}

func TestSetupListenerChange(t *testing.T) {
	home := droidHome(t)
	ts := newTestSystem(t, home)
	at := func(minute int) {
		ts.Now = func() time.Time { return setupNow.Add(time.Duration(minute) * time.Minute) }
	}
	if r := ts.run("--factory-app"); r.code != 0 {
		t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
	}
	configPath := filepath.Join(home, ".ember", "config.yaml")
	writeFile(t, configPath, strings.Replace(readFile(t, configPath), "127.0.0.1:4318", "127.0.0.1:5318", 1))
	daemonEnv := filepath.Join(home, filepath.FromSlash(".config/droid/daemon.env"))
	at(1)
	if r := ts.run(); r.code != 0 {
		t.Fatalf("rerun after a listen change: exit %d, want 0 without --force\n%s", r.code, r.stderr)
	}
	mustContain(t, "daemon.env after a run without --factory-app", readFile(t, daemonEnv), "OTEL_TELEMETRY_ENDPOINT=http://127.0.0.1:4318\n")
	mustContain(t, "env.sh", readFile(t, filepath.Join(home, ".ember", "env.sh")), "OTEL_TELEMETRY_ENDPOINT='http://127.0.0.1:5318'")
	at(2)
	if r := ts.run("--factory-app"); r.code != 0 {
		t.Fatalf("--factory-app again: exit %d, want 0 without --force: daemon.env holds Ember's older address\n%s", r.code, r.stderr)
	}
	mustContain(t, "daemon.env", readFile(t, daemonEnv), "OTEL_TELEMETRY_ENDPOINT=http://127.0.0.1:5318\n")
	at(3)
	if r := ts.run("--factory-app"); r.code != 0 || !strings.Contains(r.stdout, "Nothing to change") {
		t.Fatalf("last run: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	// A running Ember may hold only the address setup last applied, and only if it started after the run that first
	// applied it (minute 1); the first two runs had nothing to compare.
	owner := setup.PortOwner{StatusAddr: "127.0.0.1:4319", Since: setupNow.Add(time.Minute)}
	want := []setup.PortOwner{{}, {}, owner, owner}
	if len(ts.probes) != len(want) {
		t.Fatalf("CheckPort owners %v, want %v", ts.probes, want)
	}
	for i, got := range ts.probes {
		if got.StatusAddr != want[i].StatusAddr || !got.Since.Equal(want[i].Since) {
			t.Errorf("run %d: CheckPort owner %v, want %v", i+1, got, want[i])
		}
	}
}

func TestSetupKeepsAValueItNeverWrote(t *testing.T) {
	home := droidHome(t)
	ts := newTestSystem(t, home)
	if r := ts.run(); r.code != 0 {
		t.Fatalf("setup: exit %d\n%s", r.code, r.stderr)
	}
	configPath := filepath.Join(home, ".ember", "config.yaml")
	writeFile(t, configPath, strings.Replace(readFile(t, configPath), "127.0.0.1:4318", "127.0.0.1:5318", 1))
	ts.Now = func() time.Time { return setupNow.Add(time.Minute) }
	if r := ts.run(); r.code != 0 {
		t.Fatalf("rerun after a listen change: exit %d\n%s", r.code, r.stderr)
	}
	// Setup never wrote daemon.env, so this value is the user's even though it once matched Ember's address.
	daemonEnv := filepath.Join(home, filepath.FromSlash(".config/droid/daemon.env"))
	writeFile(t, daemonEnv, "OTEL_TELEMETRY_ENDPOINT=http://127.0.0.1:4318\n")
	ts.Now = func() time.Time { return setupNow.Add(2 * time.Minute) }
	r := ts.run("--factory-app")
	if r.code != 2 {
		t.Fatalf("--factory-app: exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
	}
	mustContain(t, "stderr", r.stderr, "conflict: "+daemonEnv, "current: http://127.0.0.1:4318")
	mustContain(t, "daemon.env", readFile(t, daemonEnv), "OTEL_TELEMETRY_ENDPOINT=http://127.0.0.1:4318\n")
}

func TestDescribeExport(t *testing.T) {
	shared := config.Export{Endpoint: "https://otlp.example.com", Protocol: config.ProtocolHTTP}
	perSignal := shared
	perSignal.Traces = config.Signal{Endpoint: "https://traces.example.com", Protocol: config.ProtocolGRPC}
	protocolOnly := shared
	protocolOnly.Logs.Protocol = config.ProtocolGRPC
	cases := []struct {
		export config.Export
		want   string
	}{
		{shared, "https://otlp.example.com (http/protobuf)"},
		{perSignal, "traces https://traces.example.com (grpc), metrics https://otlp.example.com (http/protobuf), logs https://otlp.example.com (http/protobuf)"},
		{protocolOnly, "traces https://otlp.example.com (http/protobuf), metrics https://otlp.example.com (http/protobuf), logs https://otlp.example.com (grpc)"},
	}
	for _, c := range cases {
		if got := describeExport(config.Config{Export: c.export}); got != c.want {
			t.Errorf("describeExport(%+v) = %q, want %q", c.export, got, c.want)
		}
	}
}

func TestSetupKeepsPerSignalDestinations(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			home := droidHome(t)
			configPath := filepath.Join(home, ".ember", "config.yaml")
			writeFile(t, configPath, `export:
  headers: {authorization: "${env:EMBER_EXPORT_AUTHORIZATION}"}
  traces: {endpoint: "https://traces.example.com"}
  metrics: {endpoint: "https://metrics.example.com"}
  logs: {endpoint: "https://logs.example.com"}
`)
			ts := newTestSystem(t, home)
			ts.OS = goos
			r := ts.run()
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stderr)
			}
			mustContain(t, "next steps", r.stdout, "3. Open your backend: Ember exports to traces https://traces.example.com (http/protobuf), "+
				"metrics https://metrics.example.com (http/protobuf), logs https://logs.example.com (http/protobuf)\n")
			cfg := decodeConfig(t, configPath)
			e := cfg.Export
			if cfg.Stack || e.Endpoint != "" || e.Traces.Endpoint != "https://traces.example.com" ||
				e.Metrics.Endpoint != "https://metrics.example.com" || e.Logs.Endpoint != "https://logs.example.com" ||
				e.Headers["authorization"] != "${env:EMBER_EXPORT_AUTHORIZATION}" {
				t.Errorf("export = %+v, stack %v; want the per-signal destinations kept", e, cfg.Stack)
			}
		})
	}
}

func TestSetupReadsEveryShellProfile(t *testing.T) {
	cases := []struct {
		name, goos, profile, line string
	}{
		{"fish config", "linux", ".config/fish/config.fish", "set -gx OTEL_TELEMETRY_ENDPOINT https://otlp.corp.example"},
		{"fish conf.d", "linux", ".config/fish/conf.d/otel.fish", "set --export --global OTEL_TELEMETRY_ENDPOINT 'https://otlp.corp.example'"},
		{"PowerShell 7", "linux", ".config/powershell/Microsoft.PowerShell_profile.ps1", "$env:OTEL_TELEMETRY_ENDPOINT = 'https://otlp.corp.example'"},
		{"Windows PowerShell", "windows", "Documents/WindowsPowerShell/Microsoft.PowerShell_profile.ps1", "$Env:otel_telemetry_endpoint=\"https://otlp.corp.example\"\r"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := droidHome(t)
			profile := filepath.Join(home, filepath.FromSlash(c.profile))
			writeFile(t, profile, "# mine\n"+c.line+"\n")
			ts := newTestSystem(t, home)
			ts.OS = c.goos
			before := snapshot(t, home)
			r := ts.run("--endpoint", "https://otlp.example.com")
			if r.code != 2 {
				t.Fatalf("exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
			}
			mustContain(t, "stderr", r.stderr, "conflict: "+profile, "current: https://otlp.corp.example")
			if after := snapshot(t, home); !maps.Equal(after, before) {
				t.Errorf("a conflict changed the home directory")
			}
		})
	}
}

func TestSetupChecksEveryShellSource(t *testing.T) {
	const ours, theirs = "http://127.0.0.1:4318", "https://otlp.corp.example"
	cases := []struct {
		name, env, ownProfile, ownLine, profile, line string
	}{
		{"zshrc matches, fish differs", "", ".zshrc", "export OTEL_TELEMETRY_ENDPOINT=" + ours,
			".config/fish/config.fish", "set -gx OTEL_TELEMETRY_ENDPOINT " + theirs},
		{"environment matches, PowerShell differs", ours, "", "",
			".config/powershell/Microsoft.PowerShell_profile.ps1", "$env:OTEL_TELEMETRY_ENDPOINT = '" + theirs + "'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := droidHome(t)
			if c.ownProfile != "" {
				writeFile(t, filepath.Join(home, c.ownProfile), c.ownLine+"\n")
			}
			profile := filepath.Join(home, filepath.FromSlash(c.profile))
			writeFile(t, profile, c.line+"\n")
			ts := newTestSystem(t, home)
			if c.env != "" {
				ts.env["OTEL_TELEMETRY_ENDPOINT"] = c.env
			}
			before := snapshot(t, home)
			r := ts.run()
			if r.code != 2 {
				t.Fatalf("exit %d, want 2\n%s%s", r.code, r.stdout, r.stderr)
			}
			mustContain(t, "stderr", r.stderr, "conflict: "+profile, "current: "+theirs)
			if strings.Count(r.stderr, "conflict: ") != 1 {
				t.Errorf("want one conflict, for %s:\n%s", c.profile, r.stderr)
			}
			if after := snapshot(t, home); !maps.Equal(after, before) {
				t.Errorf("a conflict changed the home directory")
			}
		})
	}
}

func TestSetupRejectsANonPositiveLookback(t *testing.T) {
	for _, value := range []string{"-1h", "0s"} {
		home := droidHome(t)
		ts := newTestSystem(t, home)
		before := snapshot(t, home)
		r := ts.run("--lookback=" + value)
		if r.code != 1 || !strings.Contains(r.stderr, "--lookback") || !strings.Contains(r.stderr, "greater than zero") {
			t.Errorf("--lookback=%s: exit %d\n%s", value, r.code, r.stderr)
		}
		if after := snapshot(t, home); !maps.Equal(after, before) {
			t.Errorf("--lookback=%s changed the home directory", value)
		}
	}
}

func TestSetupQuotesSourceCommands(t *testing.T) {
	home := droidHome(t)
	ts := newTestSystem(t, home)
	ts.env["EMBER_HOME"] = filepath.Join(home, "o'brien")
	r := ts.run()
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	mustContain(t, "next steps", normalize(r.stdout, home), `run . 'HOME/o'\''brien/env.sh'`, `(fish: source 'HOME/o\'brien/env.fish')`)

	ts = newTestSystem(t, home)
	ts.OS = "windows"
	ts.env["EMBER_HOME"] = filepath.Join(home, "o'neil")
	r = ts.run("--endpoint", "https://otlp.example.com")
	if r.code != 0 {
		t.Fatalf("windows: exit %d\n%s", r.code, r.stderr)
	}
	mustContain(t, "next steps", normalize(r.stdout, home), `run . 'HOME/o''neil/env.ps1'`)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestSetupReportsOutputErrors(t *testing.T) {
	for _, args := range [][]string{{"setup", "--dry-run"}, {"setup"}} {
		ts := newTestSystem(t, droidHome(t))
		root := NewRootCommand(buildinfo.Info{}, otelcol.CollectorSettings{}, ts.System)
		root.SetOut(failingWriter{})
		root.SetErr(failingWriter{})
		root.SetArgs(args)
		if err := root.Execute(); ExitCode(err) == 0 || !strings.Contains(err.Error(), "disk full") {
			t.Errorf("%v with a failing stdout: err %v, want the write error", args, err)
		}
	}
}
