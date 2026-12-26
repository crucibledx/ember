package setup

import (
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

// adoption is an existing value of an exclusive harness key with the protocol and headers that go with it: where it
// was found, the signal of the change it was found for (empty for all signals), and the harness of that change.
// protocolKey and protocolWhere are the key the protocol was read from and where, empty for the default protocol.
// --adopt-existing makes one Ember's export destination.
type adoption struct {
	endpoint, protocol          string
	headers                     []header
	where, key, signal, harness string
	protocolKey, protocolWhere  string
}

type header struct{ name, value string }

// url is where a sends signal: a signal's own endpoint is a full URL, a generic OTLP/HTTP endpoint a base the exporter
// appends /v1/<signal> to.
func (a adoption) url(signal string) string {
	if a.signal != "" {
		return a.endpoint
	}
	return signalURL(a.endpoint, a.protocol, signal)
}

func signalURL(base, protocol, signal string) string {
	if base == "" || protocol == config.ProtocolGRPC {
		return base
	}
	return strings.TrimSuffix(base, "/") + "/v1/" + signal
}

func (a adoption) same(other adoption, signal string) bool {
	return a.url(signal) == other.url(signal) && a.protocol == other.protocol && slices.Equal(a.headers, other.headers)
}

// ownWins reports whether one of two adoptions is a signal's own endpoint and the other the generic one of the same
// harness: the harness sends that signal to its own endpoint, so the two are not a conflict.
func ownWins(a, other adoption) bool {
	return a.harness == other.harness && (a.signal == "") != (other.signal == "")
}

// adopt makes an existing endpoint Ember's export destination. Its headers move into export.env and the config only
// references them, so no secret is written to config.yaml. Two destinations adopted for one signal that send it to
// different URLs are a conflict, unless ownWins: Ember has one destination per signal, so one of them would silently
// stop receiving.
func (b *builder) adopt(change harness.Change, next adoption, cfg *config.Config) error {
	carried := b.carried(change)
	for _, signal := range carried {
		if previous, ok := b.adopted[signal]; ok && !previous.same(next, signal) && !ownWins(previous, next) {
			b.conflicts = append(b.conflicts, Conflict{
				File: next.where, Key: change.Key, Current: next.endpoint,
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
		b.shared = &next
		return adoptInto(cfg, "", next, refs)
	}
	// A generic endpoint that carries only some signals, the others having their own or being managed, becomes the
	// export of each signal it carries, at that signal's full URL, so the shared export and the other signals' exports
	// stay as they are.
	for _, signal := range taken {
		own := next
		own.endpoint = next.url(signal)
		if err := adoptInto(cfg, signal, own, maps.Clone(refs)); err != nil {
			return err
		}
	}
	return nil
}

// checkMovedExports refuses an adoption that moves a signal away from Ember's current export while some harness
// source still sends that signal there, as after an earlier --adopt-existing whose value is still in the caller's
// environment: that harness's backend would silently stop receiving.
func (b *builder) checkMovedExports() {
	if b.start.Stack {
		return
	}
	for _, signal := range signals(harness.Change{}) {
		adopted, ok := b.adopted[signal]
		current := destination(b.start.Export, signal)
		if !ok || current == "" || current == adopted.url(signal) {
			continue
		}
		i := slices.IndexFunc(b.seen, func(s adoption) bool { return s.url(signal) == current && b.sends(s, signal) })
		if i < 0 {
			continue
		}
		b.conflicts = append(b.conflicts, Conflict{
			File: adopted.where, Key: adopted.key, Current: adopted.endpoint,
			Wanted: fmt.Sprintf("%s, Ember's current %s export, which %s still names", b.seen[i].endpoint, signal, b.seen[i].where),
			Fix:    adoptFix,
		})
		return
	}
}

// sends reports whether a harness sends signal to a value found for it: a generic endpoint does not carry a signal
// the same harness has its own endpoint for.
func (b *builder) sends(s adoption, signal string) bool {
	if s.signal != "" {
		return s.signal == signal
	}
	return !slices.ContainsFunc(b.seen, func(o adoption) bool { return o.harness == s.harness && o.signal == signal })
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

// destination is the URL Ember exports signal to: its own endpoint, or the shared one with /v1/<signal> for OTLP/HTTP.
func destination(e config.Export, signal string) string {
	d := e.For(signal)
	if d.Override {
		return d.Endpoint
	}
	return signalURL(d.Endpoint, d.Protocol, signal)
}

// adoption reads the protocol and headers that go with an existing endpoint, falling back to the generic protocol and
// adding the generic headers a signal's own do not replace. Header values are percent-decoded as OTLP's W3C Baggage
// form, where '+' stays a plus.
func (b *builder) adoption(change harness.Change, endpoint, where string) (adoption, error) {
	next := adoption{endpoint: endpoint, where: where, key: change.Key, signal: change.Signal, harness: b.harness}
	values := map[string]found{}
	for _, key := range []string{change.ProtocolKey, change.GenericProtocolKey, change.HeadersKey, change.GenericHeadersKey} {
		value, err := b.companionFound(change, key, where)
		if err != nil {
			return adoption{}, err
		}
		values[key] = value
	}
	next.protocol = config.ProtocolHTTP
	for _, key := range []string{change.ProtocolKey, change.GenericProtocolKey} {
		if p := values[key]; p.value != "" {
			next.protocol, next.protocolKey, next.protocolWhere = p.value, key, p.where
			break
		}
	}
	own := parseHeaders(values[change.HeadersKey].value)
	for _, h := range parseHeaders(values[change.GenericHeadersKey].value) {
		if !slices.ContainsFunc(own, func(o header) bool { return strings.EqualFold(o.name, h.name) }) {
			next.headers = append(next.headers, h)
		}
	}
	next.headers = append(next.headers, own...)
	return next, nil
}

func parseHeaders(raw string) []header {
	var headers []header
	for _, pair := range strings.Split(raw, ",") {
		name, value, ok := strings.Cut(pair, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" {
			continue
		}
		if decoded, err := url.PathUnescape(value); err == nil {
			value = decoded
		}
		headers = append(headers, header{name, value})
	}
	return headers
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
