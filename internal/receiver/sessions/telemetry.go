package sessions

import (
	"regexp"
	"runtime"

	"github.com/crucibledx/ember/internal/emit"
)

// newResource describes the Ember process for its own telemetry. hostName is the fallback for runs that carry no
// host id. runtime.GOOS and runtime.GOARCH already use the OpenTelemetry os.type and host.arch values for every
// release target.
func newResource(version, hostName string) emit.Resource {
	return emit.Resource{Version: version, HostName: hostName, OSType: runtime.GOOS, HostArch: runtime.GOARCH}
}

// emitConfig pairs the resource with the MCP pattern of each adapter the core polls, keyed by adapter name.
func (c *core) emitConfig() emit.Config {
	mcp := map[string]*regexp.Regexp{}
	for _, adapter := range c.adapters {
		if pattern := adapter.Mapping().MCP; pattern != nil {
			mcp[adapter.Name()] = pattern
		}
	}
	return emit.Config{Resource: c.resource, MCP: mcp}
}
