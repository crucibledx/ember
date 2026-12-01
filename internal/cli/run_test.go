package cli

import (
	"reflect"
	"testing"

	"go.opentelemetry.io/collector/confmap"
)

func TestInternalMetricsOff(t *testing.T) {
	readers := []any{map[string]any{"pull": map[string]any{"exporter": map[string]any{"prometheus": map[string]any{"host": "127.0.0.1", "port": 18888}}}}}
	tests := []struct {
		name      string
		config    map[string]any
		wantLevel any
		keep      string
		keepValue any
	}{
		{
			name:      "no telemetry turns metrics off",
			config:    map[string]any{"service": map[string]any{"pipelines": map[string]any{}}},
			wantLevel: "none",
		},
		{
			name:      "logs only are kept and metrics turned off",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"logs": map[string]any{"level": "debug"}}}},
			wantLevel: "none",
			keep:      "service::telemetry::logs::level",
			keepValue: "debug",
		},
		{
			name:      "empty metrics section turns metrics off",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"metrics": nil}}},
			wantLevel: "none",
		},
		{
			name:      "empty metrics map turns metrics off",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"metrics": map[string]any{}}}},
			wantLevel: "none",
		},
		{
			name:      "telemetry that is not a section is left for validation",
			config:    map[string]any{"service": map[string]any{"telemetry": false}},
			wantLevel: nil,
			keep:      "service::telemetry",
			keepValue: false,
		},
		{
			name:      "service that is not a section is left for validation",
			config:    map[string]any{"service": "on"},
			wantLevel: nil,
			keep:      "service",
			keepValue: "on",
		},
		{
			name:      "metrics that are not a section are left for validation",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"metrics": "on"}}},
			wantLevel: nil,
			keep:      internalMetricsKey,
			keepValue: "on",
		},
		{
			name:      "explicit level only is kept, with upstream's default reader",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"metrics": map[string]any{"level": "detailed"}}}},
			wantLevel: "detailed",
		},
		{
			name:      "explicit readers only are kept, with upstream's default level",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"metrics": map[string]any{"readers": readers}}}},
			wantLevel: nil,
			keep:      "service::telemetry::metrics::readers",
			keepValue: readers,
		},
		{
			name:      "explicit metrics are kept",
			config:    map[string]any{"service": map[string]any{"telemetry": map[string]any{"metrics": map[string]any{"level": "basic", "readers": readers}}}},
			wantLevel: "basic",
			keep:      "service::telemetry::metrics::readers",
			keepValue: readers,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := confmap.NewFromStringMap(tt.config)
			if err := (internalMetricsOff{}).Convert(t.Context(), conf); err != nil {
				t.Fatal(err)
			}
			if got := conf.Get(internalMetricsKey + "::level"); got != tt.wantLevel {
				t.Errorf("metrics level = %v, want %v", got, tt.wantLevel)
			}
			if tt.keep != "" {
				if got := conf.Get(tt.keep); !reflect.DeepEqual(got, tt.keepValue) {
					t.Errorf("%s = %v, want %v", tt.keep, got, tt.keepValue)
				}
			}
		})
	}
}
