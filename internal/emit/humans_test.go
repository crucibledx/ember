package emit_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/tree"
)

// TestHumans checks the ember.human.* keys go on segment spans and ember.lineage, and only there (spec §8.1).
func TestHumans(t *testing.T) {
	o := options()
	o.Attribution = []tree.AttributionRecord{
		{At: start, Human: "U1", Source: "slack", SessionID: "one", Role: tree.RoleStarted},
		{At: start.Add(90 * time.Second), Human: "U2", Source: "slack", SessionID: "one", Role: tree.RoleActive},
	}
	f := forest(o, run("one"))
	want := map[string]string{"ember.human.started_by": "slack:U1", "ember.human.active": "slack:U1,slack:U2"}
	segments := 0
	for _, resource := range emit.Traces(f, emit.Config{}).ResourceSpans().All() {
		for _, span := range resource.ScopeSpans().At(0).Spans().All() {
			isSegment := strings.HasPrefix(span.Name(), "invoke_agent ")
			if isSegment {
				segments++
			}
			for key, value := range want {
				got, ok := span.Attributes().Get(key)
				switch {
				case isSegment && (!ok || got.Str() != value):
					t.Errorf("segment span %s: %s = %v, want %q", span.Name(), key, got.AsRaw(), value)
				case !isSegment && ok:
					t.Errorf("span %s has %s", span.Name(), key)
				}
			}
		}
	}
	if segments == 0 {
		t.Fatal("no segment spans")
	}
	lineage := metric(emit.Metrics(f, emit.Config{}, o.Now), "one", "ember.lineage").Gauge().DataPoints().At(0).Attributes()
	for key, value := range want {
		got, _ := lineage.Get(key)
		eq(t, got.AsString(), value)
	}
	for _, resource := range emit.Logs(f, emit.Config{}).ResourceLogs().All() {
		for _, record := range resource.ScopeLogs().At(0).LogRecords().All() {
			for key := range record.Attributes().All() {
				if strings.HasPrefix(key, "ember.human.") {
					t.Errorf("log record %v has %s", record.EventName(), key)
				}
			}
		}
	}
}
