package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// settleTime is how long Start watches the programs it started: one that exits within it, as on a bad flag or
	// config, fails the start instead of leaving ember up waiting for its readiness.
	settleTime = time.Second
	// reapGrace is how long Start gives programs a killed ember run left to exit before killing them; short, so that
	// reaping and settleTime stay well within the 10 s ember up waits for ember run.
	reapGrace = 3 * time.Second
)

// Running is a started stack. Stop ends it.
type Running struct {
	procs   []*proc
	pidFile string
	unlock  func() // releases runLock
	// stopping closes when Stop begins; started closes once Start has returned. Exits are reported only after
	// started and before stopping.
	stopping, started chan struct{}
	stopOnce          sync.Once
}

type proc struct {
	title, log string
	cmd        *exec.Cmd
	exited     chan struct{}
	err        error // cmd.Wait's, set before exited closes
}

// Start renders the configs and provisions the dashboards (the *.json in dashboards), then starts every program,
// each in Stack.Dir/data/<name> and logging to LogDir/stack-<name>.log. It first stops programs that an earlier,
// killed ember run left (see Reap). It starts nothing when a part is missing or a port the stack needs is taken, and
// stops what it started when one program fails to start or exits at once. A program that exits later, before Stop,
// is reported to report.
func (s Stack) Start(ctx context.Context, dashboards fs.FS, report io.Writer) (*Running, error) {
	if missing, err := s.Missing(); err != nil || len(missing) > 0 {
		return nil, errors.Join(err, s.notInstalled(missing))
	}
	unlock, ok, err := s.lockRun()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("another ember run already runs the local stack in %s; if an Ember is running, for "+
			"example one ember up started, it runs the stack", s.Dir)
	}
	r := &Running{pidFile: s.pidFile(), unlock: unlock, stopping: make(chan struct{}), started: make(chan struct{})}
	defer close(r.started)
	if err := s.prepare(ctx, dashboards); err != nil {
		unlock() // nothing started; running.pids stays as reap left it
		return nil, err
	}
	for _, p := range s.Parts {
		args, err := s.args(p)
		if err == nil {
			err = r.start(s, p, args, report)
		}
		if err == nil {
			err = r.record()
		}
		if err != nil {
			r.Stop(time.Second)
			return nil, err
		}
	}
	if err := r.settle(settleTime); err != nil {
		r.Stop(time.Second)
		return nil, err
	}
	return r, nil
}

// prepare stops what a killed ember run left, checks the ports and writes the configs.
func (s Stack) prepare(ctx context.Context, dashboards fs.FS) error {
	if _, err := s.reap(reapGrace); err != nil {
		return err
	}
	if err := s.portsFree(ctx); err != nil {
		return err
	}
	if err := s.writeConfigs(dashboards); err != nil {
		return err
	}
	if err := os.MkdirAll(s.LogDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", s.LogDir, err)
	}
	return nil
}

func (s Stack) notInstalled(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("the local stack in %s lacks %v; run ember up, which downloads it, or rerun ember setup --endpoint "+
		"URL to export elsewhere", s.Dir, missing)
}

// portsFree fails, naming the port and its program, when something already listens on one of the stack's ports.
func (s Stack) portsFree(ctx context.Context) error {
	var lc net.ListenConfig
	for _, o := range s.Ports.all() {
		l, err := lc.Listen(ctx, "tcp", loopback(o.port))
		if err != nil {
			return fmt.Errorf("the local stack's %s needs %s, which is in use (%w). If an Ember is running already, "+
				"for example one ember up started, it runs the stack; otherwise stop what holds the port and run ember up "+
				"again", o.title, loopback(o.port), err)
		}
		_ = l.Close() // only probing
	}
	return nil
}

// args is the command line each program runs with; its config comes from Stack.Dir/conf.
func (s Stack) args(p Part) ([]string, error) {
	switch p.Name {
	case "prometheus":
		return []string{"--config.file=" + s.conf("prometheus.yml"), "--storage.tsdb.path=" + s.data("prometheus"),
			"--storage.tsdb.retention.time=30d", "--web.listen-address=" + loopback(s.Ports.Prometheus),
			"--web.enable-otlp-receiver"}, nil
	case "tempo":
		// Tempo 3 puts these under /var/tempo by default, which a user cannot create; they have no config keys.
		return []string{"-config.file=" + s.conf("tempo.yaml"),
			"-block-builder.wal.path=" + s.data("tempo", "block-builder"),
			"-live-store.shutdown_marker_dir=" + s.data("tempo", "live-store", "shutdown-marker"),
			"-live-store.wal.path=" + s.data("tempo", "live-store", "traces"),
			// Its 30 s default would outlast the grace that ember run gives the stack.
			"-backend-worker.finish-on-shutdown-timeout=1s"}, nil
	case "loki":
		return []string{"-config.file=" + s.conf("loki.yaml")}, nil
	case "grafana":
		return []string{"server", "--homepath", p.Dir(s.Dir), "--config", s.conf("grafana.ini")}, nil
	}
	return nil, fmt.Errorf("the local stack has no command line for %s", p.Name)
}

// programEnv is ember run's environment for the programs, without Ember's own variables (the hash key from
// export.env among them), which they do not need, and without GF_*, which Grafana would apply over grafana.ini,
// for example moving it off loopback.
func programEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, "GF_") || strings.HasPrefix(kv, "EMBER_")
	})
}

func (r *Running) start(s Stack, p Part, args []string, report io.Writer) error {
	log, err := os.OpenFile(s.log(p.Name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the log of %s: %w", p.Title, err)
	}
	defer func() { _ = log.Close() }()                // the child has its own handle
	cmd := exec.Command(p.Executable(s.Dir), args...) //nolint:gosec // a pinned program Install verified
	cmd.Dir = s.data(p.Name)
	cmd.Env = programEnv(os.Environ())
	cmd.Stdout, cmd.Stderr = log, log
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w; see %s", p.Title, err, s.log(p.Name))
	}
	pr := &proc{title: p.Title, log: s.log(p.Name), cmd: cmd, exited: make(chan struct{})}
	r.procs = append(r.procs, pr)
	go func() {
		pr.err = cmd.Wait()
		close(pr.exited)
		<-r.started
		select {
		case <-r.stopping:
		default:
			// The report goes to ember run's log; nothing is left to tell if writing it fails.
			_, _ = fmt.Fprintf(report, "local stack: %s exited (%v); see %s. Run ember down, then ember up, to restart it\n",
				pr.title, pr.err, pr.log)
		}
	}()
	return nil
}

// settle fails, naming the program and its log, when one exits within d.
func (r *Running) settle(d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		for _, p := range r.procs {
			select {
			case <-p.exited:
				cause := p.err
				if cause == nil {
					cause = errors.New("exit status 0")
				}
				return fmt.Errorf("the local stack's %s exited at once (%w); see %s", p.title, cause, p.log)
			default:
			}
		}
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Stop sends every program SIGTERM, waits up to grace for them to exit, then kills the rest.
func (r *Running) Stop(grace time.Duration) {
	r.stopOnce.Do(func() { close(r.stopping) })
	for _, p := range r.procs {
		_ = p.cmd.Process.Signal(syscall.SIGTERM) // an error means it exited already
	}
	if !r.exitedWithin(grace) {
		for _, p := range r.procs {
			_ = p.cmd.Process.Kill() // an error means it exited already
		}
	}
	for _, p := range r.procs {
		<-p.exited
	}
	// Left behind, it names only exited pids, which Reap skips.
	_ = os.Remove(r.pidFile)
	r.unlock()
}

func (r *Running) exitedWithin(grace time.Duration) bool {
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	for _, p := range r.procs {
		select {
		case <-p.exited:
		case <-deadline.C:
			return false
		}
	}
	return true
}
