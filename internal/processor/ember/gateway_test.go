package ember

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/privacy"
	"github.com/crucibledx/ember/internal/tree"
)

func newGatewayProcessor() *emberProcessor {
	p := newTestProcessor(harness.Mapping{})
	p.config.Mode = config.ModeGateway
	return p
}

func gatewayTestTraces(t *testing.T, p *emberProcessor, traces ptrace.Traces) {
	t.Helper()
	if err := p.gatewayTraces(traces); err != nil {
		t.Fatal(err)
	}
}

func sessionSpan(t *testing.T, harnessName, session string) pcommon.SpanID {
	t.Helper()
	id, ok := decodeSpan(tree.SessionSpanID(harnessName, session))
	if !ok {
		t.Fatal("session span id does not decode")
	}
	return id
}

// emberSpans is a batch of spans as an agent exports them, on Ember's own resource.
func emberSpans() (ptrace.Traces, ptrace.ResourceSpans) {
	traces := ptrace.NewTraces()
	resource := traces.ResourceSpans().AppendEmpty()
	resource.Resource().Attributes().PutStr("service.name", "ember")
	return traces, resource
}

// addSpawn adds an orchestrator's spawn tool span that spawned the given sessions.
func addSpawn(resource ptrace.ResourceSpans, trace pcommon.TraceID, id pcommon.SpanID, spawned string) ptrace.Span {
	span := addSpan(resource, trace, id, testSpan(1), "execute_tool Task", "orchestrator")
	span.Attributes().PutStr("ember.harness", "synthetic")
	span.Attributes().PutStr("ember.spawned.session_ids", spawned)
	return span
}

// addAgentSession adds the session span of an agent whose orchestrator ran elsewhere: it names its parent session but
// not the spawning call, so it sits under the orchestrator's session span.
func addAgentSession(t *testing.T, resource ptrace.ResourceSpans, trace pcommon.TraceID, session string) ptrace.Span {
	span := addSpan(resource, trace, sessionSpan(t, "synthetic", session), sessionSpan(t, "synthetic", "orchestrator"), "invoke_agent agent", session)
	span.Attributes().PutStr("ember.harness", "synthetic")
	span.Attributes().PutStr("ember.parent.session.id", "orchestrator")
	return span
}

func TestGatewaySpawnLinks(t *testing.T) {
	orchestratorSpan := func(t *testing.T) pcommon.SpanID { return sessionSpan(t, "synthetic", "orchestrator") }

	t.Run("an agent span after its spawn span moves under it in the same trace", func(t *testing.T) {
		p := newGatewayProcessor()
		traces, resource := emberSpans()
		addSpawn(resource, testTrace(1), testSpan(9), "agent-a,agent-b")
		gatewayTestTraces(t, p, traces)
		later, resource := emberSpans()
		first := addAgentSession(t, resource, testTrace(1), "agent-a")
		second := addAgentSession(t, resource, testTrace(1), "agent-b")
		gatewayTestTraces(t, p, later)
		for _, span := range []ptrace.Span{first, second} {
			if span.ParentSpanID() != testSpan(9) || span.TraceID() != testTrace(1) {
				t.Errorf("agent span %s parent %s trace %s, want parent %s in the same trace", span.SpanID(), span.ParentSpanID(), span.TraceID(), testSpan(9))
			}
		}
	})

	t.Run("a spawn span later in the same batch still applies", func(t *testing.T) {
		p := newGatewayProcessor()
		traces, resource := emberSpans()
		agent := addAgentSession(t, resource, testTrace(1), "agent-a")
		addSpawn(resource, testTrace(1), testSpan(9), "agent-a")
		gatewayTestTraces(t, p, traces)
		if agent.ParentSpanID() != testSpan(9) {
			t.Errorf("agent span parent %s, want the spawn span", agent.ParentSpanID())
		}
	})

	t.Run("an agent span before its spawn span stays under the orchestrator session", func(t *testing.T) {
		p := newGatewayProcessor()
		traces, resource := emberSpans()
		agent := addAgentSession(t, resource, testTrace(1), "agent-a")
		gatewayTestTraces(t, p, traces)
		later, resource := emberSpans()
		addSpawn(resource, testTrace(1), testSpan(9), "agent-a")
		gatewayTestTraces(t, p, later)
		if agent.ParentSpanID() != orchestratorSpan(t) {
			t.Errorf("agent span parent %s, want the orchestrator session span", agent.ParentSpanID())
		}
	})

	t.Run("only an agent session span in the spawn span's trace moves", func(t *testing.T) {
		p := newGatewayProcessor()
		traces, resource := emberSpans()
		addSpawn(resource, testTrace(1), testSpan(9), "agent-a")
		gatewayTestTraces(t, p, traces)
		later, resource := emberSpans()
		remote := addAgentSession(t, resource, testTrace(2), "agent-a")
		withCall := addAgentSession(t, resource, testTrace(1), "agent-a")
		withCall.Attributes().PutStr("ember.parent.tool_call.id", "call")
		segment := addAgentSession(t, resource, testTrace(1), "agent-a")
		segment.SetSpanID(testSpan(5))
		moved := addAgentSession(t, resource, testTrace(1), "agent-a")
		moved.SetParentSpanID(testSpan(6))
		gatewayTestTraces(t, p, later)
		if remote.ParentSpanID() != orchestratorSpan(t) || remote.TraceID() != testTrace(2) {
			t.Errorf("a run in another trace was re-parented: parent %s trace %s", remote.ParentSpanID(), remote.TraceID())
		}
		if withCall.ParentSpanID() != orchestratorSpan(t) {
			t.Error("a span that names its spawning call was re-parented")
		}
		if segment.ParentSpanID() != orchestratorSpan(t) {
			t.Error("a span other than the session span was re-parented")
		}
		if moved.ParentSpanID() != testSpan(6) {
			t.Error("a span under something other than the orchestrator session span was re-parented")
		}
	})

	t.Run("a spawn is kept for 24 hours, then forgotten", func(t *testing.T) {
		p := newGatewayProcessor()
		if spawnTTL != 24*time.Hour || p.spawns.limit != 100_000 {
			t.Fatalf("spawns kept for %s, at most %d; want 24h and 100000", spawnTTL, p.spawns.limit)
		}
		now := testBase
		p.spawns.now = func() time.Time { return now }
		traces, resource := emberSpans()
		addSpawn(resource, testTrace(1), testSpan(9), "agent-a,agent-b")
		gatewayTestTraces(t, p, traces)
		now = now.Add(spawnTTL - time.Second)
		before, resource := emberSpans()
		kept := addAgentSession(t, resource, testTrace(1), "agent-a")
		gatewayTestTraces(t, p, before)
		if kept.ParentSpanID() != testSpan(9) {
			t.Error("a spawn within its TTL did not re-parent an agent")
		}
		now = testBase.Add(spawnTTL)
		later, resource := emberSpans()
		agent := addAgentSession(t, resource, testTrace(1), "agent-b")
		gatewayTestTraces(t, p, later)
		if agent.ParentSpanID() != orchestratorSpan(t) {
			t.Error("a spawn older than its TTL re-parented an agent")
		}
	})
}

func TestGatewayLeavesAgentWorkAlone(t *testing.T) {
	p := newGatewayProcessor()
	traces, resource := testTraces()
	span := addSpan(resource, testTrace(1), testSpan(2), testSpan(1), "tool mcp__github__search", "unknown-session")
	span.Attributes().PutStr("tool.name", "mcp__github__search")
	span.Attributes().PutStr("call.id", "call")
	sink := new(consumertest.TracesSink)
	p.nextTraces = sink
	if err := p.ConsumeTraces(context.Background(), traces); err != nil || sink.SpanCount() != 1 {
		t.Fatalf("ConsumeTraces: %v, %d spans passed on", err, sink.SpanCount())
	}
	if span.TraceID() != testTrace(1) || span.SpanID() != testSpan(2) || span.ParentSpanID() != testSpan(1) {
		t.Errorf("gateway moved a native span: %s/%s parent %s", span.TraceID(), span.SpanID(), span.ParentSpanID())
	}
	if got := registryCounter(p.registry, "unresolved"); got != 0 {
		t.Errorf("gateway counted %d unresolved spans; it has no session files to resolve them with", got)
	}
	if _, ok := span.Attributes().Get("ember.harness"); ok {
		t.Error("gateway enriched a native span")
	}
	if stringAttr(span.Attributes(), "ember.mcp.server") != "github" || stringAttr(span.Attributes(), "ember.mcp.tool") != "search" {
		t.Errorf("MCP split missing: %v", span.Attributes().AsRaw())
	}
}

func TestGatewayHashKeys(t *testing.T) {
	newHashing := func() *emberProcessor {
		p := newGatewayProcessor()
		p.config.Privacy.HumanIdentity = privacy.HumanHash
		p.config.Privacy.HashKey = "gateway-key"
		return p
	}
	own := privacy.KeyID("gateway-key")
	traces := func(ids ...string) ptrace.Traces {
		out := ptrace.NewTraces()
		for _, id := range ids {
			resource := out.ResourceSpans().AppendEmpty()
			resource.Resource().Attributes().PutStr("service.name", "ember")
			if id != "" {
				resource.Resource().Attributes().PutStr("ember.hash_key.id", id)
			}
			span := resource.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
			span.Attributes().PutStr("ember.human.started_by", "h1:0011223344556677,slack:U1")
		}
		return out
	}

	t.Run("a batch with another key id counts once and keeps the agent's id", func(t *testing.T) {
		p := newHashing()
		batch := traces(own, "other", "other")
		if err := p.gatewayTraces(batch); err != nil {
			t.Fatal(err)
		}
		if got := registryCounter(p.registry, "hashMismatch"); got != 1 {
			t.Errorf("hash_key_mismatch = %d, want 1 per batch", got)
		}
		if got := stringAttr(batch.ResourceSpans().At(1).Resource().Attributes(), "ember.hash_key.id"); got != "other" {
			t.Errorf("agent's key id replaced by %q", got)
		}
	})

	t.Run("matching, absent or empty key ids are not counted", func(t *testing.T) {
		p := newHashing()
		batch := traces(own, "", "")
		batch.ResourceSpans().At(2).Resource().Attributes().PutStr("ember.hash_key.id", "")
		if err := p.gatewayTraces(batch); err != nil {
			t.Fatal(err)
		}
		if got := registryCounter(p.registry, "hashMismatch"); got != 0 {
			t.Errorf("hash_key_mismatch = %d, want 0", got)
		}
		for i := 1; i < 3; i++ {
			if got := stringAttr(batch.ResourceSpans().At(i).Resource().Attributes(), "ember.hash_key.id"); got != own {
				t.Errorf("resource %d without a key id got %q, want the gateway's %q", i, got, own)
			}
		}
		started := stringAttr(batch.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(), "ember.human.started_by")
		if started == "h1:0011223344556677,slack:U1" || !strings.HasPrefix(started, "h1:0011223344556677,h1:") {
			t.Errorf("started by %q: want the agent-hashed id unchanged and the plain one hashed", started)
		}
	})

	t.Run("logs and metrics count too", func(t *testing.T) {
		p := newHashing()
		logs := plog.NewLogs()
		logs.ResourceLogs().AppendEmpty().Resource().Attributes().PutStr("ember.hash_key.id", "other")
		metrics := pmetric.NewMetrics()
		metrics.ResourceMetrics().AppendEmpty().Resource().Attributes().PutStr("ember.hash_key.id", "other")
		logSink, metricSink := new(consumertest.LogsSink), new(consumertest.MetricsSink)
		p.nextLogs, p.nextMetrics = logSink, metricSink
		if err := p.ConsumeLogs(context.Background(), logs); err != nil || logSink.LogRecordCount() != 0 || len(logSink.AllLogs()) != 1 {
			t.Fatalf("ConsumeLogs: %v, %d batches passed on", err, len(logSink.AllLogs()))
		}
		if err := p.ConsumeMetrics(context.Background(), metrics); err != nil || len(metricSink.AllMetrics()) != 1 {
			t.Fatalf("ConsumeMetrics: %v, %d batches passed on", err, len(metricSink.AllMetrics()))
		}
		if got := registryCounter(p.registry, "hashMismatch"); got != 2 {
			t.Errorf("hash_key_mismatch = %d, want 2", got)
		}
	})
}

func TestConfigMode(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Privacy.HashKey = "key"
	if cfg.Mode != config.ModeAgent || cfg.Validate() != nil {
		t.Fatalf("default mode %q does not validate", cfg.Mode)
	}
	cfg.Mode = "proxy"
	if err := cfg.Validate(); err == nil || err.Error() != "mode must be agent or gateway" {
		t.Errorf("mode proxy: %v", err)
	}
}
