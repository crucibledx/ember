package sessions

import (
	"fmt"
	"path/filepath"
	"regexp"
	"time"

	"go.opentelemetry.io/collector/component"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/tree"
)

type Config struct {
	Home        string        `mapstructure:"home"`
	Poll        time.Duration `mapstructure:"poll"`
	Lookback    time.Duration `mapstructure:"lookback"`
	Idle        time.Duration `mapstructure:"idle"`
	NativeGrace time.Duration `mapstructure:"native_grace"`
	Rescan      time.Duration `mapstructure:"rescan"`
	Registry    component.ID  `mapstructure:"registry"`
	// ProblemsFile is the workstream problem reports file to send as logs; empty sends none.
	ProblemsFile string `mapstructure:"problems_file"`
	// BranchPatterns are config.yaml's work_id.branch_patterns: the first whose match finds a run's branch gives its
	// work id, with $1 and the like from the match and {repo} from the origin URL.
	BranchPatterns []BranchPattern `mapstructure:"branch_patterns"`
	// AttributionFiles are config.yaml's attribution.files, which say which human started or joined a run.
	AttributionFiles []AttributionFile `mapstructure:"attribution_files"`
	// DefaultHuman is config.yaml's attribution.default_human, the started-by of a run no file or owner names.
	DefaultHuman string `mapstructure:"default_human"`
}

// AttributionFile is one attribution file and its format.
type AttributionFile struct {
	Path   string `mapstructure:"path"`
	Format string `mapstructure:"format"`
}

// BranchPattern maps a branch name match to a work id.
type BranchPattern struct {
	Match string `mapstructure:"match"`
	ID    string `mapstructure:"id"`
}

// patterns compiles BranchPatterns, which Validate has checked.
func (c *Config) patterns() []tree.BranchPattern {
	var out []tree.BranchPattern
	for _, p := range c.BranchPatterns {
		if re, err := regexp.Compile(p.Match); err == nil {
			out = append(out, tree.BranchPattern{Match: re, ID: p.ID})
		}
	}
	return out
}

func createDefaultConfig() component.Config {
	return &Config{Poll: 5 * time.Second, Lookback: 168 * time.Hour, Idle: 30 * time.Minute, NativeGrace: 2 * time.Minute, Registry: component.MustNewID("ember")}
}
func (c *Config) Validate() error {
	for name, value := range map[string]time.Duration{"poll": c.Poll, "lookback": c.Lookback, "idle": c.Idle, "native_grace": c.NativeGrace, "rescan": c.Rescan} {
		if value < 0 {
			return fmt.Errorf("%s must not be negative", name)
		}
	}
	if c.Poll == 0 {
		return fmt.Errorf("poll must be greater than zero")
	}
	if c.Poll > config.MaxPoll {
		return fmt.Errorf("poll must be at most %v", config.MaxPoll)
	}
	if c.Lookback == 0 {
		return fmt.Errorf("lookback must be greater than zero")
	}
	if c.Idle == 0 {
		return fmt.Errorf("idle must be greater than zero")
	}
	if _, relative := homeRelative(c.ProblemsFile); c.ProblemsFile != "" && !filepath.IsAbs(c.ProblemsFile) && !relative {
		return fmt.Errorf("problems_file must be an absolute path or start with ~/")
	}
	for i, f := range c.AttributionFiles {
		if _, relative := homeRelative(f.Path); !filepath.IsAbs(f.Path) && !relative {
			return fmt.Errorf("attribution_files[%d].path must be an absolute path or start with ~/", i)
		}
		if f.Format != tree.FormatEmber && f.Format != tree.FormatLedger {
			return fmt.Errorf("attribution_files[%d].format must be %s or %s", i, tree.FormatEmber, tree.FormatLedger)
		}
	}
	for i, p := range c.BranchPatterns {
		if _, err := regexp.Compile(p.Match); err != nil {
			return fmt.Errorf("branch_patterns[%d].match: %w", i, err)
		}
		if p.ID == "" {
			return fmt.Errorf("branch_patterns[%d].id must not be empty", i)
		}
	}
	return nil
}
