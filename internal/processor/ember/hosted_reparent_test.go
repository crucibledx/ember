package ember

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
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

func TestReparentResolveErrorDoesNotRestoreStaleParent(t *testing.T) {
	for _, publishFresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("publish_fresh_%t", publishFresh), func(t *testing.T) {
			p := newTestProcessor(harness.Mapping{})
			caller := testSnapshot(p, "caller")
			standalone := testSnapshot(p, "child")
			childKey := registry.Key{Harness: "synthetic", RunID: "child"}
			p.resolveFn = func(_ context.Context, _ registry.Key, _ time.Time) (registry.Snapshot, error) {
				if parent, call, ok := p.registry.Parent(childKey); ok && publishFresh {
					fresh := standalone
					fresh.TraceID = caller.TraceID
					fresh.RootSessionID = "caller"
					fresh.Run.Parent = &harness.ParentRef{SessionID: parent.RunID, ToolCallID: call}
					p.registry.Put(fresh)
				}
				return registry.Snapshot{}, errors.New("resolver unavailable")
			}
			traces, first := testTraces()
			addSpan(first, testTrace(85), testSpan(1), pcommon.SpanID{}, "caller", "caller")
			firstChild := addSpan(first, testTrace(85), testSpan(2), testSpan(1), "child", "child")
			later := traces.ResourceSpans().AppendEmpty()
			testResource().CopyTo(later.Resource())
			secondRoot := addSpan(later, testTrace(86), testSpan(3), pcommon.SpanID{}, "child", "child")

			processTestTraces(t, p, traces)

			callerTrace, _ := decodeTrace(caller.TraceID)
			if publishFresh {
				if firstChild.TraceID() != callerTrace || secondRoot.TraceID() != callerTrace {
					t.Fatalf("fresh snapshot published before error was ignored: first=%s second=%s", firstChild.TraceID(), secondRoot.TraceID())
				}
				return
			}
			if firstChild.TraceID() != callerTrace {
				t.Fatalf("inbound remap was discarded after resolver error: %s", firstChild.TraceID())
			}
			if secondRoot.TraceID() != testTrace(86) {
				t.Fatalf("stale parent snapshot used after resolver error: %s", secondRoot.TraceID())
			}
			for _, span := range []ptrace.Span{firstChild, secondRoot} {
				if _, ok := span.Attributes().Get("ember.work.id"); ok {
					t.Fatal("span with stale lineage was enriched")
				}
			}
		})
	}
}
func TestRemapLinksUsesRefreshedSnapshotTrace(t *testing.T) {
	p := newTestProcessor(harness.Mapping{})
	caller := testSnapshot(p, "caller")
	standalone := testSnapshot(p, "child")
	childKey := registry.Key{Harness: "synthetic", RunID: "child"}
	callerKey := registry.Key{Harness: "synthetic", RunID: "caller"}
	p.registry.RecordParent(childKey, callerKey, "spawn")
	p.resolveFn = func(_ context.Context, _ registry.Key, _ time.Time) (registry.Snapshot, error) {
		resolved := standalone
		resolved.TraceID = caller.TraceID
		resolved.RootSessionID = "caller"
		resolved.Run.Parent = &harness.ParentRef{SessionID: "caller", ToolCallID: "spawn"}
		p.registry.Put(resolved)
		return resolved, nil
	}
	_, resource := testTraces()
	span := addSpan(resource, testTrace(87), testSpan(1), pcommon.SpanID{}, "tool child", "child")
	entry := &spanEntry{span: span, registry: p.registry, key: childKey, snapshot: standalone, known: true, enrich: true,
		fileLink: &registry.SpanRef{SpanID: tree.ToolSpanID("synthetic", "spawn")}}
	if !p.refreshPlacementSnapshot(context.Background(), entry) {
		t.Fatal("parent snapshot refresh failed")
	}
	p.remapLinks(entry)
	wantTrace, _ := decodeTrace(caller.TraceID)
	if span.Links().Len() != 1 || span.Links().At(0).TraceID() != wantTrace {
		t.Fatalf("file tool link did not use refreshed caller trace: links=%d", span.Links().Len())
	}
}
func TestReparentRefreshFailurePreservesCommittedFileToolLink(t *testing.T) {
	p := newTestProcessor(harness.Mapping{})
	caller := testSnapshot(p, "caller")
	standalone := testSnapshot(p, "child")
	childKey := registry.Key{Harness: "synthetic", RunID: "child"}
	file := registry.SpanRef{TraceID: standalone.TraceID, SpanID: tree.ToolSpanID("synthetic", "spawn")}
	p.registry.RestoreFile(childKey, "spawn", file)
	p.resolveFn = func(context.Context, registry.Key, time.Time) (registry.Snapshot, error) {
		return registry.Snapshot{}, errors.New("resolver unavailable")
	}
	traces, resource := testTraces()
	addSpan(resource, testTrace(88), testSpan(1), pcommon.SpanID{}, "caller", "caller")
	child := addSpan(resource, testTrace(88), testSpan(2), testSpan(1), "tool child", "child")
	child.Attributes().PutStr("call.id", "spawn")

	processTestTraces(t, p, traces)

	callerTrace, _ := decodeTrace(caller.TraceID)
	fileTrace, _ := decodeTrace(file.TraceID)
	fileSpan, _ := decodeSpan(file.SpanID)
	if child.TraceID() != callerTrace {
		t.Fatalf("inbound tool lost caller remap: %s", child.TraceID())
	}
	if child.Links().Len() != 1 || child.Links().At(0).TraceID() != fileTrace || child.Links().At(0).SpanID() != fileSpan {
		t.Fatalf("committed file tool link was not preserved: links=%d", child.Links().Len())
	}
	if _, ok := child.Attributes().Get("ember.work.id"); ok {
		t.Fatal("tool span with stale lineage was enriched")
	}
}
func TestReparentRefreshesTimestampCoveredParentSnapshot(t *testing.T) {
	p := newTestProcessor(harness.Mapping{})
	caller := testSnapshot(p, "caller")
	standalone := testSnapshot(p, "child")
	childKey := registry.Key{Harness: "synthetic", RunID: "child"}
	parentSeen := false
	p.resolveFn = func(_ context.Context, _ registry.Key, _ time.Time) (registry.Snapshot, error) {
		resolved := standalone
		if parent, call, ok := p.registry.Parent(childKey); ok && parent.RunID == "caller" {
			parentSeen = true
			resolved.TraceID = caller.TraceID
			resolved.RootSessionID = "caller"
			resolved.Run.Parent = &harness.ParentRef{SessionID: "caller", ToolCallID: call}
		}
		p.registry.Put(resolved)
		return resolved, nil
	}
	traces, first := testTraces()
	addSpan(first, testTrace(83), testSpan(1), pcommon.SpanID{}, "caller", "caller")
	firstChild := addSpan(first, testTrace(83), testSpan(2), testSpan(1), "child", "child")
	secondRoot := addSpan(first, testTrace(83), testSpan(3), pcommon.SpanID{}, "child", "child")

	processTestTraces(t, p, traces)

	wantTrace, _ := decodeTrace(caller.TraceID)
	if !parentSeen || firstChild.TraceID() != wantTrace || secondRoot.TraceID() != wantTrace {
		t.Fatalf("covered parent refresh parentSeen=%v first=%s second=%s want=%s", parentSeen, firstChild.TraceID(), secondRoot.TraceID(), wantTrace)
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
		if parent, call, ok := p.registry.Parent(childKey); ok && parent.RunID == "caller" {
			parentSeen = true
			resolved.TraceID = caller.TraceID
			resolved.RootSessionID = "caller"
			resolved.Run.Parent = &harness.ParentRef{SessionID: "caller", ToolCallID: call}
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
