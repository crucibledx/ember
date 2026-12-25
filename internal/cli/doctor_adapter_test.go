package cli

import (
	"io/fs"
	"net"
	"path/filepath"
	"testing"

	"github.com/crucibledx/ember/internal/doctor"
	"github.com/crucibledx/ember/internal/freeport"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/harness/harnesstest"
)

// acmeAdapter is defined only in this test file: setup and doctor must pick it up from System.Adapters alone.
type acmeAdapter struct{}

func (acmeAdapter) Name() string { return "acme-test" }

func (acmeAdapter) Detect(harness.Env) harness.Detection {
	return harness.Detection{Installed: true, Version: "9.9.9"}
}

func (acmeAdapter) Setup(_ harness.Env, opts harness.SetupOptions) []harness.Change {
	return []harness.Change{{Target: harness.EnvShell, Key: "ACME_OTEL_ENDPOINT", Value: "http://" + opts.ListenHTTP}}
}

func (acmeAdapter) Sessions(harness.Env) ([]harness.SessionRef, error) { return nil, nil }

func (acmeAdapter) Parse(fs.FS, harness.SessionRef) (harness.Run, error) {
	return harness.Run{}, harness.ErrNoRecords
}

func (acmeAdapter) Mapping() harness.Mapping { return harness.Mapping{} }

func TestFakeAdapterNeedsNoCoreChange(t *testing.T) {
	harnesstest.Run(t, func() harness.Adapter { return acmeAdapter{} })
	home := t.TempDir()
	ts := newTestSystem(t, home)
	ts.Adapters = func() []harness.Adapter { return append(harness.Adapters(), acmeAdapter{}) }
	ts.LookupEnv = func(key string) (string, bool) { v, ok := ts.env[key]; return v, ok }
	ts.Dial = (&net.Dialer{}).DialContext
	addrs := freeport.Addrs(t, freeport.CLI, 4)
	endpoint := "http://" + addrs[0]
	writeFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: "+addrs[1]+", http: "+addrs[2]+
		", status: "+addrs[3]+"}\nexport: {endpoint: "+endpoint+"}\nprivacy: {human_identity: off}\n")

	dry := ts.run("--dry-run", "--endpoint", endpoint)
	mustContain(t, "setup --dry-run", dry.stdout, "  acme-test: detected 9.9.9", "create "+filepath.Join(home, ".ember", "env.sh"))
	before := runEmber(ts.System, "doctor")
	wantLine(t, before.stdout, doctor.Warn, "setup.acme-test", "setup is not applied", "Fix: run ember setup --harness acme-test")
	for _, id := range []string{"sessions.acme-test", "parser.acme-test", "native.acme-test", "content.acme-test"} {
		wantLine(t, before.stdout, doctor.OK, id)
	}
	if res := ts.run("--endpoint", endpoint); res.code != 0 {
		t.Fatalf("setup: exit %d\n%s", res.code, res.stderr)
	}
	wantLine(t, runEmber(ts.System, "doctor").stdout, doctor.OK, "setup.acme-test", "setup is applied (1 settings match)")
}
