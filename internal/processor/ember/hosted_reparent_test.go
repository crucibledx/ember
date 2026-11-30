package ember

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

func TestReparentChildFirstPrefersParentRun(t *testing.T) {
	p := newTestProcessor(harness.Mapping{})
	base := testSnapshot(p, "parent")
	composite := testSnapshot(p, "parent/child")
	traces, resource := testTraces()
	child := addSpan(resource, testTrace(31), testSpan(2), testSpan(1), "child", "parent")
	parent := addSpan(resource, testTrace(31), testSpan(1), pcommon.SpanID{}, "parent", "parent")
	parent.Attributes().PutStr("agent.id", "child")

	processTestTraces(t, p, traces)

	wantTrace, _ := decodeTrace(composite.TraceID)
	if child.TraceID() != wantTrace || child.ParentSpanID() != parent.SpanID() {
		t.Fatalf("child placement = %s/%s, want composite trace %s under parent %s", child.TraceID(), child.ParentSpanID(), wantTrace, parent.SpanID())
	}
	baseKey := registry.Key{Harness: "synthetic", RunID: base.Run.SessionID}
	if parentKey, call, ok := p.registry.Parent(baseKey); ok {
		t.Fatalf("base session recorded as its own child: parent=%v call=%q", parentKey, call)
	}
}

func TestReparentBaseFallbackPrecedesGroupRoot(t *testing.T) {
	p := newTestProcessor(harness.Mapping{})
	parentSnapshot := testSnapshot(p, "parent")
	testSnapshot(p, "other")
	traces, resource := testTraces()
	grandchild := addSpan(resource, testTrace(32), testSpan(3), testSpan(1), "grandchild", "")
	addSpan(resource, testTrace(32), testSpan(2), pcommon.SpanID{}, "other", "other")
	parent := addSpan(resource, testTrace(32), testSpan(1), pcommon.SpanID{}, "parent", "parent")
	parent.Attributes().PutStr("agent.id", "child")

	processTestTraces(t, p, traces)

	wantTrace, _ := decodeTrace(parentSnapshot.TraceID)
	if grandchild.TraceID() != wantTrace || grandchild.ParentSpanID() != parent.SpanID() {
		t.Fatalf("grandchild placement = %s/%s, want base parent %s under %s", grandchild.TraceID(), grandchild.ParentSpanID(), wantTrace, parent.SpanID())
	}
}

func TestReparentParentPropagationPrecedesLaterGroupResolution(t *testing.T) {
	p := newTestProcessor(harness.Mapping{})
	caller := testSnapshot(p, "caller")
	standalone := testSnapshot(p, "child")
	childKey := registry.Key{Harness: "synthetic", RunID: "child"}
	parentSeen := false
	p.resolveFn = func(_ context.Context, _ registry.Key, _ time.Time) (registry.Snapshot, error) {
		resolved := standalone
		if parent, _, ok := p.registry.Parent(childKey); ok && parent.RunID == "caller" {
			parentSeen = true
			resolved.TraceID = caller.TraceID
			resolved.RootSessionID = "caller"
		}
		p.registry.Put(resolved)
		return resolved, nil
	}
	traces, first := testTraces()
	addSpan(first, testTrace(81), testSpan(1), pcommon.SpanID{}, "caller", "caller")
	firstChild := addSpan(first, testTrace(81), testSpan(2), testSpan(1), "child", "child")
	later := traces.ResourceSpans().AppendEmpty()
	testResource().CopyTo(later.Resource())
	secondRoot := addSpan(later, testTrace(82), testSpan(3), pcommon.SpanID{}, "child", "child")
	secondRoot.SetStartTimestamp(pcommon.NewTimestampFromTime(testBase.Add(3 * time.Hour)))

	processTestTraces(t, p, traces)

	wantTrace, _ := decodeTrace(caller.TraceID)
	if !parentSeen || firstChild.TraceID() != wantTrace || secondRoot.TraceID() != wantTrace {
		t.Fatalf("parent propagation parentSeen=%v first=%s second=%s want=%s", parentSeen, firstChild.TraceID(), secondRoot.TraceID(), wantTrace)
	}
}
