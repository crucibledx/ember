package tree_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

var ten = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

// attributionRun is a completed run from ten+from to ten+to, under parent when it is set.
func attributionRun(id, parent string, from, to time.Duration) harness.Run {
	run := testRun(id)
	run.StartedAt, run.EndedAt = ten.Add(from), ten.Add(to)
	if parent != "" {
		run.Parent = &harness.ParentRef{SessionID: parent}
	}
	return run
}

func fixtureFiles() []tree.AttributionFile {
	dir := filepath.Join("testdata", "attribution")
	return []tree.AttributionFile{
		{Path: filepath.Join(dir, "ember.jsonl"), Format: tree.FormatEmber, FS: os.DirFS(dir), Name: "ember.jsonl"},
		{Path: filepath.Join(dir, "ledger.jsonl"), Format: tree.FormatLedger, FS: os.DirFS(dir), Name: "ledger.jsonl"},
	}
}

func TestAttribution(t *testing.T) {
	t.Run("ember and ledger files: started by, active and inheritance", func(t *testing.T) {
		records, loads := tree.NewAttributions(fixtureFiles()).Load()
		eq(t, len(loads), 2)
		// ember.jsonl: a line without a role, an unknown role, a bad time and one that is not JSON. ledger.jsonl: a
		// bad time; lines naming no session or no user and the unfinished last line are not counted.
		eq(t, []int{loads[0].Records, loads[0].Skipped, loads[1].Records, loads[1].Skipped}, []int{4, 4, 2, 1})
		eq(t, []error{loads[0].Err, loads[1].Err}, []error{nil, nil})
		o := options()
		o.Attribution, o.DefaultHuman = records, "os:default"
		runs := []harness.Run{attributionRun("orch", "", 0, 2*time.Hour), attributionRun("agent", "orch", 10*time.Minute, time.Hour),
			attributionRun("sub", "agent", 20*time.Minute, 40*time.Minute)}
		nodes := tree.BuildForest(runs, o).Nodes
		// The earliest started record wins; the agent's own ledger record beats the orchestrator's; the subagent has
		// none and takes its nearest ancestor's.
		eq(t, []string{nodes["orch"].StartedBy, nodes["agent"].StartedBy, nodes["sub"].StartedBy}, []string{"os:alice", "slack:U1", "slack:U1"})
		// Active: records of the run and its descendants within the run's time range (dave's comes after the agent
		// and the orchestrator ended), plus the started-by id.
		eq(t, nodes["orch"].Active, []string{"os:alice", "os:bob", "slack:U1", "slack:U2", "slack:carol"})
		eq(t, nodes["agent"].Active, []string{"slack:U1", "slack:U2", "slack:carol"})
		eq(t, nodes["sub"].Active, []string{"slack:U1", "slack:U2", "slack:carol"})
	})
	t.Run("owner and default fallbacks", func(t *testing.T) {
		solo, soloChild := attributionRun("solo", "", 0, time.Hour), attributionRun("solo-child", "solo", 0, time.Hour)
		bare, owned := attributionRun("bare", "", 0, time.Hour), attributionRun("owned", "bare", 0, time.Hour)
		solo.Owner, owned.Owner = "nazar", "own"
		o := options()
		o.DefaultHuman = "os:default"
		o.Attribution = []tree.AttributionRecord{{At: ten, Human: "U9", Source: "slack", SessionID: "owned", Role: tree.RoleStarted}}
		nodes := tree.BuildForest([]harness.Run{solo, soloChild, bare, owned}, o).Nodes
		eq(t, nodes["owned"].StartedBy, "slack:U9")
		o.Attribution = nil
		nodes = tree.BuildForest([]harness.Run{solo, soloChild, bare, owned}, o).Nodes
		// A run's own owner beats its ancestors' default, and a run without one takes its nearest ancestor's.
		eq(t, []string{nodes["solo"].StartedBy, nodes["solo-child"].StartedBy, nodes["bare"].StartedBy, nodes["owned"].StartedBy},
			[]string{"test-harness:nazar", "test-harness:nazar", "os:default", "test-harness:own"})
		eq(t, nodes["bare"].Active, []string{"os:default"})
		// A run's own owner, learned later from native telemetry, outranks only an ancestor's owner or the default.
		eq(t, []bool{nodes["solo"].StartedByFallback, nodes["solo-child"].StartedByFallback, nodes["bare"].StartedByFallback, nodes["owned"].StartedByFallback},
			[]bool{false, true, true, false})
		// An ancestor's started record beats a run's own owner, and a run's own owner beats its ancestor's.
		started, startedChild := attributionRun("started", "", 0, time.Hour), attributionRun("started-child", "started", 0, time.Hour)
		startedChild.Owner, owned.Owner = "os-user", "other"
		o.Attribution = []tree.AttributionRecord{{At: ten, Human: "U1", Source: "slack", SessionID: "started", Role: tree.RoleStarted}}
		nodes = tree.BuildForest([]harness.Run{started, startedChild, solo, owned}, o).Nodes
		eq(t, nodes["started-child"].StartedBy, "slack:U1")
		owned.Parent = &harness.ParentRef{SessionID: "solo"}
		eq(t, tree.BuildForest([]harness.Run{solo, owned}, o).Nodes["owned"].StartedBy, "test-harness:other")
		o.Attribution = nil
		o.DefaultHuman = ""
		eq(t, tree.BuildForest([]harness.Run{bare}, o).Nodes["bare"].Active, []string{})
	})
	t.Run("reload on change", func(t *testing.T) {
		line := `{"at":"2026-01-02T10:00:00Z","human":"alice","source":"os","session_id":"orch","role":"started"}` + "\n"
		fsys := fstest.MapFS{"a.jsonl": {Data: []byte(line), ModTime: ten}}
		a := tree.NewAttributions([]tree.AttributionFile{{Path: "~/a.jsonl", Format: tree.FormatEmber, FS: fsys, Name: "a.jsonl"}})
		records, loads := a.Load()
		eq(t, []int{len(records), len(loads)}, []int{1, 1})
		records, loads = a.Load()
		eq(t, []int{len(records), len(loads)}, []int{1, 0})
		fsys["a.jsonl"] = &fstest.MapFile{Data: []byte(line + strings.Replace(line, "alice", "bob", 1) + "bad\n"), ModTime: ten.Add(time.Second)}
		records, loads = a.Load()
		eq(t, []int{len(records), len(loads), loads[0].Records, loads[0].Skipped}, []int{2, 1, 2, 1})
		eq(t, records[1].Human, "bob")
		delete(fsys, "a.jsonl")
		records, loads = a.Load()
		eq(t, []int{len(records), len(loads)}, []int{0, 1})
		if loads[0].Err == nil || !strings.Contains(loads[0].Err.Error(), "read attribution file ~/a.jsonl") {
			t.Fatalf("missing file error %v", loads[0].Err)
		}
		_, loads = a.Load()
		eq(t, len(loads), 0)
		fsys["a.jsonl"] = &fstest.MapFile{Data: []byte(line), ModTime: ten}
		records, loads = a.Load()
		eq(t, []int{len(records), len(loads)}, []int{1, 1})
	})
	t.Run("unknown format", func(t *testing.T) {
		if _, _, err := tree.ParseAttribution(strings.NewReader(""), "csv"); err == nil {
			t.Fatal("want an error for an unknown format")
		}
	})
}
