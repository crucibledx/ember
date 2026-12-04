package emit_test

import (
	"regexp"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

func TestBaseline(t *testing.T) {
	idle := 30 * time.Minute
	closed := run("one")
	last := tree.LastRecord(closed)
	grown := closed
	grown.Usage = map[string]harness.Usage{"model-a": {Input: 20, Credits: 3}, "model-b": {Input: 4, Output: 2}}
	open := closed
	open.Status = harness.StatusRunning
	more := closed
	more.ToolCalls = append(append([]harness.ToolCall(nil), closed.ToolCalls...), harness.ToolCall{ID: "late", Name: "late", StartedAt: last})
	reopened := closed
	reopened.Status, reopened.EndedAt = harness.StatusRunning, time.Time{}
	reopened.TurnTimes = append(append([]time.Time(nil), closed.TurnTimes...), last.Add(time.Hour))
	t.Run("new baseline", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			previous, next harness.Run
			now            time.Time
			want           bool
		}{
			{"closed run whose usage grew", closed, grown, last.Add(time.Minute), true},
			{"closed run with more tool calls", closed, more, last.Add(time.Minute), true},
			{"closed run with a new record and the same sums", closed, reopened, last.Add(time.Hour), true},
			{"closed run that did not change", closed, closed, last.Add(time.Minute), false},
			{"open run sent its sums on the last poll", open, grown, last.Add(time.Minute), false},
			{"open run idle at now, as after Ember was stopped", open, grown, last.Add(idle + time.Minute), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				baseline, ok := emit.NewBaseline(tc.previous, tc.next, tc.now, idle)
				eq(t, ok, tc.want)
				if ok {
					eq(t, baseline, emit.Baseline{Usage: tc.previous.Usage, Before: last})
				}
			})
		}
	})
	t.Run("each series gets one baseline point before its value", func(t *testing.T) {
		config := emit.Config{MCP: map[string]*regexp.Regexp{"test-harness": regexp.MustCompile(`^mcp__(.+?)__(.+)$`)}}
		before := start.Add(2 * time.Minute)
		resumed := run("one")
		resumed.Status, resumed.EndedAt = harness.StatusRunning, time.Time{}
		resumed.TurnTimes = append(resumed.TurnTimes, before.Add(time.Hour))
		resumed.Usage = map[string]harness.Usage{"model-a": {Input: 30, Credits: 4}, "model-c": {Input: 7, Credits: 1}}
		resumed.ToolCalls = append(resumed.ToolCalls,
			harness.ToolCall{ID: "pending", Name: "pending", StartedAt: before.Add(time.Hour)},
			harness.ToolCall{ID: "new", Name: "new", StartedAt: before.Add(time.Hour), EndedAt: before.Add(time.Hour)})
		now := before.Add(time.Hour + time.Minute)
		baseline := emit.Baseline{Usage: run("one").Usage, Before: before}
		baselines := map[string]emit.Baseline{tree.RootRunID("test-harness", "one"): baseline}
		state := &emit.MetricsState{}
		got := state.Metrics(forest(tree.Options{Now: now, Idle: idle}, resumed), config, now, baselines)
		at := now.Add(-time.Millisecond)
		eq(t, sumPoints(got, "ember.usage.tokens")["model-a/input"], []timedValue{{at, 10}, {now, 30}})
		eq(t, sumPoints(got, "ember.usage.tokens")["model-c/input"], []timedValue{{at, 0}, {now, 7}})
		eq(t, sumPoints(got, "ember.usage.credits"), map[string][]timedValue{
			"model-a/": {{at, 1.5}, {now, 4}}, "model-c/": {{at, 0}, {now, 1}},
		})
		// The open run leaves out its unfinished call until the call ends, as without a baseline.
		eq(t, sumPoints(got, "ember.tool.calls"), map[string][]timedValue{
			"mcp__server__read/tool_error": {{at, 1}, {now, 1}}, "new/": {{at, 0}, {now, 1}},
		})

		baseline.Accept(got.ResourceMetrics().At(0))
		baselines[tree.RootRunID("test-harness", "one")] = baseline
		later := now.Add(5 * time.Second)
		resumed.ToolCalls[len(resumed.ToolCalls)-2].EndedAt, resumed.ToolCalls[len(resumed.ToolCalls)-2].IsError = later, true
		next := state.Metrics(forest(tree.Options{Now: later, Idle: idle}, resumed), config, later, baselines)
		eq(t, sumPoints(next, "ember.usage.tokens")["model-a/input"], []timedValue{{later, 30}})
		eq(t, sumPoints(next, "ember.tool.calls"), map[string][]timedValue{
			"mcp__server__read/tool_error": {{later, 1}}, "new/": {{later, 1}},
			"pending/tool_error": {{later.Add(-time.Millisecond), 0}, {later, 1}},
		})
	})
}

type timedValue struct {
	at    time.Time
	value float64
}

// sumPoints returns the points of the sum name of run "one" by series, labelled by model and token type, or by
// tool name and error type.
func sumPoints(metrics pmetric.Metrics, name string) map[string][]timedValue {
	out := map[string][]timedValue{}
	for _, p := range metric(metrics, "one", name).Sum().DataPoints().All() {
		label := func(a, b string) string {
			x, y := "", ""
			if v, ok := p.Attributes().Get(a); ok {
				x = v.AsString()
			}
			if v, ok := p.Attributes().Get(b); ok {
				y = v.AsString()
			}
			return x + "/" + y
		}
		key, value := label("gen_ai.request.model", "gen_ai.token.type"), p.DoubleValue()
		if name == "ember.tool.calls" {
			key = label("gen_ai.tool.name", "error.type")
		}
		if p.ValueType() == pmetric.NumberDataPointValueTypeInt {
			value = float64(p.IntValue())
		}
		out[key] = append(out[key], timedValue{p.Timestamp().AsTime(), value})
	}
	return out
}
