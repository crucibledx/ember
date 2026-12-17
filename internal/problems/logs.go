package problems

import (
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/crucibledx/ember/internal/emit"
)

// Event is the event.name of a problem report's log record.
const Event = "ember.problem"

// Run is what Ember knows about the run of a report's agent, so a report joins that run's telemetry.
type Run struct {
	Harness, WorkstreamID, WorkID string
}

// Runs looks up the run of a session id.
type Runs func(sessionID string) (Run, bool)

// Logs builds one log record per report on Ember's own resource. The body is the summary; the record carries the
// agent's session id and, when Ember knows that run, its harness, workstream id and work id.
func Logs(reports []Report, resource emit.Resource, runs Runs, now time.Time) plog.Logs {
	out := plog.NewLogs()
	rl := out.ResourceLogs().AppendEmpty()
	putStrings(rl.Resource().Attributes(), "service.name", "ember", "service.version", resource.Version,
		"host.name", resource.HostName, "os.type", resource.OSType, "host.arch", resource.HostArch)
	scope := rl.ScopeLogs().AppendEmpty()
	scope.Scope().SetName("ember")
	scope.Scope().SetVersion(resource.Version)
	for _, r := range reports {
		record := scope.LogRecords().AppendEmpty()
		record.SetTimestamp(pcommon.NewTimestampFromTime(r.At))
		record.SetObservedTimestamp(pcommon.NewTimestampFromTime(now))
		record.SetSeverityNumber(plog.SeverityNumberWarn)
		record.SetSeverityText("WARN")
		if r.Fixed {
			record.SetSeverityNumber(plog.SeverityNumberInfo)
			record.SetSeverityText("INFO")
		}
		record.Body().SetStr(r.Summary)
		attrs := record.Attributes()
		putStrings(attrs, "event.name", Event, "session.id", r.Agent, "ember.problem.workstream", r.Workstream,
			"ember.problem.kind", r.Kind, "ember.problem.name", r.Name, "ember.problem.fix", r.Fix,
			"ember.problem.link", r.Link)
		attrs.PutBool("ember.problem.fixed", r.Fixed)
		if run, ok := runs(r.Agent); ok {
			putStrings(attrs, "ember.harness", run.Harness, "ember.workstream.id", run.WorkstreamID,
				"ember.work.id", run.WorkID)
		}
	}
	return out
}

// IsReport tells a problem report's record, on Ember's own resource, from other log records.
func IsReport(resource pcommon.Resource, record plog.LogRecord) bool {
	service, _ := resource.Attributes().Get("service.name")
	event, _ := record.Attributes().Get("event.name")
	return service.Str() == "ember" && event.Str() == Event
}

func putStrings(attrs pcommon.Map, pairs ...string) {
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			attrs.PutStr(pairs[i], pairs[i+1])
		}
	}
}
