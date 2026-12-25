package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	tests := []struct {
		args       []string
		dryRunExit string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{args: []string{"version"}, dryRunExit: "0", wantStdout: "ember 0.0.0 (test, unknown) otelcol 0.0.0 " + runtime.GOOS + "/" + runtime.GOARCH + "\n"},
		{args: []string{"setup", "--dry-run"}, dryRunExit: "2", wantCode: 2, wantStdout: "dry run: no changes\n"},
		{args: []string{"setup", "--dry-run"}, dryRunExit: "x", wantCode: 1, wantStdout: "dry run: no changes\n", wantStderr: "dryRunExit \"x\" is not a number\n"},
		{args: []string{"wait"}, dryRunExit: "0"},
		{args: []string{"setup"}, dryRunExit: "0", wantCode: 64, wantStderr: "unexpected arguments: setup\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " ")+" "+tt.dryRunExit, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if code := run(tt.args, calls, tt.dryRunExit, strings.NewReader("input\n"), &stdout, &stderr); code != tt.wantCode {
				t.Errorf("exit %d, want %d", code, tt.wantCode)
			}
			if stdout.String() != tt.wantStdout || stderr.String() != tt.wantStderr {
				t.Errorf("stdout %q, stderr %q; want %q, %q", stdout.String(), stderr.String(), tt.wantStdout, tt.wantStderr)
			}
		})
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "version\nsetup --dry-run\nsetup --dry-run\nwait\nsetup\n"; string(got) != want {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestRunWithoutCallsFile(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"version"}, "", "0", strings.NewReader(""), &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
}
