# SpliceCache build entry points. Every target is a thin wrapper around the Go
# toolchain or a script in scripts/, so the same steps run without make.
#
#   make build          both binaries for this machine, into dist/<os>-<arch>/
#                       and dist/host/
#   make build-all      the six supported targets
#   make test           unit tests
#   make race           unit tests with the race detector (needs cgo and a C compiler)
#   make vet            go vet
#   make fmt-check      fail if gofmt would change a file
#   make package        release archives, checksums and SBOM into dist/release/
#   make smoke          start a demo server on free ports and exercise it
#   make e2e            standard profile end to end against a real store server;
#                       needs SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server
#   make image         container image splicecache:<version> (needs Docker)
#   make version-check  VERSION, chart and changelog agree
#   make clean          remove dist/

GO    ?= go
IMAGE ?= splicecache

.PHONY: all build build-all test race vet fmt-check package smoke e2e image version-check clean

all: build

build:
	GO=$(GO) sh scripts/build.sh

build-all:
	GO=$(GO) sh scripts/build.sh --all

test:
	$(GO) test ./...

race:
	CGO_ENABLED=1 $(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt-check:
	@files="$$(gofmt -l .)"; \
	if [ -n "$$files" ]; then \
		echo "gofmt would change:"; echo "$$files"; exit 1; \
	fi

package: build-all
	GO=$(GO) sh scripts/package.sh

smoke: build
	sh scripts/smoke.sh

e2e: build
	sh scripts/e2e-standard.sh
	sh scripts/e2e-two-servers.sh

image:
	docker build \
		--build-arg VERSION="$$(cat VERSION)" \
		--build-arg COMMIT="$$(git rev-parse --short HEAD 2>/dev/null || echo unknown)" \
		--build-arg BUILD_DATE="$$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
		-t "$(IMAGE):$$(cat VERSION)" .

version-check:
	sh scripts/set-version.sh --check

clean:
	rm -rf dist
