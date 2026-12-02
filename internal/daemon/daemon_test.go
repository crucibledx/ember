package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ember.log")
	before := "from an earlier run\n"
	long := strings.Repeat("x", tailBytes) + "\n"
	if err := os.WriteFile(path, []byte(before+long+"line 1\nline 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	offset := int64(len(before))
	if got := tail(path, offset); got != "line 1\nline 2" {
		t.Errorf("tail = %q, want the whole lines after the 64 KiB cut", got)
	}
	if got := tail(path, 1<<30); !strings.Contains(got, "truncated") || strings.Contains(got, "<nil>") {
		t.Errorf("tail of a truncated log = %q", got)
	}
}
