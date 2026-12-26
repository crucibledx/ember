package setup

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"slices"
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

func (b *builder) apply(change harness.Change, cfg *config.Config, earlier []AppliedChange) error {
	if change.Exclusive {
		existing, err := b.existing(change, change.Key)
		if err != nil {
			return err
		}
		ours, err := b.emberShellSets(change)
		if err != nil {
			return err
		}
		conflicted := false
		for _, e := range existing {
			found, err := b.adoption(change, e.value, e.where)
			if err != nil {
				return fmt.Errorf("%s: %w", change.Key, err)
			}
			b.seen = append(b.seen, found)
			if e.value == change.Value || ours && !b.req.AdoptExisting || wroteEarlier(earlier, change, e.value) {
				continue
			}
			switch {
			case b.req.AdoptExisting:
				if err := b.adopt(change, found, cfg); err != nil {
					return fmt.Errorf("%s: %w", change.Key, err)
				}
			case exportsTo(*cfg, b.carried(change), found):
				b.stillSet(change)
			case !b.req.Force:
				b.conflicts = append(b.conflicts, Conflict{File: e.where, Key: change.Key, Current: e.value, Wanted: change.Value, Fix: exclusiveFix})
				conflicted = true
			}
		}
		protocols, err := b.protocolConflicts(change)
		if err != nil {
			return err
		}
		if b.req.Force || b.req.AdoptExisting {
			b.stillSet(change)
		}
		if conflicted || protocols || b.partlyDecided(change) {
			return nil
		}
	}
	return b.write(change)
}

// stillSet records the environment variables that give a change's key, or an endpoint's protocol and headers, another
// value than setup writes or adopted: a harness that reads the environment ahead of the file setup writes keeps that
// value, such as telemetry turned off or another destination, until they are unset where it starts.
func (b *builder) stillSet(change harness.Change) {
	if change.Target != harness.JSONKey || !change.Environment {
		return
	}
	keys := [][2]string{{change.Key, change.Value}}
	if change.Exclusive {
		keys = append(keys, [2]string{change.ProtocolKey, config.ProtocolHTTP}, [2]string{change.HeadersKey, ""})
	}
	for i, s := range keys {
		key, ours := s[0], s[1]
		name := key[strings.LastIndex(key, ".")+1:]
		value := b.req.Env.Getenv(name)
		differs := value != ours
		if i == 0 {
			differs = !holds(value, change, nil)
		}
		if key != "" && value != "" && differs && !slices.Contains(b.unset, name) {
			b.unset = append(b.unset, name)
		}
	}
}

// found is a key's existing value and where it was found: a path, or environment and the variable's name.
type found struct {
	value, where string
}

const environment = "environment variable "

// wroteEarlier reports whether an earlier setup wrote value for this change, so a changed listen address replaces
// Ember's own old value instead of counting as someone else's export.
func wroteEarlier(earlier []AppliedChange, change harness.Change, value string) bool {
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

// exportsTo reports whether Ember already exports each of signals where a value found sends it, as after an earlier
// --adopt-existing: the harness value adopted then may still be in the caller's environment. With --adopt-existing the
// value is adopted again, so its protocol and headers are reconciled too.
func exportsTo(cfg config.Config, signals []string, found adoption) bool {
	for _, signal := range signals {
		if destination(cfg.Export, signal) != found.url(signal) {
			return false
		}
	}
	return true
}

// companion reads a key that goes with a value found at where, such as an endpoint's protocol and headers. A JSON key
// has one value the harness uses, from the environment or else the file, wherever the endpoint came from; a shell
// variable or env file line is read from the same file or profile, or from the environment when the value came from
// there.
func (b *builder) companion(change harness.Change, key, where string) (string, error) {
	f, err := b.companionFound(change, key, where)
	return f.value, err
}

// companionFound is companion with where the value was found.
func (b *builder) companionFound(change harness.Change, key, where string) (found, error) {
	if key == "" {
		return found{}, nil
	}
	values, err := b.existing(change, key)
	if err != nil {
		return found{}, err
	}
	if change.Target == harness.JSONKey && len(values) > 0 {
		return values[0], nil
	}
	for _, v := range values {
		if v.where == where || strings.HasPrefix(v.where, environment) && strings.HasPrefix(where, environment) {
			return v, nil
		}
	}
	return found{}, nil
}

// existing finds every non-empty value a key has for a change's target, as it was before setup. A shell variable is
// checked in the caller's environment and in each shell profile, since a harness may start from any of those shells.
// A JSON key the harness also reads from the environment has only the value it uses.
func (b *builder) existing(change harness.Change, key string) ([]found, error) {
	var value string
	switch change.Target {
	case harness.EnvShell:
		profiles, err := b.profileValues(key)
		if err != nil {
			return nil, err
		}
		if value := b.req.Env.Getenv(key); value != "" {
			return append([]found{{value, environment + key}}, profiles...), nil
		}
		return profiles, nil
	case harness.EnvFile:
		data, err := b.original(change.Path)
		if err != nil {
			return nil, err
		}
		value, _ = envValue(data, key)
	case harness.JSONKey:
		data, err := b.original(change.Path)
		if err != nil {
			return nil, err
		}
		if value, err = jsonValue(data, key); err != nil {
			return nil, fmt.Errorf("%s: %w", change.Path, err)
		}
		if change.Environment {
			return b.withEnvironment(key, value, change.Path), nil
		}
	default:
		return nil, fmt.Errorf("unknown change target %q", change.Target)
	}
	if value == "" {
		return nil, nil
	}
	return []found{{value, change.Path}}, nil
}

func (b *builder) write(change harness.Change) error {
	switch change.Target {
	case harness.EnvShell:
		b.shell = append(b.shell, change)
		b.record(change)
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
	b.stillSet(change)
	b.record(change)
	return nil
}

func (b *builder) record(change harness.Change) {
	if change.Exclusive {
		b.applied = append(b.applied, AppliedChange{Target: change.Target, Path: change.Path, Key: change.Key, Value: change.Value})
	}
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
