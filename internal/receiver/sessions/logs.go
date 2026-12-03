package sessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/tree"
)

func logResourceState(c *core, resource plog.ResourceLogs) *runState {
	runID, _ := resource.Resource().Attributes().Get("service.instance.id")
	for _, scope := range resource.ScopeLogs().All() {
		for _, record := range scope.LogRecords().All() {
			harnessName, _ := record.Attributes().Get("ember.harness")
			return c.state.Runs[stateKey(harnessName.Str(), runID.Str())]
		}
	}
	return nil
}
func pruneLogs(out plog.Logs) {
	out.ResourceLogs().RemoveIf(func(r plog.ResourceLogs) bool { return resourceLogCount(r) == 0 })
}
func resourceLogCount(r plog.ResourceLogs) int {
	n := 0
	for _, s := range r.ScopeLogs().All() {
		n += s.LogRecords().Len()
	}
	return n
}

// logIdentity includes an ended record's status, so a late turn outcome that changes it sends a corrected record.
func logIdentity(resource plog.ResourceLogs, record plog.LogRecord) string {
	identity := statuslessLogIdentity(resource, record)
	if status, ok := record.Attributes().Get("ember.agent.status"); ok {
		identity += fmt.Sprintf("/%q", status.Str())
	}
	return identity
}

// statuslessLogIdentity is the identity checkpoints saved before ended records carried their status; such a
// checkpoint still counts as accepted, so an upgrade re-sends nothing.
func statuslessLogIdentity(resource plog.ResourceLogs, record plog.LogRecord) string {
	runID, _ := resource.Resource().Attributes().Get("service.instance.id")
	harnessName, _ := record.Attributes().Get("ember.harness")
	event, _ := record.Attributes().Get("event.name")
	call, _ := record.Attributes().Get("gen_ai.tool.call.id")
	turn, _ := record.Attributes().Get("ember.llm.turn")
	return fmt.Sprintf("%q/%d/%q/%q/%q/%d", stateKey(harnessName.Str(), runID.Str()), record.Timestamp(), event.Str(), record.SpanID().String(), call.Str(), turn.Int())
}
func logCounts(out plog.Logs) map[string]int {
	counts := map[string]int{}
	for _, resource := range out.ResourceLogs().All() {
		for _, scope := range resource.ScopeLogs().All() {
			for _, record := range scope.LogRecords().All() {
				counts[logIdentity(resource, record)]++
			}
		}
	}
	return counts
}
func logExportIdentity(record plog.LogRecord) string {
	return fmt.Sprintf("%s/%s/%d", record.TraceID(), record.SpanID(), record.Timestamp())
}
func acceptedLogCounts(out, failed plog.Logs) map[string]int {
	accepted := logCounts(out)
	candidates := map[string]map[string]bool{}
	for _, resource := range out.ResourceLogs().All() {
		for _, scope := range resource.ScopeLogs().All() {
			for _, record := range scope.LogRecords().All() {
				exportID := logExportIdentity(record)
				if candidates[exportID] == nil {
					candidates[exportID] = map[string]bool{}
				}
				candidates[exportID][logIdentity(resource, record)] = true
			}
		}
	}
	for _, resource := range failed.ResourceLogs().All() {
		for _, scope := range resource.ScopeLogs().All() {
			for _, record := range scope.LogRecords().All() {
				identity := logIdentity(resource, record)
				if accepted[identity] > 0 {
					accepted[identity]--
					continue
				}
				matches := candidates[logExportIdentity(record)]
				if len(matches) == 0 {
					return map[string]int{}
				}
				for candidate := range matches {
					accepted[candidate] = 0
				}
			}
		}
	}
	return accepted
}
func logCheckpoint(identity string, occurrence int) string {
	return fmt.Sprintf("%s#%d", identity, occurrence)
}
func (c *core) emitLogs(ctx context.Context, forest *tree.Forest, keys map[string]nodeKey, now time.Time) error {
	settled := func(id string) bool { return settledAt(c.runCache(id).logs, keys[id]) }
	out := emit.Logs(pending(forest, settled), c.emitConfig())
	if err := ctx.Err(); err != nil {
		return err
	}
	original := plog.NewLogs()
	out.CopyTo(original)
	for _, resource := range out.ResourceLogs().All() {
		if err := ctx.Err(); err != nil {
			return err
		}
		state := logResourceState(c, resource)
		if state == nil {
			continue
		}
		ordinals := map[int64]int{}
		occurrences := map[string]int{}
		fresh := recent(state.Run, now, c.lookback())
		accepted := stringSet(state.AcceptedLogs)
		for _, scope := range resource.ScopeLogs().All() {
			scope.LogRecords().RemoveIf(func(record plog.LogRecord) bool {
				at := record.Timestamp().AsTime()
				ordinals[at.UnixNano()]++
				identity := logIdentity(resource, record)
				occurrences[identity]++
				legacy := statuslessLogIdentity(resource, record)
				if legacy != identity {
					occurrences[legacy]++
				}
				if !fresh {
					return true
				}
				if state.AcceptedLogs != nil {
					return accepted[logCheckpoint(identity, occurrences[identity])] ||
						legacy != identity && accepted[logCheckpoint(legacy, occurrences[legacy])]
				}
				if at.Before(state.LogTime) {
					return true
				}
				return at.Equal(state.LogTime) && ordinals[at.UnixNano()] <= state.LogOrdinal
			})
		}
		// A fresh run still on the legacy LogTime checkpoint stays pending until a commit moves it to AcceptedLogs.
		// A stale run sends nothing until it changes, whatever its checkpoint.
		if resourceLogCount(resource) == 0 && (state.AcceptedLogs != nil || !fresh) {
			id := stateKey(state.Run.Harness, state.Run.SessionID)
			mark := keys[id]
			c.runCache(id).logs = &mark
		}
	}
	pruneLogs(out)
	if out.LogRecordCount() == 0 {
		return nil
	}
	c.dirty = true
	checkpoint := plog.NewLogs()
	out.CopyTo(checkpoint)
	accepted := logCounts(checkpoint)
	err := c.logs.ConsumeLogs(ctx, out)
	if err != nil {
		var partial consumererror.Logs
		if errors.As(err, &partial) {
			accepted = acceptedLogCounts(checkpoint, partial.Data())
		} else {
			accepted = map[string]int{}
		}
	}
	c.commitLogs(original, accepted)
	return err
}
func (c *core) commitLogs(out plog.Logs, accepted map[string]int) {
	for _, resource := range out.ResourceLogs().All() {
		state := logResourceState(c, resource)
		if state == nil {
			continue
		}
		if state.AcceptedLogs == nil {
			state.AcceptedLogs = []string{}
		}
		occurrences := map[string]int{}
		checkpoints := stringSet(state.AcceptedLogs)
		for _, scope := range resource.ScopeLogs().All() {
			for _, record := range scope.LogRecords().All() {
				identity := logIdentity(resource, record)
				occurrences[identity]++
				key := logCheckpoint(identity, occurrences[identity])
				if checkpoints[key] || accepted[identity] == 0 {
					continue
				}
				checkpoints[key] = true
				state.AcceptedLogs = append(state.AcceptedLogs, key)
				accepted[identity]--
			}
		}
		slices.Sort(state.AcceptedLogs)
	}
}
