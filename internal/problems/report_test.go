package problems

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// reportLine is a valid report line with fields replaced or, for a nil value, removed.
func reportLine(t *testing.T, edits map[string]any) []byte {
	t.Helper()
	fields := map[string]any{
		"at": "2026-05-01T10:00:00Z", "ws": "ember", "agent": "a0fcf236-3ddb", "kind": "tool", "name": "gh body",
		"summary": "gh pr edit drops the body", "fixed": false, "fix": "pass the body as a file", "link": nil,
	}
	for k, v := range edits {
		if v == nil {
			delete(fields, k)
			continue
		}
		fields[k] = v
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDecode(t *testing.T) {
	t.Run("a valid line keeps every field and ignores unknown ones", func(t *testing.T) {
		got, err := Decode(reportLine(t, map[string]any{"fixed": true, "link": "https://github.com/o/r/pull/1", "extra": 1}))
		if err != nil {
			t.Fatal(err)
		}
		want := Report{At: time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC), Workstream: "ember", Agent: "a0fcf236-3ddb",
			Kind: "tool", Name: "gh body", Summary: "gh pr edit drops the body", Fixed: true,
			Fix: "pass the body as a file", Link: "https://github.com/o/r/pull/1"}
		if !got.At.Equal(want.At) {
			t.Errorf("at = %v, want %v", got.At, want.At)
		}
		got.At = want.At
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
	secret := "s3cret-value"
	for _, tc := range []struct {
		name  string
		raw   []byte
		error string
	}{
		{"not JSON", []byte("{" + secret), "not a JSON object"},
		{"a JSON array", []byte(`["` + secret + `"]`), "not a JSON object"},
		{"a bad time", reportLine(t, map[string]any{"at": secret}), "at: not an RFC 3339 time"},
		{"no fixed", reportLine(t, map[string]any{"fixed": nil}), "fixed: required"},
		{"a capital workstream", reportLine(t, map[string]any{"ws": "Ember"}), "ws: required"},
		{"no kind", reportLine(t, map[string]any{"kind": ""}), "kind: required"},
		{"an agent that is not a session id", reportLine(t, map[string]any{"agent": "smith@" + secret}), "agent: required, a session id"},
		{"no name", reportLine(t, map[string]any{"name": nil}), "name: required"},
		{"a long name", reportLine(t, map[string]any{"name": strings.Repeat("é", 101)}), "name: longer than 100 characters"},
		{"a long summary", reportLine(t, map[string]any{"summary": strings.Repeat("x", 501)}), "summary: longer than 500 characters"},
		{"a two-line fix", reportLine(t, map[string]any{"fix": "one\n" + secret}), "fix: not a single line"},
		{"a line separator", reportLine(t, map[string]any{"summary": "one\u2028two"}), "summary: not a single line"},
		{"an http link", reportLine(t, map[string]any{"link": "http://example.com/" + secret}), "link: not an https URL"},
		{"a link without a host", reportLine(t, map[string]any{"link": "https:///" + secret}), "link: not an https URL"},
		{"a link of the wrong type", reportLine(t, map[string]any{"link": 1}), "not a JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.error) {
				t.Fatalf("err %v, want %q", err, tc.error)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error shows the value: %v", err)
			}
		})
	}
	t.Run("names of exactly 100 characters are valid", func(t *testing.T) {
		if _, err := Decode(reportLine(t, map[string]any{"name": strings.Repeat("é", 100)})); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRedact(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		count          int
	}{
		{"prose stays", "token: expired after the session ended", "token: expired after the session ended", 0},
		{"a GitHub token", "push failed with ghp_" + strings.Repeat("a", 36), "push failed with [redacted]", 1},
		{"a fine-grained token", "github_pat_" + strings.Repeat("A1", 15) + " leaked", "[redacted] leaked", 1},
		{"an API key", "OPENAI sk-" + strings.Repeat("x", 24), "OPENAI [redacted]", 1},
		{"an AWS key", "AKIA" + strings.Repeat("Z", 16), "[redacted]", 1},
		{"a Slack token", "xoxb-" + strings.Repeat("x", 12), "[redacted]", 1},
		{"a Slack webhook", "posted to https://hooks.slack.com/services/" + strings.Repeat("x", 24), "posted to https://[redacted]", 1},
		{"a private key without its end", "-----BEGIN RSA PRIVATE KEY----- MII", "[redacted]", 1},
		{"a private key block", "key -----BEGIN OPENSSH PRIVATE KEY-----" + strings.Repeat("A", 40) + "-----END OPENSSH PRIVATE KEY----- done", "key [redacted] done", 1},
		{"a bearer token", "sent Bearer abcdefghijklmnop123", "sent [redacted]", 1},
		{"an email address", "mailed nazar@example.com twice", "mailed [redacted] twice", 1},
		{"a key=value with a digit", "set password=hunter2hunter2hunter2", "set password=[redacted]", 1},
		{"a key=value without a digit", "set password=correcthorsebatterystaple", "set password=correcthorsebatterystaple", 0},
		{"two secrets", "a@b.io and c@d.io", "[redacted] and [redacted]", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{Summary: tc.in}
			if n := r.Redact(); n != tc.count || r.Summary != tc.want {
				t.Errorf("Redact(%q) = %q, %d; want %q, %d", tc.in, r.Summary, n, tc.want, tc.count)
			}
		})
	}
	t.Run("every text field is redacted", func(t *testing.T) {
		r := Report{Name: "a@b.io", Summary: "c@d.io", Fix: "e@f.io", Link: "https://x.io/?u=g@h.io", Agent: "a@b.io"}
		if n := r.Redact(); n != 4 || r.Name != Redacted || r.Fix != Redacted || r.Link != "https://x.io/?u="+Redacted {
			t.Errorf("got %+v, %d redactions", r, n)
		}
	})
}
func TestRedactKeepsAReportValid(t *testing.T) {
	email := " a@b.io"
	r := Report{Workstream: "ember", Agent: "agent-1", Kind: "tool",
		Name:    strings.Repeat("x", nameLimit-len(email)) + email,
		Summary: strings.Repeat("x", textLimit-len(email)) + email,
		Fix:     strings.Repeat("é", textLimit-len(email)) + email,
		Link:    "https://hooks.slack.com/services/" + strings.Repeat("x", 24)}
	if err := r.validate(); err != nil {
		t.Fatalf("the input is not valid: %v", err)
	}
	if n := r.Redact(); n != 4 {
		t.Errorf("%d redactions, want 4", n)
	}
	if err := r.validate(); err != nil {
		t.Fatalf("redaction made the report invalid: %v", err)
	}
	if r.Link != "" || strings.Contains(r.Summary, "@") || !strings.HasPrefix(r.Summary, strings.Repeat("x", 490)) {
		t.Errorf("link %q, summary %q; want the link dropped and the summary kept, redacted", r.Link, r.Summary)
	}
	for _, link := range []string{"https://nazar@example.com/x", "https://x.io/" + strings.Repeat("a", 480) + "?u=a@b.io"} {
		r := Report{Link: link}
		r.Redact()
		if r.Link != "" {
			t.Errorf("Redact(%q) kept link %q; want a link redaction breaks or lengthens past the limit dropped", link, r.Link)
		}
	}
	kept := Report{Link: "https://x.io/?u=a@b.io"}
	kept.Redact()
	if kept.Link != "https://x.io/?u="+Redacted {
		t.Errorf("link %q, want its query redacted", kept.Link)
	}
}
