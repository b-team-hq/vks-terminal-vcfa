# Builds vks-terminal-auth with podman, in a pinned Go container without network access (macOS or
# Linux).
#
#   make          check, then build vks-terminal-auth for VKS Terminal's version (../VERSION):
#                   dist/vks-terminal-auth_<version>_linux_amd64.tar.gz  the binary and its licences
#                   dist/SHA256SUMS
#                   image vks-terminal-auth:<version>  FROM scratch: the archive, unpacked
#   make check    gofmt, go vet and the tests only (the tests with the race detector)
#   make check-shell DTACH=/usr/bin/dtach
#                 the tests of vks-terminal-shell that start real shells: with that dtach (the Go image
#                 has none, so make check skips them), and bash and a pseudo-terminal
#   make clean    removes dist/
#
# The build is reproducible: the same source and Go image give the same binary, archive and image.

VERSION := $(shell cat ../VERSION)
NAME := vks-terminal-auth_$(VERSION)_linux_amd64
GO_IMAGE := docker.io/library/golang:1.27.5@sha256:6db9523eb7ed8157357b9730693b4f860d7b087b22b3beda68c31f222a90f3c4
# Go in its container, on this folder (read-only), without network access.
GO := podman run --rm --network none -e GOTOOLCHAIN=local -e GOFLAGS=-mod=mod -v "$(CURDIR):/src:ro,z" -w /src

.PHONY: release check check-shell clean

release: check
	@echo "$(VERSION)" | grep -Eqx '[0-9]+\.[0-9]+\.[0-9]+' || { echo "VERSION is not X.Y.Z" >&2; exit 1; }
	rm -rf dist
	mkdir -p dist
	$(GO) -e VERSION=$(VERSION) -e NAME=$(NAME) -v "$(CURDIR)/../LICENSE:/LICENSE:ro,z" \
	  -v "$(CURDIR)/../NOTICE:/NOTICE:ro,z" \
	  -v "$(CURDIR)/dist:/dist:z" $(GO_IMAGE) sh build/package
	podman build -q --timestamp 0 -f build/Containerfile --build-arg NAME=$(NAME) \
	  --build-arg VERSION=$(VERSION) --build-arg ARCHIVE_SHA256=$$(cut -d' ' -f1 dist/SHA256SUMS) \
	  -t vks-terminal-auth:$(VERSION) dist >/dev/null
	@echo "built vks-terminal-auth $(VERSION):"
	@echo "  $$(cat dist/SHA256SUMS)"
	@echo "  image vks-terminal-auth:$(VERSION) $$(podman image inspect --format '{{.Id}}' vks-terminal-auth:$(VERSION) | cut -c1-12)"

check:
	$(GO) $(GO_IMAGE) sh -euc 'files=$$(gofmt -l .); [ -z "$$files" ] || { echo "gofmt: format $$files" >&2; exit 1; }; go vet ./...; go test -race -count=1 ./...'

check-shell:
	test -x "$(DTACH)"
	$(GO) -v "$(abspath $(DTACH)):/pod/bin/dtach:ro,z" $(GO_IMAGE) \
	  sh -euc 'PATH=/pod/bin:$$PATH go test -race -count=1 -v -run "^TestShell" ./internal/dtach'

clean:
	rm -rf dist
