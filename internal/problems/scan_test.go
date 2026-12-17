package problems

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestScan(t *testing.T) {
	since := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	valid := reportLine(t, nil)
	old := reportLine(t, map[string]any{"at": "2026-04-30T23:59:59Z"})
	redacted := reportLine(t, map[string]any{"summary": "mailed a@b.io"})
	join := func(lines ...[]byte) []byte { return bytes.Join(lines, []byte("\n")) }

	t.Run("complete lines are read and the unfinished last line is left", func(t *testing.T) {
		in := join(valid, []byte("not json"), old, nil, redacted, valid[:10])
		b, err := Scan(bytes.NewReader(in), 1<<20, since, false)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := b.Consumed, int64(len(in)-10); got != want {
			t.Errorf("consumed %d, want %d", got, want)
		}
		if len(b.Reports) != 2 || b.Invalid != 1 || b.Old != 1 || b.Redactions != 1 {
			t.Errorf("got %d reports, %d invalid, %d old, %d redactions; want 2, 1, 1, 1", len(b.Reports), b.Invalid, b.Old, b.Redactions)
		}
		if b.Reports[1].Summary != "mailed "+Redacted {
			t.Errorf("summary %q was not redacted", b.Reports[1].Summary)
		}
	})
	t.Run("a CRLF line is valid", func(t *testing.T) {
		b, err := Scan(bytes.NewReader(append(valid, "\r\n"...)), 1<<20, since, false)
		if err != nil || len(b.Reports) != 1 {
			t.Fatalf("err %v, %d reports", err, len(b.Reports))
		}
	})
	t.Run("a full read without a newline is consumed as one invalid line", func(t *testing.T) {
		in := []byte(strings.Repeat("x", 64))
		b, err := Scan(bytes.NewReader(in), int64(len(in)), since, false)
		if err != nil || b.Consumed != int64(len(in)) || b.Invalid != 1 || !b.MidLine {
			t.Fatalf("err %v, consumed %d, invalid %d; want 64, 1", err, b.Consumed, b.Invalid)
		}
	})
	t.Run("the rest of an overlong line is skipped, not decoded", func(t *testing.T) {
		in := join([]byte(`x"}`+string(valid)), valid, nil)
		b, err := Scan(bytes.NewReader(in), 1<<20, since, true)
		if err != nil || len(b.Reports) != 1 || b.Invalid != 0 || b.MidLine || b.Consumed != int64(len(in)) {
			t.Fatalf("err %v, %d reports, %d invalid, mid-line %v; want 1, 0, false", err, len(b.Reports), b.Invalid, b.MidLine)
		}
	})
	t.Run("a full read inside an overlong line is consumed once as invalid", func(t *testing.T) {
		in := []byte(strings.Repeat("x", 64))
		b, err := Scan(bytes.NewReader(in), int64(len(in)), since, true)
		if err != nil || b.Consumed != int64(len(in)) || b.Invalid != 0 || !b.MidLine {
			t.Fatalf("err %v, consumed %d, invalid %d, mid-line %v; want 64, 0, true", err, b.Consumed, b.Invalid, b.MidLine)
		}
	})
	t.Run("an unfinished line shorter than the limit waits", func(t *testing.T) {
		b, err := Scan(bytes.NewReader(valid), int64(len(valid))+1, since, false)
		if err != nil || b.Consumed != 0 || b.Invalid != 0 {
			t.Fatalf("err %v, consumed %d, invalid %d; want 0, 0", err, b.Consumed, b.Invalid)
		}
	})
}
