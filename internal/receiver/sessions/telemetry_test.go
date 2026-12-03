package sessions

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/crucibledx/ember/internal/extension/registry"
)

// mcpSessionID names the synthetic Droid session in testdata/mcp-session: one MCP tool call
// (github___create_issue) and one built-in tool call (Read), with no host id on the session.
const mcpSessionID = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c"

type telemetrySinks struct {
	traces  *consumertest.TracesSink
	logs    *consumertest.LogsSink
	metrics *consumertest.MetricsSink
}

func TestReceiverEmitsResourceAndMCPSplit(t *testing.T) {
	const version = "1.2.3-test"
	sinks := startMCPSessionReceiver(t, version)
	hostName, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"service.name": "ember", "service.version": version, "service.instance.id": mcpSessionID,
		"host.name": hostName, "os.type": runtime.GOOS, "host.arch": runtime.GOARCH,
	}
	var resources []pcommon.Map
	var scopeVersions []string
	for _, batch := range sinks.traces.AllTraces() {
		for _, resource := range batch.ResourceSpans().All() {
			resources = append(resources, resource.Resource().Attributes())
			for _, scope := range resource.ScopeSpans().All() {
				scopeVersions = append(scopeVersions, scope.Scope().Version())
			}
		}
	}
	for _, batch := range sinks.logs.AllLogs() {
		for _, resource := range batch.ResourceLogs().All() {
			resources = append(resources, resource.Resource().Attributes())
			for _, scope := range resource.ScopeLogs().All() {
				scopeVersions = append(scopeVersions, scope.Scope().Version())
			}
		}
	}
	for _, batch := range sinks.metrics.AllMetrics() {
		for _, resource := range batch.ResourceMetrics().All() {
			resources = append(resources, resource.Resource().Attributes())
			for _, scope := range resource.ScopeMetrics().All() {
				scopeVersions = append(scopeVersions, scope.Scope().Version())
			}
		}
	}
	if sinks.traces.SpanCount() == 0 || sinks.logs.LogRecordCount() == 0 || sinks.metrics.DataPointCount() == 0 {
		t.Fatalf("spans=%d logs=%d points=%d, want every signal emitted", sinks.traces.SpanCount(), sinks.logs.LogRecordCount(), sinks.metrics.DataPointCount())
	}
	for _, attrs := range resources {
		for key, value := range want {
			if got, ok := attrs.Get(key); !ok || got.Str() != value {
				t.Errorf("resource %s = %q (present %v), want %q", key, got.Str(), ok, value)
			}
		}
	}
	for _, got := range scopeVersions {
		if got != version {
			t.Errorf("scope version = %q, want %q", got, version)
		}
	}
	assertToolSpansSplit(t, sinks.traces)
	assertToolCallsSplit(t, sinks.metrics)
}

func assertToolSpansSplit(t *testing.T, sink *consumertest.TracesSink) {
	t.Helper()
	got := map[string]pcommon.Map{}
	for _, batch := range sink.AllTraces() {
		for _, resource := range batch.ResourceSpans().All() {
			for _, scope := range resource.ScopeSpans().All() {
				for _, span := range scope.Spans().All() {
					if name, ok := span.Attributes().Get("gen_ai.tool.name"); ok {
						got[name.Str()] = span.Attributes()
					}
				}
			}
		}
	}
	assertMCPSplit(t, "tool span", got)
}

func assertToolCallsSplit(t *testing.T, sink *consumertest.MetricsSink) {
	t.Helper()
	got := map[string]pcommon.Map{}
	for _, batch := range sink.AllMetrics() {
		for _, resource := range batch.ResourceMetrics().All() {
			for _, scope := range resource.ScopeMetrics().All() {
				for _, metric := range scope.Metrics().All() {
					if metric.Name() != "ember.tool.calls" {
						continue
					}
					for _, point := range metric.Sum().DataPoints().All() {
						name, _ := point.Attributes().Get("gen_ai.tool.name")
						got[name.Str()] = point.Attributes()
					}
				}
			}
		}
	}
	assertMCPSplit(t, "ember.tool.calls point", got)
}

func assertMCPSplit(t *testing.T, what string, byTool map[string]pcommon.Map) {
	t.Helper()
	mcp, ok := byTool["github___create_issue"]
	if !ok {
		t.Fatalf("no %s for github___create_issue in %v", what, byTool)
	}
	for key, value := range map[string]string{"ember.mcp.server": "github", "ember.mcp.tool": "create_issue"} {
		if got, ok := mcp.Get(key); !ok || got.Str() != value {
			t.Errorf("%s %s = %q (present %v), want %q", what, key, got.Str(), ok, value)
		}
	}
	builtin, ok := byTool["Read"]
	if !ok {
		t.Fatalf("no %s for Read in %v", what, byTool)
	}
	for _, key := range []string{"ember.mcp.server", "ember.mcp.tool"} {
		if got, ok := builtin.Get(key); ok {
			t.Errorf("%s for Read has %s = %q, want none", what, key, got.Str())
		}
	}
}

// startMCPSessionReceiver runs the receiver as the collector creates it, with the registered adapters and the
// given build version, over a home directory holding testdata/mcp-session, and returns what it emitted. Start runs
// the first poll in the background, so the test polls once itself before Shutdown cancels the loop.
func startMCPSessionReceiver(t *testing.T, version string) telemetrySinks {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	if err := os.CopyFS(home, os.DirFS(filepath.Join("testdata", "mcp-session"))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	extensionFactory := registry.NewFactory()
	registryID := component.MustNewID("ember")
	ext, err := extensionFactory.Create(ctx, extensiontest.NewNopSettings(registryID.Type()), extensionFactory.CreateDefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	host := registryHost{extensions: map[component.ID]component.Component{registryID: ext}}
	if err = ext.Start(ctx, host); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Shutdown(context.Background()) })
	cfg := createDefaultConfig().(*Config)
	cfg.Home = filepath.Join(home, ".ember")
	cfg.Poll = time.Hour
	settings := receivertest.NewNopSettings(metadataType())
	settings.BuildInfo.Version = version
	sinks := telemetrySinks{traces: &consumertest.TracesSink{}, logs: &consumertest.LogsSink{}, metrics: &consumertest.MetricsSink{}}
	factory := NewFactory()
	traces, err := factory.CreateTraces(ctx, settings, cfg, sinks.traces)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = factory.CreateLogs(ctx, settings, cfg, sinks.logs); err != nil {
		t.Fatal(err)
	}
	if _, err = factory.CreateMetrics(ctx, settings, cfg, sinks.metrics); err != nil {
		t.Fatal(err)
	}
	receiver := traces.(*sessionReceiver)
	receiver.core.now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	if err = traces.Start(ctx, host); err != nil {
		t.Fatal(err)
	}
	if err = receiver.core.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if err = traces.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	return sinks
}
