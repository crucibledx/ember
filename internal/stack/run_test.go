package stack

import (
	"context"
	"errors"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/crucibledx/ember/dashboards"
)

// fakeScript runs this test binary as the program the script's name says.
const fakeScript = "#!/bin/sh\nEMBER_STACK_FAKE=\"$0\" exec \"$STACK_FAKE_BIN\" \"$@\"\n"

// fakeStack installs the four programs, each a fakeScript, from a fake release server into a temp EMBER_HOME, with
// free ports.
func fakeStack(t *testing.T) Stack {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the local stack runs on macOS and Linux")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STACK_FAKE_BIN", exe)
	r := newReleases(t, map[string][]byte{
		"/prometheus.tar.gz": tarGz(t, entry{name: "prometheus-9/prometheus", body: fakeScript, mode: 0o755}),
		"/tempo.tar.gz":      tarGz(t, entry{name: "tempo", body: fakeScript, mode: 0o755}),
		"/loki.zip":          zipped(t, entry{name: "loki-os-arch", body: fakeScript, mode: 0o755}),
		"/grafana.tar.gz": tarGz(t, entry{name: "grafana-9/bin/grafana", body: fakeScript, mode: 0o755},
			entry{name: "grafana-9/conf/defaults.ini", body: "[server]\n", mode: 0o644}),
	})
	part := func(name, file, strip, exe string) Part {
		body := r.files["/"+file]
		return Part{Component: Component{Name: name, Title: strings.ToUpper(name[:1]) + name[1:], Version: "9"},
			Archive: Archive{URL: r.URL + "/" + file, SHA256: sum(body), Size: int64(len(body)), Strip: strip, Exe: exe}}
	}
	home := t.TempDir()
	s := Stack{Dir: filepath.Join(home, "stack"), LogDir: filepath.Join(home, "logs"), Parts: []Part{
		part("prometheus", "prometheus.tar.gz", "prometheus-9", "prometheus"), part("tempo", "tempo.tar.gz", "", "tempo"),
		part("loki", "loki.zip", "", "loki-os-arch"), part("grafana", "grafana.tar.gz", "grafana-9", "bin/grafana"),
	}}
	if err := Install(context.Background(), r.Client(), s.Dir, s.Parts, r.out); err != nil {
		t.Fatal(err)
	}
	p := freePorts(t, 8)
	s.Ports = Ports{Grafana: p[0], Prometheus: p[1], Loki: p[2], Tempo: p[3],
		TempoOTLP: p[4], LokiGRPC: p[5], TempoGRPC: p[6], TempoMemberlist: p[7]}
	return s
}

// Test ports come from below the ephemeral ranges (Linux 32768-60999, macOS 49152-65535). The OS gives an ephemeral
// port to any bind to port 0 or outgoing connection, also those of the test binaries go test runs alongside this one,
// so one picked there and released could be taken before the fake program binds it, or picked twice in one stack.
// The walk starts at random so that two runs of these tests at once rarely meet.
const firstTestPort, testPorts = 20000, 5000

func freePorts(t *testing.T, n int) []int {
	t.Helper()
	start := rand.IntN(testPorts)
	ports := make([]int, 0, n)
	for i := 0; i < testPorts && len(ports) < n; i++ {
		port := firstTestPort + (start+i)%testPorts
		if l, err := net.Listen("tcp", loopback(port)); err == nil {
			_ = l.Close()
			ports = append(ports, port)
		}
	}
	if len(ports) < n {
		t.Fatalf("no %d free ports in %d-%d", n, firstTestPort, firstTestPort+testPorts-1)
	}
	return ports
}

func TestStackRun(t *testing.T) {
	s := fakeStack(t)
	report := &lockedBuffer{}
	running, err := s.Start(context.Background(), dashboards.Files(), report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { running.Stop(time.Second) })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.Wait(ctx, http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	// running.pids names this ember run and the four programs, written whole, with no temporary file left.
	if data, err := os.ReadFile(s.pidFile()); err != nil || len(strings.Fields(string(data))) != 5 {
		t.Errorf("running.pids = %q, %v; want 5 pids", data, err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(s.Dir, ".running.pids-*")); len(tmp) > 0 {
		t.Errorf("temporary files left: %v", tmp)
	}
	// Every port of the stack is bound on 127.0.0.1, by the program its config gives it to.
	for _, o := range s.Ports.all() {
		name := strings.ToLower(o.title)
		log, _ := os.ReadFile(s.log(name))
		if !strings.Contains(string(log), "listening on "+loopback(o.port)+"\n") {
			t.Errorf("%s does not listen on %s:\n%s", o.title, loopback(o.port), log)
		}
	}

	t.Run("a second start finds the stack running and starts nothing", func(t *testing.T) {
		_, err := s.Start(context.Background(), dashboards.Files(), report)
		if err == nil || !strings.Contains(err.Error(), "another ember run already runs the local stack in "+s.Dir) {
			t.Errorf("err = %v, want the stack running", err)
		}
	})

	t.Run("a program that exits is reported", func(t *testing.T) {
		if err := running.procs[1].cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-running.procs[1].exited
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(report.String(), "local stack: Tempo exited") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !strings.Contains(report.String(), "see "+s.log("tempo")) {
			t.Errorf("report %q, want Tempo's exit and log", report.String())
		}
	})

	running.Stop(time.Second)
	for _, p := range running.procs {
		if p.cmd.ProcessState == nil {
			t.Errorf("%s still runs after Stop", p.title)
		}
	}
	for _, o := range s.Ports.all() {
		l, err := net.Listen("tcp", loopback(o.port))
		if err != nil {
			t.Errorf("%s still held after Stop: %v", loopback(o.port), err)
			continue
		}
		_ = l.Close()
	}
	if strings.Count(report.String(), "exited") != 1 {
		t.Errorf("report %q; Stop's own exits are not news", report.String())
	}
}

func TestStackProgramEnv(t *testing.T) {
	got := programEnv([]string{"PATH=/bin", "GF_SERVER_HTTP_ADDR=0.0.0.0", "EMBER_HASH_KEY=secret", "HOME=/h"})
	if strings.Join(got, " ") != "PATH=/bin HOME=/h" {
		t.Errorf("programEnv = %v, want Grafana's and Ember's variables dropped", got)
	}
}

func TestStackConfigs(t *testing.T) {
	s := fakeStack(t)
	// A home with a space and a quote still renders valid YAML.
	s.Dir = filepath.Join(t.TempDir(), `a "b" c`, "stack")
	if err := s.writeConfigs(dashboards.Files()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"prometheus.yml", "tempo.yaml", "loki.yaml", "provisioning/datasources/ember.yaml",
		"provisioning/dashboards/ember.yaml"} {
		data, err := os.ReadFile(s.conf(filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Errorf("%s is not YAML: %v\n%s", name, err, data)
		}
	}
	read := func(elem ...string) string {
		data, err := os.ReadFile(s.conf(elem...))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if prom := read("prometheus.yml"); !strings.Contains(prom, "translation_strategy: UnderscoreEscapingWithSuffixes\n") {
		t.Errorf("prometheus.yml does not pin the translation:\n%s", prom)
	}
	var provider struct {
		Providers []struct{ Options struct{ Path string } }
	}
	if err := yaml.Unmarshal([]byte(read("provisioning", "dashboards", "ember.yaml")), &provider); err != nil ||
		len(provider.Providers) != 1 || provider.Providers[0].Options.Path != s.conf("dashboards") {
		t.Fatalf("dashboard provider %+v, %v; want %s", provider, err, s.conf("dashboards"))
	}
	want, _ := fs.Glob(dashboards.Files(), "*.json")
	got, _ := filepath.Glob(filepath.Join(provider.Providers[0].Options.Path, "*.json"))
	if len(want) < 4 || len(got) != len(want) {
		t.Errorf("provisioned %v, want %v", got, want)
	}
	ds := read("provisioning", "datasources", "ember.yaml")
	for _, port := range []int{s.Ports.Prometheus, s.Ports.Tempo, s.Ports.Loki} {
		if !strings.Contains(ds, "url: http://"+loopback(port)+"\n") {
			t.Errorf("datasources lack port %d:\n%s", port, ds)
		}
	}
	if ini := read("grafana.ini"); !strings.Contains(ini, "http_addr = 127.0.0.1\n") ||
		!strings.Contains(ini, "provisioning = "+s.conf("provisioning")+"\n") {
		t.Errorf("grafana.ini:\n%s", ini)
	}
}

func TestStackStartRefuses(t *testing.T) {
	s := fakeStack(t)
	held, err := net.Listen("tcp", loopback(s.Ports.Loki))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Start(context.Background(), dashboards.Files(), &lockedBuffer{})
	_ = held.Close()
	if err == nil || !strings.Contains(err.Error(), "the local stack's Loki needs "+loopback(s.Ports.Loki)+", which is in use") {
		t.Errorf("err = %v, want Loki's port in use", err)
	}

	if err := os.RemoveAll(s.Parts[3].Dir(s.Dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(context.Background(), dashboards.Files(), &lockedBuffer{}); err == nil ||
		!strings.Contains(err.Error(), "lacks [Grafana]; run ember up, which downloads it") {
		t.Errorf("err = %v, want Grafana missing", err)
	}
	if _, err := os.Stat(s.conf()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("wrote configs for a stack it could not start: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err = s.Wait(ctx, http.DefaultClient)
	if err == nil || !strings.Contains(err.Error(), "Prometheus (http://"+loopback(s.Ports.Prometheus)+"/-/ready; log "+s.log("prometheus")+")") {
		t.Errorf("err = %v, want Prometheus named with its log", err)
	}
}
