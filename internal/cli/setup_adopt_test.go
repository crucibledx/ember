package cli

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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

func TestSetupAdoptReconcilesTheCurrentDestination(t *testing.T) {
	home := t.TempDir()
	configPath := filepath.Join(home, ".ember", "config.yaml")
	writeFile(t, configPath, "export: {endpoint: \"https://otlp.corp.example\", compression: none}\n")
	ts := newTestSystem(t, home)
	ts.env["FAKE_INSTALLED"] = "1"
	ts.env["FAKE_OTEL_ENDPOINT"] = "https://otlp.corp.example"
	ts.env["FAKE_OTEL_HEADERS"] = "Authorization=Basic%20ab+c"
	ts.env["FAKE_OTEL_PROTOCOL"] = "grpc"
	if r := ts.run("--harness", "fake", "--adopt-existing"); r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	cfg := decodeConfig(t, configPath)
	e := cfg.Export
	if e.Endpoint != "https://otlp.corp.example" || e.Protocol != "grpc" || e.Compression != "none" ||
		e.Headers["Authorization"] != "${env:EMBER_EXPORT_AUTHORIZATION}" {
		t.Errorf("export = %+v, want the same endpoint with the harness's protocol and headers and its own compression", e)
	}
	mustContain(t, "export.env", readFile(t, filepath.Join(home, ".ember", "export.env")), "EMBER_EXPORT_AUTHORIZATION=Basic ab+c\n")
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
