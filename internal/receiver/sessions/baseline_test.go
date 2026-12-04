package sessions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

// resumeFixture is a closed run with usage, polled at firstPoll after its start and then again once it has left
// the lookback; now moves the core's clock.
type resumeFixture struct {
	*fixture
	now time.Time
}

func newResumeFixture(t *testing.T, firstPoll time.Duration) *resumeFixture {
	t.Helper()
	f := &resumeFixture{fixture: newFixture(t, harness.StatusCompleted)}
	f.adapter.run.Usage = map[string]harness.Usage{"unknown": {Input: 100, Credits: 40}}
	f.now = f.adapter.run.StartedAt.Add(firstPoll)
	f.core.now = func() time.Time { return f.now }
	f.poll(t)
	f.now = f.adapter.run.StartedAt.Add(9 * 24 * time.Hour)
	f.poll(t)
	return f
}

// reopen adds a turn at at and opens the run again, without new usage or tool calls.
func (f *resumeFixture) reopen(t *testing.T, at time.Time) {
	t.Helper()
	run := &f.adapter.run
	run.Status, run.EndedAt = harness.StatusRunning, time.Time{}
	run.TurnTimes = append(run.TurnTimes, at)
	f.touch(t)
}

// grow adds 30 input tokens, 12 credits and two tool calls started at at, one under a new tool name.
func (f *resumeFixture) grow(t *testing.T, at time.Time) {
	t.Helper()
	run := &f.adapter.run
	usage := run.Usage["unknown"]
	usage.Input += 30
	usage.Credits += 12
	run.Usage = map[string]harness.Usage{"unknown": usage}
	run.ToolCalls = append(run.ToolCalls,
		harness.ToolCall{ID: at.String() + "a", Name: "tool", StartedAt: at, EndedAt: at.Add(time.Second)},
		harness.ToolCall{ID: at.String() + "b", Name: "other", StartedAt: at, EndedAt: at.Add(time.Second)})
	f.touch(t)
}

func (f *resumeFixture) resume(t *testing.T, at time.Time) {
	t.Helper()
	f.reopen(t, at)
	f.grow(t, at)
}

func (f *resumeFixture) touch(t *testing.T) {
	t.Helper()
	name := filepath.Join(f.home, "run.json")
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, append(body, '.'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *resumeFixture) close(t *testing.T) {
	t.Helper()
	f.adapter.run.Status, f.adapter.run.EndedAt = harness.StatusCompleted, f.now
	f.touch(t)
}

func (f *resumeFixture) state() *runState { return f.core.state.Runs[stateKey("fake", "run")] }

// windowed is what a range query starting at from measures for the sum name: per series, its last value minus its
// first value at or after from, summed over the series.
func windowed(sink *consumertest.MetricsSink, name string, from time.Time) float64 {
	first, last := map[string]float64{}, map[string]float64{}
	for _, batch := range sink.AllMetrics() {
		for _, resource := range batch.ResourceMetrics().All() {
			for _, scope := range resource.ScopeMetrics().All() {
				for _, metric := range scope.Metrics().All() {
					if metric.Name() != name {
						continue
					}
					for _, point := range metric.Sum().DataPoints().All() {
						if point.Timestamp().AsTime().Before(from) {
							continue
						}
						value := point.DoubleValue()
						if point.ValueType() == pmetric.NumberDataPointValueTypeInt {
							value = float64(point.IntValue())
						}
						key := name + seriesID(point.Attributes().AsRaw())
						if _, ok := first[key]; !ok {
							first[key] = value
						}
						last[key] = value
					}
				}
			}
		}
	}
	total := 0.0
	for key, value := range last {
		total += value - first[key]
	}
	return total
}

func seriesID(attrs map[string]any) string {
	id := ""
	for _, key := range []string{"gen_ai.request.model", "gen_ai.token.type", "gen_ai.tool.name", "error.type"} {
		if value, ok := attrs[key]; ok {
			id += "\x00" + key + "=" + value.(string)
		}
	}
	return id
}

func assertWindowed(t *testing.T, sink *consumertest.MetricsSink, from time.Time, credits, input, calls float64) {
	t.Helper()
	got := []float64{windowed(sink, "ember.usage.credits", from), windowed(sink, "ember.usage.tokens", from), windowed(sink, "ember.tool.calls", from)}
	if want := []float64{credits, input, calls}; got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("windowed credits, tokens, tool calls = %v, want %v", got, want)
	}
}

func TestResumedRunSumsAreWindowed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		firstPoll time.Duration
	}{
		{"run left the lookback after its final metrics", time.Hour},
		{"run had left the lookback before Ember first saw it", 8 * 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeFixture(t, tc.firstPoll)
			f.resetCounts()
			from := f.now
			f.now = f.now.Add(5 * time.Second)
			f.resume(t, f.now)
			f.poll(t)
			if len(f.metrics.AllMetrics()) != 1 {
				t.Fatal("the resume poll did not send one batch")
			}
			assertWindowed(t, f.metrics, from, 12, 30, 2)
			if got := f.state(); got.MetricBaseline == nil || len(got.MetricBaseline.Sent) == 0 || got.FinalMetrics {
				t.Fatalf("baseline=%v final=%v after the baseline points went out", got.MetricBaseline, got.FinalMetrics)
			}
			f.now = f.now.Add(5 * time.Second)
			f.poll(t)
			f.now = f.now.Add(time.Minute)
			f.close(t)
			f.poll(t)
			assertWindowed(t, f.metrics, from, 12, 30, 2)
			if got := f.state(); !got.FinalMetrics || got.MetricBaseline != nil {
				t.Fatalf("final=%v baseline=%v after the resumed run closed", got.FinalMetrics, got.MetricBaseline)
			}
			f.resetCounts()
			f.poll(t)
			if got := f.metrics.DataPointCount(); got != 0 {
				t.Fatalf("resumed run repeated its metrics: %d points", got)
			}
		})
	}
}

// A resumed run seen first by a poll whose next poll finds it outside the lookback still sends its growth.
func TestResumedRunSendsItsGrowthBeforeLeavingTheLookback(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	f.core.config.Lookback = 10 * time.Second
	from := f.now
	f.resume(t, f.now.Add(time.Second))
	f.now = f.now.Add(time.Minute)
	f.close(t)
	f.now = f.adapter.run.EndedAt.Add(9 * time.Second)
	f.poll(t)
	f.now = f.now.Add(5 * time.Second)
	f.poll(t)
	assertWindowed(t, f.metrics, from, 12, 30, 2)
}

// A run can reopen with a new record before its usage grows, and that parse can reach the state through Resolve or
// a poll whose export fails; the sums from before the reopen still precede the growth.
func TestRunReopenedBeforeItsSumsGrow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reopen func(t *testing.T, f *resumeFixture)
	}{
		{"poll accepted", func(t *testing.T, f *resumeFixture) { f.poll(t) }},
		{"poll rejected", func(t *testing.T, f *resumeFixture) {
			f.core.metrics = consumertest.NewErr(errors.New("retry"))
			if err := f.core.Poll(context.Background()); err == nil {
				t.Fatal("want consumer error")
			}
			f.core.metrics = f.metrics
		}},
		{"resolve", func(t *testing.T, f *resumeFixture) {
			if _, err := f.core.Resolve(context.Background(), registry.Key{Harness: "fake", RunID: "run"}, f.now); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeFixture(t, time.Hour)
			from := f.now
			f.now = f.now.Add(5 * time.Second)
			f.reopen(t, f.now)
			tc.reopen(t, f)
			f.now = f.now.Add(5 * time.Second)
			f.grow(t, f.now)
			f.poll(t)
			assertWindowed(t, f.metrics, from, 12, 30, 2)
		})
	}
}

// A tool call that is still running at the resume poll counts once it ends, under its outcome, from a zero point.
func TestResumedToolCallEndingLater(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	from := f.now
	f.now = f.now.Add(5 * time.Second)
	f.reopen(t, f.now)
	f.adapter.run.ToolCalls = append(f.adapter.run.ToolCalls, harness.ToolCall{ID: "late", Name: "late", StartedAt: f.now})
	f.poll(t)
	f.now = f.now.Add(5 * time.Second)
	calls := f.adapter.run.ToolCalls
	calls[len(calls)-1].EndedAt, calls[len(calls)-1].IsError = f.now, true
	f.touch(t)
	f.poll(t)
	assertWindowed(t, f.metrics, from, 0, 0, 1)
}

func TestMetricBaselineWaitsThroughRejectionAndRestart(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	from := f.now
	f.now = f.now.Add(5 * time.Second)
	f.resume(t, f.now)
	f.core.metrics = nil
	f.poll(t)
	f.core = f.newCore()
	f.core.now = func() time.Time { return f.now }
	f.core.metrics = consumertest.NewErr(errors.New("retry"))
	if err := f.core.Poll(context.Background()); err == nil {
		t.Fatal("want consumer error")
	}
	if f.state().MetricBaseline == nil {
		t.Fatal("rejected baseline was dropped")
	}
	f.core.metrics = f.metrics
	f.resetCounts()
	f.poll(t)
	assertWindowed(t, f.metrics, from, 12, 30, 2)
}

func TestMetricBaselineOfRunNotDueIsTakenAgain(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	stale := f.now
	f.resume(t, stale)
	f.now = stale.Add(8 * 24 * time.Hour)
	f.resetCounts()
	f.poll(t)
	if f.metrics.DataPointCount() != 0 || f.state().MetricBaseline != nil {
		t.Fatal("a resume seen only after it left the lookback sent metrics or kept its baseline")
	}
	from := f.now
	f.now = f.now.Add(5 * time.Second)
	f.resume(t, f.now)
	f.poll(t)
	assertWindowed(t, f.metrics, from, 12, 30, 2)
}

// A resumed run whose final metrics never went out, because Ember stopped, takes a new baseline when it resumes
// again after a restart.
func TestRunResumedAgainAfterEmberStopped(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	f.now = f.now.Add(5 * time.Second)
	f.resume(t, f.now)
	f.poll(t)
	f.now = f.now.Add(9 * 24 * time.Hour)
	from := f.now
	f.now = f.now.Add(5 * time.Second)
	f.resume(t, f.now)
	f.core = f.newCore()
	f.core.now = func() time.Time { return f.now }
	f.core.metrics = f.metrics
	f.poll(t)
	assertWindowed(t, f.metrics, from, 12, 30, 2)
}

// A run whose usage was corrected down after it was exported resumes from the value the consumer accepted.
func TestBaselineDoesNotGoBelowAcceptedSums(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	f.adapter.run.Usage = map[string]harness.Usage{"unknown": {Input: 90, Credits: 36}}
	f.touch(t)
	f.poll(t)
	from := f.now
	f.now = f.now.Add(5 * time.Second)
	f.resume(t, f.now)
	f.poll(t)
	assertWindowed(t, f.metrics, from, 8, 20, 2)
	assertNoDecrease(t, f.metrics)
}

func assertNoDecrease(t *testing.T, sink *consumertest.MetricsSink) {
	t.Helper()
	last := map[string]float64{}
	for _, batch := range sink.AllMetrics() {
		for _, resource := range batch.ResourceMetrics().All() {
			for _, metric := range resource.ScopeMetrics().At(0).Metrics().All() {
				if metric.Type() != pmetric.MetricTypeSum {
					continue
				}
				for _, point := range metric.Sum().DataPoints().All() {
					value := point.DoubleValue() + float64(point.IntValue())
					key := metric.Name() + seriesID(point.Attributes().AsRaw())
					if value < last[key] {
						t.Fatalf("%s went from %v to %v", key, last[key], value)
					}
					last[key] = value
				}
			}
		}
	}
}

// Neither resume of a run reached the consumer before the second one, so both count from the sums before the first.
func TestRejectedResumeFollowedByAnother(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "same process", true: "restart"}[restart], func(t *testing.T) {
			f := newResumeFixture(t, time.Hour)
			from := f.now
			f.now = f.now.Add(5 * time.Second)
			f.resume(t, f.now)
			f.core.metrics = consumertest.NewErr(errors.New("retry"))
			if err := f.core.Poll(context.Background()); err == nil {
				t.Fatal("want consumer error")
			}
			f.now = f.now.Add(35 * time.Minute)
			f.resume(t, f.now)
			if restart {
				f.core = f.newCore()
				f.core.now = func() time.Time { return f.now }
			}
			f.core.metrics = f.metrics
			f.poll(t)
			assertWindowed(t, f.metrics, from, 24, 60, 4)
		})
	}
}

// A run accepted at 52 credits that Ember stopped before its final metrics, and that reopens corrected down to 48
// after a restart, stays at 52.
func TestReopenedRunCorrectedDownAfterRestart(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	f.now = f.now.Add(5 * time.Second)
	f.resume(t, f.now)
	f.poll(t)
	f.now = f.now.Add(time.Hour)
	f.reopen(t, f.now)
	f.adapter.run.Usage = map[string]harness.Usage{"unknown": {Input: 120, Credits: 48}}
	f.core = f.newCore()
	f.core.now = func() time.Time { return f.now }
	f.core.metrics = f.metrics
	f.poll(t)
	f.now = f.now.Add(5 * time.Second)
	f.poll(t)
	assertNoDecrease(t, f.metrics)
	assertWindowed(t, f.metrics, f.now.Add(-time.Minute), 0, 0, 0)
}
