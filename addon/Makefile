# Builds and releases the vks-terminal add-on with the Carvel tools. README.md explains the catalog.
#
#   make release     DOMAIN=example.com PULL=registry.example.com [PUSH=127.0.0.1:5000] [FIRST=yes]
#   make render      the same, without the registry: renders this version only
#   make promote     DOMAIN=example.com PULL=registry.example.com [PUSH=...]
#                    finishes a release that pushed tag <version> but not stable
#   make supervisor  DOMAIN=example.com PULL=registry.example.com
#                    (addonrepository.yaml, supervisor-service.yaml)
#
# PUSH defaults to PULL. The version is VKS Terminal's, in ../VERSION. ytt checks the values and the
# version. Every step starts afresh.

YTT ?= ytt
KCTRL ?= kctrl
IMGPKG ?= imgpkg
PUSH ?= $(PULL)
VERSION := $(shell cat ../VERSION)
REF = vks-terminal.$(DOMAIN)
CATALOG = $(PUSH)/vks-terminal/catalog
# The digest of the catalog's tag stable, or nothing before the first release.
PUBLISHED = $(shell $(IMGPKG) tag resolve -i $(CATALOG):stable 2>/dev/null)
# This version's Package, once it is in the catalog.
ENTRY = dist/catalog/packages/$(REF)/$(VERSION).yml
# ytt with what every template needs: the build inputs and their helper.
YTT_BUILD = $(YTT) -f build/inputs.yaml -f build/release.star \
  -v version=$(VERSION) -v domain=$(DOMAIN) -v pull=$(PULL) -v push=$(PUSH)
# The cluster templates as data named config/<file>, the path the Package's ytt step renders.
CLUSTER_AS_DATA = $(foreach f,$(notdir $(wildcard cluster/*.yaml)),\
  --file-mark '$(f):type=data' --file-mark '$(f):path=config/$(f)')
# The Supervisor Service's templates as data named supervisor-service/<file>.
SERVICE_AS_DATA = $(foreach f,$(notdir $(wildcard supervisor-service/*.yaml)),\
  --file-mark '$(f):type=data' --file-mark '$(f):path=supervisor-service/$(f)')

.PHONY: release render catalog new-catalog add push promote supervisor clean
# A target's steps run one after another, in the order it lists them.
.NOTPARALLEL:

# A release pulls the catalog and stops if it cannot, so a failed pull never replaces the catalog.
# The first release starts it instead: FIRST=yes.
release: render $(if $(FIRST),new-catalog,catalog) add push

# This version's PackageMetadata and Package, in dist/package. The Package carries the
# AddonConfigDefinition, gzipped, in base64, and the cluster templates inline.
render:
	rm -rf dist/package
	mkdir -p dist/package
	$(YTT_BUILD) -f package/addon-config-definition.yaml > dist/package/acd.yaml
	gzip -n -9 < dist/package/acd.yaml | base64 > dist/package/acd.gz.b64
	$(YTT_BUILD) -f package/metadata.yaml > dist/package/metadata.yml
	$(YTT_BUILD) -f package/package.yaml -f dist/package/acd.gz.b64 -f cluster/ $(CLUSTER_AS_DATA) \
	  > dist/package/$(VERSION).yml

# The published catalog (tag stable), in dist/catalog.
catalog:
	rm -rf dist/catalog
	$(IMGPKG) pull -b $(CATALOG):stable -o dist/catalog

# An empty catalog, in dist/catalog. Refused once tag stable exists.
new-catalog:
	$(if $(PUBLISHED),$(error $(CATALOG):stable exists: leave out FIRST))
	rm -rf dist/catalog
	mkdir -p dist/catalog/packages

# This version, added to the catalog. Refused if the catalog has it already.
add:
	$(if $(wildcard $(ENTRY)),$(error $(REF) $(VERSION) is in the catalog already: raise VERSION))
	mkdir -p dist/catalog/packages/$(REF)
	cp dist/package/metadata.yml dist/package/$(VERSION).yml dist/catalog/packages/$(REF)/

# The catalog, pushed as tag <version> and then as tag stable. Refused without this version in it.
push:
	$(if $(wildcard $(ENTRY)),,$(error $(REF) $(VERSION) is not in dist/catalog: use make release))
	$(YTT_BUILD) -f build/pkgrepo-build.yaml > dist/catalog/pkgrepo-build.yml
	$(KCTRL) package repository release -y --chdir dist/catalog -v $(VERSION) -t $(VERSION)
	$(KCTRL) package repository release -y --chdir dist/catalog -v $(VERSION) -t stable

# Finishes a release that pushed the catalog as tag <version> but not as tag stable (push stopped
# between the two): pushes that catalog, as it is, as tag stable. It does nothing if stable has this
# version already, and refuses if stable has a package file that the version's catalog lacks or
# differs in (a newer release went out meanwhile), so it never takes a package out of stable.
promote:
	rm -rf dist/catalog dist/stable
	$(IMGPKG) pull -b $(CATALOG):$(VERSION) -o dist/catalog
	$(IMGPKG) pull -b $(CATALOG):stable -o dist/stable
	@if [ -f dist/stable/packages/$(REF)/$(VERSION).yml ]; then \
	  echo "$(CATALOG):stable has $(REF) $(VERSION) already: nothing to promote"; exit 0; fi; \
	cd dist/stable && for f in $$(find packages -type f); do \
	  cmp -s "$$f" "../catalog/$$f" || { echo "$(CATALOG):stable has $$f, which $(CATALOG):$(VERSION) lacks or has otherwise: not promoted" >&2; exit 1; }; \
	done; cd ../.. && \
	rm -rf dist/catalog/.imgpkg && \
	$(YTT_BUILD) -f build/pkgrepo-build.yaml > dist/catalog/pkgrepo-build.yml && \
	$(KCTRL) package repository release -y --chdir dist/catalog -v $(VERSION) -t stable

# The two ways onto a Supervisor; a Supervisor has one or the other (install-addon checks):
# - dist/addonrepository.yaml, the per-vSphere-Namespace install's registration, which a Supervisor
#   administrator applies once;
# - dist/supervisor-service.yaml, the quickstart's Supervisor Service, which turns the add-on on for
#   every cluster. Rendered here once to check that its templates render.
supervisor:
	mkdir -p dist
	$(YTT_BUILD) -f supervisor/addonrepository.yaml > dist/addonrepository.yaml
	$(YTT_BUILD) -f build/supervisor-service.yaml -f supervisor-service/ $(SERVICE_AS_DATA) > dist/supervisor-service.yaml
	$(YTT) -f supervisor-service/ -v namespace=svc-vks-terminal-check -v catalog=$(PULL)/vks-terminal/catalog:stable \
	  -v package=$(REF) -v release=$(REF).$(VERSION) > /dev/null

clean:
	rm -rf dist
