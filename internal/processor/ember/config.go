package ember

import (
	"fmt"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configopaque"

	"github.com/crucibledx/ember/internal/privacy"
)

// Modes of the processor: an agent reads session files, a gateway only receives agents' data (spec 0001 §10).
const (
	ModeAgent   = "agent"
	ModeGateway = "gateway"
)

type Config struct {
	Registry component.ID  `mapstructure:"registry"`
	Mode     string        `mapstructure:"mode"`
	Privacy  PrivacyConfig `mapstructure:"privacy"`
}

type PrivacyConfig struct {
	Content          bool                  `mapstructure:"content"`
	Allow            []string              `mapstructure:"allow"`
	Deny             []string              `mapstructure:"deny"`
	HumanIdentity    privacy.HumanIdentity `mapstructure:"human_identity"`
	HashKey          configopaque.String   `mapstructure:"hash_key"`
	HashKeyID        string                `mapstructure:"hash_key_id"`
	RestoreToolNames bool                  `mapstructure:"restore_tool_names"`
}

func createDefaultConfig() component.Config {
	return &Config{Registry: component.MustNewID("ember"), Mode: ModeAgent, Privacy: PrivacyConfig{
		HumanIdentity: privacy.HumanHash, RestoreToolNames: true,
	}}
}

func (c *Config) Validate() error {
	if c.Registry.String() == "" {
		return fmt.Errorf("registry must name the Ember registry extension")
	}
	if c.Mode != ModeAgent && c.Mode != ModeGateway {
		return fmt.Errorf("mode must be agent or gateway")
	}
	_, err := privacy.New(privacy.Config{
		Content: c.Privacy.Content, Allow: c.Privacy.Allow, Deny: c.Privacy.Deny,
		HumanIdentity: c.Privacy.HumanIdentity, HashKey: string(c.Privacy.HashKey),
	})
	return err
}
