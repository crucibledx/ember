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

// parentRemap returns the remap of the parent span that entry names outside its request. When Ember has not seen that
// span, entry's run waits for it: if Ember moves it later, its run becomes entry's run's parent, so the child's later
// spans and file spans follow it; spans already exported stay where they are. The lookup and the wait share
// p.adopting with publish, so a parent published by a concurrent request is either found here or finds the waiter.
func (p *emberProcessor) parentRemap(entry *spanEntry) (remap, bool) {
	key := spanKey{trace: entry.oldTrace, span: entry.span.ParentSpanID()}
	p.adopting.Lock()
	defer p.adopting.Unlock()
	parent, ok := p.cache.get(key)
	// A span that names a tool call no run's files hold yet only guessed its run from the session id: it may belong
	// to a subagent, so it does not stand for a child run.
	if !ok && (!entry.guessed || entry.call == "") {
		p.inbound.update(key, func(waiting []registry.Key) []registry.Key {
			if slices.Contains(waiting, entry.key) {
				return waiting
			}
			return append(slices.Clone(waiting), entry.key)
		})
	}
	return parent, ok
}

// publish stores entry's remap and, when Ember moved the span, records its run and tool call as the parent of the
// other runs whose top spans named it before it arrived.
func (p *emberProcessor) publish(entry *spanEntry) {
	key := spanKey{trace: entry.oldTrace, span: entry.oldSpan}
	p.adopting.Lock()
	p.cache.put(key, remap{
		moved: entry.placement.moved, run: entry.key, toolID: entry.call,
		newTrace: entry.placement.trace, newSpan: entry.placement.newSpan,
	})
	waiting, _ := p.inbound.take(key)
	p.adopting.Unlock()
	if !entry.placement.moved {
		return
	}
	for _, child := range waiting {
		if child != entry.key {
			p.registry.RecordParent(child, entry.key, entry.call)
		}
	}
}
