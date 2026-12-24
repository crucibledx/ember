//go:build e2e

package commands_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

// exportedSpan is what treeEndpoint keeps of a span.
type exportedSpan struct {
	name, trace, id, parent, session, call, workID string
}

// treeEndpoint is an OTLP/HTTP backend that keeps the place in the tree of every span it receives.
type treeEndpoint struct {
	mu    sync.Mutex
	spans []exportedSpan
}

func (e *treeEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		defer e.mu.Unlock()
		for _, resource := range req.Traces().ResourceSpans().All() {
			for _, scope := range resource.ScopeSpans().All() {
				for _, span := range scope.Spans().All() {
					attr := func(key string) string {
						if value, ok := span.Attributes().Get(key); ok {
							return value.AsString()
						}
						return ""
					}
					e.spans = append(e.spans, exportedSpan{
						name: span.Name(), trace: span.TraceID().String(), id: span.SpanID().String(),
						parent: span.ParentSpanID().String(), session: attr("session.id"),
						call: attr("gen_ai.tool.call.id"), workID: attr("ember.work.id"),
					})
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(nil)
}

// find returns the first span match accepts.
func (e *treeEndpoint) find(match func(exportedSpan) bool) (exportedSpan, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, span := range e.spans {
		if match(span) {
			return span, true
		}
	}
	return exportedSpan{}, false
}

// TestRunNestsATranscriptSubagent runs a main transcript whose Agent call spawned a subagent written next to it under
// subagents/: the subagent's session span is a child of that tool span in the main session's trace, and both
// sessions take the work id from the branch the transcripts record.
func TestRunNestsATranscriptSubagent(t *testing.T) {
	endpoint := &treeEndpoint{}
	backend := httptest.NewServer(endpoint)
	t.Cleanup(backend.Close)
	home, env := setupHome(t, "127.0.0.1:0")
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n"+
		"export: {endpoint: "+backend.URL+", compression: none}\nprivacy: {human_identity: off}\nsessions: {poll: 1s, idle: 1m}\n")
	const sessionID, agentID = "22222222-2222-4222-8222-222222222222", "b4d2e6f8"
	project := filepath.Join(home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(filepath.Join(project, sessionID, "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-10 * time.Minute)
	line := func(d time.Duration, recordType, message, extra string) string {
		return fmt.Sprintf(`{"type":%q,"timestamp":%q,"cwd":"/src/app","gitBranch":"feature/ENG-7-tree","message":%s%s}`+"\n",
			recordType, start.Add(d).Format(time.RFC3339), message, extra)
	}
	writeTestFile(t, filepath.Join(project, sessionID+".jsonl"),
		line(0, "user", `{"role":"user","content":"go"}`, "")+
			line(time.Minute, "assistant", `{"id":"m1","model":"model-1","content":[{"type":"tool_use","id":"toolu_spawn","name":"Agent","input":{"subagent_type":"reviewer"}}],"usage":{"input_tokens":1,"output_tokens":1}}`, "")+
			line(4*time.Minute, "user", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_spawn"}]}`, `,"toolUseResult":{"status":"completed","agentId":"`+agentID+`"}`))
	writeTestFile(t, filepath.Join(project, sessionID, "subagents", "agent-"+agentID+".jsonl"),
		line(2*time.Minute, "user", `{"role":"user","content":"review"}`, "")+
			line(3*time.Minute, "assistant", `{"id":"s1","model":"model-2","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`, ""))

	run := ember.StartEnv(t, home, env, "run")
	run.WaitFor(t, "Everything is ready", 30*time.Second)
	isSession := func(id string) func(exportedSpan) bool {
		return func(s exportedSpan) bool { return s.session == id && strings.HasPrefix(s.name, "invoke_agent") }
	}
	var mainSpan, spawn, child exportedSpan
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var okMain, okSpawn, okChild bool
		mainSpan, okMain = endpoint.find(isSession(sessionID))
		spawn, okSpawn = endpoint.find(func(s exportedSpan) bool { return s.call == "toolu_spawn" })
		child, okChild = endpoint.find(isSession(sessionID + "/" + agentID))
		if okMain && okSpawn && okChild {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session, spawn and subagent spans not all exported (%t, %t, %t)\nstderr: %s", okMain, okSpawn, okChild, run.Stderr())
		}
	}
	if mainSpan.parent != "" || spawn.trace != mainSpan.trace || child.trace != mainSpan.trace {
		t.Errorf("main session span %+v, spawn %+v, subagent %+v; want one trace rooted at the main session", mainSpan, spawn, child)
	}
	if child.parent != spawn.id {
		t.Errorf("subagent session span's parent %q, want the Agent tool span %q", child.parent, spawn.id)
	}
	for _, span := range []exportedSpan{mainSpan, spawn, child} {
		if span.workID != "ENG-7" {
			t.Errorf("span %q of %q has ember.work.id %q, want ENG-7 from the branch", span.name, span.session, span.workID)
		}
	}
}
