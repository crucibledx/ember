package ember

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/privacy"
)

const (
	remapEntries = 100000
	remapTTL     = time.Hour
)

type emberProcessor struct {
	config    *Config
	settings  processor.Settings
	adapters  []harness.Adapter
	registry  *registry.Registry
	cache     *spanCache[remap]
	inbound   *spanCache[[]registry.Key]
	spawns    *spanCache[pcommon.SpanID]
	adopting  sync.Mutex
	hashID    string
	hashOnce  sync.Once
	resolveFn func(context.Context, registry.Key, time.Time) (registry.Snapshot, error)

	nextTraces  consumer.Traces
	nextMetrics consumer.Metrics
	nextLogs    consumer.Logs
	startOnce   sync.Once
	startErr    error
}

func (p *emberProcessor) Start(_ context.Context, host component.Host) error {
	p.startOnce.Do(func() {
		if p.registry == nil {
			p.registry, p.startErr = registry.FromHost(host, p.config.Registry)
		}
	})
	return p.startErr
}
func (p *emberProcessor) Shutdown(context.Context) error { return nil }
func (p *emberProcessor) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: true}
}

func (p *emberProcessor) ConsumeTraces(ctx context.Context, traces ptrace.Traces) error {
	var err error
	if p.config.Mode == config.ModeGateway {
		err = p.gatewayTraces(traces)
	} else {
		err = p.processTraces(ctx, traces)
	}
	if err != nil {
		return err
	}
	return p.nextTraces.ConsumeTraces(ctx, traces)
}
func (p *emberProcessor) ConsumeMetrics(ctx context.Context, metrics pmetric.Metrics) error {
	var err error
	if p.config.Mode == config.ModeGateway {
		err = p.gatewayMetrics(metrics)
	} else {
		err = p.processMetrics(ctx, metrics)
	}
	if err != nil {
		return err
	}
	return p.nextMetrics.ConsumeMetrics(ctx, metrics)
}
func (p *emberProcessor) ConsumeLogs(ctx context.Context, logs plog.Logs) error {
	var err error
	if p.config.Mode == config.ModeGateway {
		err = p.gatewayLogs(logs)
	} else {
		err = p.processLogs(ctx, logs)
	}
	if err != nil {
		return err
	}
	return p.nextLogs.ConsumeLogs(ctx, logs)
}

func (p *emberProcessor) hashKeyID() string {
	if p.config.Privacy.HashKeyID != "" {
		return p.config.Privacy.HashKeyID
	}
	p.hashOnce.Do(func() {
		if p.config.Privacy.HashKey != "" {
			p.hashID = privacy.KeyID(string(p.config.Privacy.HashKey))
		}
	})
	return p.hashID
}
