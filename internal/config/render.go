package config

import (
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/privacy"
)

// Component ids of the rendered collector config. The exporter types are the collector's current names; `otlp` and
// `otlphttp` are their deprecated aliases.
const (
	registryID   = "ember"
	sessionsID   = "ember_sessions"
	otlpID       = "otlp"
	authID       = "bearertokenauth"
	exporterGRPC = "otlp_grpc"
	exporterHTTP = "otlp_http"
)

var signals = []string{"traces", "metrics", "logs"}

// RenderOptions are the run-time inputs of the rendered collector config.
type RenderOptions struct {
	// EmberHome is the resolved EMBER_HOME, under which the sessions receiver keeps its state. Harness sessions are
	// found under the user's home, which the receiver finds itself.
	EmberHome string
	// Rescan re-emits sessions active within this duration (ember run --rescan); zero keeps the saved state.
	Rescan time.Duration
	// Lookup reads the environment the collector will expand `${env:…}` references from.
	Lookup Lookup
}

// Render returns the collector configuration for a validated cfg as the collector's confmap reads it: spec 0001 §3's
// pipelines for cfg.Mode, one exporter per signal. `${env:…}` references are kept for the collector to expand, so
// no secret appears in it. It has no service.telemetry section, so the collector's own telemetry is whatever
// `ember run` sets when a config leaves it out.
func Render(cfg Config, opts RenderOptions) map[string]any {
	gateway := cfg.Mode == ModeGateway
	auth := false
	if gateway {
		token, err := expand(cfg.Gateway.Token, opts.Lookup)
		auth = err == nil && token != ""
	}
	hashKeyID := ""
	if key, ok := opts.Lookup(HashKeyVar); ok && cfg.Privacy.HumanIdentity == "hash" {
		hashKeyID = privacy.KeyID(key)
	}
	extensions := map[string]any{
		registryID: map[string]any{"endpoint": cfg.Listen.Status, "mode": cfg.Mode, "hash_key_id": hashKeyID},
	}
	serviceExtensions := []any{registryID}
	if auth {
		extensions[authID] = map[string]any{"token": cfg.Gateway.Token}
		serviceExtensions = append(serviceExtensions, authID)
	}
	receivers := map[string]any{otlpID: otlpReceiver(cfg, auth)}
	inputs := []any{otlpID}
	if !gateway {
		receivers[sessionsID] = sessionsReceiver(cfg, opts)
		inputs = append(inputs, sessionsID)
	}
	exporters := map[string]any{}
	pipelines := map[string]any{}
	for _, signal := range signals {
		name, exporter := renderExporter(cfg.Export, signal)
		exporters[name] = exporter
		processors := []any{"memory_limiter", registryID, "batch"}
		if signal == "metrics" {
			processors = []any{"memory_limiter", registryID, "deltatocumulative", "batch"}
		}
		pipelines[signal] = map[string]any{"receivers": inputs, "processors": processors, "exporters": []any{name}}
	}
	return map[string]any{
		"extensions": extensions,
		"receivers":  receivers,
		"processors": map[string]any{
			"memory_limiter":    map[string]any{"check_interval": "1s", "limit_mib": 512, "spike_limit_mib": 128},
			registryID:          emberProcessor(cfg.Mode, cfg.Privacy, hashKeyID),
			"deltatocumulative": map[string]any{},
			"batch":             map[string]any{},
		},
		"exporters": exporters,
		"service":   map[string]any{"extensions": serviceExtensions, "pipelines": pipelines},
	}
}

func otlpReceiver(cfg Config, auth bool) map[string]any {
	protocols := map[string]any{}
	for name, endpoint := range map[string]string{"grpc": cfg.Listen.GRPC, "http": cfg.Listen.HTTP} {
		protocol := map[string]any{"endpoint": endpoint}
		if auth {
			protocol["auth"] = map[string]any{"authenticator": authID}
		}
		if tls := cfg.Gateway.TLS; cfg.Mode == ModeGateway && tls.CertFile != "" {
			protocol["tls"] = map[string]any{"cert_file": tls.CertFile, "key_file": tls.KeyFile}
		}
		protocols[name] = protocol
	}
	return map[string]any{"protocols": protocols}
}

func sessionsReceiver(cfg Config, opts RenderOptions) map[string]any {
	s, problems := cfg.Sessions, cfg.Problems.File
	receiver := map[string]any{
		"home": opts.EmberHome, "poll": s.Poll.String(), "lookback": s.Lookback.String(), "idle": s.Idle.String(),
		"native_grace": s.NativeGrace.String(), "registry": registryID,
	}
	if opts.Rescan > 0 {
		receiver["rescan"] = opts.Rescan.String()
	}
	if problems != "" {
		receiver["problems_file"] = problems
	}
	if len(cfg.WorkID.BranchPatterns) > 0 {
		patterns := make([]any, 0, len(cfg.WorkID.BranchPatterns))
		for _, p := range cfg.WorkID.BranchPatterns {
			patterns = append(patterns, map[string]any{"match": literal(p.Match), "id": literal(p.ID)})
		}
		receiver["branch_patterns"] = patterns
	}
	attributionReceiver(receiver, cfg.Attribution)
	return receiver
}

func attributionReceiver(receiver map[string]any, a Attribution) {
	if len(a.Files) > 0 {
		files := make([]any, 0, len(a.Files))
		for _, f := range a.Files {
			files = append(files, map[string]any{"path": f.Path, "format": f.Format})
		}
		receiver["attribution_files"] = files
	}
	if a.DefaultHuman != "" {
		receiver["default_human"] = a.DefaultHuman
	}
}

// literal escapes $ as $$, which the collector's config resolver turns back into $, so a regular expression's $ anchor
// and an id's $1 reach the receiver as config.yaml had them, never expanded.
func literal(s string) string {
	return strings.ReplaceAll(s, "$", "$$")
}

func emberProcessor(mode string, p Privacy, hashKeyID string) map[string]any {
	settings := map[string]any{
		"content": p.Content, "allow": anySlice(p.Allow), "deny": anySlice(p.Deny),
		"human_identity": p.HumanIdentity, "restore_tool_names": p.RestoreToolNames,
	}
	if p.HumanIdentity == "hash" {
		settings["hash_key"] = "${env:" + HashKeyVar + "}"
		settings["hash_key_id"] = hashKeyID
	}
	return map[string]any{"registry": registryID, "mode": mode, "privacy": settings}
}

// Destination is where one signal goes: its override, else the shared value, for endpoint, protocol and headers.
type Destination struct {
	Endpoint, Protocol string
	// Override is true when Endpoint is the signal's own full URL rather than the shared base URL.
	Override bool
	Headers  map[string]string
}

// For returns the effective destination of signal ("traces", "metrics" or "logs").
func (e Export) For(signal string) Destination {
	s := map[string]Signal{"traces": e.Traces, "metrics": e.Metrics, "logs": e.Logs}[signal]
	d := Destination{Endpoint: e.Endpoint, Protocol: e.Protocol, Headers: e.Headers}
	if s.Endpoint != "" {
		d.Endpoint, d.Override = s.Endpoint, true
	}
	if s.Protocol != "" {
		d.Protocol = s.Protocol
	}
	if s.Headers != nil {
		d.Headers = *s.Headers
	}
	return d
}

func renderExporter(e Export, signal string) (string, map[string]any) {
	d := e.For(signal)
	exporter := map[string]any{"compression": e.Compression}
	tls := map[string]any{"insecure": e.TLS.Insecure}
	if e.TLS.CAFile != "" {
		tls["ca_file"] = e.TLS.CAFile
	}
	exporter["tls"] = tls
	if len(d.Headers) > 0 {
		headers := map[string]any{}
		for name, value := range d.Headers {
			headers[name] = value
		}
		exporter["headers"] = headers
	}
	if d.Protocol == ProtocolGRPC {
		exporter["endpoint"] = d.Endpoint
		return exporterGRPC + "/" + signal, exporter
	}
	if d.Override {
		exporter[signal+"_endpoint"] = d.Endpoint
	} else {
		exporter["endpoint"] = d.Endpoint
	}
	return exporterHTTP + "/" + signal, exporter
}

func anySlice(values []string) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}
