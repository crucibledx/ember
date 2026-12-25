package sessions

import (
	"os"
	"path/filepath"

	"go.uber.org/zap"

	"github.com/crucibledx/ember/internal/tree"
)

// loadAttribution re-reads the attribution files that changed since the last poll and logs what each read found.
func (c *core) loadAttribution() {
	if c.attribution == nil {
		files := make([]tree.AttributionFile, 0, len(c.config.AttributionFiles))
		for _, f := range c.config.AttributionFiles {
			path := homePath(f.Path, c.userHome)
			files = append(files, tree.AttributionFile{Path: f.Path, Format: f.Format,
				FS: os.DirFS(filepath.Dir(path)), Name: filepath.Base(path)})
		}
		c.attribution = tree.NewAttributions(files)
	}
	records, loads := c.attribution.Load()
	for _, load := range loads {
		switch {
		case load.Err != nil:
			c.logger().Warn("attribution file unreadable; its humans are left out until it can be read",
				zap.String("path", load.Path), zap.Error(load.Err))
		case load.Skipped > 0:
			c.logger().Warn("attribution file read with bad lines skipped; fix or remove those lines",
				zap.String("path", load.Path), zap.Int("records", load.Records), zap.Int("skipped", load.Skipped))
		default:
			c.logger().Info("attribution file read", zap.String("path", load.Path), zap.Int("records", load.Records))
		}
	}
	c.humans = records
}
