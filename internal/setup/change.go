package setup

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/privacy"
)

// The local stack's fixed loopback ports (spec 0001 §14).
const (
	stackTraces  = "http://127.0.0.1:14317"
	stackMetrics = "http://127.0.0.1:19090/api/v1/otlp/v1/metrics"
	stackLogs    = "http://127.0.0.1:13100/otlp/v1/logs"
	// StackGrafana is the local stack's Grafana.
	StackGrafana = "http://127.0.0.1:13000"
)

const hashKeyFix = "every agent and gateway sending to one backend must share one key: unset EMBER_HASH_KEY or drop " +
	"--hash-key-file to keep the persisted key, or rerun with --force to replace it"

func chooseExport(cfg *config.Config, req Request, hadConfig bool) error {
	switch {
	case req.Endpoint != "":
		u, err := url.Parse(req.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("--endpoint %q: not an http or https URL, e.g. https://otlp.example.com", req.Endpoint)
		}
		if cfg.Stack || cfg.Export.Endpoint != req.Endpoint {
			// Headers and TLS settings belong to the old destination; never send its credentials to a new one.
			cfg.Export = config.Export{Endpoint: req.Endpoint, Protocol: config.ProtocolHTTP, Headers: map[string]string{}, Compression: "gzip"}
		}
		cfg.Stack = false
	case req.Stack && req.Env.OS == "windows":
		return errors.New("--stack: the local stack is not supported on Windows; pass --endpoint URL")
	case req.Stack, !hadConfig || !hasDestination(cfg.Export):
		if req.Env.OS == "windows" {
			return errors.New("no export destination: pass --endpoint URL (the local stack is not supported on Windows)")
		}
		cfg.Stack = true
		cfg.Export = config.Export{
			Endpoint: stackTraces, Protocol: config.ProtocolGRPC, Headers: map[string]string{},
			TLS: config.TLS{Insecure: true}, Compression: "gzip",
			Traces:  config.Signal{Endpoint: stackTraces, Protocol: config.ProtocolGRPC},
			Metrics: config.Signal{Endpoint: stackMetrics, Protocol: config.ProtocolHTTP},
			Logs:    config.Signal{Endpoint: stackLogs, Protocol: config.ProtocolHTTP},
		}
	}
	return nil
}

// hasDestination reports whether every signal has an endpoint: the shared one or its own.
func hasDestination(e config.Export) bool {
	return e.Endpoint != "" || e.Traces.Endpoint != "" && e.Metrics.Endpoint != "" && e.Logs.Endpoint != ""
}

func (b *builder) apply(change harness.Change, cfg *config.Config, earlier []harness.Change) error {
	if change.Exclusive {
		current, where, err := b.current(change, change.Key)
		if err != nil {
			return err
		}
		ours, err := b.emberShellSets(change)
		if err != nil {
			return err
		}
		if current != "" && current != change.Value && !ours && !wroteEarlier(earlier, change, current) && !exportsTo(*cfg, current) {
			switch {
			case b.req.AdoptExisting:
				if err := b.adopt(change, current, cfg); err != nil {
					return err
				}
			case !b.req.Force:
				b.conflicts = append(b.conflicts, Conflict{File: where, Key: change.Key, Current: current, Wanted: change.Value, Fix: exclusiveFix})
				return nil
			}
		}
	}
	return b.write(change)
}

// wroteEarlier reports whether value is what setup wrote for this change under the previous config, so a changed
// listen address replaces Ember's own old value instead of counting as someone else's export.
func wroteEarlier(earlier []harness.Change, change harness.Change, value string) bool {
	for _, old := range earlier {
		if old.Target == change.Target && old.Path == change.Path && old.Key == change.Key && old.Value == value {
			return true
		}
	}
	return false
}

// emberShellSets reports whether Ember's env.sh already sets a shell change's value, as after an earlier --force: the
// value it replaced may still be in the caller's environment or profile, which sources env.sh after it. Any other
// value found there is then not a conflict either, even one added after the --force; whether the value a harness
// actually sees is Ember's is checked by doctor, not setup.
func (b *builder) emberShellSets(change harness.Change) (bool, error) {
	if change.Target != harness.EnvShell || change.MergeList {
		return false, nil
	}
	data, err := b.content(filepath.Join(b.req.EmberHome, "env.sh"))
	if err != nil {
		return false, err
	}
	value, ok := envValue(data, change.Key)
	return ok && value == change.Value, nil
}

// exportsTo reports whether Ember already exports to endpoint, as after an earlier --adopt-existing: the harness
// value adopted then may still be in the caller's environment.
func exportsTo(cfg config.Config, endpoint string) bool {
	e := cfg.Export
	return endpoint == e.Endpoint || endpoint == e.Traces.Endpoint || endpoint == e.Metrics.Endpoint || endpoint == e.Logs.Endpoint
}

// current finds a key's existing value for a change's target and where it was found.
func (b *builder) current(change harness.Change, key string) (string, string, error) {
	switch change.Target {
	case harness.EnvShell:
		if value := b.req.Env.Getenv(key); value != "" {
			return value, "environment variable " + key, nil
		}
		return b.profileValue(key)
	case harness.EnvFile:
		data, err := b.content(change.Path)
		if err != nil {
			return "", "", err
		}
		value, _ := envValue(data, key)
		return value, change.Path, nil
	case harness.JSONKey:
		data, err := b.content(change.Path)
		if err != nil {
			return "", "", err
		}
		value, err := jsonValue(data, key)
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", change.Path, err)
		}
		return value, change.Path, nil
	}
	return "", "", fmt.Errorf("unknown change target %q", change.Target)
}

func (b *builder) write(change harness.Change) error {
	switch change.Target {
	case harness.EnvShell:
		b.shell = append(b.shell, change)
		return nil
	case harness.EnvFile:
		data, err := b.content(change.Path)
		if err != nil {
			return err
		}
		updated, err := setEnvLine(data, change.Key, change.Value, change.MergeList)
		if err != nil {
			return fmt.Errorf("%s: %w", change.Path, err)
		}
		b.put(change.Path, updated, 0o644)
	case harness.JSONKey:
		data, err := b.content(change.Path)
		if err != nil {
			return err
		}
		updated, err := setJSONKey(data, change.Key, change.Value, change.MergeList)
		if err != nil {
			return fmt.Errorf("%s: %w", change.Path, err)
		}
		b.put(change.Path, updated, 0o644)
	default:
		return fmt.Errorf("unknown change target %q", change.Target)
	}
	b.restart = append(b.restart, Restart{Path: change.Path, Note: change.Note})
	return nil
}

// adopt makes an existing endpoint Ember's export destination. Its headers move into export.env and the config only
// references them, so no secret is written to config.yaml.
func (b *builder) adopt(change harness.Change, endpoint string, cfg *config.Config) error {
	protocol := config.ProtocolHTTP
	if change.ProtocolKey != "" {
		value, _, err := b.current(change, change.ProtocolKey)
		if err != nil {
			return err
		}
		if value != "" {
			protocol = value
		}
	}
	headers := map[string]string{}
	if change.HeadersKey != "" {
		raw, _, err := b.current(change, change.HeadersKey)
		if err != nil {
			return err
		}
		for _, pair := range strings.Split(raw, ",") {
			name, value, ok := strings.Cut(pair, "=")
			name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			if !ok || name == "" {
				continue
			}
			if decoded, err := url.QueryUnescape(value); err == nil {
				value = decoded
			}
			variable := headerVariable(change.Signal, name)
			if err := b.setExportEnv(variable, value); err != nil {
				return err
			}
			headers[name] = "${env:" + variable + "}"
		}
	}
	signal := config.Signal{Endpoint: endpoint, Protocol: protocol, Headers: &headers}
	switch change.Signal {
	case "":
		cfg.Stack = false
		cfg.Export = config.Export{Endpoint: endpoint, Protocol: protocol, Headers: headers, Compression: "gzip"}
	case "traces":
		cfg.Export.Traces = signal
	case "metrics":
		cfg.Export.Metrics = signal
	case "logs":
		cfg.Export.Logs = signal
	default:
		return fmt.Errorf("change %s: unknown signal %q", change.Key, change.Signal)
	}
	return nil
}

func headerVariable(signal, header string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, header)
	if signal != "" {
		return "EMBER_EXPORT_" + strings.ToUpper(signal) + "_" + name
	}
	return "EMBER_EXPORT_" + name
}

func (b *builder) setExportEnv(name, value string) error {
	path := filepath.Join(b.req.EmberHome, exportEnvFile)
	data, err := b.content(path)
	if err != nil {
		return err
	}
	updated, err := setEnvLine(data, name, value, false)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	b.put(path, updated, 0o600)
	return nil
}

// hashKey keeps the persisted key, takes a provided one, or generates one, and returns its id.
func (b *builder) hashKey() (string, error) {
	data, err := b.content(filepath.Join(b.req.EmberHome, exportEnvFile))
	if err != nil {
		return "", err
	}
	existing, _ := envValue(data, hashKeyVar)
	key := existing
	switch provided := b.req.HashKey; {
	case provided != "" && existing != "" && provided != existing && !b.req.Force:
		b.conflicts = append(b.conflicts, Conflict{
			File: filepath.Join(b.req.EmberHome, exportEnvFile), Key: hashKeyVar,
			Current: "key id " + privacy.KeyID(existing), Wanted: "key id " + privacy.KeyID(provided), Fix: hashKeyFix,
		})
	case provided != "":
		key = provided
	case existing == "":
		random := make([]byte, 32)
		if _, err := io.ReadFull(b.req.Rand, random); err != nil {
			return "", fmt.Errorf("generate hash key: %w", err)
		}
		key = hex.EncodeToString(random)
	}
	return privacy.KeyID(key), b.setExportEnv(hashKeyVar, key)
}
