// Command fakeember stands in for ember in install/test.ps1, since Windows runs an executable, not a script. It
// prints a version line, appends its arguments to the file EMBER_FAKE_CALLS names, and exits with dryRunExit for
// `setup --dry-run`. `wait` runs until its stdin closes, as a running ember that an upgrade must replace.
//
// Usage: go build -ldflags "-X main.version=1.2.3 -X main.dryRunExit=0" -o ember.exe ./internal/tools/fakeember
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Set with -ldflags -X, as release builds set ember's version.
var (
	version    = "0.0.0"
	dryRunExit = "0"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv("EMBER_FAKE_CALLS"), dryRunExit, os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, callsFile, dryRunExit string, stdin io.Reader, stdout, stderr io.Writer) int {
	call := strings.Join(args, " ")
	if callsFile != "" {
		if err := appendLine(callsFile, call); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
	}
	switch call {
	case "version":
		_, _ = fmt.Fprintf(stdout, "ember %s (test, unknown) otelcol 0.0.0 %s/%s\n", version, runtime.GOOS, runtime.GOARCH)
		return 0
	case "setup --dry-run":
		_, _ = fmt.Fprintln(stdout, "dry run: no changes")
		code, err := strconv.Atoi(dryRunExit)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "dryRunExit %q is not a number\n", dryRunExit)
			return 1
		}
		return code
	case "wait":
		_, _ = io.Copy(io.Discard, stdin)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %s\n", call)
		return 64
	}
}

func appendLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(file, line); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
