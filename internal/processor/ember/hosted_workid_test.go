package ember

import (
	"context"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

func TestNativeResourceWorkIDAuthority(t *testing.T) {
	key := registry.Key{Harness: "synthetic", RunID: "run"}

	t.Run("span updates registry and overrides later file snapshots", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		traces, resource := testTraces()
		resource.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		span := addSpan(resource, testTrace(1), testSpan(1), pcommon.SpanID{}, "invoke_agent", "run")
		processTestTraces(t, p, traces)

		if got := stringAttr(span.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("native span work id = %q", got)
		}
		if got, ok := p.registry.WorkID(key); !ok || got != "ISSUE-123" {
			t.Fatalf("registry native work id = %q, %v", got, ok)
		}
		stored, _ := p.registry.Get(key)
		stored.WorkID = "file-fallback"
		p.registry.Put(stored)
		stored, _ = p.registry.Get(key)
		if stored.WorkID != "ISSUE-123" {
			t.Fatalf("file snapshot replaced native work id with %q", stored.WorkID)
		}
	})

	t.Run("log records native resource id", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		logs := plog.NewLogs()
		resource := logs.ResourceLogs().AppendEmpty()
		testResource().CopyTo(resource.Resource())
		resource.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		record := resource.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		record.Attributes().PutStr("session.id", "run")
		if err := p.processLogs(context.Background(), logs); err != nil {
			t.Fatal(err)
		}
		if got := stringAttr(record.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("native log work id = %q", got)
		}
		if got, ok := p.registry.WorkID(key); !ok || got != "ISSUE-123" {
			t.Fatalf("registry native work id = %q, %v", got, ok)
		}
	})

	t.Run("metric points record native resource id", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		metrics := pmetric.NewMetrics()
		resource := metrics.ResourceMetrics().AppendEmpty()
		testResource().CopyTo(resource.Resource())
		resource.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		point := resource.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
		point.Attributes().PutStr("session.id", "run")
		if err := p.processMetrics(context.Background(), metrics); err != nil {
			t.Fatal(err)
		}
		if got := stringAttr(point.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("native metric work id = %q", got)
		}
		if got, ok := p.registry.WorkID(key); !ok || got != "ISSUE-123" {
			t.Fatalf("registry native work id = %q, %v", got, ok)
		}
	})

	t.Run("unresolved log records native work id for later discovery", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		logs := plog.NewLogs()
		resource := logs.ResourceLogs().AppendEmpty()
		testResource().CopyTo(resource.Resource())
		resource.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		record := resource.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		record.Attributes().PutStr("session.id", "run")
		if err := p.processLogs(context.Background(), logs); err != nil {
			t.Fatal(err)
		}
		if got, ok := p.registry.WorkID(key); !ok || got != "ISSUE-123" {
			t.Fatalf("unresolved log native work id = %q, %v", got, ok)
		}
		if _, ok := record.Attributes().Get("ember.work.id"); ok {
			t.Fatal("unresolved log was enriched before run discovery")
		}
	})

	t.Run("unresolved metric records native work id for later discovery", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		metrics := pmetric.NewMetrics()
		resource := metrics.ResourceMetrics().AppendEmpty()
		testResource().CopyTo(resource.Resource())
		resource.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		point := resource.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
		point.Attributes().PutStr("session.id", "run")
		if err := p.processMetrics(context.Background(), metrics); err != nil {
			t.Fatal(err)
		}
		if got, ok := p.registry.WorkID(key); !ok || got != "ISSUE-123" {
			t.Fatalf("unresolved metric native work id = %q, %v", got, ok)
		}
		if _, ok := point.Attributes().Get("ember.work.id"); ok {
			t.Fatal("unresolved metric was enriched before run discovery")
		}
	})
	t.Run("id-less span resources use a later native override", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		traces, first := testTraces()
		withoutID := addSpan(first, testTrace(41), testSpan(1), pcommon.SpanID{}, "invoke_agent", "run")
		later := traces.ResourceSpans().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		withID := addSpan(later, testTrace(42), testSpan(2), pcommon.SpanID{}, "invoke_agent", "run")
		processTestTraces(t, p, traces)
		for _, span := range []ptrace.Span{withoutID, withID} {
			if got := stringAttr(span.Attributes(), "ember.work.id"); got != "ISSUE-123" {
				t.Fatalf("span work id = %q, want later native override", got)
			}
		}
	})

	t.Run("base fallback refreshes earlier trace groups", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		traces, first := testTraces()
		withoutID := addSpan(first, testTrace(51), testSpan(1), pcommon.SpanID{}, "invoke_agent", "run")
		later := traces.ResourceSpans().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		withID := addSpan(later, testTrace(52), testSpan(2), pcommon.SpanID{}, "invoke_agent", "run")
		withID.Attributes().PutStr("agent.id", "child")
		processTestTraces(t, p, traces)
		for _, span := range []ptrace.Span{withoutID, withID} {
			if got := stringAttr(span.Attributes(), "ember.work.id"); got != "ISSUE-123" {
				t.Fatalf("base-fallback span work id = %q, want native override", got)
			}
		}
	})
	t.Run("composite parent does not inherit speculative base override", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "parent")
		testSnapshot(p, "parent/child")
		traces, first := testTraces()
		base := addSpan(first, testTrace(61), testSpan(1), pcommon.SpanID{}, "invoke_agent", "parent")
		later := traces.ResourceSpans().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		addSpan(later, testTrace(62), testSpan(2), pcommon.SpanID{}, "invoke_agent", "parent").Attributes().PutStr("agent.id", "child")
		child := addSpan(later, testTrace(62), testSpan(3), testSpan(2), "child", "parent")
		processTestTraces(t, p, traces)
		if got := stringAttr(base.Attributes(), "ember.work.id"); got != "work-1" {
			t.Fatalf("base span received speculative work id %q", got)
		}
		if got := stringAttr(child.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("composite child work id = %q", got)
		}
		if got, ok := p.registry.WorkID(registry.Key{Harness: "synthetic", RunID: "parent"}); ok {
			t.Fatalf("base run received speculative native work id %q", got)
		}
	})
	t.Run("descendants inherit a later parent override", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "parent")
		testSnapshot(p, "parent/child")
		childKey := registry.Key{Harness: "synthetic", RunID: "parent/child"}
		parentKey := registry.Key{Harness: "synthetic", RunID: "parent"}
		p.registry.RecordParent(childKey, parentKey, "spawn")
		stored, _ := p.registry.Get(childKey)
		stored.Run.Parent = &harness.ParentRef{SessionID: "parent", ToolCallID: "spawn"}
		p.registry.Put(stored)
		traces, first := testTraces()
		child := addSpan(first, testTrace(71), testSpan(1), pcommon.SpanID{}, "invoke_agent", "parent")
		child.Attributes().PutStr("agent.id", "child")
		later := traces.ResourceSpans().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		parent := addSpan(later, testTrace(72), testSpan(2), pcommon.SpanID{}, "invoke_agent", "parent")
		processTestTraces(t, p, traces)
		if got := stringAttr(child.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("descendant retained fallback work id %q", got)
		}
		if got := stringAttr(parent.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("parent work id = %q", got)
		}
		if got, ok := p.registry.WorkID(childKey); ok {
			t.Fatalf("descendant became an independent native authority with %q", got)
		}
	})
	t.Run("forest-only descendants inherit a later parent override", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "parent")
		testSnapshot(p, "parent/child")
		childKey := registry.Key{Harness: "synthetic", RunID: "parent/child"}
		stored, _ := p.registry.Get(childKey)
		stored.Run.Parent = &harness.ParentRef{SessionID: "parent"}
		p.registry.Put(stored)
		traces, first := testTraces()
		child := addSpan(first, testTrace(75), testSpan(1), pcommon.SpanID{}, "invoke_agent", "parent")
		child.Attributes().PutStr("agent.id", "child")
		later := traces.ResourceSpans().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		parent := addSpan(later, testTrace(76), testSpan(2), pcommon.SpanID{}, "invoke_agent", "parent")
		processTestTraces(t, p, traces)
		if got := stringAttr(child.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("forest descendant retained fallback work id %q", got)
		}
		if got := stringAttr(parent.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("parent work id = %q", got)
		}
		if got, ok := p.registry.WorkID(childKey); ok {
			t.Fatalf("forest descendant became an independent native authority with %q", got)
		}
	})
	t.Run("later unresolved ancestor refreshes an earlier descendant", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "parent/child")
		childKey := registry.Key{Harness: "synthetic", RunID: "parent/child"}
		parentKey := registry.Key{Harness: "synthetic", RunID: "parent"}
		p.registry.RecordParent(childKey, parentKey, "spawn")
		stored, _ := p.registry.Get(childKey)
		stored.Run.Parent = &harness.ParentRef{SessionID: "parent", ToolCallID: "spawn"}
		p.registry.Put(stored)
		traces, first := testTraces()
		child := addSpan(first, testTrace(73), testSpan(1), pcommon.SpanID{}, "invoke_agent", "parent")
		child.Attributes().PutStr("agent.id", "child")
		later := traces.ResourceSpans().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		parent := addSpan(later, testTrace(74), testSpan(2), pcommon.SpanID{}, "invoke_agent", "parent")
		processTestTraces(t, p, traces)
		if got := stringAttr(child.Attributes(), "ember.work.id"); got != "ISSUE-123" {
			t.Fatalf("descendant did not inherit unresolved parent's work id: %q", got)
		}
		if got, ok := p.registry.WorkID(parentKey); !ok || got != "ISSUE-123" {
			t.Fatalf("unresolved parent native work id = %q, %v", got, ok)
		}
		if _, ok := parent.Attributes().Get("ember.work.id"); ok {
			t.Fatal("unresolved parent was enriched before discovery")
		}
	})
	t.Run("id-less log resources use a later native override", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		logs := plog.NewLogs()
		first := logs.ResourceLogs().AppendEmpty()
		testResource().CopyTo(first.Resource())
		withoutID := first.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		withoutID.Attributes().PutStr("session.id", "run")
		later := logs.ResourceLogs().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		withID := later.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		withID.Attributes().PutStr("session.id", "run")
		if err := p.processLogs(context.Background(), logs); err != nil {
			t.Fatal(err)
		}
		for _, record := range []plog.LogRecord{withoutID, withID} {
			if got := stringAttr(record.Attributes(), "ember.work.id"); got != "ISSUE-123" {
				t.Fatalf("log work id = %q, want later native override", got)
			}
		}
	})

	t.Run("id-less metric resources use a later native override", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		metrics := pmetric.NewMetrics()
		first := metrics.ResourceMetrics().AppendEmpty()
		testResource().CopyTo(first.Resource())
		withoutID := first.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
		withoutID.Attributes().PutStr("session.id", "run")
		later := metrics.ResourceMetrics().AppendEmpty()
		testResource().CopyTo(later.Resource())
		later.Resource().Attributes().PutStr("ember.work.id", "ISSUE-123")
		withID := later.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
		withID.Attributes().PutStr("session.id", "run")
		if err := p.processMetrics(context.Background(), metrics); err != nil {
			t.Fatal(err)
		}
		for _, point := range []pmetric.NumberDataPoint{withoutID, withID} {
			if got := stringAttr(point.Attributes(), "ember.work.id"); got != "ISSUE-123" {
				t.Fatalf("metric work id = %q, want later native override", got)
			}
		}
	})
	t.Run("file fallback is not native authority", func(t *testing.T) {
		p := newTestProcessor(harness.Mapping{})
		testSnapshot(p, "run")
		if _, ok := p.registry.WorkID(key); ok {
			t.Fatal("file snapshot work id was promoted to native authority")
		}
	})
}
