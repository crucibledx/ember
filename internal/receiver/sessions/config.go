package sessions

import (
	"fmt"
	"path/filepath"
	"time"

	"go.opentelemetry.io/collector/component"

	"github.com/crucibledx/ember/internal/config"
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
	return nil
}
