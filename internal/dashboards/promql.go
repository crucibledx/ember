package dashboards

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

// Prometheus names of spec 0001 §7's metrics under the UnderscoreEscapingWithSuffixes translation.
const (
	lineageMetric   = "ember_lineage"
	tokensMetric    = "ember_usage_tokens_total"
	creditsMetric   = "ember_usage_credits_total"
	toolCallsMetric = "ember_tool_calls_total"
)

// Dashboard variables and the Prometheus labels they filter on. Harness and work id are on every §7 metric; the
// human and the kind are only on ember_lineage, so sums reach them through a join on session_id.
const (
	varHarness = "harness"
	varWorkID  = "work_id"
	varHuman   = "human"
	varKind    = "kind"

	labelHarness   = "ember_harness"
	labelWorkID    = "ember_work_id"
	labelHuman     = "ember_human_started_by"
	labelKind      = "ember_agent_kind"
	labelSession   = "session_id"
	labelParent    = "ember_parent_session_id"
	labelAgent     = "gen_ai_agent_name"
	labelStatus    = "ember_agent_status"
	labelWorkstr   = "ember_workstream_id"
	labelTool      = "gen_ai_tool_name"
	labelMCPServer = "ember_mcp_server"
	labelMCPTool   = "ember_mcp_tool"
	labelTokenType = "gen_ai_token_type"
	labelModel     = "gen_ai_request_model"
	labelErrorType = "error_type"
)

// Grafana's built-in windows: the whole time range for totals, one step for time series.
const (
	rangeWindow    = "$__range"
	intervalWindow = "$__interval"
)

// Matchers used by several panels.
var (
	failed      = labelErrorType + `!=""`
	viaMCP      = labelMCPServer + `!=""`
	inWorkItem  = labelWorkID + `!=""`
	inWorkstr   = labelWorkstr + `!=""`
	noWorkstr   = labelWorkstr + `=""`
	startedBy   = labelHuman + `!=""`
	failedState = labelStatus + `="` + string(harness.StatusFailed) + `"`
)

// promQL builds the queries of one dashboard. Every query honours every filter the dashboard offers.
type promQL struct {
	human, kind bool
}

func matcher(label, variable string) string {
	return fmt.Sprintf(`%s=~"$%s"`, label, variable)
}

// sel selects metric under the harness and work id filters, plus extra matchers.
func (q promQL) sel(metric string, extra ...string) string {
	matchers := append([]string{matcher(labelHarness, varHarness), matcher(labelWorkID, varWorkID)}, extra...)
	return metric + "{" + strings.Join(matchers, ",") + "}"
}

// lineageOnly are the matchers for the filters that only ember_lineage and enriched native metrics carry.
func (q promQL) lineageOnly() []string {
	var matchers []string
	if q.human {
		matchers = append(matchers, matcher(labelHuman, varHuman))
	}
	if q.kind {
		matchers = append(matchers, matcher(labelKind, varKind))
	}
	return matchers
}

// native selects an adapter's native metric, which Ember enriches with every filter label (spec 0001 §6.4).
func (q promQL) native(metric string) string {
	return q.sel(metric, q.lineageOnly()...)
}

// subqueryStep is the resolution at which a subquery finds a series' newest sample in a range. It is below
// Prometheus's five-minute lookback, so every sample is seen; samples in the last step before the range's end come
// from a selector at that end instead, which a subquery's steps, aligned to whole minutes, can miss.
const subqueryStep = "1m"

// runs is one series of value 1 per run seen in window, carrying the given labels of the run's newest lineage and
// kept only when that lineage matches the lineage matchers in where. A run's lineage changes labels over its life
// (status, children) while its value stays 1, so the newest label set is the one with the latest sample, and the
// matchers apply to it alone: a failed run that resumed and completed is no longer failed.
func (q promQL) runs(window string, where []string, labels ...string) string {
	matchers := append(q.lineageOnly(), where...)
	keep := append([]string{labelSession}, labels...)
	for _, m := range matchers {
		if name := m[:strings.IndexAny(m, "=!")]; !slices.Contains(keep, name) {
			keep = append(keep, name)
		}
	}
	by := strings.Join(keep, ", ")
	lineage := q.sel(lineageMetric)
	newest := fmt.Sprintf("topk by (%s) (1, max by (%s) (timestamp(%s) or max_over_time(timestamp(%s)[%s:%s])))",
		labelSession, by, lineage, lineage, window, subqueryStep)
	if len(matchers) > 0 {
		newest = fmt.Sprintf("(%s and on (%s) last_over_time(%s[%s]))", newest, by, q.sel(lineageMetric, matchers...), window)
	}
	return fmt.Sprintf("(%s * 0 + 1)", newest)
}

// joined restricts per-run series to the dashboard's filters and copies the labels in join from the run's lineage.
// Without lineage-only filters or labels the join is skipped.
func (q promQL) joined(expr, window string, join ...string) string {
	if !q.human && !q.kind && len(join) == 0 {
		return expr
	}
	return fmt.Sprintf("%s * on (%s) group_left (%s) %s",
		expr, labelSession, strings.Join(join, ", "), q.runs(window, nil, join...))
}

// before is how far back growth looks for a series' last point before a window: twice the longest poll the config
// accepts, so an open run's previous poll is always found, and so is a point from before a collection gap up to that
// long. A closed run that reopens gets a baseline point instead.
var before = fmt.Sprintf("%dm", int(2*config.MaxPoll/time.Minute))

// increase is how much metric grew inside window, per series: its last value in the window less its last value
// before the window, or less its first value in the window for a series that starts there. Unlike increase(),
// nothing is extrapolated to the window's edges, so a count stays whole and growth split into bars adds up to the
// whole range's. Ember sends a baseline point before a reopened run's grown sums, and a zero point before a new
// series of a run it is counting (a tool's first failed call, a model's first tokens), so only growth inside the
// window counts and a backfilled run's history, which arrives without one, does not.
func (q promQL) increase(metric, window string, extra ...string) string {
	s := q.sel(metric, extra...)
	return fmt.Sprintf("clamp_min(max_over_time(%[1]s[%[2]s]) - (%[3]s or min_over_time(%[1]s[%[2]s])), 0)", s, window, lastBefore(s, window))
}

// labelPart tells apart the terms nativeIncrease adds up.
const labelPart = "ember_growth_part"

// staleGap is how long a native sum can go without a point before the collector may restart it from zero.
var staleGap = fmt.Sprintf("%dm", int(config.NativeMaxStale/time.Minute))

// nativeIncrease is increase for an adapter's native sum, which the collector's deltatocumulative processor builds
// from the harness's deltas. The processor sends no zero point before a series' first value, and drops a series idle
// for config.NativeMaxStale, on a once-a-minute sweep, after which the same labels start again from zero. So growth
// is summed per subquery step, from the newest point in the step less the newest point at most staleGap before it:
// without that point the series is new or restarted and grew by its whole value, as it did when it dropped below it.
// Every read is bounded in time rather than through Prometheus's lookback, which outlasts the collector's sweep. The
// steps fall on whole minutes, so growth since the last one before the window's end is added and growth since the
// last one before its start is taken off. A step whose points drop, as when the collector restarts within a minute,
// grew from the previous point to the step's peak and then by its newest point; a drop within those partial minutes
// at the window's edges is only seen once it falls in a whole step.
func (q promQL) nativeIncrease(metric, window string) string {
	s := q.native(metric)
	newest := func(offset string) string { return fmt.Sprintf("last_over_time(%s[%s]%s)", s, subqueryStep, offset) }
	inStep := func(fn string) string { return fmt.Sprintf("%s(%s[%s])", fn, s, subqueryStep) }
	prev := fmt.Sprintf("last_over_time(%s[%s] offset %s)", s, staleGap, subqueryStep)
	dropped := fmt.Sprintf("(%s + %s and %s > 0)", grown(inStep("max_over_time"), prev), newest(""), inStep("resets"))
	steps := fmt.Sprintf("sum_over_time((%s or %s)[%s:%s])", dropped, grown(newest(""), prev), window, subqueryStep)
	sinceStep := func(offset string) string {
		atStep := fmt.Sprintf("last_over_time(last_over_time(%s[%s])[%s:%s]%s)", s, staleGap, subqueryStep, subqueryStep, offset)
		return grown(newest(offset), atStep)
	}
	terms := []string{
		constant(steps, labelPart, "steps"),
		constant(sinceStep(""), labelPart, "end"),
		constant("-"+sinceStep(" offset "+window), labelPart, "start"),
	}
	return fmt.Sprintf("clamp_min(sum without (%s) (%s), 0)", labelPart, strings.Join(terms, " or "))
}

// grown is how much a series grew from prev to now: all of now when it has no prev or dropped below it.
func grown(now, prev string) string {
	return fmt.Sprintf("((%[1]s - %[2]s) >= 0 or %[1]s * 1)", now, prev)
}

// lastBefore is the last value of each series of selector s before window, looking back as far as before.
func lastBefore(s, window string) string {
	return fmt.Sprintf("(last_over_time(%[1]s[%[3]s] offset %[2]s) or last_over_time(%[1]s[%[4]s:%[3]s] offset %[2]s))",
		s, window, subqueryStep, before)
}

// growth is how much metric grew inside window under the dashboard's filters, summed by the given labels.
func (q promQL) growth(metric, window string, by []string, extra ...string) string {
	return fmt.Sprintf("sum by (%s) (%s)", strings.Join(by, ", "), q.joined(q.increase(metric, window, extra...), window))
}

// total is growth summed over every series.
func (q promQL) total(metric, window string, extra ...string) string {
	return fmt.Sprintf("sum(%s)", q.joined(q.increase(metric, window, extra...), window))
}

// active is one series per run that used tokens or called a tool inside window, restricted by the lineage matchers
// in where and carrying the lineage labels in join. This is the one definition of a run being counted: activity in
// the range, not the presence of its lineage, which is also re-sent at startup and when a run closes.
func (q promQL) active(window string, where []string, join ...string) string {
	usage := fmt.Sprintf("sum by (%s) (%s) > 0", labelSession, q.increase(tokensMetric, window))
	calls := fmt.Sprintf("sum by (%s) (%s) > 0", labelSession, q.increase(toolCallsMetric, window))
	return fmt.Sprintf("(%s or %s) * on (%s) group_left (%s) %s",
		usage, calls, labelSession, strings.Join(join, ", "), q.runs(window, where, join...))
}

// countBy counts active runs in window by the given lineage labels.
func (q promQL) countBy(window string, where []string, by ...string) string {
	return fmt.Sprintf("count by (%s) (%s)", strings.Join(by, ", "), q.active(window, where, by...))
}

// relabel copies label src into dst.
func relabel(expr, dst, src string) string {
	return fmt.Sprintf(`label_replace(%s, "%s", "$1", "%s", "(.*)")`, expr, dst, src)
}

// prefixed sets dst to prefix followed by src.
func prefixed(expr, dst, prefix, src string) string {
	return fmt.Sprintf(`label_replace(%s, "%s", "%s$1", "%s", "(.+)")`, expr, dst, prefix, src)
}

// constant sets dst to value.
func constant(expr, dst, value string) string {
	return fmt.Sprintf(`label_replace(%s, "%s", "%s", "", "")`, expr, dst, value)
}

// ratio divides growth of the errors by growth of all calls. Calls without errors give 0; a range without calls has
// no value.
func ratio(errors, all string) string {
	return fmt.Sprintf("((%s) or (%s) * 0) / (%s)", errors, all, positive("("+all+")"))
}

// positive keeps the series of expr above zero, so a table or node graph gets no rows for runs or work items that did
// nothing in the window.
func positive(expr string) string {
	return expr + " > 0"
}

func topk(k int, expr string) string {
	return fmt.Sprintf("topk(%d, %s)", k, expr)
}
