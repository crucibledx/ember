package ember

import (
	"slices"
	"time"

	"github.com/crucibledx/ember/internal/extension/registry"
)

// Runs waiting for an inbound parent span are bounded like the gateway's spawn map (spec 0001 §10): a child process
// such as `claude -p` exports its spans before the caller's span that started it ends, which can be a long tool call.
const (
	inboundEntries = 100000
	inboundTTL     = 24 * time.Hour
)

// awaitParent remembers that a top span of entry's run names a parent span Ember has not seen. If Ember moves that
// span later, its run becomes entry's run's parent, so the child's later spans and file spans follow it; spans
// already exported stay where they are.
func (p *emberProcessor) awaitParent(entry *spanEntry) {
	p.inbound.update(spanKey{trace: entry.oldTrace, span: entry.span.ParentSpanID()}, func(waiting []registry.Key) []registry.Key {
		if slices.Contains(waiting, entry.key) {
			return waiting
		}
		return append(slices.Clone(waiting), entry.key)
	})
}

// adoptWaiting records a moved span's run and tool call as the parent of the other runs whose top spans named that
// span before it arrived.
func (p *emberProcessor) adoptWaiting(entry *spanEntry) {
	waiting, _ := p.inbound.take(spanKey{trace: entry.oldTrace, span: entry.oldSpan})
	for _, child := range waiting {
		if child != entry.key {
			p.registry.RecordParent(child, entry.key, entry.call)
		}
	}
}
