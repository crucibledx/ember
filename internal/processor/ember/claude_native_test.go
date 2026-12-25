package ember

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

// Span names of Claude Code's beta traces. The core never names a harness, so the adapter is found by its tool span.
const (
	claudeInteraction = "claude_code.interaction"
	claudeTool        = "claude_code.tool"
	claudeExecution   = "claude_code.tool.execution"
	claudeBlocked     = "claude_code.tool.blocked_on_user"
	claudeLLM         = "claude_code.llm_request"
)

func TestClaudeNative(t *testing.T) {
	t.Run("interaction under the segment, tool renamed, execution kept under it across batches", func(t *testing.T) {
		p, adapter := newClaudeNativeProcessor(t)
		name := adapter.Name()
		parent := putClaudeRun(p, name, "s", "s", nil, "toolu_bash")
		traces, resource := claudeNativeTraces(adapter)
		interaction := addSpan(resource, testTrace(1), testSpan(1), pcommon.SpanID{}, claudeInteraction, "s")
		tool := addSpan(resource, testTrace(1), testSpan(2), testSpan(1), claudeTool, "s")
		tool.Attributes().PutStr("tool_use_id", "toolu_bash")
		blocked := addSpan(resource, testTrace(1), testSpan(3), testSpan(2), claudeBlocked, "s")
		blocked.Attributes().PutStr("tool_use_id", "toolu_bash")
		processTestTraces(t, p, traces)

		trace := mustTrace(t, parent.TraceID)
		segment := mustSpan(t, tree.SessionSpanID(name, "s"))
		toolID := mustSpan(t, tree.ToolSpanID(name, "toolu_bash"))
		if interaction.TraceID() != trace || interaction.SpanID() != testSpan(1) || interaction.ParentSpanID() != segment {
			t.Errorf("interaction = %s/%s parent %s, want %s/%s parent %s", interaction.TraceID(), interaction.SpanID(), interaction.ParentSpanID(), trace, testSpan(1), segment)
		}
		if tool.TraceID() != trace || tool.SpanID() != toolID || tool.ParentSpanID() != testSpan(1) {
			t.Errorf("tool = %s/%s parent %s, want %s/%s parent %s", tool.TraceID(), tool.SpanID(), tool.ParentSpanID(), trace, toolID, testSpan(1))
		}
		wantChild(t, "same-batch blocked_on_user", blocked, trace, testSpan(3), toolID)

		later, laterResource := claudeNativeTraces(adapter)
		execution := addSpan(laterResource, testTrace(1), testSpan(4), testSpan(2), claudeExecution, "s")
		execution.Attributes().PutStr("tool_use_id", "toolu_bash")
		processTestTraces(t, p, later)
		wantChild(t, "later-batch execution", execution, trace, testSpan(4), toolID)
	})

	t.Run("one beta trace mixing parent and subagent spans", func(t *testing.T) {
		p, adapter := newClaudeNativeProcessor(t)
		name := adapter.Name()
		parent := putClaudeRun(p, name, "s", "s", nil, "toolu_task")
		// The subagent's files do not hold its tool call yet, so only the parent spans place the calls' children.
		subagentRef := &harness.ParentRef{SessionID: "s", ToolCallID: "toolu_task"}
		putClaudeRun(p, name, "s/a1", "s", subagentRef)
		traces, resource := claudeNativeTraces(adapter)
		addSpan(resource, testTrace(2), testSpan(1), pcommon.SpanID{}, claudeInteraction, "s")
		task := addSpan(resource, testTrace(2), testSpan(2), testSpan(1), claudeTool, "s")
		task.Attributes().PutStr("tool_use_id", "toolu_task")
		llm := addSpan(resource, testTrace(2), testSpan(3), testSpan(2), claudeLLM, "s")
		llm.Attributes().PutStr("agent_id", "a1")
		grep := addSpan(resource, testTrace(2), testSpan(4), testSpan(3), claudeTool, "s")
		grep.Attributes().PutStr("agent_id", "a1")
		grep.Attributes().PutStr("tool_use_id", "toolu_grep")
		execution := addSpan(resource, testTrace(2), testSpan(5), testSpan(4), claudeExecution, "s")
		execution.Attributes().PutStr("tool_use_id", "toolu_grep")
		blocked := addSpan(resource, testTrace(2), testSpan(6), testSpan(4), claudeBlocked, "s")
		blocked.Attributes().PutStr("tool_use_id", "toolu_grep")
		processTestTraces(t, p, traces)

		trace := mustTrace(t, parent.TraceID)
		taskID, grepID := mustSpan(t, tree.ToolSpanID(name, "toolu_task")), mustSpan(t, tree.ToolSpanID(name, "toolu_grep"))
		wantKind(t, "parent tool", task, harness.KindAgent)
		wantChild(t, "subagent llm request", llm, trace, testSpan(3), taskID)
		if grep.SpanID() != grepID || grep.ParentSpanID() != testSpan(3) {
			t.Errorf("subagent tool = %s parent %s, want %s parent %s", grep.SpanID(), grep.ParentSpanID(), grepID, testSpan(3))
		}
		for label, span := range map[string]ptrace.Span{"subagent llm request": llm, "subagent tool": grep, "execution": execution, "blocked_on_user": blocked} {
			wantKind(t, label, span, harness.KindSubagent)
		}
		wantChild(t, "execution without agent_id", execution, trace, testSpan(5), grepID)
		wantChild(t, "blocked_on_user without agent_id", blocked, trace, testSpan(6), grepID)

		later, laterResource := claudeNativeTraces(adapter)
		laterExecution := addSpan(laterResource, testTrace(2), testSpan(7), testSpan(4), claudeExecution, "s")
		laterExecution.Attributes().PutStr("tool_use_id", "toolu_grep")
		laterBlocked := addSpan(laterResource, testTrace(2), testSpan(8), testSpan(4), claudeBlocked, "s")
		laterBlocked.Attributes().PutStr("tool_use_id", "toolu_grep")
		processTestTraces(t, p, later)
		for label, span := range map[string]ptrace.Span{"later execution": laterExecution, "later blocked_on_user": laterBlocked} {
			wantKind(t, label, span, harness.KindSubagent)
			wantChild(t, label, span, trace, span.SpanID(), grepID)
		}

		// After a restart nothing remembers the subagent tool span, but the files parsed since then own its call id.
		putClaudeRun(p, name, "s/a1", "s", subagentRef, "toolu_grep")
		p.cache = newProcessor(p.config, p.settings).cache
		restarted, restartedResource := claudeNativeTraces(adapter)
		orphan := addSpan(restartedResource, testTrace(2), testSpan(9), testSpan(4), claudeExecution, "s")
		orphan.Attributes().PutStr("tool_use_id", "toolu_grep")
		processTestTraces(t, p, restarted)
		wantKind(t, "execution after a restart", orphan, harness.KindSubagent)
		// Nothing remembers the tool span's new id, so the span keeps its trace and parent.
		wantChild(t, "execution after a restart", orphan, testTrace(2), testSpan(9), testSpan(4))
	})

	// A W3C traceparent names the caller's trace, so the child's spans carry the caller's original trace id: in one
	// request with the caller's spans (e.g. through an upstream collector), or in the child process's own export, which
	// usually reaches Ember before the caller's span that started it ends, as the child exits first.
	for _, tc := range []struct{ name, order string }{
		{"claude -p child in one request with the caller", "same"},
		{"claude -p child exported after the caller's span", "after"},
		{"claude -p child exported before the caller's span", "before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, adapter := newClaudeNativeProcessor(t)
			name := adapter.Name()
			caller := putClaudeRun(p, name, "s", "s", nil, "toolu_bash")
			child := putClaudeRun(p, name, "c", "c", nil)
			p.resolveFn = func(_ context.Context, key registry.Key, _ time.Time) (registry.Snapshot, error) {
				// A re-parse with the recorded parent: the child's tree now hangs under the caller's.
				snapshot, _ := p.registry.Get(key)
				if parentKey, call, ok := p.registry.Parent(key); ok {
					snapshot.Run.Parent = &harness.ParentRef{SessionID: parentKey.RunID, ToolCallID: call}
					snapshot.TraceID, snapshot.RootKey, snapshot.RootSessionID = caller.TraceID, caller.RootKey, caller.RootSessionID
				}
				p.registry.Put(snapshot)
				return snapshot, nil
			}
			callerTraces, resource := claudeNativeTraces(adapter)
			addSpan(resource, testTrace(3), testSpan(1), pcommon.SpanID{}, claudeInteraction, "s")
			tool := addSpan(resource, testTrace(3), testSpan(2), testSpan(1), claudeTool, "s")
			tool.Attributes().PutStr("tool_use_id", "toolu_bash")
			execution := addSpan(resource, testTrace(3), testSpan(3), testSpan(2), claudeExecution, "s")
			execution.Attributes().PutStr("tool_use_id", "toolu_bash")
			childTraces, childResource := callerTraces, callerTraces.ResourceSpans().AppendEmpty()
			claudeResource(adapter).CopyTo(childResource.Resource())
			if tc.order != "same" {
				childTraces, childResource = claudeNativeTraces(adapter)
			}
			childRoot := addSpan(childResource, testTrace(3), testSpan(10), testSpan(3), claudeInteraction, "c")
			childLLM := addSpan(childResource, testTrace(3), testSpan(11), testSpan(10), claudeLLM, "c")
			// A second child started by the same command.
			putClaudeRun(p, name, "d", "d", nil)
			addSpan(childResource, testTrace(3), testSpan(20), testSpan(3), claudeInteraction, "d")
			for _, batch := range map[string][]ptrace.Traces{
				"same": {callerTraces}, "after": {callerTraces, childTraces}, "before": {childTraces, callerTraces},
			}[tc.order] {
				processTestTraces(t, p, batch)
			}

			// The caller becomes the child run's parent, so the child's file spans land in the caller's Ember trace.
			trace := mustTrace(t, caller.TraceID)
			for _, id := range []string{"d", "c"} {
				if parentKey, call, ok := p.registry.Parent(registry.Key{Harness: name, RunID: id}); !ok || parentKey.RunID != "s" || call != "toolu_bash" {
					t.Fatalf("child %s parent = %v %q %v, want s toolu_bash", id, parentKey, call, ok)
				}
			}
			parentKey, call, _ := p.registry.Parent(registry.Key{Harness: name, RunID: "c"})
			child.Run.Parent = &harness.ParentRef{SessionID: parentKey.RunID, ToolCallID: call}
			wantFileChildIn(t, []harness.Run{caller.Run, child.Run}, "c", trace, mustSpan(t, tree.ToolSpanID(name, "toolu_bash")))

			rootID, llmID := testSpan(10), testSpan(11)
			if tc.order == "before" {
				// Spans already exported are not re-emitted: they stay external, in the caller's original trace.
				wantChild(t, "child root sent first", childRoot, testTrace(3), rootID, testSpan(3))
				wantChild(t, "child span sent first", childLLM, testTrace(3), llmID, rootID)
				// The child's next interaction under the same traceparent follows the caller.
				rootID, llmID = testSpan(12), testSpan(13)
				later, laterResource := claudeNativeTraces(adapter)
				childRoot = addSpan(laterResource, testTrace(3), rootID, testSpan(3), claudeInteraction, "c")
				childLLM = addSpan(laterResource, testTrace(3), llmID, rootID, claudeLLM, "c")
				processTestTraces(t, p, later)
			}
			wantChild(t, "child root", childRoot, trace, rootID, testSpan(3))
			wantChild(t, "child span", childLLM, trace, llmID, rootID)
			if got := stringAttr(childRoot.Attributes(), "ember.harness"); got != name {
				t.Errorf("child root ember.harness = %q, want %q", got, name)
			}
		})
	}
	t.Run("a run's own span sent before its parent does not make the run its own parent", func(t *testing.T) {
		p, adapter := newClaudeNativeProcessor(t)
		putClaudeRun(p, adapter.Name(), "s", "s", nil)
		first, firstResource := claudeNativeTraces(adapter)
		addSpan(firstResource, testTrace(4), testSpan(2), testSpan(1), claudeLLM, "s")
		processTestTraces(t, p, first)
		later, laterResource := claudeNativeTraces(adapter)
		addSpan(laterResource, testTrace(4), testSpan(1), pcommon.SpanID{}, claudeInteraction, "s")
		processTestTraces(t, p, later)
		if parentKey, call, ok := p.registry.Parent(registry.Key{Harness: adapter.Name(), RunID: "s"}); ok {
			t.Errorf("run parent = %v %q, want none", parentKey, call)
		}
	})

	t.Run("a subagent's execution sent before its tool does not make the session the subagent's child", func(t *testing.T) {
		p, adapter := newClaudeNativeProcessor(t)
		name := adapter.Name()
		putClaudeRun(p, name, "s", "s", nil, "toolu_task")
		// The subagent's files do not hold its tool call yet, so the execution can only guess its run from session.id.
		putClaudeRun(p, name, "s/a1", "s", &harness.ParentRef{SessionID: "s", ToolCallID: "toolu_task"})
		first, firstResource := claudeNativeTraces(adapter)
		execution := addSpan(firstResource, testTrace(5), testSpan(5), testSpan(4), claudeExecution, "s")
		execution.Attributes().PutStr("tool_use_id", "toolu_grep")
		processTestTraces(t, p, first)
		later, laterResource := claudeNativeTraces(adapter)
		addSpan(laterResource, testTrace(5), testSpan(1), pcommon.SpanID{}, claudeInteraction, "s")
		task := addSpan(laterResource, testTrace(5), testSpan(2), testSpan(1), claudeTool, "s")
		task.Attributes().PutStr("tool_use_id", "toolu_task")
		llm := addSpan(laterResource, testTrace(5), testSpan(3), testSpan(2), claudeLLM, "s")
		llm.Attributes().PutStr("agent_id", "a1")
		grep := addSpan(laterResource, testTrace(5), testSpan(4), testSpan(3), claudeTool, "s")
		grep.Attributes().PutStr("agent_id", "a1")
		grep.Attributes().PutStr("tool_use_id", "toolu_grep")
		processTestTraces(t, p, later)

		if parentKey, call, ok := p.registry.Parent(registry.Key{Harness: name, RunID: "s"}); ok {
			t.Errorf("session parent = %v %q, want none", parentKey, call)
		}
		if grep.SpanID() != mustSpan(t, tree.ToolSpanID(name, "toolu_grep")) || grep.ParentSpanID() != testSpan(3) {
			t.Errorf("subagent tool = %s parent %s, want its tool span id under the llm request", grep.SpanID(), grep.ParentSpanID())
		}
	})

	t.Run("claude -p child and caller exported concurrently", func(t *testing.T) {
		for i := range 1000 {
			p, adapter := newClaudeNativeProcessor(t)
			name := adapter.Name()
			putClaudeRun(p, name, "s", "s", nil, "toolu_bash")
			putClaudeRun(p, name, "c", "c", nil)
			callerTraces, resource := claudeNativeTraces(adapter)
			addSpan(resource, testTrace(6), testSpan(1), pcommon.SpanID{}, claudeInteraction, "s")
			tool := addSpan(resource, testTrace(6), testSpan(2), testSpan(1), claudeTool, "s")
			tool.Attributes().PutStr("tool_use_id", "toolu_bash")
			execution := addSpan(resource, testTrace(6), testSpan(3), testSpan(2), claudeExecution, "s")
			execution.Attributes().PutStr("tool_use_id", "toolu_bash")
			childTraces, childResource := claudeNativeTraces(adapter)
			addSpan(childResource, testTrace(6), testSpan(10), testSpan(3), claudeInteraction, "c")
			start := make(chan struct{})
			var wg sync.WaitGroup
			for _, batch := range []ptrace.Traces{childTraces, callerTraces} {
				wg.Go(func() {
					<-start
					if err := p.processTraces(context.Background(), batch); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			wg.Wait()
			if parentKey, call, ok := p.registry.Parent(registry.Key{Harness: name, RunID: "c"}); !ok || parentKey.RunID != "s" || call != "toolu_bash" {
				t.Fatalf("round %d: child parent = %v %q %v, want s toolu_bash", i, parentKey, call, ok)
			}
		}
	})

	t.Run("events get trace and span ids", func(t *testing.T) {
		p, adapter := newClaudeNativeProcessor(t)
		name := adapter.Name()
		parent := putClaudeRun(p, name, "s", "s", nil, "toolu_bash")
		subagent := putClaudeRun(p, name, "s/a1", "s", &harness.ParentRef{SessionID: "s", ToolCallID: "toolu_task"}, "toolu_grep")
		logs := plog.NewLogs()
		resource := logs.ResourceLogs().AppendEmpty()
		claudeResource(adapter).CopyTo(resource.Resource())
		records := resource.ScopeLogs().AppendEmpty().LogRecords()
		at := pcommon.NewTimestampFromTime(testBase.Add(time.Minute))
		prompt := records.AppendEmpty()
		prompt.Attributes().PutStr("session.id", "s")
		prompt.SetTimestamp(at)
		result := records.AppendEmpty()
		result.Attributes().PutStr("session.id", "s")
		result.Attributes().PutStr("tool_use_id", "toolu_bash")
		result.SetTimestamp(at)
		subagentResult := records.AppendEmpty()
		subagentResult.Attributes().PutStr("session.id", "s")
		subagentResult.Attributes().PutStr("tool_use_id", "toolu_grep")
		subagentResult.SetTimestamp(at)
		if err := p.processLogs(context.Background(), logs); err != nil {
			t.Fatal(err)
		}
		trace := mustTrace(t, parent.TraceID)
		for _, tc := range []struct {
			label  string
			record plog.LogRecord
			trace  string
			span   string
		}{
			{"prompt", prompt, parent.TraceID, tree.SessionSpanID(name, "s")},
			{"tool result", result, parent.TraceID, tree.ToolSpanID(name, "toolu_bash")},
			{"subagent tool result", subagentResult, subagent.TraceID, tree.ToolSpanID(name, "toolu_grep")},
		} {
			if tc.record.TraceID() != mustTrace(t, tc.trace) || tc.record.SpanID() != mustSpan(t, tc.span) || tc.record.TraceID() != trace {
				t.Errorf("%s = %s/%s, want %s/%s", tc.label, tc.record.TraceID(), tc.record.SpanID(), tc.trace, tc.span)
			}
		}
		if got := stringAttr(subagentResult.Attributes(), "ember.agent.kind"); got != string(harness.KindSubagent) {
			t.Errorf("subagent tool result ember.agent.kind = %q", got)
		}
	})
}

// newClaudeNativeProcessor is a test processor with the registered adapter whose tool span is Claude Code's.
func newClaudeNativeProcessor(t *testing.T) (*emberProcessor, harness.Adapter) {
	t.Helper()
	for _, adapter := range harness.Adapters() {
		if adapter.Mapping().ToolSpanName == claudeTool {
			p := newTestProcessor(harness.Mapping{})
			p.adapters = []harness.Adapter{adapter}
			return p, adapter
		}
	}
	t.Fatalf("no registered adapter has tool span %q", claudeTool)
	return nil, nil
}

func claudeResource(adapter harness.Adapter) pcommon.Resource {
	resource := pcommon.NewResource()
	for key, values := range adapter.Mapping().Resource {
		resource.Attributes().PutStr(key, values[0])
	}
	return resource
}

func claudeNativeTraces(adapter harness.Adapter) (ptrace.Traces, ptrace.ResourceSpans) {
	traces := ptrace.NewTraces()
	resource := traces.ResourceSpans().AppendEmpty()
	claudeResource(adapter).CopyTo(resource.Resource())
	return traces, resource
}

// putClaudeRun registers run id, a subagent when parent is set, in the tree rooted at session root, as the receiver
// does after parsing its files.
func putClaudeRun(p *emberProcessor, name, id, root string, parent *harness.ParentRef, calls ...string) registry.Snapshot {
	rootKey := tree.SessionRootKey(name, root)
	run := harness.Run{Harness: name, SessionID: id, Kind: harness.KindAgent, StartedAt: testBase.Add(-time.Minute), Parent: parent}
	if parent != nil {
		run.Kind = harness.KindSubagent
	}
	for _, call := range calls {
		run.ToolCalls = append(run.ToolCalls, harness.ToolCall{ID: call, Name: "Bash"})
	}
	snapshot := registry.Snapshot{Run: run, TraceID: tree.TraceID(rootKey), RootKey: rootKey, RootSessionID: root,
		WorkID: "work-1", Idle: time.Minute, LastRecord: testBase.Add(2 * time.Hour),
		Segments:  []tree.Segment{{Number: 1, Start: testBase, End: testBase.Add(2 * time.Hour)}},
		ToolSpans: map[string]registry.SpanRef{}}
	p.registry.Put(snapshot)
	return snapshot
}

func mustTrace(t *testing.T, id string) pcommon.TraceID {
	t.Helper()
	trace, ok := decodeTrace(id)
	if !ok {
		t.Fatalf("bad trace id %q", id)
	}
	return trace
}

func mustSpan(t *testing.T, id string) pcommon.SpanID {
	t.Helper()
	span, ok := decodeSpan(id)
	if !ok {
		t.Fatalf("bad span id %q", id)
	}
	return span
}

func wantChild(t *testing.T, label string, span ptrace.Span, trace pcommon.TraceID, id, parent pcommon.SpanID) {
	t.Helper()
	if span.TraceID() != trace || span.SpanID() != id || span.ParentSpanID() != parent {
		t.Errorf("%s = %s/%s parent %s, want %s/%s parent %s", label, span.TraceID(), span.SpanID(), span.ParentSpanID(), trace, id, parent)
	}
}

func wantKind(t *testing.T, label string, span ptrace.Span, kind harness.AgentKind) {
	t.Helper()
	if got := stringAttr(span.Attributes(), "ember.agent.kind"); got != string(kind) {
		t.Errorf("%s ember.agent.kind = %q, want %q", label, got, kind)
	}
}

// wantFileChildIn checks that the file-built first segment of session id is in trace under parent.
func wantFileChildIn(t *testing.T, runs []harness.Run, id string, trace pcommon.TraceID, parent pcommon.SpanID) {
	t.Helper()
	forest := tree.BuildForest(runs, tree.Options{Now: testBase.Add(time.Hour), Idle: time.Minute, Roots: &tree.RootPins{}})
	fileTraces := emit.Traces(forest, emit.Config{})
	for i := 0; i < fileTraces.ResourceSpans().Len(); i++ {
		spans := fileTraces.ResourceSpans().At(i).ScopeSpans().At(0).Spans()
		for j := 0; j < spans.Len(); j++ {
			segment := spans.At(j)
			number, _ := segment.Attributes().Get("ember.session.segment")
			if stringAttr(segment.Attributes(), "session.id") == id && number.Int() == 1 {
				if segment.TraceID() != trace || segment.ParentSpanID() != parent {
					t.Errorf("file segment of %s = %s parent %s, want %s parent %s", id, segment.TraceID(), segment.ParentSpanID(), trace, parent)
				}
				return
			}
		}
	}
	t.Errorf("no file segment of %s emitted", id)
}
