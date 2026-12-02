package sessions

import (
	"os"
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/harness"
)

func TestEndedLogFollowsLateOutcome(t *testing.T) {
	closedByIdle := func(t *testing.T) *fixture {
		f := newFixture(t, harness.StatusRunning)
		f.adapter.run.ClosedStatus = harness.StatusCompleted
		return f
	}
	t.Run("late outcome sends a corrected ended record", func(t *testing.T) {
		f := closedByIdle(t)
		f.poll(t)
		if got := endedStatuses(f.logs.AllLogs()); len(got) != 1 || got[0] != "completed" {
			t.Fatalf("ended statuses after idle closure = %v, want [completed]", got)
		}
		f.resetCounts()
		f.poll(t)
		if got := f.logs.LogRecordCount(); got != 0 {
			t.Fatalf("unchanged poll sent %d log records", got)
		}
		f.adapter.run.ClosedStatus = harness.StatusCancelled
		if err := os.WriteFile(f.home+"/run.json", []byte("late outcome"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.poll(t)
		if got := endedStatuses(f.logs.AllLogs()); len(got) != 1 || got[0] != "cancelled" || f.logs.LogRecordCount() != 1 {
			t.Fatalf("late outcome sent %d records with ended statuses %v, want one cancelled", f.logs.LogRecordCount(), got)
		}
		f.resetCounts()
		f.poll(t)
		f.core = f.newCore()
		f.poll(t)
		if got := f.logs.LogRecordCount(); got != 0 {
			t.Fatalf("poll and restart after the correction sent %d log records", got)
		}
	})
	t.Run("checkpoints saved before ended records carried their status re-send nothing", func(t *testing.T) {
		f := newFixture(t, harness.StatusUnknown)
		f.poll(t)
		state := f.core.state.Runs[stateKey("fake", "run")]
		legacy := 0
		for i, key := range state.AcceptedLogs {
			if trimmed := strings.Replace(key, `/"unknown"#`, "#", 1); trimmed != key {
				state.AcceptedLogs[i] = trimmed
				legacy++
			}
		}
		if legacy != 1 {
			t.Fatalf("converted %d ended checkpoints to the old form, want 1: %v", legacy, state.AcceptedLogs)
		}
		if err := saveState(f.home, f.core.state); err != nil {
			t.Fatal(err)
		}
		f.resetCounts()
		f.core = f.newCore()
		f.poll(t)
		if got := f.logs.LogRecordCount(); got != 0 {
			t.Fatalf("upgrade re-sent %d log records", got)
		}
	})
}

func endedStatuses(batches []plog.Logs) []string {
	var statuses []string
	for _, logs := range batches {
		for _, resource := range logs.ResourceLogs().All() {
			for _, scope := range resource.ScopeLogs().All() {
				for _, record := range scope.LogRecords().All() {
					if event, _ := record.Attributes().Get("event.name"); event.Str() != emit.AgentEnded {
						continue
					}
					status, _ := record.Attributes().Get("ember.agent.status")
					statuses = append(statuses, status.Str())
				}
			}
		}
	}
	return statuses
}
