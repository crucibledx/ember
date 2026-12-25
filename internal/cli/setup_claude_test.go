package cli

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crucibledx/ember/internal/doctor"
)

// managedFiles serves the file at managed in place of Claude Code's Linux managed settings, which a test cannot write.
type managedFiles struct {
	doctor.Files
	managed string
}

const claudeManagedLinux = "/etc/claude-code/managed-settings.json"

func (m managedFiles) ReadFile(name string) ([]byte, error) {
	if name == claudeManagedLinux {
		name = m.managed
	}
	return m.Files.ReadFile(name)
}

func (m managedFiles) Perm(name string) (fs.FileMode, error) {
	if name == claudeManagedLinux {
		name = m.managed
	}
	return m.Files.Perm(name)
}

func TestSetupLeavesManagedSignalsAndExits2(t *testing.T) {
	home := t.TempDir()
	settings := filepath.Join(home, ".claude", "settings.json")
	writeFile(t, settings, "{}\n")
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	writeFile(t, managed, `{"env":{"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":"https://corp.example"}}`)
	ts := newTestSystem(t, home)
	ts.Files = managedFiles{Files: ts.Files, managed: managed}
	dry := ts.run("--dry-run", "--endpoint", "https://backend.example")
	if dry.code != 2 || !strings.Contains(dry.stderr, "setup would write nothing for them") || strings.Contains(dry.stderr, "everything else is set up") {
		t.Fatalf("--dry-run: exit %d\n%s", dry.code, dry.stderr)
	}
	if written := readFile(t, settings); written != "{}\n" {
		t.Fatalf("--dry-run wrote settings.json:\n%s", written)
	}
	for _, args := range [][]string{{"--endpoint", "https://backend.example"}, {"--force"}} {
		r := ts.run(args...)
		if r.code != 2 {
			t.Fatalf("%v: exit %d, want 2\n%s%s", args, r.code, r.stdout, r.stderr)
		}
		mustContain(t, "stderr", r.stderr, "conflict: "+claudeManagedLinux, "key:     env.OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
			"current: https://corp.example", "straight to the destination they name", "setup wrote nothing for them")
		written := readFile(t, settings)
		if strings.Contains(written, "OTEL_EXPORTER_OTLP_LOGS_") || !strings.Contains(written, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") {
			t.Errorf("%v: settings.json =\n%s\nwant every signal but logs set up", args, written)
		}
	}
}
