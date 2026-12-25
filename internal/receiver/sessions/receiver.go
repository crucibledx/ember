package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.uber.org/zap"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/extension/registry"
)

type sessionReceiver struct {
	config  *Config
	traces  consumer.Traces
	metrics consumer.Metrics
	logs    consumer.Logs
	core    *core
	// problems is nil unless a problem reports file is configured and the receiver is in a logs pipeline.
	problems *problemTail
	mu       sync.Mutex
	started  int
	cancel   context.CancelFunc
	done     chan struct{}
	// shutdownWait bounds how long Shutdown waits for a running poll to stop. The collector's own shutdown has no
	// deadline, so a consumer that ignores cancellation would otherwise keep the process from exiting.
	shutdownWait time.Duration
}

func newSessionReceiver(config *Config, logger *zap.Logger, version string) *sessionReceiver {
	core := newCore(config, nil)
	core.log = logger
	hostName, err := os.Hostname()
	if err != nil && logger != nil {
		logger.Warn("host name unavailable, runs without a host id get no host.name", zap.Error(err))
	}
	core.resource = newResource(version, hostName)
	return &sessionReceiver{config: config, core: core, shutdownWait: 5 * time.Second}
}
func (r *sessionReceiver) Start(ctx context.Context, host component.Host) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started > 0 {
		r.started++
		return nil
	}
	if err := r.waitPreviousPoll(); err != nil {
		return err
	}
	r.core.traces, r.core.metrics, r.core.logs = r.traces, r.metrics, r.logs
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	r.core.userHome = userHome
	if r.config.Home == "" {
		r.config.Home = filepath.Join(userHome, ".ember")
	}
	reg, err := registry.FromHost(host, r.config.Registry)
	if err != nil {
		return err
	}
	r.core.registry = reg
	if err = r.core.start(r.config.Home); err != nil {
		return err
	}
	reg.SetSource(r.core)
	r.problems = r.newProblemTail(reg, userHome)
	pollCtx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.done = make(chan struct{})
	r.started = 1
	go r.loop(pollCtx)
	return nil
}

// loop runs the first poll right away instead of in Start, so a large backlog does not delay the collector's
// startup.
func (r *sessionReceiver) loop(ctx context.Context) {
	defer close(r.done)
	r.poll(ctx)
	ticker := time.NewTicker(r.config.Poll)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.poll(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// waitPreviousPoll waits for a poll that outlived the last Shutdown, so a restart neither runs two poll loops nor
// changes the consumers under a running poll.
func (r *sessionReceiver) waitPreviousPoll() error {
	if r.done == nil {
		return nil
	}
	timer := time.NewTimer(r.shutdownWait)
	defer timer.Stop()
	select {
	case <-r.done:
		return nil
	case <-timer.C:
		return errors.New("the previous session poll is still running")
	}
}

// poll reads the problem reports after the sessions, so a report finds its agent's run in the registry.
func (r *sessionReceiver) poll(ctx context.Context) {
	r.reportPoll(r.core.Poll(ctx))
	if r.problems != nil {
		if err := r.problems.Poll(ctx); err != nil && !errors.Is(err, context.Canceled) {
			r.core.logger().Error("problem reports poll failed", zap.Error(err))
		}
	}
}
func (r *sessionReceiver) reportPoll(err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		r.core.logger().Error("session poll failed", zap.Error(err))
	}
}
func (r *sessionReceiver) newProblemTail(reg *registry.Registry, userHome string) *problemTail {
	if r.config.ProblemsFile == "" || r.logs == nil {
		return nil
	}
	harnesses := make([]string, 0, len(r.core.adapters))
	for _, adapter := range r.core.adapters {
		harnesses = append(harnesses, adapter.Name())
	}
	return &problemTail{path: config.HomePath(r.config.ProblemsFile, userHome), home: r.config.Home,
		lookback: r.config.Lookback, logs: r.logs, registry: reg, harnesses: harnesses, resource: r.core.resource,
		now: time.Now, log: r.core.logger()}
}
func (r *sessionReceiver) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	if r.started == 0 {
		r.mu.Unlock()
		return nil
	}
	r.started--
	if r.started > 0 {
		r.mu.Unlock()
		return nil
	}
	cancel, done := r.cancel, r.done
	r.core.registry.SetSource(nil)
	r.mu.Unlock()
	cancel()
	timer := time.NewTimer(r.shutdownWait)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("session poll still running %s after shutdown began", r.shutdownWait)
	}
}
