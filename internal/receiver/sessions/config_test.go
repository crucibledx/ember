package sessions

import (
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/config"
)

func TestConfigRejectsAPollLongerThanTheDashboardsFollow(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Poll = config.MaxPoll
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the longest poll: %v", err)
	}
	cfg.Poll = config.MaxPoll + time.Second
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "poll must be at most 30m0s") {
		t.Fatalf("a longer poll gave %v", err)
	}
}
