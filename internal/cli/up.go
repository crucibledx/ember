package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/daemon"
	"github.com/crucibledx/ember/internal/stack"
)

func newUpCommand(sys System) *cobra.Command {
	var rescan time.Duration
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start ember run in the background and wait until it answers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUp(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), sys, rescan)
		},
	}
	cmd.Flags().DurationVar(&rescan, "rescan", 0, "re-emit sessions active within this duration")
	return cmd
}

func runUp(ctx context.Context, out, errOut io.Writer, sys System, rescan time.Duration) error {
	if err := checkRescan(rescan); err != nil {
		return err
	}
	_, emberHome, err := sys.homes()
	if err != nil {
		return err
	}
	if err := loadExportEnv(sys); err != nil {
		return err
	}
	cfg, err := loadConfig(sys, "")
	if err != nil {
		return err
	}
	statusAddr, err := config.StatusAddr(cfg, sys.LookupEnv)
	if err != nil {
		return err
	}
	exe, err := sys.Executable()
	if err != nil {
		return fmt.Errorf("find the ember binary: %w", err)
	}
	args := []string{"run"}
	if rescan > 0 {
		args = append(args, "--rescan", rescan.String())
	}
	var st *stack.Stack
	switch {
	case cfg.Stack && sys.OS == "windows":
		if _, err := fmt.Fprintln(errOut, stackUnsupported); err != nil { // a warning; up goes on
			return err
		}
	case cfg.Stack:
		installed, err := installStack(ctx, out, sys, emberHome)
		if err != nil {
			return err
		}
		st = &installed
	}
	paths := daemon.PathsIn(emberHome)
	// The child keeps this working directory, so relative paths in config.yaml, such as export.tls.ca_file, resolve as
	// they do for ember run.
	start := daemon.Start{Path: exe, Args: args, Env: []string{"EMBER_HOME=" + emberHome}, StatusAddr: statusAddr, Wait: sys.DaemonTimeout}
	started, err := daemon.Up(ctx, paths, start)
	if err != nil {
		var failed *daemon.StartError
		if st != nil && errors.As(err, &failed) {
			// up killed that ember run, which could not stop the stack programs it had started.
			_, reapErr := st.Reap(stackGrace)
			return errors.Join(err, reapErr)
		}
		return err
	}
	if started.Already {
		_, err = fmt.Fprintf(out, "Ember is already running (pid %d).\n", started.PID)
	} else {
		_, err = fmt.Fprintf(out, "Ember is running (pid %d). Status: http://%s/status. Log: %s\n", started.PID, statusAddr, paths.Log)
	}
	if err != nil || st == nil {
		return err
	}
	return waitStack(ctx, out, sys, *st, started.Already)
}

func newDownCommand(sys System) *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop the Ember that ember up started",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDown(cmd.Context(), cmd.OutOrStdout(), sys)
		},
	}
}

func runDown(ctx context.Context, out io.Writer, sys System) error {
	_, emberHome, err := sys.homes()
	if err != nil {
		return err
	}
	stopped, err := daemon.Down(ctx, daemon.PathsIn(emberHome), sys.DaemonTimeout)
	if err != nil {
		return err
	}
	var msg string
	switch {
	case stopped.PID == 0:
		msg = "Ember is not running."
	case stopped.Refused:
		msg = fmt.Sprintf("Ember is not running: nothing answers on http://%s/status, so removed the stale pid file of pid %d.",
			stopped.StatusAddr, stopped.PID)
	case stopped.Stale:
		msg = fmt.Sprintf("Ember is not running; removed the pid file of pid %d, which had exited.", stopped.PID)
	case stopped.Killed:
		msg = fmt.Sprintf("Ember (pid %d) did not stop within %s; killed it.", stopped.PID, stopped.Grace)
	default:
		msg = fmt.Sprintf("Stopped Ember (pid %d).", stopped.PID)
	}
	if _, err := fmt.Fprintln(out, msg); err != nil {
		return err
	}
	// An ember run that was killed, here or before, could not stop the stack programs it had started.
	reaped, err := stack.Stack{Dir: filepath.Join(emberHome, "stack")}.Reap(stackGrace)
	if err != nil || reaped == 0 {
		return err
	}
	_, err = fmt.Fprintf(out, "Stopped %d of the local stack's programs, which a killed ember run left running.\n", reaped)
	return err
}
