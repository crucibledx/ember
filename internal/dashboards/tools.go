package dashboards

import (
	"fmt"

	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
	"github.com/grafana/grafana-foundation-sdk/go/table"
)

const toolsNote = readingNote + ` Durations come from Ember's tool call log records in Loki and leave out tools that wait
for a person, so a question left open overnight does not count as a slow tool. Every panel honours the harness, work
item and kind filters; this dashboard has no person filter because the log records do not name one.`

func toolsAndMCP(h harnesses) *dashboard.DashboardBuilder {
	q := promQL{kind: true}
	l := logQL{kind: true, waitTools: h.waitToolsPattern()}
	calls := q.total(toolCallsMetric, rangeWindow)
	errors := q.total(toolCallsMetric, rangeWindow, failed)
	byTool := []string{labelTool}
	byMCP := []string{labelMCPServer, labelMCPTool}
	return newDashboard("ember-tools-mcp", "Ember · Tools and MCP",
		"Tool and MCP calls, error rates and durations.", "5m", filters(q, promSource(), lokiSource(), tempoSource())...).
		WithPanel(textPanel("How to read", toolsNote).Height(4)).
		WithRow(row("In the range")).
		WithPanel(statPanel("Tool calls", "Tool calls made in the range.", countUnit, instant(calls, ""))).
		WithPanel(statPanel("Tool errors", "Tool calls in the range that returned an error.", countUnit,
			instant(errors, ""))).
		WithPanel(statPanel("Tool error rate", "Tool errors divided by tool calls.", "percentunit",
			instant(ratio(errors, calls), ""))).
		WithPanel(statPanel("MCP calls", "Calls to MCP server tools in the range.", countUnit,
			instant(q.total(toolCallsMetric, rangeWindow, viaMCP), ""))).
		WithPanel(statPanel("MCP errors", "MCP tool calls in the range that returned an error.", countUnit,
			instant(q.total(toolCallsMetric, rangeWindow, viaMCP, failed), ""))).
		WithRow(row("Tools")).
		WithPanel(barsPanel("Calls by tool", "The 15 most called tools.", countUnit,
			instant(topk(15, positive(q.growth(toolCallsMetric, rangeWindow, byTool))), "{{"+labelTool+"}}"))).
		WithPanel(barsPanel("Error rate by tool", "The 15 tools with the highest share of failed calls.", "percentunit",
			instant(topk(15, ratio(q.growth(toolCallsMetric, rangeWindow, byTool, failed),
				q.growth(toolCallsMetric, rangeWindow, byTool))), "{{"+labelTool+"}}"))).
		WithPanel(lokiBarsPanel("Slowest tools (p95)", "95th percentile duration of finished calls, from log records.",
			"ms", labelTool, lokiInstant("A", "sort_desc("+topk(15, l.quantile("0.95", rangeWindow))+")", "{{"+labelTool+"}}"))).
		WithPanel(seriesPanel("Tool calls by tool", "Tool calls in each interval.", countUnit,
			series(positive(q.growth(toolCallsMetric, intervalWindow, byTool)), "{{"+labelTool+"}}")).Span(24)).
		WithRow(row("MCP")).
		WithPanel(barsPanel("Calls by MCP server", "Calls to each MCP server's tools.", countUnit,
			instant(positive(q.growth(toolCallsMetric, rangeWindow, []string{labelMCPServer}, viaMCP)),
				"{{"+labelMCPServer+"}}"))).
		WithPanel(barsPanel("Calls by MCP tool", "The 15 most called MCP tools.", countUnit,
			instant(topk(15, positive(q.growth(toolCallsMetric, rangeWindow, byMCP, viaMCP))),
				"{{"+labelMCPServer+"}} / {{"+labelMCPTool+"}}"))).
		WithPanel(barsPanel("Error rate by MCP tool", "The 15 MCP tools with the highest share of failed calls.",
			"percentunit", instant(topk(15, ratio(q.growth(toolCallsMetric, rangeWindow, byMCP, viaMCP, failed),
				q.growth(toolCallsMetric, rangeWindow, byMCP, viaMCP))), "{{"+labelMCPServer+"}} / {{"+labelMCPTool+"}}"))).
		WithRow(row("Failed and slow calls")).
		WithPanel(failedCalls(l)).
		WithPanel(slowCalls(l))
}

// The tables of single tool calls show at most this many of the range's newest log records.
const (
	failedLimit = 100
	slowLimit   = 500
	// slowCall is the shortest duration, in milliseconds, of a call in the slow calls table.
	slowCall = 10000
)

// failedCalls lists the newest failed tool calls of the range from their log records, linked to their traces.
func failedCalls(l logQL) *table.PanelBuilder {
	return logTablePanel("Failed tool calls",
		fmt.Sprintf("The %d most recent tool calls in the range that returned an error.", failedLimit), "Time",
		[]column{
			label("Time", "Time"), label(labelSession, "Session", logsOfRun(clickedValue)), label(labelTool, "Tool"),
			label(labelErrorType, "Error"), label(traceIDName, "Trace", traceOf()),
		}, nil, logLines("failed", l.toolCalls(failed), failedLimit))
}

// slowCalls lists the newest finished tool calls of the range that took at least slowCall, slowest first, without
// tools that wait for a person.
func slowCalls(l logQL) *table.PanelBuilder {
	return logTablePanel("Slow tool calls",
		fmt.Sprintf("Finished tool calls of %d s or more in the range, slowest first (the %d most recent).",
			slowCall/1000, slowLimit), "Duration",
		[]column{
			label(labelSession, "Session", logsOfRun(clickedValue)), label(labelTool, "Tool"),
			label(durationField, "Duration"), label(traceIDName, "Trace", traceOf()),
		}, []string{durationField},
		logLines("slow", l.finished(fmt.Sprintf("%s >= %d", durationField, slowCall)), slowLimit)).Unit("ms")
}
