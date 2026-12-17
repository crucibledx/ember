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
	// Invalid counts lines that did not decode or validate; Old counts valid reports from before the lookback.
	Invalid, Old int
	// Redactions counts the credentials and email addresses replaced.
	Redactions int
}

// Scan reads the complete lines of r, which holds at most limit bytes, keeping valid reports made at or after since.
// When r is full and holds no newline, the line is longer than any valid report: it is consumed as invalid, and its
// rest, which ends at a newline, fails to decode on the next read.
func Scan(r io.Reader, limit int64, since time.Time) (Batch, error) {
	var b Batch
	reader := bufio.NewReader(r)
	for {
		raw, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if b.Consumed == 0 && int64(len(raw)) >= limit {
				b.Consumed, b.Invalid = int64(len(raw)), 1
			}
			return b, nil
		}
		if err != nil {
			return b, err
		}
		b.Consumed += int64(len(raw))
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
