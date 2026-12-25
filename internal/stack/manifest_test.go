package stack

import (
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestStackPinned(t *testing.T) {
	platforms := []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"}
	components := Pinned()
	var names []string
	for _, c := range components {
		names = append(names, c.Name)
		if got := slices.Sorted(maps.Keys(c.Archives)); !slices.Equal(got, platforms) {
			t.Errorf("%s has archives for %v, want %v", c.Name, got, platforms)
		}
		for platform, a := range c.Archives {
			u, err := url.Parse(a.URL)
			if err != nil || u.Scheme != "https" || (u.Host != "github.com" && u.Host != "dl.grafana.com") {
				t.Errorf("%s %s: URL %q is not an official https release URL", c.Name, platform, a.URL)
			}
			if !strings.Contains(a.URL, c.Version) || !sha256Hex.MatchString(a.SHA256) || a.Size <= 0 || a.Exe == "" {
				t.Errorf("%s %s: %+v is not a complete pin of %s", c.Name, platform, a, c.Version)
			}
		}
	}
	if strings.Join(names, ",") != "prometheus,tempo,loki,grafana" {
		t.Errorf("components %v", names)
	}
	parts, err := Parts(components, "linux", "arm64")
	if err != nil || len(parts) != 4 || parts[2].Archive.Exe != "loki-linux-arm64" ||
		parts[3].Executable("/s") != filepath.Join("/s", "grafana-13.3.4", "bin", "grafana") {
		t.Errorf("Parts(linux, arm64) = %+v, %v", parts, err)
	}
	var size, disk int64
	for _, p := range parts {
		size, disk = size+p.Archive.Size, disk+p.DiskMB
	}
	// Spec 0001 §14: about 2 GB. The download is about a third of that; the unpacked stack is the 2 GB.
	if humanSize(size) != "672 MB" || humanSize(disk*1e6) != "2.1 GB" {
		t.Errorf("linux/arm64 downloads %s and unpacks to %s", humanSize(size), humanSize(disk*1e6))
	}
}

func TestStackParts(t *testing.T) {
	_, err := Parts(Pinned(), "windows", "amd64")
	if err == nil || err.Error() != "the local stack has no Prometheus for windows/amd64; it runs on darwin/amd64, darwin/arm64, linux/amd64, linux/arm64. "+
		"Rerun ember setup --endpoint URL to export to a backend of your own" {
		t.Errorf("err = %v", err)
	}
}

func TestStackHumanSize(t *testing.T) {
	for bytes, want := range map[int64]string{0: "0 MB", 499_999: "0 MB", 500_000: "1 MB", 707_000_000: "707 MB", 999_999_999: "1000 MB", 1e9: "1.0 GB", 2_064_000_000: "2.1 GB"} {
		if got := humanSize(bytes); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", bytes, got, want)
		}
	}
}
