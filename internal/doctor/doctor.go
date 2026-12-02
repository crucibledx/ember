// Package doctor runs the checks of `ember doctor` and returns each as data: an id, a status, a message and a fix.
// It does no I/O: files go through setup.Files and the network through Network.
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

// Network is what doctor asks of the network.
type Network interface {
	// Status asks the Ember status endpoint at addr (host:port).
	Status(ctx context.Context, addr string) (Agent, error)
	// CheckPort returns nil when Ember could listen on addr.
	CheckPort(addr string) error
	// Reach connects to the host and port of an http or https URL and, for https, completes a TLS handshake that
	// trusts only the certificates in caFile when it is set.
	Reach(ctx context.Context, endpoint, caFile string) error
}

// Request is one doctor run.
type Request struct {
	EmberHome string
	Env       harness.Env
	Adapters  []harness.Adapter
	// LookupEnv reads the process environment. Variables it lacks come from EMBER_HOME/export.env, as for ember run.
	LookupEnv config.Lookup
}

type doctor struct {
	req     Request
	files   setup.Files
	network Network
	lookup  config.Lookup
}

// Run runs every check, in the order `ember doctor` prints them.
func Run(ctx context.Context, req Request, files setup.Files, network Network) []Check {
	d := &doctor{req: req, files: files, network: network}
	d.lookup = d.exportEnvLookup()
	cfg, check := d.config()
	checks := []Check{check}
	if check.Status == Fail {
		return append(checks, d.harnesses(nil, nil)...)
	}
	statusAddr, _ := config.StatusAddr(cfg, d.lookup) // Validate passed, so it expands
	agent, err := network.Status(ctx, statusAddr)
	checks = append(checks, agentCheck(statusAddr, agent, err))
	var running *Agent
	if err == nil {
		running = &agent
	}
	checks = append(checks, d.listen(cfg, running)...)
	checks = append(checks, d.harnesses(&cfg, running)...)
	checks = append(checks, d.export(ctx, cfg), contentCheck(cfg), d.attribution(cfg))
	checks = append(checks, d.stack(ctx, cfg)...)
	checks = append(checks, d.hashKey(cfg, running))
	if cfg.Mode == config.ModeGateway {
		checks = append(checks, gateway(cfg, running)...)
	}
	if running != nil {
		checks = append(checks, droppedCheck(*running))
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

func (d *doctor) exportEnvLookup() config.Lookup {
	data, _ := d.files.ReadFile(filepath.Join(d.req.EmberHome, "export.env")) // missing or unreadable: no variables
	vars := setup.ParseEnv(data)
	return func(name string) (string, bool) {
		if value, ok := d.req.LookupEnv(name); ok {
			return value, true
		}
		value, ok := vars[name]
		return value, ok
	}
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
