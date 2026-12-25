package harness

// Target identifies the kind of configuration a Change updates.
type Target string

const (
	// EnvShell is rendered into the supported shell-specific environment files.
	EnvShell Target = "env_shell"
	// EnvFile is a KEY=VALUE environment file.
	EnvFile Target = "env_file"
	// JSONKey is a dot-separated key in a JSON file.
	JSONKey Target = "json_key"
)

// Change is one documented environment or configuration write, expressed as data.
// The setup context applies changes; adapters never write them directly.
type Change struct {
	Target Target
	// OS limits a change to the named operating systems. Empty means all.
	OS []string

	Path  string
	Key   string
	Value string

	// MergeList appends Value to an existing comma-separated list.
	MergeList bool
	// Exclusive makes an existing different value a setup conflict.
	Exclusive bool
	// HeadersKey and ProtocolKey locate values used when adopting an existing export.
	HeadersKey  string
	ProtocolKey string
	// GenericHeadersKey and GenericProtocolKey locate the generic values a signal's endpoint falls back to: the
	// protocol when ProtocolKey is unset, and headers that HeadersKey adds to or replaces by name.
	GenericHeadersKey  string
	GenericProtocolKey string
	// Signal is empty for all signals, or traces, metrics, or logs.
	Signal string
	// Environment means the harness also reads a JSONKey change's variable, the last dot-separated part of each key,
	// from its process environment ahead of the file, so a value there counts as an existing one.
	Environment bool
	// Managed are JSON files an organization controls, with the same keys as Path, whose values win over Path's. Setup
	// never writes them: when one sets an Exclusive change's Key or ProtocolKey, setup writes no change for its signals.
	Managed []string
	// Overrides are JSON files with the same keys as Path whose values win for a harness started in Env.Dir, such as
	// project settings. Setup leaves them alone; doctor warns when one gives Key another value.
	Overrides []string
	// Note tells the user what to do once the change is written, such as which program to restart.
	Note string
}
