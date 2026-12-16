package sessions

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/tree"
)

func stateFile(t *testing.T, r *recordedCore) os.FileInfo {
	t.Helper()
	info, err := os.Stat(filepath.Join(r.core.home, "state", "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// An open run's sums go out again on every poll, but such a poll changes no checkpoint. sessions.json holds every
// run Ember knows and can be tens of megabytes, so rewriting it on each of those polls costs gigabytes of disk
// writes a day while any run is open.
func TestPollThatOnlyResendsSumsKeepsSessionsJSON(t *testing.T) {
	r := newRecordedCore(t)
	last := tree.LastRecord(r.adapter.runs["run-0000"])
	r.now = last.Add(time.Minute)
	r.poll(t, false)
	r.poll(t, false)
	before, sent := stateFile(t, r), r.metrics.DataPointCount()
	for range 3 {
		r.now = r.now.Add(5 * time.Second)
		r.poll(t, false)
	}
	if r.metrics.DataPointCount() == sent {
		t.Fatal("the open runs sent no metrics")
	}
	if !os.SameFile(before, stateFile(t, r)) {
		t.Fatal("polls that only sent the open runs' sums again rewrote sessions.json")
	}
	r.savedState(t)

	r.now = last.Add(r.core.config.Idle + time.Minute)
	r.poll(t, false)
	if os.SameFile(before, stateFile(t, r)) {
		t.Fatal("the poll that sent the closed runs' final metrics did not save them")
	}
	r.savedState(t)
	if !r.core.state.Runs[stateKey("synthetic", "run-0000")].FinalMetrics {
		t.Fatal("run-0000 closed without its final metrics marked as sent")
	}
}
