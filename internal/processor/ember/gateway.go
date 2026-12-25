package ember

import (
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/tree"
)

// A gateway remembers a spawn span for spawnTTL, since a spawned agent's first span may arrive long after it, and
// at most spawnLimit of them.
const (
	spawnTTL   = 24 * time.Hour
	spawnLimit = 100_000
)

// gatewayTraces is the processor of a gateway, which has no session files: agents already re-parented and enriched
// their data, so it only links spawned agents to their spawn spans, splits MCP tool names and applies privacy.
func (p *emberProcessor) gatewayTraces(traces ptrace.Traces) error {
	p.countHashKeyMismatch(func(visit func(pcommon.Resource)) {
		for _, rs := range traces.ResourceSpans().All() {
			visit(rs.Resource())
		}
	})
	p.linkSpawns(traces)
	for _, rs := range traces.ResourceSpans().All() {
		adapter, matched := matchResource(p.adapters, rs.Resource())
		if matched {
			for _, scope := range rs.ScopeSpans().All() {
				for _, span := range scope.Spans().All() {
					restoreAndSplitTool(&spanEntry{span: span, resource: rs.Resource(), mapping: adapter.Mapping()}, false)
				}
			}
		}
		if err := p.privacyTraces(rs, adapter, matched); err != nil {
			return err
		}
	}
	return nil
}

func (p *emberProcessor) gatewayLogs(logs plog.Logs) error {
	p.countHashKeyMismatch(func(visit func(pcommon.Resource)) {
		for _, rl := range logs.ResourceLogs().All() {
			visit(rl.Resource())
		}
	})
	for _, rl := range logs.ResourceLogs().All() {
		adapter, matched := matchResource(p.adapters, rl.Resource())
		if err := p.privacyLogs(rl, adapter, matched); err != nil {
			return err
		}
	}
	return nil
}

func (p *emberProcessor) gatewayMetrics(metrics pmetric.Metrics) error {
	p.countHashKeyMismatch(func(visit func(pcommon.Resource)) {
		for _, rm := range metrics.ResourceMetrics().All() {
			visit(rm.Resource())
		}
	})
	for _, rm := range metrics.ResourceMetrics().All() {
		adapter, matched := matchResource(p.adapters, rm.Resource())
		if err := p.privacyMetrics(rm, adapter, matched); err != nil {
			return err
		}
	}
	return nil
}

// countHashKeyMismatch counts a batch once when any of its resources carries a hash key id other than the gateway's.
// Data without an id (sent by something other than an Ember agent) is not counted.
func (p *emberProcessor) countHashKeyMismatch(resources func(func(pcommon.Resource))) {
	own := p.hashKeyID()
	if own == "" {
		return
	}
	mismatch := false
	resources(func(resource pcommon.Resource) {
		if id := stringValue(resource.Attributes(), "ember.hash_key.id"); id != "" && id != own {
			mismatch = true
		}
	})
	if mismatch {
		p.registry.IncHashKeyMismatch()
	}
}

// linkSpawns records every spawn tool span of the batch under the session span id of each agent it spawned, then
// moves those agents' session spans from their orchestrator's session span to the spawn span. An agent whose
// orchestrator ran on another machine knows its parent session but not the spawning tool call, so it was emitted
// under the session span. Only spans in the spawn span's trace move, and no trace id changes; an agent span that
// arrived before its spawn span keeps the session span as parent.
func (p *emberProcessor) linkSpawns(traces ptrace.Traces) {
	spans := func(visit func(ptrace.Span)) {
		for _, rs := range traces.ResourceSpans().All() {
			for _, scope := range rs.ScopeSpans().All() {
				for _, span := range scope.Spans().All() {
					visit(span)
				}
			}
		}
	}
	spans(func(span ptrace.Span) {
		harnessName := stringValue(span.Attributes(), "ember.harness")
		for session := range strings.SplitSeq(stringValue(span.Attributes(), "ember.spawned.session_ids"), ",") {
			if key, ok := sessionSpanKey(span.TraceID(), harnessName, session); ok {
				p.spawns.put(key, remap{moved: true, newTrace: span.TraceID(), newSpan: span.SpanID()})
			}
		}
	})
	spans(func(span ptrace.Span) {
		attrs := span.Attributes()
		harnessName, parentSession := stringValue(attrs, "ember.harness"), stringValue(attrs, "ember.parent.session.id")
		if parentSession == "" || stringValue(attrs, "ember.parent.tool_call.id") != "" {
			return
		}
		own, ok := sessionSpanKey(span.TraceID(), harnessName, stringValue(attrs, "session.id"))
		parent, parentOK := decodeSpan(tree.SessionSpanID(harnessName, parentSession))
		if !ok || !parentOK || span.SpanID() != own.span || span.ParentSpanID() != parent {
			return
		}
		if spawn, found := p.spawns.get(own); found {
			span.SetParentSpanID(spawn.newSpan)
		}
	})
}

// sessionSpanKey is the key of a session's span in trace: its deterministic span id (spec 0001 §5).
func sessionSpanKey(trace pcommon.TraceID, harnessName, session string) (spanKey, bool) {
	if harnessName == "" || session == "" {
		return spanKey{}, false
	}
	span, ok := decodeSpan(tree.SessionSpanID(harnessName, session))
	return spanKey{trace: trace, span: span}, ok
}

func stringValue(attrs pcommon.Map, key string) string {
	value, ok := attrs.Get(key)
	if !ok || value.Type() != pcommon.ValueTypeStr {
		return ""
	}
	return value.Str()
}
