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

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
)

// logsEndpoint is an OTLP/HTTP backend that keeps the log records it receives.
type logsEndpoint struct {
	mu      sync.Mutex
	records []plog.LogRecord
}

func (e *logsEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/v1/logs" {
		req := plogotlp.NewExportRequest()
		if err := req.UnmarshalProto(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		e.mu.Lock()
		resources := req.Logs().ResourceLogs()
		for i := 0; i < resources.Len(); i++ {
			for j := 0; j < resources.At(i).ScopeLogs().Len(); j++ {
				records := resources.At(i).ScopeLogs().At(j).LogRecords()
				for k := 0; k < records.Len(); k++ {
					e.records = append(e.records, records.At(k))
				}
			}
		}
		e.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(nil)
}

// problems returns the records whose event.name is ember.problem.
func (e *logsEndpoint) problems() []plog.LogRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []plog.LogRecord
	for _, r := range e.records {
		if name, ok := r.Attributes().Get("event.name"); ok && name.Str() == "ember.problem" {
			out = append(out, r)
		}
	}
	return out
}

func problemLine(summary string) string {
	return fmt.Sprintf(`{"at":%q,"ws":"ember","agent":"agent-1","kind":"tool","name":"gh body","summary":%q,"fixed":false,"fix":"use a file","link":null}`+"\n",
		time.Now().UTC().Format(time.RFC3339), summary)
}

func TestRunSendsProblemReportsAsLogs(t *testing.T) {
	endpoint := &logsEndpoint{}
	backend := httptest.NewServer(endpoint)
	t.Cleanup(backend.Close)
	home, env := setupHome(t, "127.0.0.1:0")
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n"+
		"export: {endpoint: "+backend.URL+", compression: none}\nprivacy: {human_identity: off}\nsessions: {poll: 1s}\n"+
		"problems: {file: ~/problems.jsonl}\n")
	reports := filepath.Join(home, "problems.jsonl")
	writeTestFile(t, reports, problemLine("gh pr edit drops the body")+"{not json\n")

	run := ember.StartEnv(t, home, env, "run")
	run.WaitFor(t, "Everything is ready", 30*time.Second)
	waitForProblems(t, endpoint, run, 1)

	file, err := os.OpenFile(reports, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(problemLine("mailed nazar@example.com"))
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	got := waitForProblems(t, endpoint, run, 2)
	if got[0].Body().Str() != "gh pr edit drops the body" || got[1].Body().Str() != "mailed [redacted]" {
		t.Errorf("bodies %q, %q; want the summaries, the email address redacted", got[0].Body().Str(), got[1].Body().Str())
	}
	if kind, _ := got[0].Attributes().Get("ember.problem.kind"); kind.Str() != "tool" {
		t.Errorf("ember.problem.kind = %q, want tool", kind.Str())
	}
	if _, err := os.Stat(filepath.Join(home, ".ember", "state", "problems.json")); err != nil {
		t.Errorf("state/problems.json: %v", err)
	}
	time.Sleep(2 * time.Second)
	if n := len(endpoint.problems()); n != 2 {
		t.Errorf("%d problem records after more polls, want each report sent once", n)
	}
}

func waitForProblems(t *testing.T, endpoint *logsEndpoint, run interface{ Stderr() string }, n int) []plog.LogRecord {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if got := endpoint.problems(); len(got) >= n {
			return got
		} else if time.Now().After(deadline) {
			t.Fatalf("%d problem records, want %d\nstderr: %s", len(got), n, run.Stderr())
		}
	}
}

func TestRunRefusesARelativeProblemsFile(t *testing.T) {
	home, env := setupHome(t, "127.0.0.1:0")
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n"+
		"export: {endpoint: https://otlp.example.com}\nprivacy: {human_identity: off}\nproblems: {file: problems.jsonl}\n")
	res := ember.RunEnv(t, home, env, "run", "validate")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, `problems.file: "problems.jsonl" is not an absolute path or one starting with ~/`) {
		t.Errorf("run validate: exit %d, want 1 naming problems.file\n%s", res.ExitCode, res.Stderr)
	}
}
