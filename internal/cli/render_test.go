package cli

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/provider/envprovider"
	"go.opentelemetry.io/collector/confmap/provider/fileprovider"
	"go.opentelemetry.io/collector/confmap/provider/yamlprovider"
	"go.opentelemetry.io/collector/otelcol"
	yaml "go.yaml.in/yaml/v3"

	"github.com/crucibledx/ember/internal/buildinfo"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/render")

const testHashKey = "test-hash-key"

// runHome is a temp HOME whose EMBER_HOME/config.yaml is config. Environment changes `ember run` makes from
// export.env are undone when the test ends.
func runHome(t *testing.T, config string) (string, System) {
	t.Helper()
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".ember", "config.yaml"), config)
	t.Setenv("EMBER_HOME", "")
	t.Setenv("EMBER_GATEWAY_TOKEN", "")
	if err := os.Unsetenv("EMBER_GATEWAY_TOKEN"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EMBER_HASH_KEY", testHashKey)
	sys := System{
		UserHomeDir: func() (string, error) { return home, nil },
		Getenv:      os.Getenv, LookupEnv: os.LookupEnv,
		Setenv: func(key, value string) error { t.Setenv(key, value); return nil },
		Files:  osFiles{},
	}
	return home, sys
}

// testCollectorSettings are the binary's collector settings (cmd/ember) with the real component factories.
func testCollectorSettings() otelcol.CollectorSettings {
	return otelcol.CollectorSettings{
		BuildInfo: component.BuildInfo{Command: "ember", Version: "test"},
		Factories: collectorFactories,
		ConfigProviderSettings: otelcol.ConfigProviderSettings{ResolverSettings: confmap.ResolverSettings{
			ProviderFactories: []confmap.ProviderFactory{envprovider.NewFactory(), fileprovider.NewFactory(), yamlprovider.NewFactory()},
			DefaultScheme:     "env",
		}},
	}
}

// runCollectorCommand runs `ember run args…` in-process with the real component factories.
func runCollectorCommand(sys System, args ...string) (string, error) {
	root := NewRootCommand(buildinfo.Info{}, testCollectorSettings(), sys)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"run"}, args...))
	err := root.Execute()
	return out.String(), err
}

const (
	httpConfig = "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n" +
		"export: {endpoint: https://otlp.example.com, headers: {Authorization: '${env:EMBER_EXPORT_AUTH}'}}\n"
	grpcConfig  = "export: {endpoint: https://otlp.example.com:4317, protocol: grpc}\n"
	mixedConfig = "export:\n  endpoint: https://otlp.example.com\n  headers: {Authorization: '${env:EMBER_EXPORT_AUTH}'}\n" +
		"  traces: {endpoint: http://127.0.0.1:14317, protocol: grpc, headers: {X-Tenant: '${env:EMBER_TENANT}'}}\n" +
		"  metrics: {endpoint: https://metrics.example.com/api/v1/otlp/v1/metrics, headers: {}}\n"
	stackConfig = "stack: true\nexport:\n  endpoint: http://127.0.0.1:14317\n  protocol: grpc\n  tls: {insecure: true}\n" +
		"  traces: {endpoint: http://127.0.0.1:14317, protocol: grpc}\n" +
		"  metrics: {endpoint: http://127.0.0.1:19090/api/v1/otlp/v1/metrics, protocol: http/protobuf}\n" +
		"  logs: {endpoint: http://127.0.0.1:13100/otlp/v1/logs, protocol: http/protobuf}\n"
	gatewayConfig = "mode: gateway\ngateway: {tls: {cert_file: /etc/ember/cert.pem, key_file: /etc/ember/key.pem}}\n" +
		"listen: {grpc: 0.0.0.0:4317, http: 0.0.0.0:4318, status: 127.0.0.1:4319}\n" + mixedConfig
)

func TestRenderConfig(t *testing.T) {
	t.Run("goldens per mode", func(t *testing.T) {
		for name, config := range map[string]string{"agent": mixedConfig, "gateway": gatewayConfig} {
			home, sys := runHome(t, config)
			writeFile(t, filepath.Join(home, ".ember", "export.env"), "EMBER_EXPORT_AUTH=Bearer secret\nEMBER_TENANT=acme\nEMBER_GATEWAY_TOKEN=gateway-secret\n")
			if err := loadExportEnv(sys); err != nil {
				t.Fatal(err)
			}
			rendered, err := renderCollectorConfig(sys, runFlags{})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got, err := yaml.Marshal(rendered)
			if err != nil {
				t.Fatal(err)
			}
			got = bytes.ReplaceAll(got, []byte(filepath.Join(home, ".ember")), []byte("EMBER_HOME"))
			got = bytes.ReplaceAll(got, []byte(home), []byte("HOME"))
			for _, secret := range []string{"Bearer secret", "acme", "gateway-secret", testHashKey} {
				if bytes.Contains(got, []byte(secret)) {
					t.Errorf("%s: rendered config contains the secret %q", name, secret)
				}
			}
			golden(t, filepath.Join("testdata", "render", name+".yaml"), got)
		}
	})

	t.Run("each export shape loads and validates with the real factories", func(t *testing.T) {
		for name, config := range map[string]string{"http": httpConfig, "grpc": grpcConfig, "mixed": mixedConfig, "stack": stackConfig, "gateway": gatewayConfig} {
			_, sys := runHome(t, config)
			t.Setenv("EMBER_EXPORT_AUTH", "Bearer secret")
			t.Setenv("EMBER_TENANT", "acme")
			t.Setenv("EMBER_GATEWAY_TOKEN", "gateway-secret")
			if out, err := runCollectorCommand(sys, "validate"); err != nil {
				t.Errorf("%s: ember run validate: %v\n%s", name, err, out)
			}
		}
	})

	t.Run("--mode overrides the config", func(t *testing.T) {
		_, sys := runHome(t, mixedConfig)
		t.Setenv("EMBER_EXPORT_AUTH", "x")
		t.Setenv("EMBER_TENANT", "x")
		rendered, err := renderCollectorConfig(sys, runFlags{mode: "gateway"})
		if err != nil {
			t.Fatal(err)
		}
		receivers := rendered["receivers"].(map[string]any)
		if _, ok := receivers["ember_sessions"]; ok || rendered["extensions"].(map[string]any)["ember"].(map[string]any)["mode"] != "gateway" {
			t.Errorf("--mode gateway rendered agent pieces: %v", rendered)
		}
		if out, err := runCollectorCommand(sys, "validate", "--mode", "agent", "--rescan", "24h"); err != nil {
			t.Errorf("validate --mode agent --rescan: %v\n%s", err, out)
		}
		rendered, err = renderCollectorConfig(sys, runFlags{rescan: 24 * time.Hour})
		if err != nil || rendered["receivers"].(map[string]any)["ember_sessions"].(map[string]any)["rescan"] != "24h0m0s" {
			t.Errorf("--rescan not rendered (err %v): %v", err, rendered["receivers"])
		}
	})

	t.Run("problems.file is passed to the sessions receiver in agent mode only", func(t *testing.T) {
		_, sys := runHome(t, httpConfig+"problems: {file: ~/problems.jsonl}\n")
		t.Setenv("EMBER_EXPORT_AUTH", "x")
		rendered, err := renderCollectorConfig(sys, runFlags{})
		if err != nil {
			t.Fatal(err)
		}
		if got := rendered["receivers"].(map[string]any)["ember_sessions"].(map[string]any)["problems_file"]; got != "~/problems.jsonl" {
			t.Errorf("problems_file = %v, want ~/problems.jsonl", got)
		}
		if out, err := runCollectorCommand(sys, "validate"); err != nil {
			t.Errorf("validate: %v\n%s", err, out)
		}
		if out, err := runCollectorCommand(sys, "validate", "--mode", "gateway"); err != nil {
			t.Errorf("validate --mode gateway: %v\n%s", err, out)
		}
	})

	t.Run("--collector-config replaces the rendered config", func(t *testing.T) {
		home, sys := runHome(t, "export: {endpoint: not-a-url}\n")
		if _, err := runCollectorCommand(sys, "validate"); err == nil || !strings.Contains(err.Error(), "export.endpoint") {
			t.Fatalf("invalid rendered config: err %v, want one naming export.endpoint", err)
		}
		own := filepath.Join(home, "collector.yaml")
		writeFile(t, own, "receivers: {otlp: {protocols: {http: {endpoint: 127.0.0.1:0}}}}\nexporters: {debug: {}}\n"+
			"service: {pipelines: {traces: {receivers: [otlp], exporters: [debug]}}}\n")
		if out, err := runCollectorCommand(sys, "validate", "--collector-config", own); err != nil {
			t.Errorf("--collector-config: %v\n%s", err, out)
		}
		for _, args := range [][]string{{"--collector-config", own, "--mode", "gateway"}, {"--config", own, "--rescan", "1h"}} {
			if _, err := runCollectorCommand(sys, append([]string{"validate"}, args...)...); err == nil || !strings.Contains(err.Error(), "--mode and --rescan apply only to the config rendered from config.yaml") {
				t.Errorf("validate %v: err %v, want --mode and --rescan refused", args, err)
			}
		}
		for args, want := range map[string]string{"--mode=nope": `--mode: "nope" is not one of agent, gateway`, "--rescan=-1h": "--rescan: must not be negative"} {
			if _, err := runCollectorCommand(sys, "validate", args); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("validate %s: err %v, want %q", args, err, want)
			}
		}
		if _, err := runCollectorCommand(sys, "validate", "--collector-config", own, "--config", own); err == nil || !strings.Contains(err.Error(), "pass one") {
			t.Errorf("--collector-config with --config: err %v", err)
		}
	})

	t.Run("a missing config names setup", func(t *testing.T) {
		home, sys := runHome(t, "")
		if err := os.Remove(filepath.Join(home, ".ember", "config.yaml")); err != nil {
			t.Fatal(err)
		}
		if _, err := runCollectorCommand(sys, "validate"); err == nil || !strings.Contains(err.Error(), "does not exist; run ember setup") {
			t.Errorf("err %v", err)
		}
	})

	t.Run("export.env never overrides the environment", func(t *testing.T) {
		home, sys := runHome(t, httpConfig)
		for _, name := range []string{"EMBER_EXPORT_AUTH", "EMBER_TENANT", "EMBER_X"} {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(home, ".ember", "export.env"), "# comment\r\nEMBER_HASH_KEY=from-file\r\n"+
			"EMBER_EXPORT_AUTH=from-file\r\nexport EMBER_TENANT=\"acme corp\"\nEMBER_X=a=b\nBAD NAME=x\n")
		if err := loadExportEnv(sys); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"EMBER_TENANT": "acme corp", "EMBER_X": "a=b"} {
			if got := os.Getenv(name); got != want {
				t.Errorf("%s = %q, want %q, read the way setup writes export.env", name, got, want)
			}
		}
		if got := os.Getenv("EMBER_HASH_KEY"); got != testHashKey {
			t.Errorf("EMBER_HASH_KEY = %q, want the environment's", got)
		}
		if got := os.Getenv("EMBER_EXPORT_AUTH"); got != "from-file" {
			t.Errorf("EMBER_EXPORT_AUTH = %q, want export.env's", got)
		}
	})
}

func golden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *update {
		writeFile(t, path, string(got))
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/cli -run TestRenderConfig -update)", err)
	}
	if !bytes.Equal(want, got) {
		t.Errorf("%s differs (rerun with -update to accept):\n%s", path, got)
	}
}
