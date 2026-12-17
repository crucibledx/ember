// Package problems turns workstream problem reports, one JSON object per line, into OTel log records.
package problems

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Report is one validated problem report.
type Report struct {
	At         time.Time
	Workstream string
	Agent      string
	Kind       string
	Name       string
	Summary    string
	Fixed      bool
	Fix        string
	Link       string
}

// line is the wire form. Unknown fields are ignored, since writers may add fields but never rename or retype them.
type line struct {
	At      string  `json:"at"`
	WS      string  `json:"ws"`
	Agent   string  `json:"agent"`
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Summary string  `json:"summary"`
	Fixed   *bool   `json:"fixed"`
	Fix     string  `json:"fix"`
	Link    *string `json:"link"`
}

// nameLimit and textLimit are the longest name and the longest summary, fix or link, in characters.
const nameLimit, textLimit = 100, 500

var (
	enumValue = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)
	sessionID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// Decode parses and validates one line. The error names the field, never its value.
func Decode(raw []byte) (Report, error) {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil {
		return Report{}, errors.New("not a JSON object")
	}
	at, err := time.Parse(time.RFC3339, l.At)
	if err != nil {
		return Report{}, errors.New("at: not an RFC 3339 time")
	}
	r := Report{At: at, Workstream: l.WS, Agent: l.Agent, Kind: l.Kind, Name: l.Name, Summary: l.Summary, Fix: l.Fix}
	if l.Fixed == nil {
		return Report{}, errors.New("fixed: required")
	}
	r.Fixed = *l.Fixed
	if l.Link != nil {
		r.Link = *l.Link
	}
	return r, r.validate()
}

func (r Report) validate() error {
	if !enumValue.MatchString(r.Workstream) {
		return errors.New("ws: required, lowercase letters")
	}
	if !enumValue.MatchString(r.Kind) {
		return errors.New("kind: required, lowercase letters")
	}
	if !sessionID.MatchString(r.Agent) {
		return errors.New("agent: required, a session id")
	}
	for _, f := range []struct {
		name, value string
		limit       int
		required    bool
	}{{"name", r.Name, nameLimit, true}, {"summary", r.Summary, textLimit, true}, {"fix", r.Fix, textLimit, true},
		{"link", r.Link, textLimit, false}} {
		if err := text(f.value, f.limit, f.required); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
	}
	if r.Link != "" && !validLink(r.Link) {
		return errors.New("link: not an https URL")
	}
	return nil
}

func validLink(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

func text(value string, limit int, required bool) error {
	switch {
	case value == "" && required:
		return errors.New("required")
	case !utf8.ValidString(value):
		return errors.New("not UTF-8")
	case utf8.RuneCountInString(value) > limit:
		return fmt.Errorf("longer than %d characters", limit)
	case strings.IndexFunc(value, func(c rune) bool { return unicode.IsControl(c) || c == '\u2028' || c == '\u2029' }) >= 0:
		return errors.New("not a single line")
	}
	return nil
}
