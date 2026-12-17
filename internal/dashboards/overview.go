package dashboards

import (
	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
	"github.com/grafana/grafana-foundation-sdk/go/table"
)

func overview(harnesses) *dashboard.DashboardBuilder {
	q := promQL{human: true, kind: true}
	calls := q.total(toolCallsMetric, rangeWindow)
	errors := q.total(toolCallsMetric, rangeWindow, failed)
	return newDashboard("ember-overview", "Ember · Overview",
		"Runs, tool calls, errors and people, per harness and work item.", "5m",
		filters(q, promSource())...).
		WithPanel(textPanel("How to read", readingNote).Height(3)).
		WithRow(row("In the range")).
		WithPanel(statPanel("Runs", "Runs that used tokens or called a tool in the range.", countUnit,
			instant("count("+q.active(rangeWindow, nil)+")", ""))).
		WithPanel(statPanel("Tool calls", "Tool calls made in the range.", countUnit, instant(calls, ""))).
		WithPanel(statPanel("Tool errors", "Tool calls in the range that returned an error.", countUnit,
			instant(errors, ""))).
		WithPanel(statPanel("Tool error rate", "Tool errors divided by tool calls.", "percentunit",
			instant(ratio(errors, calls), ""))).
		WithPanel(statPanel("Tokens", "Tokens of every type used in the range.", countUnit,
			instant(q.total(tokensMetric, rangeWindow), ""))).
		WithPanel(statPanel("People", "People who started a run that worked in the range.", countUnit,
			instant("count("+q.countBy(rangeWindow, []string{startedBy}, labelHuman)+")", ""))).
		WithRow(row("Over time")).
		WithPanel(seriesPanel("Runs by kind", "Runs that used tokens or called a tool in each interval.", countUnit,
			series(q.countBy(intervalWindow, nil, labelKind), "{{"+labelKind+"}}"))).
		WithPanel(seriesPanel("Tool calls and errors by harness", "Tool calls and tool errors in each interval.",
			countUnit,
			series(q.growth(toolCallsMetric, intervalWindow, []string{labelHarness}), "{{"+labelHarness+"}} calls"),
			series(q.growth(toolCallsMetric, intervalWindow, []string{labelHarness}, failed),
				"{{"+labelHarness+"}} errors"))).
		WithRow(row("By harness, kind, person and work item")).
		WithPanel(barsPanel("Runs by harness", "Runs that worked in the range.", countUnit,
			instant(q.countBy(rangeWindow, nil, labelHarness), "{{"+labelHarness+"}}"))).
		WithPanel(barsPanel("Runs by kind", "Runs that worked in the range.", countUnit,
			instant(q.countBy(rangeWindow, nil, labelKind), "{{"+labelKind+"}}"))).
		WithPanel(barsPanel("Runs by person", "Runs that worked in the range, by the person who started them.",
			countUnit, instant(topk(15, q.countBy(rangeWindow, []string{startedBy}, labelHuman)), "{{"+labelHuman+"}}"))).
		WithPanel(workItemsTable(q))
}

// workItemsTable shows, per work item, the runs that worked in the range and the growth of their sums inside it.
func workItemsTable(q promQL) *table.PanelBuilder {
	by := []string{labelWorkID}
	return tablePanel("Work items", "Runs that worked in the range per work item, and their tool calls, errors and tokens.",
		"Tokens", []column{
			label(labelWorkID, "Work item"), value("runs", "Runs"), value("calls", "Tool calls"),
			value("errors", "Errors"), value("tokens", "Tokens"),
		},
		tabular("runs", q.countBy(rangeWindow, []string{inWorkItem}, labelWorkID)),
		tabular("calls", positive(q.growth(toolCallsMetric, rangeWindow, by, inWorkItem))),
		tabular("errors", positive(q.growth(toolCallsMetric, rangeWindow, by, inWorkItem, failed))),
		tabular("tokens", positive(q.growth(tokensMetric, rangeWindow, by, inWorkItem))),
	)
}
