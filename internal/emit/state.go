package emit

import (
	"fmt"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/tree"
)

type highWater struct {
	integer int64
	decimal float64
}
type MetricsState struct {
	high     map[string]highWater
	accepted map[string]highWater
	// since is when the first metrics were built. A run started before it, such as one backfilled at startup, counts
	// from its first accepted values, since a range query cannot tell its history from new work.
	since time.Time
	// runs holds the runs with accepted sums, and counted the sum series they sent, keyed without the attributes a run
	// can gain later (work item, workstream), so a series relabelled by them does not count its history again.
	runs    map[string]bool
	counted map[string]bool
}

// Metrics builds the forest's metrics like Metrics, adds the baseline points each run in baselines (keyed by
// tree.RootRunID) has not sent yet, and keeps every sum series from going below the highest value it built, or for
// a baseline point, the highest value the consumer accepted.
func (s *MetricsState) Metrics(forest *tree.Forest, config Config, now time.Time, baselines map[string]Baseline) pmetric.Metrics {
	out := metrics(forest, config, now, baselines)
	if s.high == nil {
		s.high = map[string]highWater{}
	}
	if s.since.IsZero() {
		s.since = now
	}
	for _, resource := range out.ResourceMetrics().All() {
		for _, scope := range resource.ScopeMetrics().All() {
			for _, metric := range scope.Metrics().All() {
				s.clampMetric(metric, timestamp(now))
				s.seedNew(metric, now)
			}
		}
	}
	return out
}

// seedNew puts a zero point just before each new sum series of a counting run, so a range query counts the series'
// first value, such as a tool's first failed call or a model's first tokens, instead of taking it as the starting
// point. A run counts once it has accepted sums, or from the start when it started after the first metrics were
// built. A series with a baseline point already has its zero.
func (s *MetricsState) seedNew(metric pmetric.Metric, now time.Time) {
	if metric.Type() != pmetric.MetricTypeSum {
		return
	}
	at, sent := timestamp(now.Add(-baselineOffset)), timestamp(now)
	seeded := map[string]bool{}
	for _, point := range metric.Sum().DataPoints().All() {
		if point.Timestamp() < sent {
			seeded[seriesKey(point.Attributes())] = true
		}
	}
	points := pmetric.NewNumberDataPointSlice()
	metric.Sum().DataPoints().MoveAndAppendTo(points)
	for _, point := range points.All() {
		counting := s.runs[runKey(point.Attributes())] || point.StartTimestamp() > timestamp(s.since)
		if point.Timestamp() == sent && counting && !seeded[seriesKey(point.Attributes())] &&
			!s.counted[stableKey(metric.Name(), point.Attributes())] {
			seed := metric.Sum().DataPoints().AppendEmpty()
			point.CopyTo(seed)
			seed.SetTimestamp(at)
			if point.ValueType() == pmetric.NumberDataPointValueTypeInt {
				seed.SetIntValue(0)
			} else {
				seed.SetDoubleValue(0)
			}
		}
		point.CopyTo(metric.Sum().DataPoints().AppendEmpty())
	}
}

// clampMetric raises each sum point stamped at now to the highest value its series was built with. A baseline
// point, stamped before now, holds the series' value before the run reopened; growth built after that but rejected
// must stay out of it, so it is raised only to the highest value the consumer accepted.
func (s *MetricsState) clampMetric(metric pmetric.Metric, now pcommon.Timestamp) {
	if metric.Type() != pmetric.MetricTypeSum {
		return
	}
	for _, point := range metric.Sum().DataPoints().All() {
		key := metric.Name() + seriesKey(point.Attributes())
		if point.Timestamp() < now {
			raise(point, s.accepted[key])
			continue
		}
		s.high[key] = raise(point, s.high[key])
	}
}

// Accept records the sum values of resource, which the consumer accepted.
func (s *MetricsState) Accept(resource pmetric.ResourceMetrics) {
	if s.accepted == nil {
		s.accepted, s.runs, s.counted = map[string]highWater{}, map[string]bool{}, map[string]bool{}
	}
	for _, scope := range resource.ScopeMetrics().All() {
		for _, metric := range scope.Metrics().All() {
			if metric.Type() != pmetric.MetricTypeSum {
				continue
			}
			for _, point := range metric.Sum().DataPoints().All() {
				key := metric.Name() + seriesKey(point.Attributes())
				high := s.accepted[key]
				high.integer, high.decimal = max(high.integer, point.IntValue()), max(high.decimal, point.DoubleValue())
				s.accepted[key] = high
				s.runs[runKey(point.Attributes())] = true
				s.counted[stableKey(metric.Name(), point.Attributes())] = true
			}
		}
	}
}

// raise sets point to at least high and returns the larger of the two.
func raise(point pmetric.NumberDataPoint, high highWater) highWater {
	if point.ValueType() == pmetric.NumberDataPointValueTypeInt {
		high.integer = max(high.integer, point.IntValue())
		point.SetIntValue(high.integer)
	} else {
		high.decimal = max(high.decimal, point.DoubleValue())
		point.SetDoubleValue(high.decimal)
	}
	return high
}
func seriesKey(attrs pcommon.Map) string { return fmt.Sprintf("%#v", attrs.AsRaw()) }

func runKey(attrs pcommon.Map) string {
	harnessName, _ := attrs.Get("ember.harness")
	session, _ := attrs.Get("session.id")
	return tree.RootRunID(harnessName.Str(), session.Str())
}

// stableKey identifies a run's sum series by the attributes that do not change over the run's life.
func stableKey(name string, attrs pcommon.Map) string {
	stable := pcommon.NewMap()
	attrs.CopyTo(stable)
	stable.RemoveIf(func(key string, _ pcommon.Value) bool {
		return key == "ember.work.id" || key == "ember.workstream.id"
	})
	return name + seriesKey(stable)
}
