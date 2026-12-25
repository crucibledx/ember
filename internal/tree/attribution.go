package tree

import (
	"cmp"
	"sort"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/harness"
)

// Roles of an attribution record.
const (
	RoleStarted = "started"
	RoleActive  = "active"
)

// AttributionRecord says a human started or was active in a session at a time. Its human id is <Source>:<Human>.
type AttributionRecord struct {
	At        time.Time
	Human     string
	Source    string
	SessionID string
	Role      string
}

func (r AttributionRecord) id() string { return r.Source + ":" + r.Human }

// applyAttribution sets StartedBy from, first found: the run's earliest started record, the nearest ancestor's,
// the run's owner, the nearest ancestor's owner, fallback. Active is every human with a record for the run or a
// descendant within the run's time range, plus StartedBy.
func applyAttribution(node *Node, records []AttributionRecord, fallback string, now time.Time) {
	node.startedRecord = earliestStarted(node.Run.SessionID, records)
	if node.Run.Owner != "" {
		node.ownerHuman = node.Run.Harness + ":" + node.Run.Owner
	}
	if node.parent != nil {
		node.startedRecord = cmp.Or(node.startedRecord, node.parent.startedRecord)
		node.ownerHuman = cmp.Or(node.ownerHuman, node.parent.ownerHuman)
	}
	node.StartedBy = cmp.Or(node.startedRecord, node.ownerHuman, fallback)
	active := map[string]bool{}
	if node.StartedBy != "" {
		active[node.StartedBy] = true
	}
	collectActive(node, records, active, node.Run.StartedAt, attributionEnd(node.Run, node.LastRecord, now))
	node.Active = make([]string, 0, len(active))
	for id := range active {
		node.Active = append(node.Active, id)
	}
	sort.Strings(node.Active)
}
func earliestStarted(runID string, records []AttributionRecord) string {
	var at time.Time
	id := ""
	for _, record := range records {
		if record.SessionID == runID && record.Role == RoleStarted && record.Human != "" &&
			(id == "" || record.At.Before(at)) {
			at, id = record.At, record.id()
		}
	}
	return id
}
func attributionEnd(run harness.Run, last, now time.Time) time.Time {
	if Terminal(run.Status) {
		return last
	}
	return now
}
func collectActive(node *Node, records []AttributionRecord, active map[string]bool, start, end time.Time) {
	for _, record := range records {
		if record.SessionID == node.Run.SessionID && record.Human != "" &&
			!record.At.Before(start) && !record.At.After(end) {
			active[record.id()] = true
		}
	}
	for _, child := range node.Children {
		collectActive(child, records, active, start, end)
	}
}
func ActiveHumanIDs(ids []string) string { return strings.Join(ids, ",") }
