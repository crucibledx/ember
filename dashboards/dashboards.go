// Package dashboards holds Ember's Grafana dashboards, the JSON that `make dashboards` generates from
// internal/dashboards, embedded so that ember run can provision them into the local stack.
package dashboards

import (
	"embed"
	"io/fs"
)

//go:embed *.json
var files embed.FS

// Files returns the dashboards, one JSON file each.
func Files() fs.FS {
	return files
}
