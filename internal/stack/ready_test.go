package stack

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// serveReady answers 200 on a loopback port of its own while ready says so, 503 otherwise, and returns the port.
func serveReady(t *testing.T, ready func() bool) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: l, Config: &http.Server{ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if ready() {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		})}}
	srv.Start()
	t.Cleanup(srv.Close)
	return l.Addr().(*net.TCPAddr).Port
}

func TestStackWaitRechecks(t *testing.T) {
	// Prometheus answers once and then goes away; only after that does Grafana get ready. The stack never is.
	var promAsked, grafanaUp atomic.Bool
	always := func() bool { return true }
	s := Stack{LogDir: t.TempDir(), Ports: Ports{
		Prometheus: serveReady(t, func() bool {
			if promAsked.CompareAndSwap(false, true) {
				return true
			}
			grafanaUp.Store(true)
			return false
		}),
		Grafana: serveReady(t, grafanaUp.Load), Loki: serveReady(t, always), Tempo: serveReady(t, always),
		TempoOTLP: serveReady(t, always),
	}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := s.Wait(ctx, http.DefaultClient)
	if err == nil || !strings.Contains(err.Error(), "Prometheus (") || strings.Contains(err.Error(), "Grafana (") {
		t.Errorf("err = %v, want Prometheus, which stopped answering, and not Grafana", err)
	}
}
