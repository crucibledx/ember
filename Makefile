# Ember task runner. Needs GNU make 3.81 or later and a POSIX shell (Git Bash on Windows).
#   make check                   build, vet, race tests, lint and e2e: what CI runs on every OS
#   make e2e                     end-to-end tests of the real binary (e2e/, build tag e2e)
#   make fmt                     gofmt and goimports through golangci-lint
#   make generate                regenerate cmd/ember/components.go, go.mod and go.sum from builder-config.yaml
#   make dashboards              regenerate the Grafana dashboards in dashboards/ from internal/dashboards
#   make promql [PROMTOOL=path]  run the dashboard query scenarios with promtool (not part of check)
#   make install-test            install/install.sh against a fake release server (macOS, Linux; not part of check)
#   make shellcheck              shellcheck the install scripts (needs shellcheck; not part of check)
#   make install-test-windows    install/install.ps1 against a fake release server, under Windows PowerShell and pwsh
#   make dist                    GoReleaser snapshot: five archives, checksums.txt and the binary size gate
#   make clean                   remove dist/ and build/

GO ?= go
GOLANGCI_LINT ?= golangci-lint
# The one pin for golangci-lint: CI installs this version (make golangci-lint-version); use the same one locally.
GOLANGCI_LINT_VERSION := v2.15.0
# The one pin for promtool, which make promql runs: CI downloads this Prometheus release's linux-amd64 tarball and
# checks it against this SHA-256 (make prometheus-pin). Locally, point PROMTOOL at the same version.
PROMETHEUS_VERSION := 3.17.0
PROMETHEUS_SHA256 := 9a73a05033c76ccec9dba2285eabdd897d347186908fa79417356f915fdb9427
PROMTOOL ?= promtool
SHELLCHECK ?= shellcheck
# The one pin for GoReleaser, which make dist runs: CI downloads this release's Linux x86_64 tarball and checks it
# against this SHA-256 (make goreleaser-pin). Locally, point GORELEASER at the same version; make dist checks it.
GORELEASER_VERSION := 2.20.7
GORELEASER_SHA256 := 64e922d54505a8ac65e01b8d494833092c28310c49f4601a41a9d5bc7cda8553
GORELEASER ?= goreleaser

MODULE := github.com/crucibledx/ember
# The ocb release matching the component versions in builder-config.yaml.
OCB_VERSION := v0.166.0

# Spec 0001 §1: the five release targets (built by .goreleaser.yaml, in GoReleaser's output directories) and the
# binary size gate in MiB. MAX_BINARY_MIB comes from the command line or the environment and is untrusted: $(value)
# copies it unexpanded into a simple variable, so a `$(shell ...)` or `$x` in it is never run or substituted by make.
# Recipes read it only through the environment, quoted, and release-inputs validates it before any build.
BINARIES := dist/ember_darwin_arm64_v8.0/bin/ember dist/ember_darwin_amd64_v1/bin/ember \
	dist/ember_linux_amd64_v1/bin/ember dist/ember_linux_arm64_v8.0/bin/ember dist/ember_windows_amd64_v1/bin/ember.exe
override MAX_BINARY_MIB := $(value MAX_BINARY_MIB)
ifeq ($(MAX_BINARY_MIB),)
override MAX_BINARY_MIB := 80
endif
export MAX_BINARY_MIB

.DEFAULT_GOAL := check
.PHONY: check build vet test lint fmt e2e golangci-lint-version prometheus-pin goreleaser-pin promql generate \
	dashboards install-test install-test-windows shellcheck dist release-inputs clean

check: build vet test lint e2e

build:
	$(GO) build ./...

# -tags e2e so the end-to-end tests are vetted too.
vet:
	$(GO) vet -tags e2e ./...

# The race detector needs cgo.
test:
	CGO_ENABLED=1 $(GO) test -race ./...

lint:
	$(GOLANGCI_LINT) run

fmt:
	$(GOLANGCI_LINT) fmt

# -count=1: the tests build the binary themselves, so go test's cache cannot see a change to it.
e2e:
	$(GO) test -count=1 -tags e2e ./e2e/...

golangci-lint-version:
	@echo $(GOLANGCI_LINT_VERSION)

# Lines for $GITHUB_OUTPUT.
prometheus-pin:
	@echo version=$(PROMETHEUS_VERSION)
	@echo sha256=$(PROMETHEUS_SHA256)

goreleaser-pin:
	@echo version=$(GORELEASER_VERSION)
	@echo sha256=$(GORELEASER_SHA256)

# Not part of check: it needs promtool, which is not a Go module. The scenarios run the committed dashboards' queries.
promql:
	$(GO) run ./internal/tools/promql dashboards internal/tools/promql/testdata/scenarios.yaml build/promql/tests.yaml
	"$(PROMTOOL)" --version
	"$(PROMTOOL)" test rules build/promql/tests.yaml

# ocb creates only the last element of output_path, hence the mkdir. It resolves the collector's module graph in
# build/ocb. The awk line drops every replace in go.mod, as go mod edit -json lists them; the go list line then pins
# the same versions here and the manifest's versioned replaces, so this module builds exactly what the manifest names;
# tidy drops what Ember does not import.
generate:
	rm -rf build/ocb build/mdatagen
	mkdir -p build/mdatagen
	cd build/mdatagen && $(GO) mod init ember.local/mdatagen && $(GO) get go.opentelemetry.io/collector/cmd/mdatagen@$(OCB_VERSION) && $(GO) run go.opentelemetry.io/collector/cmd/mdatagen ../../internal/receiver/sessions/metadata.yaml && $(GO) run go.opentelemetry.io/collector/cmd/mdatagen ../../internal/extension/registry/metadata.yaml && $(GO) run go.opentelemetry.io/collector/cmd/mdatagen ../../internal/processor/ember/metadata.yaml
	mkdir -p build
	$(GO) run go.opentelemetry.io/collector/cmd/builder@$(OCB_VERSION) --config builder-config.yaml --skip-compilation
	cp build/ocb/components.go cmd/ember/components.go
	gofmt -w cmd/ember/components.go
	$(GO) mod edit -json | awk '/"Old": \{/ {old = 1; next} old && /"Path"/ {split($$0, f, "\""); p = f[4]; next} \
		old && /"Version"/ {split($$0, f, "\""); p = p "@" f[4]; next} old && /\}/ {print "-dropreplace=" p; old = 0}' \
		>build/requirements.txt
	cd build/ocb && $(GO) list -m -f '{{if and .Version (not .Main) (ne .Path "$(MODULE)")}}-require={{.Path}}@{{.Version}}{{with .Replace}}{{if .Version}} -replace={{$$.Path}}={{.Path}}@{{.Version}}{{end}}{{end}}{{end}}' all >>../requirements.txt
	xargs $(GO) mod edit <build/requirements.txt
	$(GO) mod tidy

dashboards:
	$(GO) run ./internal/tools/dashboards dashboards

# Not part of check: install.sh is POSIX sh for macOS and Linux, and Windows gets install.ps1.
install-test:
	install/test.sh

# Windows only. Windows PowerShell 5.1 is what most irm | iex users run; PowerShell 7 is the other.
install-test-windows:
	pwsh -NoProfile -File install/test.ps1 -Shell powershell
	pwsh -NoProfile -File install/test.ps1 -Shell pwsh

shellcheck:
	"$(SHELLCHECK)" install/install.sh install/test.sh

# A snapshot never publishes. Its version is the last tag's with a -snapshot prerelease and the commit as build
# metadata; a release on a tag (the Go workflow's release job) runs the same config without --snapshot.
dist: release-inputs
	@"$(GORELEASER)" --version | grep -Eq '^GitVersion: +$(GORELEASER_VERSION)$$' || \
		{ echo "make dist needs GoReleaser $(GORELEASER_VERSION) (GORELEASER=$(GORELEASER))" >&2; exit 2; }
	"$(GORELEASER)" release --snapshot --clean
	$(GO) run ./internal/tools/binarysize "$$MAX_BINARY_MIB" $(BINARIES)

release-inputs:
	@case "$$MAX_BINARY_MIB" in ''|*[!0-9]*) echo "MAX_BINARY_MIB must be a whole number, got '$$MAX_BINARY_MIB'" >&2; exit 2;; esac

clean:
	rm -rf dist build

