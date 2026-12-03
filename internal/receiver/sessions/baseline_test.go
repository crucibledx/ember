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

// resume adds a turn at the current time, 30 input tokens, 12 credits and two tool calls, one under a new tool name.
func (f *resumeFixture) resume(t *testing.T, at time.Time) {
	t.Helper()
	run := &f.adapter.run
	run.Status, run.EndedAt = harness.StatusRunning, time.Time{}
	run.TurnTimes = append(run.TurnTimes, at)
	usage := run.Usage["unknown"]
	usage.Input += 30
	usage.Credits += 12
	run.Usage = map[string]harness.Usage{"unknown": usage}
	run.ToolCalls = append(run.ToolCalls,
		harness.ToolCall{ID: at.String() + "a", Name: "tool", StartedAt: at, EndedAt: at.Add(time.Second)},
		harness.ToolCall{ID: at.String() + "b", Name: "other", StartedAt: at, EndedAt: at.Add(time.Second)})
	f.touch(t)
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
			f.resume(t, from)
			f.poll(t)
			baseline := f.metrics.AllMetrics()
			if len(baseline) != 1 || windowed(f.metrics, "ember.usage.credits", from) != 0 {
				t.Fatal("the resume poll did not send one batch holding the sums from before the resume")
			}
			if got := f.core.state.Runs[stateKey("fake", "run")]; got.MetricBaseline != nil || got.FinalMetrics {
				t.Fatalf("baseline=%v final=%v after the baseline went out", got.MetricBaseline, got.FinalMetrics)
			}
			f.now = f.now.Add(5 * time.Second)
			f.poll(t)
			f.now = f.now.Add(time.Minute)
			f.close(t)
			f.poll(t)
			assertWindowed(t, f.metrics, from, 12, 30, 2)
			if !f.core.state.Runs[stateKey("fake", "run")].FinalMetrics {
				t.Fatal("resumed run did not checkpoint its final metrics")
			}
			f.resetCounts()
			f.poll(t)
			if got := f.metrics.DataPointCount(); got != 0 {
				t.Fatalf("resumed run repeated its metrics: %d points", got)
			}
		})
	}
}

func TestMetricBaselineWaitsThroughRejectionAndRestart(t *testing.T) {
	f := newResumeFixture(t, time.Hour)
	from := f.now
	f.resume(t, from)
	f.core.metrics = nil
	f.poll(t)
	f.core = f.newCore()
	f.core.now = func() time.Time { return f.now }
	f.core.metrics = consumertest.NewErr(errors.New("retry"))
	if err := f.core.Poll(context.Background()); err == nil {
		t.Fatal("want consumer error")
	}
	if f.core.state.Runs[stateKey("fake", "run")].MetricBaseline == nil {
		t.Fatal("rejected baseline was dropped")
	}
	f.core.metrics = f.metrics
	f.resetCounts()
	f.poll(t)
	f.now = f.now.Add(5 * time.Second)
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
	if f.metrics.DataPointCount() != 0 || f.core.state.Runs[stateKey("fake", "run")].MetricBaseline != nil {
		t.Fatal("a resume seen only after it left the lookback sent metrics or kept its baseline")
	}
	from := f.now
	f.resume(t, from)
	f.poll(t)
	f.now = f.now.Add(5 * time.Second)
	f.poll(t)
	assertWindowed(t, f.metrics, from, 12, 30, 2)
}
