package sessions

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

// recordedCore is a synthetic core with sinks for every signal and a clock the test moves.
type recordedCore struct {
	core    *core
	adapter *syntheticAdapter
	home    string
	now     time.Time
	traces  *consumertest.TracesSink
	logs    *consumertest.LogsSink
	metrics *consumertest.MetricsSink
}

func newRecordedCore(t *testing.T) *recordedCore {
	t.Helper()
	c, adapter, home := newSyntheticCore(t, 6, 4)
	r := &recordedCore{core: c, adapter: adapter, home: home, traces: &consumertest.TracesSink{},
		logs: &consumertest.LogsSink{}, metrics: &consumertest.MetricsSink{}}
	c.traces, c.logs, c.metrics = r.traces, r.logs, r.metrics
	c.now = func() time.Time { return r.now }
	c.resource = newResource("test", "test-host")
	for _, id := range []string{"run-0000", "run-0001"} {
		run := adapter.runs[id]
		run.Status, run.EndedAt = harness.StatusRunning, time.Time{}
		adapter.runs[id] = run
	}
	return r
}

func syntheticKey(id string) registry.Key { return registry.Key{Harness: "synthetic", RunID: id} }

// write records a run as the adapter's current parse of its session file and changes the file, as a harness
// writing records would.
func (r *recordedCore) write(t *testing.T, run harness.Run) {
	t.Helper()
	name := run.SessionID + ".jsonl"
	if _, known := r.adapter.runs[run.SessionID]; !known {
		r.adapter.refs = append(r.adapter.refs, harness.SessionRef{RunID: run.SessionID, Files: []string{name}})
	}
	r.adapter.runs[run.SessionID] = run
	// The size tracks the records and both statuses, so the receiver sees every change as a changed file.
	body := []byte(string(run.Status) + string(run.ClosedStatus) + strings.Repeat(".", run.LLMTurns+len(run.ToolCalls)))
	if err := os.WriteFile(filepath.Join(r.home, name), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// grow appends a turn with a tool call to a run.
func (r *recordedCore) grow(t *testing.T, id string, at time.Time) {
	t.Helper()
	run := r.adapter.runs[id]
	run.LLMTurns++
	run.TurnTimes = append(run.TurnTimes, at)
	run.ToolCalls = append(run.ToolCalls, harness.ToolCall{ID: id + "-late", Name: "Edit", StartedAt: at.Add(time.Second),
		EndedAt: at.Add(2 * time.Second)})
	r.write(t, run)
}

func (r *recordedCore) poll(t *testing.T, uncached bool) {
	t.Helper()
	if uncached {
		r.core.cache = map[string]*runCache{}
	}
	if err := r.core.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (r *recordedCore) output(t *testing.T) []string {
	t.Helper()
	var out []string
	add := func(kind string, body []byte, err error) {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, kind+" "+string(body))
	}
	for _, batch := range r.traces.AllTraces() {
		body, err := (&ptrace.JSONMarshaler{}).MarshalTraces(batch)
		add("traces", body, err)
	}
	for _, batch := range r.logs.AllLogs() {
		body, err := (&plog.JSONMarshaler{}).MarshalLogs(batch)
		add("logs", body, err)
	}
	for _, batch := range r.metrics.AllMetrics() {
		body, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(batch)
		add("metrics", body, err)
	}
	return out
}

// savedState checks that sessions.json holds the core's current state, so skipping unchanged writes never loses a
// change, and returns that state without the session file sizes and times, which differ between homes.
func (r *recordedCore) savedState(t *testing.T) string {
	t.Helper()
	disk, err := os.ReadFile(filepath.Join(r.core.home, "state", "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	memory, err := json.Marshal(r.core.state)
	if err != nil {
		t.Fatal(err)
	}
	if string(disk) != string(memory) {
		t.Fatalf("sessions.json is behind the core's state\ndisk:   %s\nmemory: %s", disk, memory)
	}
	var state struct {
		Runs map[string]map[string]any `json:"runs"`
		Rest map[string]any            `json:"-"`
	}
	if err = json.Unmarshal(memory, &state); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(memory, &state.Rest); err != nil {
		t.Fatal(err)
	}
	for _, run := range state.Runs {
		delete(run, "files")
	}
	state.Rest["runs"] = state.Runs
	body, err := json.Marshal(state.Rest)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

type historyStep struct {
	name   string
	at     time.Duration
	change func(*testing.T, *recordedCore)
}

func settleHistory() []historyStep {
	minute := func(n int) time.Time { return syntheticStart.Add(time.Duration(n) * time.Minute) }
	return []historyStep{
		{name: "first poll, two runs open", at: 10 * time.Minute},
		{name: "nothing changed", at: 10 * time.Minute},
		{name: "native telemetry claims the next tool call, open run grows", at: 12 * time.Minute, change: func(t *testing.T, r *recordedCore) {
			r.core.registry.NoteNative(syntheticKey("run-0000"), minute(11))
			r.core.registry.RestoreNativeTool(syntheticKey("run-0000"), "run-0000-late", "native-late")
			r.grow(t, "run-0000", minute(11))
		}},
		{name: "child and orphan appear before their parents", at: 20 * time.Minute, change: func(t *testing.T, r *recordedCore) {
			child := syntheticRun("run-child", 2)
			child.StartedAt = minute(19)
			child.TurnTimes = []time.Time{minute(19).Add(3 * time.Second), minute(19).Add(6 * time.Second)}
			child.ToolCalls, child.EndedAt = nil, minute(19).Add(9*time.Second)
			orphan := child
			child.Parent = &harness.ParentRef{SessionID: "run-parent", ToolCallID: "run-parent-spawn"}
			orphan.SessionID, orphan.Parent = "run-orphan", &harness.ParentRef{SessionID: "run-gone", ToolCallID: "gone"}
			r.write(t, child)
			r.write(t, orphan)
		}},
		{name: "parent appears", at: 25 * time.Minute, change: func(t *testing.T, r *recordedCore) {
			parent := syntheticRun("run-parent", 1)
			parent.StartedAt = minute(18)
			parent.TurnTimes = []time.Time{minute(18)}
			parent.ToolCalls = []harness.ToolCall{{ID: "run-parent-spawn", Name: "Task", StartedAt: minute(18).Add(time.Second),
				EndedAt: minute(21), SpawnedSessionIDs: []string{"run-child", "run-inferred"}}}
			parent.EndedAt = minute(22)
			r.write(t, parent)
		}},
		{name: "idle run closes, grown run stays open", at: 35 * time.Minute},
		{name: "steady after close", at: 36 * time.Minute},
		{name: "grown run closes", at: 45 * time.Minute},
		{name: "settled run closed by idle learns its outcome late", at: 45*time.Minute + 30*time.Second, change: func(t *testing.T, r *recordedCore) {
			run := r.adapter.runs["run-0000"]
			run.ClosedStatus = harness.StatusFailed
			r.write(t, run)
		}},
		{name: "closed run completes", at: 46 * time.Minute, change: func(t *testing.T, r *recordedCore) {
			run := r.adapter.runs["run-0001"]
			run.Status = harness.StatusCompleted
			r.write(t, run)
		}},
		{name: "native telemetry claims a tool call while every run is settled", at: 47 * time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.RestoreNativeTool(syntheticKey("run-0005"), "run-0005-1-0", "native-x")
		}},
		{name: "native telemetry is last seen while every run is settled", at: 48 * time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.RestoreNativeLast(syntheticKey("run-0005"), minute(48))
		}},
		{name: "native telemetry is first seen while every run is settled", at: 49 * time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.NoteNative(syntheticKey("run-0005"), minute(30))
		}},
		{name: "completed run grows again", at: 50 * time.Minute, change: func(t *testing.T, r *recordedCore) {
			r.grow(t, "run-0003", minute(49))
		}},
		{name: "orphan is pinned as its own root", at: 51 * time.Minute},
		{name: "every run is past the lookback", at: 8 * 24 * time.Hour},
		{name: "a stale run grows", at: 8*24*time.Hour + time.Minute, change: func(t *testing.T, r *recordedCore) {
			r.grow(t, "run-0002", minute(8*24*60))
		}},
		{name: "restart", at: 8*24*time.Hour + 2*time.Minute, change: func(t *testing.T, r *recordedCore) {
			r.core.registry = registry.New()
			if err := r.core.start(r.home); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "steady after restart", at: 8*24*time.Hour + 3*time.Minute},
		// Each registry change comes alone while every run is settled, so only that change can mark the state dirty.
		{name: "registry learns an owner", at: 8*24*time.Hour + 4*time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.NoteOwner(syntheticKey("run-0004"), "owner-a")
		}},
		{name: "registry learns a work id", at: 8*24*time.Hour + 5*time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.NoteWorkID(syntheticKey("run-0003"), "work-a")
		}},
		{name: "registry learns a parent", at: 8*24*time.Hour + 6*time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.RecordParent(syntheticKey("run-0005"), syntheticKey("run-0002"), "run-0002-0-0")
		}},
		{name: "child names its parent session but not the spawning call", at: 8*24*time.Hour + 7*time.Minute, change: func(t *testing.T, r *recordedCore) {
			at := minute(8*24*60 + 7)
			child := syntheticRun("run-inferred", 1)
			child.StartedAt, child.TurnTimes, child.ToolCalls, child.EndedAt = at, []time.Time{at.Add(3 * time.Second)}, nil, at.Add(6*time.Second)
			child.Parent = &harness.ParentRef{SessionID: "run-parent"}
			r.write(t, child)
		}},
		{name: "native telemetry confirms the inferred spawning call", at: 8*24*time.Hour + 8*time.Minute, change: func(_ *testing.T, r *recordedCore) {
			r.core.registry.RecordParent(syntheticKey("run-inferred"), syntheticKey("run-parent"), "run-parent-spawn")
		}},
		{name: "steady at the end", at: 8*24*time.Hour + 9*time.Minute},
	}
}

// TestSettledRunsMatchUncachedPolls runs the same history through a core that skips settled runs and one whose
// cache is cleared before every poll, which emits from every run as the receiver did before runs could settle.
// After every step both must have sent the same batches, saved the same state and published the same registry
// snapshots.
func TestSettledRunsMatchUncachedPolls(t *testing.T) {
	cached, uncached := newRecordedCore(t), newRecordedCore(t)
	for _, step := range settleHistory() {
		for _, r := range []*recordedCore{cached, uncached} {
			if step.change != nil {
				step.change(t, r)
			}
			r.now = syntheticStart.Add(step.at)
			r.poll(t, r == uncached)
		}
		want, got := uncached.output(t), cached.output(t)
		if len(got) != len(want) {
			t.Fatalf("%s: cached core sent %d batches, uncached %d", step.name, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: batch %d differs\ncached:   %s\nuncached: %s", step.name, i, got[i], want[i])
			}
		}
		if got, want := cached.savedState(t), uncached.savedState(t); got != want {
			t.Fatalf("%s: saved state differs\ncached:   %s\nuncached: %s", step.name, got, want)
		}
		for id := range uncached.adapter.runs {
			got, gotOK := cached.core.registry.Get(syntheticKey(id))
			want, wantOK := uncached.core.registry.Get(syntheticKey(id))
			if gotOK != wantOK || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: registry snapshot of %s differs\ncached:   %+v\nuncached: %+v", step.name, id, got, want)
			}
		}
	}
	if len(cached.output(t)) == 0 {
		t.Fatal("the history sent nothing")
	}
	assertHistoryExercised(t, cached)
}

// assertHistoryExercised checks that the history reached the paths it is meant to cover, so a change to the
// synthetic runs cannot quietly turn it into a test of steady polls only.
func assertHistoryExercised(t *testing.T, r *recordedCore) {
	t.Helper()
	runs := r.core.state.Runs
	state := func(id string) *runState { return runs[stateKey("synthetic", id)] }
	child, _ := r.core.registry.Get(syntheticKey("run-child"))
	parent, _ := r.core.registry.Get(syntheticKey("run-parent"))
	inferred, _ := r.core.registry.Get(syntheticKey("run-inferred"))
	checks := map[string]bool{
		"registry owner applied":          state("run-0004").Run.Owner == "owner-a",
		"registry work id applied":        state("run-0003").NativeWorkID == "work-a",
		"registry parent applied":         state("run-0005").Run.Parent != nil && state("run-0005").Run.Parent.SessionID == "run-0002",
		"native claim kept the file span": !slices.Contains(state("run-0000").Tools, "run-0000-late"),
		"late tool span sent":             slices.Contains(state("run-0003").Tools, "run-0003-late"),
		"child joined its parent's trace": child.TraceID != "" && child.TraceID == parent.TraceID,
		"orphan pinned as its own root":   r.core.state.Roots.Roots[stateKey("synthetic", "run-orphan")] != "",
		"native parent call published":    inferred.Run.Parent != nil && inferred.Run.Parent.ToolCallID == "run-parent-spawn",
		"late outcome sent its ended record": slices.ContainsFunc(state("run-0000").AcceptedLogs, func(key string) bool {
			return strings.Contains(key, `/"failed"#`)
		}),
	}
	for name, ok := range checks {
		if !ok {
			t.Errorf("history did not exercise: %s", name)
		}
	}
}
