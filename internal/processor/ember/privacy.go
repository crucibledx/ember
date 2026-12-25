package ember

import (
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/privacy"
	"github.com/crucibledx/ember/internal/problems"
)

func (p *emberProcessor) policy(adapter harness.Adapter, matched bool) (*privacy.Policy, error) {
	policyConfig := privacy.Config{Content: p.config.Privacy.Content, Allow: p.config.Privacy.Allow,
		Deny: p.config.Privacy.Deny, HumanIdentity: p.config.Privacy.HumanIdentity, HashKey: string(p.config.Privacy.HashKey)}
	if matched {
		mapping := adapter.Mapping()
		policyConfig.NativeAllow = mapping.NativeAllow
		policyConfig.ContentKeys = mapping.ContentKeys
		policyConfig.OwnerKeys = mapping.OwnerKeys
	}
	return privacy.New(policyConfig)
}

func (p *emberProcessor) filter(policy *privacy.Policy, attrs pcommon.Map) {
	for key, count := range policy.Filter(attrs) {
		for range count {
			p.registry.RecordDropped(key)
		}
	}
}

func (p *emberProcessor) privacyResource(resource pcommon.Resource, policy *privacy.Policy) {
	sent := stringValue(resource.Attributes(), "ember.hash_key.id") != ""
	// A gateway keeps the id an agent hashed with, so the backend shows which key made each id.
	if id := p.hashKeyID(); id != "" && (p.config.Mode != config.ModeGateway || !sent) {
		resource.Attributes().PutStr("ember.hash_key.id", id)
	}
	p.filter(policy, resource.Attributes())
}

func (p *emberProcessor) privacyTraces(resource ptrace.ResourceSpans, adapter harness.Adapter, matched bool) error {
	policy, err := p.policy(adapter, matched)
	if err != nil {
		return err
	}
	p.privacyResource(resource.Resource(), policy)
	for i := 0; i < resource.ScopeSpans().Len(); i++ {
		scope := resource.ScopeSpans().At(i)
		p.filter(policy, scope.Scope().Attributes())
		for j := 0; j < scope.Spans().Len(); j++ {
			span := scope.Spans().At(j)
			p.filter(policy, span.Attributes())
			for k := 0; k < span.Events().Len(); k++ {
				p.filter(policy, span.Events().At(k).Attributes())
			}
			for k := 0; k < span.Links().Len(); k++ {
				p.filter(policy, span.Links().At(k).Attributes())
			}
			span.Status().SetMessage(policy.FilterStatusMessage(span.Status().Message()))
		}
	}
	return nil
}

func (p *emberProcessor) privacyLogs(resource plog.ResourceLogs, adapter harness.Adapter, matched bool) error {
	policy, err := p.policy(adapter, matched)
	if err != nil {
		return err
	}
	p.privacyResource(resource.Resource(), policy)
	for i := 0; i < resource.ScopeLogs().Len(); i++ {
		scope := resource.ScopeLogs().At(i)
		p.filter(policy, scope.Scope().Attributes())
		for j := 0; j < scope.LogRecords().Len(); j++ {
			record := scope.LogRecords().At(j)
			p.filter(policy, record.Attributes())
			// A problem report's body is its summary, which the user opted in to send by configuring the reports
			// file; the reports carry no harness content. Admit checks and redacts it again, so a record that only
			// claims to be a report passes no more than the allowlisted ember.problem.fix already could.
			if !problems.Admit(resource.Resource(), record) {
				policy.FilterLogBody(record.Body(), record.Attributes())
			}
		}
	}
	return nil
}

func (p *emberProcessor) privacyMetrics(resource pmetric.ResourceMetrics, adapter harness.Adapter, matched bool) error {
	policy, err := p.policy(adapter, matched)
	if err != nil {
		return err
	}
	p.privacyResource(resource.Resource(), policy)
	for i := 0; i < resource.ScopeMetrics().Len(); i++ {
		scope := resource.ScopeMetrics().At(i)
		p.filter(policy, scope.Scope().Attributes())
		for j := 0; j < scope.Metrics().Len(); j++ {
			metric := scope.Metrics().At(j)
			visitPoints(metric, func(attrs pcommon.Map, _ time.Time) { p.filter(policy, attrs) })
			visitExemplars(metric, func(attrs pcommon.Map) { p.filter(policy, attrs) })
		}
	}
	return nil
}

func visitExemplars(metric pmetric.Metric, visit func(pcommon.Map)) {
	visitSlice := func(exemplars pmetric.ExemplarSlice) {
		for i := 0; i < exemplars.Len(); i++ {
			visit(exemplars.At(i).FilteredAttributes())
		}
	}
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		for i := 0; i < metric.Gauge().DataPoints().Len(); i++ {
			visitSlice(metric.Gauge().DataPoints().At(i).Exemplars())
		}
	case pmetric.MetricTypeSum:
		for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
			visitSlice(metric.Sum().DataPoints().At(i).Exemplars())
		}
	case pmetric.MetricTypeHistogram:
		for i := 0; i < metric.Histogram().DataPoints().Len(); i++ {
			visitSlice(metric.Histogram().DataPoints().At(i).Exemplars())
		}
	case pmetric.MetricTypeExponentialHistogram:
		for i := 0; i < metric.ExponentialHistogram().DataPoints().Len(); i++ {
			visitSlice(metric.ExponentialHistogram().DataPoints().At(i).Exemplars())
		}
	case pmetric.MetricTypeSummary, pmetric.MetricTypeEmpty:
	}
}
