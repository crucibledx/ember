package harness

import (
	"path/filepath"
	"strings"
)

// claudeManagedSettings is where an organization's managed settings live on each OS; they win over user settings.
var claudeManagedSettings = map[string]string{
	"darwin":  "/Library/Application Support/ClaudeCode/managed-settings.json",
	"linux":   "/etc/claude-code/managed-settings.json",
	"windows": `C:\Program Files\ClaudeCode\managed-settings.json`,
}

// Setup writes Claude Code's telemetry settings into the env object of ~/.claude/settings.json. Claude Code prefers
// a signal's own endpoint to the generic one, so both are set; its exporter takes only OTLP/HTTP to Ember.
func (claudeAdapter) Setup(env Env, opts SetupOptions) []Change {
	base := Change{Target: JSONKey, Path: filepath.Join(env.Home, ".claude", "settings.json"), Environment: true}
	if managed, ok := claudeManagedSettings[env.OS]; ok {
		base.Managed = []string{managed}
	}
	if env.Dir != "" {
		project := filepath.Join(env.Dir, ".claude")
		base.Overrides = []string{filepath.Join(project, "settings.json"), filepath.Join(project, "settings.local.json")}
	}
	set := func(name, value string) Change {
		change := base
		change.Key, change.Value = "env."+name, value
		return change
	}
	endpoint := func(prefix, value, signal string) []Change {
		change := set(prefix+"ENDPOINT", value)
		change.Exclusive, change.Signal = true, signal
		change.HeadersKey, change.ProtocolKey = "env."+prefix+"HEADERS", "env."+prefix+"PROTOCOL"
		if signal != "" {
			change.GenericHeadersKey, change.GenericProtocolKey = "env.OTEL_EXPORTER_OTLP_HEADERS", "env.OTEL_EXPORTER_OTLP_PROTOCOL"
		}
		return []Change{change, set(prefix+"PROTOCOL", "http/protobuf")}
	}
	changes := []Change{
		set("CLAUDE_CODE_ENABLE_TELEMETRY", "1"),
		set("OTEL_METRICS_EXPORTER", "otlp"),
		set("OTEL_LOGS_EXPORTER", "otlp"),
		set("OTEL_TRACES_EXPORTER", "otlp"),
		set("CLAUDE_CODE_ENHANCED_TELEMETRY_BETA", "1"),
	}
	listen := "http://" + opts.ListenHTTP
	changes = append(changes, endpoint("OTEL_EXPORTER_OTLP_", listen, "")...)
	for _, signal := range []string{"traces", "metrics", "logs"} {
		changes = append(changes, endpoint("OTEL_EXPORTER_OTLP_"+strings.ToUpper(signal)+"_", listen+"/v1/"+signal, signal)...)
	}
	if !opts.Content {
		for _, name := range []string{"OTEL_LOG_USER_PROMPTS", "OTEL_LOG_ASSISTANT_RESPONSES", "OTEL_LOG_TOOL_DETAILS", "OTEL_LOG_TOOL_CONTENT"} {
			changes = append(changes, set(name, "0"))
		}
	}
	return changes
}
