// Package config is Ember's configuration (EMBER_HOME/config.yaml): typed structs, defaults, decoding and encoding.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"

	"go.opentelemetry.io/collector/confmap"
	yaml "go.yaml.in/yaml/v3"
)

// Protocols Ember exports with.
const (
	ProtocolHTTP = "http/protobuf"
	ProtocolGRPC = "grpc"
)

// Config is the whole Ember configuration. Every key of spec 0001 §3 has a field here.
type Config struct {
	Mode        string      `mapstructure:"mode" yaml:"mode"`
	Listen      Listen      `mapstructure:"listen" yaml:"listen"`
	Export      Export      `mapstructure:"export" yaml:"export"`
	Stack       bool        `mapstructure:"stack" yaml:"stack"`
	Sessions    Sessions    `mapstructure:"sessions" yaml:"sessions"`
	WorkID      WorkID      `mapstructure:"work_id" yaml:"work_id"`
	Privacy     Privacy     `mapstructure:"privacy" yaml:"privacy"`
	Attribution Attribution `mapstructure:"attribution" yaml:"attribution"`
	Gateway     Gateway     `mapstructure:"gateway" yaml:"gateway"`
	Problems    Problems    `mapstructure:"problems" yaml:"problems"`
}

// Listen holds the local addresses Ember serves on.
type Listen struct {
	GRPC   string `mapstructure:"grpc" yaml:"grpc"`
	HTTP   string `mapstructure:"http" yaml:"http"`
	Status string `mapstructure:"status" yaml:"status"`
}

// Export is where Ember sends everything, with optional per-signal overrides.
type Export struct {
	Endpoint    string            `mapstructure:"endpoint" yaml:"endpoint"`
	Protocol    string            `mapstructure:"protocol" yaml:"protocol"`
	Headers     map[string]string `mapstructure:"headers" yaml:"headers"`
	TLS         TLS               `mapstructure:"tls" yaml:"tls"`
	Compression string            `mapstructure:"compression" yaml:"compression"`
	Traces      Signal            `mapstructure:"traces" yaml:"traces"`
	Metrics     Signal            `mapstructure:"metrics" yaml:"metrics"`
	Logs        Signal            `mapstructure:"logs" yaml:"logs"`
}

// Signal overrides the shared export settings for one signal. Headers is nil when the key is absent, which inherits
// the shared headers; a present map, even an empty one, replaces them.
type Signal struct {
	Endpoint string             `mapstructure:"endpoint" yaml:"endpoint"`
	Protocol string             `mapstructure:"protocol" yaml:"protocol"`
	Headers  *map[string]string `mapstructure:"headers" yaml:"headers,omitempty"`
}

// TLS configures the export connection.
type TLS struct {
	Insecure bool   `mapstructure:"insecure" yaml:"insecure"`
	CAFile   string `mapstructure:"ca_file" yaml:"ca_file"`
}

// MaxPoll is the longest session poll interval. The dashboards look back twice as far for a run's previous point, so
// a longer poll would undercount its growth.
const MaxPoll = 30 * time.Minute

// NativeMaxStale is how long the collector keeps a delta metric's running sum after its last point; stale sums are
// dropped once a minute. The dashboards look this far back for a native series' previous point, and take a series
// without one as restarted from zero.
const NativeMaxStale = 3 * time.Minute

// Sessions tunes the session file receiver.
type Sessions struct {
	Poll        time.Duration `mapstructure:"poll" yaml:"poll"`
	Lookback    time.Duration `mapstructure:"lookback" yaml:"lookback"`
	Idle        time.Duration `mapstructure:"idle" yaml:"idle"`
	NativeGrace time.Duration `mapstructure:"native_grace" yaml:"native_grace"`
}

// WorkID lists the branch patterns that name a piece of work.
type WorkID struct {
	BranchPatterns []BranchPattern `mapstructure:"branch_patterns" yaml:"branch_patterns"`
}

// BranchPattern maps a branch name match to a work id.
type BranchPattern struct {
	Match string `mapstructure:"match" yaml:"match"`
	ID    string `mapstructure:"id" yaml:"id"`
}

// Privacy decides what leaves the machine.
type Privacy struct {
	Content          bool     `mapstructure:"content" yaml:"content"`
	Allow            []string `mapstructure:"allow" yaml:"allow"`
	Deny             []string `mapstructure:"deny" yaml:"deny"`
	HumanIdentity    string   `mapstructure:"human_identity" yaml:"human_identity"`
	RestoreToolNames bool     `mapstructure:"restore_tool_names" yaml:"restore_tool_names"`
}

// Problems names the workstream problem reports file (one JSON report per line) that agent mode sends as logs.
// Empty, the default, sends none.
type Problems struct {
	File string `mapstructure:"file" yaml:"file"`
}

// Attribution names the files that say which human started or joined a run.
type Attribution struct {
	Files        []AttributionFile `mapstructure:"files" yaml:"files"`
	DefaultHuman string            `mapstructure:"default_human" yaml:"default_human"`
}

// AttributionFile is one attribution source.
type AttributionFile struct {
	Path   string `mapstructure:"path" yaml:"path"`
	Format string `mapstructure:"format" yaml:"format"`
}

// Gateway configures inbound auth and TLS in gateway mode.
type Gateway struct {
	Token    string     `mapstructure:"token" yaml:"token"`
	TLS      GatewayTLS `mapstructure:"tls" yaml:"tls"`
	Insecure bool       `mapstructure:"insecure" yaml:"insecure"`
}

// GatewayTLS is the gateway's server certificate.
type GatewayTLS struct {
	CertFile string `mapstructure:"cert_file" yaml:"cert_file"`
	KeyFile  string `mapstructure:"key_file" yaml:"key_file"`
}

// Default returns the configuration of spec 0001 §3 with no export destination.
func Default() Config {
	return Config{
		Mode:   "agent",
		Listen: Listen{GRPC: "127.0.0.1:4317", HTTP: "127.0.0.1:4318", Status: "127.0.0.1:4319"},
		Export: Export{Protocol: ProtocolHTTP, Headers: map[string]string{}, Compression: "gzip"},
		Sessions: Sessions{
			Poll: 5 * time.Second, Lookback: 168 * time.Hour, Idle: 30 * time.Minute, NativeGrace: 2 * time.Minute,
		},
		WorkID:      WorkID{BranchPatterns: []BranchPattern{{Match: `(?:^|/)([A-Z][A-Z0-9]+-\d+)`, ID: "$1"}}},
		Privacy:     Privacy{Allow: []string{}, Deny: []string{}, HumanIdentity: "hash", RestoreToolNames: true},
		Attribution: Attribution{Files: []AttributionFile{}},
		Gateway:     Gateway{Token: "${env:EMBER_GATEWAY_TOKEN}"},
	}
}

// Decode reads a YAML config over the defaults. `${env:…}` references stay unexpanded. An empty input gives the
// defaults; an unknown key is an error naming it.
func Decode(r io.Reader) (Config, error) {
	cfg := Default()
	var raw map[string]any
	if err := yaml.NewDecoder(r).Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("parse YAML: %w", err)
	}
	if err := confmap.NewFromStringMap(raw).Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode: %w", err)
	}
	return cfg, nil
}

// Encode writes cfg as YAML with two-space indents.
func Encode(cfg Config) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	return buf.Bytes(), nil
}
