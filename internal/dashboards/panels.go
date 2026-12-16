package dashboards

import (
	"github.com/grafana/grafana-foundation-sdk/go/bargauge"
	"github.com/grafana/grafana-foundation-sdk/go/cog"
	"github.com/grafana/grafana-foundation-sdk/go/cog/variants"
	"github.com/grafana/grafana-foundation-sdk/go/common"
	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
	"github.com/grafana/grafana-foundation-sdk/go/loki"
	"github.com/grafana/grafana-foundation-sdk/go/prometheus"
	"github.com/grafana/grafana-foundation-sdk/go/stat"
	"github.com/grafana/grafana-foundation-sdk/go/table"
	"github.com/grafana/grafana-foundation-sdk/go/text"
	"github.com/grafana/grafana-foundation-sdk/go/timeseries"
)

// Data sources are dashboard variables, so the files work on any Grafana with these data source types.
var (
	promDS  = dataSource("prometheus", "ds_prom")
	lokiDS  = dataSource("loki", "ds_loki")
	tempoDS = dataSource("tempo", "ds_tempo")
)

func dataSource(kind, variable string) dashboard.DataSourceRef {
	uid := "${" + variable + "}"
	return dashboard.DataSourceRef{Type: &kind, Uid: &uid}
}

type query = cog.Builder[variants.Dataquery]

// countUnit shows counts in full with thousands separators. increase() extrapolates to the window's edges, so counts
// come back with fractions that would read as partial runs or calls; count panels round them.
const countUnit = "locale"

func decimals(unit string) float64 {
	if unit == countUnit {
		return 0
	}
	return 2
}

// instant is a Prometheus query evaluated once at the end of the time range.
func instant(expr, legend string) *prometheus.DataqueryBuilder {
	return prometheus.NewDataqueryBuilder().Expr(expr).LegendFormat(legend).Instant()
}

// tabular is an instant query whose labels become table columns, merged with the panel's other queries by refID.
func tabular(refID, expr string) *prometheus.DataqueryBuilder {
	return prometheus.NewDataqueryBuilder().RefId(refID).Expr(expr).Instant().Format(prometheus.PromQueryFormatTable)
}

// series is a Prometheus range query.
func series(expr, legend string) *prometheus.DataqueryBuilder {
	return prometheus.NewDataqueryBuilder().Expr(expr).LegendFormat(legend).Range()
}

func lokiInstant(refID, expr, legend string) *loki.DataqueryBuilder {
	return loki.NewDataqueryBuilder().RefId(refID).Expr(expr).LegendFormat(legend).QueryType("instant").Instant(true)
}

func row(title string) *dashboard.RowBuilder {
	return dashboard.NewRowBuilder(title)
}

func statPanel(title, description, unit string, target query) *stat.PanelBuilder {
	return stat.NewPanelBuilder().Title(title).Description(description).Datasource(promDS).Unit(unit).
		Decimals(decimals(unit)).
		Height(4).Span(4).GraphMode(common.BigValueGraphModeNone).ColorMode(common.BigValueColorModeNone).
		WithTarget(target).
		ReduceOptions(common.NewReduceDataOptionsBuilder().Calcs([]string{"lastNotNull"}))
}

// seriesStep is the shortest bar of a time series. Ember sends a run's points once per poll, so increase() over a
// shorter window would often see a single point and return nothing.
const seriesStep = "5m"

func seriesPanel(title, description, unit string, targets ...query) *timeseries.PanelBuilder {
	return timeseries.NewPanelBuilder().Title(title).Description(description).Datasource(promDS).Unit(unit).
		Decimals(decimals(unit)).
		Height(8).Span(12).Targets(targets).Interval(seriesStep).DrawStyle(common.GraphDrawStyleBars).FillOpacity(80).
		Stacking(common.NewStackingConfigBuilder().Mode(common.StackingModeNormal)).
		Legend(common.NewVizLegendOptionsBuilder().ShowLegend(true).DisplayMode(common.LegendDisplayModeList).
			Placement(common.LegendPlacementBottom)).
		Tooltip(common.NewVizTooltipOptionsBuilder().Mode(common.TooltipDisplayModeMulti).Sort(common.SortOrderDescending))
}

// barsPanel shows one bar per series, named by the query's legend. Grafana drops the name of a lone bar unless the
// panel sets a display name, so a range with a single harness or person would show a bar without saying whose.
func barsPanel(title, description, unit string, target query) *bargauge.PanelBuilder {
	return bargauge.NewPanelBuilder().Title(title).Description(description).Datasource(promDS).Unit(unit).
		Decimals(decimals(unit)).DisplayName("${__series.name}").
		Height(9).Span(8).WithTarget(target).Orientation(common.VizOrientationHorizontal).
		DisplayMode(common.BarGaugeDisplayModeBasic).ValueMode(common.BarGaugeValueModeText).
		NamePlacement(common.BarGaugeNamePlacementLeft).Sizing(common.BarGaugeSizingManual).
		MinVizHeight(16).MaxVizHeight(24).
		ColorScheme(dashboard.NewFieldColorBuilder().Mode(dashboard.FieldColorModeIdFixed).FixedColor("blue")).
		ReduceOptions(common.NewReduceDataOptionsBuilder().Calcs([]string{"lastNotNull"}).Values(false))
}

// lokiBarsPanel is barsPanel for an instant Loki query: its series become rows, one bar each in the query's order,
// named by nameLabel. Grafana matches field patterns and sort fields by display name, which the bar names replace,
// so the query sorts its own result.
func lokiBarsPanel(title, description, unit, nameLabel string, target query) *bargauge.PanelBuilder {
	return barsPanel(title, description, unit, target).Datasource(lokiDS).
		DisplayName("${__data.fields." + nameLabel + "}").
		WithTransformation(dashboard.DataTransformerConfig{Id: "labelsToFields", Options: map[string]any{"mode": "columns"}}).
		WithTransformation(dashboard.DataTransformerConfig{Id: "merge", Options: map[string]any{}}).
		ReduceOptions(common.NewReduceDataOptionsBuilder().Calcs([]string{"lastNotNull"}).Values(true))
}

func textPanel(title, content string) *text.PanelBuilder {
	return text.NewPanelBuilder().Title(title).Mode(text.TextModeMarkdown).Content(content).Height(5).Span(24)
}

// tablePanel shows instant table queries side by side, one row per shared label set. columns renames the value of
// each query (by refID) and the labels to keep, in order; every other column is hidden. Rows sort by the column
// titled sortBy, largest first.
func tablePanel(title, description, sortBy string, columns []column, targets ...query) *table.PanelBuilder {
	return tableOf(table.NewPanelBuilder(), columns).Title(title).Description(description).Datasource(promDS).
		Height(10).Span(24).Targets(targets).
		SortBy([]cog.Builder[common.TableSortByFieldState]{
			common.NewTableSortByFieldStateBuilder().DisplayName(sortBy).Desc(true),
		})
}

// logLines is a Loki log query for the newest limit records of the range.
func logLines(refID, expr string, limit int64) *loki.DataqueryBuilder {
	return loki.NewDataqueryBuilder().RefId(refID).Expr(expr).QueryType("range").MaxLines(limit).
		Direction(loki.LokiQueryDirectionBackward)
}

// logTablePanel lists log records one per row, their labels and structured metadata as columns, sorted by the column
// titled sortBy, largest first. Unlike a metric query grouped by a per-call label, a log query has no series limit
// to run into. The fields in numeric arrive as text and are turned into numbers, so they sort as numbers.
func logTablePanel(title, description, sortBy string, columns []column, numeric []string, target query) *table.PanelBuilder {
	conversions := make([]map[string]string, 0, len(numeric))
	for _, field := range numeric {
		conversions = append(conversions, map[string]string{"targetField": field, "destinationType": "number"})
	}
	panel := table.NewPanelBuilder().
		WithTransformation(dashboard.DataTransformerConfig{Id: "extractFields", Options: map[string]any{
			"source": "labels", "format": "auto", "replace": false, "keepTime": false,
		}}).
		WithTransformation(dashboard.DataTransformerConfig{Id: "convertFieldType", Options: map[string]any{
			"conversions": conversions,
		}})
	return tableOf(panel, columns).Title(title).Description(description).Datasource(lokiDS).Height(10).Span(12).
		WithTarget(target).
		SortBy([]cog.Builder[common.TableSortByFieldState]{
			common.NewTableSortByFieldStateBuilder().DisplayName(sortBy).Desc(true),
		})
}

func tableOf(panel *table.PanelBuilder, columns []column) *table.PanelBuilder {
	rename := map[string]string{}
	index := map[string]int{}
	for i, c := range columns {
		rename[c.field] = c.title
		index[c.field] = i
	}
	panel = panel.Unit(countUnit).Decimals(0).
		WithTransformation(dashboard.DataTransformerConfig{Id: "merge", Options: map[string]any{}}).
		WithTransformation(dashboard.DataTransformerConfig{Id: "organize", Options: map[string]any{
			"renameByName": rename, "indexByName": index,
		}}).
		WithTransformation(dashboard.DataTransformerConfig{Id: "filterFieldsByName", Options: map[string]any{
			"include": map[string]any{"names": titles(columns)},
		}})
	for _, c := range columns {
		if len(c.links) > 0 {
			panel = panel.OverrideByName(c.title, []dashboard.DynamicConfigValue{{Id: "links", Value: c.links}})
		}
	}
	return panel
}

// column is a table column: a label, or "Value #<refID>" for a query's value, with optional data links.
type column struct {
	field, title string
	links        []link
}

func label(name, title string, links ...link) column {
	return column{field: name, title: title, links: links}
}

func value(refID, title string) column { return column{field: "Value #" + refID, title: title} }

func titles(columns []column) []string {
	names := make([]string, 0, len(columns))
	for _, c := range columns {
		names = append(names, c.title)
	}
	return names
}
