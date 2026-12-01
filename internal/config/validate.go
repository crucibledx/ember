package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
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
		if v.value(key+".path", f.Path) == "" {
			v.fail(key+".path", "required; the attribution file to read")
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

func (v *validator) fail(key, format string, args ...any) {
	v.errs = append(v.errs, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

// value expands raw, recording an unset reference against key.
func (v *validator) value(key, raw string) string {
	out, err := expand(raw, v.lookup)
	if err != nil {
		v.fail(key, "%v", err)
	}
	return out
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
	value := v.value(key, raw)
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
	if e.Endpoint == "" {
		v.fail("export.endpoint", "required; run ember setup --endpoint URL, or ember setup --stack")
	} else {
		v.url("export.endpoint", e.Endpoint)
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
			v.url(key+".endpoint", s.signal.Endpoint)
		}
		if s.signal.Protocol != "" {
			v.oneOf(key+".protocol", s.signal.Protocol, ProtocolHTTP, ProtocolGRPC)
		}
		if s.signal.Headers != nil {
			v.headers(key+".headers", *s.signal.Headers)
		}
	}
}

func (v *validator) url(key, raw string) {
	value := v.value(key, raw)
	u, err := url.Parse(value)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return
	}
	if err == nil && raw == value {
		// Credentials in the user info or query stay out of the message.
		u.User, u.RawQuery = nil, ""
		raw, value = u.String(), u.String()
	}
	v.fail(key, "%s is not a URL, e.g. https://otlp.example.com", shown(raw, value))
}

// headers accepts only `${env:NAME}` values, so a credential never sits in config.yaml.
func (v *validator) headers(key string, headers map[string]string) {
	for _, name := range sortedKeys(headers) {
		value := headers[name]
		if m := bareRef.FindStringSubmatch(value); m != nil {
			v.fail(key+"."+name, "write ${env:%s}; header values take only that form", m[1])
			continue
		}
		if !onlyRef.MatchString(value) {
			v.fail(key+"."+name, "inline values are rejected; put the value in EMBER_HOME/export.env as NAME=value and write ${env:NAME}")
			continue
		}
		v.value(key+"."+name, value)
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
		value, _ := expand(l.raw, v.lookup)
		if loopback(value) {
			continue
		}
		if token == "" || cert == "" {
			v.fail(l.key, "%s is reachable from other machines, so the gateway needs gateway.token and gateway.tls "+
				"(cert_file, key_file); set them, listen on 127.0.0.1, or set gateway.insecure: true", shown(l.raw, value))
		}
	}
	if status, _ := expand(cfg.Listen.Status, v.lookup); !loopback(status) {
		v.fail("listen.status", "%s is reachable from other machines, and /status has no auth; listen on 127.0.0.1, "+
			"or set gateway.insecure: true", shown(cfg.Listen.Status, status))
	}
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// hostPort returns the host of [IPv6]:port, or of host:port with an IPv4 address, a host name or no host (every
// interface).
func hostPort(addr string) (string, error) {
	if strings.HasPrefix(addr, "[") {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return "", errors.New("bad [IPv6]:port")
		}
		return ap.Addr().String(), nil
	}
	host, port, ok := strings.Cut(addr, ":")
	switch {
	case !ok:
		return "", errors.New("missing port")
	case strings.Contains(port, ":"):
		return "", errors.New("an IPv6 address needs brackets, e.g. [::1]:4318")
	case host != "" && !hostName.MatchString(host):
		return "", fmt.Errorf("bad host %q", host)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return "", fmt.Errorf("bad port %q", port)
	}
	return host, nil
}

// loopback reports whether addr only accepts connections from this machine.
func loopback(addr string) bool {
	host, err := hostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
