package dashboards

import (
	"fmt"
	"regexp"

	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
	"github.com/grafana/grafana-foundation-sdk/go/table"
)

const costNote = readingNote + ` Credits and each harness's own money metric are shown side by side and never converted
into each other. A harness that reports usage without the model shows it under model ` + "`unknown`" + `.`

func cost(h harnesses) *dashboard.DashboardBuilder {
	q := promQL{human: true, kind: true}
	board := newDashboard("ember-cost", "Ember · Cost",
		"Tokens by type and model; credits and each harness's money metric, never converted.", "5m",
		filters(q, promSource())...).
		WithPanel(textPanel("How to read", costNote).Height(4)).
		WithRow(row("In the range")).
		WithPanel(statPanel("Tokens", "Tokens of every type used in the range.", countUnit,
			instant(q.total(tokensMetric, rangeWindow), ""))).
		WithPanel(statPanel("Credits", "Credits used in the range, for harnesses that report credits.", countUnit,
			instant(q.total(creditsMetric, rangeWindow), "")))
	for _, m := range h.money {
		board = board.WithPanel(statPanel(fmt.Sprintf("Cost reported by %s", m.harness),
			fmt.Sprintf("%s's own cost metric in %s, as reported.", m.harness, m.unit), moneyUnit(m.unit),
			instant(fmt.Sprintf("sum(increase(%s[%s]))", q.native(m.metric), rangeWindow), "")))
	}
	board = board.WithRow(row("Over time")).
		WithPanel(seriesPanel("Tokens by type", "Tokens used in each interval.", countUnit,
			series(q.growth(tokensMetric, intervalWindow, []string{labelTokenType}), "{{"+labelTokenType+"}}"))).
		WithPanel(seriesPanel("Credits by harness", "Credits used in each interval.", countUnit,
			series(q.growth(creditsMetric, intervalWindow, []string{labelHarness}), "{{"+labelHarness+"}}")))
	for _, m := range h.money {
		board = board.WithPanel(seriesPanel(fmt.Sprintf("Cost reported by %s", m.harness),
			fmt.Sprintf("%s's own cost metric in %s, in each interval.", m.harness, m.unit), moneyUnit(m.unit),
			series(fmt.Sprintf("sum(increase(%s[%s]))", q.native(m.metric), intervalWindow), m.harness)))
	}
	return board.WithRow(row("By model and run")).
		WithPanel(barsPanel("Tokens by model", "Tokens used in the range per model.", countUnit,
			instant(positive(q.growth(tokensMetric, rangeWindow, []string{labelModel})), "{{"+labelModel+"}}"))).
		WithPanel(barsPanel("Tokens by model and type", "Tokens used in the range per model and token type.", countUnit,
			instant(positive(q.growth(tokensMetric, rangeWindow, []string{labelModel, labelTokenType})),
				"{{"+labelModel+"}} {{"+labelTokenType+"}}"))).
		WithPanel(barsPanel("Credits by model", "Credits used in the range per model.", countUnit,
			instant(positive(q.growth(creditsMetric, rangeWindow, []string{labelModel})), "{{"+labelModel+"}}"))).
		WithPanel(usageTable(q))
}

// usageTable lists the runs that worked in the range by their token and credit use inside it.
func usageTable(q promQL) *table.PanelBuilder {
	bySession := []string{labelSession}
	return tablePanel("Usage by run", "Runs that worked in the range, with the tokens and credits they used in it.",
		"Tokens", []column{
			label(labelSession, "Session"), label(labelAgent, "Agent"), label(labelKind, "Kind"),
			label(labelHarness, "Harness"), label(labelWorkID, "Work item"), label(labelHuman, "Started by"),
			value("tokens", "Tokens"), value("credits", "Credits"),
		},
		tabular("runs", q.active(rangeWindow, nil, labelAgent, labelKind, labelHarness, labelWorkID, labelHuman)),
		tabular("tokens", positive(q.growth(tokensMetric, rangeWindow, bySession))),
		tabular("credits", positive(q.growth(creditsMetric, rangeWindow, bySession))),
	)
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// moneyUnit is Grafana's unit for an ISO 4217 currency code, else the unit as a suffix.
func moneyUnit(unit string) string {
	if currencyCode.MatchString(unit) {
		return "currency" + unit
	}
	return "suffix: " + unit
}
