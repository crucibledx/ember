# Loop contract

Read by the Crucible loop agents (`implement-spec`, `verifier`). Keep it accurate.

- **State:** Go module `github.com/crucibledx/ember`, a custom OpenTelemetry Collector distribution built from
  `builder-config.yaml`. Spec: `specs/0001-ember-v1.md`.
- **Toolchain:** Go 1.27.5 (`toolchain` in `go.mod`; the `Go` workflow's `GO_VERSION` matches it, with
  `GOTOOLCHAIN=local`; change them together) and golangci-lint v2.15.0 (`GOLANGCI_LINT_VERSION` in the `Makefile`,
  which CI reads).
- **Install:** none beyond Go; modules download on first build.
- **Checks** (all must pass before a push; CI runs them on ubuntu, macos and windows): `make check`, which runs
  `make build` (`go build ./...`), `make vet` (`go vet -tags e2e ./...`), `make test` (`go test -race ./...`, needs
  cgo), `make lint` (`golangci-lint run`) and `make e2e` (`go test -count=1 -tags e2e ./e2e/...`). `make fmt` formats.
  When `builder-config.yaml` or a collector dependency changes: `make generate`, then commit the changed
  `cmd/ember/components.go`, `go.mod` and `go.sum` (CI fails if they differ from the generator output).
  When `internal/dashboards` or an adapter's `Mapping` changes: `make dashboards`, then commit `dashboards/` (the
  `internal/dashboards` tests and CI fail if it differs), and run `make promql` with promtool from Prometheus 3.17.0
  (`PROMETHEUS_VERSION` in the `Makefile`, which CI reads): it runs the scenarios in
  `internal/tools/promql/testdata/scenarios.yaml` against the committed dashboards' queries.
  When `install/` changes (macOS or Linux, with shellcheck): `make shellcheck install-test`; `install.ps1` runs only
  on Windows (`make install-test-windows` in CI).
  Release targets and the 80 MiB size gate: `make dist` (a GoReleaser snapshot: five reproducible archives and
  `checksums.txt` into `dist/`; needs GoReleaser `GORELEASER_VERSION` from the `Makefile`). Cross-builds
  fill the Go build cache by several GB; run `go clean -cache` afterwards on machines short of disk.
- **Commit style:** `chore: ...` / `docs: ...` until v0.1.0, then `feat(v0.x.y): ...` / `fix(v0.x.y): ...`.
- **Specs:** `specs/NNNN-slug.md`, format and approval rules in [`specs/README.md`](../specs/README.md). Design drafts
  live in `docs/`.
- **Release:** manual. Loop PRs never tag or publish. Nazar pushes a `v*` tag; the `Go` workflow's release job then
  runs GoReleaser and uploads the archives and `checksums.txt` to a draft release he publishes. Its
  `workflow_dispatch` build (snapshot archives as workflow artifacts) is run by Nazar only.
