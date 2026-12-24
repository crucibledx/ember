package dashboards_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/otlptranslator"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/dashboards"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/harness/harnesstest"
)

// The four dashboards of spec 0001 §13.
var wantFiles = []string{"ember-agent-tree.json", "ember-cost.json", "ember-overview.json", "ember-tools-mcp.json"}

func TestCommittedDashboardsMatchGenerator(t *testing.T) {
	files, err := dashboards.Generate(harness.Adapters())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("..", "..", "dashboards")
	committed, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, path := range committed {
		names = append(names, filepath.Base(path))
	}
	if !slices.Equal(names, wantFiles) {
		t.Errorf("dashboards/ holds %v, want %v", names, wantFiles)
	}
	for _, file := range files {
		got, err := os.ReadFile(filepath.Join(dir, file.Name))
		if err != nil {
			t.Errorf("read committed %s: %v", file.Name, err)
			continue
		}
		if !bytes.Equal(got, file.JSON) {
			t.Errorf("dashboards/%s differs from the generator output; run make dashboards", file.Name)
		}
	}
}

func TestQueriesUseOnlyEmberNames(t *testing.T) {
	adapters := append(harness.Adapters(), costly{Adapter: harnesstest.NewFake()})
	metrics, labels := allowedNames(t, adapters)
	for name, board := range generate(t, adapters) {
		for _, q := range board.queries() {
			switch q.source {
			case "prometheus":
				for _, metric := range metricSelector.FindAllStringSubmatch(q.expr, -1) {
					if !metrics[metric[1]] {
						t.Errorf("%s %q: metric %s is not in spec 0001 §7 or an adapter's Mapping.Metrics", name, q.panel, metric[1])
					}
				}
				for _, used := range promLabels(q.expr) {
					if !labels[used] {
						t.Errorf("%s %q: label %s is not in spec 0001 §7", name, q.panel, used)
					}
				}
			case "loki":
				streams := lokiStream.FindAllString(q.expr, -1)
				if len(streams) == 0 || slices.ContainsFunc(streams, func(s string) bool { return s != `{service_name="ember"}` }) {
					t.Errorf("%s %q: Loki query %q reads other streams than Ember's log records", name, q.panel, q.expr)
				}
				for _, event := range lokiEvent.FindAllStringSubmatch(q.expr, -1) {
					if !slices.Contains([]string{"ember.agent.started", "ember.llm.turn", "ember.tool.call", "ember.agent.ended"}, event[1]) {
						t.Errorf("%s %q: log event %s is not in spec 0001 §7", name, q.panel, event[1])
					}
				}
			default:
				t.Errorf("%s %q: query on unexpected data source %q", name, q.panel, q.source)
			}
		}
	}
}

func TestEveryQueryHonoursEveryFilter(t *testing.T) {
	adapters := append(harness.Adapters(), costly{Adapter: harnesstest.NewFake()})
	for name, board := range generate(t, adapters) {
		filters := board.filters()
		if !slices.Contains(filters, "harness") || !slices.Contains(filters, "work_id") {
			t.Errorf("%s offers %v, want at least harness and work_id", name, filters)
		}
		for _, q := range board.queries() {
			if q.variable {
				continue
			}
			for _, filter := range filters {
				if !strings.Contains(q.expr, "$"+filter) {
					t.Errorf("%s %q ignores filter %s: %s", name, q.panel, filter, q.expr)
				}
			}
			if q.source != "prometheus" {
				continue
			}
			for _, selector := range selectorBody.FindAllStringSubmatch(q.expr, -1) {
				if !strings.Contains(selector[1], `"$harness"`) || !strings.Contains(selector[1], `"$work_id"`) {
					t.Errorf("%s %q: selector {%s} ignores the harness or work item filter", name, q.panel, selector[1])
				}
			}
		}
	}
}

func TestDashboardsFollowAdapters(t *testing.T) {
	boards := generate(t, []harness.Adapter{costly{Adapter: harnesstest.NewFake()}})
	cost := boards["ember-cost.json"]
	var money []query
	for _, q := range cost.queries() {
		if strings.Contains(q.expr, "acme_cost_usage_USD_total") {
			money = append(money, q)
		}
	}
	if len(money) != 2 {
		t.Errorf("cost dashboard has %d queries of the adapter's money metric, want a total and a series", len(money))
	}
	if !strings.Contains(string(cost.raw), `"unit": "currencyUSD"`) {
		t.Error("cost dashboard does not show the money metric in USD")
	}
	durations := 0
	for _, q := range boards["ember-tools-mcp.json"].queries() {
		if strings.Contains(q.expr, "unwrap ember_tool_duration_ms") {
			durations++
			if !strings.Contains(q.expr, "gen_ai_tool_name!~`Wait\\.For\\.Me|Your\\.Answer`") {
				t.Errorf("%q does not leave out the adapter's wait tools: %s", q.panel, q.expr)
			}
		}
	}
	if durations == 0 {
		t.Error("tools dashboard has no duration queries")
	}

	plain := generate(t, nil)
	for _, q := range plain["ember-tools-mcp.json"].queries() {
		if strings.Contains(q.expr, "!~") {
			t.Errorf("%q leaves out tools although no adapter names a wait tool: %s", q.panel, q.expr)
		}
	}
	if strings.Contains(string(plain["ember-cost.json"].raw), "currency") {
		t.Error("cost dashboard shows a money metric although no adapter reports one")
	}
}

// Grafana drops the name of a lone bar unless the panel sets a display name, and its node graph finds its stats by
// field name, which organize's renaming does not change.
func TestPanelsGiveGrafanaWhatItShows(t *testing.T) {
	for name, board := range generate(t, harness.Adapters()) {
		var walk func([]panel)
		walk = func(panels []panel) {
			for _, p := range panels {
				switch p.Type {
				case "bargauge":
					if p.FieldConfig.Defaults.DisplayName == "" {
						t.Errorf("%s %q: a lone bar would show no name", name, p.Title)
					}
				case "nodeGraph":
					var stats []string
					for _, step := range p.Transformations {
						if step.ID == "calculateField" && step.Options["timeSeries"] == false {
							stats = append(stats, step.Options["alias"].(string))
						}
					}
					if !slices.Contains(stats, "mainstat") || !slices.Contains(stats, "secondarystat") {
						t.Errorf("%s %q: node stats come from fields %v, want mainstat and secondarystat", name, p.Title, stats)
					}
				}
				walk(p.Panels)
			}
		}
		walk(board.model.Panels)
	}
}

// A table of single tool calls built from a metric query grouped by a per-call label makes one series per call and
// stops at Loki's series limit; a log query of a bounded number of lines does not.
func TestLokiTablesAreBoundedLogQueries(t *testing.T) {
	tables := 0
	for name, board := range generate(t, harness.Adapters()) {
		var walk func([]panel)
		walk = func(panels []panel) {
			for _, p := range panels {
				if p.Type == "table" && p.Datasource.Type == "loki" {
					tables++
					for _, target := range p.Targets {
						if !strings.HasPrefix(target.Expr, "{") || target.QueryType != "range" || target.MaxLines <= 0 {
							t.Errorf("%s %q: %q (%s, %d lines) is not a log query of a bounded number of lines",
								name, p.Title, target.Expr, target.QueryType, target.MaxLines)
						}
						if strings.Contains(target.Expr, "gen_ai_tool_call_id") {
							t.Errorf("%s %q: %q names a per-call id", name, p.Title, target.Expr)
						}
					}
				}
				walk(p.Panels)
			}
		}
		walk(board.model.Panels)
	}
	if tables != 2 {
		t.Errorf("found %d Loki tables, want the failed and slow tool calls", tables)
	}
}

// ember_lineage is always 1, so a run's current labels are those of its newest sample, and lineage matchers such as a
// failed status must apply to that label set rather than select among the run's past ones.
func TestRunsUseNewestLineage(t *testing.T) {
	newest := regexp.MustCompile(`timestamp\(ember_lineage\{([^}]*)\}\) or max_over_time\(timestamp\(ember_lineage\{([^}]*)\}\)\[[^:\]]+:[^\]]+\]\)`)
	filter := regexp.MustCompile(`and on \([^)]*\) last_over_time\(ember_lineage\{`)
	for name, board := range generate(t, harness.Adapters()) {
		for _, q := range board.queries() {
			if q.variable || !strings.Contains(q.expr, "ember_lineage") {
				continue
			}
			reads := strings.Count(q.expr, "ember_lineage{")
			picks := newest.FindAllStringSubmatch(q.expr, -1)
			if len(picks) == 0 || reads != 2*len(picks)+len(filter.FindAllString(q.expr, -1)) {
				t.Errorf("%s %q reads lineage other than by its newest sample: %s", name, q.panel, q.expr)
			}
			for _, pick := range picks {
				if strings.Count(pick[1], "=") != 2 || pick[1] != pick[2] {
					t.Errorf("%s %q filters lineage before taking its newest sample: {%s}", name, q.panel, pick[1])
				}
			}
		}
	}
}

// increase() and rate() extrapolate to the window's edges, so a run's last poll or a zero point just before a new
// series' value would count up to half again; growth is measured between samples instead.
func TestGrowthIsNotExtrapolated(t *testing.T) {
	extrapolating := regexp.MustCompile(`\b(increase|rate|irate|delta)\(`)
	for name, board := range generate(t, harness.Adapters()) {
		for _, q := range board.queries() {
			if q.source == "prometheus" && extrapolating.MatchString(q.expr) {
				t.Errorf("%s %q extrapolates growth: %s", name, q.panel, q.expr)
			}
		}
	}
}

// A run's previous point can be a whole poll before a window starts, so growth looks for it further back than the
// longest poll the config accepts, or a slowly polled run's growth is undercounted.
func TestGrowthLooksBackPastTheLongestPoll(t *testing.T) {
	// Metric names follow Prometheus's grammar; a native one such as claude_code_cost_usage_USD_total has capitals.
	baseline := regexp.MustCompile(`last_over_time\([a-zA-Z_:][a-zA-Z0-9_:]*\{[^}]*\}\[(\d+m):1m\] offset `)
	for name, board := range generate(t, harness.Adapters()) {
		for _, q := range board.queries() {
			offsets := strings.Count(q.expr, " offset ")
			if q.source != "prometheus" || offsets == 0 || readsNative(q.expr) {
				continue
			}
			found := baseline.FindAllStringSubmatch(q.expr, -1)
			if 2*len(found) != offsets {
				t.Errorf("%s %q looks for a previous point only nearby: %s", name, q.panel, q.expr)
			}
			for _, m := range found {
				if d, err := time.ParseDuration(m[1]); err != nil || d <= config.MaxPoll {
					t.Errorf("%s %q looks back %s, not past the longest poll %v", name, q.panel, m[1], config.MaxPoll)
				}
			}
		}
	}
}

// readsNative reports whether expr selects a metric other than Ember's own.
func readsNative(expr string) bool {
	for _, m := range metricSelector.FindAllStringSubmatch(expr, -1) {
		if !strings.HasPrefix(m[1], "ember_") {
			return true
		}
	}
	return false
}

// Native growth takes a series with no point in the stale gap before a new one as restarted from zero. That holds
// when the gap is the collector's max_stale and the collector's once-a-minute sweep fits in one subquery step, and
// only while every read of a native sum is bounded in time: Prometheus's five-minute lookback outlasts the sweep.
func TestNativeGrowthReadsOnlyTheStaleGap(t *testing.T) {
	gap := fmt.Sprintf("%dm", int(config.NativeMaxStale/time.Minute))
	nativeRead := regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:]*)\{[^}]*\}(\[[^\]]*\])?`)
	for name, board := range generate(t, harness.Adapters()) {
		for _, q := range board.queries() {
			if q.source != "prometheus" || !readsNative(q.expr) {
				continue
			}
			if !strings.Contains(q.expr, "["+gap+"]") {
				t.Errorf("%s %q does not look for a previous point within max_stale %s: %s", name, q.panel, gap, q.expr)
			}
			for _, m := range nativeRead.FindAllStringSubmatch(q.expr, -1) {
				if !strings.HasPrefix(m[1], "ember_") && m[2] != "[1m]" && m[2] != "["+gap+"]" {
					t.Errorf("%s %q reads %s through %q, not a one-step or max_stale range: %s", name, q.panel, m[1], m[2], q.expr)
				}
			}
		}
	}
}

// costly is an adapter with a money metric and wait tools.
type costly struct{ harness.Adapter }

func (costly) Name() string { return "acme" }

func (costly) Mapping() harness.Mapping {
	return harness.Mapping{
		WaitTools: []string{"Your.Answer", "Wait.For.Me", "Your.Answer"},
		Metrics:   harness.NativeMetrics{Cost: "acme.cost.usage", CostUnit: "USD"},
	}
}

var (
	metricSelector = regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:]*)\{`)
	selectorBody   = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*\{([^}]*)\}`)
	matcherLabel   = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:=~|!~|!=|=)\s*"`)
	grouping       = regexp.MustCompile(`\b(?:by|on|group_left|group_right|ignoring|without)\s*\(([^)]*)\)`)
	lokiEvent      = regexp.MustCompile(`event_name="([^"]*)"`)
	lokiStream     = regexp.MustCompile(`\{[^}]*\}`)
)

// Labels a dashboard derives, for Grafana's node graph and to add up the terms of a native sum's growth; they never
// come from data.
var derivedLabels = []string{"id", "title", "subtitle", "detail__status", "source", "target", "ember_growth_part"}

// allowedNames returns spec 0001 §7's Prometheus metric and label names, translated from the OTel names in its table
// independently of the generator, plus each adapter's money metric.
func allowedNames(t *testing.T, adapters []harness.Adapter) (metrics, labels map[string]bool) {
	t.Helper()
	namer := otlptranslator.NewMetricNamer("", otlptranslator.UnderscoreEscapingWithSuffixes)
	metrics = map[string]bool{}
	add := func(metric otlptranslator.Metric) {
		name, err := namer.Build(metric)
		if err != nil {
			t.Fatal(err)
		}
		metrics[name] = true
	}
	add(otlptranslator.Metric{Name: "ember.lineage", Type: otlptranslator.MetricTypeGauge})
	add(otlptranslator.Metric{Name: "ember.usage.tokens", Unit: "{token}", Type: otlptranslator.MetricTypeMonotonicCounter})
	add(otlptranslator.Metric{Name: "ember.usage.credits", Unit: "{credit}", Type: otlptranslator.MetricTypeMonotonicCounter})
	add(otlptranslator.Metric{Name: "ember.tool.calls", Unit: "{call}", Type: otlptranslator.MetricTypeMonotonicCounter})
	for _, adapter := range adapters {
		if cost := adapter.Mapping().Metrics; cost.Cost != "" {
			add(otlptranslator.Metric{Name: cost.Cost, Unit: cost.CostUnit, Type: otlptranslator.MetricTypeMonotonicCounter})
		}
	}
	labelNamer := otlptranslator.LabelNamer{}
	labels = map[string]bool{}
	for _, attribute := range strings.Fields(`session.id ember.parent.session.id ember.root.session.id ember.agent.kind
		gen_ai.agent.name ember.harness ember.workstream.id ember.work.id ember.human.started_by ember.human.active
		ember.agent.status ember.agent.children gen_ai.request.model gen_ai.token.type gen_ai.tool.name ember.mcp.server
		ember.mcp.tool error.type`) {
		name, err := labelNamer.Build(attribute)
		if err != nil {
			t.Fatal(err)
		}
		labels[name] = true
	}
	for _, field := range derivedLabels {
		labels[field] = true
	}
	return metrics, labels
}

func promLabels(expr string) []string {
	var labels []string
	for _, selector := range selectorBody.FindAllStringSubmatch(expr, -1) {
		for _, m := range matcherLabel.FindAllStringSubmatch(selector[1], -1) {
			labels = append(labels, m[1])
		}
	}
	for _, group := range grouping.FindAllStringSubmatch(expr, -1) {
		for _, name := range strings.Split(group[1], ",") {
			if name = strings.TrimSpace(name); name != "" {
				labels = append(labels, name)
			}
		}
	}
	return labels
}

type board struct {
	raw   []byte
	model struct {
		Panels    []panel `json:"panels"`
		Templates struct {
			List []struct {
				Name  string `json:"name"`
				Type  string `json:"type"`
				Query any    `json:"query"`
			} `json:"list"`
		} `json:"templating"`
	}
}

type panel struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	FieldConfig struct {
		Defaults struct {
			DisplayName string `json:"displayName"`
		} `json:"defaults"`
	} `json:"fieldConfig"`
	Transformations []struct {
		ID      string         `json:"id"`
		Options map[string]any `json:"options"`
	} `json:"transformations"`
	Datasource dataSource `json:"datasource"`
	Targets    []struct {
		Expr       string      `json:"expr"`
		QueryType  string      `json:"queryType"`
		MaxLines   int         `json:"maxLines"`
		Datasource *dataSource `json:"datasource"`
	} `json:"targets"`
	Panels []panel `json:"panels"`
}

type dataSource struct {
	Type string `json:"type"`
}

type query struct {
	panel, source, expr string
	variable            bool
}

func generate(t *testing.T, adapters []harness.Adapter) map[string]*board {
	t.Helper()
	files, err := dashboards.Generate(adapters)
	if err != nil {
		t.Fatal(err)
	}
	boards := map[string]*board{}
	var names []string
	for _, file := range files {
		b := &board{raw: file.JSON}
		if err := json.Unmarshal(file.JSON, &b.model); err != nil {
			t.Fatalf("%s: %v", file.Name, err)
		}
		boards[file.Name] = b
		names = append(names, file.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, wantFiles) {
		t.Fatalf("generated %v, want %v", names, wantFiles)
	}
	return boards
}

func (b *board) queries() []query {
	var queries []query
	var walk func([]panel)
	walk = func(panels []panel) {
		for _, p := range panels {
			for _, target := range p.Targets {
				source := p.Datasource.Type
				if target.Datasource != nil && target.Datasource.Type != "" {
					source = target.Datasource.Type
				}
				queries = append(queries, query{panel: p.Title, source: source, expr: target.Expr})
			}
			walk(p.Panels)
		}
	}
	walk(b.model.Panels)
	for _, variable := range b.model.Templates.List {
		if variable.Type == "query" {
			expr, _ := variable.Query.(string)
			queries = append(queries, query{panel: variable.Name, source: "prometheus", expr: expr, variable: true})
		}
	}
	return queries
}

// filters are the query variables a dashboard offers.
func (b *board) filters() []string {
	var names []string
	for _, variable := range b.model.Templates.List {
		if variable.Type == "query" {
			names = append(names, variable.Name)
		}
	}
	return names
}
