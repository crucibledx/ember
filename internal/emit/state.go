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
	high map[string]highWater
}

// Metrics builds the forest's metrics like Metrics, with the sums of each run in baselines (keyed by
// tree.RootRunID) set to its baseline, and keeps every sum series from going below the highest value it sent.
func (s *MetricsState) Metrics(forest *tree.Forest, config Config, now time.Time, baselines map[string]Baseline) pmetric.Metrics {
	out := metrics(forest, config, now, baselines)
	if s.high == nil {
		s.high = map[string]highWater{}
	}
	for _, resource := range out.ResourceMetrics().All() {
		for _, scope := range resource.ScopeMetrics().All() {
			for _, metric := range scope.Metrics().All() {
				s.clampMetric(metric)
			}
		}
	}
	return out
}
func (s *MetricsState) clampMetric(metric pmetric.Metric) {
	if metric.Type() != pmetric.MetricTypeSum {
		return
	}
	points := metric.Sum().DataPoints()
	for i := 0; i < points.Len(); i++ {
		point := points.At(i)
		key := metric.Name() + seriesKey(point.Attributes())
		high := s.high[key]
		if point.ValueType() == pmetric.NumberDataPointValueTypeInt {
			high.integer = max(high.integer, point.IntValue())
			point.SetIntValue(high.integer)
		} else {
			high.decimal = max(high.decimal, point.DoubleValue())
			point.SetDoubleValue(high.decimal)
		}
		s.high[key] = high
	}
}
func seriesKey(attrs pcommon.Map) string { return fmt.Sprintf("%#v", attrs.AsRaw()) }
