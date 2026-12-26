# Offline install on Apple silicon

Install a darwin-arm64 release without network access. Download the tarball and `checksums.txt` together from the
GitHub release, then copy both files to the Mac. Replace `0.1.0` below with the release version. The other
archives of a release (darwin-amd64, linux-amd64 and linux-arm64 tarballs, a windows-amd64 zip) have the same layout.

```sh
cd /path/to/the/copied/files
VERSION=0.1.0
shasum -a 256 -c --ignore-missing checksums.txt &&
  mkdir -p "$HOME/.local" &&
  tar -xzf "ember_${VERSION}_darwin_arm64.tar.gz" -C "$HOME/.local" &&
  export PATH="$HOME/.local/bin:$PATH" &&
  ember version
```

The checksum command must print `ember_0.1.0_darwin_arm64.tar.gz: OK`. Do not install if it fails. The version
output starts with `ember 0.1.0` and ends with `darwin/arm64`. If macOS quarantined the copied binary, remove
that attribute only after the checksum passes:

```sh
xattr -d com.apple.quarantine "$HOME/.local/bin/ember"
```

Validate and run the included collector config:

```sh
ember run validate --config "$HOME/.local/share/ember/collector.yaml"
ember run --config "$HOME/.local/share/ember/collector.yaml"
```

The second command logs `Everything is ready` and keeps running until Ctrl-C. It listens for OTLP only on
`127.0.0.1:4317` and `127.0.0.1:4318` and prints received telemetry locally. It makes no outbound connections and
fetches nothing at install or run time. Add `$HOME/.local/bin` to your shell profile to make `ember` available in new
shells.

`ember run` turns the collector's own metrics off unless the config sets `service.telemetry.metrics`, so it does not
take the upstream default port `localhost:8888` and runs next to another collector or a second Ember. To serve those
metrics for Prometheus, set the collector's standard section, with a free port:

```yaml
service:
  telemetry:
    metrics:
      level: normal
      readers:
        - pull:
            exporter:
              prometheus:
                host: 127.0.0.1
                port: 8889
```

Always set `readers` with a free port: a `metrics` section without `readers` gets the upstream default reader on
`localhost:8888` again. The included `collector.yaml` has this section commented out.

## Point your harnesses at Ember

`ember setup --dry-run` lists the harnesses it detected and the files it would change, and writes nothing. `ember setup`
then writes `~/.ember/config.yaml` (`EMBER_HOME` moves it), the harness environment in `~/.ember/env.sh`, `env.fish`
and `env.ps1`, and the human id hash key in `~/.ember/export.env` (mode 0600), and prints the next steps. Pass
`--endpoint URL` to export to your own OTLP backend; without it setup exports to the [local stack](#the-local-stack).
`--profile` sources `env.sh` from your shell profiles; `--factory-app` also writes the Factory App daemon environment.

Every file setup changes is saved first under `~/.ember/backups/<UTC time>/` with a manifest of content hashes, and a
rerun with the same flags changes nothing. If a harness already exports OTLP elsewhere, or the `listen.http` port is
taken, setup writes nothing and exits 2 naming the file, key and values: rerun with `--adopt-existing` to make the
existing endpoint Ember's export destination, or `--force` to overwrite. `ember setup --undo` restores the last setup's
files, except files edited since, which it names with their saved copy (`--undo --keep-edited` keeps them as they
are and lets the next undo go on to older setups; `--undo --force` restores them too).

After setup, `ember run` with no config flag renders the collector config from `~/.ember/config.yaml`: it checks every
key first and exits naming each bad key and how to fix it, and reads `${env:…}` values it needs (export headers, the
hash key) from `~/.ember/export.env` unless the environment sets them. `ember run validate` checks the same rendered
config without starting anything. `--mode agent|gateway` overrides `mode`, and `--rescan 24h` re-emits sessions active
in the last day. `--collector-config FILE` (or the collector's own `--config`) runs a collector config of your own
instead.

`ember up` starts that same `ember run` in the background, logging to `~/.ember/logs/ember.log`, and returns once its
status endpoint (`listen.status`, default `127.0.0.1:4319`) answers; if it does not within 10 seconds, `up` stops it and
exits 1 with the end of the log. When your Ember already answers there, started by `up` or not, `up` says so and exits
0; when another user's Ember or another program holds that address, it exits 1. `ember down` stops it: SIGTERM, then a
kill after 10 seconds (on Windows, a kill). It stops only the process `up` recorded in `~/.ember/run/ember.pid`, and
only while that process answers on its status endpoint as your Ember; otherwise it names the pid and leaves it
running. A pid file whose status address refuses connections, as after a reboot, is stale: `up` and `down` remove it
without signalling its pid. Nothing restarts Ember after a reboot; run `ember run` from launchd or systemd for that.

## The local stack

Without `--endpoint`, `ember setup` sets `stack: true` in `config.yaml` and exports to a local Prometheus, Tempo, Loki
and Grafana on loopback ports, with no Docker. On macOS and Linux, `ember up` first downloads their pinned release
archives into `~/.ember/stack/` (it prints the download size and the size once unpacked first), checks each archive's
SHA-256 and unpacks it; later runs download nothing. `ember run` then writes their configs under
`~/.ember/stack/conf/`, starts them with their data in `~/.ember/stack/data/` and their logs in
`~/.ember/logs/stack-<name>.log`, and stops them when it exits, so `ember down` stops the stack too. `up` waits up to
3 minutes for all four to answer and prints the Grafana address, `http://127.0.0.1:13000`, which opens on the Overview
dashboard; the four Ember dashboards are in its Ember folder and need no login. The other ports are Prometheus 19090,
Loki 13100, Tempo 13200 and Tempo's OTLP receiver 14317 (gRPC); Loki and Tempo also use 19095, 19096 and 17947
internally. All are on 127.0.0.1, and `ember run` exits naming the port when any of them is taken. Programs that a
killed `ember run` left running are stopped by the next `ember run`, `up` or `down`. Prometheus keeps 30 days of
metrics, and Prometheus and Loki accept backfilled data up to 30 days old. The local stack is not supported on
Windows: `up` says so and starts Ember without it, so rerun `ember setup --endpoint URL` there.

## Merge machines with a gateway

When agents run on several machines, one Ember in `mode: gateway` (or `ember run --mode gateway`) receives what every
machine's Ember exports and sends it to the backend. It reads no session files; it splits MCP tool names, applies the
privacy rules again and links agents to the spawn calls of orchestrators on other machines. An agent whose orchestrator
ran elsewhere names its parent session but not the spawning call, so its Ember places it under the orchestrator's
session span; the gateway moves it under the spawn span when that span arrived first and is in the same trace (Droid
agents share their workstream's trace). It remembers spawn spans for 24 hours, up to 100,000 of them, and never
changes a trace id.

A gateway listening beyond loopback needs `gateway.token` (default `${env:EMBER_GATEWAY_TOKEN}`) and
`gateway.tls.cert_file` and `key_file`, or `gateway.insecure: true`. Requests without the token get 401. On each
agent, point `export.endpoint` at the gateway and send the token, for example
`headers: {Authorization: '${env:EMBER_GATEWAY_AUTH}'}` with `EMBER_GATEWAY_AUTH=Bearer <token>` in `export.env`. Copy
the gateway's `EMBER_HASH_KEY` to every agent's `export.env` so each human gets one id; `/status` on the gateway counts
batches hashed with another key in `hash_key_mismatch`.

## Check the installation

`ember doctor` prints one line per check, `ok`, `warn` or `fail`, with a fix for each problem, and exits 1 when any
check fails (`--json` prints `{"checks":[{"id","status","message","fix"}]}` instead). It checks that `config.yaml` is
valid, that your Ember answers on its status endpoint, that each `listen` address is free or held by your Ember (one
held by another user's Ember fails), and that the export endpoint accepts a connection (with a TLS handshake for
`https`). For every harness Ember knows, detected or not, it checks that setup's values are in place, that the session
files are readable, that the parser skips at most 5% of their records (a warning names the harness version), and that
native telemetry arrived for sessions started after the last setup; when none did, the warning names the missing step,
such as sourcing `env.sh` or rerunning `ember setup --factory-app`. It warns when content capture is on, fails on
unreadable attribution files and, with `stack: true`, on a missing or stopped local stack, and shows the hash key id
(never the key) and the attribute keys the privacy filter dropped, with counts. On a gateway it warns about
`gateway.insecure: true` and fails when agents send a different hash key id.
