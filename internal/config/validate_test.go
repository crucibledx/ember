package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func lookupOf(env map[string]string) Lookup {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

func validConfig() Config {
	cfg := Default()
	cfg.Export.Endpoint = "https://otlp.example.com"
	return cfg
}

func TestValidate(t *testing.T) {
	env := map[string]string{HashKeyVar: "k", "EMBER_EXPORT_AUTH": "Bearer x", "EMBER_ENDPOINT": "https://env.example.com"}
	empty := map[string]string{}
	tests := []struct {
		name   string
		edit   func(*Config)
		env    map[string]string
		errors []string // each a substring naming the key and the fix; none means valid
	}{
		{name: "defaults with an endpoint and a hash key are valid", edit: func(*Config) {}},
		{
			name:   "a poll longer than the dashboards follow is rejected",
			edit:   func(c *Config) { c.Sessions.Poll = MaxPoll + time.Second },
			errors: []string{"sessions.poll: must be at most 30m0s, e.g. 5s"},
		},
		{name: "the longest poll is valid", edit: func(c *Config) { c.Sessions.Poll = MaxPoll }},
		{
			name:   "missing endpoint names the key and setup",
			edit:   func(c *Config) { c.Export.Endpoint = "" },
			errors: []string{"export.endpoint: required; run ember setup --endpoint URL"},
		},
		{
			name:   "bad endpoint gives an example",
			edit:   func(c *Config) { c.Export.Endpoint = "otlp.example.com" },
			errors: []string{`export.endpoint: "otlp.example.com" is not an http(s) URL with a host, e.g. https://otlp.example.com`},
		},
		{
			name: "every bad key is reported at once",
			edit: func(c *Config) {
				c.Mode, c.Export.Protocol, c.Export.Compression = "proxy", "thrift", "zstd"
				c.Listen.HTTP, c.Sessions.Poll, c.Sessions.NativeGrace = "4318", 0, -1
				c.Export.Logs.Protocol, c.Export.Metrics.Endpoint = "udp", "ftp://x"
				c.Privacy.HumanIdentity = "maybe"
				c.WorkID.BranchPatterns = []BranchPattern{{Match: "(", ID: ""}}
				c.Attribution.Files = []AttributionFile{{Path: "", Format: "csv"}, {Path: "ledger.jsonl", Format: "ledger"}, {Path: "~/ok.jsonl", Format: "ember"}}
			},
			errors: []string{
				`mode: "proxy" is not one of agent, gateway`, `export.protocol: "thrift" is not one of http/protobuf, grpc`,
				`export.compression: "zstd" is not one of gzip, none`, `listen.http: "4318" is not host:port`,
				"sessions.poll: must be greater than zero", "sessions.native_grace: must not be negative",
				`export.logs.protocol: "udp"`, `export.metrics.endpoint: "ftp://x" is not an http(s) URL`,
				`privacy.human_identity: "maybe" is not one of hash, plain, off`,
				"work_id.branch_patterns[0].match: not a regular expression", "work_id.branch_patterns[0].id: required",
				"attribution.files[0].path: required", `attribution.files[0].format: "csv" is not one of ember, ledger`,
				`attribution.files[1].path: "ledger.jsonl" is not an absolute path or one starting with ~/`,
			},
		},
		{
			name: "inline header secrets are rejected, shared and per signal",
			edit: func(c *Config) {
				c.Export.Headers = map[string]string{"Authorization": "Bearer abc"}
				c.Export.Traces.Headers = &map[string]string{"X-Key": "abc${env:EMBER_EXPORT_AUTH}"}
			},
			errors: []string{"export.headers.Authorization: inline values are rejected; put the value in EMBER_HOME/export.env", "export.traces.headers.X-Key: inline values are rejected"},
		},
		{
			name: "header references and an empty per-signal map are valid",
			edit: func(c *Config) {
				c.Export.Headers = map[string]string{"Authorization": "${env:EMBER_EXPORT_AUTH}"}
				c.Export.Metrics.Headers = &map[string]string{}
			},
		},
		{
			name:   "an unset header reference names the variable and export.env",
			edit:   func(c *Config) { c.Export.Headers = map[string]string{"Authorization": "${env:EMBER_MISSING}"} },
			errors: []string{"export.headers.Authorization: ${env:EMBER_MISSING} is not set; set it, or add EMBER_MISSING=<value> to EMBER_HOME/export.env"},
		},
		{
			name: "references are expanded before checking",
			edit: func(c *Config) {
				c.Export.Endpoint = "${env:EMBER_ENDPOINT}"
				c.Export.Traces.Endpoint = "${env:EMBER_UNSET:-http://127.0.0.1:4317}"
			},
		},
		{
			name:   "an expanded value is checked, and named by its reference",
			edit:   func(c *Config) { c.Export.Endpoint = "${env:EMBER_EXPORT_AUTH}" },
			errors: []string{`export.endpoint: "${env:EMBER_EXPORT_AUTH}" (expanded) is not an http(s) URL`},
		},
		{
			name:   "a written URL is shown without its credentials",
			edit:   func(c *Config) { c.Export.Endpoint = "ftp://user:s3cret@otlp.example.com/?token=s3cret" },
			errors: []string{`export.endpoint: "ftp://otlp.example.com/" is not an http(s) URL`},
		},
		{
			name: "a URL that does not parse, or parses as opaque, is not shown at all",
			edit: func(c *Config) {
				c.Export.Endpoint = "https://user:s3cret@otlp example.com/"
				c.Export.Traces.Endpoint = "http://user:s3cret%zz@host/"
				c.Export.Logs.Endpoint = "user:s3cret@otlp.example.com:4318"
			},
			errors: []string{
				"export.endpoint: is not an http(s) URL with a host", "export.traces.endpoint: is not an http(s) URL with a host",
				"export.logs.endpoint: is not an http(s) URL with a host",
			},
		},
		{
			name:   "an unset endpoint reference is one error",
			edit:   func(c *Config) { c.Export.Endpoint = "${env:EMBER_MISSING}" },
			errors: []string{"export.endpoint: ${env:EMBER_MISSING} is not set"},
		},
		{
			name: "keys that decide what is rendered take no reference",
			edit: func(c *Config) { c.Mode, c.Privacy.HumanIdentity = "${env:EMBER_MODE}", "${env:EMBER_IDENTITY}" },
			env:  map[string]string{HashKeyVar: "k", "EMBER_MODE": "gateway", "EMBER_IDENTITY": "hash"},
			errors: []string{
				`mode: "${env:EMBER_MODE}" is a reference; write one of agent, gateway here`,
				`privacy.human_identity: "${env:EMBER_IDENTITY}" is a reference; write one of hash, plain, off here`,
			},
		},
		{
			name: "a header takes only the plain env form",
			edit: func(c *Config) {
				c.Export.Headers = map[string]string{"A": "${EMBER_EXPORT_AUTH}", "B": "${env:EMBER_EXPORT_AUTH:-x}"}
			},
			errors: []string{
				"export.headers.A: write ${env:EMBER_EXPORT_AUTH}; header values take only that form",
				"export.headers.B: write ${env:EMBER_EXPORT_AUTH}; a header reference takes no default",
			},
		},
		{
			name: "listen addresses take a host and a port",
			edit: func(c *Config) {
				c.Listen.GRPC, c.Listen.HTTP, c.Listen.Status = "foo bar:4317", "a:b:4318", "[::1:4319"
				c.Export.Endpoint = "https://otlp.example.com"
			},
			errors: []string{`listen.grpc: "foo bar:4317" is not host:port (bad host`, `listen.http: "a:b:4318" is not host:port (an IPv6 address needs brackets`, `listen.status: "[::1:4319" is not host:port`},
		},
		{name: "IPv6, host names and every interface are addresses", edit: func(c *Config) {
			c.Listen.GRPC, c.Listen.HTTP, c.Listen.Status = "[::1]:4317", "localhost:4318", ":4319"
		}},
		{name: "host names may end in a dot and hold underscores", edit: func(c *Config) {
			c.Listen.GRPC, c.Listen.HTTP, c.Listen.Status = "otlp_collector:4317", "host.example.com.:4318", "localhost.:4319"
		}},
		{name: "a signed port is not a port", edit: func(c *Config) { c.Listen.HTTP = "h:+80" }, errors: []string{`listen.http: "h:+80" is not host:port (bad port)`}},
		{
			name: "a listen reference's expanded host or port is never shown",
			edit: func(c *Config) { c.Listen.HTTP, c.Listen.GRPC = "${env:EMBER_LISTEN}", "127.0.0.1:${env:EMBER_PORT}" },
			env:  map[string]string{HashKeyVar: "k", "EMBER_LISTEN": "Bearer s3cret:4318", "EMBER_PORT": "s3cret"},
			errors: []string{
				`listen.http: "${env:EMBER_LISTEN}" (expanded) is not host:port (bad host)`,
				`listen.grpc: "127.0.0.1:${env:EMBER_PORT}" (expanded) is not host:port (bad port)`,
			},
		},
		{name: "grpc endpoints are host:port behind http(s)://", edit: func(c *Config) {
			c.Export.Endpoint, c.Export.Protocol = "https://otlp.example.com:4317", ProtocolGRPC
			c.Export.Traces = Signal{Endpoint: "http://[::1]:4317"}
		}},
		{
			name: "a credentialed grpc endpoint reference is refused by name",
			edit: func(c *Config) { c.Export.Endpoint, c.Export.Protocol = "${env:EMBER_GRPC_ENDPOINT}", ProtocolGRPC },
			env:  map[string]string{HashKeyVar: "k", "EMBER_GRPC_ENDPOINT": "https://user:s3cret@otlp.example.com:4317"},
			errors: []string{
				`export.endpoint: "${env:EMBER_GRPC_ENDPOINT}" (expanded) is not host:port for grpc; write http(s)://host:port`,
			},
		},
		{
			name:   "a grpc endpoint needs a port",
			edit:   func(c *Config) { c.Export.Protocol = ProtocolGRPC },
			errors: []string{`export.endpoint: "https://otlp.example.com" is not host:port for grpc`},
		},
		{
			name: "each signal's effective grpc endpoint is checked, written credentials dropped",
			edit: func(c *Config) {
				c.Export.Traces = Signal{Endpoint: "http://user:s3cret@127.0.0.1:4317/v1?k=s3cret", Protocol: ProtocolGRPC}
				c.Export.Logs.Protocol = ProtocolGRPC
			},
			errors: []string{
				`export.traces.endpoint: "http://127.0.0.1:4317/v1" is not host:port for grpc`,
				`export.endpoint: "https://otlp.example.com" is not host:port for grpc`,
			},
		},
		{
			name:   "hash identities need a hash key",
			edit:   func(*Config) {},
			env:    empty,
			errors: []string{"privacy.human_identity: hash needs EMBER_HASH_KEY; run ember setup"},
		},
		{name: "no hash key is needed with human_identity off", edit: func(c *Config) { c.Privacy.HumanIdentity = "off" }, env: empty},
		{name: "a problems file under home or absolute is valid", edit: func(c *Config) { c.Problems.File = "~/.workstream/problems.jsonl" }},
		{
			name:   "a relative problems file names the key",
			edit:   func(c *Config) { c.Problems.File = "problems.jsonl" },
			errors: []string{`problems.file: "problems.jsonl" is not an absolute path or one starting with ~/`},
		},
		{
			name: "a problems file reference is checked expanded, and named by its reference",
			edit: func(c *Config) { c.Problems.File = "${env:EMBER_PROBLEMS}" },
			env:  map[string]string{HashKeyVar: "k", "EMBER_PROBLEMS": filepath.Join(t.TempDir(), "problems.jsonl")},
		},
		{
			name:   "a problems file reference to a relative path is refused by name",
			edit:   func(c *Config) { c.Problems.File = "${env:EMBER_PROBLEMS}" },
			env:    map[string]string{HashKeyVar: "k", "EMBER_PROBLEMS": "s3cret/problems.jsonl"},
			errors: []string{`problems.file: "${env:EMBER_PROBLEMS}" (expanded) is not an absolute path`},
		},
		{
			name:   "an unset problems file reference names the variable",
			edit:   func(c *Config) { c.Problems.File = "${env:EMBER_PROBLEMS}" },
			errors: []string{"problems.file: ${env:EMBER_PROBLEMS} is not set"},
		},
	}
	tests = append(tests, gatewayCases()...)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.edit(&cfg)
			lookup := env
			if tc.env != nil {
				lookup = tc.env
			}
			err := Validate(cfg, lookupOf(lookup))
			if err != nil && (strings.Contains(err.Error(), "Bearer x") || strings.Contains(err.Error(), "s3cret")) {
				t.Errorf("an error shows a secret:\n%v", err)
			}
			if len(tc.errors) == 0 {
				if err != nil {
					t.Fatalf("want valid, got:\n%v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want errors %q, got none", tc.errors)
			}
			for _, want := range tc.errors {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error lacks %q:\n%v", want, err)
				}
			}
			if got, want := strings.Count(err.Error(), "\n")+1, len(tc.errors); got != want {
				t.Errorf("%d errors, want %d:\n%v", got, want, err)
			}
		})
	}
}

func gatewayCases() []struct {
	name   string
	edit   func(*Config)
	env    map[string]string
	errors []string
} {
	open := func(c *Config) { c.Mode = ModeGateway; c.Listen.GRPC, c.Listen.HTTP = "0.0.0.0:4317", ":4318" }
	tls := GatewayTLS{CertFile: "/etc/ember/cert.pem", KeyFile: "/etc/ember/key.pem"}
	withToken := map[string]string{HashKeyVar: "k", "EMBER_GATEWAY_TOKEN": "t"}
	return []struct {
		name   string
		edit   func(*Config)
		env    map[string]string
		errors []string
	}{
		{name: "a loopback gateway needs no token or TLS", edit: func(c *Config) { c.Mode = ModeGateway }},
		{
			name: "a gateway beyond loopback without token and TLS refuses to start",
			edit: open,
			errors: []string{
				`listen.grpc: "0.0.0.0:4317" is reachable from other machines, so the gateway needs gateway.token and gateway.tls`,
				`listen.http: ":4318" is reachable from other machines`,
			},
		},
		{
			name:   "a token without TLS is not enough",
			edit:   open,
			env:    withToken,
			errors: []string{`listen.grpc: "0.0.0.0:4317" is reachable`, `listen.http: ":4318" is reachable`},
		},
		{
			name:   "TLS without a token is not enough",
			edit:   func(c *Config) { open(c); c.Gateway.TLS = tls },
			errors: []string{`listen.grpc: "0.0.0.0:4317" is reachable`, `listen.http: ":4318" is reachable`},
		},
		{
			name:   "an open status endpoint is refused, since it has no auth",
			edit:   func(c *Config) { open(c); c.Gateway.TLS = tls; c.Listen.Status = "0.0.0.0:4319" },
			env:    withToken,
			errors: []string{`listen.status: "0.0.0.0:4319" is reachable from other machines, and /status has no auth`},
		},
		{
			name: "IPv6 and named loopback gateways need no token or TLS",
			edit: func(c *Config) {
				c.Mode = ModeGateway
				c.Listen.GRPC, c.Listen.HTTP, c.Listen.Status = "[::1]:4317", "localhost:4318", "[::1]:4319"
			},
		},
		{name: "token and TLS are enough", edit: func(c *Config) { open(c); c.Gateway.TLS = tls }, env: withToken},
		{name: "insecure opts out", edit: func(c *Config) { open(c); c.Gateway.Insecure = true }},
		{
			name: "an unset listen reference is reported once, not also as reachable",
			edit: func(c *Config) {
				c.Mode = ModeGateway
				c.Listen.GRPC, c.Listen.Status = "${env:EMBER_GRPC}", "${env:EMBER_STATUS}"
			},
			errors: []string{"listen.grpc: ${env:EMBER_GRPC} is not set", "listen.status: ${env:EMBER_STATUS} is not set"},
		},
		{
			name: "a trailing-dot localhost gateway is loopback",
			edit: func(c *Config) {
				c.Mode = ModeGateway
				c.Listen.GRPC, c.Listen.HTTP = "localhost.:4317", "localhost.:4318"
			},
		},
		{
			name:   "half a TLS pair is named",
			edit:   func(c *Config) { c.Mode = ModeGateway; c.Gateway.TLS.CertFile = tls.CertFile },
			errors: []string{"gateway.tls: set both cert_file and key_file"},
		},
	}
}

// Callers act on a problem's key without parsing its message, which stays the one Validate's error shows.
func TestKeyErrors(t *testing.T) {
	cfg := validConfig()
	cfg.Mode, cfg.Export.Protocol = "proxy", "thrift"
	err := Validate(cfg, lookupOf(map[string]string{HashKeyVar: "k"}))
	got := KeyErrors(err)
	var keys, messages []string
	for _, e := range got {
		keys, messages = append(keys, e.Key), append(messages, e.Error())
	}
	if want := []string{"mode", "export.protocol"}; !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	if joined := strings.Join(messages, "\n"); joined != err.Error() {
		t.Errorf("messages = %q, want Validate's %q", joined, err.Error())
	}
	if got := KeyErrors(Validate(validConfig(), lookupOf(map[string]string{HashKeyVar: "k"}))); got != nil {
		t.Errorf("KeyErrors of a valid config = %v, want none", got)
	}
}
