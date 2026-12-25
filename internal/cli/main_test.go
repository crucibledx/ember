package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/buildinfo"
	"github.com/crucibledx/ember/internal/config"
)

// fakeRunEnv makes this test binary act as `ember run` when up starts it: "serve" answers /status on listen.status
// of EMBER_HOME/config.yaml, "stubborn" does too but ignores SIGTERM, "silent" never answers, "fail" exits at once.
const fakeRunEnv = "EMBER_TEST_FAKE_RUN"

// realRunEnv makes this test binary act as the ember binary itself, with the real components.
const realRunEnv = "EMBER_TEST_REAL_RUN"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeRunEnv); mode != "" {
		os.Exit(fakeRun(mode))
	}
	if os.Getenv(realRunEnv) != "" {
		os.Exit(ExitCode(NewRootCommand(buildinfo.Info{}, testCollectorSettings(), NewSystem()).Execute()))
	}
	os.Exit(m.Run())
}

func fakeRun(mode string) int {
	// A test that fails before stopping it leaves nothing running for long.
	go func() {
		time.Sleep(2 * time.Minute)
		os.Exit(3)
	}()
	_, _ = fmt.Fprintln(os.Stderr, "fake run: starting with args", strings.Join(os.Args[1:], " "))
	switch mode {
	case "fail":
		_, _ = fmt.Fprintln(os.Stderr, "fake run: cannot listen")
		return 1
	case "silent":
		time.Sleep(time.Hour)
		return 0
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("EMBER_HOME"), "config.yaml"))
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg, err := config.Decode(bytes.NewReader(data))
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	addr, err := config.StatusAddr(cfg, os.LookupEnv)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	current, err := user.Current()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	body, _ := json.Marshal(map[string]any{"version": "test", "mode": cfg.Mode, "pid": os.Getpid(), "user": current.Username})
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	})}
	_ = server.Serve(listener)
	return 1
}
