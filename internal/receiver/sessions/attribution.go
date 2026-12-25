package sessions

import (
	"os"
	"path/filepath"

	"go.uber.org/zap"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/tree"
)

// loadAttribution re-reads the attribution files that changed since the last poll. It logs a file's first read and
// each change in its bad line count; a ledger changes with every Slack message, so other reads log at debug level.
func (c *core) loadAttribution() {
	if c.attribution == nil {
		files := make([]tree.AttributionFile, 0, len(c.config.AttributionFiles))
		for _, f := range c.config.AttributionFiles {
			path := config.HomePath(f.Path, c.userHome)
			files = append(files, tree.AttributionFile{Path: f.Path, Format: f.Format,
				FS: os.DirFS(filepath.Dir(path)), Name: filepath.Base(path)})
		}
		c.attribution = tree.NewAttributions(files)
		c.attributionSkipped = map[string]int{}
	}
	records, loads := c.attribution.Load()
	for _, load := range loads {
		if load.Err != nil {
			c.logger().Warn("attribution file unreadable; its humans are left out until it can be read",
				zap.String("path", load.Path), zap.Error(load.Err))
			delete(c.attributionSkipped, load.Path)
			continue
		}
		fields := []zap.Field{zap.String("path", load.Path), zap.Int("records", load.Records), zap.Int("skipped", load.Skipped)}
		previous, read := c.attributionSkipped[load.Path]
		c.attributionSkipped[load.Path] = load.Skipped
		switch {
		case load.Skipped > 0 && (!read || previous != load.Skipped):
			c.logger().Warn("attribution file read with bad lines skipped; fix or remove those lines", fields...)
		case !read:
			c.logger().Info("attribution file read", fields...)
		default:
			c.logger().Debug("attribution file read", fields...)
		}
	}
	c.humans = records
}
