package dashboards

import (
	"fmt"
	"strings"
)

// Ember's log records in Loki: OTLP ingestion indexes service.name and keeps the other attributes as structured
// metadata, with dots turned into underscores.
const (
	emberStream   = `{service_name="ember"}`
	toolCallEvent = `event_name="ember.tool.call"`
	durationField = "ember_tool_duration_ms"
	traceIDName   = "trace_id"
)

// logQL builds a dashboard's Loki queries over §7's ember.tool.call records, under the dashboard's filters.
type logQL struct {
	kind bool
	// waitTools is a regular expression of the tools that wait for a person; empty when no adapter names one.
	waitTools string
}

func (l logQL) toolCalls(extra ...string) string {
	parts := []string{emberStream, toolCallEvent, matcher(labelHarness, varHarness), matcher(labelWorkID, varWorkID)}
	if l.kind {
		parts = append(parts, matcher(labelKind, varKind))
	}
	return strings.Join(append(parts, extra...), " | ")
}

// finished selects the records of finished tool calls that do not wait for a person, plus extra filters.
func (l logQL) finished(extra ...string) string {
	filters := []string{durationField + `!=""`}
	if l.waitTools != "" {
		filters = append(filters, fmt.Sprintf("%s!~`%s`", labelTool, l.waitTools))
	}
	return l.toolCalls(append(filters, extra...)...)
}

// durations unwraps the duration of every finished tool call that does not wait for a person.
func (l logQL) durations() string {
	return l.finished() + " | unwrap " + durationField
}

// quantile is the q-quantile of tool call durations in window by tool.
func (l logQL) quantile(q, window string) string {
	return fmt.Sprintf("quantile_over_time(%s, %s [%s]) by (%s)", q, l.durations(), window, labelTool)
}
