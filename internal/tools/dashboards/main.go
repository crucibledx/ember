// Command dashboards writes Ember's Grafana dashboards (spec 0001 §13) for the registered harness adapters into a
// directory. `make dashboards` runs it on dashboards/.
//
// Usage: go run ./internal/tools/dashboards DIR
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/crucibledx/ember/internal/dashboards"
	"github.com/crucibledx/ember/internal/harness"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run returns 0 when every dashboard is written, 1 when one is not, and 2 for bad arguments.
func run(args []string, stderr io.Writer) int {
	if len(args) != 1 {
		// Nothing is left to report a failed write of the usage error to; the exit code still says it.
		_, _ = fmt.Fprintln(stderr, "usage: dashboards DIR")
		return 2
	}
	if err := write(args[0], harness.Adapters()); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func write(dir string, adapters []harness.Adapter) error {
	files, err := dashboards.Generate(adapters)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	var errs []error
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(dir, file.Name), file.JSON, 0o644); err != nil {
			errs = append(errs, fmt.Errorf("write dashboard: %w", err))
		}
	}
	return errors.Join(errs...)
}
