package cli

import (
	"context"
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/otelcol"
)

// internalMetricsKey is the collector's standard setting for its own metrics.
const internalMetricsKey = "service::telemetry::metrics"

// newRunCommand is the upstream collector command (`--config`, `validate`, `components`) under `ember run`.
func newRunCommand(collector otelcol.CollectorSettings) *cobra.Command {
	resolver := &collector.ConfigProviderSettings.ResolverSettings
	resolver.ConverterFactories = append(slices.Clone(resolver.ConverterFactories),
		confmap.NewConverterFactory(func(confmap.ConverterSettings) confmap.Converter { return internalMetricsOff{} }))
	cmd := otelcol.NewCommand(collector)
	cmd.Use = "run"
	cmd.Short = "Run the collector in the foreground"
	return cmd
}

// internalMetricsOff turns the collector's own metrics off when the config does not set service.telemetry.metrics
// (an empty section counts as not set). A service or telemetry value that is not a section is left for the
// collector to reject.
// Upstream they default to a Prometheus endpoint on localhost:8888, so a second collector on the machine, or
// anything else on that port, would stop Ember from starting.
type internalMetricsOff struct{}

func (internalMetricsOff) Convert(_ context.Context, conf *confmap.Conf) error {
	for _, parent := range []string{"service", "service::telemetry"} {
		if !sectionOrNil(conf.Get(parent)) {
			return nil
		}
	}
	if metrics := conf.Get(internalMetricsKey); metrics != nil {
		if section, ok := metrics.(map[string]any); !ok || len(section) > 0 {
			return nil
		}
	}
	err := conf.Merge(confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{"telemetry": map[string]any{"metrics": map[string]any{"level": "none"}}},
	}))
	if err != nil {
		return fmt.Errorf("turn internal metrics off: %w", err)
	}
	return nil
}

func sectionOrNil(value any) bool {
	_, ok := value.(map[string]any)
	return ok || value == nil
}
