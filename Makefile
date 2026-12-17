# Ember task runner. Needs GNU make 3.81 or later and a POSIX shell (Git Bash on Windows).
#   make check                   build, vet, race tests, lint and e2e: what CI runs on every OS
#   make e2e                     end-to-end tests of the real binary (e2e/, build tag e2e)
#   make fmt                     gofmt and goimports through golangci-lint
#   make generate                regenerate cmd/ember/components.go, go.mod and go.sum from builder-config.yaml
#   make dashboards              regenerate the Grafana dashboards in dashboards/ from internal/dashboards
#   make promql [PROMTOOL=path]  run the dashboard query scenarios with promtool (not part of check)
#   make dist [VERSION=x.y.z]    five binaries, a darwin-arm64 tarball and checksum, and the size gate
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

MODULE := github.com/crucibledx/ember
# The ocb release matching the component versions in builder-config.yaml.
OCB_VERSION := v0.166.0

# Spec 0001 §1: release targets and the binary size gate in MiB.
TARGETS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64
# VERSION is stamped into `ember version` by `make dist`; empty keeps the default in cmd/ember/main.go.
# Both come from the command line or the environment and are untrusted. $(value) copies them unexpanded into simple
# variables, so a `$(shell ...)` or `$x` in them is never run or substituted by make. Recipes read them only through
# the environment, quoted, and release-inputs validates both before any build.
override VERSION := $(value VERSION)
override MAX_BINARY_MIB := $(value MAX_BINARY_MIB)
ifeq ($(MAX_BINARY_MIB),)
override MAX_BINARY_MIB := 80
endif
export MAX_BINARY_MIB VERSION

BINARIES := $(foreach target,$(TARGETS),dist/ember_$(subst /,_,$(target))$(if $(filter windows/%,$(target)),.exe))

.DEFAULT_GOAL := check
.PHONY: check build vet test lint fmt e2e golangci-lint-version prometheus-pin promql generate dashboards dist \
	release-inputs clean FORCE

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

dist: $(BINARIES)
	$(GO) run ./internal/tools/binarysize "$$MAX_BINARY_MIB" $(BINARIES)
	$(GO) run ./internal/tools/releasearchive \
		-version "$${VERSION:-0.1.0-dev}" \
		-binary dist/ember_darwin_arm64 \
		-config examples/collector.yaml \
		-guide docs/install-offline.md \
		-output-dir dist

# Every target binary is rebuilt (the Go build cache keeps that cheap), after the input checks.
dist/ember_%: FORCE | release-inputs
	CGO_ENABLED=0 GOOS=$(word 1,$(subst _, ,$*)) GOARCH=$(basename $(word 2,$(subst _, ,$*))) \
		$(GO) build -trimpath -ldflags "-s -w $${VERSION:+-X main.version=$$VERSION}" -o $@ ./cmd/ember

release-inputs:
	@case "$$MAX_BINARY_MIB" in *[!0-9]*) echo "MAX_BINARY_MIB must be a whole number, got '$$MAX_BINARY_MIB'" >&2; exit 2;; esac
	@if [ -n "$$VERSION" ]; then scripts/check-version.sh "$$VERSION"; fi

clean:
	rm -rf dist build

FORCE:
