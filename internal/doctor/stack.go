package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/crucibledx/ember/internal/config"
)

// StackProgram is one program of the local stack at its pinned version: the directory its release archive unpacks to
// and the executable inside it.
type StackProgram struct {
	Name, Version, Dir, Executable string
}

// stackAddrs are the fixed loopback addresses the local stack's programs answer on (spec 0001 §14).
var stackAddrs = []struct{ name, addr string }{
	{"grafana", "127.0.0.1:13000"}, {"prometheus", "127.0.0.1:19090"}, {"loki", "127.0.0.1:13100"},
	{"tempo", "127.0.0.1:13200"}, {"tempo", "127.0.0.1:14317"},
}

const (
	exportElsewhere = "rerun ember setup --endpoint URL to export to a backend of your own"
	orElsewhere     = "or rerun ember setup --endpoint URL to export elsewhere"
)

func (d *doctor) stack(ctx context.Context, cfg config.Config) []Check {
	if !cfg.Stack {
		return []Check{{ID: "stack", Status: OK, Message: "not configured (stack: false)"}}
	}
	if d.req.Env.OS == "windows" {
		// ember up and ember run warn and go on without the stack there, so it is not a failure.
		return []Check{{ID: "stack", Status: Warn, Fix: exportElsewhere,
			Message: "config.yaml sets stack: true, but the local stack is not supported on Windows, so Ember runs without it"}}
	}
	var down []string
	for _, p := range stackAddrs {
		if err := d.network.Reach(ctx, "http://"+p.addr, ""); err != nil {
			down = append(down, p.name+" on "+p.addr)
		}
	}
	running := Check{ID: "stack.running", Status: OK, Message: "the local stack answers on 127.0.0.1"}
	if len(down) > 0 {
		running = Check{ID: "stack.running", Status: Fail, Message: "the local stack is not running: nothing answers for " + strings.Join(down, ", "),
			Fix: "start the local stack: run ember up (or ember down, then ember up, if Ember is running), " + orElsewhere}
	}
	return []Check{d.stackPrograms(), running}
}

// stackPrograms checks that each pinned program is an executable file where ember up unpacks it.
func (d *doctor) stackPrograms() Check {
	if d.req.StackErr != nil {
		return Check{ID: "stack.binaries", Status: Fail, Message: oneLine(d.req.StackErr.Error(), " "), Fix: exportElsewhere}
	}
	dir := d.req.StackDir
	var found, absent, broken, brokenDirs []string
	for _, p := range d.req.StackPrograms {
		label := p.Name + " " + p.Version
		problem, installed := d.program(p)
		switch {
		case !installed:
			absent = append(absent, label)
		case problem != "":
			broken = append(broken, fmt.Sprintf("%s: %s %s", label, p.Executable, problem))
			brokenDirs = append(brokenDirs, p.Dir)
		default:
			found = append(found, label)
		}
	}
	if len(absent) == 0 && len(broken) == 0 {
		return Check{ID: "stack.binaries", Status: OK, Message: fmt.Sprintf("%s are in %s", strings.Join(found, ", "), dir)}
	}
	var problems []string
	if len(absent) > 0 {
		problems = append(problems, fmt.Sprintf("%s lacks %s", dir, strings.Join(absent, ", ")))
	}
	problems = append(problems, broken...)
	// ember up downloads only the programs whose directory is missing, so a broken one has to go first.
	fix := "install the local stack: run ember up, which downloads it, " + orElsewhere
	if len(broken) > 0 {
		fix = fmt.Sprintf("remove %s, then run ember up, which downloads what is missing, %s", strings.Join(brokenDirs, ", "),
			orElsewhere)
	}
	return Check{ID: "stack.binaries", Status: Fail, Message: strings.Join(problems, "; "), Fix: fix}
}

// program says what is wrong with p's executable, if anything, and whether p is installed at all: an absent
// directory is a program ember up has not downloaded yet.
func (d *doctor) program(p StackProgram) (problem string, installed bool) {
	mode, err := d.files.Mode(p.Executable)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		_, dirErr := d.files.Mode(p.Dir)
		switch {
		case errors.Is(dirErr, fs.ErrNotExist):
			return "", false
		case dirErr != nil:
			return fmt.Sprintf("cannot be checked (%v)", dirErr), true
		}
		return "does not exist", true
	case err != nil:
		return fmt.Sprintf("cannot be checked (%v)", err), true
	case !mode.IsRegular():
		return "is not a file", true
	case mode.Perm()&0o111 == 0:
		return "is not executable", true
	}
	return "", true
}
