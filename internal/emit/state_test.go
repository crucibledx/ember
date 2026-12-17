package emit_test

import (
	"regexp"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

// A range query takes a series' first sample as its starting point, so a series that first appears with a value
// would lose that value: the first failed call of a tool in a run that never closes would not count.
func TestNewSeriesCountFromZero(t *testing.T) {
	config := emit.Config{MCP: map[string]*regexp.Regexp{"test-harness": regexp.MustCompile(`^mcp__(.+?)__(.+)$`)}}
	idle := 30 * time.Minute
	open := run("one")
	open.Status, open.EndedAt = harness.StatusRunning, time.Time{}
	build := func(state *emit.MetricsState, r harness.Run, now time.Time, accept bool) map[string][]timedValue {
		t.Helper()
		got := state.Metrics(forest(tree.Options{Now: now, Idle: idle}, r), config, now, nil)
		if accept {
			state.Accept(got.ResourceMetrics().At(0))
		}
		return sumPoints(got, "ember.tool.calls")
	}
	call := func(r harness.Run, name string, at time.Time) harness.Run {
		r.ToolCalls = append(append([]harness.ToolCall(nil), r.ToolCalls...),
			harness.ToolCall{ID: name, Name: name, StartedAt: at, EndedAt: at, IsError: true})
		return r
	}

	t.Run("a run already counting", func(t *testing.T) {
		state := &emit.MetricsState{}
		now := start.Add(3 * time.Minute)
		// Startup: the run's sums so far are its starting point.
		eq(t, build(state, open, now, true), map[string][]timedValue{"mcp__server__read/tool_error": {{now, 1}}})

		later := now.Add(30 * time.Second)
		grown := call(open, "grep", later)
		grown.Usage = map[string]harness.Usage{"model-a": open.Usage["model-a"], "model-b": open.Usage["model-b"], "model-c": {Input: 7}}
		got := state.Metrics(forest(tree.Options{Now: later, Idle: idle}, grown), config, later, nil)
		at := later.Add(-time.Millisecond)
		eq(t, sumPoints(got, "ember.tool.calls"), map[string][]timedValue{
			"mcp__server__read/tool_error": {{later, 1}}, "grep/tool_error": {{at, 0}, {later, 1}},
		})
		eq(t, sumPoints(got, "ember.usage.tokens")["model-c/input"], []timedValue{{at, 0}, {later, 7}})
		eq(t, sumPoints(got, "ember.usage.tokens")["model-a/input"], []timedValue{{later, 10}})

		// Not accepted, so it goes out with its zero again.
		again := later.Add(30 * time.Second)
		eq(t, build(state, grown, again, true)["grep/tool_error"], []timedValue{{again.Add(-time.Millisecond), 0}, {again, 1}})
		next := again.Add(30 * time.Second)
		eq(t, build(state, grown, next, true)["grep/tool_error"], []timedValue{{next, 1}})

		// A workstream found later relabels every series; their history already counted.
		moved := grown
		moved.WorkstreamID = "w2"
		last := next.Add(30 * time.Second)
		eq(t, build(state, moved, last, true), map[string][]timedValue{
			"mcp__server__read/tool_error": {{last, 1}}, "grep/tool_error": {{last, 1}},
		})
	})

	t.Run("a run that started after the first metrics", func(t *testing.T) {
		state := &emit.MetricsState{}
		state.Metrics(forest(tree.Options{Now: start, Idle: idle}), config, start.Add(-time.Minute), nil)
		now := start.Add(3 * time.Minute)
		eq(t, build(state, open, now, true), map[string][]timedValue{
			"mcp__server__read/tool_error": {{now.Add(-time.Millisecond), 0}, {now, 1}},
		})
	})

	t.Run("a run that started before the first metrics and was not sent with them", func(t *testing.T) {
		state := &emit.MetricsState{}
		state.Metrics(forest(tree.Options{Now: start, Idle: idle}), config, start.Add(time.Minute), nil)
		now := start.Add(3 * time.Minute)
		eq(t, build(state, open, now, true), map[string][]timedValue{"mcp__server__read/tool_error": {{now, 1}}})
	})
}
