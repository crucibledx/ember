package harness_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/doctor"
	"github.com/crucibledx/ember/internal/doctor/doctortest"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/harness/harnesstest"
	"github.com/crucibledx/ember/internal/setup"
)

const (
	claudeListen  = "http://127.0.0.1:4318"
	claudeManaged = "/etc/claude-code/managed-settings.json"
)

var (
	claudeHome     = filepath.Join(string(filepath.Separator)+"home", "u")
	claudeWorkDir  = filepath.Join(string(filepath.Separator)+"work", "repo")
	claudeSettings = filepath.Join(claudeHome, ".claude", "settings.json")
	claudeNow      = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
)

func TestClaudeSetup(t *testing.T) {
	t.Run("changes", func(t *testing.T) {
		adapter := claudeAdapterUnderTest(t)
		changes := adapter.Setup(harness.Env{Home: claudeHome, OS: "darwin", Dir: claudeWorkDir},
			harness.SetupOptions{ListenHTTP: "127.0.0.1:4318"})
		got := make([]string, 0, len(changes))
		for _, c := range changes {
			line := c.Key + "=" + c.Value
			if c.Exclusive {
				line += " exclusive signal=" + c.Signal + " headers=" + c.HeadersKey + " protocol=" + c.ProtocolKey
			}
			got = append(got, line)
			project := filepath.Join(claudeWorkDir, ".claude")
			if c.Target != harness.JSONKey || c.Path != claudeSettings || !c.Environment ||
				!slices.Equal(c.Managed, []string{"/Library/Application Support/ClaudeCode/managed-settings.json"}) ||
				!slices.Equal(c.Overrides, []string{filepath.Join(project, "settings.json"), filepath.Join(project, "settings.local.json")}) {
				t.Errorf("change %s = %+v", c.Key, c)
			}
		}
		want := []string{
			"env.CLAUDE_CODE_ENABLE_TELEMETRY=1",
			"env.OTEL_METRICS_EXPORTER=otlp",
			"env.OTEL_LOGS_EXPORTER=otlp",
			"env.OTEL_TRACES_EXPORTER=otlp",
			"env.CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1",
			"env.OTEL_EXPORTER_OTLP_ENDPOINT=" + claudeListen + " exclusive signal= headers=env.OTEL_EXPORTER_OTLP_HEADERS protocol=env.OTEL_EXPORTER_OTLP_PROTOCOL",
			"env.OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
			"env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=" + claudeListen + "/v1/traces exclusive signal=traces headers=env.OTEL_EXPORTER_OTLP_TRACES_HEADERS protocol=env.OTEL_EXPORTER_OTLP_TRACES_PROTOCOL",
			"env.OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf",
			"env.OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=" + claudeListen + "/v1/metrics exclusive signal=metrics headers=env.OTEL_EXPORTER_OTLP_METRICS_HEADERS protocol=env.OTEL_EXPORTER_OTLP_METRICS_PROTOCOL",
			"env.OTEL_EXPORTER_OTLP_METRICS_PROTOCOL=http/protobuf",
			"env.OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=" + claudeListen + "/v1/logs exclusive signal=logs headers=env.OTEL_EXPORTER_OTLP_LOGS_HEADERS protocol=env.OTEL_EXPORTER_OTLP_LOGS_PROTOCOL",
			"env.OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/protobuf",
			"env.OTEL_LOG_USER_PROMPTS=0",
			"env.OTEL_LOG_ASSISTANT_RESPONSES=0",
			"env.OTEL_LOG_TOOL_DETAILS=0",
			"env.OTEL_LOG_TOOL_CONTENT=0",
		}
		if !slices.Equal(got, want) {
			t.Errorf("Setup() =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}

		for goos, path := range map[string]string{"linux": claudeManaged, "windows": `C:\Program Files\ClaudeCode\managed-settings.json`} {
			if c := adapter.Setup(harness.Env{Home: claudeHome, OS: goos}, harness.SetupOptions{})[0]; !slices.Equal(c.Managed, []string{path}) || c.Overrides != nil {
				t.Errorf("Setup() on %s managed %v, overrides %v", goos, c.Managed, c.Overrides)
			}
		}
		withContent := adapter.Setup(harness.Env{Home: claudeHome}, harness.SetupOptions{ListenHTTP: "127.0.0.1:4318", Content: true})
		if len(withContent) != len(want)-4 || slices.ContainsFunc(withContent, func(c harness.Change) bool { return strings.HasPrefix(c.Key, "env.OTEL_LOG_") }) {
			t.Errorf("Setup(Content) = %+v, want no content settings", withContent)
		}
	})

	t.Run("keeps other keys and their order", func(t *testing.T) {
		files := memFiles{claudeSettings: []byte(`{"model":"opus","env":{"FOO":"bar","OTEL_LOG_USER_PROMPTS":"0"},"permissions":{"allow":[]}}`)}
		plan := claudeSetupPlan(t, files, nil, claudeOptions{})
		if len(plan.Conflicts)+len(plan.Managed) > 0 {
			t.Fatalf("conflicts %+v, managed %+v", plan.Conflicts, plan.Managed)
		}
		claudeApply(t, files, plan)
		want := `{
  "model": "opus",
  "env": {
    "FOO": "bar",
    "OTEL_LOG_USER_PROMPTS": "0",
    "CLAUDE_CODE_ENABLE_TELEMETRY": "1",
    "OTEL_METRICS_EXPORTER": "otlp",
    "OTEL_LOGS_EXPORTER": "otlp",
    "OTEL_TRACES_EXPORTER": "otlp",
    "CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1",
    "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318",
    "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
    "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:4318/v1/traces",
    "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/protobuf",
    "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "http://127.0.0.1:4318/v1/metrics",
    "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "http/protobuf",
    "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "http://127.0.0.1:4318/v1/logs",
    "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "http/protobuf",
    "OTEL_LOG_ASSISTANT_RESPONSES": "0",
    "OTEL_LOG_TOOL_DETAILS": "0",
    "OTEL_LOG_TOOL_CONTENT": "0"
  },
  "permissions": {
    "allow": []
  }
}
`
		if got := string(files[claudeSettings]); got != want {
			t.Errorf("settings.json =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("an endpoint or protocol in the settings or the environment is a conflict per signal", func(t *testing.T) {
		files := memFiles{claudeSettings: []byte(`{"env":{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://traces.example"}}`)}
		env := map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT":         "https://env.example",
			"OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "grpc",
		}
		plan := claudeSetupPlan(t, files, env, claudeOptions{})
		want := []string{
			"environment variable OTEL_EXPORTER_OTLP_ENDPOINT env.OTEL_EXPORTER_OTLP_ENDPOINT https://env.example -> " + claudeListen,
			claudeSettings + " env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT https://traces.example -> " + claudeListen + "/v1/traces",
			"environment variable OTEL_EXPORTER_OTLP_METRICS_PROTOCOL env.OTEL_EXPORTER_OTLP_METRICS_PROTOCOL grpc -> http/protobuf",
		}
		if got := conflictLines(plan.Conflicts); !slices.Equal(got, want) {
			t.Errorf("conflicts =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if plan := claudeSetupPlan(t, files, env, claudeOptions{force: true}); len(plan.Conflicts) > 0 {
			t.Errorf("--force: conflicts %+v", plan.Conflicts)
		}
	})

	t.Run("--adopt-existing moves each signal's endpoint, protocol and headers", func(t *testing.T) {
		files := memFiles{claudeSettings: []byte(`{"env":{` +
			`"OTEL_EXPORTER_OTLP_ENDPOINT":"https://otlp.example","OTEL_EXPORTER_OTLP_HEADERS":"Authorization=Bearer%20abc",` +
			`"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://traces.example"}}`)}
		env := map[string]string{
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "https://logs.example:4317",
			"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "grpc",
			"OTEL_EXPORTER_OTLP_LOGS_HEADERS":  "X-Key=k",
		}
		plan := claudeSetupPlan(t, files, env, claudeOptions{adopt: true})
		if len(plan.Conflicts)+len(plan.Managed) > 0 {
			t.Fatalf("conflicts %+v, managed %+v", plan.Conflicts, plan.Managed)
		}
		claudeApply(t, files, plan)
		emberHome := filepath.Join(claudeHome, ".ember")
		cfg, err := config.Decode(bytes.NewReader(files[filepath.Join(emberHome, "config.yaml")]))
		if err != nil {
			t.Fatal(err)
		}
		// A signal's own headers add to the generic ones, as in Claude Code's exporter.
		traces := map[string]string{"Authorization": "${env:EMBER_EXPORT_TRACES_AUTHORIZATION}"}
		logs := map[string]string{"Authorization": "${env:EMBER_EXPORT_LOGS_AUTHORIZATION}", "X-Key": "${env:EMBER_EXPORT_LOGS_X_KEY}"}
		want := config.Export{
			Endpoint: "https://otlp.example", Protocol: config.ProtocolHTTP, Compression: "gzip",
			Headers: map[string]string{"Authorization": "${env:EMBER_EXPORT_AUTHORIZATION}"},
			Traces:  config.Signal{Endpoint: "https://traces.example", Protocol: config.ProtocolHTTP, Headers: &traces},
			Logs:    config.Signal{Endpoint: "https://logs.example:4317", Protocol: config.ProtocolGRPC, Headers: &logs},
		}
		if !reflect.DeepEqual(cfg.Export, want) {
			t.Errorf("export = %+v, want %+v", cfg.Export, want)
		}
		exportEnv := string(files[filepath.Join(emberHome, "export.env")])
		for _, line := range []string{"EMBER_EXPORT_AUTHORIZATION=Bearer abc\n", "EMBER_EXPORT_TRACES_AUTHORIZATION=Bearer abc\n", "EMBER_EXPORT_LOGS_X_KEY=k\n"} {
			if !strings.Contains(exportEnv, line) {
				t.Errorf("export.env lacks %q:\n%s", line, exportEnv)
			}
		}
		wantExporters := map[string]map[string]any{
			"otlp_http/traces":  {"traces_endpoint": "https://traces.example", "headers": map[string]any{"Authorization": "${env:EMBER_EXPORT_TRACES_AUTHORIZATION}"}},
			"otlp_http/metrics": {"endpoint": "https://otlp.example", "headers": map[string]any{"Authorization": "${env:EMBER_EXPORT_AUTHORIZATION}"}},
			"otlp_grpc/logs": {"endpoint": "https://logs.example:4317", "headers": map[string]any{
				"Authorization": "${env:EMBER_EXPORT_LOGS_AUTHORIZATION}", "X-Key": "${env:EMBER_EXPORT_LOGS_X_KEY}",
			}},
		}
		wantRendered(t, cfg, wantExporters)
		if settings := string(files[claudeSettings]); !strings.Contains(settings, `"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "`+claudeListen+`/v1/traces"`) {
			t.Errorf("settings.json does not point traces at Ember:\n%s", settings)
		}
		// The environment wins over settings.json, so setup can only say what to unset, and doctor keeps failing on it.
		unset := []string{"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL", "OTEL_EXPORTER_OTLP_LOGS_HEADERS"}
		if !slices.Equal(plan.Unset, unset) {
			t.Errorf("unset = %v, want %v", plan.Unset, unset)
		}
		check := claudeDoctorCheck(t, "setup", files, env)
		fix := "unset OTEL_EXPORTER_OTLP_LOGS_ENDPOINT, OTEL_EXPORTER_OTLP_LOGS_PROTOCOL in the shell that starts " + claudeAdapterUnderTest(t).Name()
		if check.Status != doctor.Fail || !strings.HasPrefix(check.Fix, fix) || strings.Contains(check.Fix, "--force") {
			t.Errorf("setup check after adopting values from the environment = %+v", check)
		}
	})

	t.Run("--adopt-existing: a value Ember cannot run with is a conflict on its key", func(t *testing.T) {
		env := map[string]string{
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "https://logs.example",
			"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "grpc",
		}
		plan := claudeSetupPlan(t, memFiles{}, env, claudeOptions{adopt: true})
		want := `export.logs.endpoint: "https://logs.example" is not host:port for grpc`
		if len(plan.Conflicts) != 1 || plan.Conflicts[0].File != "environment variable OTEL_EXPORTER_OTLP_LOGS_ENDPOINT" ||
			plan.Conflicts[0].Key != "env.OTEL_EXPORTER_OTLP_LOGS_ENDPOINT" || plan.Conflicts[0].Current != "https://logs.example" ||
			!strings.HasPrefix(plan.Conflicts[0].Wanted, want) {
			t.Errorf("conflicts = %+v, want one for the logs endpoint: %s", plan.Conflicts, want)
		}
		env["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"] = "https://logs.example:4317"
		if plan := claudeSetupPlan(t, memFiles{}, env, claudeOptions{adopt: true}); len(plan.Conflicts) > 0 {
			t.Errorf("with a port: conflicts %+v", plan.Conflicts)
		}
		// Every signal has its own endpoint, so only the shared export keeps the generic one.
		env = map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT":         "otlp.example:4317",
			"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":  "https://traces.example",
			"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "https://metrics.example",
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":    "https://logs.example",
		}
		plan = claudeSetupPlan(t, memFiles{}, env, claudeOptions{adopt: true})
		if len(plan.Conflicts) != 1 || plan.Conflicts[0].Key != "env.OTEL_EXPORTER_OTLP_ENDPOINT" ||
			!strings.HasPrefix(plan.Conflicts[0].Wanted, "export.endpoint: ") {
			t.Errorf("conflicts = %+v, want one for the generic endpoint", plan.Conflicts)
		}
		// A protocol Ember does not take is named where Claude Code reads it: the environment, else settings.json.
		settings := memFiles{claudeSettings: []byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://otlp.example","OTEL_EXPORTER_OTLP_PROTOCOL":"http/json"}}`)}
		for _, c := range []struct {
			env  map[string]string
			file string
		}{
			{map[string]string{}, claudeSettings},
			{map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"}, "environment variable OTEL_EXPORTER_OTLP_PROTOCOL"},
		} {
			plan := claudeSetupPlan(t, settings, c.env, claudeOptions{adopt: true})
			if len(plan.Conflicts) != 1 || plan.Conflicts[0].File != c.file || plan.Conflicts[0].Key != "env.OTEL_EXPORTER_OTLP_PROTOCOL" ||
				plan.Conflicts[0].Current != "http/json" || !strings.HasPrefix(plan.Conflicts[0].Wanted, "export.protocol: ") {
				t.Errorf("protocol in %s: conflicts = %+v, want one for its protocol", c.file, plan.Conflicts)
			}
		}
	})

	t.Run("--adopt-existing: another harness's destination for a signal is a conflict", func(t *testing.T) {
		for name, settings := range map[string]string{
			"another signal's endpoint":                 `{"env":{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://traces.example"}}`,
			"the same generic endpoint, another traces": `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://other.example","OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://traces.example"}}`,
		} {
			t.Run(name, func(t *testing.T) {
				files := memFiles{claudeSettings: []byte(settings)}
				env := map[string]string{"FAKE_INSTALLED": "1", "FAKE_OTEL_ENDPOINT": "https://other.example"}
				plan := claudeSetupPlan(t, files, env, claudeOptions{adopt: true, others: []harness.Adapter{harnesstest.NewFake()}})
				if len(plan.Conflicts) != 1 || plan.Conflicts[0].Key != "FAKE_OTEL_ENDPOINT" ||
					!strings.HasPrefix(plan.Conflicts[0].Wanted, "https://traces.example, adopted from "+claudeSettings) {
					t.Errorf("conflicts = %+v, want one for FAKE_OTEL_ENDPOINT", plan.Conflicts)
				}
			})
		}
	})

	t.Run("--adopt-existing reads each setting where Claude Code does", func(t *testing.T) {
		// The environment wins over settings.json, a signal without its own protocol or headers uses the generic ones,
		// and each setting is read on its own, wherever the endpoint came from.
		settings := `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://stale.example","OTEL_EXPORTER_OTLP_PROTOCOL":"grpc",` +
			`"OTEL_EXPORTER_OTLP_HEADERS":"Authorization=t","OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://traces.example:4317"}}`
		env := map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://env.example:4317"}
		want := []string{
			"environment variable OTEL_EXPORTER_OTLP_ENDPOINT env.OTEL_EXPORTER_OTLP_ENDPOINT https://env.example:4317 -> " + claudeListen,
			claudeSettings + " env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT https://traces.example:4317 -> " + claudeListen + "/v1/traces",
		}
		plan := claudeSetupPlan(t, memFiles{claudeSettings: []byte(settings)}, env, claudeOptions{})
		if got := conflictLines(plan.Conflicts); !slices.Equal(got, want) {
			t.Errorf("conflicts =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		files := memFiles{claudeSettings: []byte(settings)}
		plan = claudeSetupPlan(t, files, env, claudeOptions{adopt: true})
		if len(plan.Conflicts)+len(plan.Managed) > 0 {
			t.Fatalf("conflicts %+v, managed %+v", plan.Conflicts, plan.Managed)
		}
		claudeApply(t, files, plan)
		auth := func(variable string) map[string]any {
			return map[string]any{"Authorization": "${env:" + variable + "}"}
		}
		wantRendered(t, plan.Config, map[string]map[string]any{
			"otlp_grpc/traces":  {"endpoint": "https://traces.example:4317", "headers": auth("EMBER_EXPORT_TRACES_AUTHORIZATION")},
			"otlp_grpc/metrics": {"endpoint": "https://env.example:4317", "headers": auth("EMBER_EXPORT_AUTHORIZATION")},
		})

		// A stale value in settings.json behind Ember's own in the environment is no conflict, and setup replaces it.
		files = memFiles{claudeSettings: []byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://stale.example"}}`)}
		plan = claudeSetupPlan(t, files, map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": claudeListen}, claudeOptions{})
		if len(plan.Conflicts) > 0 {
			t.Fatalf("conflicts %+v", plan.Conflicts)
		}
		claudeApply(t, files, plan)
		if strings.Contains(string(files[claudeSettings]), "stale.example") {
			t.Errorf("settings.json keeps the stale endpoint:\n%s", files[claudeSettings])
		}
	})

	t.Run("--adopt-existing: one destination named two ways is not a conflict", func(t *testing.T) {
		fake := harnesstest.NewFake()
		for name, tc := range map[string]struct {
			settings string
			env      map[string]string
			others   []harness.Adapter
			traces   string
		}{
			// Another harness's generic OTLP/HTTP base and this one's traces URL reach the same traces endpoint.
			"a generic base and a signal's URL": {`{"env":{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://otel.example/v1/traces"}}`,
				map[string]string{"FAKE_INSTALLED": "1", "FAKE_OTEL_ENDPOINT": "https://otel.example"}, []harness.Adapter{fake}, "https://otel.example/v1/traces"},
			// The generic endpoint naming Ember's current export does not carry traces once traces has its own.
			"the current export behind a signal's own endpoint": {`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://backend.example",` +
				`"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://traces.example"}}`, nil, nil, "https://traces.example"},
		} {
			t.Run(name, func(t *testing.T) {
				plan := claudeSetupPlan(t, memFiles{claudeSettings: []byte(tc.settings)}, tc.env, claudeOptions{adopt: true, others: tc.others})
				if len(plan.Conflicts) > 0 || plan.Config.Export.Traces.Endpoint != tc.traces {
					t.Errorf("conflicts %+v, export %+v", plan.Conflicts, plan.Config.Export)
				}
			})
		}
	})

	t.Run("setup names the environment variables that keep its settings from taking effect", func(t *testing.T) {
		env := map[string]string{"CLAUDE_CODE_ENABLE_TELEMETRY": "0", "OTEL_TRACES_EXPORTER": "none", "OTEL_LOG_USER_PROMPTS": "1", "OTEL_LOGS_EXPORTER": "otlp"}
		for _, opts := range []claudeOptions{{}, {force: true}} {
			plan := claudeSetupPlan(t, memFiles{}, env, opts)
			want := []string{"CLAUDE_CODE_ENABLE_TELEMETRY", "OTEL_TRACES_EXPORTER", "OTEL_LOG_USER_PROMPTS"}
			if len(plan.Conflicts) > 0 || !slices.Equal(plan.Unset, want) {
				t.Errorf("%+v: conflicts %+v, unset %v, want %v", opts, plan.Conflicts, plan.Unset, want)
			}
		}
	})
	t.Run("managed settings decide their signals", func(t *testing.T) {
		for _, tc := range []struct {
			name, managed, decided string
			kept                   []string
		}{
			{"a signal's endpoint", `{"env":{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT":"https://corp.example"}}`,
				"env.OTEL_EXPORTER_OTLP_METRICS_ENDPOINT https://corp.example -> " + claudeListen + "/v1/metrics",
				[]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"}},
			{"the generic protocol", `{"env":{"OTEL_EXPORTER_OTLP_PROTOCOL":"grpc"}}`,
				"env.OTEL_EXPORTER_OTLP_PROTOCOL grpc -> http/protobuf", nil},
		} {
			for _, opts := range []claudeOptions{{}, {force: true}, {adopt: true}} {
				t.Run(fmt.Sprintf("%s force=%t adopt=%t", tc.name, opts.force, opts.adopt), func(t *testing.T) {
					files := memFiles{
						claudeManaged:  []byte(tc.managed),
						claudeSettings: []byte(`{"env":{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT":"https://mine.example"}}`),
					}
					plan := claudeSetupPlan(t, files, nil, opts)
					if got := conflictLines(plan.Managed); !slices.Equal(got, []string{claudeManaged + " " + tc.decided}) || len(plan.Conflicts) > 0 {
						t.Fatalf("%+v: managed %v, conflicts %+v", opts, got, plan.Conflicts)
					}
					claudeApply(t, files, plan)
					settings := string(files[claudeSettings])
					for _, key := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL"} {
						if strings.Contains(settings, `"`+key+`"`) {
							t.Errorf("%+v: setup wrote %s:\n%s", opts, key, settings)
						}
					}
					for _, key := range append(tc.kept, "CLAUDE_CODE_ENABLE_TELEMETRY", "OTEL_LOG_TOOL_CONTENT") {
						if !strings.Contains(settings, `"`+key+`"`) {
							t.Errorf("%+v: setup did not write %s:\n%s", opts, key, settings)
						}
					}
					if !strings.Contains(settings, "https://mine.example") || string(files[claudeManaged]) != tc.managed {
						t.Errorf("%+v: a decided value changed:\n%s", opts, settings)
					}
				})
			}
		}
	})

	t.Run("managed settings leave the user's generic endpoint to the other signals", func(t *testing.T) {
		managed := `{"env":{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT":"https://corp.example"}}`
		settings := `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://mine.example"}}`
		files := memFiles{claudeManaged: []byte(managed), claudeSettings: []byte(settings)}
		plan := claudeSetupPlan(t, files, nil, claudeOptions{})
		want := []string{claudeSettings + " env.OTEL_EXPORTER_OTLP_ENDPOINT https://mine.example -> " + claudeListen}
		if got := conflictLines(plan.Conflicts); !slices.Equal(got, want) {
			t.Errorf("conflicts = %v, want %v", got, want)
		}
		for _, opts := range []claudeOptions{{force: true}, {adopt: true}} {
			files := memFiles{claudeManaged: []byte(managed), claudeSettings: []byte(settings)}
			plan := claudeSetupPlan(t, files, nil, opts)
			if len(plan.Conflicts) > 0 || len(plan.Managed) != 1 {
				t.Fatalf("%+v: conflicts %+v, managed %+v", opts, plan.Conflicts, plan.Managed)
			}
			claudeApply(t, files, plan)
			written := string(files[claudeSettings])
			if !strings.Contains(written, `"OTEL_EXPORTER_OTLP_ENDPOINT": "https://mine.example"`) || !strings.Contains(written, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT") {
				t.Errorf("%+v: settings.json =\n%s", opts, written)
			}
			if !opts.adopt {
				continue
			}
			// A generic OTLP/HTTP endpoint is a base: each signal it carries gets its full URL.
			wantRendered(t, plan.Config, map[string]map[string]any{
				"otlp_http/traces":  {"traces_endpoint": "https://mine.example/v1/traces"},
				"otlp_http/metrics": {"endpoint": "https://backend.example"},
				"otlp_http/logs":    {"logs_endpoint": "https://mine.example/v1/logs"},
			})
		}
	})

	t.Run("managed settings that already name Ember's values decide nothing", func(t *testing.T) {
		files := memFiles{claudeManaged: []byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"` + claudeListen + `","OTEL_EXPORTER_OTLP_PROTOCOL":"http/protobuf"}}`)}
		plan := claudeSetupPlan(t, files, nil, claudeOptions{})
		if len(plan.Conflicts)+len(plan.Managed) > 0 {
			t.Fatalf("conflicts %+v, managed %+v", plan.Conflicts, plan.Managed)
		}
		claudeApply(t, files, plan)
		if check := claudeDoctorCheck(t, "setup", files, nil); check.Status != doctor.OK {
			t.Errorf("setup check = %+v", check)
		}
	})

	t.Run("doctor warns about project and managed settings", func(t *testing.T) {
		files := memFiles{}
		claudeApply(t, files, claudeSetupPlan(t, files, nil, claudeOptions{}))
		if check := claudeDoctorCheck(t, "setup", files, nil); check.Status != doctor.OK {
			t.Fatalf("setup check before any override = %+v", check)
		}
		project := filepath.Join(claudeWorkDir, ".claude", "settings.local.json")
		files[project] = []byte(`{"env":{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":"https://project.example"}}`)
		check := claudeDoctorCheck(t, "setup", files, nil)
		if check.Status != doctor.Warn || !strings.Contains(check.Message, "env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT in "+project) {
			t.Errorf("setup check with a project override = %+v", check)
		}
		delete(files, project)
		files[claudeManaged] = []byte(`{"env":{"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL":"grpc"}}`)
		check = claudeDoctorCheck(t, "setup", files, nil)
		if check.Status != doctor.Warn || !strings.Contains(check.Message, "env.OTEL_EXPORTER_OTLP_TRACES_PROTOCOL in "+claudeManaged) {
			t.Errorf("setup check with a managed protocol = %+v", check)
		}
		files[claudeManaged] = []byte(`{"env":{"OTEL_LOG_USER_PROMPTS":"1","CLAUDE_CODE_ENABLE_TELEMETRY":"0"}}`)
		for id, key := range map[string]string{"setup": "CLAUDE_CODE_ENABLE_TELEMETRY", "content": "OTEL_LOG_USER_PROMPTS"} {
			check = claudeDoctorCheck(t, id, files, nil)
			if check.Status != doctor.Warn || !strings.Contains(check.Message, "env."+key+" in "+claudeManaged) ||
				!strings.Contains(check.Fix, "ask whoever manages "+claudeManaged+" to set env."+key) {
				t.Errorf("%s check with managed %s = %+v", id, key, check)
			}
		}
	})

}

// claudeOptions are setup's flags, and the adapters set up after Claude Code's.
type claudeOptions struct {
	adopt, force bool
	others       []harness.Adapter
}

// claudeEnv is a Linux machine with Claude Code on PATH, started in claudeWorkDir with env as its environment.
func claudeEnv(env map[string]string) harness.Env {
	return harness.Env{
		Home: claudeHome, OS: "linux", Dir: claudeWorkDir,
		Getenv:   func(name string) string { return env[name] },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
}

func claudeSetupPlan(t *testing.T, files memFiles, env map[string]string, opts claudeOptions) setup.Plan {
	t.Helper()
	plan, err := setup.Build(setup.Request{
		EmberHome: filepath.Join(claudeHome, ".ember"), Env: claudeEnv(env),
		Adapters: append([]harness.Adapter{claudeAdapterUnderTest(t)}, opts.others...), Endpoint: "https://backend.example", AdoptExisting: opts.adopt, Force: opts.force,
		Now: claudeNow, Rand: bytes.NewReader(make([]byte, 32)),
		CheckPort: func(string, setup.PortOwner) error { return nil },
	}, files)
	if err != nil {
		t.Fatalf("Build(%+v): %v", opts, err)
	}
	return plan
}

func claudeApply(t *testing.T, files memFiles, plan setup.Plan) {
	t.Helper()
	if _, err := setup.Apply(plan, files, filepath.Join(claudeHome, ".ember"), claudeNow); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

// claudeDoctorCheck runs doctor an hour after setup, with env as its environment, and returns Claude Code's check
// with the given id prefix, such as setup.
func claudeDoctorCheck(t *testing.T, id string, files memFiles, env map[string]string) doctor.Check {
	t.Helper()
	checks := doctor.Run(context.Background(), doctor.Request{
		EmberHome: filepath.Join(claudeHome, ".ember"), Env: claudeEnv(env), Adapters: []harness.Adapter{claudeAdapterUnderTest(t)},
		LookupEnv: func(string) (string, bool) { return "", false }, Now: claudeNow.Add(time.Hour),
	}, files, offlineNetwork{})
	id += "." + claudeAdapterUnderTest(t).Name()
	for _, c := range checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no %s check in %+v", id, checks)
	return doctor.Check{}
}

// wantRendered checks the rendered exporters named in want, apart from their compression and TLS settings.
func wantRendered(t *testing.T, cfg config.Config, want map[string]map[string]any) {
	t.Helper()
	lookup := func(string) (string, bool) { return "", false }
	exporters := config.Render(cfg, config.RenderOptions{EmberHome: filepath.Join(claudeHome, ".ember"), Lookup: lookup})["exporters"].(map[string]any)
	for name, fields := range want {
		exporter, _ := exporters[name].(map[string]any)
		got := maps.Clone(exporter)
		delete(got, "compression")
		delete(got, "tls")
		if !reflect.DeepEqual(got, fields) {
			t.Errorf("exporter %s = %v, want %v", name, got, fields)
		}
	}
}

func conflictLines(conflicts []setup.Conflict) []string {
	lines := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		lines = append(lines, c.File+" "+c.Key+" "+c.Current+" -> "+c.Wanted)
	}
	return lines
}

func TestMemFilesContract(t *testing.T) {
	doctortest.RunFiles(t, func(*testing.T) (doctor.Files, string, func(string, string) error) {
		return memFiles{}, claudeHome, nil
	})
}

// memFiles is doctor.Files in memory, keyed by absolute path; every file has mode 0644.
type memFiles map[string][]byte

func (m memFiles) ReadFile(name string) ([]byte, error) {
	data, ok := m[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return slices.Clone(data), nil
}

func (m memFiles) Perm(name string) (fs.FileMode, error) {
	if _, ok := m[name]; !ok {
		return 0, fs.ErrNotExist
	}
	return 0o644, nil
}

// Mode reports a directory for a path that holds files, as ReadDir lists it.
func (m memFiles) Mode(name string) (fs.FileMode, error) {
	if _, err := m.ReadDir(name); err == nil {
		return fs.ModeDir | 0o755, nil
	}
	return m.Perm(name)
}

func (m memFiles) WriteFile(name string, data []byte, _ fs.FileMode) error {
	m[name] = slices.Clone(data)
	return nil
}

func (m memFiles) Remove(name string) error {
	delete(m, name)
	return nil
}

func (m memFiles) ReadDir(name string) ([]string, error) {
	var names []string
	for path := range m {
		if rest, ok := strings.CutPrefix(path, name+string(filepath.Separator)); ok {
			first, _, _ := strings.Cut(rest, string(filepath.Separator))
			names = append(names, first)
		}
	}
	if len(names) == 0 {
		return nil, fs.ErrNotExist
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// offlineNetwork has no Ember answering and reaches every endpoint.
type offlineNetwork struct{}

func (offlineNetwork) Status(context.Context, string) (doctor.Agent, error) {
	return doctor.Agent{}, errors.New("connection refused")
}

func (offlineNetwork) CheckPort(string, setup.PortOwner) error { return nil }

func (offlineNetwork) Reach(context.Context, string, string) error { return nil }
