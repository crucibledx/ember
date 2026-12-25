//go:build !windows

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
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
	"github.com/crucibledx/ember/internal/stack"
)

func TestRunStartsAndStopsStack(t *testing.T) {
	sys, emberHome, status := upHome(t, "")
	home := filepath.Dir(emberHome)
	t.Setenv("HOME", home)
	writeFile(t, filepath.Join(emberHome, "config.yaml"), fmt.Sprintf("listen: {grpc: %q, http: %q, status: %q}\n"+
		"export: {endpoint: http://127.0.0.1:%d, protocol: http/protobuf}\nprivacy: {human_identity: off}\nstack: true\n",
		freeAddr(t), freeAddr(t), status, freePort(t)))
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
	sys.StackPorts = stack.Ports{Grafana: freePort(t), Prometheus: freePort(t), Loki: freePort(t), Tempo: freePort(t),
		TempoOTLP: freePort(t), LokiGRPC: freePort(t), TempoGRPC: freePort(t), TempoMemberlist: freePort(t)}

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
