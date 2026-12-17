package problems

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"time"
)

// Batch is what one read of the reports file found.
type Batch struct {
	Reports []Report
	// Consumed is the length of the complete lines read, skipped ones included. A last line without its newline is
	// still being written and is left for the next read.
	Consumed int64
	// MidLine says the read ended inside a line longer than the read limit, so the next read skips to its newline.
	MidLine bool
	// Invalid counts lines that did not decode or validate; Old counts valid reports from before the lookback.
	Invalid, Old int
	// Redactions counts the credentials and email addresses replaced.
	Redactions int
}

// Scan reads the complete lines of r, which holds at most limit bytes, keeping valid reports made at or after since.
// When r is full and holds no newline, the line is longer than any valid report: it is consumed as one invalid line
// and the batch is MidLine. Passing that back as midLine skips the line's rest, so no part of it becomes a report.
func Scan(r io.Reader, limit int64, since time.Time, midLine bool) (Batch, error) {
	b := Batch{MidLine: midLine}
	reader := bufio.NewReader(r)
	for {
		raw, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if b.Consumed == 0 && int64(len(raw)) >= limit {
				if !b.MidLine {
					b.Invalid = 1
				}
				b.Consumed, b.MidLine = int64(len(raw)), true
			}
			return b, nil
		}
		if err != nil {
			return b, err
		}
		b.Consumed += int64(len(raw))
		if b.MidLine {
			b.MidLine = false
			continue
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		report, err := Decode(raw)
		switch {
		case err != nil:
			b.Invalid++
		case report.At.Before(since):
			b.Old++
		default:
			b.Redactions += report.Redact()
			b.Reports = append(b.Reports, report)
		}
	}
}
