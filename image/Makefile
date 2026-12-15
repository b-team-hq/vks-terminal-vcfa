# Builds and tests the VKS toolbox images with podman: one per Kubernetes minor version (each set in
# clis/), tagged with it and VKS Terminal's version (../VERSION), such as vks-terminal:1.36-0.7.0.
#
#   make                build vks-terminal-auth (../auth), then every image with it; each image
#                       also builds and tests toolbox-info, vks-terminal-kubeconfig,
#                       vks-terminal-shell and vks-terminal-files (../auth/cmd/)
#   make test           start each image as a VKS Terminal pod starts it, and check it (tests/run)
#   make 1.36           build one image; make test-1.36 tests it
#
# Variables, on the command line or in the environment:
#   REPOSITORY   the images' repository, such as registry.example.com/vks-terminal/vks-terminal
#                (default vks-terminal)
#   KUBERNETES   the Kubernetes minor versions (default: every set in clis/)
#   AUTH_IMAGE   a vks-terminal-auth image to use instead of building ../auth, such as a release's,
#                by digest
#   JOBS         how many of the Containerfile's stages podman builds at once (default 1). The
#                stages that do not need each other (os, clis, the Go programs) then build side by
#                side; the layers are the same either way.

REPOSITORY ?= vks-terminal
KUBERNETES ?= $(sort $(notdir $(wildcard clis/[0-9]*)))
JOBS ?= 1
VERSION := $(shell cat ../VERSION)
# Go, for toolbox-info, vks-terminal-kubeconfig, vks-terminal-shell and vks-terminal-files: the image ../auth builds
# with, pinned there.
GO_IMAGE := $(shell sed -n 's/^GO_IMAGE := //p' ../auth/Makefile)

# Without AUTH_IMAGE, the images carry vks-terminal-auth built from this checkout.
ifdef AUTH_IMAGE
AUTH :=
else
AUTH := auth
AUTH_IMAGE := localhost/vks-terminal-auth:$(VERSION)
endif

BUILDS := $(KUBERNETES)
TESTS := $(addprefix test-,$(KUBERNETES))
.PHONY: build test auth $(BUILDS) $(TESTS)

build: $(BUILDS)
test: $(TESTS)

auth:
	$(MAKE) -C ../auth

# --timestamp 0 dates every file in the image 1970, so that separate builds of the same sources (the
# release builds each image in its own job) give the same layers, which the images then share.
# Built one after another here, the images after the first take every stage but the last step from
# the first one's build.
$(BUILDS): $(AUTH)
	podman build --platform linux/amd64 --timestamp 0 --jobs $(JOBS) --build-arg AUTH_IMAGE=$(AUTH_IMAGE) \
	  --build-context auth-source=../auth \
	  --build-arg GO_IMAGE=$(GO_IMAGE) --build-arg VERSION=$(VERSION) --build-arg KUBERNETES=$@ \
	  -t $(REPOSITORY):$@-$(VERSION) .

$(TESTS): test-%:
	tests/run $(REPOSITORY):$*-$(VERSION) $*
