// Package stack is the local, Docker-free backend that `ember up` runs when config.yaml sets stack: true (spec 0001
// §14): Prometheus, Tempo, Loki and Grafana from pinned official release archives, unpacked under EMBER_HOME/stack.
package stack

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Component is one program of the stack, pinned to one release.
type Component struct {
	// Name is the program's short name: prometheus, tempo, loki or grafana.
	Name, Title, Version string
	// DiskMB is about how much space the unpacked archive takes.
	DiskMB int64
	// Archives holds the release archive for each supported "<GOOS>/<GOARCH>".
	Archives map[string]Archive
}

// Archive is one official release archive and what it holds.
type Archive struct {
	URL, SHA256 string
	Size        int64
	// Strip is the directory every entry sits in, dropped when unpacking; empty when the entries are at the top.
	Strip string
	// Exe is the program inside the unpacked archive, slash-separated.
	Exe string
}

// Part is a component with its archive for the platform it runs on.
type Part struct {
	Component
	Archive Archive
}

// Dir is where the part is unpacked: stackDir/<name>-<version>.
func (p Part) Dir(stackDir string) string {
	return filepath.Join(stackDir, p.Name+"-"+p.Version)
}

// Executable is the path of the part's program once unpacked.
func (p Part) Executable(stackDir string) string {
	return filepath.Join(p.Dir(stackDir), filepath.FromSlash(p.Archive.Exe))
}

// Parts returns the components with their archives for goos/goarch.
func Parts(components []Component, goos, goarch string) ([]Part, error) {
	platform := goos + "/" + goarch
	parts := make([]Part, 0, len(components))
	for _, c := range components {
		a, ok := c.Archives[platform]
		if !ok {
			supported := make([]string, 0, len(c.Archives))
			for p := range c.Archives {
				supported = append(supported, p)
			}
			slices.Sort(supported)
			return nil, fmt.Errorf("the local stack has no %s for %s; it runs on %s. Rerun ember setup --endpoint URL to export "+
				"to a backend of your own", c.Title, platform,
				strings.Join(supported, ", "))
		}
		parts = append(parts, Part{Component: c, Archive: a})
	}
	return parts, nil
}

type pin struct {
	sha256 string
	size   int64
}

// Pinned is the stack Ember runs. Prometheus matches PROMETHEUS_VERSION in the Makefile, whose promtool tests the
// dashboard queries. Sizes and SHA-256 sums come from each project's release page (GitHub's asset digests, and
// dl.grafana.com's .sha256 files for Grafana).
func Pinned() []Component {
	return []Component{
		pinned("prometheus", "Prometheus", "3.17.0", 275, map[string]pin{
			"darwin/amd64": {"4828ff9547ed628178fb21aa53f7325669cb131eeca77fda502e38b806578948", 121912902},
			"darwin/arm64": {"9b104a44c145964e774e03a846a81a7021afc2647410a8d486119ca72e8523df", 114355587},
			"linux/amd64":  {"9a73a05033c76ccec9dba2285eabdd897d347186908fa79417356f915fdb9427", 116601677},
			"linux/arm64":  {"149efa3659ecb9b656f49ed1c3f6527e5d069730a0f7f54e072afa8f2377ae04", 106473632},
		}, func(goos, goarch string) Archive {
			base := fmt.Sprintf("prometheus-3.17.0.%s-%s", goos, goarch)
			return Archive{URL: "https://github.com/prometheus/prometheus/releases/download/v3.17.0/" + base + ".tar.gz",
				Strip: base, Exe: "prometheus"}
		}),
		pinned("tempo", "Tempo", "3.1.2", 205, map[string]pin{
			"darwin/amd64": {"de61ab81532f5542b800c9bea11f703f67a9f71f49b6a475e3b2f977377d6272", 74826726},
			"darwin/arm64": {"71b902784f5e711c70bdf125677c7117298f9b3be0c778342a456343528e242f", 66981150},
			"linux/amd64":  {"93a1ee385673eb9b9bfc1a02c7ca63493364b68f17418fb428a701f43b504b2b", 73062992},
			"linux/arm64":  {"f9576b8b72d9a6eb758bd68a671a28eaeee561343bb4ac7e4405e36df84029a7", 63685555},
		}, func(goos, goarch string) Archive {
			return Archive{URL: fmt.Sprintf("https://github.com/grafana/tempo/releases/download/v3.1.2/tempo_3.1.2_%s_%s.tar.gz",
				goos, goarch), Exe: "tempo"}
		}),
		pinned("loki", "Loki", "3.7.11", 165, map[string]pin{
			"darwin/amd64": {"4325b0fad6d0421346bc07b438808e2e1000da6ed2b1407dd7f64b06f97ca0e7", 49168941},
			"darwin/arm64": {"2d5330e71528e27b05e455f1436692f1619cffd5e66945c02c8c4a6c2e9b7c41", 44670969},
			"linux/amd64":  {"85063c20203a7c1f24c2eaab3b057ae088a849118a1ee7828351785ce195af79", 48290618},
			"linux/arm64":  {"d298898ecc1452337db75a5eef71250a541d1d18b8277730ce5987920ec8d1e3", 42566280},
		}, func(goos, goarch string) Archive {
			exe := fmt.Sprintf("loki-%s-%s", goos, goarch)
			return Archive{URL: "https://github.com/grafana/loki/releases/download/v3.7.11/" + exe + ".zip", Exe: exe}
		}),
		pinned("grafana", "Grafana", "13.3.4", 1415, map[string]pin{
			"darwin/amd64": {"2f0f0e0225fddf29d53dd62003e83ae3119ae1d5d58cf81d02ca6a8ad8bb30f7", 507553819},
			"darwin/arm64": {"9be57a06746c0b73ada374c096667ee26844a7c5fc948a49bf9663aeac93e383", 480973103},
			"linux/amd64":  {"1672fdcf07c0119f8878717395d72093b5bfb855cd421c8dbac984c9593a8ec9", 494213123},
			"linux/arm64":  {"043a933eab36788179f1a020ce33894c854939dc3c08df0f2349accffd0af219", 459506643},
		}, func(goos, goarch string) Archive {
			return Archive{URL: fmt.Sprintf("https://dl.grafana.com/oss/release/grafana-13.3.4.%s-%s.tar.gz", goos, goarch),
				Strip: "grafana-13.3.4", Exe: "bin/grafana"}
		}),
	}
}

func pinned(name, title, version string, diskMB int64, pins map[string]pin, archive func(goos, goarch string) Archive) Component {
	c := Component{Name: name, Title: title, Version: version, DiskMB: diskMB, Archives: map[string]Archive{}}
	for platform, p := range pins {
		goos, goarch, _ := strings.Cut(platform, "/")
		a := archive(goos, goarch)
		a.SHA256, a.Size = p.sha256, p.size
		c.Archives[platform] = a
	}
	return c
}
