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
func applyAttribution(node *Node, byRun map[string][]AttributionRecord, fallback string, now time.Time) {
	node.startedRecord = earliestStarted(byRun[node.Run.SessionID])
	ownOwner := ""
	if node.Run.Owner != "" {
		ownOwner = node.Run.Harness + ":" + node.Run.Owner
	}
	node.ownerHuman = ownOwner
	if node.parent != nil {
		node.startedRecord = cmp.Or(node.startedRecord, node.parent.startedRecord)
		node.ownerHuman = cmp.Or(node.ownerHuman, node.parent.ownerHuman)
	}
	node.StartedBy = cmp.Or(node.startedRecord, node.ownerHuman, fallback)
	node.StartedByFallback = node.StartedBy != "" && node.startedRecord == "" && ownOwner == ""
	active := map[string]bool{}
	if node.StartedBy != "" {
		active[node.StartedBy] = true
	}
	collectActive(node, byRun, active, node.Run.StartedAt, attributionEnd(node.Run, node.LastRecord, now))
	node.Active = make([]string, 0, len(active))
	for id := range active {
		node.Active = append(node.Active, id)
	}
	sort.Strings(node.Active)
}

// attributionByRun groups records by session id, so each run reads only its own.
func attributionByRun(records []AttributionRecord) map[string][]AttributionRecord {
	out := map[string][]AttributionRecord{}
	for _, record := range records {
		out[record.SessionID] = append(out[record.SessionID], record)
	}
	return out
}
func earliestStarted(records []AttributionRecord) string {
	var at time.Time
	id := ""
	for _, record := range records {
		if record.Role == RoleStarted && record.Human != "" &&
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
func collectActive(node *Node, byRun map[string][]AttributionRecord, active map[string]bool, start, end time.Time) {
	for _, record := range byRun[node.Run.SessionID] {
		if record.Human != "" &&
			!record.At.Before(start) && !record.At.After(end) {
			active[record.id()] = true
		}
	}
	for _, child := range node.Children {
		collectActive(child, byRun, active, start, end)
	}
}
func ActiveHumanIDs(ids []string) string { return strings.Join(ids, ",") }
