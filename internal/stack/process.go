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
	"sync"
	"syscall"
	"time"
)

// Running is a started stack. Stop ends it.
type Running struct {
	procs    []*proc
	stopping chan struct{}
	stopOnce sync.Once
}

type proc struct {
	title, log string
	cmd        *exec.Cmd
	exited     chan struct{}
}

// Start renders the configs and provisions the dashboards (the *.json in dashboards), then starts every program,
// each in Stack.Dir/data/<name> and logging to LogDir/stack-<name>.log. It starts nothing when a part is missing or
// a port the stack needs is taken, and stops what it started when one program fails to start. A program that exits
// before Stop is reported to report.
func (s Stack) Start(ctx context.Context, dashboards fs.FS, report io.Writer) (*Running, error) {
	if missing, err := s.Missing(); err != nil || len(missing) > 0 {
		return nil, errors.Join(err, s.notInstalled(missing))
	}
	if err := s.portsFree(ctx); err != nil {
		return nil, err
	}
	if err := s.writeConfigs(dashboards); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.LogDir, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", s.LogDir, err)
	}
	r := &Running{stopping: make(chan struct{})}
	for _, p := range s.Parts {
		args, err := s.args(p)
		if err == nil {
			err = r.start(s, p, args, report)
		}
		if err != nil {
			r.Stop(time.Second)
			return nil, err
		}
	}
	return r, nil
}

func (s Stack) notInstalled(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("the local stack in %s lacks %v; run ember up, which downloads it, or rerun ember setup --endpoint "+
		"URL to export elsewhere", s.Dir, missing)
}

// portsFree fails, naming the port and its program, when something already listens on one of the stack's ports:
// most likely a stack that an earlier, killed ember run left.
func (s Stack) portsFree(ctx context.Context) error {
	var lc net.ListenConfig
	for _, o := range s.Ports.all() {
		l, err := lc.Listen(ctx, "tcp", loopback(o.port))
		if err != nil {
			return fmt.Errorf("the local stack's %s needs %s, which is in use (%w). Stop what holds it, such as a "+
				"stack an earlier ember run left, then run ember up again", o.title, loopback(o.port), err)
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

func (r *Running) start(s Stack, p Part, args []string, report io.Writer) error {
	log, err := os.OpenFile(s.log(p.Name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the log of %s: %w", p.Title, err)
	}
	defer func() { _ = log.Close() }()                // the child has its own handle
	cmd := exec.Command(p.Executable(s.Dir), args...) //nolint:gosec // a pinned program Install verified
	cmd.Dir = s.data(p.Name)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w; see %s", p.Title, err, s.log(p.Name))
	}
	pr := &proc{title: p.Title, log: s.log(p.Name), cmd: cmd, exited: make(chan struct{})}
	r.procs = append(r.procs, pr)
	go func() {
		err := cmd.Wait()
		close(pr.exited)
		select {
		case <-r.stopping:
		default:
			// The report goes to ember run's log; nothing is left to tell if writing it fails.
			_, _ = fmt.Fprintf(report, "local stack: %s exited (%v); see %s. Run ember down, then ember up, to restart it\n",
				pr.title, err, pr.log)
		}
	}()
	return nil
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
