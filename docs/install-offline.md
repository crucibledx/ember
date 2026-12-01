# Offline install on Apple silicon

Install a darwin-arm64 release without network access. Download the tarball and its checksum together from the GitHub
release, then copy both files to the Mac. Replace `0.1.0-alpha.1` below with the release version.

```sh
cd /path/to/the/copied/files
VERSION=0.1.0-alpha.1
shasum -a 256 -c "ember_${VERSION}_darwin_arm64.tar.gz.sha256" &&
  mkdir -p "$HOME/.local" &&
  tar -xzf "ember_${VERSION}_darwin_arm64.tar.gz" -C "$HOME/.local" &&
  export PATH="$HOME/.local/bin:$PATH" &&
  ember version
```

The checksum command must print `OK`. Do not install if it fails. The version output starts with
`ember 0.1.0-alpha.1` and ends with `darwin/arm64`. If macOS quarantined the copied binary, remove that attribute only
after the checksum passes:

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
