# Uncomment to use OTEL Collector Builder installed by `install-ocb`
OCB = $(HOME)/bin/ocb
UNAME_S := $(shell uname -s)
ifeq ($(UNAME_S),Linux)
	OS = linux
endif
ifeq ($(UNAME_S),Darwin)
	OS = darwin
endif
OCB_VERSION := $(shell ./scripts/get_ocb_version.sh)
ARCH := $(shell arch)
ifeq ($(ARCH),x86_64)
	ARCH = amd64
endif

# Uncomment to use OTEL Collector Builder installed by
# `go install go.opentelemetry.io/collector/cmd/builder@v0.121.0`
#OCB=builder

all: go-test

## vendor: Vendors Go modules
vendor:
	@set -e; \
	work_json=$$(go work edit -json); \
	dirs=$$(printf '%s' "$$work_json" | python3 -c 'import json,os,sys; d=json.load(sys.stdin); paths=[u["DiskPath"] for u in d.get("Use") or []]+[r["New"]["Path"] for r in d.get("Replace") or [] if os.path.isdir(r["New"]["Path"])]; print("\n".join(dict.fromkeys(paths)))'); \
	test -n "$$dirs"; \
	for dir in $$dirs; do (cd "$$dir" && go mod tidy); done; \
	go mod tidy && go work vendor

## build: Build all Go packages
build:
	go build ./...
	go build -o observe-agent .

docker-image:
	env GOOS=linux GOARCH=arm64 go build -tags docker -o observe-agent
	docker build --build-arg TARGETPLATFORM=. -f packaging/docker/Dockerfile -t observe-agent:dev .

## test: Runs Go tests across all packages
go-test: build
	go list -f '{{.Dir}}' -m | xargs go test -v ./...
	
## release: Releases current tag through goreleaser
release-snapshot:
	goreleaser release --snapshot --clean --verbose

## upstream-changelog: Previews the OpenTelemetry Collector section of the next release's notes
upstream-changelog:
	python3 scripts/upstream_changelog/upstream_changelog.py

## test-scripts: Runs the Python tests for the helper scripts
test-scripts:
	python3 -m unittest discover -s scripts/upstream_changelog
	python3 -m unittest discover -s .agents/skills/check-otel-updates
	python3 -m unittest discover -s scripts/check_packages

## install-ocb: Installs correct version of ocb binary
install-ocb:
	@mkdir -p "$(HOME)/bin"
	curl --proto "=https" --tlsv1.2 -L -o "$(OCB)" "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/cmd%2Fbuilder%2Fv$(OCB_VERSION)/ocb_$(OCB_VERSION)_$(OS)_$(ARCH)"
	@chmod +x "$(OCB)"

## build-ocb: Builds project using ocb
build-ocb:
	$(OCB) --skip-compilation --config=builder-config.yaml
	sed -i -e 's/package main/package observecol/g' ocb-build/components.go
	sed -i -e 's/\/Users\/.*observe-agent\//..\//g' ocb-build/go.mod
	sed -i -e 's/\/home\/.*observe-agent\//..\//g' ocb-build/go.mod
	sed -i -e 's/observek8sattributesprocessor v0.0.0-00010101000000-000000000000 =>/observek8sattributesprocessor =>/g' ocb-build/go.mod
	sed -i -e 's/heartbeatreceiver v0.0.0-00010101000000-000000000000 =>/heartbeatreceiver =>/g' ocb-build/go.mod
	cp ./ocb-build/components.go ./observecol/components.go
	cp ./ocb-build/go.mod ./observecol/go.mod
	cp ./ocb-build/go.sum ./observecol/go.sum
	go mod tidy && go work vendor
	cd ./observecol && go mod tidy && go work vendor
	$(MAKE) generate-readme

install-tools:
	cd ./internal/tools && go install go.opentelemetry.io/collector/cmd/mdatagen


## generate-jsonschema: Generates JSON schema from config
generate-jsonschema:
	go run ./scripts/generate_jsonschema/

## generate-oss-examples: Generates the OpenTelemetry Collector examples in examples/oss-collector from the agent configuration
generate-oss-examples:
	go run ./scripts/generate_oss_examples \
		--agent-config scripts/generate_oss_examples/host/agent-reference-config.yaml \
		--otel-config scripts/generate_oss_examples/host/otel-config.yaml \
		--config-mode linux \
		--pipelines traces/forward,logs/forward,metrics/forward,traces/spanmetrics,metrics/spanmetrics,metrics/spanmetrics/summary,metrics/host_monitoring_host,logs/host_monitoring-file,logs/host_monitoring-journald,metrics/agent-internal \
		--extensions health_check,file_storage \
		--out examples/oss-collector/collector.yaml

## generate-readme: Generates README.md from README.md.tmpl
generate-readme:
	go run ./scripts/generate_readme/

## check-readme: Checks if README.md is up to date with README.md.tmpl and builder-config.yaml
check-readme:
	go run ./scripts/generate_readme/
	git diff --exit-code README.md || (echo "README.md is out of date, run 'make generate-readme' to update it." && exit 1)

.PHONY: all vendor build go-test release-snapshot upstream-changelog test-scripts install-ocb build-ocb install-tools generate-readme check-readme
