package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.uber.org/zap"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

var problemNow = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

type problemFixture struct {
	t    *testing.T
	path string
	home string
	sink *consumertest.LogsSink
	reg  *registry.Registry
}

func newProblemFixture(t *testing.T) *problemFixture {
	dir := t.TempDir()
	return &problemFixture{t: t, path: filepath.Join(dir, "problems.jsonl"), home: filepath.Join(dir, "ember"),
		sink: &consumertest.LogsSink{}, reg: registry.New()}
}

// tail is a fresh tail, as after a restart, sending to logs.
func (f *problemFixture) tail(logs consumer.Logs) *problemTail {
	return &problemTail{path: f.path, home: f.home, lookback: 24 * time.Hour, logs: logs, registry: f.reg,
		harnesses: []string{"other", "fake"}, now: func() time.Time { return problemNow }, log: zap.NewNop()}
}

func (f *problemFixture) poll(tail *problemTail) {
	f.t.Helper()
	if err := tail.Poll(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func problemReport(summary string, at time.Time) string {
	return fmt.Sprintf(`{"at":%q,"ws":"ember","agent":"agent-1","kind":"tool","name":"n","summary":%q,"fixed":false,"fix":"f","link":null}`+"\n",
		at.Format(time.RFC3339), summary)
}

func (f *problemFixture) write(lines ...string) {
	f.t.Helper()
	if err := os.WriteFile(f.path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *problemFixture) append(text string) {
	f.t.Helper()
	file, err := os.OpenFile(f.path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(text); err != nil {
		f.t.Fatal(err)
	}
}

// sent lists the summaries of every record sent so far, in order.
func (f *problemFixture) sent() []string {
	var out []string
	for _, logs := range f.sink.AllLogs() {
		records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		for i := 0; i < records.Len(); i++ {
			out = append(out, records.At(i).Body().Str())
		}
	}
	return out
}

func (f *problemFixture) wantSent(want ...string) {
	f.t.Helper()
	if got := f.sent(); strings.Join(got, ",") != strings.Join(want, ",") {
		f.t.Fatalf("sent %q, want %q", got, want)
	}
}

func TestProblemTailSendsEachReportOnce(t *testing.T) {
	f := newProblemFixture(t)
	at := problemNow.Add(-time.Hour)
	f.write(problemReport("a", at), problemReport("b", at))
	tail := f.tail(f.sink)
	f.poll(tail)
	f.wantSent("a", "b")

	state := filepath.Join(f.home, "state", "problems.json")
	before, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	f.poll(tail)
	after, err := os.Stat(state)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("a poll that found nothing new rewrote problems.json (err %v)", err)
	}

	line := problemReport("c", at)
	f.append(problemReport("b2", at) + line[:20])
	f.poll(tail)
	f.wantSent("a", "b", "b2")
	f.append(line[20:])
	f.poll(tail)
	f.wantSent("a", "b", "b2", "c")

	f.poll(f.tail(f.sink))
	f.wantSent("a", "b", "b2", "c")
	f.append(problemReport("d", at))
	f.poll(f.tail(f.sink))
	f.wantSent("a", "b", "b2", "c", "d")
}

func TestProblemTailWaitsForTheFirstLine(t *testing.T) {
	f := newProblemFixture(t)
	line := problemReport("a", problemNow)
	f.write(line[:30])
	tail := f.tail(f.sink)
	f.poll(tail)
	f.append(line[30:])
	f.poll(tail)
	f.poll(tail)
	f.wantSent("a")
}

func TestProblemTailRetriesAFailedExport(t *testing.T) {
	f := newProblemFixture(t)
	f.write(problemReport("a", problemNow))
	failing := f.tail(consumertest.NewErr(errors.New("exporter down")))
	if err := failing.Poll(context.Background()); err == nil || !strings.Contains(err.Error(), "exporter down") {
		t.Fatalf("err %v, want the export error", err)
	}
	if _, err := os.Stat(filepath.Join(f.home, "state", "problems.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state was saved after a failed export (err %v)", err)
	}
	failing.logs = f.sink
	f.poll(failing)
	f.wantSent("a")
}

func TestProblemTailSkipsBadAndOldLines(t *testing.T) {
	f := newProblemFixture(t)
	f.write(problemReport("old", problemNow.Add(-25*time.Hour)), "{not json\n", problemReport("bad\u0007", problemNow),
		problemReport("ok", problemNow))
	tail := f.tail(f.sink)
	f.poll(tail)
	f.wantSent("ok")
	if info, _ := os.Stat(f.path); tail.state.Offset != info.Size() {
		t.Errorf("offset %d, want the whole file, %d", tail.state.Offset, info.Size())
	}
}

func TestProblemTailRereadsAReplacedFile(t *testing.T) {
	f := newProblemFixture(t)
	f.write(problemReport("a", problemNow), problemReport("b", problemNow))
	tail := f.tail(f.sink)
	f.poll(tail)

	f.write(problemReport("short", problemNow))
	f.poll(tail)
	f.wantSent("a", "b", "short")

	f.write(problemReport("other", problemNow), problemReport("x", problemNow), problemReport("y", problemNow))
	f.poll(f.tail(f.sink))
	f.wantSent("a", "b", "short", "other", "x", "y")
}

func TestProblemTailNewPathStartsOver(t *testing.T) {
	f := newProblemFixture(t)
	f.write(problemReport("a", problemNow))
	f.poll(f.tail(f.sink))
	moved := f.path + ".2"
	if err := os.Rename(f.path, moved); err != nil {
		t.Fatal(err)
	}
	tail := f.tail(f.sink)
	tail.path = moved
	f.poll(tail)
	f.wantSent("a", "a")
}

func TestProblemTailWaitsForAMissingFile(t *testing.T) {
	f := newProblemFixture(t)
	tail := f.tail(f.sink)
	f.poll(tail)
	if _, err := os.Stat(f.home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing reports file wrote state (err %v)", err)
	}
	f.write(problemReport("a", problemNow))
	f.poll(tail)
	f.wantSent("a")
}

func TestProblemTailReadsABacklogInChunks(t *testing.T) {
	f := newProblemFixture(t)
	line := problemReport(strings.Repeat("x", 400), problemNow)
	n := problemReadLimit/len(line) + 100
	f.write(strings.Repeat(line, n))
	f.poll(f.tail(f.sink))
	if len(f.sink.AllLogs()) < 2 || len(f.sent()) != n {
		t.Fatalf("%d batches with %d records, want at least 2 batches with %d", len(f.sink.AllLogs()), len(f.sent()), n)
	}
}

func TestProblemTailSkipsAnOverlongLine(t *testing.T) {
	f := newProblemFixture(t)
	f.write(strings.Repeat("x", problemReadLimit)+problemReport("suffix", problemNow), problemReport("after", problemNow))
	f.poll(f.tail(f.sink))
	f.wantSent("after")
}

func TestProblemTailRetriesAFailedStateWrite(t *testing.T) {
	f := newProblemFixture(t)
	f.write(problemReport("a", problemNow))
	tail := f.tail(f.sink)
	f.poll(tail)
	blocker := filepath.Join(f.home, "state")
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.append(problemReport("b", problemNow))
	for range 2 {
		if err := tail.Poll(context.Background()); err == nil {
			t.Fatal("a poll whose state write failed returned no error")
		}
	}
	f.wantSent("a", "b")
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	f.poll(tail)
	f.poll(f.tail(f.sink))
	f.wantSent("a", "b")
}
func TestProblemTailSkipsAnOverlongLineAcrossRestarts(t *testing.T) {
	f := newProblemFixture(t)
	f.write(strings.Repeat("x", problemReadLimit))
	f.poll(f.tail(f.sink))
	f.append(problemReport("suffix", problemNow) + problemReport("after", problemNow))
	f.poll(f.tail(f.sink))
	f.wantSent("after")
}

func TestFirstLineIsEmptyUntilTheLineEnds(t *testing.T) {
	f := newProblemFixture(t)
	line := problemReport("a", problemNow)
	for _, tc := range []struct {
		content string
		empty   bool
	}{{line[:30], true}, {line, false}, {strings.Repeat("x", 5000), false}} {
		f.write(tc.content)
		file, err := os.Open(f.path)
		if err != nil {
			t.Fatal(err)
		}
		head, err := firstLine(file)
		_ = file.Close()
		if err != nil || (head == "") != tc.empty {
			t.Errorf("%d bytes: head %q, err %v; want empty %v", len(tc.content), head, err, tc.empty)
		}
	}
}
func TestProblemTailJoinsTheAgentsRun(t *testing.T) {
	f := newProblemFixture(t)
	f.reg.Put(registry.Snapshot{Run: harness.Run{Harness: "fake", SessionID: "agent-1"}, WorkstreamID: "root-1",
		WorkID: "ember#16"})
	f.write(problemReport("a", problemNow))
	f.poll(f.tail(f.sink))
	attrs := f.sink.AllLogs()[0].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
	for k, want := range map[string]string{"ember.harness": "fake", "ember.workstream.id": "root-1", "ember.work.id": "ember#16"} {
		if got, ok := attrs.Get(k); !ok || got.Str() != want {
			t.Errorf("%s = %q, want %q", k, got.Str(), want)
		}
	}
}

func TestProblemTailRefusesUnknownState(t *testing.T) {
	f := newProblemFixture(t)
	f.write(problemReport("a", problemNow))
	if err := writeState(f.home, "problems.json", []byte(`{"version":2}`)); err != nil {
		t.Fatal(err)
	}
	err := f.tail(f.sink).Poll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "delete state/problems.json") {
		t.Fatalf("err %v, want one naming the state file", err)
	}
}
