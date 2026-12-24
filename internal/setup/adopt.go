package setup

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

const adoptFix = "point both at the same backend and rerun, or pass --endpoint URL instead of --adopt-existing"

// adoption is an existing destination --adopt-existing made Ember's export target, where it was found, the signal of
// the change it was found for (empty for all signals), and the harness of that change.
type adoption struct {
	endpoint, protocol          string
	headers                     []header
	where, key, signal, harness string
}

type header struct{ name, value string }

func (a adoption) same(other adoption) bool {
	return a.endpoint == other.endpoint && a.protocol == other.protocol && slices.Equal(a.headers, other.headers)
}

// ownWins reports whether one of two adoptions is a signal's own endpoint and the other the generic one of the same
// harness: the harness sends that signal to its own endpoint, so the two are not a conflict.
func ownWins(a, other adoption) bool {
	return a.harness == other.harness && (a.signal == "") != (other.signal == "")
}

// adopt makes an existing endpoint Ember's export destination. Its headers move into export.env and the config only
// references them, so no secret is written to config.yaml. Two different destinations adopted for one signal are a
// conflict, unless ownWins: Ember has one destination per signal, so one of them would silently stop receiving.
func (b *builder) adopt(change harness.Change, endpoint, where string, cfg *config.Config) error {
	next, err := b.adoption(change, endpoint, where)
	if err != nil {
		return err
	}
	carried := b.carried(change)
	for _, signal := range carried {
		if previous, ok := b.adopted[signal]; ok && !previous.same(next) && !ownWins(previous, next) {
			b.conflicts = append(b.conflicts, Conflict{
				File: where, Key: change.Key, Current: endpoint,
				Wanted: fmt.Sprintf("%s, adopted from %s", previous.endpoint, previous.where), Fix: adoptFix,
			})
			return nil
		}
	}
	var taken []string
	for _, signal := range carried {
		if previous, ok := b.adopted[signal]; ok && previous.signal != "" && next.signal == "" {
			continue
		}
		b.adopted[signal] = next
		taken = append(taken, signal)
	}
	refs := map[string]string{}
	for _, h := range next.headers {
		variable := headerVariable(change.Signal, h.name)
		if err := b.setExportEnv(variable, h.value); err != nil {
			return err
		}
		refs[h.name] = "${env:" + variable + "}"
	}
	if change.Signal == "" && len(taken) == len(signals(change)) {
		return adoptInto(cfg, "", next, refs)
	}
	// A generic endpoint that carries only some signals, the others having their own or being managed, becomes the
	// export of each signal it carries, so the shared export and the other signals' exports stay as they are.
	for _, signal := range taken {
		if err := adoptInto(cfg, signal, next, maps.Clone(refs)); err != nil {
			return err
		}
	}
	return nil
}

// checkMovedExports refuses an adoption that moves a signal away from Ember's current export while some harness
// source still names that export, as after an earlier --adopt-existing whose value is still in the caller's
// environment: that harness's backend would silently stop receiving.
func (b *builder) checkMovedExports() {
	if b.start.Stack {
		return
	}
	for _, signal := range signals(harness.Change{}) {
		adopted, ok := b.adopted[signal]
		current := destination(b.start.Export, signal)
		where, named := b.seen[current]
		if !ok || current == "" || current == adopted.endpoint || !named {
			continue
		}
		b.conflicts = append(b.conflicts, Conflict{
			File: adopted.where, Key: adopted.key, Current: adopted.endpoint,
			Wanted: fmt.Sprintf("%s, Ember's current %s export, which %s still names", current, signal, where), Fix: adoptFix,
		})
		return
	}
}

// carried are the signals of a change's endpoint that managed settings do not decide.
func (b *builder) carried(change harness.Change) []string {
	return slices.DeleteFunc(signals(change), func(signal string) bool { return b.decided[signal] })
}

// signals are the signals a change's endpoint carries.
func signals(change harness.Change) []string {
	if change.Signal != "" {
		return []string{change.Signal}
	}
	return []string{"traces", "metrics", "logs"}
}

// destination is where Ember exports signal: its own endpoint, or the shared one.
func destination(e config.Export, signal string) string {
	return cmp.Or(map[string]string{"traces": e.Traces.Endpoint, "metrics": e.Metrics.Endpoint, "logs": e.Logs.Endpoint}[signal], e.Endpoint)
}

// adoption reads the protocol and headers that go with an adopted endpoint. Header values are percent-decoded as
// OTLP's W3C Baggage form, where '+' stays a plus.
func (b *builder) adoption(change harness.Change, endpoint, where string) (adoption, error) {
	next := adoption{endpoint: endpoint, protocol: config.ProtocolHTTP, where: where, key: change.Key, signal: change.Signal, harness: b.harness}
	if change.ProtocolKey != "" {
		value, err := b.companion(change, change.ProtocolKey, where)
		if err != nil {
			return adoption{}, err
		}
		if value != "" {
			next.protocol = value
		}
	}
	if change.HeadersKey == "" {
		return next, nil
	}
	raw, err := b.companion(change, change.HeadersKey, where)
	if err != nil {
		return adoption{}, err
	}
	for _, pair := range strings.Split(raw, ",") {
		name, value, ok := strings.Cut(pair, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" {
			continue
		}
		if decoded, err := url.PathUnescape(value); err == nil {
			value = decoded
		}
		next.headers = append(next.headers, header{name, value})
	}
	return next, nil
}

func adoptInto(cfg *config.Config, signal string, a adoption, refs map[string]string) error {
	switch signal {
	case "":
		if !cfg.Stack && cfg.Export.Endpoint == a.endpoint {
			// Already the destination: keep its TLS and compression settings, take the harness's protocol and headers.
			cfg.Export.Protocol = a.protocol
			// A copy: the map is shared with the config as read, which decides whether config.yaml is rewritten.
			cfg.Export.Headers = maps.Clone(cfg.Export.Headers)
			if cfg.Export.Headers == nil {
				cfg.Export.Headers = map[string]string{}
			}
			for name, ref := range refs {
				cfg.Export.Headers[name] = ref
			}
			// Every signal the harness sends goes to the adopted destination.
			cfg.Export.Traces, cfg.Export.Metrics, cfg.Export.Logs = config.Signal{}, config.Signal{}, config.Signal{}
			return nil
		}
		cfg.Stack = false
		cfg.Export = config.Export{Endpoint: a.endpoint, Protocol: a.protocol, Headers: refs, Compression: "gzip"}
	case "traces":
		cfg.Export.Traces = config.Signal{Endpoint: a.endpoint, Protocol: a.protocol, Headers: &refs}
	case "metrics":
		cfg.Export.Metrics = config.Signal{Endpoint: a.endpoint, Protocol: a.protocol, Headers: &refs}
	case "logs":
		cfg.Export.Logs = config.Signal{Endpoint: a.endpoint, Protocol: a.protocol, Headers: &refs}
	default:
		return fmt.Errorf("unknown signal %q", signal)
	}
	return nil
}

// headerVariable names the export.env variable of a header: EMBER_EXPORT_[SIGNAL_]NAME, the name upper-cased with '-'
// as '_'. A name with any other character also gets a hash of the name, so two header names never share a variable.
func headerVariable(signal, name string) string {
	readable := true
	variable := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			return r
		case r == '-':
			return '_'
		}
		readable = false
		return '_'
	}, name)
	if !readable {
		sum := sha256.Sum256([]byte(strings.ToLower(name)))
		variable += "_" + strings.ToUpper(hex.EncodeToString(sum[:4]))
	}
	if signal != "" {
		return "EMBER_EXPORT_" + strings.ToUpper(signal) + "_" + variable
	}
	return "EMBER_EXPORT_" + variable
}
