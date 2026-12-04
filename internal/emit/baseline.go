package emit

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

// Baseline is where a run's sums stood when it reopened: its usage then, and the tool calls it had started by
// Before. A range query measures a sum's growth from an earlier sample of the same series, but a closed run's last
// point can be days old, or missing when the run left sessions.lookback before Ember first saw it. While a run has
// a baseline, each of its sum series goes out once with a baseline point just before its value, in the same batch;
// Sent holds the series that did, and Accepted the highest value the consumer accepted for each of them.
type Baseline struct {
	Usage    map[string]harness.Usage `json:"usage,omitempty"`
	Before   time.Time                `json:"before"`
	Sent     []string                 `json:"sent,omitempty"`
	Accepted map[string]float64       `json:"accepted,omitempty"`
}

// baselineOffset is how far before its series' value a baseline point is stamped. Any earlier point of the series
// went out at an earlier poll, so the baseline point stays between the two.
const baselineOffset = time.Millisecond

// NewBaseline returns the baseline for next when previous, the run as Ember last parsed it, was closed at now, so
// its points had stopped, and next has new records or more usage or tool calls. An open run needs none: the last
// poll already sent its sums.
func NewBaseline(previous, next harness.Run, now time.Time, idle time.Duration) (Baseline, bool) {
	last := tree.LastRecord(previous)
	if !tree.RunClosedAt(previous, last, now, idle) {
		return Baseline{}, false
	}
	grew := !maps.Equal(previous.Usage, next.Usage) || len(next.ToolCalls) > len(previous.ToolCalls)
	if !grew && !tree.LastRecord(next).After(last) {
		return Baseline{}, false
	}
	return Baseline{Usage: maps.Clone(previous.Usage), Before: last}, true
}

// Reopened returns the baseline for a run that closed again before its final metrics went out and has reopened.
// Every series goes out again with a baseline point: one the consumer accepted since b opened starts from its
// accepted value, and any other from b's values, since none of its growth since then reached the consumer.
func (b Baseline) Reopened() Baseline {
	return Baseline{Usage: b.Usage, Before: b.Before, Accepted: b.Accepted}
}

// Accept records the sum series of resource, a batch the consumer accepted, as sent with their baseline points.
func (b *Baseline) Accept(resource pmetric.ResourceMetrics) {
	if b.Accepted == nil {
		b.Accepted = map[string]float64{}
	}
	for _, scope := range resource.ScopeMetrics().All() {
		for _, metric := range scope.Metrics().All() {
			if metric.Type() != pmetric.MetricTypeSum {
				continue
			}
			for _, point := range metric.Sum().DataPoints().All() {
				key := sentKey(metric.Name(), point.Attributes())
				if !slices.Contains(b.Sent, key) {
					b.Sent = append(b.Sent, key)
				}
				b.Accepted[key] = max(b.Accepted[key], point.DoubleValue()+float64(point.IntValue()))
			}
		}
	}
	slices.Sort(b.Sent)
}

// seedBaseline puts a baseline point before each sum point of the node whose series is not in baseline.Sent. Its
// value is the series' accepted value if it has one, else its value in the baseline, zero for a model, tool or
// outcome the baseline lacks; tool calls count when started by baseline.Before, as the closed run counted all of
// them. Every sum point of the node is raised to that value too.
func seedBaseline(metrics pmetric.MetricSlice, node *tree.Node, baseline Baseline, config Config, now time.Time) {
	before := pmetric.NewMetricSlice()
	appendUsage(before, node, baseline.Usage, now)
	appendToolCalls(before.AppendEmpty(), node, config, now, func(call harness.ToolCall) bool {
		return !call.StartedAt.After(baseline.Before)
	})
	values := map[string]pmetric.NumberDataPoint{}
	for _, metric := range before.All() {
		for _, point := range metric.Sum().DataPoints().All() {
			values[sentKey(metric.Name(), point.Attributes())] = point
		}
	}
	at := timestamp(now.Add(-baselineOffset))
	for _, metric := range metrics.All() {
		if metric.Type() != pmetric.MetricTypeSum {
			continue
		}
		points := pmetric.NewNumberDataPointSlice()
		metric.Sum().DataPoints().MoveAndAppendTo(points)
		for _, point := range points.All() {
			key := sentKey(metric.Name(), point.Attributes())
			var floor highWater
			if value, ok := baseline.Accepted[key]; ok {
				floor = highWater{integer: int64(value), decimal: value}
			} else if value, ok := values[key]; ok {
				floor = highWater{integer: value.IntValue(), decimal: value.DoubleValue()}
			}
			if !slices.Contains(baseline.Sent, key) {
				seed := metric.Sum().DataPoints().AppendEmpty()
				point.CopyTo(seed)
				seed.SetTimestamp(at)
				if point.ValueType() == pmetric.NumberDataPointValueTypeInt {
					seed.SetIntValue(0)
				} else {
					seed.SetDoubleValue(0)
				}
				raise(seed, floor)
			}
			// The value never goes below its baseline point or a value the consumer accepted, as after usage was
			// corrected down; the high-water mark does not hold accepted values across a restart.
			raise(point, floor)
			point.CopyTo(metric.Sum().DataPoints().AppendEmpty())
		}
	}
}

func sentKey(name string, attrs pcommon.Map) string {
	sum := sha256.Sum256([]byte(name + seriesKey(attrs)))
	return hex.EncodeToString(sum[:8])
}
