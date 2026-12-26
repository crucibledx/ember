package config

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Modes Ember runs in.
const (
	ModeAgent   = "agent"
	ModeGateway = "gateway"
)

// HashKeyVar is the environment variable holding the key for hashing human identities.
const HashKeyVar = "EMBER_HASH_KEY"

// Validate checks cfg as it will run, `${env:…}` references expanded through lookup, and returns every problem, each
// naming its key and the fix.
func Validate(cfg Config, lookup Lookup) error {
	v := &validator{lookup: lookup}
	v.oneOf("mode", cfg.Mode, ModeAgent, ModeGateway)
	v.address("listen.grpc", cfg.Listen.GRPC)
	v.address("listen.http", cfg.Listen.HTTP)
	v.address("listen.status", cfg.Listen.Status)
	v.export(cfg.Export)
	v.sessions(cfg.Sessions)
	v.problems(cfg.Problems)
	for i, p := range cfg.WorkID.BranchPatterns {
		key := fmt.Sprintf("work_id.branch_patterns[%d]", i)
		if _, err := regexp.Compile(p.Match); err != nil {
			v.fail(key+".match", "not a regular expression (%v); fix the pattern", err)
		}
		if p.ID == "" {
			v.fail(key+".id", "required; e.g. $1 for the first group of match")
		}
	}
	v.privacy(cfg.Privacy)
	for i, f := range cfg.Attribution.Files {
		key := fmt.Sprintf("attribution.files[%d]", i)
		if path, ok := v.expanded(key+".path", f.Path); ok && path == "" {
			v.fail(key+".path", "required; the attribution file to read")
		} else if ok {
			v.filePath(key+".path", f.Path, path, "~/.ember/attribution.jsonl")
		}
		v.oneOf(key+".format", f.Format, "ember", "ledger")
	}
	if cfg.Mode == ModeGateway {
		v.gateway(cfg)
	}
	return errors.Join(v.errs...)
}

type validator struct {
	lookup Lookup
	errs   []error
}

// KeyError is one problem Validate found: the key it is on, and what is wrong with it and the fix.
type KeyError struct {
	Key    string
	Reason string
}

func (e *KeyError) Error() string { return e.Key + ": " + e.Reason }

// KeyErrors returns every KeyError in err, which Validate returns joined.
func KeyErrors(err error) []*KeyError {
	errs := []error{err}
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		errs = joined.Unwrap()
	}
	var out []*KeyError
	for _, e := range errs {
		if ke, ok := errors.AsType[*KeyError](e); ok {
			out = append(out, ke)
		}
	}
	return out
}

func (v *validator) fail(key, format string, args ...any) {
	v.errs = append(v.errs, &KeyError{Key: key, Reason: fmt.Sprintf(format, args...)})
}

// value expands raw, recording an unset reference against key.
func (v *validator) value(key, raw string) string {
	out, _ := v.expanded(key, raw)
	return out
}

// expanded is value that also reports whether raw expanded, so a check of the value can be skipped when it did not.
func (v *validator) expanded(key, raw string) (string, bool) {
	out, err := expand(raw, v.lookup)
	if err != nil {
		v.fail(key, "%v", err)
		return "", false
	}
	return out, true
}

// oneOf takes no reference: Render decides what to build from the written value, which must be the one checked.
func (v *validator) oneOf(key, raw string, allowed ...string) {
	switch {
	case strings.Contains(raw, "${"):
		v.fail(key, "%q is a reference; write one of %s here", raw, strings.Join(allowed, ", "))
	case !slices.Contains(allowed, raw):
		v.fail(key, "%q is not one of %s; use one of them", raw, strings.Join(allowed, ", "))
	}
}

func (v *validator) address(key, raw string) {
	value, ok := v.expanded(key, raw)
	if !ok {
		return
	}
	if _, err := hostPort(value); err != nil {
		v.fail(key, "%s is not host:port (%v); e.g. 127.0.0.1:4318", shown(raw, value), err)
	}
}

// shown is how an error names a value: by its reference when it came from one, so an expanded secret never reaches
// the message.
func shown(raw, value string) string {
	if raw != value {
		return fmt.Sprintf("%q (expanded)", raw)
	}
	return fmt.Sprintf("%q", value)
}

func (v *validator) export(e Export) {
	urls := map[string]bool{} // endpoint keys whose value is an http(s) URL
	if e.Endpoint == "" {
		v.fail("export.endpoint", "required; run ember setup --endpoint URL, or ember setup --stack")
	} else {
		urls["export.endpoint"] = v.url("export.endpoint", e.Endpoint)
	}
	v.oneOf("export.protocol", e.Protocol, ProtocolHTTP, ProtocolGRPC)
	v.headers("export.headers", e.Headers)
	v.oneOf("export.compression", e.Compression, "gzip", "none")
	v.value("export.tls.ca_file", e.TLS.CAFile)
	for _, s := range []struct {
		name   string
		signal Signal
	}{{"traces", e.Traces}, {"metrics", e.Metrics}, {"logs", e.Logs}} {
		key := "export." + s.name
		if s.signal.Endpoint != "" {
			urls[key+".endpoint"] = v.url(key+".endpoint", s.signal.Endpoint)
		}
		if s.signal.Protocol != "" {
			v.oneOf(key+".protocol", s.signal.Protocol, ProtocolHTTP, ProtocolGRPC)
		}
		if s.signal.Headers != nil {
			v.headers(key+".headers", *s.signal.Headers)
		}
	}
	v.grpcEndpoints(e, urls)
}

const (
	notURL  = "is not an http(s) URL with a host, e.g. https://otlp.example.com"
	notGRPC = "is not host:port for grpc; write http(s)://host:port with no user info, path or query, " +
		"e.g. https://otlp.example.com:4317"
)

// url reports whether raw expands to an http(s) URL with a host.
func (v *validator) url(key, raw string) bool {
	value, ok := v.expanded(key, raw)
	if !ok {
		return false
	}
	u, err := url.Parse(value)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return true
	}
	v.failURL(key, raw, value, notURL)
	return false
}

// grpcEndpoints checks each endpoint a grpc signal sends to the way the collector's grpc client reads it: the
// http(s):// prefix stripped and the rest split as host:port. Left to the collector, a credentialed URL fails with an
// error that quotes it.
func (v *validator) grpcEndpoints(e Export, urls map[string]bool) {
	checked := map[string]bool{}
	for _, signal := range signals {
		d := e.For(signal)
		key := "export.endpoint"
		if d.Override {
			key = "export." + signal + ".endpoint"
		}
		if d.Protocol != ProtocolGRPC || !urls[key] || checked[key] {
			continue
		}
		checked[key] = true
		value, _ := expand(d.Endpoint, v.lookup)
		rest, ok := strings.CutPrefix(value, "http://")
		if !ok {
			rest, ok = strings.CutPrefix(value, "https://")
		}
		if host, err := hostPort(rest); ok && err == nil && host != "" {
			continue
		}
		v.failURL(key, d.Endpoint, value, notGRPC)
	}
}

// failURL shows a URL only when it can drop the credentials from it: a reference by its name, a written URL without
// its user info, query and fragment. A URL that does not parse, or parses as opaque (`user:pass@host` reads as the
// scheme `user`), is not shown at all.
func (v *validator) failURL(key, raw, value, problem string) {
	if onlyRef.MatchString(raw) {
		v.fail(key, "%s %s", shown(raw, value), problem)
		return
	}
	written, err := url.Parse(raw)
	if err != nil || written.Opaque != "" {
		v.fail(key, "%s", problem)
		return
	}
	written.User, written.RawQuery, written.ForceQuery, written.Fragment, written.RawFragment = nil, "", false, "", ""
	v.fail(key, "%q %s", written.String(), problem)
}

// headers accepts only `${env:NAME}` values, so a credential never sits in config.yaml.
func (v *validator) headers(key string, headers map[string]string) {
	for _, name := range sortedKeys(headers) {
		value := headers[name]
		if m := bareRef.FindStringSubmatch(value); m != nil {
			v.fail(key+"."+name, "write ${env:%s}; header values take only that form", m[1])
			continue
		}
		if m := envRef.FindStringSubmatch(value); m != nil && m[0] == value && strings.Contains(value, ":-") {
			v.fail(key+"."+name, "write ${env:%s}; a header reference takes no default, so put the value in "+
				"EMBER_HOME/export.env as %s=value", m[1], m[1])
			continue
		}
		if !onlyRef.MatchString(value) {
			v.fail(key+"."+name, "inline values are rejected; put the value in EMBER_HOME/export.env as NAME=value and write ${env:NAME}")
			continue
		}
		v.value(key+"."+name, value)
	}
}

func (v *validator) problems(p Problems) {
	file, ok := v.expanded("problems.file", p.File)
	if !ok || file == "" {
		return
	}
	v.filePath("problems.file", p.File, file, "~/crucible-agents/.workstream/problems.jsonl")
}

// HomePath expands a leading ~/ (or ~\ on Windows) in path to home.
func HomePath(path, home string) string {
	for _, prefix := range []string{"~/", `~\`} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			return filepath.Join(home, rest)
		}
	}
	return path
}

// filePath checks that file, raw expanded, is absolute or starts with ~/: the collector has no working directory to
// resolve a relative path against.
func (v *validator) filePath(key, raw, file, example string) {
	if !filepath.IsAbs(file) && !strings.HasPrefix(file, "~/") && !strings.HasPrefix(file, `~\`) {
		v.fail(key, "%s is not an absolute path or one starting with ~/, e.g. "+example, shown(raw, file))
	}
}

func (v *validator) sessions(s Sessions) {
	for _, d := range []struct {
		key   string
		value time.Duration
	}{{"sessions.poll", s.Poll}, {"sessions.lookback", s.Lookback}, {"sessions.idle", s.Idle}} {
		if d.value <= 0 {
			v.fail(d.key, "must be greater than zero, e.g. 5s")
		}
	}
	if s.Poll > MaxPoll {
		v.fail("sessions.poll", "must be at most %v, e.g. 5s", MaxPoll)
	}
	if s.NativeGrace < 0 {
		v.fail("sessions.native_grace", "must not be negative, e.g. 2m")
	}
}

func (v *validator) privacy(p Privacy) {
	v.oneOf("privacy.human_identity", p.HumanIdentity, "hash", "plain", "off")
	if p.HumanIdentity != "hash" {
		return
	}
	if key, ok := v.lookup(HashKeyVar); !ok || strings.TrimSpace(key) == "" {
		v.fail("privacy.human_identity", "hash needs %s; run ember setup, which writes it to EMBER_HOME/export.env, or set human_identity: off", HashKeyVar)
	}
}

// gateway refuses a gateway that listens beyond this machine without a token and TLS, unless insecure is set.
func (v *validator) gateway(cfg Config) {
	g := cfg.Gateway
	// An unset token reference means no token, which a loopback-only gateway may run without.
	token, _ := expand(g.Token, v.lookup)
	cert, key := v.value("gateway.tls.cert_file", g.TLS.CertFile), v.value("gateway.tls.key_file", g.TLS.KeyFile)
	if (cert == "") != (key == "") {
		v.fail("gateway.tls", "set both cert_file and key_file, or neither")
	}
	if g.Insecure {
		return
	}
	for _, l := range []struct{ key, raw string }{{"listen.grpc", cfg.Listen.GRPC}, {"listen.http", cfg.Listen.HTTP}} {
		value, err := expand(l.raw, v.lookup)
		if err != nil || loopback(value) {
			continue // an unset reference is already reported by address
		}
		if token == "" || cert == "" {
			v.fail(l.key, "%s is reachable from other machines, so the gateway needs gateway.token and gateway.tls "+
				"(cert_file, key_file); set them, listen on 127.0.0.1, or set gateway.insecure: true", shown(l.raw, value))
		}
	}
	if status, err := expand(cfg.Listen.Status, v.lookup); err == nil && !loopback(status) {
		v.fail("listen.status", "%s is reachable from other machines, and /status has no auth; listen on 127.0.0.1, "+
			"or set gateway.insecure: true", shown(cfg.Listen.Status, status))
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
