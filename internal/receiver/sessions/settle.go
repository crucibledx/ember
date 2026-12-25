package sessions

import (
	"slices"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

// nodeKey holds every input the emitters and the registry snapshot read from a forest node, with version standing
// in for the run's records. While a node's key stays the same, regenerating its spans, logs, metrics or snapshot
// would produce the same values, so the poll skips the work for nodes whose last result left nothing to send.
type nodeKey struct {
	version                                                  uint64
	rootKey, rootSession, workstream, workID, startedBy      string
	active, parent, parentCall, runParent, parentSpan, owner string
	runParentCall                                            string
	status                                                   harness.RunStatus
	held, detached, open, startedByFallback                  bool
	segments, children                                       int
}

// runCache is the in-memory record of what the last polls established for one run. A key is set only when the
// signal had nothing left to send for the node at that key.
type runCache struct {
	version   uint64
	published *nodeKey
	traces    *nodeKey
	logs      *nodeKey
	metrics   *nodeKey
	// segments were computed from the run at segmentsVersion with its last segment closed as segmentsClosed.
	segments        []tree.Segment
	segmentsVersion uint64
	segmentsClosed  bool
	// last is tree.LastRecord of the run at lastVersion, when lastSet.
	last        time.Time
	lastVersion uint64
	lastSet     bool
	// nativeRevision is the registry's native-call revision last copied into the run's state.
	nativeRevision uint64
}

// segments returns tree.Segments for each run, recomputed only when the run changed or its last segment closed.
func (c *core) segments(now time.Time) func(harness.Run) []tree.Segment {
	return func(run harness.Run) []tree.Segment {
		entry := c.runCache(stateKey(run.Harness, run.SessionID))
		closed := tree.RunClosedAt(run, c.lastRecord(run), now, c.config.Idle)
		if entry.segments == nil || entry.segmentsVersion != entry.version || entry.segmentsClosed != closed {
			entry.segments = tree.Segments(run, c.config.Idle, now)
			entry.segmentsVersion, entry.segmentsClosed = entry.version, closed
		}
		return slices.Clone(entry.segments)
	}
}

// lastRecord returns tree.LastRecord(run), scanning the records only when the run changed. Record times change
// only through updateRun, which bumps the version.
func (c *core) lastRecord(run harness.Run) time.Time {
	entry := c.runCache(stateKey(run.Harness, run.SessionID))
	if !entry.lastSet || entry.lastVersion != entry.version {
		entry.last, entry.lastVersion, entry.lastSet = tree.LastRecord(run), entry.version, true
	}
	return entry.last
}

func (c *core) runCache(id string) *runCache {
	entry := c.cache[id]
	if entry == nil {
		entry = &runCache{}
		c.cache[id] = entry
	}
	return entry
}

func (c *core) nodeKeys(forest *tree.Forest) map[string]nodeKey {
	keys := make(map[string]nodeKey, len(forest.Nodes))
	for _, node := range forest.Nodes {
		id := stateKey(node.Run.Harness, node.Run.SessionID)
		key := nodeKey{
			version: c.runCache(id).version, rootKey: node.RootKey, rootSession: node.RootSessionID,
			workstream: node.WorkstreamID, workID: node.WorkID, startedBy: node.StartedBy, startedByFallback: node.StartedByFallback,
			active: strings.Join(node.Active, "\x00"), parentSpan: node.ParentSpanID(), owner: node.Run.Owner,
			status: node.Status, held: node.Held, detached: node.Detached, segments: len(node.Segments), children: len(node.Children),
		}
		key.open = len(node.Segments) != 0 && !node.Segments[len(node.Segments)-1].Closed
		if node.Parent != nil {
			key.parent, key.parentCall = node.Parent.SessionID, node.Parent.ToolCallID
		}
		if node.Run.Parent != nil {
			key.runParent, key.runParentCall = node.Run.Parent.SessionID, node.Run.Parent.ToolCallID
		}
		keys[id] = key
	}
	return keys
}

func settledAt(mark *nodeKey, key nodeKey) bool { return mark != nil && *mark == key }

// pending returns a forest holding only the nodes for which settled reports false. Emitting from it yields the
// same records for those nodes as emitting from the whole forest.
func pending(forest *tree.Forest, settled func(id string) bool) *tree.Forest {
	out := &tree.Forest{Nodes: make(map[string]*tree.Node, len(forest.Nodes))}
	for name, node := range forest.Nodes {
		if !settled(stateKey(node.Run.Harness, node.Run.SessionID)) {
			out.Nodes[name] = node
		}
	}
	return out
}
