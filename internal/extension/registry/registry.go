// Package registry implements Ember's shared session registry extension.
package registry

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

type Key struct{ Harness, RunID string }
type SpanRef struct{ TraceID, SpanID string }
type Snapshot struct {
	Run                                     harness.Run
	TraceID, RootKey, RootSessionID, WorkID string
	Segments                                []tree.Segment
	ToolSpans                               map[string]SpanRef
	Idle                                    time.Duration
	LastRecord                              time.Time
	StartedBy                               string
	// StartedByFallback is set when StartedBy came from an ancestor's owner or the default human, which the run's
	// own owner outranks once native telemetry names it.
	StartedByFallback bool
	WorkstreamID      string
	Active            []string
}

// AdoptOwner records owner as the run's owner when it has none, and as StartedBy when that is empty or a fallback.
func (s *Snapshot) AdoptOwner(owner string) {
	if s.Run.Owner != "" || owner == "" {
		return
	}
	s.Run.Owner = owner
	s.ownerStartedBy()
}
func (s *Snapshot) ownerStartedBy() {
	if s.Run.Owner != "" && (s.StartedBy == "" || s.StartedByFallback) {
		s.StartedBy, s.StartedByFallback = s.Run.Harness+":"+s.Run.Owner, false
	}
}

type Source interface {
	Resolve(context.Context, Key, time.Time) (Snapshot, error)
}
type parent struct {
	key      Key
	call     string
	revision uint64
}
type resolveCall struct {
	done chan struct{}
	err  error
}

type Registry struct {
	mu                       sync.RWMutex
	snaps                    map[Key]Snapshot
	parents                  map[Key]parent
	parentAttempts           map[Key]uint64
	owners                   map[string]Key
	native                   map[Key]time.Time
	nativeLast               map[Key]time.Time
	nativeWorkIDs            map[Key]string
	nativeCalls              map[Key]map[string]string
	nativeRevisions          map[Key]uint64
	emitted                  map[Key]map[string]SpanRef
	reserved                 map[Key]map[string]SpanRef
	source                   Source
	lastResolve              map[Key]time.Time
	inflight                 map[Key]*resolveCall
	unresolved, hashMismatch uint64
	dropped                  map[string]uint64
	started                  time.Time
}

func New() *Registry {
	return &Registry{snaps: map[Key]Snapshot{}, parents: map[Key]parent{}, parentAttempts: map[Key]uint64{}, owners: map[string]Key{}, native: map[Key]time.Time{}, nativeLast: map[Key]time.Time{}, nativeWorkIDs: map[Key]string{}, nativeCalls: map[Key]map[string]string{}, nativeRevisions: map[Key]uint64{}, emitted: map[Key]map[string]SpanRef{}, reserved: map[Key]map[string]SpanRef{}, lastResolve: map[Key]time.Time{}, inflight: map[Key]*resolveCall{}, dropped: map[string]uint64{}, started: time.Now()}
}
func FromHost(host component.Host, id component.ID) (*Registry, error) {
	extension, ok := host.GetExtensions()[id]
	if !ok {
		return nil, fmt.Errorf("registry extension %s is not configured", id)
	}
	r, ok := extension.(*Extension)
	if !ok {
		return nil, fmt.Errorf("extension %s is not an Ember registry", id)
	}
	return r.registry, nil
}
func (r *Registry) SetSource(source Source) { r.mu.Lock(); r.source = source; r.mu.Unlock() }
func copyRun(in harness.Run) harness.Run {
	out := in
	if in.Parent != nil {
		p := *in.Parent
		out.Parent = &p
	}
	out.Usage = make(map[string]harness.Usage, len(in.Usage))
	for k, v := range in.Usage {
		out.Usage[k] = v
	}
	out.TurnTimes = append([]time.Time(nil), in.TurnTimes...)
	out.ToolCalls = append([]harness.ToolCall(nil), in.ToolCalls...)
	for i := range out.ToolCalls {
		out.ToolCalls[i].SpawnedSessionIDs = append([]string(nil), in.ToolCalls[i].SpawnedSessionIDs...)
	}
	return out
}
func copySnapshot(in Snapshot) Snapshot {
	out := in
	out.Run = copyRun(in.Run)
	out.Segments = append([]tree.Segment(nil), in.Segments...)
	out.Active = append([]string(nil), in.Active...)
	out.ToolSpans = make(map[string]SpanRef, len(in.ToolSpans))
	for k, v := range in.ToolSpans {
		out.ToolSpans[k] = v
	}
	return out
}
func (r *Registry) Put(snapshot Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot = copySnapshot(snapshot)
	key := Key{snapshot.Run.Harness, snapshot.Run.SessionID}
	// The receiver's snapshot is authoritative for StartedBy, so a removed attribution record clears it; only an
	// owner learned from native telemetry carries over.
	if previous, ok := r.snaps[key]; ok {
		snapshot.AdoptOwner(previous.Run.Owner)
	}
	snapshot.ownerStartedBy()
	if workID := r.nativeWorkIDs[key]; workID != "" {
		snapshot.WorkID = workID
	}
	r.snaps[key] = snapshot
	for _, call := range snapshot.Run.ToolCalls {
		r.owners[ownerKey(key.Harness, call.ID)] = key
	}
}
func (r *Registry) Get(key Key) (Snapshot, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.snaps[key]
	return copySnapshot(s), ok
}
func (r *Registry) Segment(key Key, at time.Time) (tree.Segment, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.snaps[key]
	if !ok {
		return tree.Segment{}, false
	}
	return tree.SegmentAt(s.Segments, at, s.Idle)
}
func ownerKey(harnessName, callID string) string {
	return fmt.Sprintf("%d:%s%s", len(harnessName), harnessName, callID)
}
func (r *Registry) ToolOwner(harnessName, callID string) (Key, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	k, ok := r.owners[ownerKey(harnessName, callID)]
	return k, ok
}
func (r *Registry) ToolCall(key Key, id string) (harness.ToolCall, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.snaps[key]
	if !ok {
		return harness.ToolCall{}, false
	}
	for _, c := range s.Run.ToolCalls {
		if c.ID == id {
			return c, true
		}
	}
	return harness.ToolCall{}, false
}

// RecordParent records parentKey and its tool call as key's parent and reports whether key has that parent now. It
// refuses an edge that would make key its own ancestor through recorded parents or the parents in the runs' files.
func (r *Registry) RecordParent(key, parentKey Key, callID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.descends(parentKey, key) {
		return false
	}
	previous := r.parents[key]
	if previous.key == parentKey && previous.call == callID {
		return true
	}
	r.parents[key] = parent{key: parentKey, call: callID, revision: previous.revision + 1}
	return true
}

// descends reports whether key is ancestor or one of its descendants. r.mu must be held.
func (r *Registry) descends(key, ancestor Key) bool {
	seen := map[Key]bool{}
	for !seen[key] {
		if key == ancestor {
			return true
		}
		seen[key] = true
		if p, ok := r.parents[key]; ok {
			key = p.key
		} else if s, ok := r.snaps[key]; ok && s.Run.Parent != nil && s.Run.Parent.SessionID != key.RunID {
			key = Key{Harness: key.Harness, RunID: s.Run.Parent.SessionID}
		} else {
			return false
		}
	}
	return false
}
func (r *Registry) Parent(key Key) (Key, string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.parents[key]
	return p.key, p.call, ok
}
func parentSnapshotStale(snapshot Snapshot, parent Key, call string, ok bool) bool {
	return ok && (snapshot.Run.Parent == nil || snapshot.Run.Parent.SessionID != parent.RunID || snapshot.Run.Parent.ToolCallID != call)
}
func (r *Registry) NoteWorkID(key Key, workID string) {
	if workID == "" {
		return
	}
	r.mu.Lock()
	r.nativeWorkIDs[key] = workID
	if snapshot, ok := r.snaps[key]; ok {
		snapshot.WorkID = workID
		r.snaps[key] = snapshot
	}
	r.mu.Unlock()
}
func (r *Registry) WorkID(key Key) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	workID, ok := r.nativeWorkIDs[key]
	return workID, ok
}
func (r *Registry) NoteOwner(key Key, owner string) {
	r.mu.Lock()
	s, ok := r.snaps[key]
	if ok && s.Run.Owner == "" {
		s.AdoptOwner(owner)
		r.snaps[key] = s
	}
	r.mu.Unlock()
}

// Owner returns the owner recorded for a run without copying its snapshot.
func (r *Registry) Owner(key Key) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.snaps[key]
	return s.Run.Owner, ok
}
func (r *Registry) IncUnresolved()           { r.mu.Lock(); r.unresolved++; r.mu.Unlock() }
func (r *Registry) IncHashKeyMismatch()      { r.mu.Lock(); r.hashMismatch++; r.mu.Unlock() }
func (r *Registry) RecordDropped(key string) { r.mu.Lock(); r.dropped[key]++; r.mu.Unlock() }
func (r *Registry) Resolve(ctx context.Context, key Key, after time.Time) (Snapshot, error) {
	for attempt := 0; ; attempt++ {
		r.mu.Lock()
		if call := r.inflight[key]; call != nil {
			r.mu.Unlock()
			select {
			case <-call.done:
				if call.err != nil {
					return Snapshot{}, call.err
				}
				s, ok := r.Get(key)
				if !ok {
					return Snapshot{}, errors.New("resolved run not found")
				}
				parentKey, parentCall, hasParent := r.Parent(key)
				if attempt == 0 && parentSnapshotStale(s, parentKey, parentCall, hasParent) {
					continue
				}
				return s, nil
			case <-ctx.Done():
				return Snapshot{}, ctx.Err()
			}
		}
		parent, hasParent := r.parents[key]
		parentStale := parentSnapshotStale(r.snaps[key], parent.key, parent.call, hasParent)
		parentRefreshDue := parentStale && (attempt > 0 || r.parentAttempts[key] != parent.revision)
		if time.Since(r.lastResolve[key]) < time.Second && !parentRefreshDue {
			r.mu.Unlock()
			s, ok := r.Get(key)
			if !ok {
				return Snapshot{}, errors.New("run not found")
			}
			return s, nil
		}
		source := r.source
		if source == nil {
			r.mu.Unlock()
			return Snapshot{}, errors.New("registry source is not configured")
		}
		call := &resolveCall{done: make(chan struct{})}
		r.inflight[key] = call
		if parentStale {
			r.parentAttempts[key] = parent.revision
		}
		r.lastResolve[key] = time.Now()
		r.mu.Unlock()
		snapshot, err := source.Resolve(ctx, key, after)
		if err == nil {
			r.Put(snapshot)
		}
		r.mu.Lock()
		delete(r.inflight, key)
		call.err = err
		close(call.done)
		r.mu.Unlock()
		if err != nil {
			return Snapshot{}, err
		}
		snapshot, _ = r.Get(key)
		parentKey, parentCall, hasParent := r.Parent(key)
		if attempt == 0 && parentSnapshotStale(snapshot, parentKey, parentCall, hasParent) {
			continue
		}
		return snapshot, nil
	}
}
