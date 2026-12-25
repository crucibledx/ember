//go:build !windows

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/provider/envprovider"
	"go.opentelemetry.io/collector/otelcol"

	"github.com/crucibledx/ember/internal/buildinfo"
	"github.com/crucibledx/ember/internal/daemon"
	"github.com/crucibledx/ember/internal/freeport"
	"github.com/crucibledx/ember/internal/stack"
)

func TestRunStartsAndStopsStack(t *testing.T) {
	sys, emberHome, _ := upHome(t, "")
	home := filepath.Dir(emberHome)
	t.Setenv("HOME", home)
	p := freeport.Take(t, freeport.CLI, 12)
	status := fmt.Sprintf("127.0.0.1:%d", p[11])
	writeFile(t, filepath.Join(emberHome, "config.yaml"), fmt.Sprintf("listen: {grpc: 127.0.0.1:%d, http: 127.0.0.1:%d, "+
		"status: %q}\nexport: {endpoint: http://127.0.0.1:%d, protocol: http/protobuf}\nprivacy: {human_identity: off}\n"+
		"stack: true\n", p[0], p[1], status, p[2]))
	// Each program writes its pid next to itself and waits.
	const program = "#!/bin/sh\necho $$ > \"$0.pid\"\nexec sleep 60\n"
	var parts []stack.Part
	for _, name := range []string{"prometheus", "tempo", "loki", "grafana"} {
		p := stack.Part{Component: stack.Component{Name: name, Title: name, Version: "9"}, Archive: stack.Archive{Exe: "prog"}}
		writeFile(t, p.Executable(filepath.Join(emberHome, "stack")), program)
		if err := os.Chmod(p.Executable(filepath.Join(emberHome, "stack")), 0o755); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, p)
	}
	sys.StackParts = func() ([]stack.Part, error) { return parts, nil }
	sys.StackPorts = stack.Ports{Grafana: p[3], Prometheus: p[4], Loki: p[5], Tempo: p[6],
		TempoOTLP: p[7], LokiGRPC: p[8], TempoGRPC: p[9], TempoMemberlist: p[10]}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := NewRootCommand(buildinfo.Info{}, otelcol.CollectorSettings{Factories: collectorFactories,
		BuildInfo: component.BuildInfo{Command: "ember", Version: "test"},
		ConfigProviderSettings: otelcol.ConfigProviderSettings{ResolverSettings: confmap.ResolverSettings{
			ProviderFactories: []confmap.ProviderFactory{envprovider.NewFactory()}, DefaultScheme: "env"}}}, sys)
	stderr := &syncBuffer{}
	root.SetOut(io.Discard)
	root.SetErr(stderr)
	root.SetArgs([]string{"run"})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	var pids []int
	deadline := time.Now().Add(20 * time.Second)
	for _, p := range parts {
		for {
			data, err := os.ReadFile(p.Executable(filepath.Join(emberHome, "stack")) + ".pid")
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && convErr == nil {
				pids = append(pids, pid)
				break
			}
			if time.Now().After(deadline) {
				log, _ := os.ReadFile(filepath.Join(emberHome, "logs", "stack-"+p.Name+".log"))
				t.Fatalf("%s did not start:\n%s\nits log:\n%s", p.Name, stderr.String(), log)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if _, err := daemon.FetchStatus(ctx, status); err != nil {
		// The collector starts after the stack; give it the rest of the deadline.
		for err != nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
			_, err = daemon.FetchStatus(ctx, status)
		}
		if err != nil {
			t.Fatalf("ember run does not answer: %v\n%s", err, stderr.String())
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v\n%s", err, stderr.String())
	}
	for i, pid := range pids {
		if err := syscall.Kill(pid, 0); err == nil {
			t.Errorf("%s (pid %d) still runs after ember run stopped", parts[i].Name, pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func TestStackLeftovers(t *testing.T) {
	// leftover starts a program with the stack's directory on its command line, as a stack program a killed ember
	// run left, records it with a dead ember run, and returns whether it has exited.
	leftover := func(t *testing.T, emberHome string) func() bool {
		t.Helper()
		dir := filepath.Join(emberHome, "stack")
		cmd := exec.Command(os.Args[0], filepath.Join(dir, "prometheus-9", "prometheus")) //nolint:gosec // this test binary
		cmd.Env = append(os.Environ(), fakeRunEnv+"=silent")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
		dead := exec.Command("true")
		if err := dead.Run(); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "running.pids"), fmt.Sprintf("%d\n%d\n", dead.Process.Pid, cmd.Process.Pid))
		return func() bool {
			select {
			case <-exited:
				return true
			case <-time.After(5 * time.Second):
				return false
			}
		}
	}

	t.Run("down stops them", func(t *testing.T) {
		sys, emberHome := stackHome(t, "serve", "")
		gone := leftover(t, emberHome)
		res := runEmber(sys, "down")
		if res.code != 0 || res.stdout != "Ember is not running.\n"+
			"Stopped 1 of the local stack's programs, which a killed ember run left running.\n" {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if !gone() {
			t.Error("the leftover program still runs")
		}
	})

	t.Run("an up that kills the ember run it started stops them", func(t *testing.T) {
		sys, emberHome := stackHome(t, "silent", "")
		if err := os.MkdirAll(filepath.Join(emberHome, "stack", "prometheus-9"), 0o700); err != nil {
			t.Fatal(err)
		}
		sys.DaemonTimeout = 300 * time.Millisecond
		gone := leftover(t, emberHome)
		res := runEmber(sys, "up")
		if res.code != 1 || !strings.Contains(res.stderr, "did not answer") {
			t.Errorf("up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if !gone() {
			t.Error("the leftover program still runs")
		}
	})
}

// syncBuffer is an output that a test reads while a command writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
