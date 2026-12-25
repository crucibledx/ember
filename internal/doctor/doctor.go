// Package doctor runs the checks of `ember doctor` and returns each as data: an id, a status, a message and a fix.
// It does no I/O: files go through Files and the network through Network.
package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/setup"
)

// Status is a check's outcome.
type Status string

// Statuses, from good to bad.
const (
	OK   Status = "ok"
	Warn Status = "warn"
	Fail Status = "fail"
)

// Check is one check's outcome. Fix is empty when there is nothing to do.
type Check struct {
	ID      string `json:"id"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// Agent is what a running Ember reports on its status endpoint.
type Agent struct {
	Version, Mode, User string
	PID                 int
	// Mine is whether it runs as the current user.
	Mine            bool
	HashKeyID       string
	HashKeyMismatch uint64
	// NativeLastSeen maps a harness name to when its native telemetry last arrived.
	NativeLastSeen map[string]time.Time
	Dropped        []Dropped
}

// Dropped is an attribute key the privacy filter removed and how often.
type Dropped struct {
	Key   string
	Count uint64
}

// Files is the file access doctor needs: setup's, and Mode, which tells a program from a directory or a plain file.
type Files interface {
	setup.Files
	// Mode returns the type and permission bits of the file a chain of symlinks ends at, with an error matching
	// fs.ErrNotExist for a missing path. As for Perm, the permission bits are the ones the platform can change.
	Mode(name string) (fs.FileMode, error)
}

// Network is what doctor asks of the network.
type Network interface {
	// Status asks the Ember status endpoint at addr (host:port).
	Status(ctx context.Context, addr string) (Agent, error)
	// CheckPort returns nil when Ember could listen on addr or, for a non-zero owner, when the Ember owner describes
	// holds it. An error for an address another process listens on matches setup.ErrPortInUse.
	CheckPort(addr string, owner setup.PortOwner) error
	// Reach connects to the host and port of an http or https URL and, for https, completes a TLS handshake that
	// trusts only the certificates in caFile when it is set.
	Reach(ctx context.Context, endpoint, caFile string) error
}

// ErrNotEmber is the Status error for an answer that does not come from Ember.
var ErrNotEmber = errors.New("the answer names no user")

// Request is one doctor run.
type Request struct {
	EmberHome string
	Env       harness.Env
	Adapters  []harness.Adapter
	// LookupEnv reads the process environment. Variables it lacks come from EMBER_HOME/export.env, as for ember run.
	LookupEnv config.Lookup
	Now       time.Time
	// StackDir holds the local stack's programs: StackPrograms, pinned for this platform, or none, and StackErr
	// says why.
	StackDir      string
	StackPrograms []StackProgram
	StackErr      error
}

type doctor struct {
	req       Request
	files     Files
	network   Network
	lookup    config.Lookup
	setups    setup.Setups
	setupsErr error
}

// Run runs every check, in the order `ember doctor` prints them.
func Run(ctx context.Context, req Request, files Files, network Network) []Check {
	d := &doctor{req: req, files: files, network: network}
	var envErr error
	d.lookup, envErr = d.exportEnvLookup()
	d.setups, d.setupsErr = setup.ReadSetups(files, req.EmberHome)
	cfg, check := d.config()
	if envErr != nil {
		check = Check{ID: "config", Status: Fail, Message: envErr.Error(), Fix: "make it readable by this user"}
	}
	checks := []Check{check}
	if check.Status == Fail {
		return append(checks, d.harnesses(nil, nil)...)
	}
	statusAddr, _ := config.StatusAddr(cfg, d.lookup) // Validate passed, so it expands
	agent, err := network.Status(ctx, statusAddr)
	checks = append(checks, agentCheck(statusAddr, agent, err))
	// running is whichever Ember answers; only mine, this user's, speaks for the config doctor reads.
	var running, mine *Agent
	if err == nil {
		running = &agent
		if agent.Mine {
			mine = &agent
		}
	}
	checks = append(checks, d.listen(cfg, statusAddr, running)...)
	checks = append(checks, d.harnesses(&cfg, mine)...)
	checks = append(checks, d.export(ctx, cfg), contentCheck(cfg), d.attribution(cfg))
	checks = append(checks, d.stack(ctx, cfg)...)
	checks = append(checks, d.hashKey(cfg, mine))
	if cfg.Mode == config.ModeGateway {
		checks = append(checks, gateway(cfg, mine)...)
	}
	if mine != nil {
		checks = append(checks, droppedCheck(*mine))
	}
	return checks
}

// Failed counts the failed checks.
func Failed(checks []Check) int {
	n := 0
	for _, c := range checks {
		if c.Status == Fail {
			n++
		}
	}
	return n
}

// exportEnvLookup reads variables as ember run does: from the environment, then EMBER_HOME/export.env. A missing file
// has no variables; an unreadable one is an error, since ember run fails on it.
func (d *doctor) exportEnvLookup() (config.Lookup, error) {
	path := filepath.Join(d.req.EmberHome, "export.env")
	data, err := d.files.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	case err != nil:
		err = fmt.Errorf("cannot read %s: %w", path, err)
	}
	vars := setup.ParseEnv(data)
	return func(name string) (string, bool) {
		if value, ok := d.req.LookupEnv(name); ok {
			return value, true
		}
		value, ok := vars[name]
		return value, ok
	}, err
}

// oneLine joins the trimmed non-empty lines of s with sep, since doctor prints one line per check.
func oneLine(s, sep string) string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, sep)
}

func (d *doctor) config() (config.Config, Check) {
	path := filepath.Join(d.req.EmberHome, "config.yaml")
	fail := func(msg, fix string) (config.Config, Check) {
		return config.Config{}, Check{ID: "config", Status: Fail, Message: msg, Fix: fix}
	}
	data, err := d.files.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fail(path+" does not exist", "run ember setup")
	case err != nil:
		return fail(fmt.Sprintf("cannot read %s: %v", path, err), "make it readable by this user")
	}
	cfg, err := config.Decode(bytes.NewReader(data))
	if err != nil {
		return fail(fmt.Sprintf("%s: %s", path, oneLine(err.Error(), " ")), "fix the file, or remove it and rerun ember setup")
	}
	if err := config.Validate(cfg, d.lookup); err != nil {
		return fail(fmt.Sprintf("%s is not valid: %s", path, oneLine(err.Error(), "; ")), "fix each key named in "+path)
	}
	return cfg, Check{ID: "config", Status: OK, Message: fmt.Sprintf("%s is valid (mode %s)", path, cfg.Mode)}
}
