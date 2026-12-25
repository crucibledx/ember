package tree

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"
)

// Attribution file formats of config.yaml's attribution.files.
const (
	// FormatEmber lines are {"at","human","source","session_id","role":"started"|"active"}.
	FormatEmber = "ember"
	// FormatLedger lines are the Slack bridge ledger's {"at","event","user","agent"}: the Slack user who launched
	// (event "agent") or wrote to (any other event) the agent session.
	FormatLedger = "ledger"
)

// AttributionFile is one attribution file: Name in FS, shown to users as Path.
type AttributionFile struct {
	Path   string
	Format string
	FS     fs.FS
	Name   string
}

// AttributionLoad reports one read of an attribution file: the records it gave and the bad lines it skipped, or
// why it could not be read.
type AttributionLoad struct {
	Path    string
	Records int
	Skipped int
	Err     error
}

// Attributions holds the records of a set of attribution files, re-reading a file only when its size or
// modification time changes.
type Attributions struct {
	files  []AttributionFile
	cached []attributionCache
}

type attributionCache struct {
	read    bool
	size    int64
	modTime time.Time
	records []AttributionRecord
	err     string
}

// NewAttributions returns the Attributions of files; nothing is read until Load.
func NewAttributions(files []AttributionFile) *Attributions {
	return &Attributions{files: files, cached: make([]attributionCache, len(files))}
}

// Load returns the records of every readable file. It reports each file it read, and a file that became unreadable
// or failed with another error than last time; an unreadable file gives no records and is tried again next Load.
func (a *Attributions) Load() ([]AttributionRecord, []AttributionLoad) {
	var records []AttributionRecord
	var loads []AttributionLoad
	for i := range a.files {
		if load, changed := a.refresh(i); changed {
			loads = append(loads, load)
		}
		records = append(records, a.cached[i].records...)
	}
	return records, loads
}

func (a *Attributions) refresh(i int) (AttributionLoad, bool) {
	file, cache := a.files[i], &a.cached[i]
	load := AttributionLoad{Path: file.Path}
	info, err := fs.Stat(file.FS, file.Name)
	if err == nil && cache.read && info.Size() == cache.size && info.ModTime().Equal(cache.modTime) {
		return load, false
	}
	var records []AttributionRecord
	if err == nil {
		records, load.Skipped, err = readAttribution(file)
	}
	if err != nil {
		load.Err = fmt.Errorf("read attribution file %s: %w", file.Path, err)
		changed := cache.err != load.Err.Error()
		*cache = attributionCache{err: load.Err.Error()}
		return load, changed
	}
	*cache = attributionCache{read: true, size: info.Size(), modTime: info.ModTime(), records: records}
	load.Records = len(records)
	return load, true
}

func readAttribution(file AttributionFile) ([]AttributionRecord, int, error) {
	f, err := file.FS.Open(file.Name)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	return ParseAttribution(f, file.Format)
}

// ParseAttribution reads the records of one attribution file in format. A line that is not a record of the format
// is skipped and counted; a ledger line naming no session or no user is not about attribution and is skipped
// without counting, as is an unfinished last line (no newline yet) that does not parse.
func ParseAttribution(r io.Reader, format string) ([]AttributionRecord, int, error) {
	parse := map[string]func([]byte) (AttributionRecord, bool, error){FormatEmber: emberLine, FormatLedger: ledgerLine}[format]
	if parse == nil {
		return nil, 0, fmt.Errorf("unknown attribution format %q; use %s or %s", format, FormatEmber, FormatLedger)
	}
	var records []AttributionRecord
	skipped := 0
	reader := bufio.NewReader(r)
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, 0, readErr
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			record, ok, err := parse(trimmed)
			switch {
			case err == nil && ok:
				records = append(records, record)
			case err != nil && !errors.Is(readErr, io.EOF):
				skipped++
			}
		}
		if readErr != nil {
			return records, skipped, nil
		}
	}
}

var errBadLine = errors.New("not an attribution record")

func emberLine(line []byte) (AttributionRecord, bool, error) {
	var l struct {
		At        string `json:"at"`
		Human     string `json:"human"`
		Source    string `json:"source"`
		SessionID string `json:"session_id"`
		Role      string `json:"role"`
	}
	if err := json.Unmarshal(line, &l); err != nil {
		return AttributionRecord{}, false, err
	}
	at, err := time.Parse(time.RFC3339Nano, l.At)
	if err != nil || l.Human == "" || l.Source == "" || l.SessionID == "" || l.Role != RoleStarted && l.Role != RoleActive {
		return AttributionRecord{}, false, errBadLine
	}
	return AttributionRecord{At: at, Human: l.Human, Source: l.Source, SessionID: l.SessionID, Role: l.Role}, true, nil
}

func ledgerLine(line []byte) (AttributionRecord, bool, error) {
	var l struct {
		At    string `json:"at"`
		Event string `json:"event"`
		User  string `json:"user"`
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal(line, &l); err != nil {
		return AttributionRecord{}, false, err
	}
	if l.Agent == "" || l.User == "" {
		return AttributionRecord{}, false, nil
	}
	at, err := time.Parse(time.RFC3339Nano, l.At)
	if err != nil {
		return AttributionRecord{}, false, errBadLine
	}
	role := RoleActive
	if l.Event == "agent" {
		role = RoleStarted
	}
	return AttributionRecord{At: at, Human: l.User, Source: "slack", SessionID: l.Agent, Role: role}, true, nil
}
