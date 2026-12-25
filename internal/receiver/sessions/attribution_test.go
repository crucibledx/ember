package sessions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

func TestConfigAttributionFiles(t *testing.T) {
	for _, tc := range []struct {
		file AttributionFile
		err  string
	}{
		{AttributionFile{Path: "~/ledger.jsonl", Format: "ledger"}, ""},
		{AttributionFile{Path: filepath.Join(t.TempDir(), "a.jsonl"), Format: "ember"}, ""},
		{AttributionFile{Path: "ledger.jsonl", Format: "ledger"}, "attribution_files[0].path must be an absolute path or start with ~/"},
		{AttributionFile{Path: "~/a.jsonl", Format: "csv"}, "attribution_files[0].format must be ember or ledger"},
	} {
		cfg := createDefaultConfig().(*Config)
		cfg.AttributionFiles = []AttributionFile{tc.file}
		err := cfg.Validate()
		if (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%+v: err %v, want %q", tc.file, err, tc.err)
		}
	}
}

// attributionFixture is a fixture whose run has owner, with config.yaml's default human and an ember attribution file at
// ~/humans/ember.jsonl. write puts one started record for human in it, with modification time mod.
func attributionFixture(t *testing.T, owner, defaultHuman string) (f *fixture, path string, write func(human string, mod time.Time), startedBy func() string) {
	f = newFixture(t, harness.StatusCompleted)
	f.adapter.run.Owner = owner
	path = filepath.Join(f.home, "humans", "ember.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	write = func(human string, mod time.Time) {
		t.Helper()
		line := `{"at":"2026-01-01T00:00:01Z","human":"` + human + `","source":"slack","session_id":"run","role":"started"}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	write("U1", time.Unix(1, 0))
	config := f.coreConfig()
	config.AttributionFiles = []AttributionFile{{Path: "~/humans/ember.jsonl", Format: "ember"}}
	config.DefaultHuman = defaultHuman
	c := newCore(config, []harness.Adapter{f.adapter})
	c.registry, c.traces, c.logs, c.metrics, c.now, c.userHome = f.core.registry, f.traces, f.logs, f.metrics, f.core.now, f.home
	if err := c.start(f.home); err != nil {
		t.Fatal(err)
	}
	f.core = c
	startedBy = func() string {
		t.Helper()
		snapshot, ok := f.core.registry.Get(registry.Key{Harness: "fake", RunID: "run"})
		if !ok {
			t.Fatal("run not in the registry")
		}
		return snapshot.StartedBy
	}
	return f, path, write, startedBy
}

// TestAttributionFilesReachTheRun polls with an attribution file under the user's home, then changes and removes it.
func TestAttributionFilesReachTheRun(t *testing.T) {
	f, path, write, startedBy := attributionFixture(t, "owner", "os:default")
	f.poll(t)
	if got := startedBy(); got != "slack:U1" {
		t.Fatalf("started by %q, want slack:U1 from the file", got)
	}
	write("U2", time.Unix(2, 0))
	f.poll(t)
	if got := startedBy(); got != "slack:U2" {
		t.Fatalf("started by %q after the file changed, want slack:U2", got)
	}
	// A session the registry resolves between polls sees a file written since the last poll.
	write("U3", time.Unix(3, 0))
	if _, err := f.core.Resolve(context.Background(), registry.Key{Harness: "fake", RunID: "run"}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := startedBy(); got != "slack:U3" {
		t.Fatalf("started by %q after Resolve, want slack:U3", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	if got := startedBy(); got != "fake:owner" {
		t.Fatalf("started by %q without the file, want the owner", got)
	}
}

// TestRemovedAttributionClearsStartedBy removes the only source of a run's human: no owner and no default follow.
func TestRemovedAttributionClearsStartedBy(t *testing.T) {
	f, path, _, startedBy := attributionFixture(t, "", "")
	f.poll(t)
	if got := startedBy(); got != "slack:U1" {
		t.Fatalf("started by %q, want slack:U1 from the file", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	if got := startedBy(); got != "" {
		t.Fatalf("started by %q after the file was removed, want none", got)
	}
}
