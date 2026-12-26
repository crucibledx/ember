# Ember

OpenTelemetry for coding agents.

Ember is a custom [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) distribution written in Go. It
reads a coding harness's local session records, rebuilds the tree of orchestrator, agents and subagents with
deterministic trace and span ids, and exports standard OTLP traces, logs and metrics to the backend you already run.
It works next to the harness's own telemetry and your observability backend and replaces neither. Content capture is
off by default.

Ember v0.1.0 supports two harnesses, [Droid](https://factory.ai) and [Claude Code](https://www.anthropic.com/claude-code),
on macOS, Linux and Windows. It is a first release: commands, config keys and emitted attributes can still change in
0.x releases, and the binary is not signed.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://github.com/crucibledx/assets/raw/main/ember/diagrams/dark/ember-v1-architecture.svg">
  <img alt="Ember v1 architecture: harnesses on each machine send native OTLP and session files to an ember agent, which exports to your backend; other machines join through an optional gateway" src="https://github.com/crucibledx/assets/raw/main/ember/diagrams/light/ember-v1-architecture.svg">
</picture>

- [Quick start](#quick-start)
- [Install](#install)
- [Set up your harnesses](#set-up-your-harnesses)
- [Run Ember](#run-ember)
- [The local stack](#the-local-stack)
- [Check the installation](#check-the-installation)
- [Privacy](#privacy)
- [Configuration](#configuration)
- [Start Ember at login](#start-ember-at-login)
- [Send to Grafana Cloud](#send-to-grafana-cloud)
- [Merge machines with a gateway](#merge-machines-with-a-gateway)
- [Uninstall](#uninstall)
- [Platforms](#platforms)
- [Add a harness](#add-a-harness)
- [Build from source](#build-from-source)

## What you get

Four Grafana dashboards, generated into [`dashboards/`](dashboards/). The local stack loads them for you; for a Grafana
of your own, import the JSON and pick your data sources at the top of each dashboard (Prometheus; Loki and Tempo too
for Agent tree and Tools and MCP). The screenshots show a test workstream.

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

## Quick start

On macOS or Linux, with the local stack (about 2 GB on disk, fetched by the first `ember up`):

```sh
curl -fsSL https://crucibledx.dev/ember/install.sh | sh
ember setup --profile   # points Droid and Claude Code at Ember, and backs up every file it changes
ember up                # starts Ember and the local stack, then prints the Grafana address
ember doctor
```

On Windows, or to use a backend you already run, pass its OTLP/HTTP address to setup:

```powershell
irm https://crucibledx.dev/ember/install.ps1 | iex
ember setup --profile --endpoint https://otlp.example.com
ember up
ember doctor
```

Then restart your harnesses and open a new shell, as setup's next steps say.

## Install

The install scripts download the release archive for your OS and CPU and its `checksums.txt` from
[GitHub Releases](https://github.com/crucibledx/ember/releases), check the archive's SHA-256 against it (nothing is
installed when it differs), install the binary without `sudo` or admin rights, and run `ember setup --dry-run`, which
shows what setup would change and changes nothing. They never change harness settings; `ember setup` does that when
you run it.

macOS and Linux (amd64, arm64), into `~/.local/bin`:

```sh
curl -fsSL https://crucibledx.dev/ember/install.sh | sh
```

When that directory is not on your `PATH`, the script prints the line to add to your shell profile.

Windows (amd64; Windows PowerShell 5.1 or PowerShell 7), into `%LOCALAPPDATA%\Programs\ember`, which the script adds
to your user `PATH`:

```powershell
irm https://crucibledx.dev/ember/install.ps1 | iex
```

Both scripts read these environment variables:

| Variable | Default | Effect |
|---|---|---|
| `EMBER_VERSION` | the latest published release | install this version instead, such as `0.1.0` |
| `EMBER_INSTALL_DIR` | `~/.local/bin`; on Windows `%LOCALAPPDATA%\Programs\ember` | where the binary goes |
| `EMBER_RELEASES_URL` | `https://github.com/crucibledx/ember/releases` | a mirror with the same layout |

```sh
curl -fsSL https://crucibledx.dev/ember/install.sh | EMBER_VERSION=0.1.0 sh
```

```powershell
$env:EMBER_VERSION = '0.1.0'; irm https://crucibledx.dev/ember/install.ps1 | iex
```

"Latest" is GitHub's latest release, which skips releases marked as pre-releases. When no full release is published
yet, the scripts stop with `no published release at ... yet; set EMBER_VERSION to a version listed there`: set
`EMBER_VERSION` to a version on the releases page whose assets include `checksums.txt`. The 0.1.0-alpha builds have no
`checksums.txt`, so the scripts cannot install them.

To install without network access, or by hand, see [`docs/install-offline.md`](docs/install-offline.md), which every
archive also carries as `share/doc/ember/INSTALL.md`. Run `ember version` to see what you have.

## Set up your harnesses

```sh
ember setup --dry-run   # what setup would change; writes nothing
ember setup --profile
```

`ember setup` detects every harness Ember knows (`--harness droid,claude-code` limits it), points each one's
telemetry at Ember's local OTLP receiver, and writes Ember's own files under `EMBER_HOME` (default `~/.ember`):
`config.yaml`, the harness environment for shells in `env.sh`, `env.fish` and `env.ps1`, and the key that hashes
human ids in `export.env` (mode 0600). It prints numbered next steps: what to restart, `ember up`, where to look, and
how many past sessions the first run sends.

| Flag | Effect |
|---|---|
| `--endpoint URL` | export to your OTLP/HTTP backend (base URL; Ember appends `/v1/<signal>`) |
| `--stack` | export to the [local stack](#the-local-stack) (macOS and Linux); the default without `--endpoint` |
| `--profile` | add one line sourcing `EMBER_HOME/env.sh` to your shell profiles (below) |
| `--factory-app` | also write Droid's variables for the Factory App daemon |
| `--adopt-existing` | keep a harness's existing OTLP endpoint as Ember's export destination |
| `--force` | overwrite conflicting values; with `--undo`, also restore files edited since setup |
| `--hash-key-file FILE` | use the hash key in this file (see [Privacy](#privacy)) |
| `--lookback DUR` | how far back the first run sends sessions (`sessions.lookback`, default `168h`) |
| `--dry-run` | print the plan and write nothing |
| `--undo` | restore the files the last setup changed |
| `--keep-edited` | with `--undo`, keep files edited since setup as they are, so the next undo goes on to older setups |

Without `--endpoint` or `--stack`, setup asks nothing: it picks the local stack on macOS and Linux, and on Windows it
exits asking for `--endpoint`. All commands are non-interactive.

**Droid.** Droid reads its telemetry settings only from the environment (`OTEL_TELEMETRY_ENDPOINT`,
`OTEL_TELEMETRY_FORMAT=genai`, and `OTEL_LOG_MESSAGE_CONTENT=false`), so setup writes them to `EMBER_HOME/env.sh`,
`env.fish` and `env.ps1`. `--profile` sources them from `~/.zshrc` (created if missing), `~/.bashrc` and
`~/.bash_profile` when present, `~/.config/fish/conf.d/ember.fish` when fish is configured, and your PowerShell
`$PROFILE`; each added line ends in `# ember setup`. Without `--profile`, source the file yourself before starting
`droid`. The Factory App runs Droid from its own daemon, which reads `~/.config/droid/daemon.env`: `--factory-app`
writes the same variables there, and you then restart the daemon. That file is not part of Factory's public docs.

**Claude Code.** Setup edits the `env` object of `~/.claude/settings.json`, leaving every other key and their order
alone: it turns telemetry on with traces (`CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`), metrics and logs over
`http/protobuf` to Ember, and sets the four `OTEL_LOG_*` content switches to `0`. Restart Claude Code afterwards.
Managed settings that set an OTLP endpoint win over Ember: setup changes nothing for those signals, exits 2 and says
so, and Ember still builds the tree from the session files.

**Backups and undo.** Setup saves every file it changes under `EMBER_HOME/backups/<UTC time>/` with a manifest of
content hashes before writing, and a second run with the same flags changes nothing. `ember setup --undo` restores the
files of the latest setup not yet undone; it refuses files you edited since and names their saved copy (`--undo
--keep-edited` keeps them as they are and lets the next undo go on to older setups; `--undo --force` restores them
anyway).

**Existing exports.** When a harness already sends OTLP somewhere else, or something else listens on `listen.http`,
setup writes nothing and exits 2, naming the file, the key, the current value and Ember's value. Rerun with
`--adopt-existing` to make the existing endpoint Ember's export destination (its headers move into `export.env`, so
that backend keeps receiving everything plus Ember's enrichment), or with `--force` to overwrite it. An existing value
Ember cannot export to, such as a `grpc` endpoint without a port or a protocol other than `http/protobuf` and `grpc`,
is not adopted: setup exits 2 naming that harness key and what Ember's config check says about it.

**First run.** The first `ember up` or `ember run` sends every session active within `sessions.lookback` (7 days by
default). `--dry-run` counts them; on a paid backend that is ingest volume, so set `--lookback 24h` to send less.

## Run Ember

| Command | What it does |
|---|---|
| `ember up [--rescan DUR]` | Starts `ember run` in the background, logging to `EMBER_HOME/logs/ember.log`, and returns once it answers on `listen.status` (10 seconds at most; otherwise it stops it and exits 1 with the end of the log). With `stack: true` it first downloads the local stack if needed and waits for it. When your Ember already answers, it says so and exits 0. |
| `ember down` | Stops what `up` started: SIGTERM, then a kill after 10 seconds (on Windows, a kill). It stops only the process recorded in `EMBER_HOME/run/ember.pid` that answers as your Ember, and with it the local stack. |
| `ember run [--mode agent\|gateway] [--rescan DUR] [--collector-config FILE]` | Runs the collector in the foreground until interrupted, for service managers and containers. Its config is rendered from `config.yaml`; `--collector-config` (or the collector's own `--config`) runs a collector config of your own instead. |
| `ember run validate` | Checks the rendered config, naming each bad key and its fix, without starting anything. |
| `ember doctor [--json]` | Checks everything below and prints a fix for each problem. |
| `ember version [--json]` | Prints the Ember version, commit, build date, collector version, OS and CPU. |

`--rescan 24h` sends again every session active in the last day, ignoring what was already sent; the backend may then
hold duplicates. `ember run` reads the `${env:…}` values the config needs (export headers, the hash key) from
`EMBER_HOME/export.env` unless the environment sets them. `ember run components`, `featuregate` and `print-config`
are the collector's own subcommands. Run `ember <command> --help` for every flag.

Nothing restarts Ember after a reboot; see [Start Ember at login](#start-ember-at-login).

## The local stack

With `stack: true` (what `ember setup` without `--endpoint` writes on macOS and Linux), Ember also runs Prometheus,
Tempo, Loki and Grafana on `127.0.0.1`, with no Docker. The first `ember up` prints the download size (about 2 GB once
unpacked), downloads their pinned official release archives into `EMBER_HOME/stack/`, checks each archive's SHA-256
and unpacks it; later runs download nothing. When a newer Ember pins a newer version of one of them, `ember up`
downloads it and removes the old version's directory, or keeps it while the stack still runs (then `ember down` and
`ember up` remove it). `ember run` starts the four programs, with their data in `EMBER_HOME/stack/data/` and their
logs in `EMBER_HOME/logs/stack-<name>.log`, and stops them when it exits.

| Program | Address |
|---|---|
| Grafana | `http://127.0.0.1:13000`, opening on the Overview dashboard; the four Ember dashboards are in its Ember folder, with no login |
| Prometheus | `127.0.0.1:19090` |
| Loki | `127.0.0.1:13100` |
| Tempo | `127.0.0.1:13200`, OTLP gRPC on `127.0.0.1:14317` |

Loki and Tempo also use 19095, 19096 and 17947 internally. `ember run` exits naming the port when any of them is
taken. Prometheus keeps 30 days of metrics. The local stack runs on macOS and Linux only; on Windows, `ember up` warns
and starts Ember without it, so use `ember setup --endpoint URL` there.

## Check the installation

`ember doctor` prints one line per check, `ok`, `warn` or `fail`, with a fix for each problem, and exits 1 when any
check fails. `--json` prints `{"checks":[{"id","status","message","fix"}]}` instead. It checks:

- `config.yaml` is valid and `export.env` readable;
- your Ember answers on `listen.status`, and each `listen` address is free or held by your Ember;
- the export endpoint accepts a connection, with a TLS handshake for `https`;
- for every harness Ember knows, detected or not: setup's values are in place, the session files are readable, the
  parser skips at most 5% of their records (a warning names the harness version, since Droid's session files are not
  a documented format), and native telemetry arrived for sessions started after setup (a warning names the missing
  step, such as sourcing `env.sh` or `ember setup --factory-app` and a daemon restart);
- content capture is off in each harness and in `config.yaml` (a warning otherwise);
- attribution files are readable; with `stack: true`, the stack is downloaded and running;
- the hash key id (never the key) and the attribute keys the privacy filter dropped, with counts; on a gateway,
  `gateway.insecure` and agents that send a different hash key id.

## Privacy

- **No content.** `privacy.content` is `false` by default, and setup turns each harness's content switches off. Ember's
  own parsers never copy prompts, responses, tool inputs (except Claude Code's `subagent_type`) or results, titles
  or file paths into what they export; the working directory is read only to find the git branch. With content off,
  native log bodies are replaced by their event name and span status messages are removed. The exception is
  `problems.file`: each report's summary is its log body, with credentials and email addresses redacted.
- **Allowlist.** An attribute leaves the machine only when its key is one Ember emits, one the matching harness
  adapter allows, or in `privacy.allow`, and not in `privacy.deny` (deny wins). `user.email` never leaves.
  `ember doctor` and `/status` list the keys dropped, with counts, never values.
- **Human ids.** `privacy.human_identity: hash` (default) exports people and account ids as `h1:` plus 16 hex
  characters of an HMAC-SHA256 under a key per deployment; `plain` exports them as they are and `off` drops them.
  Setup takes the key from `EMBER_HASH_KEY` in the environment, else `--hash-key-file FILE`, else the one already in
  `export.env`, and generates one only when there is none. A provided key that differs from the one in `export.env`
  is a conflict (exit 2; `--force` replaces it). Copy `export.env` to every machine that sends to the same backend,
  so one person gets one id everywhere; Ember tags its data with the key id (`ember.hash_key.id`, never the key).
- **Tool names.** Claude Code hides MCP tool names unless `OTEL_LOG_TOOL_DETAILS=1`, which also exports tool inputs.
  With `privacy.restore_tool_names: true` (default), Ember restores only the name, from the session file.

## Configuration

`EMBER_HOME` (default `~/.ember`) holds `config.yaml`, `export.env`, `env.sh`, `env.fish`, `env.ps1`, `state/`,
`logs/`, `run/`, `backups/` and `stack/`. Setup writes `config.yaml`; edit it by hand for anything else, then run
`ember run validate`, and `ember down` and `ember up` to apply it. A rerun of setup keeps a hand-edited file as it is
unless the rerun changes a value. Unknown keys are errors. Every key, with its default:

| Key | Default | Meaning |
|---|---|---|
| `mode` | `agent` | `agent` reads session files on this machine; `gateway` merges other machines' Embers (`ember run --mode` overrides) |
| `listen.grpc` | `127.0.0.1:4317` | OTLP gRPC receiver |
| `listen.http` | `127.0.0.1:4318` | OTLP/HTTP receiver; setup points the harnesses here |
| `listen.status` | `127.0.0.1:4319` | `/status`, used by `up`, `down` and `doctor` |
| `export.endpoint` | none, required | base URL of the backend; OTLP/HTTP appends `/v1/<signal>`, gRPC takes `http(s)://host:port` |
| `export.protocol` | `http/protobuf` | or `grpc` |
| `export.headers` | `{}` | header values may only be `${env:NAME}`; put `NAME=value` in `export.env` |
| `export.tls.insecure` | `false` | `true` turns TLS off for a gRPC endpoint |
| `export.tls.ca_file` | `""` | CA certificate file for the backend |
| `export.compression` | `gzip` | or `none` |
| `export.traces`, `export.metrics`, `export.logs` | unset | per-signal `endpoint` (an OTLP/HTTP one is the full URL), `protocol` and `headers`; an absent `headers` inherits `export.headers`, `{}` sends none |
| `stack` | `false` | `true` runs the [local stack](#the-local-stack) with Ember |
| `sessions.poll` | `5s` | how often session files are read; at most `30m` |
| `sessions.lookback` | `168h` | how far back the first run sends sessions |
| `sessions.idle` | `30m` | a run with no new record for this long closes, and a gap this long starts a new segment span |
| `sessions.native_grace` | `2m` | once a run's native spans arrive, Ember stops sending its own tool spans for that run after this long |
| `work_id.branch_patterns` | one issue-key pattern | [work items](#work-items) |
| `privacy.content` | `false` | `true` keeps content attributes and log bodies; setup then leaves harness content switches to you |
| `privacy.allow`, `privacy.deny` | `[]` | attribute keys to add to the allowlist, or to drop |
| `privacy.human_identity` | `hash` | `hash`, `plain` or `off` |
| `privacy.restore_tool_names` | `true` | restore redacted MCP tool names from session files |
| `attribution.files` | `[]` | [human attribution](#human-attribution) files, `{path, format}` |
| `attribution.default_human` | `""` | the person for runs no other source names |
| `gateway.token` | `${env:EMBER_GATEWAY_TOKEN}` | bearer token agents must send to a gateway |
| `gateway.tls.cert_file`, `gateway.tls.key_file` | `""` | gateway server certificate and key |
| `gateway.insecure` | `false` | allow a gateway beyond loopback without token and TLS |
| `problems.file` | `""` | agent mode: a file of problem reports, one JSON object per line (`at`, `ws`, `agent`, `kind`, `name`, `summary`, `fixed`, `fix`, `link`), each sent as an `ember.problem` log record; `""` is off |

Environment variables: `EMBER_HOME` moves Ember's files; `EMBER_HASH_KEY` and `EMBER_GATEWAY_TOKEN` are read from the
environment or `export.env`.

### Work items

Each run's work item (`ember.work.id`) is, first match wins: the `ember.work.id` resource attribute the harness sends
(for example from `OTEL_RESOURCE_ATTRIBUTES`), a branch pattern match on the run's git branch, the work item of the
run that spawned it, its workstream id, or its root session id. The branch is the one the harness records, or else the
`HEAD` of the checkout around the run's working directory. Ember ships one pattern, for issue keys such as
`PROJ-123`. Patterns in `config.yaml` replace it; `$1` is the first group of the match and `{repo}` is the
`owner/name` of the checkout's `origin`:

```yaml
work_id:
  branch_patterns:
    - {match: '(?:^|/)([A-Z][A-Z0-9]+-\d+)', id: '$1'}
    - {match: '^loop/(\d+)-', id: '{repo}#$1'}  # loop/48-fix in crucibledx/ember is crucibledx/ember#48
```

### Human attribution

`ember.human.started_by` and `ember.human.active` say who started a run and who took part. Ember takes them from the
attribution files, else the run's owner as the harness records it (Droid's OS user, Claude Code's account id), else
`attribution.default_human`. An `ember` file has one JSON object per line:

```json
{"at":"2026-01-05T09:30:00Z","human":"U012ABC","source":"slack","session_id":"<session id>","role":"started"}
```

`role` is `started` or `active`, and the id becomes `<source>:<human>`. A `ledger` file has one JSON object per
line with `at`, `event`, `user` and `agent` (a session id); `event: agent` means started, any other event means
active, and the id becomes `slack:<user>`. Bad lines are skipped and counted, and files are read again when they
change.

## Start Ember at login

`ember up` does not survive a reboot. To keep Ember running, have your service manager run `ember run` in the
foreground. With `stack: true`, run `ember up` and `ember down` once first, so the stack is downloaded. Run `ember down`
first if `ember up` started Ember, or the service cannot take its ports. Stop a service with its manager, not with
`ember down`, which only stops what `ember up` started.

**macOS (launchd).** Save as `~/Library/LaunchAgents/dev.crucibledx.ember.plist`, with your home directory in the
paths:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>dev.crucibledx.ember</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/you/.local/bin/ember</string>
    <string>run</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>StandardOutPath</key><string>/Users/you/Library/Logs/ember.log</string>
  <key>StandardErrorPath</key><string>/Users/you/Library/Logs/ember.log</string>
</dict>
</plist>
```

```sh
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/dev.crucibledx.ember.plist   # start now and at login
launchctl bootout "gui/$(id -u)/dev.crucibledx.ember"                                   # stop
```

**Linux (systemd user service).** Save as `~/.config/systemd/user/ember.service`:

```ini
[Unit]
Description=Ember, OpenTelemetry for coding agents

[Service]
ExecStart=%h/.local/bin/ember run
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now ember   # start now and at login
journalctl --user -u ember -f         # logs
loginctl enable-linger "$USER"        # optional: start at boot, before you log in
```

Windows has no recipe here; run `ember up` after you log in.

## Send to Grafana Cloud

1. In the Grafana Cloud portal, open your stack's **OpenTelemetry** tile and choose **Configure**. Create a token, then
   copy the OTLP endpoint (such as `https://otlp-gateway-prod-us-east-0.grafana.net/otlp`) and the credential from the
   `OTEL_EXPORTER_OTLP_HEADERS` line it shows: the long value after `Authorization=Basic` and the space, which that line
   may write as `%20`. Copy the credential alone, without `Basic` and without `%20`.
2. Point setup at that endpoint:

   ```sh
   ember setup --profile --endpoint https://otlp-gateway-prod-us-east-0.grafana.net/otlp --lookback 24h
   ```

3. Add the credential to `~/.ember/export.env`, which only you can read:

   ```sh
   echo 'GRAFANA_CLOUD_AUTH=Basic <the copied credential>' >> ~/.ember/export.env
   ```

4. Reference it in `~/.ember/config.yaml` under `export`:

   ```yaml
   export:
     endpoint: https://otlp-gateway-prod-us-east-0.grafana.net/otlp
     protocol: http/protobuf
     headers:
       Authorization: ${env:GRAFANA_CLOUD_AUTH}
   ```

5. Check and start: `ember run validate`, then `ember up` (`ember down` first if it was running), then `ember doctor`.
6. In Grafana, import the four files from [`dashboards/`](dashboards/) (**Dashboards**, **New**, **Import**) and pick
   your stack's data sources at the top of each dashboard (Prometheus; Loki and Tempo too for Agent tree and Tools and
   MCP).

Rerunning setup with the same `--endpoint` keeps those headers. Grafana Cloud names OTLP metrics the way the
dashboards expect (`ember_usage_tokens_total`).

## Merge machines with a gateway

When agents run on several machines, one Ember in `mode: gateway` (or `ember run --mode gateway`) receives what every
machine's Ember exports and sends it on to the backend. It reads no session files; it applies the privacy rules again
and moves an agent that ran on another machine than its orchestrator under the orchestrator's spawn call. To accept
other machines, set `listen.grpc` and `listen.http` to reachable addresses such as `0.0.0.0:4317` and `0.0.0.0:4318`,
and keep `listen.status` on `127.0.0.1` (`/status` has no auth, so `ember run validate` rejects it otherwise unless
`gateway.insecure: true`). A gateway listening beyond loopback needs `gateway.token` and `gateway.tls.cert_file` and
`key_file`, or `gateway.insecure: true`; requests without the token get 401. On each agent machine, set
`export.endpoint` to the gateway and send the token, for example
`headers: {Authorization: '${env:EMBER_GATEWAY_AUTH}'}` with `EMBER_GATEWAY_AUTH=Bearer <token>` in `export.env`, and
use the gateway's `EMBER_HASH_KEY` in every `export.env`.

## Uninstall

```sh
ember down
ember setup --undo    # repeat until it prints "Nothing to undo."
```

Each undo restores the files of one setup, newest first: harness settings, Droid's `daemon.env` and your shell
profiles. When it refuses a file you edited since that setup, it names the file and its pre-setup copy (or that
setup created it) and stops there until you choose:

- `ember setup --undo --keep-edited` keeps the edited files as they are and goes on; the next `ember setup --undo`
  reaches older setups. An older setup that changed the same file refuses it again, so repeat `ember setup --undo
  --keep-edited` until it prints "Nothing to undo." Remove what setup added to the kept files by hand: the profile
  line ending in `# ember setup`, or in `~/.claude/settings.json` the telemetry keys setup wrote to the `env` object
  (`CLAUDE_CODE_ENABLE_TELEMETRY`, `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA`, the `OTEL_*_EXPORTER`,
  `OTEL_EXPORTER_OTLP_*` endpoint and protocol keys, and the four `OTEL_LOG_*` switches). Files under `EMBER_HOME`, such as a hand-edited `config.yaml` or `export.env`, are
  deleted below anyway.
- `ember setup --undo --force` replaces them with their pre-setup copies and keeps no copy of your later edits.

Stop and delete a launchd or systemd service you added. Then delete `EMBER_HOME` (with the local stack and the hash
key) and the binary:

```sh
rm -rf ~/.ember ~/.local/bin/ember
```

```powershell
Remove-Item -Recurse -Force "$HOME\.ember", "$env:LOCALAPPDATA\Programs\ember"
```

On Windows, also remove `%LOCALAPPDATA%\Programs\ember` from your user `PATH` (Settings, **Edit environment variables
for your account**).

## Platforms

| OS | Archive | Local stack |
|---|---|---|
| macOS (Apple silicon, Intel) | `ember_<version>_darwin_arm64.tar.gz`, `_darwin_amd64.tar.gz` | yes |
| Linux (x86-64, arm64) | `ember_<version>_linux_amd64.tar.gz`, `_linux_arm64.tar.gz` | yes |
| Windows (x86-64; on Arm, the x86-64 build under emulation) | `ember_<version>_windows_amd64.zip` | no: use `ember setup --endpoint URL` |

CI runs `make check` (build, vet, unit, lint and end-to-end tests) on Ubuntu, macOS and Windows, `install.sh` against
a fake release server on Ubuntu and macOS, and `install.ps1` under Windows PowerShell and PowerShell 7 on Windows.
Development happens on macOS, so Linux and Windows reports are welcome as
[issues](https://github.com/crucibledx/ember/issues). On Windows, `ember down` kills Ember instead of signalling it,
and `--profile` edits the PowerShell profiles of both editions.

## Add a harness

An adapter is one Go file plus fixtures; the core and the dashboards never name a harness.

1. Add `internal/harness/<name>.go` in package `harness`, implementing `Adapter`
   ([`internal/harness/adapter.go`](internal/harness/adapter.go)), and call `Register` in its `init()`:
   - `Name()`: a stable name, used in ids and `ember.harness`;
   - `Detect(env)`: installed or not, the version, its config and session paths;
   - `Setup(env, opts)`: the harness's documented telemetry settings as `Change` values; the core writes them, with
     backups and conflict checks;
   - `Sessions(env)` and `Parse(fsys, ref)`: find the session files and turn one session into a harness-neutral `Run`,
     reading only through `Env` and `fs.FS`; never copy prompts, tool inputs, results or paths into it;
   - `Mapping()`: how to read the harness's native OTLP (session and tool call keys, MCP name pattern, the native
     attribute keys allowed to leave the machine). A harness without native OTLP returns a zero `Mapping`.
2. Add fixtures under `internal/harness/testdata/<name>/`, and a test that runs the shared suite
   `harnesstest.Run(t, newAdapter)` plus parsing tests against them (see `droid_test.go` and `claude_test.go`).
3. Run `make check`. `TestCoreNeverNamesAHarness` fails if code outside the adapter files names the new harness, and
   `make dashboards` regenerates the dashboards when its `Mapping` adds a cost metric.

A new harness changes product scope, so propose it in an issue first. [`AGENTS.md`](AGENTS.md) describes the layout
and how to contribute.

## Build from source

Needs Go (the version in [`go.mod`](go.mod)), GNU make and, for `make check`, golangci-lint at the version in the
Makefile's `GOLANGCI_LINT_VERSION`. `main` can contain changes that are not released yet.

```sh
make build   # go build ./...
make check   # build, vet, unit tests, lint and end-to-end tests
```

## License

[MIT](LICENSE)
