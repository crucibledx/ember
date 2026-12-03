package sessions

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"

	"go.opentelemetry.io/collector/consumer/consumertest"
)

// syntheticAdapter serves a fixed set of runs, one session file each, so a benchmark can measure the receiver
// without a harness parser in the loop.
type syntheticAdapter struct {
	runs map[string]harness.Run
	refs []harness.SessionRef
}

func (*syntheticAdapter) Name() string                                             { return "synthetic" }
func (*syntheticAdapter) Detect(harness.Env) harness.Detection                     { return harness.Detection{} }
func (*syntheticAdapter) Setup(harness.Env, harness.SetupOptions) []harness.Change { return nil }
func (a *syntheticAdapter) Sessions(harness.Env) ([]harness.SessionRef, error)     { return a.refs, nil }
func (a *syntheticAdapter) Parse(_ fs.FS, ref harness.SessionRef) (harness.Run, error) {
	return a.runs[ref.RunID], nil
}
func (*syntheticAdapter) Mapping() harness.Mapping { return harness.Mapping{} }

var syntheticStart = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// syntheticRun builds a completed run with the given number of llm turns and 1.5 tool calls per turn, one record
// every few seconds.
func syntheticRun(id string, turns int) harness.Run {
	run := harness.Run{Harness: "synthetic", SessionID: id, Kind: harness.KindAgent, Status: harness.StatusCompleted,
		StartedAt: syntheticStart, Model: "model", LLMTurns: turns}
	at := syntheticStart
	for turn := range turns {
		at = at.Add(3 * time.Second)
		run.TurnTimes = append(run.TurnTimes, at)
		calls := 1 + turn%2
		for call := range calls {
			run.ToolCalls = append(run.ToolCalls, harness.ToolCall{ID: fmt.Sprintf("%s-%d-%d", id, turn, call), Name: "Read",
				StartedAt: at.Add(time.Second), EndedAt: at.Add(2 * time.Second)})
		}
	}
	run.EndedAt = at.Add(3 * time.Second)
	return run
}

// writeSyntheticRuns writes one session file per run under home and returns an adapter serving those runs.
func writeSyntheticRuns(tb testing.TB, home string, runs, turns int) *syntheticAdapter {
	tb.Helper()
	adapter := &syntheticAdapter{runs: map[string]harness.Run{}}
	for i := range runs {
		id := fmt.Sprintf("run-%04d", i)
		name := id + ".jsonl"
		if err := os.WriteFile(filepath.Join(home, name), []byte(id), 0o600); err != nil {
			tb.Fatal(err)
		}
		adapter.runs[id] = syntheticRun(id, turns)
		adapter.refs = append(adapter.refs, harness.SessionRef{RunID: id, Files: []string{name}})
	}
	return adapter
}

// newSyntheticCore returns a started core over runs session files of the given size, plus the adapter and home, so
// a test can change a run between polls.
func newSyntheticCore(tb testing.TB, runs, turns int) (*core, *syntheticAdapter, string) {
	tb.Helper()
	home := tb.TempDir()
	adapter := writeSyntheticRuns(tb, home, runs, turns)
	config := createDefaultConfig().(*Config)
	config.Home = home
	c := newCore(config, []harness.Adapter{adapter})
	c.registry = registry.New()
	c.traces, c.logs, c.metrics = consumertest.NewNop(), consumertest.NewNop(), consumertest.NewNop()
	c.now = func() time.Time { return syntheticStart.Add(24 * time.Hour) }
	if err := c.start(home); err != nil {
		tb.Fatal(err)
	}
	return c, adapter, home
}

// BenchmarkSteadyPoll measures a poll in which no session changed, the common case for a collector that has
// already emitted every run on disk.
func BenchmarkSteadyPoll(b *testing.B) {
	for _, size := range []struct{ runs, turns int }{{300, 100}, {600, 100}, {600, 400}} {
		b.Run(fmt.Sprintf("runs=%d/turns=%d", size.runs, size.turns), func(b *testing.B) {
			c, _, _ := newSyntheticCore(b, size.runs, size.turns)
			// The first poll emits every run and the second confirms that nothing is left to send.
			for range 2 {
				if err := c.Poll(context.Background()); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := c.Poll(context.Background()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkFirstPoll measures the poll after a restart with no saved state, which emits every run on disk.
func BenchmarkFirstPoll(b *testing.B) {
	for _, size := range []struct{ runs, turns int }{{600, 100}, {600, 400}} {
		b.Run(fmt.Sprintf("runs=%d/turns=%d", size.runs, size.turns), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				c, _, _ := newSyntheticCore(b, size.runs, size.turns)
				b.StartTimer()
				if err := c.Poll(context.Background()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestSteadyPollDoesNotScaleWithRecords keeps the cost of a poll in which nothing changed independent of how many
// records the sessions on disk hold, so a regression shows up in make test without running the benchmarks. The
// stale case covers sessions older than the lookback after a restart, which send nothing and keep no checkpoint;
// the native case covers runs whose every tool call native telemetry has claimed, restored after a restart; the
// late status case covers runs that never ended and take their closed status once idle.
func TestSteadyPollDoesNotScaleWithRecords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		age    time.Duration
		native bool
		closed harness.RunStatus
	}{
		{name: "fresh", age: 24 * time.Hour},
		{name: "stale after restart", age: 30 * 24 * time.Hour},
		{name: "native history after restart", age: 24 * time.Hour, native: true},
		{name: "closed by idle with a late status", age: 24 * time.Hour, closed: harness.StatusCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cost := func(turns int) (allocs, bytes float64) {
				c, adapter, home := newSyntheticCore(t, 40, turns)
				c.now = func() time.Time { return syntheticStart.Add(tc.age) }
				for id, run := range adapter.runs {
					if tc.closed != "" {
						run.Status, run.ClosedStatus = harness.StatusRunning, tc.closed
						adapter.runs[id] = run
					}
				}
				if tc.native {
					for id, run := range adapter.runs {
						for _, call := range run.ToolCalls {
							c.registry.RestoreNativeTool(registry.Key{Harness: run.Harness, RunID: id}, call.ID, "native-"+call.ID)
						}
					}
				}
				poll := func() {
					if err := c.Poll(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				poll()
				c.registry = registry.New()
				if err := c.start(home); err != nil {
					t.Fatal(err)
				}
				poll()
				poll()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				poll()
				runtime.ReadMemStats(&after)
				allocs, bytes = testing.AllocsPerRun(3, poll), float64(after.TotalAlloc-before.TotalAlloc)
				assertSteadyPollReadsNoHistory(t, c)
				return allocs, bytes
			}
			smallAllocs, smallBytes := cost(10)
			largeAllocs, largeBytes := cost(200)
			if largeAllocs > 2*smallAllocs || largeBytes > 2*smallBytes {
				t.Fatalf("a steady poll over 20 times the records allocates %.0f times and %.0f bytes, against %.0f and %.0f for the small set",
					largeAllocs, largeBytes, smallAllocs, smallBytes)
			}
		})
	}
}

// assertSteadyPollReadsNoHistory adds a record at now to every saved run without telling the receiver, so the
// history no longer matches what the receiver cached for it. A steady poll that reads only those cached values
// still sends nothing and publishes no snapshot; one that scans a run's history sees the record and does both.
func assertSteadyPollReadsNoHistory(t *testing.T, c *core) {
	t.Helper()
	traces, logs, metrics := &consumertest.TracesSink{}, &consumertest.LogsSink{}, &consumertest.MetricsSink{}
	c.traces, c.logs, c.metrics = traces, logs, metrics
	before := map[registry.Key]registry.Snapshot{}
	for _, state := range c.state.Runs {
		key := registry.Key{Harness: state.Run.Harness, RunID: state.Run.SessionID}
		before[key], _ = c.registry.Get(key)
		state.Run.TurnTimes = append(slices.Clone(state.Run.TurnTimes), c.now())
	}
	if err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sent := traces.SpanCount() + logs.LogRecordCount() + metrics.DataPointCount(); sent != 0 {
		t.Fatalf("a steady poll read the history of settled runs: it sent %d records", sent)
	}
	for key, snapshot := range before {
		if got, _ := c.registry.Get(key); !reflect.DeepEqual(got, snapshot) {
			t.Fatalf("a steady poll read the history of settled runs: it republished %s", key.RunID)
		}
	}
}
