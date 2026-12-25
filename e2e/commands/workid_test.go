//go:build e2e

package commands_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

// spanAttrEndpoint is an OTLP/HTTP backend that keeps the value of key on every span it receives that has it.
type spanAttrEndpoint struct {
	key string
	mu  sync.Mutex
	ids []string
}

// newBackend serves endpoint until the test ends and returns its URL.
func newBackend(t *testing.T, endpoint http.Handler) string {
	backend := httptest.NewServer(endpoint)
	t.Cleanup(backend.Close)
	return backend.URL
}

func (e *spanAttrEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		e.mu.Lock()
		for _, resource := range req.Traces().ResourceSpans().All() {
			for _, scope := range resource.ScopeSpans().All() {
				for _, span := range scope.Spans().All() {
					if id, ok := span.Attributes().Get(e.key); ok {
						e.ids = append(e.ids, id.Str())
					}
				}
			}
		}
		e.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(nil)
}

func (e *spanAttrEndpoint) values() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.ids)
}

// TestRunNamesWorkFromTheBranch runs a Droid session in a checkout on a loop branch: config.yaml's work_id pattern,
// with a $ anchor and a $1 that must survive rendering, and {repo} from the origin URL, gives every span its work id.
func TestRunNamesWorkFromTheBranch(t *testing.T) {
	endpoint := &spanAttrEndpoint{key: "ember.work.id"}
	backend := newBackend(t, endpoint)
	home, env := setupHome(t, "127.0.0.1:0")
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n"+
		"export: {endpoint: "+backend+", compression: none}\nprivacy: {human_identity: off}\nsessions: {poll: 1s, idle: 1m}\n"+
		"work_id:\n  branch_patterns:\n    - {match: '^loop/(\\d+)-[a-z-]+$', id: '{repo}#$1'}\n")
	repo := filepath.Join(home, "src", "ember")
	cwd := filepath.Join(repo, "internal")
	id := "00000000-0000-4000-8000-000000000048"
	session := filepath.Join(home, ".factory", "sessions", "ember", id)
	for _, dir := range []string{filepath.Join(repo, ".git"), cwd, filepath.Dir(session)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/loop/48-branch-patterns\n")
	writeTestFile(t, filepath.Join(repo, ".git", "config"), "[remote \"origin\"]\n\turl = https://github.com/crucibledx/ember.git\n")

	start := time.Now().UTC().Add(-10 * time.Minute)
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339) }
	writeTestFile(t, session+".settings.json", `{"model":"model-1"}`)
	writeTestFile(t, session+".jsonl", fmt.Sprintf(`{"type":"session_start","id":%q,"cwd":%q}`+"\n", id, cwd)+
		fmt.Sprintf(`{"type":"message","id":"m0","timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":"go"}]}}`+"\n", at(0))+
		fmt.Sprintf(`{"type":"message","id":"m1","timestamp":%q,"message":{"role":"assistant","modelId":"model-1","content":[{"type":"text","text":"done"}]}}`+"\n", at(time.Minute))+
		`{"type":"agent_turn_outcome","turnId":"turn-1","reason":"completed","resultKind":"text"}`+"\n")

	run := ember.StartEnv(t, home, env, "run")
	run.WaitFor(t, "Everything is ready", 30*time.Second)
	for deadline := time.Now().Add(30 * time.Second); len(endpoint.values()) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no spans with ember.work.id\nstderr: %s", run.Stderr())
		}
	}
	for _, got := range endpoint.values() {
		if got != "crucibledx/ember#48" {
			t.Errorf("ember.work.id %q, want crucibledx/ember#48 from the branch and origin", got)
		}
	}
}
