package cli

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/doctor"
	"github.com/crucibledx/ember/internal/freeport"
	"github.com/crucibledx/ember/internal/setup"
	"github.com/crucibledx/ember/internal/stack"
)

// doctorEnv is a temp home where setup was applied (at setupNow) for the fake adapter, with free listen addresses, an
// export endpoint and a status endpoint served by the test. Nothing probes the real ports: CheckPort is the fake one.
type doctorEnv struct {
	*testSystem
	home, emberHome               string
	grpc, http, statusAddr, endpt string
	caFile                        string
	// now is the clock doctor runs at; setup ran at setupNow.
	now    time.Time
	mu     sync.Mutex
	status map[string]any
}

func newDoctorEnv(t *testing.T) *doctorEnv {
	t.Helper()
	home := t.TempDir()
	de := &doctorEnv{testSystem: newTestSystem(t, home), home: home, emberHome: filepath.Join(home, ".ember")}
	de.env["FAKE_INSTALLED"] = "1"
	de.LookupEnv = func(key string) (string, bool) { v, ok := de.env[key]; return v, ok }
	de.Dial = (&net.Dialer{}).DialContext
	export := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(export.Close)
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		de.mu.Lock()
		defer de.mu.Unlock()
		_ = json.NewEncoder(w).Encode(de.status)
	}))
	t.Cleanup(status.Close)
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	de.setStatus(map[string]any{
		"version": "test", "mode": "agent", "pid": 4242, "user": me.Username, "uptime_s": 10,
		"hash_key_id": hashKeyIDOfSevens, "hash_key_mismatch": 0, "dropped": []any{},
		"harnesses": []any{map[string]any{"name": "fake", "native_last_seen": "2026-12-01T13:00:00Z"}},
	})
	addrs := freeport.Addrs(t, freeport.CLI, 2)
	de.grpc, de.http, de.statusAddr, de.endpt = addrs[0], addrs[1], strings.TrimPrefix(status.URL, "http://"), export.URL
	de.now = setupNow.Add(time.Hour)
	de.config(t, "")
	de.session(t, 100, 1)
	if res := de.run("--endpoint", de.endpt); res.code != 0 {
		t.Fatalf("setup: exit %d\n%s", res.code, res.stderr)
	}
	return de
}

func (de *doctorEnv) setStatus(fields map[string]any) {
	de.mu.Lock()
	defer de.mu.Unlock()
	if de.status == nil {
		de.status = map[string]any{}
	}
	for k, v := range fields {
		de.status[k] = v
	}
}

func (de *doctorEnv) config(t *testing.T, extra string) {
	t.Helper()
	tls := ""
	if de.caFile != "" {
		tls = fmt.Sprintf(", tls: {ca_file: %q}", de.caFile)
	}
	writeFile(t, filepath.Join(de.emberHome, "config.yaml"), fmt.Sprintf("listen: {grpc: %s, http: %s, status: %s}\nexport: {endpoint: %q%s}\n%s",
		de.grpc, de.http, de.statusAddr, de.endpt, tls, extra))
}

// session writes the fake adapter's one session, started at 12:30, after setup.
func (de *doctorEnv) session(t *testing.T, records, skipped int) {
	t.Helper()
	writeFile(t, filepath.Join(de.home, "session.json"), fmt.Sprintf(
		`{"SessionID":"session-1","StartedAt":"2026-12-01T12:30:00Z","Records":%d,"Skipped":%d}`, records, skipped))
}

func (de *doctorEnv) doctor(args ...string) result {
	sys := de.System
	sys.Now = func() time.Time { return de.now }
	return runEmber(sys, append([]string{"doctor"}, args...)...)
}

// wantLine checks that out has the line of check id with status and every part.
func wantLine(t *testing.T, out string, status doctor.Status, id string, parts ...string) {
	t.Helper()
	prefix := fmt.Sprintf("%-4s %s: ", status, id)
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			mustContain(t, id+" line", line, parts...)
			return
		}
	}
	t.Errorf("no line starting %q in:\n%s", prefix, out)
}

// stackPrograms are the fake local stack's programs, each at bin/<name> in its <name>-9 directory.
var stackPrograms = []string{"prometheus", "tempo", "loki", "grafana"}

// fakeStack makes doctor see a local stack of version 9 programs, whose addresses answer once *running is true.
func (de *doctorEnv) fakeStack() *bool {
	var parts []stack.Part
	for _, name := range stackPrograms {
		parts = append(parts, stack.Part{Component: stack.Component{Name: name, Title: name, Version: "9"},
			Archive: stack.Archive{Exe: "bin/" + name}})
	}
	de.StackParts = func() ([]stack.Part, error) { return parts, nil }
	running := new(bool)
	stackAddrs := []string{"127.0.0.1:13000", "127.0.0.1:19090", "127.0.0.1:13100", "127.0.0.1:13200", "127.0.0.1:14317"}
	de.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch {
		case !slices.Contains(stackAddrs, addr):
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		case *running:
			conn, peer := net.Pipe()
			_ = peer.Close()
			return conn, nil
		}
		return nil, errors.New("connection refused")
	}
	return running
}

func wantCode(t *testing.T, res result, code int) {
	t.Helper()
	if res.code != code {
		t.Errorf("doctor: exit %d, want %d\n%s%s", res.code, code, res.stdout, res.stderr)
	}
}

func TestDoctor(t *testing.T) {
	t.Run("every check ok exits 0", func(t *testing.T) {
		de := newDoctorEnv(t)
		res := de.doctor()
		wantCode(t, res, 0)
		for _, line := range strings.Split(strings.TrimSpace(res.stdout), "\n") {
			if !strings.HasPrefix(line, "ok ") {
				t.Errorf("not ok: %s", line)
			}
		}
		wantLine(t, res.stdout, doctor.OK, "config", "config.yaml is valid (mode agent)")
		wantLine(t, res.stdout, doctor.OK, "agent", "Ember test answers on http://"+de.statusAddr+"/status (pid 4242, mode agent)")
		wantLine(t, res.stdout, doctor.OK, "listen.http", de.http+" is free")
		wantLine(t, res.stdout, doctor.OK, "setup.fake", "setup is applied (1 settings match)")
		wantLine(t, res.stdout, doctor.OK, "setup.droid", "not detected")
		wantLine(t, res.stdout, doctor.OK, "sessions.fake", "1 sessions readable")
		wantLine(t, res.stdout, doctor.OK, "parser.fake", "skipped 1 of 100 records (1.0%)")
		wantLine(t, res.stdout, doctor.OK, "native.fake", "native telemetry last seen at 2026-12-01T13:00:00Z")
		wantLine(t, res.stdout, doctor.OK, "content.fake", "content capture is off (telemetry.content)")
		wantLine(t, res.stdout, doctor.OK, "export", "reachable: "+de.endpt)
		wantLine(t, res.stdout, doctor.OK, "content.ember", "content capture is off")
		wantLine(t, res.stdout, doctor.OK, "attribution", "no attribution files configured")
		wantLine(t, res.stdout, doctor.OK, "stack", "not configured")
	})

	t.Run("an invalid config fails naming the key", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.config(t, "mode: bogus\n")
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "config", `mode: "bogus" is not one of agent, gateway`, "Fix: fix each key named in")
		wantLine(t, res.stdout, doctor.OK, "sessions.fake", "1 sessions readable")
		mustContain(t, "stderr", res.stderr, "doctor found 1 failing checks")
	})

	t.Run("a missing config fails", func(t *testing.T) {
		de := newDoctorEnv(t)
		if err := os.Remove(filepath.Join(de.emberHome, "config.yaml")); err != nil {
			t.Fatal(err)
		}
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "config", "config.yaml does not exist", "Fix: run ember setup")
	})

	t.Run("an agent that does not answer fails", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.statusAddr = freeAddr(t)
		de.config(t, "")
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "agent", "nothing answers on http://"+de.statusAddr+"/status", "Fix: start Ember: ember up")
		wantLine(t, res.stdout, doctor.Warn, "native.fake", "1 sessions started since setup", "Fix: start Ember: ember up")

		de = newDoctorEnv(t)
		de.setStatus(map[string]any{"user": ""})
		wantLine(t, de.doctor().stdout, doctor.Fail, "agent", "something answers on http://"+de.statusAddr+"/status, but it is not Ember",
			"Fix: stop the program answering there")
	})

	t.Run("ports held by another user's Ember fail", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.taken = true
		de.setStatus(map[string]any{"user": "someone-else"})
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "agent", `runs as user "someone-else" (pid 4242), not as you`)
		for _, key := range []string{"grpc", "http", "status"} {
			wantLine(t, res.stdout, doctor.Fail, "listen."+key, `held by the Ember of user "someone-else" (pid 4242)`,
				"Fix: ask that user to stop it, or set listen."+key)
		}
		if strings.Contains(res.stdout, " dropped: ") {
			t.Errorf("another user's Ember's dropped keys shown:\n%s", res.stdout)
		}
	})

	t.Run("ports held by this user's Ember are ok; by another process, or unusable, fail", func(t *testing.T) {
		de := newDoctorEnv(t)
		var owners []setup.PortOwner
		de.CheckPort = func(addr string, owner setup.PortOwner) error {
			owners = append(owners, owner)
			if owner.StatusAddr == "" {
				return portInUse(addr + " is in use by another process")
			}
			return nil
		}
		wantLine(t, de.doctor().stdout, doctor.OK, "listen.http", de.http+" is held by your Ember (pid 4242)")
		if o := owners[len(owners)-1]; o.StatusAddr != de.statusAddr || !o.Since.Equal(setupNow) {
			t.Errorf("owner %+v, want status %s since %s", o, de.statusAddr, setupNow)
		}
		// A later setup that kept listen.http leaves the Ember started after the first one as the owner.
		de.Now = func() time.Time { return setupNow.Add(30 * time.Minute) }
		if res := de.run("--profile"); res.code != 0 {
			t.Fatalf("setup --profile: exit %d\n%s", res.code, res.stderr)
		}
		wantLine(t, de.doctor().stdout, doctor.OK, "listen.http", de.http+" is held by your Ember (pid 4242)")
		if o := owners[len(owners)-1]; !o.Since.Equal(setupNow) {
			t.Errorf("owner after a later setup %+v, want since %s", o, setupNow)
		}
		de.CheckPort = func(addr string, _ setup.PortOwner) error { return portInUse(addr + " is in use by another process") }
		wantLine(t, de.doctor().stdout, doctor.Fail, "listen.grpc", de.grpc+" is in use by another process", "Fix: stop the process holding it")
		de.CheckPort = func(addr string, _ setup.PortOwner) error {
			return errors.New("cannot listen on " + addr + ": can't assign requested address")
		}
		wantLine(t, de.doctor().stdout, doctor.Fail, "listen.grpc", "can't assign requested address", "Fix: set listen.grpc in config.yaml")
		de.CheckPort = func(addr string, _ setup.PortOwner) error { return portInUse(addr + " is in use by another process") }
		de.statusAddr = freeAddr(t)
		de.config(t, "")
		wantLine(t, de.doctor().stdout, doctor.Fail, "listen.grpc", de.grpc+" is in use by another process", "Fix: stop the process holding it")
	})

	t.Run("setup values that differ fail, setup never applied warns", func(t *testing.T) {
		de := newDoctorEnv(t)
		if res := de.run("--factory-app"); res.code != 0 {
			t.Fatalf("setup --factory-app: exit %d\n%s", res.code, res.stderr)
		}
		daemonEnv := filepath.Join(de.home, ".fake", "daemon.env")
		writeFile(t, daemonEnv, "FAKE_OTEL_ENDPOINT=http://elsewhere\n")
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "setup.fake", fmt.Sprintf(`FAKE_OTEL_ENDPOINT in %s is "http://elsewhere" (want "http://%s")`, daemonEnv, de.http),
			"Fix: rerun ember setup")
		for value, shown := range map[string]string{
			"http://user:s3cret@elsewhere/?token=tok3n": `"http://elsewhere/"`,
			"http://elsewhere/#tok3n":                   `"http://elsewhere/"`,
			"user:s3cret@elsewhere":                     `"(an endpoint that is not a URL)"`,
			"http://user:s3cret@[elsewhere":             `"(an endpoint that is not a URL)"`,
		} {
			writeFile(t, daemonEnv, "FAKE_OTEL_ENDPOINT="+value+"\n")
			res = de.doctor()
			wantLine(t, res.stdout, doctor.Fail, "setup.fake", fmt.Sprintf(`FAKE_OTEL_ENDPOINT in %s is %s`, daemonEnv, shown))
			if strings.Contains(res.stdout, "s3cret") || strings.Contains(res.stdout, "tok3n") {
				t.Errorf("%s: doctor printed the credentials of a setting:\n%s", value, res.stdout)
			}
		}
		if err := os.Remove(filepath.Join(de.emberHome, "env.sh")); err != nil {
			t.Fatal(err)
		}
		// A value another tool wrote still fails: rerunning setup without --force stops at it.
		wantLine(t, de.doctor().stdout, doctor.Fail, "setup.fake", "FAKE_OTEL_ENDPOINT is not set in", "Fix: rerun ember setup (with --force")
		writeFile(t, daemonEnv, "")
		res = de.doctor()
		wantLine(t, res.stdout, doctor.Warn, "setup.fake", "setup is not applied: none of its 2 settings is in place",
			"Fix: run ember setup --harness fake")
		wantLine(t, res.stdout, doctor.OK, "native.fake", "setup is not applied to it")

		manifests, err := filepath.Glob(filepath.Join(de.emberHome, "backups", "*", "manifest.json"))
		if err != nil || len(manifests) == 0 {
			t.Fatalf("no backup manifest: %v", err)
		}
		writeFile(t, manifests[0], "{}")
		wantLine(t, de.doctor().stdout, doctor.Fail, "setup.fake", "not a version", "Fix: fix or remove the backup named above")
	})

	t.Run("an unreadable export.env fails the config check", func(t *testing.T) {
		de := newDoctorEnv(t)
		exportEnv := filepath.Join(de.emberHome, "export.env")
		if err := os.Remove(exportEnv); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(exportEnv, 0o700); err != nil {
			t.Fatal(err)
		}
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "config", "cannot read "+exportEnv, "Fix: make it readable by this user")
	})

	t.Run("unreadable session files fail", func(t *testing.T) {
		de := newDoctorEnv(t)
		session := filepath.Join(de.home, "session.json")
		if err := os.Remove(session); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(session, 0o700); err != nil {
			t.Fatal(err)
		}
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "sessions.fake", "cannot read 1 of 1 sessions", "Fix: make the session files readable")
	})

	t.Run("parser skipping over 5% warns naming the harness version", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.session(t, 100, 6)
		res := de.doctor()
		wantCode(t, res, 0)
		wantLine(t, res.stdout, doctor.Warn, "parser.fake", "skipped 6 of 100 records (6.0%) in sessions of fake 1.0.0",
			"Fix: update Ember, or report fake 1.0.0")
		de.session(t, 100, 5)
		wantLine(t, de.doctor().stdout, doctor.OK, "parser.fake", "skipped 5 of 100 records (5.0%)")
	})

	t.Run("a session after setup without native telemetry warns, naming the missing step", func(t *testing.T) {
		envSh := "HOME/.ember/env.sh"
		for _, c := range []struct {
			name, env  string
			factoryApp bool
			fix        string
		}{
			{"shell environment not loaded", "", false, "Fix: run . '" + envSh + "' in the shell that starts it, or rerun ember setup --profile; " +
				"rerun ember setup --factory-app, then restart the fake daemon"},
			{"factory app not set up", "ours", false, "Fix: rerun ember setup --factory-app, then restart the fake daemon"},
			{"harness not restarted", "ours", true, "Fix: restart fake, and any app or daemon that starts it, so it reads Ember's settings"},
			{"an override", "http://managed.example", true, "Fix: remove the setting that gives FAKE_OTEL_ENDPOINT another value"},
		} {
			t.Run(c.name, func(t *testing.T) {
				de := newDoctorEnv(t)
				if c.factoryApp {
					if res := de.run("--factory-app"); res.code != 0 {
						t.Fatalf("setup --factory-app: exit %d\n%s", res.code, res.stderr)
					}
				}
				switch c.env {
				case "ours":
					de.env["FAKE_OTEL_ENDPOINT"] = "http://" + de.http
				case "":
				default:
					de.env["FAKE_OTEL_ENDPOINT"] = c.env
				}
				de.setStatus(map[string]any{"harnesses": []any{}})
				res := de.doctor()
				wantCode(t, res, 0)
				wantLine(t, normalize(res.stdout, de.home), doctor.Warn, "native.fake",
					"no native telemetry since the session started at 2026-12-01T12:30:00Z (setup was applied at 2026-12-01T12:00:00Z)", c.fix)
			})
		}
	})

	t.Run("a session younger than sessions.native_grace is not counted yet", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.setStatus(map[string]any{"harnesses": []any{}})
		de.now = time.Date(2026, 12, 1, 12, 31, 0, 0, time.UTC)
		wantLine(t, de.doctor().stdout, doctor.OK, "native.fake", "other than in the last 2m0s (sessions.native_grace)")
		de.now = de.now.Add(2 * time.Minute)
		wantLine(t, de.doctor().stdout, doctor.Warn, "native.fake", "no native telemetry since the session started at 2026-12-01T12:30:00Z")
	})

	t.Run("content capture on warns", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.config(t, "privacy: {content: true}\n")
		writeFile(t, filepath.Join(de.home, ".fake", "settings.json"), `{"telemetry":{"content":true}}`)
		res := de.doctor()
		wantCode(t, res, 0)
		wantLine(t, res.stdout, doctor.Warn, "content.ember", "privacy.content is true", "Fix: set privacy.content: false")
		wantLine(t, res.stdout, doctor.Warn, "content.fake", `content capture may be on: telemetry.content in`, `is "true" (want "false")`)

		settings := filepath.Join(de.home, ".fake", "settings.json")
		if err := os.Remove(settings); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(settings, 0o700); err != nil {
			t.Fatal(err)
		}
		wantLine(t, de.doctor().stdout, doctor.Fail, "content.fake", "cannot read its settings", "Fix: make the file readable")
	})

	t.Run("a session with only unreadable records counts toward the parser share", func(t *testing.T) {
		de := newDoctorEnv(t)
		writeFile(t, filepath.Join(de.home, ".factory", "sessions", "project", "s.jsonl"), "not json\nnot json either\n")
		wantLine(t, de.doctor().stdout, doctor.Warn, "parser.droid", "skipped 2 of 2 records (100.0%)")
	})

	t.Run("an override in a shell profile is named where it is set, without its value", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.env["FAKE_OTEL_ENDPOINT"] = "http://" + de.http
		zshrc := filepath.Join(de.home, ".zshrc")
		writeFile(t, zshrc, "export FAKE_OTEL_ENDPOINT=http://managed.example\n")
		de.setStatus(map[string]any{"harnesses": []any{}})
		res := de.doctor()
		wantLine(t, res.stdout, doctor.Warn, "native.fake", "Fix: remove the setting that gives FAKE_OTEL_ENDPOINT another value ("+zshrc+")")
		if strings.Contains(res.stdout, "managed.example") {
			t.Errorf("doctor printed the overriding value:\n%s", res.stdout)
		}
	})

	t.Run("export dials each signal's endpoint, not a shared one every signal overrides", func(t *testing.T) {
		de := newDoctorEnv(t)
		closed := "http://" + freeAddr(t)
		writeFile(t, filepath.Join(de.emberHome, "config.yaml"), fmt.Sprintf("listen: {grpc: %s, http: %s, status: %s}\n"+
			"export: {endpoint: %q, traces: {endpoint: %[5]q}, metrics: {endpoint: %[5]q}, logs: {endpoint: %[5]q}}\n",
			de.grpc, de.http, de.statusAddr, closed, de.endpt))
		res := de.doctor()
		wantLine(t, res.stdout, doctor.OK, "export", "reachable: "+de.endpt)
		if strings.Contains(res.stdout, closed) {
			t.Errorf("doctor dialed the overridden shared endpoint:\n%s", res.stdout)
		}
	})

	t.Run("an unreachable export endpoint fails; https checks the certificate", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.endpt = "http://" + freeAddr(t)
		de.config(t, "")
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "export", "cannot reach "+de.endpt, "Fix: check export.endpoint")

		tlsServer := httptest.NewUnstartedServer(http.NotFoundHandler())
		tlsServer.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake is expected
		tlsServer.StartTLS()
		t.Cleanup(tlsServer.Close)
		de.endpt = tlsServer.URL
		de.config(t, "")
		wantLine(t, de.doctor().stdout, doctor.Fail, "export", "cannot reach "+tlsServer.URL, "certificate")
		de.caFile = filepath.Join(de.home, "ca.pem")
		writeFile(t, de.caFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw})))
		de.config(t, "")
		wantLine(t, de.doctor().stdout, doctor.OK, "export", "reachable: "+tlsServer.URL)
	})

	t.Run("export endpoints are shown without credentials or expanded values", func(t *testing.T) {
		de := newDoctorEnv(t)
		host, closed := strings.TrimPrefix(de.endpt, "http://"), freeAddr(t)
		de.env["EMBER_TEST_ENDPOINT"] = "http://" + host + "/v1/s3cret-path"
		for _, c := range []struct {
			endpoint, shown string
			status          doctor.Status
		}{
			{"http://user:s3cret@" + closed + "/?token=tok3n", "cannot reach http://" + closed + "/ (", doctor.Fail},
			{"http://user:s3cret@" + host + "/?token=tok3n", "reachable: http://" + host + "/", doctor.OK},
			{"${env:EMBER_TEST_ENDPOINT}", `reachable: "${env:EMBER_TEST_ENDPOINT}" (expanded)`, doctor.OK},
		} {
			de.endpt = c.endpoint
			de.config(t, "")
			res, asJSON := de.doctor(), de.doctor("--json")
			wantLine(t, res.stdout, c.status, "export", c.shown)
			for _, secret := range []string{"s3cret", "tok3n"} {
				if strings.Contains(res.stdout+res.stderr+asJSON.stdout, secret) {
					t.Errorf("%s: doctor printed %q:\n%s\n%s", c.endpoint, secret, res.stdout, asJSON.stdout)
				}
			}
		}
	})

	t.Run("unreadable attribution files fail", func(t *testing.T) {
		de := newDoctorEnv(t)
		ledger := filepath.Join(de.home, "ledger.jsonl")
		de.config(t, fmt.Sprintf("attribution: {files: [{path: %q, format: ledger}]}\n", ledger))
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "attribution", "cannot read", "ledger.jsonl", "Fix: fix the path in attribution.files")
		writeFile(t, ledger, "")
		wantLine(t, de.doctor().stdout, doctor.OK, "attribution", "1 attribution files readable")
		writeFile(t, ledger, "not json\n"+`{"at":"2026-01-02T03:04:05Z","event":"agent","user":"U1","agent":"s-1"}`+"\n")
		de.config(t, "attribution: {files: [{path: ~/ledger.jsonl, format: ledger}]}\n")
		wantLine(t, de.doctor().stdout, doctor.Warn, "attribution", "bad lines skipped: 1 in", "ledger.jsonl", "Fix: fix or remove")
	})

	t.Run("a configured stack that is not installed or not running fails", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.config(t, "stack: true\n")
		running := de.fakeStack()
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "stack.binaries", filepath.Join(de.emberHome, "stack")+" lacks prometheus 9, tempo 9, loki 9, grafana 9",
			"Fix: install the local stack: run ember up")
		wantLine(t, res.stdout, doctor.Fail, "stack.running", "nothing answers for grafana on 127.0.0.1:13000", "Fix: start the local stack")
		*running = true
		wantLine(t, de.doctor().stdout, doctor.OK, "stack.running", "the local stack answers")
	})

	t.Run("a configured stack on Windows warns that it is not supported", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.config(t, "stack: true\n")
		de.fakeStack()
		de.OS = "windows"
		res := de.doctor()
		wantLine(t, res.stdout, doctor.Warn, "stack", "the local stack is not supported on Windows, so Ember runs without it",
			"Fix: rerun ember setup --endpoint URL")
		for _, id := range []string{"stack.binaries", "stack.running"} {
			if strings.Contains(res.stdout, " "+id+": ") {
				t.Errorf("doctor on Windows checked %s:\n%s", id, res.stdout)
			}
		}
	})

	t.Run("a platform without stack archives fails", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.config(t, "stack: true\n")
		de.fakeStack()
		de.StackParts = func() ([]stack.Part, error) {
			return stack.Parts(stack.Pinned(), "linux", "riscv64")
		}
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "stack.binaries", "the local stack has no Prometheus for linux/riscv64",
			"Fix: rerun ember setup --endpoint URL")
		_, line, _ := strings.Cut(res.stdout, "fail stack.binaries: ")
		line, _, _ = strings.Cut(line, "\n")
		if n := strings.Count(strings.ToLower(line), "rerun ember setup --endpoint url"); n != 1 {
			t.Errorf("stack.binaries gives the --endpoint advice %d times, want once: %s", n, line)
		}
	})

	t.Run("a gateway with hash_key_mismatch above 0 fails; gateway.insecure warns", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.config(t, "mode: gateway\ngateway: {insecure: true}\n")
		de.setStatus(map[string]any{"mode": "gateway", "hash_key_mismatch": 3})
		res := de.doctor()
		wantCode(t, res, 1)
		wantLine(t, res.stdout, doctor.Fail, "gateway.hash_key", "3 batches arrived with a hash key id other than this gateway's "+hashKeyIDOfSevens,
			"Fix: copy EMBER_HASH_KEY")
		wantLine(t, res.stdout, doctor.Warn, "gateway.insecure", "gateway.insecure is true", "Fix: set gateway.token and gateway.tls")
		de.setStatus(map[string]any{"hash_key_mismatch": 0})
		wantLine(t, de.doctor().stdout, doctor.OK, "gateway.hash_key", "every batch carried this gateway's hash key id")
	})

	t.Run("shows the hash key id and dropped keys with counts, never the key or values", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.setStatus(map[string]any{"dropped": []any{map[string]any{"key": "user.email", "count": 3}}})
		res := de.doctor()
		wantLine(t, res.stdout, doctor.OK, "hash_key", "hash key id "+hashKeyIDOfSevens)
		wantLine(t, res.stdout, doctor.OK, "dropped", "dropped attribute keys: user.email (3)")
		if key := strings.Repeat("07", 32); strings.Contains(res.stdout, key) {
			t.Errorf("doctor printed the hash key:\n%s", res.stdout)
		}
		de.setStatus(map[string]any{"hash_key_id": "deadbeef"})
		wantLine(t, de.doctor().stdout, doctor.Warn, "hash_key", "the running Ember hashes with key id deadbeef", "Fix: restart Ember")
	})

	t.Run("--json prints the checks with id, status, message and fix", func(t *testing.T) {
		de := newDoctorEnv(t)
		de.statusAddr = freeAddr(t)
		de.config(t, "")
		res := de.doctor("--json")
		wantCode(t, res, 1)
		var out map[string][]map[string]any
		if err := json.Unmarshal([]byte(res.stdout), &out); err != nil || len(out) != 1 || len(out["checks"]) == 0 {
			t.Fatalf("--json: %v\n%s", err, res.stdout)
		}
		for _, c := range out["checks"] {
			keys := slices.Sorted(func(yield func(string) bool) {
				for k := range c {
					if !yield(k) {
						return
					}
				}
			})
			if !slices.Equal(keys, []string{"fix", "id", "message", "status"}) {
				t.Errorf("check keys %v, want id, status, message, fix", keys)
			}
		}
		if c := out["checks"][1]; c["id"] != "agent" || c["status"] != "fail" || c["fix"] != "start Ember: ember up" {
			t.Errorf("second check = %v, want the failing agent check", c)
		}
	})
}
