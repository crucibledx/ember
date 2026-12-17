package problems

import (
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/crucibledx/ember/internal/emit"
)

func TestLogs(t *testing.T) {
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	now := at.Add(time.Minute)
	reports := []Report{
		{At: at, Workstream: "ember", Agent: "known", Kind: "tool", Name: "gh body", Summary: "drops the body",
			Fix: "use a file", Link: "https://github.com/o/r/pull/1"},
		{At: at, Workstream: "ember", Agent: "unknown", Kind: "ci", Name: "402", Summary: "billing", Fixed: true, Fix: "rerun"},
	}
	runs := func(id string) (Run, bool) {
		return Run{Harness: "fake", WorkstreamID: "root-session", WorkID: "ember#16"}, id == "known"
	}
	logs := Logs(reports, emit.Resource{Version: "1.2.3", HostName: "h", OSType: "darwin", HostArch: "arm64"}, runs, now)

	resource := logs.ResourceLogs().At(0).Resource()
	wantAttrs(t, "resource", resource.Attributes(), map[string]any{
		"service.name": "ember", "service.version": "1.2.3", "host.name": "h", "os.type": "darwin", "host.arch": "arm64",
	})
	records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	if records.Len() != 2 {
		t.Fatalf("%d records, want 2", records.Len())
	}
	first, second := records.At(0), records.At(1)
	if first.Timestamp().AsTime() != at || first.ObservedTimestamp().AsTime() != now {
		t.Errorf("timestamps %v, %v; want the report's time and now", first.Timestamp(), first.ObservedTimestamp())
	}
	if first.SeverityNumber() != plog.SeverityNumberWarn || second.SeverityNumber() != plog.SeverityNumberInfo {
		t.Errorf("severities %v, %v; want WARN for an open problem, INFO for a fixed one", first.SeverityText(), second.SeverityText())
	}
	if first.Body().Str() != "drops the body" {
		t.Errorf("body %q, want the summary", first.Body().Str())
	}
	wantAttrs(t, "known agent", first.Attributes(), map[string]any{
		"event.name": Event, "session.id": "known", "ember.problem.workstream": "ember", "ember.problem.kind": "tool",
		"ember.problem.name": "gh body", "ember.problem.fix": "use a file", "ember.problem.link": "https://github.com/o/r/pull/1",
		"ember.problem.fixed": false, "ember.harness": "fake", "ember.workstream.id": "root-session", "ember.work.id": "ember#16",
	})
	wantAttrs(t, "unknown agent", second.Attributes(), map[string]any{
		"event.name": Event, "session.id": "unknown", "ember.problem.workstream": "ember", "ember.problem.kind": "ci",
		"ember.problem.name": "402", "ember.problem.fix": "rerun", "ember.problem.fixed": true,
	})
}

func TestAdmit(t *testing.T) {
	report := Report{At: time.Now(), Workstream: "ember", Agent: "agent-1", Kind: "tool", Name: "n", Summary: "s", Fix: "f"}
	record := func(edit func(plog.LogRecord)) (pcommon.Resource, plog.LogRecord) {
		logs := Logs([]Report{report}, emit.Resource{}, func(string) (Run, bool) { return Run{}, false }, time.Now())
		rl := logs.ResourceLogs().At(0)
		r := rl.ScopeLogs().At(0).LogRecords().At(0)
		edit(r)
		return rl.Resource(), r
	}
	t.Run("a valid report is admitted and redacted", func(t *testing.T) {
		resource, r := record(func(r plog.LogRecord) {
			r.Body().SetStr("mailed nazar@example.com")
			r.Attributes().PutStr("ember.problem.fix", "ask nazar@example.com")
		})
		if !Admit(resource, r) {
			t.Fatal("a valid report was not admitted")
		}
		if fix, _ := r.Attributes().Get("ember.problem.fix"); r.Body().Str() != "mailed "+Redacted || fix.Str() != "ask "+Redacted {
			t.Errorf("body %q, fix %q; want both redacted", r.Body().Str(), fix.Str())
		}
	})
	t.Run("a link the redaction drops is removed from the record, on every pass", func(t *testing.T) {
		resource, r := record(func(r plog.LogRecord) {
			r.Attributes().PutStr("ember.problem.link", "https://hooks.slack.com/services/"+strings.Repeat("x", 24))
		})
		for pass := range 2 {
			if !Admit(resource, r) {
				t.Fatalf("pass %d: not admitted", pass+1)
			}
			if link, ok := r.Attributes().Get("ember.problem.link"); ok {
				t.Fatalf("pass %d: link %q kept", pass+1, link.AsString())
			}
		}
	})
	t.Run("a non-string link is removed", func(t *testing.T) {
		resource, r := record(func(r plog.LogRecord) { r.Attributes().PutEmptyMap("ember.problem.link").PutStr("u", "a@b.io") })
		if !Admit(resource, r) {
			t.Fatal("not admitted")
		}
		if _, ok := r.Attributes().Get("ember.problem.link"); ok {
			t.Error("the map link was kept")
		}
	})
	for name, edit := range map[string]func(plog.LogRecord){
		"another Ember event":   func(r plog.LogRecord) { r.Attributes().PutStr("event.name", "ember.tool") },
		"no event name":         func(r plog.LogRecord) { r.Attributes().Remove("event.name") },
		"a two-line body":       func(r plog.LogRecord) { r.Body().SetStr("one\ntwo") },
		"a long body":           func(r plog.LogRecord) { r.Body().SetStr(strings.Repeat("x", 501)) },
		"a map body":            func(r plog.LogRecord) { r.Body().SetEmptyMap() },
		"no fixed":              func(r plog.LogRecord) { r.Attributes().Remove("ember.problem.fixed") },
		"a string fixed":        func(r plog.LogRecord) { r.Attributes().PutStr("ember.problem.fixed", "false") },
		"no kind":               func(r plog.LogRecord) { r.Attributes().Remove("ember.problem.kind") },
		"an http link":          func(r plog.LogRecord) { r.Attributes().PutStr("ember.problem.link", "http://example.com") },
		"a session id with a @": func(r plog.LogRecord) { r.Attributes().PutStr("session.id", "a@b") },
	} {
		t.Run(name+" is not admitted", func(t *testing.T) {
			resource, r := record(edit)
			if Admit(resource, r) {
				t.Error("admitted")
			}
		})
	}
	t.Run("a report on a harness resource is not admitted", func(t *testing.T) {
		resource, r := record(func(plog.LogRecord) {})
		resource.Attributes().PutStr("service.name", "fake")
		if Admit(resource, r) {
			t.Error("admitted")
		}
		resource.Attributes().Remove("service.name")
		if Admit(resource, r) {
			t.Error("admitted without a service name")
		}
	})
}
func wantAttrs(t *testing.T, what string, got pcommon.Map, want map[string]any) {
	t.Helper()
	if got.Len() != len(want) {
		t.Errorf("%s: %d attributes, want %d: %v", what, got.Len(), len(want), got.AsRaw())
	}
	for k, v := range want {
		if value, ok := got.Get(k); !ok || value.AsRaw() != v {
			t.Errorf("%s: %s = %v, want %v", what, k, value.AsRaw(), v)
		}
	}
}
