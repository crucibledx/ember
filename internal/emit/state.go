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
}

// Metrics builds the forest's metrics like Metrics, adds the baseline points each run in baselines (keyed by
// tree.RootRunID) has not sent yet, and keeps every sum series from going below the highest value it built, or for
// a baseline point, the highest value the consumer accepted.
func (s *MetricsState) Metrics(forest *tree.Forest, config Config, now time.Time, baselines map[string]Baseline) pmetric.Metrics {
	out := metrics(forest, config, now, baselines)
	if s.high == nil {
		s.high = map[string]highWater{}
	}
	for _, resource := range out.ResourceMetrics().All() {
		for _, scope := range resource.ScopeMetrics().All() {
			for _, metric := range scope.Metrics().All() {
				s.clampMetric(metric, timestamp(now))
			}
		}
	}
	return out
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
		s.accepted = map[string]highWater{}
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
