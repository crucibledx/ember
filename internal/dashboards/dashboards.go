// Package dashboards generates Ember's Grafana dashboards (spec 0001 §13) at build time. The JSON goes to
// dashboards/; nothing here is linked into the ember binary.
package dashboards

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/grafana/grafana-foundation-sdk/go/cog"
	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
	"github.com/prometheus/otlptranslator"

	"github.com/crucibledx/ember/internal/harness"
)

// readingNote opens every dashboard's "How to read" panel.
const readingNote = `A run counts in the range when it used tokens or called a tool in it. Counts and sums are growth
inside the range, so a run reopened after a pause counts only its new work. An empty panel shows No data, not zero. A
run's status is ` + "`unknown`" + ` when its harness does not report how it ended.`

// File is one generated dashboard.
type File struct {
	Name string
	JSON []byte
}

// harnesses is what the dashboards take from the registered adapters.
type harnesses struct {
	// waitTools are tool names that wait for a person, left out of tool durations.
	waitTools []string
	money     []moneyMetric
}

// moneyMetric is an adapter's native cost metric (spec 0001 §4 Mapping.Metrics).
type moneyMetric struct {
	harness, metric, unit string
}

// Generate builds the four dashboards of spec 0001 §13 for the given adapters.
func Generate(adapters []harness.Adapter) ([]File, error) {
	facts, err := collect(adapters)
	if err != nil {
		return nil, err
	}
	builders := []struct {
		name  string
		build func(harnesses) *dashboard.DashboardBuilder
	}{
		{"ember-agent-tree.json", agentTree},
		{"ember-overview.json", overview},
		{"ember-tools-mcp.json", toolsAndMCP},
		{"ember-cost.json", cost},
	}
	files := make([]File, 0, len(builders))
	for _, b := range builders {
		built, err := b.build(facts).Build()
		if err != nil {
			return nil, fmt.Errorf("build %s: %w", b.name, err)
		}
		data, err := json.MarshalIndent(built, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", b.name, err)
		}
		files = append(files, File{Name: b.name, JSON: append(data, '\n')})
	}
	return files, nil
}

func collect(adapters []harness.Adapter) (harnesses, error) {
	namer := otlptranslator.NewMetricNamer("", otlptranslator.UnderscoreEscapingWithSuffixes)
	var facts harnesses
	for _, adapter := range adapters {
		mapping := adapter.Mapping()
		facts.waitTools = append(facts.waitTools, mapping.WaitTools...)
		if mapping.Metrics.Cost == "" {
			continue
		}
		name, err := namer.Build(otlptranslator.Metric{
			Name: mapping.Metrics.Cost, Unit: mapping.Metrics.CostUnit, Type: otlptranslator.MetricTypeMonotonicCounter,
		})
		if err != nil {
			return harnesses{}, fmt.Errorf("prometheus name of %s cost metric: %w", adapter.Name(), err)
		}
		facts.money = append(facts.money, moneyMetric{harness: adapter.Name(), metric: name, unit: mapping.Metrics.CostUnit})
	}
	slices.Sort(facts.waitTools)
	facts.waitTools = slices.Compact(facts.waitTools)
	return facts, nil
}

// waitToolsPattern matches the tools that wait for a person, or nothing when no adapter names one.
func (h harnesses) waitToolsPattern() string {
	if len(h.waitTools) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(h.waitTools))
	for _, name := range h.waitTools {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	return strings.Join(quoted, "|")
}

func newDashboard(uid, title, description string, refresh string, variables ...cog.Builder[dashboard.VariableModel]) *dashboard.DashboardBuilder {
	return dashboard.NewDashboardBuilder(title).Uid(uid).Description(description).Tags([]string{"ember"}).
		Time("now-24h", "now").Refresh(refresh).Timezone("browser").Tooltip(dashboard.DashboardCursorSyncCrosshair).
		Variables(variables)
}

func dataSourceVariable(name, kind, label string) *dashboard.DatasourceVariableBuilder {
	return dashboard.NewDatasourceVariableBuilder(name).Label(label).Type(kind)
}

// filterVariable lists the values of a lineage label. All matches every value, an empty one included.
func filterVariable(name, label, title string) *dashboard.QueryVariableBuilder {
	query := fmt.Sprintf("label_values(%s, %s)", lineageMetric, label)
	return dashboard.NewQueryVariableBuilder(name).Label(title).Datasource(promDS).
		Query(dashboard.StringOrMap{String: &query}).Definition(query).
		Multi(true).IncludeAll(true).AllValue(".*").
		Refresh(dashboard.VariableRefreshOnTimeRangeChanged).Sort(dashboard.VariableSortAlphabeticalAsc)
}

// filters returns the data source variables and the filter variables a dashboard offers.
func filters(q promQL, sources ...*dashboard.DatasourceVariableBuilder) []cog.Builder[dashboard.VariableModel] {
	variables := make([]cog.Builder[dashboard.VariableModel], 0, len(sources)+4)
	for _, source := range sources {
		variables = append(variables, source)
	}
	variables = append(variables,
		filterVariable(varHarness, labelHarness, "Harness"),
		filterVariable(varWorkID, labelWorkID, "Work item"))
	if q.human {
		variables = append(variables, filterVariable(varHuman, labelHuman, "Started by"))
	}
	if q.kind {
		variables = append(variables, filterVariable(varKind, labelKind, "Kind"))
	}
	return variables
}

func promSource() *dashboard.DatasourceVariableBuilder {
	return dataSourceVariable("ds_prom", "prometheus", "Prometheus")
}

func lokiSource() *dashboard.DatasourceVariableBuilder {
	return dataSourceVariable("ds_loki", "loki", "Loki")
}

func tempoSource() *dashboard.DatasourceVariableBuilder {
	return dataSourceVariable("ds_tempo", "tempo", "Tempo")
}
