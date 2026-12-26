package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/setup"
)

type setupFlags struct {
	harnesses                                        []string
	endpoint, hashKeyFile                            string
	stack, profile, factoryApp, adopt, dryRun, force bool
	undo, keepEdited, lookbackSet                    bool
	lookback                                         time.Duration
}

func newSetupCommand(sys System) *cobra.Command {
	var f setupFlags
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Detect harnesses and point their telemetry at Ember, with backups",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f.lookbackSet = cmd.Flags().Changed("lookback")
			return runSetup(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), sys, f)
		},
	}
	flags := cmd.Flags()
	flags.StringSliceVar(&f.harnesses, "harness", nil, "set up only these harnesses (comma-separated names)")
	flags.StringVar(&f.endpoint, "endpoint", "", "export to this OTLP/HTTP base URL")
	flags.BoolVar(&f.stack, "stack", false, "export to the local stack (macOS and Linux)")
	flags.BoolVar(&f.profile, "profile", false, "source EMBER_HOME/env.* from your shell profiles")
	flags.BoolVar(&f.factoryApp, "factory-app", false, "also write the Factory App daemon environment")
	flags.BoolVar(&f.adopt, "adopt-existing", false, "make a harness's existing OTLP endpoint Ember's export destination")
	flags.StringVar(&f.hashKeyFile, "hash-key-file", "", "read the human id hash key from this file")
	flags.DurationVar(&f.lookback, "lookback", 0, "export sessions active within this duration on the first run (default 168h)")
	flags.BoolVar(&f.dryRun, "dry-run", false, "print the plan and write nothing")
	flags.BoolVar(&f.force, "force", false, "overwrite conflicting values (with --undo: restore files edited since setup)")
	flags.BoolVar(&f.undo, "undo", false, "restore the files the last setup changed")
	flags.BoolVar(&f.keepEdited, "keep-edited", false, "with --undo: keep files edited since setup as they are and go on")
	cmd.MarkFlagsMutuallyExclusive("keep-edited", "force")
	cmd.MarkFlagsMutuallyExclusive("endpoint", "stack")
	for _, name := range []string{"harness", "endpoint", "stack", "profile", "factory-app", "adopt-existing", "hash-key-file", "lookback", "dry-run"} {
		cmd.MarkFlagsMutuallyExclusive("undo", name)
	}
	return cmd
}

func runSetup(ctx context.Context, out, errOut io.Writer, sys System, f setupFlags) error {
	home, emberHome, err := sys.homes()
	if err != nil {
		return err
	}
	if f.keepEdited && !f.undo {
		return errors.New("--keep-edited works only with --undo")
	}
	if f.undo {
		edited := setup.RefuseEdited
		switch {
		case f.force:
			edited = setup.RestoreEdited
		case f.keepEdited:
			edited = setup.KeepEdited
		}
		return runUndo(out, sys, emberHome, edited)
	}
	req, err := f.request(ctx, sys, home, emberHome)
	if err != nil {
		return err
	}
	plan, err := setup.Build(req, sys.Files)
	if err != nil {
		return err
	}
	if f.dryRun {
		if err := printPlan(out, plan); err != nil {
			return err
		}
	}
	if len(plan.Conflicts) > 0 {
		conflicts := errors.New("setup found conflicts; nothing was written")
		return &exitError{code: 2, err: errors.Join(conflicts, printConflicts(errOut, slices.Concat(plan.Conflicts, plan.Managed)))}
	}
	if !f.dryRun {
		backup, err := setup.Apply(plan, sys.Files, emberHome, req.Now)
		if err != nil {
			return err
		}
		if err := printNextSteps(out, plan, backup, emberHome, f.profile); err != nil {
			return err
		}
	}
	if len(plan.Managed) > 0 {
		msg := "managed settings decide the signals above, so setup wrote nothing for them; everything else is set up"
		if f.dryRun {
			msg = "managed settings decide the signals above, so setup would write nothing for them"
		}
		return &exitError{code: 2, err: errors.Join(errors.New(msg), printConflicts(errOut, plan.Managed))}
	}
	return nil
}

func (f setupFlags) request(ctx context.Context, sys System, home, emberHome string) (setup.Request, error) {
	if strings.ContainsAny(emberHome, "\r\n") {
		return setup.Request{}, errors.New("EMBER_HOME must not contain a line break")
	}
	if f.lookbackSet && f.lookback <= 0 {
		return setup.Request{}, fmt.Errorf("--lookback %s: must be greater than zero", f.lookback)
	}
	key, source := strings.TrimSpace(sys.Getenv("EMBER_HASH_KEY")), "EMBER_HASH_KEY"
	if key == "" && f.hashKeyFile != "" {
		data, err := sys.Files.ReadFile(f.hashKeyFile)
		if err != nil {
			return setup.Request{}, fmt.Errorf("--hash-key-file: %w", err)
		}
		if key, source = strings.TrimSpace(string(data)), "--hash-key-file "+f.hashKeyFile; key == "" {
			return setup.Request{}, fmt.Errorf("%s is empty", source)
		}
	}
	// export.env stores the key unquoted; a key with spaces or quotes would read back as a different key.
	if strings.ContainsAny(key, " \t\"'") {
		return setup.Request{}, fmt.Errorf("%s: a hash key must not contain spaces or quotes", source)
	}
	req := setup.Request{
		EmberHome: emberHome, Env: sys.harnessEnv(home), Adapters: sys.Adapters(), Harnesses: f.harnesses,
		Endpoint: f.endpoint, Stack: f.stack, Profile: f.profile, FactoryApp: f.factoryApp, AdoptExisting: f.adopt,
		Force: f.force, HashKey: key, Lookback: f.lookback, Now: sys.Now(), Rand: sys.Rand, CheckPort: sys.CheckPort,
		PowerShellProfiles: sys.powerShellProfiles(ctx, home),
	}
	return req, nil
}

func printPlan(out io.Writer, plan setup.Plan) error {
	p := printer{w: out}
	p.line("Ember setup plan (dry run: nothing is written)")
	p.line("Harnesses:")
	for _, h := range plan.Harnesses {
		state := "not detected"
		if h.Detected {
			state = strings.TrimSpace("detected " + h.Version)
		}
		p.line("  %s: %s", h.Name, state)
	}
	p.line("Export: %s", describeExport(plan.Config))
	p.line("Files to change:")
	if len(plan.Edits) == 0 {
		p.line("  none")
	}
	for _, edit := range plan.Edits {
		verb := "update"
		if !edit.Existed {
			verb = "create"
		}
		p.line("  %s %s", verb, edit.Path)
	}
	p.line("Downloads: none")
	p.line("Backfill: the first run exports %d sessions active in the last %s.", plan.Backfill, hours(plan.Config.Sessions.Lookback))
	p.line("Hash key id: %s", plan.HashKeyID)
	return p.err
}

func printConflicts(out io.Writer, conflicts []setup.Conflict) error {
	p := printer{w: out}
	for _, c := range conflicts {
		p.line("conflict: %s", c.File)
		p.line("  key:     %s", c.Key)
		p.line("  current: %s", c.Current)
		p.line("  ember:   %s", c.Wanted)
		p.line("  fix:     %s", c.Fix)
	}
	return p.err
}

func printNextSteps(out io.Writer, plan setup.Plan, backup, emberHome string, profile bool) error {
	p := printer{w: out}
	if backup == "" {
		p.line("Nothing to change: setup is already applied.")
	} else {
		p.line("Changed %d files (backup in %s; undo with ember setup --undo):", len(plan.Edits), backup)
		for _, edit := range plan.Edits {
			p.line("  %s", edit.Path)
		}
	}
	p.line("Next steps:")
	var restart []string
	if len(plan.Unset) > 0 {
		restart = append(restart, "unset "+strings.Join(plan.Unset, ", ")+" in the shell that starts the harness, since the harness "+
			"reads them ahead of the settings file setup changed")
	}
	if plan.EnvScript != "" {
		step := "open a new shell or run " + setup.SourceLine(plan.EnvScript)
		if filepath.Base(plan.EnvScript) == "env.sh" {
			step += " (fish: " + setup.SourceLine(filepath.Join(filepath.Dir(plan.EnvScript), "env.fish")) + ")"
		}
		step += " in each open one"
		if !profile {
			step += " (add --profile to source it from your shell profile)"
		}
		restart = append(restart, step)
	}
	for _, r := range plan.Restart {
		if r.Note != "" {
			restart = append(restart, r.Note)
		} else {
			restart = append(restart, "restart whatever reads "+r.Path)
		}
	}
	if len(restart) == 0 {
		restart = append(restart, "nothing to restart")
	}
	p.line("1. Restart: %s.", strings.Join(restart, "; "))
	p.line("2. Start Ember: ember up")
	if plan.Config.Stack {
		p.line("3. Open Grafana: %s", setup.StackGrafana)
	} else {
		p.line("3. Open your backend: Ember exports to %s", describeExport(plan.Config))
	}
	p.line("4. The first run exports %d sessions active in the last %s; on a paid backend that is ingest volume.",
		plan.Backfill, hours(plan.Config.Sessions.Lookback))
	p.line("5. Copy %s to every machine that sends to the same backend (hash key id %s).",
		filepath.Join(emberHome, "export.env"), plan.HashKeyID)
	return p.err
}

func runUndo(out io.Writer, sys System, emberHome string, edited setup.Edited) error {
	result, err := setup.Undo(sys.Files, emberHome, edited)
	p := printer{w: out}
	if errors.Is(err, setup.ErrNothingToUndo) {
		p.line("Nothing to undo.")
		return p.err
	}
	if err != nil {
		return err
	}
	p.line("Restored %d files from %s:", len(result.Restored), result.Backup)
	for _, r := range result.Restored {
		if r.Copy != "" {
			p.line("  %s (removed; its content is kept in %s)", r.Path, r.Copy)
		} else {
			p.line("  %s", r.Path)
		}
	}
	if len(result.Kept) > 0 {
		p.line("Kept as they are, edited since setup; what setup wrote in them stays, remove it by hand:")
		printLeft(&p, result.Kept, "setup created it")
	}
	if len(result.Refused) == 0 {
		return p.err
	}
	p.line("Not restored, edited since setup:")
	printLeft(&p, result.Refused, "setup created it; delete it by hand")
	refused := errors.New("undo refused files edited since setup. Restore them by hand and run ember setup --undo " +
		"again, or rerun it with --keep-edited to keep them as they are and go on to older setups, or with --force " +
		"to replace them with their pre-setup copies")
	return &exitError{code: 2, err: errors.Join(refused, p.err)}
}

// printLeft lists files undo left alone with their pre-setup copies; created describes one setup created.
func printLeft(p *printer, left []setup.Refusal, created string) {
	for _, r := range left {
		if r.Backup == "" {
			p.line("  %s (%s)", r.Path, created)
		} else {
			p.line("  %s (pre-setup copy: %s)", r.Path, r.Backup)
		}
	}
}

func describeExport(cfg config.Config) string {
	e := cfg.Export
	if cfg.Stack {
		return fmt.Sprintf("local stack (traces %s, metrics %s, logs %s)", e.Traces.Endpoint, e.Metrics.Endpoint, e.Logs.Endpoint)
	}
	if e.Traces.Endpoint == "" && e.Metrics.Endpoint == "" && e.Logs.Endpoint == "" &&
		e.Traces.Protocol == "" && e.Metrics.Protocol == "" && e.Logs.Protocol == "" {
		return fmt.Sprintf("%s (%s)", e.Endpoint, e.Protocol)
	}
	// A signal's own endpoint or protocol replaces the shared one.
	parts := make([]string, 0, 3)
	for _, s := range []struct {
		name   string
		signal config.Signal
	}{{"traces", e.Traces}, {"metrics", e.Metrics}, {"logs", e.Logs}} {
		endpoint, protocol := cmp.Or(s.signal.Endpoint, e.Endpoint), cmp.Or(s.signal.Protocol, e.Protocol)
		parts = append(parts, fmt.Sprintf("%s %s (%s)", s.name, endpoint, protocol))
	}
	return strings.Join(parts, ", ")
}

// hours prints whole-hour durations as "168h" rather than "168h0m0s".
func hours(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return d.String()
}

// printer writes lines and keeps the first write error, so output code needs no error check per line.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) line(format string, args ...any) {
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, format+"\n", args...)
	}
}
