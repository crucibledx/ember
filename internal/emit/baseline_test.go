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
	t.Run("new baseline", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			previous, next harness.Run
			now            time.Time
			want           bool
		}{
			{"closed run whose usage grew", closed, grown, last.Add(time.Minute), true},
			{"closed run with more tool calls", closed, more, last.Add(time.Minute), true},
			{"closed run whose sums did not grow", closed, closed, last.Add(time.Minute), false},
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
	t.Run("metrics carry the baseline for every current series", func(t *testing.T) {
		config := emit.Config{MCP: map[string]*regexp.Regexp{"test-harness": regexp.MustCompile(`^mcp__(.+?)__(.+)$`)}}
		before := start.Add(2 * time.Minute)
		resumed := run("one")
		resumed.Status, resumed.EndedAt = harness.StatusRunning, time.Time{}
		resumed.TurnTimes = append(resumed.TurnTimes, before.Add(time.Hour))
		resumed.Usage = map[string]harness.Usage{"model-a": {Input: 30, Credits: 4}, "model-c": {Input: 7, Credits: 1}}
		resumed.ToolCalls = append(resumed.ToolCalls,
			harness.ToolCall{ID: "pending", Name: "pending", StartedAt: before},
			harness.ToolCall{ID: "new", Name: "new", StartedAt: before.Add(time.Hour), EndedAt: before.Add(time.Hour)})
		now := before.Add(time.Hour + time.Minute)
		f := forest(tree.Options{Now: now, Idle: idle}, resumed)
		baselines := map[string]emit.Baseline{tree.RootRunID("test-harness", "one"): {Usage: run("one").Usage, Before: before}}
		state := &emit.MetricsState{}
		got := state.Metrics(f, config, now, baselines)
		tokens, credits := metric(got, "one", "ember.usage.tokens"), metric(got, "one", "ember.usage.credits")
		eq(t, tokens.Sum().DataPoints().Len(), 12)
		eq(t, []int64{point(tokens, "model-a", "input").IntValue(), point(tokens, "model-b", "input").IntValue(), point(tokens, "model-c", "input").IntValue()}, []int64{10, 4, 0})
		eq(t, credits.Sum().DataPoints().Len(), 2)
		eq(t, []float64{point(credits, "model-a", "").DoubleValue(), point(credits, "model-c", "").DoubleValue()}, []float64{1.5, 0})
		eq(t, toolCounts(got), map[string]int64{"mcp__server__read": 1, "pending": 1, "new": 0})
		next := state.Metrics(f, config, now.Add(5*time.Second), nil)
		tokens = metric(next, "one", "ember.usage.tokens")
		eq(t, []int64{point(tokens, "model-a", "input").IntValue(), point(tokens, "model-c", "input").IntValue()}, []int64{30, 7})
		// The open run leaves out its unfinished call again until the call ends, as before the baseline.
		eq(t, toolCounts(next), map[string]int64{"mcp__server__read": 1, "new": 1})
	})
}

func toolCounts(metrics pmetric.Metrics) map[string]int64 {
	counts := map[string]int64{}
	for _, p := range metric(metrics, "one", "ember.tool.calls").Sum().DataPoints().All() {
		name, _ := p.Attributes().Get("gen_ai.tool.name")
		counts[name.Str()] += p.IntValue()
	}
	return counts
}
