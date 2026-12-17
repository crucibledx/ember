# Ember

OpenTelemetry for coding agents.

Ember is a custom [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) distribution written in Go. It
reads a coding harness's local session records, rebuilds the tree of orchestrator, agents and subagents with
deterministic trace and span ids, and exports standard OTLP traces, logs and metrics to the backend you already run.
It works next to the harness's own telemetry and your observability backend and replaces neither. Content capture is
off by default.

> [!IMPORTANT]
> Ember is a pre-release. [v0.1.0-alpha.4](https://github.com/crucibledx/ember/releases/tag/v0.1.0-alpha.4) is a
> preview for macOS on Apple silicon (darwin-arm64) only, and Droid is its only harness adapter. Commands, config keys
> and emitted attributes can still change.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://github.com/crucibledx/assets/raw/main/ember/diagrams/dark/ember-v1-architecture.svg">
  <img alt="Ember v1 architecture: harnesses on each machine send native OTLP and session files to an ember agent, which exports to your backend; other machines join through an optional gateway" src="https://github.com/crucibledx/assets/raw/main/ember/diagrams/light/ember-v1-architecture.svg">
</picture>

The diagram shows the full v1 design. Parts of it, such as the Claude Code adapter, the gateway and the local stack,
are not released yet; see [Planned](#planned).

## What you get

Four Grafana dashboards, generated into [`dashboards/`](dashboards/). As of v0.1.0-alpha.4 they ship in the
repository at the release tag, not in the release tarball. Import the JSON into a Grafana that has your Prometheus data
source; Agent tree and Tools and MCP also use Tempo and Loki. The screenshots below show a test workstream.

**Overview:** how many runs, tool calls, tool errors and tokens, per harness, kind of run, person and work item.

![Ember Overview dashboard: runs, tool calls, tool errors, error rate, tokens and people in the range, with runs and tool calls over time and tables by harness, person and work item](docs/images/dashboards/ember-overview.png)

**Agent tree:** what ran under each work item and workstream, from orchestrator to agents and subagents, which runs
are working now and which failed.

![Ember Agent tree dashboard: run counts, workstreams and failed runs, with the trace tree of one run from orchestrator through agents and subagents](docs/images/dashboards/ember-agent-tree.png)

**Tools and MCP:** which tools and MCP servers are called, how often they fail, which are slowest, and the failed and
slow calls themselves.

![Ember Tools and MCP dashboard: tool and MCP call and error counts, calls and error rate by tool, slowest tools at p95, calls by MCP server and tool, and tables of failed and slow tool calls](docs/images/dashboards/ember-tools-mcp.png)

**Cost:** tokens by type and model, and credits or each harness's own money metric by model and run, never converted
between units.

![Ember Cost dashboard: tokens and credits in the range, tokens by type and credits by harness over time, and tokens and credits by model and run](docs/images/dashboards/ember-cost.png)

## What v0.1.0-alpha.4 includes

| Command | What it does |
|---|---|
| `ember setup` | Detects harnesses and points their telemetry at Ember, saving every file it changes to a backup first. `--dry-run` prints the plan and writes nothing; `--undo` restores the files the last setup changed. |
| `ember run` | Runs the collector in the foreground, with the collector config rendered from `~/.ember/config.yaml`. `ember run validate` checks that config without starting anything. |
| `ember up`, `ember down` | Start `ember run` in the background and wait until it answers; stop it again. |
| `ember doctor` | Checks the config, the running Ember, the listen ports, the export endpoint and every known harness, with a fix for each problem. `--json` for scripts. |
| `ember version` | Prints the Ember and collector versions. `--json` for scripts. |

Run `ember <command> --help` for every flag.

Known limitation: this build does not include the local stack. `ember setup` without `--endpoint` exports to the local
stack's loopback ports, so pass `--endpoint URL` with your own OTLP/HTTP backend, or run a backend on those ports.

## Install

Download `ember_0.1.0-alpha.4_darwin_arm64.tar.gz` and its `.sha256` file from the
[release page](https://github.com/crucibledx/ember/releases/tag/v0.1.0-alpha.4), then:

```sh
VERSION=0.1.0-alpha.4
shasum -a 256 -c "ember_${VERSION}_darwin_arm64.tar.gz.sha256" &&
  mkdir -p "$HOME/.local" &&
  tar -xzf "ember_${VERSION}_darwin_arm64.tar.gz" -C "$HOME/.local" &&
  export PATH="$HOME/.local/bin:$PATH" &&
  ember version
ember setup --dry-run
```

The checksum command must print `OK`. [`docs/install-offline.md`](docs/install-offline.md), also shipped in the
tarball as `share/doc/ember/INSTALL.md`, covers the rest: the macOS quarantine attribute, the included collector
config, `ember setup`, `up`, `down` and `doctor`.

## Work items

Each run's work item (`ember.work.id`) is, first match wins: the `ember.work.id` resource attribute the harness sends
(for example from `OTEL_RESOURCE_ATTRIBUTES`), a branch pattern match on the run's git branch, its workstream id, or
its root run id. The branch is the one the harness records, or else the `HEAD` of the checkout around the run's working
directory. Ember ships one pattern, for issue keys such as `PROJ-123`. Patterns in `~/.ember/config.yaml` replace it;
`$1` is the first group of the match and `{repo}` is the `owner/name` of the checkout's `origin`:

```yaml
work_id:
  branch_patterns:
    - {match: '(?:^|/)([A-Z][A-Z0-9]+-\d+)', id: '$1'}
    - {match: '^loop/(\d+)-', id: '{repo}#$1'}  # loop/48-fix in crucibledx/ember is crucibledx/ember#48
```

Branch patterns take effect in the release after v0.1.0-alpha.4, which accepts them but does not apply them.
## Planned

Planned in the [Ember v1 spec](specs/0001-ember-v1.md) and not in any release yet:

- a Claude Code adapter, human attribution and gateway mode for merging machines;
- a local Prometheus, Tempo, Loki and Grafana stack started by `ember up`;
- install scripts and release builds for macOS, Linux and Windows.

## Build from source

Needs Go (the version in [`go.mod`](go.mod)) and GNU make. `main` can contain changes that are not released yet.

```sh
make build   # go build ./...
make check   # build, vet, unit tests, lint and end-to-end tests
```

[`AGENTS.md`](AGENTS.md) describes the layout, the make targets and how to contribute.

## License

[MIT](LICENSE)
