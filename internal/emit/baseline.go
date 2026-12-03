package emit

import (
	"maps"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

// Baseline is where a run's sums stood before it resumed: its usage then, and the tool calls it had started by
// Before. A range query measures a sum's growth from an earlier sample of the same series, but a closed run's last
// point can be days old, or missing when the run left sessions.lookback before Ember first saw it. Sending the
// baseline first, and the grown sums from the next poll, gives every resumed run that earlier sample.
type Baseline struct {
	Usage  map[string]harness.Usage
	Before time.Time
}

// NewBaseline returns the baseline to send before next's sums when previous, the run as Ember last parsed it, was
// closed at now, so its points had stopped, and next has more usage or tool calls. An open run needs none: the last
// poll already sent its sums.
func NewBaseline(previous, next harness.Run, now time.Time, idle time.Duration) (Baseline, bool) {
	last := tree.LastRecord(previous)
	if !tree.RunClosedAt(previous, last, now, idle) {
		return Baseline{}, false
	}
	if maps.Equal(previous.Usage, next.Usage) && len(next.ToolCalls) <= len(previous.ToolCalls) {
		return Baseline{}, false
	}
	return Baseline{Usage: maps.Clone(previous.Usage), Before: last}, true
}
