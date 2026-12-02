package sessions

import (
	"regexp"
	"runtime"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/harness"
)

// newEmitConfig builds the resource values and per-harness MCP patterns for Ember's own telemetry. hostName is the
// fallback for runs that carry no host id. runtime.GOOS and runtime.GOARCH already use the OpenTelemetry os.type
// and host.arch values for every release target.
func newEmitConfig(version, hostName string, adapters []harness.Adapter) emit.Config {
	mcp := map[string]*regexp.Regexp{}
	for _, adapter := range adapters {
		if pattern := adapter.Mapping().MCP; pattern != nil {
			mcp[adapter.Name()] = pattern
		}
	}
	return emit.Config{
		Resource: emit.Resource{Version: version, HostName: hostName, OSType: runtime.GOOS, HostArch: runtime.GOARCH},
		MCP:      mcp,
	}
}
