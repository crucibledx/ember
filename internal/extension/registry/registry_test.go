package registry

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

type fakeSource struct {
	calls atomic.Int64
	block chan struct{}
}

func (s *fakeSource) Resolve(ctx context.Context, key Key, after time.Time) (Snapshot, error) {
	s.calls.Add(1)
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		}
	}
	return Snapshot{Run: harness.Run{Harness: key.Harness, SessionID: key.RunID, StartedAt: time.Now()}, TraceID: "trace", RootKey: "root", WorkID: "work"}, nil
}
func TestRegistryCopiesAndStatus(t *testing.T) {
	r := New()
	run := harness.Run{Harness: "fake", SessionID: "run", Usage: map[string]harness.Usage{"model": {Input: 1}}, ToolCalls: []harness.ToolCall{{ID: "call", SpawnedSessionIDs: []string{"child"}}}}
	r.Put(Snapshot{Run: run, Segments: []tree.Segment{{Number: 1}}, ToolSpans: map[string]SpanRef{"call": {SpanID: "span"}}})
	run.Usage["model"] = harness.Usage{Input: 9}
	run.ToolCalls[0].SpawnedSessionIDs[0] = "changed"
	got, _ := r.Get(Key{"fake", "run"})
	if got.Run.Usage["model"].Input != 1 || got.Run.ToolCalls[0].SpawnedSessionIDs[0] != "child" {
		t.Fatal("input was not copied")
	}
	got.Run.Usage["model"] = harness.Usage{}
	again, _ := r.Get(Key{"fake", "run"})
	if again.Run.Usage["model"].Input != 1 {
		t.Fatal("output was not copied")
	}
	r.NoteOwner(Key{"fake", "run"}, "native")
	r.Put(Snapshot{Run: run})
	owner, _ := r.Get(Key{"fake", "run"})
	if owner.Run.Owner != "native" || owner.StartedBy != "fake:native" {
		t.Fatal("native owner attribution was not preserved")
	}
	r.NoteNative(Key{"fake", "run"}, time.Unix(1, 0))
	r.IncUnresolved()
	r.IncHashKeyMismatch()
	r.RecordDropped("secret.value")
	body, err := json.Marshal(r.status(&Config{Mode: "agent"}))
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if json.Unmarshal(body, &value) != nil {
		t.Fatal("invalid status")
	}
	for _, key := range []string{"version", "mode", "pid", "user", "uptime_s", "hash_key_id", "hash_key_mismatch", "harnesses", "unresolved", "dropped"} {
		if _, ok := value[key]; !ok {
			t.Errorf("missing %s", key)
		}
	}
	if value["harnesses"] == nil || value["dropped"] == nil {
		t.Fatal("null array")
	}
}
func TestRegistryResolveSingleflight(t *testing.T) {
	r := New()
	source := &fakeSource{block: make(chan struct{})}
	r.SetSource(source)
	key := Key{"fake", "run"}
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.Resolve(context.Background(), key, time.Time{}); err != nil {
				t.Error(err)
			}
		}()
	}
	for source.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(source.block)
	wg.Wait()
	if source.calls.Load() != 1 {
		t.Fatalf("calls=%d", source.calls.Load())
	}
	if _, err := r.Resolve(context.Background(), key, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if source.calls.Load() != 1 {
		t.Fatal("resolve was not throttled")
	}
}

type sourceFunc func(context.Context, Key, time.Time) (Snapshot, error)

func (f sourceFunc) Resolve(ctx context.Context, key Key, after time.Time) (Snapshot, error) {
	return f(ctx, key, after)
}

func TestRegistryResolveRefreshesChangedParentWithinThrottleWindow(t *testing.T) {
	r := New()
	key := Key{Harness: "fake", RunID: "child"}
	calls := 0
	r.SetSource(sourceFunc(func(_ context.Context, key Key, _ time.Time) (Snapshot, error) {
		calls++
		snapshot := Snapshot{Run: harness.Run{Harness: key.Harness, SessionID: key.RunID}, TraceID: "standalone"}
		if parent, call, ok := r.Parent(key); ok {
			snapshot.Run.Parent = &harness.ParentRef{SessionID: parent.RunID, ToolCallID: call}
			snapshot.TraceID = "caller"
		}
		return snapshot, nil
	}))
	first, err := r.Resolve(context.Background(), key, time.Time{})
	if err != nil || first.TraceID != "standalone" {
		t.Fatalf("first resolve = %q, %v", first.TraceID, err)
	}
	r.RecordParent(key, Key{Harness: "fake", RunID: "caller"}, "spawn")
	second, err := r.Resolve(context.Background(), key, time.Time{})
	if err != nil || second.TraceID != "caller" || calls != 2 {
		t.Fatalf("parent refresh = %q, %v, calls=%d", second.TraceID, err, calls)
	}
	if _, err := r.Resolve(context.Background(), key, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("refreshed snapshot was not throttled: calls=%d", calls)
	}
}
func TestRegistryResolveThrottlesFailedParentRefresh(t *testing.T) {
	r := New()
	key := Key{Harness: "fake", RunID: "child"}
	r.Put(Snapshot{Run: harness.Run{Harness: key.Harness, SessionID: key.RunID}, TraceID: "standalone"})
	calls := 0
	r.SetSource(sourceFunc(func(context.Context, Key, time.Time) (Snapshot, error) {
		calls++
		return Snapshot{}, errors.New("discovery failed")
	}))
	parent := Key{Harness: "fake", RunID: "caller"}
	r.RecordParent(key, parent, "spawn")
	for range 3 {
		_, _ = r.Resolve(context.Background(), key, time.Time{})
	}
	if calls != 1 {
		t.Fatalf("failed parent refresh bypassed throttle: calls=%d", calls)
	}
	r.RecordParent(key, parent, "spawn")
	_, _ = r.Resolve(context.Background(), key, time.Time{})
	if calls != 1 {
		t.Fatalf("identical parent recording bypassed throttle: calls=%d", calls)
	}
	r.RecordParent(key, parent, "changed-call")
	_, _ = r.Resolve(context.Background(), key, time.Time{})
	if calls != 2 {
		t.Fatalf("changed parent revision did not refresh immediately: calls=%d", calls)
	}
	_, _ = r.Resolve(context.Background(), key, time.Time{})
	if calls != 2 {
		t.Fatalf("failed changed parent revision bypassed throttle: calls=%d", calls)
	}
	r.mu.Lock()
	r.lastResolve[key] = time.Now().Add(-2 * time.Second)
	r.mu.Unlock()
	_, _ = r.Resolve(context.Background(), key, time.Time{})
	if calls != 3 {
		t.Fatalf("parent refresh did not retry after throttle expiry: calls=%d", calls)
	}
}
func TestRegistryResolveRefreshesParentChangedDuringSingleflight(t *testing.T) {
	r := New()
	key := Key{Harness: "fake", RunID: "child"}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	r.SetSource(sourceFunc(func(_ context.Context, key Key, _ time.Time) (Snapshot, error) {
		call := calls.Add(1)
		snapshot := Snapshot{Run: harness.Run{Harness: key.Harness, SessionID: key.RunID}, TraceID: "standalone"}
		if call == 1 {
			close(started)
			<-release
			return snapshot, nil
		}
		if parent, parentCall, ok := r.Parent(key); ok {
			snapshot.Run.Parent = &harness.ParentRef{SessionID: parent.RunID, ToolCallID: parentCall}
			snapshot.TraceID = "caller"
		}
		return snapshot, nil
	}))
	type result struct {
		snapshot Snapshot
		err      error
	}
	results := make(chan result, 2)
	resolve := func() {
		snapshot, err := r.Resolve(context.Background(), key, time.Time{})
		results <- result{snapshot, err}
	}
	go resolve()
	<-started
	waiterReady := make(chan struct{})
	go func() {
		close(waiterReady)
		resolve()
	}()
	<-waiterReady
	time.Sleep(10 * time.Millisecond)
	r.RecordParent(key, Key{Harness: "fake", RunID: "caller"}, "spawn")
	close(release)
	for range 2 {
		result := <-results
		if result.err != nil || result.snapshot.TraceID != "caller" {
			t.Fatalf("resolution after parent change = %q, %v", result.snapshot.TraceID, result.err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("source calls = %d, want one stale attempt and one refresh", calls.Load())
	}
}

func TestRegistryRecordParentRefusesCycles(t *testing.T) {
	r := New()
	session, subagent := Key{"fake", "s"}, Key{"fake", "s/a1"}
	r.Put(Snapshot{Run: harness.Run{Harness: "fake", SessionID: subagent.RunID, Parent: &harness.ParentRef{SessionID: "s", ToolCallID: "task"}}})
	if r.RecordParent(session, subagent, "grep") {
		t.Error("a session became the child of the subagent its files say it started")
	}
	a, b, c := Key{"fake", "a"}, Key{"fake", "b"}, Key{"fake", "c"}
	if !r.RecordParent(b, a, "spawn") || !r.RecordParent(c, b, "spawn") || !r.RecordParent(c, b, "spawn") {
		t.Fatal("a chain of recorded parents was refused")
	}
	if r.RecordParent(a, c, "spawn") {
		t.Error("a run became the child of its grandchild")
	}
	if r.RecordParent(a, a, "spawn") {
		t.Error("a run became its own parent")
	}
	for _, key := range []Key{session, a} {
		if parent, call, ok := r.Parent(key); ok {
			t.Errorf("%v parent = %v %q, want none", key, parent, call)
		}
	}
}
