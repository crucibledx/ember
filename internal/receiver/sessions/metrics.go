package sessions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/tree"
)

func metricResourceKey(resource pmetric.ResourceMetrics) string {
	runID, _ := resource.Resource().Attributes().Get("service.instance.id")
	for _, scope := range resource.ScopeMetrics().All() {
		for _, metric := range scope.Metrics().All() {
			points := pmetric.NewNumberDataPointSlice()
			switch metric.Type() {
			case pmetric.MetricTypeGauge:
				points = metric.Gauge().DataPoints()
			case pmetric.MetricTypeSum:
				points = metric.Sum().DataPoints()
			}
			if points.Len() > 0 {
				harnessName, _ := points.At(0).Attributes().Get("ember.harness")
				return stateKey(harnessName.Str(), runID.Str())
			}
		}
	}
	return ""
}
func (c *core) emitMetrics(ctx context.Context, forest *tree.Forest, keys map[string]nodeKey, now time.Time) error {
	// A settled run that is not due would only have its unchanged signature compared, so it is not rebuilt.
	settled := func(id string) bool {
		state := c.state.Runs[id]
		return settledAt(c.runCache(id).metrics, keys[id]) &&
			!emit.MetricDue(state.Run, c.lastRecord(state.Run), now, c.config.Idle, c.lookback(), c.startup, state.FinalMetrics)
	}
	todo := pending(forest, settled)
	baselines := c.metricBaselines(todo)
	out := c.metricState.Metrics(todo, c.emitConfig(), now, baselines)
	signatures, err := c.checkFinalMetrics(ctx, out, now)
	if err != nil {
		return err
	}
	due := map[string]bool{}
	for _, node := range forest.Ordered() {
		if node.Held {
			continue
		}
		id := stateKey(node.Run.Harness, node.Run.SessionID)
		state := c.state.Runs[id]
		due[id] = emit.MetricDue(node.Run, c.lastRecord(node.Run), now, c.config.Idle, c.lookback(), c.startup, state.FinalMetrics)
		// A run that is not due sends nothing now; if it grows later, its baseline is taken again from that run.
		if !due[id] && state.MetricBaseline != nil {
			state.MetricBaseline = nil
			c.dirty = true
		}
	}
	for id := range signatures {
		if !due[id] {
			mark := keys[id]
			c.runCache(id).metrics = &mark
		}
	}
	out.ResourceMetrics().RemoveIf(func(r pmetric.ResourceMetrics) bool { return !due[metricResourceKey(r)] })
	if out.MetricCount() == 0 {
		return nil
	}
	checkpoint := pmetric.NewMetrics()
	out.CopyTo(checkpoint)
	err = c.metrics.ConsumeMetrics(ctx, out)
	failed := map[string]bool{}
	if err != nil {
		var partial consumererror.Metrics
		if errors.As(err, &partial) {
			for _, resource := range partial.Data().ResourceMetrics().All() {
				id := metricResourceKey(resource)
				if !due[id] {
					for dueID := range due {
						failed[dueID] = true
					}
					break
				}
				failed[id] = true
			}
		} else {
			for id := range due {
				failed[id] = true
			}
		}
	}
	c.checkpointMetrics(checkpoint, due, failed, signatures, baselines, now)
	c.startup = false
	return err
}

// metricBaselines returns the open baselines of the forest's runs, keyed like the state.
func (c *core) metricBaselines(forest *tree.Forest) map[string]emit.Baseline {
	baselines := map[string]emit.Baseline{}
	for _, node := range forest.Nodes {
		id := stateKey(node.Run.Harness, node.Run.SessionID)
		if state := c.state.Runs[id]; state != nil && state.MetricBaseline != nil {
			baselines[id] = *state.MetricBaseline
		}
	}
	return baselines
}

// checkpointMetrics records what the consumer accepted. A run's baseline points are sent once per series, and its
// baseline ends with its final metrics. Sending an open run's sums again changes none of this, so only a changed
// checkpoint marks the state dirty.
func (c *core) checkpointMetrics(sent pmetric.Metrics, due, failed map[string]bool, signatures map[string]string,
	baselines map[string]emit.Baseline, now time.Time,
) {
	for _, resource := range sent.ResourceMetrics().All() {
		id := metricResourceKey(resource)
		if !due[id] {
			continue
		}
		state := c.state.Runs[id]
		before := metricCheckpoint(state)
		if failed[id] {
			state.invalidateFinalMetrics()
		} else {
			c.metricState.Accept(resource)
			if _, ok := baselines[id]; ok && state.MetricBaseline != nil {
				state.MetricBaseline.Accept(resource)
			}
			if tree.RunClosedAt(state.Run, c.lastRecord(state.Run), now, c.config.Idle) {
				state.FinalMetrics = true
				state.FinalMetricSignature = signatures[id]
				state.MetricBaseline = nil
			}
		}
		c.dirty = c.dirty || !reflect.DeepEqual(before, metricCheckpoint(state))
	}
}

// metricCheckpoint is the part of a run's state that records which of its metrics the consumer accepted.
func metricCheckpoint(state *runState) []any {
	var baseline *emit.Baseline
	if state.MetricBaseline != nil {
		copied := *state.MetricBaseline
		copied.Sent, copied.Accepted = slices.Clone(copied.Sent), maps.Clone(copied.Accepted)
		baseline = &copied
	}
	return []any{state.FinalMetrics, state.FinalMetricSignature, baseline}
}

// checkFinalMetrics compares each closed run's metrics with the signature of the final metrics it already sent and
// invalidates them when they differ. It returns the signatures of the closed runs.
func (c *core) checkFinalMetrics(ctx context.Context, out pmetric.Metrics, now time.Time) (map[string]string, error) {
	signatures := map[string]string{}
	for _, resource := range out.ResourceMetrics().All() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := metricResourceKey(resource)
		state := c.state.Runs[id]
		if state == nil {
			continue
		}
		final, stored := state.FinalMetrics, state.FinalMetricSignature
		if !tree.RunClosedAt(state.Run, c.lastRecord(state.Run), now, c.config.Idle) {
			state.invalidateFinalMetrics()
		} else {
			signature, err := metricSignature(resource, now)
			if err != nil {
				return nil, fmt.Errorf("checkpoint metrics: %w", err)
			}
			signatures[id] = signature
			if state.FinalMetrics && state.FinalMetricSignature == "" {
				state.FinalMetricSignature = signature
			} else if state.FinalMetrics && state.FinalMetricSignature != signature {
				state.invalidateFinalMetrics()
			}
		}
		c.dirty = c.dirty || final != state.FinalMetrics || stored != state.FinalMetricSignature
	}
	return signatures, nil
}

// metricSignature identifies a resource's metrics apart from their timestamps. Baseline points, stamped before
// now, go out once per series and are left out.
func metricSignature(resource pmetric.ResourceMetrics, now time.Time) (string, error) {
	sent := pcommon.NewTimestampFromTime(now)
	out := pmetric.NewMetrics()
	resource.CopyTo(out.ResourceMetrics().AppendEmpty())
	for _, resource := range out.ResourceMetrics().All() {
		for _, scope := range resource.ScopeMetrics().All() {
			for _, metric := range scope.Metrics().All() {
				switch metric.Type() {
				case pmetric.MetricTypeGauge:
					zeroNumberTimestamps(metric.Gauge().DataPoints())
				case pmetric.MetricTypeSum:
					metric.Sum().DataPoints().RemoveIf(func(point pmetric.NumberDataPoint) bool { return point.Timestamp() < sent })
					zeroNumberTimestamps(metric.Sum().DataPoints())
				case pmetric.MetricTypeHistogram:
					for _, point := range metric.Histogram().DataPoints().All() {
						point.SetTimestamp(0)
					}
				case pmetric.MetricTypeExponentialHistogram:
					for _, point := range metric.ExponentialHistogram().DataPoints().All() {
						point.SetTimestamp(0)
					}
				case pmetric.MetricTypeSummary:
					for _, point := range metric.Summary().DataPoints().All() {
						point.SetTimestamp(0)
					}
				case pmetric.MetricTypeEmpty:
				}
			}
		}
	}
	body, err := new(pmetric.ProtoMarshaler).MarshalMetrics(out)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
func zeroNumberTimestamps(points pmetric.NumberDataPointSlice) {
	for _, point := range points.All() {
		point.SetTimestamp(0)
	}
}
func (s *runState) invalidateFinalMetrics() {
	s.FinalMetrics = false
	s.FinalMetricSignature = ""
}
