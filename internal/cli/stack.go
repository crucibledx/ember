package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"time"

	"github.com/crucibledx/ember/dashboards"
	"github.com/crucibledx/ember/internal/stack"
)

const (
	// defaultStackWait is how long up waits for a stack it started: Grafana's first start migrates its database.
	defaultStackWait = 3 * time.Minute
	// runningStackWait is how long up waits for the stack of an Ember that was already running.
	runningStackWait = 5 * time.Second
	// stackGrace is how long ember run gives the stack's programs to exit before killing them; within the grace that
	// ember down gives ember run.
	stackGrace = 5 * time.Second
)

const stackUnsupported = "config.yaml sets stack: true, but the local stack (--stack) is not supported on Windows; " +
	"rerun ember setup --endpoint URL to export to a backend of your own"

// stackDir is where the local stack's programs are unpacked.
func stackDir(emberHome string) string {
	return filepath.Join(emberHome, "stack")
}

// localStack is EMBER_HOME's local stack for this platform.
func (s System) localStack(emberHome string) (stack.Stack, error) {
	parts, err := s.stackParts()
	if err != nil {
		return stack.Stack{}, fmt.Errorf("%w. Rerun ember setup --endpoint URL to export to a backend of your own", err)
	}
	ports := s.StackPorts
	if ports == (stack.Ports{}) {
		ports = stack.DefaultPorts()
	}
	return stack.Stack{Dir: stackDir(emberHome), LogDir: filepath.Join(emberHome, "logs"), Parts: parts,
		Ports: ports}, nil
}

func (s System) stackParts() ([]stack.Part, error) {
	if s.StackParts != nil {
		return s.StackParts()
	}
	return stack.Parts(stack.Pinned(), s.OS, runtime.GOARCH)
}

func (s System) stackClient() *http.Client {
	if s.StackClient != nil {
		return s.StackClient
	}
	return http.DefaultClient
}

// installStack downloads and unpacks what the local stack lacks, printing the size first.
func installStack(ctx context.Context, out io.Writer, sys System, emberHome string) (stack.Stack, error) {
	st, err := sys.localStack(emberHome)
	if err != nil {
		return stack.Stack{}, err
	}
	return st, stack.Install(ctx, sys.stackClient(), st.Dir, st.Parts, out)
}

// waitStack waits until the stack that ember run started answers, then prints where Grafana is.
func waitStack(ctx context.Context, out io.Writer, sys System, st stack.Stack, already bool) error {
	wait := sys.StackWait
	if wait <= 0 {
		wait = defaultStackWait
	}
	// An Ember that was already running either started the stack, which may still be starting, or ran since before
	// setup --stack, and then nothing listens on the stack's ports.
	before := already && !st.Listening(ctx)
	if before {
		wait = runningStackWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := st.Wait(ctx, sys.stackClient()); err != nil {
		if before {
			return fmt.Errorf("%w. Ember was already running, perhaps since before setup --stack: run ember down, "+
				"then ember up", err)
		}
		return fmt.Errorf("%w after %s; Ember keeps running, and ember down stops it and the stack", err, wait)
	}
	_, err := fmt.Fprintf(out, "The local stack is running. Grafana: %s (dashboards in the Ember folder)\n", st.GrafanaURL())
	return err
}

// startStack starts the local stack for ember run when config.yaml sets stack: true, and returns what stops it.
func startStack(ctx context.Context, errOut io.Writer, sys System, mode string) (func(), error) {
	noop := func() {}
	cfg, err := loadConfig(sys, mode)
	if err != nil || !cfg.Stack {
		return noop, err
	}
	if sys.OS == "windows" {
		_, err := fmt.Fprintln(errOut, stackUnsupported)
		return noop, err
	}
	_, emberHome, err := sys.homes()
	if err != nil {
		return noop, err
	}
	st, err := sys.localStack(emberHome)
	if err != nil {
		return noop, err
	}
	running, err := st.Start(ctx, dashboards.Files(), errOut)
	if err != nil {
		return noop, err
	}
	return func() { running.Stop(stackGrace) }, nil
}
