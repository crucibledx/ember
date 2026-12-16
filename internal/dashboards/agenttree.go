package dashboards

import (
	"fmt"

	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
	"github.com/grafana/grafana-foundation-sdk/go/nodegraph"
	"github.com/grafana/grafana-foundation-sdk/go/table"
)

const treeNote = readingNote + ` The tree shows work items, then workstreams, then each run under the run that started
it; a run whose parent did not work in the range hangs from its workstream or work item. Inside a node: tokens (top) and
tool calls (bottom). Click a node or a session for its logs and spans.`

func agentTree(harnesses) *dashboard.DashboardBuilder {
	q := promQL{human: true}
	count := func(expr string) query { return instant("count("+expr+")", "") }
	return newDashboard("ember-agent-tree", "Ember · Agent tree",
		"Runs as a tree: work item, workstream, orchestrator, agents and subagents.", "1m",
		filters(q, promSource(), lokiSource(), tempoSource())...).
		WithPanel(textPanel("How to read", treeNote).Height(4)).
		WithRow(row("Runs")).
		WithPanel(statPanel("Runs", "Runs that used tokens or called a tool in the range.", countUnit,
			count(q.active(rangeWindow, nil)))).
		WithPanel(statPanel("Working now", "Runs that used tokens or called a tool in the last 5 minutes of the range.",
			countUnit, count(q.active("5m", nil)))).
		WithPanel(statPanel("Workstreams", "Workstreams with a run that worked in the range.", countUnit,
			count(q.countBy(rangeWindow, []string{inWorkstr}, labelWorkstr)))).
		WithPanel(statPanel("Failed runs", "Runs that worked in the range and ended failed.", countUnit,
			count(q.active(rangeWindow, []string{failedState})))).
		WithRow(row("Tree")).
		WithPanel(treePanel(q)).
		WithPanel(runsTable(q))
}

func treePanel(q promQL) *nodegraph.PanelBuilder {
	runLinks := []link{logsOfRun(nodeIDField), spansOfRun(nodeIDField)}
	return nodegraph.NewPanelBuilder().Title("Agent tree").Datasource(promDS).Height(20).Span(24).
		Description("Runs that worked in the range, under their work item and workstream.").
		Targets([]query{
			tabular("nodes", treeNodes(q)),
			tabular("tokens", perNode(q, tokensMetric)),
			tabular("calls", perNode(q, toolCallsMetric)),
			tabular("errors", perNode(q, toolCallsMetric, failed)),
			tabular("edges", treeEdges(q)),
		}).
		WithTransformation(dashboard.DataTransformerConfig{
			Id: "merge", Options: map[string]any{},
			Filter: &dashboard.MatcherConfig{Id: "byRefId", Options: "/^(nodes|tokens|calls|errors)$/"},
		}).
		WithTransformation(dashboard.DataTransformerConfig{Id: "organize", Options: map[string]any{
			"renameByName": map[string]string{
				"Value #tokens": "mainstat", "Value #calls": "secondarystat", "Value #errors": "detail__tool errors",
			},
			"excludeByName": map[string]bool{"Time": true, "Value #nodes": true, "Value #edges": true},
		}}).
		OverrideByName("id", []dashboard.DynamicConfigValue{{Id: "links", Value: runLinks}}).
		Unit(countUnit).Decimals(0).ZoomMode(nodegraph.ZoomModeCooperative)
}

// treeNodes is one row per run that worked in the range, plus one per work item and workstream it belongs to.
func treeNodes(q promQL) string {
	runs := q.active(rangeWindow, nil, labelAgent, labelKind, labelStatus)
	runs = relabel(relabel(relabel(relabel(runs, "id", labelSession), "title", labelAgent), "subtitle", labelKind),
		"detail__status", labelStatus)
	group := func(where, prefix, src, subtitle string) string {
		nodes := prefixed(q.active(rangeWindow, []string{where}, src), "id", prefix, src)
		return constant(relabel(nodes, "title", src), "subtitle", subtitle)
	}
	return fmt.Sprintf("max by (id, title, subtitle, detail__status) (%s or %s or %s)", runs,
		group(inWorkstr, "workstream:", labelWorkstr, "workstream"), group(inWorkItem, "work:", labelWorkID, "work item"))
}

// perNode is metric's growth in the range per run, keyed by node id.
func perNode(q promQL, metric string, extra ...string) string {
	return fmt.Sprintf("sum by (id) (%s)", relabel(positive(q.growth(metric, rangeWindow, []string{labelSession}, extra...)),
		"id", labelSession))
}

// treeEdges links each run to its parent when the parent worked in the range too, else to its workstream, else to
// its work item, and each workstream to its work item.
func treeEdges(q promQL) string {
	parentWorked := relabel(q.active(rangeWindow, nil), labelParent, labelSession)
	top := func(where ...string) string {
		return fmt.Sprintf("(%s unless on (%s) %s)",
			q.active(rangeWindow, where, labelParent, labelWorkstr, labelWorkID), labelParent, parentWorked)
	}
	children := fmt.Sprintf("(%s and on (%s) %s)", q.active(rangeWindow, nil, labelParent), labelParent, parentWorked)
	toRun := func(expr string) string { return relabel(expr, "target", labelSession) }
	edges := []string{
		toRun(relabel(children, "source", labelParent)),
		toRun(prefixed(top(inWorkstr), "source", "workstream:", labelWorkstr)),
		toRun(prefixed(top(noWorkstr, inWorkItem), "source", "work:", labelWorkID)),
		prefixed(prefixed(q.active(rangeWindow, []string{inWorkstr, inWorkItem}, labelWorkstr, labelWorkID),
			"source", "work:", labelWorkID), "target", "workstream:", labelWorkstr),
	}
	all := edges[0]
	for _, edge := range edges[1:] {
		all += " or " + edge
	}
	return fmt.Sprintf(`max by (id, source, target) (label_join(%s, "id", "->", "source", "target"))`, all)
}

// runsTable lists the runs that worked in the range with their usage, linked to their logs and spans.
func runsTable(q promQL) *table.PanelBuilder {
	session := label(labelSession, "Session", logsOfRun(clickedValue), spansOfRun(clickedValue))
	return tablePanel("Runs", "Runs that worked in the range; tokens, tool calls and errors are growth inside it.",
		"Tokens", []column{
			session, label(labelAgent, "Agent"), label(labelKind, "Kind"), label(labelHarness, "Harness"),
			label(labelWorkID, "Work item"), label(labelWorkstr, "Workstream"), label(labelParent, "Parent"),
			label(labelHuman, "Started by"), label(labelStatus, "Status"),
			value("tokens", "Tokens"), value("calls", "Tool calls"), value("errors", "Errors"),
		},
		tabular("runs", q.active(rangeWindow, nil, labelAgent, labelKind, labelHarness, labelWorkID, labelWorkstr,
			labelParent, labelHuman, labelStatus)),
		tabular("tokens", positive(q.growth(tokensMetric, rangeWindow, []string{labelSession}))),
		tabular("calls", positive(q.growth(toolCallsMetric, rangeWindow, []string{labelSession}))),
		tabular("errors", positive(q.growth(toolCallsMetric, rangeWindow, []string{labelSession}, failed))),
	).Height(12)
}
