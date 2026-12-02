// Package cli holds Ember's commands.
package cli

import (
	"errors"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/collector/otelcol"

	"github.com/crucibledx/ember/internal/buildinfo"
)

// NewRootCommand returns the `ember` command with its subcommands.
func NewRootCommand(info buildinfo.Info, collector otelcol.CollectorSettings, sys System) *cobra.Command {
	root := &cobra.Command{
		Use:               "ember",
		Short:             "OpenTelemetry for coding agents",
		SilenceUsage:      true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.AddCommand(newVersionCommand(info), newRunCommand(collector, sys), newSetupCommand(sys), newUpCommand(sys), newDownCommand(sys),
		newDoctorCommand(sys))
	return root
}

// exitError is a failure with an exit code other than 1, such as 2 for a setup conflict.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }

func (e *exitError) Unwrap() error { return e.err }

// ExitCode is the process exit code for what the root command's Execute returned.
func ExitCode(err error) int {
	var coded *exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &coded):
		return coded.code
	default:
		return 1
	}
}
