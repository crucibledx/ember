package sessions

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

// blockingTraces stands in for a slow exporter: its first call signals entered, then every call blocks until
// unblock is called or, when honorCancel is set, until the poll's context is cancelled.
type blockingTraces struct {
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
	honorCancel bool
}

func newBlockingTraces(t *testing.T, honorCancel bool) *blockingTraces {
	t.Helper()
	b := &blockingTraces{entered: make(chan struct{}), release: make(chan struct{}), honorCancel: honorCancel}
	t.Cleanup(b.unblock)
	return b
}
func (b *blockingTraces) unblock()                          { b.releaseOnce.Do(func() { close(b.release) }) }
func (*blockingTraces) Capabilities() consumer.Capabilities { return consumer.Capabilities{} }
func (b *blockingTraces) ConsumeTraces(ctx context.Context, _ ptrace.Traces) error {
	b.enterOnce.Do(func() { close(b.entered) })
	if !b.honorCancel {
		<-b.release
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}
func (b *blockingTraces) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-b.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first poll did not send traces after Start")
	}
}

// newSyntheticReceiver returns an unstarted receiver over runs synthetic sessions in a temporary home, and the host
// to start it with.
func newSyntheticReceiver(t *testing.T, runs, turns int, traces consumer.Traces) (*sessionReceiver, component.Host) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(name, home)
	}
	factory := registry.NewFactory()
	id := component.MustNewID("ember")
	ext, err := factory.Create(ctx, extensiontest.NewNopSettings(id.Type()), factory.CreateDefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	host := registryHost{extensions: map[component.ID]component.Component{id: ext}}
	if err = ext.Start(ctx, host); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Shutdown(ctx) })
	cfg := createDefaultConfig().(*Config)
	cfg.Home = t.TempDir()
	cfg.Poll = time.Hour
	r := newSessionReceiver(cfg, zap.NewNop(), "")
	r.core.now = func() time.Time { return syntheticStart.Add(24 * time.Hour) }
	r.core.adapters = []harness.Adapter{writeSyntheticRuns(t, home, runs, turns)}
	r.traces, r.logs, r.metrics = traces, consumertest.NewNop(), consumertest.NewNop()
	return r, host
}

func within(t *testing.T, limit time.Duration, what string, fn func() error) error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- fn() }()
	select {
	case err := <-result:
		return err
	case <-time.After(limit):
		t.Fatalf("%s did not return within %s", what, limit)
		return nil
	}
}

func TestReceiverStartDoesNotWaitForFirstPoll(t *testing.T) {
	traces := newBlockingTraces(t, true)
	r, host := newSyntheticReceiver(t, 3, 2, traces)
	if err := within(t, 5*time.Second, "Start", func() error { return r.Start(context.Background(), host) }); err != nil {
		t.Fatal(err)
	}
	traces.waitEntered(t)
	// Longer than shutdownWait, so a poll that ignores cancellation fails on Shutdown's error, not on this limit.
	if err := within(t, 2*r.shutdownWait, "Shutdown", func() error { return r.Shutdown(context.Background()) }); err != nil {
		t.Fatalf("Shutdown did not stop the running poll: %v", err)
	}
}

func TestReceiverShutdownWaitIsBounded(t *testing.T) {
	traces := newBlockingTraces(t, false)
	r, host := newSyntheticReceiver(t, 3, 2, traces)
	r.shutdownWait = 50 * time.Millisecond
	if err := r.Start(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	traces.waitEntered(t)
	err := within(t, 5*time.Second, "Shutdown", func() error { return r.Shutdown(context.Background()) })
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("Shutdown with a stuck consumer = %v, want a still running error", err)
	}
	traces.unblock()
	<-r.done
}

func TestReceiverRestartWaitsForLeftoverPoll(t *testing.T) {
	ctx := context.Background()
	traces := newBlockingTraces(t, false)
	r, host := newSyntheticReceiver(t, 3, 2, traces)
	r.shutdownWait = 50 * time.Millisecond
	if err := r.Start(ctx, host); err != nil {
		t.Fatal(err)
	}
	traces.waitEntered(t)
	if err := r.Shutdown(ctx); err == nil {
		t.Fatal("Shutdown with a stuck consumer returned nil")
	}
	if err := within(t, 5*time.Second, "Start", func() error { return r.Start(ctx, host) }); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("Start while the previous poll runs = %v, want a still running error", err)
	}
	traces.unblock()
	r.shutdownWait = 5 * time.Second
	if err := within(t, 10*time.Second, "Start", func() error { return r.Start(ctx, host) }); err != nil {
		t.Fatalf("Start after the previous poll stopped: %v", err)
	}
	if err := within(t, 10*time.Second, "Shutdown", func() error { return r.Shutdown(ctx) }); err != nil {
		t.Fatal(err)
	}
}

func TestPollStopsSendingOnceCancelled(t *testing.T) {
	c, _, _ := newSyntheticCore(t, 20, 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	traces, err := consumer.NewTraces(func(context.Context, ptrace.Traces) error {
		cancel()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	logs, metrics := &consumertest.LogsSink{}, &consumertest.MetricsSink{}
	c.traces, c.logs, c.metrics = traces, logs, metrics
	if err = c.Poll(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Poll cancelled while sending = %v, want context.Canceled", err)
	}
	if logs.LogRecordCount() != 0 || metrics.DataPointCount() != 0 {
		t.Fatalf("cancelled poll still sent %d log records and %d data points", logs.LogRecordCount(), metrics.DataPointCount())
	}
	if err = c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if logs.LogRecordCount() == 0 || metrics.DataPointCount() == 0 {
		t.Fatal("the poll after a cancelled one did not send the remaining signals")
	}
}

// cancelAfter is a context whose Err reports cancellation from its after-th call on, so a test can cancel a poll
// at each point where it checks its context.
type cancelAfter struct {
	context.Context
	calls, after int
}

func (c *cancelAfter) Err() error {
	c.calls++
	if c.after > 0 && c.calls >= c.after {
		return context.Canceled
	}
	return nil
}

// TestPollCancelledAnywhereLosesNothing cancels a first poll at every context check in turn. Whatever the
// cancelled poll did not send, including tool spans it had reserved, the next poll must send, so the two polls
// together send exactly what one uncancelled poll does.
func TestPollCancelledAnywhereLosesNothing(t *testing.T) {
	type totals struct{ spans, logs, points int }
	run := func(after int) (totals, int) {
		c, _, _ := newSyntheticCore(t, 4, 3)
		traces, logs, metrics := &consumertest.TracesSink{}, &consumertest.LogsSink{}, &consumertest.MetricsSink{}
		c.traces, c.logs, c.metrics = traces, logs, metrics
		ctx := &cancelAfter{Context: context.Background(), after: after}
		if err := c.Poll(ctx); after > 0 && !errors.Is(err, context.Canceled) {
			t.Fatalf("poll cancelled at check %d = %v, want context.Canceled", after, err)
		}
		if err := c.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		return totals{traces.SpanCount(), logs.LogRecordCount(), metrics.DataPointCount()}, ctx.calls
	}
	want, checks := run(0)
	if want.spans == 0 || want.logs == 0 || want.points == 0 {
		t.Fatalf("uncancelled polls sent %+v", want)
	}
	for after := 1; after <= checks; after++ {
		if got, _ := run(after); got != want {
			t.Fatalf("cancelled at check %d of %d: the polls sent %+v, want %+v", after, checks, got, want)
		}
	}
}
