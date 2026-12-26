package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/daemon"
	"github.com/crucibledx/ember/internal/freeport"
	"github.com/crucibledx/ember/internal/stack"
)

// stackHome is upHome with stack: true and one fake stack part, served by a fake release server.
func stackHome(t *testing.T, mode string, sha string) (System, string) {
	t.Helper()
	sys, emberHome, status := upHome(t, mode)
	writeStackConfig(t, emberHome, status)
	archive := []byte("not really a tar.gz")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	t.Cleanup(srv.Close)
	if sha == "" {
		s := sha256.Sum256(archive)
		sha = hex.EncodeToString(s[:])
	}
	part := stack.Part{Component: stack.Component{Name: "prometheus", Title: "Prometheus", Version: "9"},
		Archive: stack.Archive{URL: srv.URL + "/prometheus.tar.gz", SHA256: sha, Size: int64(len(archive)), Exe: "prometheus"}}
	sys.StackParts = func() ([]stack.Part, error) { return []stack.Part{part}, nil }
	sys.StackClient = srv.Client()
	sys.OS = "linux"
	return sys, emberHome
}

func writeStackConfig(t *testing.T, emberHome, status string) {
	t.Helper()
	writeUpConfig(t, emberHome, status)
	cfg := filepath.Join(emberHome, "config.yaml")
	writeFile(t, cfg, readFile(t, cfg)+"stack: true\n")
}

// readyStack answers every readiness check of the stack on loopback ports of its own.
func readyStack(t *testing.T) stack.Ports {
	t.Helper()
	port := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &httptest.Server{Listener: l, Config: &http.Server{ReadHeaderTimeout: time.Second,
			Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}}
		srv.Start()
		t.Cleanup(srv.Close)
		return l.Addr().(*net.TCPAddr).Port
	}
	return stack.Ports{Grafana: port(), Prometheus: port(), Loki: port(), Tempo: port(), TempoOTLP: port()}
}

func TestUpStack(t *testing.T) {
	t.Run("a checksum mismatch fails before anything starts", func(t *testing.T) {
		sys, emberHome := stackHome(t, "serve", strings.Repeat("0", 64))
		res := runEmber(sys, "up")
		if res.code != 1 || !strings.HasPrefix(res.stdout, "Installing the local stack (Prometheus 9) into ") ||
			!strings.Contains(res.stderr, "checksum mismatch for prometheus.tar.gz") ||
			!strings.Contains(res.stderr, "nothing was unpacked or started") {
			t.Fatalf("up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		noFile(t, daemon.PathsIn(emberHome).PID, "up started ember run")
		noFile(t, filepath.Join(emberHome, "stack", "prometheus-9"), "up unpacked a mismatched archive")
	})

	t.Run("up waits for the stack and prints Grafana", func(t *testing.T) {
		sys, emberHome := stackHome(t, "serve", "")
		// Installed already, so up downloads nothing.
		if err := os.MkdirAll(filepath.Join(emberHome, "stack", "prometheus-9"), 0o700); err != nil {
			t.Fatal(err)
		}
		sys.StackPorts = readyStack(t)
		res := runEmber(sys, "up")
		want := fmt.Sprintf("The local stack is running. Grafana: http://127.0.0.1:%d (dashboards in the Ember folder)\n",
			sys.StackPorts.Grafana)
		if res.code != 0 || !strings.HasSuffix(res.stdout, want) || strings.Contains(res.stdout, "Installing") {
			t.Fatalf("up: exit %d, want %q\n%s%s", res.code, want, res.stdout, res.stderr)
		}
	})

	t.Run("a stack that does not answer fails up and names its log", func(t *testing.T) {
		sys, emberHome := stackHome(t, "serve", "")
		if err := os.MkdirAll(filepath.Join(emberHome, "stack", "prometheus-9"), 0o700); err != nil {
			t.Fatal(err)
		}
		// Ember's status port comes with the stack's, so that it is none of them.
		p := freeport.Take(t, freeport.CLI, 6)
		writeStackConfig(t, emberHome, fmt.Sprintf("127.0.0.1:%d", p[5]))
		sys.StackPorts = stack.Ports{Grafana: p[0], Prometheus: p[1], Loki: p[2], Tempo: p[3], TempoOTLP: p[4]}
		sys.StackWait = 300 * time.Millisecond
		res := runEmber(sys, "up")
		if res.code != 1 || !strings.Contains(res.stdout, "Ember is running") ||
			!strings.Contains(res.stderr, "the local stack is not ready: Prometheus") ||
			!strings.Contains(res.stderr, filepath.Join(emberHome, "logs", "stack-prometheus.log")) ||
			!strings.Contains(res.stderr, "Ember keeps running, and ember down stops it and the stack") {
			t.Fatalf("up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		res = runEmber(sys, "up")
		if res.code != 1 || !strings.Contains(res.stderr, "Ember was already running") {
			t.Errorf("second up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		// Something listens on a stack port: the stack is starting, so up waits as long as for a stack it started.
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", sys.StackPorts.Grafana))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		res = runEmber(sys, "up")
		if res.code != 1 || strings.Contains(res.stderr, "Ember was already running") ||
			!strings.Contains(res.stderr, "after 300ms; Ember keeps running") {
			t.Errorf("third up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("Windows says the stack is unsupported and starts Ember", func(t *testing.T) {
		sys, _ := stackHome(t, "serve", "")
		sys.OS = "windows"
		res := runEmber(sys, "up")
		if res.code != 0 || !strings.Contains(res.stderr, "the local stack (--stack) is not supported on Windows") ||
			!strings.Contains(res.stdout, "Ember is running") {
			t.Errorf("up: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
	})
}

func TestRunStackNotInstalled(t *testing.T) {
	sys, emberHome := stackHome(t, "serve", "")
	res := runEmber(sys, "run")
	if res.code != 1 || !strings.Contains(res.stderr, "the local stack in "+filepath.Join(emberHome, "stack")+
		" lacks [Prometheus]; run ember up, which downloads it") {
		t.Errorf("run: exit %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	// A collector config of one's own starts no stack: the run gets past it to the collector, which fails here.
	res = runEmber(sys, "run", "--collector-config", filepath.Join(emberHome, "own.yaml"))
	if res.code == 0 || strings.Contains(res.stderr, "local stack") {
		t.Errorf("run --collector-config: exit %d\n%s%s", res.code, res.stdout, res.stderr)
	}
}
