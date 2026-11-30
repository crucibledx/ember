package ember

import (
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

func (p *emberProcessor) noteWorkID(snapshot *registry.Snapshot, key registry.Key, resource pcommon.Resource) {
	value, ok := resource.Attributes().Get("ember.work.id")
	if !ok || value.Type() != pcommon.ValueTypeStr || value.Str() == "" {
		return
	}
	p.registry.NoteWorkID(key, value.Str())
	snapshot.WorkID = value.Str()
}

func (p *emberProcessor) applyNativeWorkID(snapshot *registry.Snapshot, key registry.Key) {
	current := snapshot
	seen := map[registry.Key]bool{}
	for !seen[key] {
		seen[key] = true
		if workID, ok := p.registry.WorkID(key); ok {
			snapshot.WorkID = workID
			return
		}
		parent, _, ok := p.registry.Parent(key)
		if !ok && current != nil && current.Run.Parent != nil {
			parent = registry.Key{Harness: key.Harness, RunID: current.Run.Parent.SessionID}
			ok = parent.RunID != ""
		}
		if !ok {
			return
		}
		key = parent
		next, found := p.registry.Get(key)
		if found {
			current = &next
		} else {
			current = nil
		}
	}
}

func (p *emberProcessor) noteUnresolvedWorkID(adapter harness.Adapter, attrs, resource pcommon.Map) {
	value, ok := resource.Get("ember.work.id")
	if !ok || value.Type() != pcommon.ValueTypeStr || value.Str() == "" {
		return
	}
	mapping := adapter.Mapping()
	session := attribute(attrs, resource, mapping.SessionKey)
	agent := attribute(attrs, resource, mapping.SubagentKey)
	call := attribute(attrs, resource, mapping.ToolCallKeys...)
	key := registry.Key{Harness: adapter.Name()}
	switch {
	case session != "" && agent != "":
		key.RunID = session + "/" + agent
	case call != "" && agent == "":
		owner, found := p.registry.ToolOwner(adapter.Name(), call)
		if found && candidateMatches(session, owner) {
			key = owner
		} else if session != "" {
			key.RunID = session
		}
	case session != "":
		key.RunID = session
	}
	if key.RunID != "" {
		p.registry.NoteWorkID(key, value.Str())
	}
}

func (p *emberProcessor) noteLogWorkIDs(logs plog.Logs) {
	for _, resource := range logs.ResourceLogs().All() {
		adapter, matched := matchResource(p.adapters, resource.Resource())
		if !matched {
			continue
		}
		for _, scope := range resource.ScopeLogs().All() {
			for _, record := range scope.LogRecords().All() {
				p.noteUnresolvedWorkID(adapter, record.Attributes(), resource.Resource().Attributes())
			}
		}
	}
}

func (p *emberProcessor) noteMetricWorkIDs(metrics pmetric.Metrics) {
	for _, resource := range metrics.ResourceMetrics().All() {
		adapter, matched := matchResource(p.adapters, resource.Resource())
		if !matched {
			continue
		}
		for _, scope := range resource.ScopeMetrics().All() {
			for _, metric := range scope.Metrics().All() {
				visitPoints(metric, func(attrs pcommon.Map, _ time.Time) {
					p.noteUnresolvedWorkID(adapter, attrs, resource.Resource().Attributes())
				})
			}
		}
	}
}
