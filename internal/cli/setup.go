package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/setup"
)

type setupFlags struct {
	harnesses                        []string
	endpoint                         string
	stack, factoryApp, dryRun, force bool
	lookback                         time.Duration
	lookbackSet                      bool
}

func newSetupCommand(sys System) *cobra.Command {
	var f setupFlags
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Detect harnesses and point their telemetry at Ember, with backups",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f.lookbackSet = cmd.Flags().Changed("lookback")
			return runSetup(cmd.OutOrStdout(), cmd.ErrOrStderr(), sys, f)
		},
	}
	flags := cmd.Flags()
	flags.StringSliceVar(&f.harnesses, "harness", nil, "set up only these harnesses (comma-separated names)")
	flags.StringVar(&f.endpoint, "endpoint", "", "export to this OTLP/HTTP base URL")
	flags.BoolVar(&f.stack, "stack", false, "export to the local stack (macOS and Linux)")
	flags.BoolVar(&f.factoryApp, "factory-app", false, "also write the Factory App daemon environment")
	flags.DurationVar(&f.lookback, "lookback", 0, "export sessions active within this duration on the first run (default 168h)")
	flags.BoolVar(&f.dryRun, "dry-run", false, "print the plan and write nothing")
	flags.BoolVar(&f.force, "force", false, "overwrite conflicting values")
	cmd.MarkFlagsMutuallyExclusive("endpoint", "stack")
	return cmd
}

func runSetup(out, errOut io.Writer, sys System, f setupFlags) error {
	home, emberHome, err := sys.homes()
	if err != nil {
		return err
	}
	req, err := f.request(sys, home, emberHome)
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
		return &exitError{code: 2, err: errors.Join(conflicts, printConflicts(errOut, plan.Conflicts))}
	}
	if f.dryRun {
		return nil
	}
	backup, err := setup.Apply(plan, sys.Files, emberHome, req.Now)
	if err != nil {
		return err
	}
	return printNextSteps(out, plan, backup, emberHome)
}

func (f setupFlags) request(sys System, home, emberHome string) (setup.Request, error) {
	if strings.ContainsAny(emberHome, "\r\n") {
		return setup.Request{}, errors.New("EMBER_HOME must not contain a line break")
	}
	if f.lookbackSet && f.lookback <= 0 {
		return setup.Request{}, fmt.Errorf("--lookback %s: must be greater than zero", f.lookback)
	}
	return setup.Request{
		EmberHome: emberHome, Env: sys.harnessEnv(home), Adapters: sys.Adapters(), Harnesses: f.harnesses,
		Endpoint: f.endpoint, Stack: f.stack, FactoryApp: f.factoryApp, Force: f.force, Lookback: f.lookback,
		Now: sys.Now(), Rand: sys.Rand, CheckPort: sys.CheckPort,
	}, nil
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

func printNextSteps(out io.Writer, plan setup.Plan, backup, emberHome string) error {
	p := printer{w: out}
	if backup == "" {
		p.line("Nothing to change: setup is already applied.")
	} else {
		p.line("Changed %d files (backup in %s):", len(plan.Edits), backup)
		for _, edit := range plan.Edits {
			p.line("  %s", edit.Path)
		}
	}
	p.line("Next steps:")
	var restart []string
	if plan.EnvScript != "" {
		source := "run " + setup.SourceLine(plan.EnvScript)
		if filepath.Base(plan.EnvScript) == "env.sh" {
			source += " (fish: " + setup.SourceLine(filepath.Join(filepath.Dir(plan.EnvScript), "env.fish")) + ")"
		}
		restart = append(restart, source+" in each shell that starts a harness, or add that line to your shell profile")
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
