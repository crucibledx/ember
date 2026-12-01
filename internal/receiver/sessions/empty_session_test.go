package sessions

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

// emptySessionID names the synthetic session in testdata/empty-session: a session file holding only its opening
// session_start record, as a harness leaves it when a session never gets past its first record.
const emptySessionID = "0b6f3c1e-5d2a-4e8f-9a7b-1c2d3e4f5a6b"

type countingAdapter struct {
	harness.Adapter
	parses int
}

func (a *countingAdapter) Parse(fsys fs.FS, ref harness.SessionRef) (harness.Run, error) {
	a.parses++
	return a.Adapter.Parse(fsys, ref)
}

func TestEmptySessionSkippedUntilChanged(t *testing.T) {
	home := t.TempDir()
	if err := os.CopyFS(home, os.DirFS(filepath.Join("testdata", "empty-session"))); err != nil {
		t.Fatal(err)
	}
	var counters []*countingAdapter
	var adapters []harness.Adapter
	for _, adapter := range harness.Adapters() {
		counter := &countingAdapter{Adapter: adapter}
		counters = append(counters, counter)
		adapters = append(adapters, counter)
	}
	parses := func() int {
		total := 0
		for _, counter := range counters {
			total += counter.parses
		}
		return total
	}
	config := createDefaultConfig().(*Config)
	config.Home = home
	c := newCore(config, adapters)
	c.registry = registry.New()
	c.now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	if err := c.start(home); err != nil {
		t.Fatal(err)
	}

	for poll := 1; poll <= 3; poll++ {
		if err := c.Poll(context.Background()); err != nil {
			t.Fatalf("poll %d of an empty session: %v", poll, err)
		}
	}
	if got := parses(); got != 1 {
		t.Fatalf("empty session parsed %d times in 3 unchanged polls, want 1", got)
	}
	if len(c.state.Runs) != 0 {
		t.Fatalf("empty session produced runs: %v", c.state.Runs)
	}

	session, err := os.OpenFile(filepath.Join(home, ".factory", "sessions", "-tmp-project", emptySessionID+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = session.WriteString(`{"type":"message","id":"m1","timestamp":"2026-11-30T11:00:00Z","message":{"role":"user","content":[{"type":"text","text":"synthetic"}]}}` + "\n")
	if closeErr := session.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Poll(context.Background()); err != nil {
		t.Fatalf("poll after the session's first record: %v", err)
	}
	if got := parses(); got != 2 {
		t.Fatalf("changed session parsed %d times in total, want 2", got)
	}
	found := false
	for _, state := range c.state.Runs {
		found = found || state.Run.SessionID == emptySessionID
	}
	if !found {
		t.Fatal("session with a timestamped record did not become a run")
	}
	if err := c.Poll(context.Background()); err != nil {
		t.Fatalf("poll of the unchanged run: %v", err)
	}
	if got := parses(); got != 2 {
		t.Fatalf("unchanged run parsed again: %d parses in total, want 2", got)
	}
}

func TestParseFailureReportedEveryPoll(t *testing.T) {
	f := newFixture(t, harness.StatusCompleted)
	f.adapter.err = errors.New("unreadable session")
	for poll := 1; poll <= 2; poll++ {
		if err := f.core.Poll(context.Background()); !errors.Is(err, f.adapter.err) {
			t.Fatalf("poll %d error = %v, want the parse failure", poll, err)
		}
	}
	if got := f.adapter.parses.Load(); got != 2 {
		t.Fatalf("failing session parsed %d times in 2 polls, want 2", got)
	}
}
