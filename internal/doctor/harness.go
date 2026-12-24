package doctor

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/setup"
)

// harnessDoctor checks one registered adapter.
type harnessDoctor struct {
	*doctor
	adapter   harness.Adapter
	name      string
	detection harness.Detection
	// grace is sessions.native_grace: how long a new session may run before its native telemetry is expected.
	grace time.Duration
	// mismatches are the base settings not in place, read when the harness is detected.
	mismatches  []setup.Mismatch
	mismatchErr error
	// managed are the values an organization's managed settings set instead of setup; project are the project
	// settings in the working directory that win over setup's.
	managed []setup.Conflict
	project []setup.Mismatch
	// base are the settings setup writes for the current config, content ones excepted; content are those that keep
	// content capture off; app are the ones only --factory-app writes. Settings of files only --factory-app writes are
	// in base and content only when a setup wrote that file.
	base, content, app []harness.Change
}

// harnesses checks every registered adapter, detected or not. Without a config only the session files are checked.
func (d *doctor) harnesses(cfg *config.Config, mine *Agent) []Check {
	var checks []Check
	for _, adapter := range d.req.Adapters {
		h := &harnessDoctor{doctor: d, adapter: adapter, name: adapter.Name(), detection: adapter.Detect(d.req.Env)}
		runs, sessions, parser := h.sessions()
		if cfg == nil {
			checks = append(checks, sessions, parser)
			continue
		}
		h.plan(*cfg)
		if h.detection.Installed {
			h.mismatchErr = h.readSettings()
		}
		checks = append(checks, h.setupCheck(), sessions, parser, h.native(runs, mine), h.contentCheck())
	}
	return checks
}

func (h *harnessDoctor) plan(cfg config.Config) {
	h.grace = cfg.Sessions.NativeGrace
	setupFor := func(app, content bool) []harness.Change {
		opts := harness.SetupOptions{ListenHTTP: cfg.Listen.HTTP, FactoryApp: app, Content: content}
		return slices.DeleteFunc(h.adapter.Setup(h.req.Env, opts), func(c harness.Change) bool {
			return len(c.OS) > 0 && !slices.Contains(c.OS, h.req.Env.OS)
		})
	}
	withoutApp := append(setupFor(false, false), setupFor(false, true)...)
	isApp := func(c harness.Change) bool { return !containsChange(withoutApp, c) }
	notApplied := func(c harness.Change) bool { return isApp(c) && !slices.Contains(h.setups.Files, c.Path) }
	all := setupFor(true, cfg.Privacy.Content)
	contentOff := minus(setupFor(true, false), setupFor(true, true))
	h.base = slices.DeleteFunc(minus(all, contentOff), notApplied)
	h.content = slices.DeleteFunc(contentOff, notApplied)
	h.app = slices.DeleteFunc(slices.Clone(all), func(c harness.Change) bool { return !isApp(c) })
}

// readSettings leaves out of base what managed settings decide, then reads which base settings are not in place and
// which project settings win over them.
func (h *harnessDoctor) readSettings() error {
	var err error
	if h.base, h.managed, err = setup.Unmanaged(h.files, h.base); err != nil {
		return err
	}
	if h.mismatches, err = setup.Check(h.req.EmberHome, h.req.Env, h.files, h.base); err != nil {
		return err
	}
	overrides, err := setup.Overrides(h.req.Env, h.files, h.base)
	h.project = slices.DeleteFunc(overrides, func(m setup.Mismatch) bool { return !slices.Contains(m.Change.Overrides, m.Where) })
	return err
}

func (h *harnessDoctor) check(id string, status Status, msg, fix string) Check {
	return Check{ID: id + "." + h.name, Status: status, Message: msg, Fix: fix}
}

// setupCheck warns only when none of the settings is set at all; a value another tool wrote fails, since rerunning
// setup without --force stops at it.
func (h *harnessDoctor) setupCheck() Check {
	switch {
	case !h.detection.Installed:
		return h.check("setup", OK, "not detected, so setup leaves it alone", "")
	case h.setupsErr != nil:
		return h.check("setup", Fail, h.setupsErr.Error(), "fix or remove the backup named above")
	case h.mismatchErr != nil:
		return h.check("setup", Fail, "cannot read its settings: "+h.mismatchErr.Error(), "make the file readable by this user")
	case len(h.mismatches) == 0 && len(h.managed)+len(h.project) > 0:
		return h.overruled()
	case len(h.mismatches) == 0:
		return h.check("setup", OK, fmt.Sprintf("setup is applied (%d settings match)", len(h.base)), "")
	case !slices.ContainsFunc(h.mismatches, func(m setup.Mismatch) bool { return m.Current != "" }) && len(h.mismatches) == len(h.base):
		return h.check("setup", Warn, fmt.Sprintf("setup is not applied: none of its %d settings is in place", len(h.base)),
			"run ember setup --harness "+h.name)
	}
	return h.check("setup", Fail, "settings differ from setup: "+describe(h.mismatches),
		"rerun ember setup (with --force to replace a value another tool wrote)")
}

// overruled warns about the settings that win over setup's: the harness still writes the session files the tree is
// built from.
func (h *harnessDoctor) overruled() Check {
	var parts, fixes []string
	for _, m := range h.managed {
		parts = append(parts, fmt.Sprintf("%s in %s is %q, so it sends those signals there", m.Key, m.File, shownValue(m.Current)))
		fixes = append(fixes, "ask whoever manages "+m.File+" to point it at Ember")
	}
	if len(h.project) > 0 {
		parts = append(parts, describe(h.project))
		fixes = append(fixes, "remove those keys from the project settings named, or start "+h.name+" in another directory")
	}
	return h.check("setup", Warn, "setup is applied, but settings it does not write win over it: "+strings.Join(parts, "; "),
		strings.Join(slices.Compact(fixes), "; "))
}

// setUp reports whether setup wrote this harness's settings: some of them are in place.
func (h *harnessDoctor) setUp() bool {
	return h.detection.Installed && h.mismatchErr == nil && len(h.mismatches) < len(h.base)
}

// sessions parses every session and returns the runs with the sessions and parser checks.
func (h *harnessDoctor) sessions() ([]harness.Run, Check, Check) {
	refs, err := h.adapter.Sessions(h.req.Env)
	if err != nil {
		return nil, h.check("sessions", Fail, "cannot list sessions: "+err.Error(), h.readableFix()),
			h.check("parser", OK, "no sessions to parse", "")
	}
	var runs []harness.Run
	var records, skipped, unreadable int
	var firstErr error
	seen := map[string]bool{}
	for _, ref := range refs {
		if seen[ref.RunID] {
			continue
		}
		seen[ref.RunID] = true
		run, err := h.adapter.Parse(h.req.Env.FS, ref)
		var pathErr *fs.PathError
		switch {
		case errors.Is(err, harness.ErrNoRecords):
			// Nothing to start a run from yet, but what was skipped on the way still counts.
			records, skipped = records+run.Records, skipped+run.Skipped
		case errors.As(err, &pathErr):
			unreadable++
			firstErr = cmp.Or(firstErr, err)
		case err != nil:
			// A session that does not parse at all counts as one skipped record.
			records, skipped = records+1, skipped+1
		default:
			runs = append(runs, run)
			records, skipped = records+run.Records, skipped+run.Skipped
		}
	}
	sessions := h.check("sessions", OK, fmt.Sprintf("%d sessions readable", len(seen)), "")
	if unreadable > 0 {
		sessions = h.check("sessions", Fail, fmt.Sprintf("cannot read %d of %d sessions: %v", unreadable, len(seen), firstErr), h.readableFix())
	}
	return runs, sessions, h.parserCheck(records, skipped)
}

func (h *harnessDoctor) readableFix() string {
	return "make the session files readable by the user who runs Ember: " + strings.Join(h.detection.SessionPaths, ", ")
}

func (h *harnessDoctor) parserCheck(records, skipped int) Check {
	if records == 0 {
		return h.check("parser", OK, "no records to parse", "")
	}
	share := fmt.Sprintf("skipped %d of %d records (%.1f%%)", skipped, records, 100*float64(skipped)/float64(records))
	if skipped*100 <= records*5 {
		return h.check("parser", OK, share, "")
	}
	version := strings.TrimSpace(h.name + " " + h.detection.Version)
	if h.detection.Version == "" {
		version = h.name + " (version unknown)"
	}
	return h.check("parser", Warn, fmt.Sprintf("%s in sessions of %s: its session format may have changed", share, version),
		fmt.Sprintf("update Ember, or report %s so the parser learns its format; Ember skips what it cannot read", version))
}

// native warns, not fails, when no native telemetry arrived since a session started after the latest setup: the tree
// built from the session files still works. Sessions younger than sessions.native_grace are not counted yet.
func (h *harnessDoctor) native(runs []harness.Run, mine *Agent) Check {
	applied := h.setups.Latest
	if applied.IsZero() || !h.setUp() {
		return h.check("native", OK, "setup is not applied to it, so no native telemetry is expected", "")
	}
	settled := h.req.Now.Add(-h.grace)
	var newest time.Time
	count := 0
	for _, run := range runs {
		if run.StartedAt.After(applied) && !run.StartedAt.After(settled) {
			count++
			newest = later(newest, run.StartedAt)
		}
	}
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	switch {
	case count == 0:
		return h.check("native", OK, fmt.Sprintf("no session started since setup was applied at %s, other than in the last %s "+
			"(sessions.native_grace)", at(applied), h.grace), "")
	case mine == nil:
		return h.check("native", Warn, fmt.Sprintf("%d sessions started since setup was applied at %s, but your Ember is not "+
			"answering, so whether native telemetry arrives is unknown", count, at(applied)), "start Ember: ember up")
	}
	if seen := mine.NativeLastSeen[h.name]; !seen.IsZero() && !seen.Before(newest) {
		return h.check("native", OK, "native telemetry last seen at "+at(seen), "")
	}
	return h.check("native", Warn, fmt.Sprintf("no native telemetry since the session started at %s (setup was applied at %s); "+
		"Ember still builds the tree from the session files", at(newest), at(applied)), h.missingStep())
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// missingStep names what keeps a harness from sending Ember native telemetry: a value that overrides Ember's, shell
// environment never loaded, the --factory-app settings missing, or, when none of those shows, a harness not restarted.
func (h *harnessDoctor) missingStep() string {
	var steps []string
	for _, m := range h.managed {
		steps = append(steps, fmt.Sprintf("ask whoever manages %s to point %s at Ember; it overrides Ember's", m.File, m.Key))
	}
	if overrides, err := setup.Overrides(h.req.Env, h.files, h.base); err == nil {
		for _, o := range overrides {
			steps = append(steps, fmt.Sprintf("remove the setting that gives %s another value (%s); it overrides Ember's",
				o.Change.Key, o.Where))
		}
	}
	unsourced := slices.ContainsFunc(h.base, func(c harness.Change) bool {
		return c.Target == harness.EnvShell && h.req.Env.Getenv(c.Key) == ""
	})
	if unsourced {
		script := filepath.Join(h.req.EmberHome, "env.sh")
		if h.req.Env.OS == "windows" {
			script = filepath.Join(h.req.EmberHome, "env.ps1")
		}
		steps = append(steps, "run "+setup.SourceLine(script)+" in the shell that starts it, or rerun ember setup --profile")
	}
	if mismatches, err := setup.Check(h.req.EmberHome, h.req.Env, h.files, h.app); err == nil && len(mismatches) > 0 {
		step := "rerun ember setup --factory-app"
		if note := mismatches[0].Change.Note; note != "" {
			step += ", then " + note
		}
		steps = append(steps, step)
	}
	if len(steps) == 0 {
		return "restart " + h.name + ", and any app or daemon that starts it, so it reads Ember's settings"
	}
	return strings.Join(steps, "; ")
}

func (h *harnessDoctor) contentCheck() Check {
	switch {
	case !h.detection.Installed:
		return h.check("content", OK, "not detected", "")
	case len(h.content) == 0:
		return h.check("content", OK, "has no content capture setting", "")
	}
	mismatches, err := setup.Check(h.req.EmberHome, h.req.Env, h.files, h.content)
	if err == nil {
		var overrides []setup.Mismatch
		overrides, err = setup.Overrides(h.req.Env, h.files, h.content)
		mismatches = append(mismatches, overrides...)
	}
	if err != nil {
		return h.check("content", Fail, "cannot read its settings: "+err.Error(), "make the file readable by this user")
	}
	if len(mismatches) > 0 {
		return h.check("content", Warn, "content capture may be on: "+describe(mismatches),
			"set privacy.content: false in config.yaml and rerun ember setup")
	}
	keys := make([]string, 0, len(h.content))
	for _, c := range h.content {
		keys = append(keys, c.Key)
	}
	return h.check("content", OK, "content capture is off ("+strings.Join(keys, ", ")+")", "")
}

func describe(mismatches []setup.Mismatch) string {
	parts := make([]string, 0, len(mismatches))
	for _, m := range mismatches {
		if m.Current == "" {
			parts = append(parts, fmt.Sprintf("%s is not set in %s (want %q)", m.Change.Key, m.Where, m.Change.Value))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s in %s is %q (want %q)", m.Change.Key, m.Where, shownValue(m.Current), m.Change.Value))
	}
	return strings.Join(parts, "; ")
}

// shownValue shows a setting's value unless it may carry a credential: anything that looks like a URL or holds user
// info is shown as shownURL shows an export endpoint, even when it does not parse.
func shownValue(v string) string {
	if strings.Contains(v, "://") || strings.Contains(v, "@") {
		return shownURL(v)
	}
	return v
}

func sameChange(a, b harness.Change) bool {
	return a.Target == b.Target && a.Path == b.Path && a.Key == b.Key && a.Value == b.Value
}

func containsChange(changes []harness.Change, c harness.Change) bool {
	return slices.ContainsFunc(changes, func(o harness.Change) bool { return sameChange(o, c) })
}

// minus returns the changes of a that are not in b.
func minus(a, b []harness.Change) []harness.Change {
	return slices.DeleteFunc(slices.Clone(a), func(c harness.Change) bool { return containsChange(b, c) })
}
