package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

// emberProcess is this test binary running as `ember run` (realRunEnv) with its own HOME; the test's cleanup stops it.
type emberProcess struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	stderr bytes.Buffer
	exited chan struct{}
}

func (p *emberProcess) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.Write(b)
}

func (p *emberProcess) Stderr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.String()
}

// startEmber runs `ember run` with home as HOME and EMBER_HOME/config.yaml as config, and waits until it is ready.
func startEmber(t *testing.T, home, config string, env ...string) *emberProcess {
	t.Helper()
	writeFile(t, filepath.Join(home, ".ember", "config.yaml"), config)
	p := &emberProcess{cmd: exec.Command(os.Args[0], "run"), exited: make(chan struct{})}
	p.cmd.Dir = home
	p.cmd.Env = append([]string{realRunEnv + "=1", "HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH")}, env...)
	if runtime.GOOS == "windows" {
		p.cmd.Env = append(p.cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	p.cmd.Stdout, p.cmd.Stderr = io.Discard, p
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() { _ = p.cmd.Process.Kill(); <-p.exited })
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(p.Stderr(), "Everything is ready"); time.Sleep(50 * time.Millisecond) {
		select {
		case <-p.exited:
			t.Fatalf("ember run exited before it was ready:\n%s", p.Stderr())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("ember run not ready after 30s:\n%s", p.Stderr())
		}
	}
	return p
}

// backendSpan is what otlpBackend keeps of a span.
type backendSpan struct {
	service, hashKeyID, name, trace, id, parent, session, call, spawned, startedBy, active, userID string
}

// otlpBackend is an OTLP/HTTP backend that keeps every span it receives.
type otlpBackend struct {
	mu    sync.Mutex
	spans []backendSpan
}

func (b *otlpBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/v1/traces" {
		req := ptraceotlp.NewExportRequest()
		if err := req.UnmarshalProto(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		b.keep(req.Traces())
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
}

func (b *otlpBackend) keep(traces ptrace.Traces) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, resource := range traces.ResourceSpans().All() {
		resourceAttr := func(key string) string {
			if value, ok := resource.Resource().Attributes().Get(key); ok {
				return value.AsString()
			}
			return ""
		}
		service, hashKeyID := resourceAttr("service.name"), resourceAttr("ember.hash_key.id")
		for _, scope := range resource.ScopeSpans().All() {
			for _, span := range scope.Spans().All() {
				attr := func(key string) string {
					if value, ok := span.Attributes().Get(key); ok {
						return value.AsString()
					}
					return ""
				}
				b.spans = append(b.spans, backendSpan{service: service, hashKeyID: hashKeyID, name: span.Name(), trace: span.TraceID().String(),
					id: span.SpanID().String(), parent: span.ParentSpanID().String(), session: attr("session.id"),
					call: attr("gen_ai.tool.call.id"), spawned: attr("ember.spawned.session_ids"),
					startedBy: attr("ember.human.started_by"), active: attr("ember.human.active"), userID: attr("user.id")})
			}
		}
	}
}

func (b *otlpBackend) all(match func(backendSpan) bool) []backendSpan {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []backendSpan
	for _, span := range b.spans {
		if match(span) {
			out = append(out, span)
		}
	}
	return out
}

// wait returns the first span match accepts, waiting up to 30 seconds for it.
func (b *otlpBackend) wait(t *testing.T, what string, match func(backendSpan) bool) backendSpan {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if found := b.all(match); len(found) > 0 {
			return found[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never reached the backend; it has %+v", what, b.all(func(backendSpan) bool { return true }))
		}
	}
}

func sessionSpanOf(session string) func(backendSpan) bool {
	return func(s backendSpan) bool { return s.session == session && strings.HasPrefix(s.name, "invoke_agent") }
}

func toolSpanOf(call string) func(backendSpan) bool {
	return func(s backendSpan) bool { return s.call == call }
}

// droidSessions writes Droid session files (spec 0001 §11) under a home's ~/.factory/sessions.
type droidSessions struct {
	t     *testing.T
	home  string
	start time.Time
}

func (d droidSessions) path(id, suffix string) string {
	return filepath.Join(d.home, ".factory", "sessions", "project", id+suffix)
}

// write writes session id of kind (orchestrator or agent) in workstream; calling is the parent session, and records
// follow the session start, one minute apart from d.start.
func (d droidSessions) write(id, kind, workstream, calling string, records ...string) {
	d.t.Helper()
	start := fmt.Sprintf(`{"type":"session_start","id":%q,"cwd":"/src/app","callingSessionId":%q,"owner":"owner-1","hostId":"host"}`, id, calling)
	writeFile(d.t, d.path(id, ".settings.json"),
		fmt.Sprintf(`{"model":"model-1","tags":[{"name":"mission-v2","metadata":{"kind":%q,"missionId":%q}}]}`, kind, workstream))
	writeFile(d.t, d.path(id, ".jsonl"), strings.Join(append([]string{start}, d.records(0, records...)...), "\n")+"\n")
}

// append adds records to session id, the first at minute from d.start.
func (d droidSessions) append(id string, minute int, records ...string) {
	d.t.Helper()
	file, err := os.OpenFile(d.path(id, ".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(strings.Join(d.records(minute, records...), "\n") + "\n"); err != nil {
		d.t.Fatal(err)
	}
}

// records dates each "role content" message one minute after the previous one.
func (d droidSessions) records(minute int, messages ...string) []string {
	out := make([]string, len(messages))
	for i, message := range messages {
		role, content, _ := strings.Cut(message, " ")
		at := d.start.Add(time.Duration(minute+i) * time.Minute).Format(time.RFC3339)
		out[i] = fmt.Sprintf(`{"type":"message","id":"m%d","timestamp":%q,"message":{"role":%q,"modelId":"model-1","content":%s}}`, minute+i, at, role, content)
	}
	return out
}

const droidUserText = `user [{"type":"text","text":"go"}]`

func droidSpawn(call string) string {
	return fmt.Sprintf(`assistant [{"type":"tool_use","id":%q,"name":"SpawnAgent","input":{}}]`, call)
}

func droidSpawned(call string, sessions ...string) string {
	return fmt.Sprintf(`user [{"type":"tool_result","tool_use_id":%q,"content":"spawned %s"}]`, call, strings.Join(sessions, " "))
}

// postTraces sends traces to an OTLP/HTTP endpoint with the authorization header, if any, and returns the status.
func postTraces(t *testing.T, endpoint, authorization string, traces ptrace.Traces) int {
	t.Helper()
	body, err := ptraceotlp.NewExportRequestFromTraces(traces).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+endpoint+"/v1/traces", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
