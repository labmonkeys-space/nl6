# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

BINARY       := nl6
BUILD_DIR    := go/nl6
GO_DIR       := go
SIM_IMAGE    := ghcr.io/labmonkeys-space/nl6:latest
# Space-separated list of -t tags for docker-push; override in CI with release tags.
DOCKER_TAGS  ?= $(SIM_IMAGE)

# Simulator uses Linux-only syscalls (TUN, network namespaces).
# Cross-compile by default so the binary runs in the container / on Linux hosts.
GOOS   ?= linux
GOARCH ?= amd64

# Version resolution: APP_VERSION env > `git describe --tags` > "dev".
# Both variables use `?=` so CI (which exports APP_VERSION on tag
# events) wins cleanly. A shallow clone with no tags falls through to
# "dev"; a binary built by `go build` directly (bypassing this
# Makefile) also reports "dev" — an obvious signal that ldflags did
# not run.
#
# We deliberately omit `--abbrev=0` so HEAD that is ahead of the last
# tag bakes the commit-distance form (e.g. `v0.4.1-11-g0356c42`). This
# is a conscious deviation from docusaurus.config.ts:resolveAppVersion
# which uses the cleaner `--abbrev=0` form — on the binary we prefer
# dev-build honesty (a post-tag commit never masquerades as the tag
# itself). See openspec/changes/expose-simulator-version/design.md D6.
VERSION     ?= $(shell git describe --tags 2>/dev/null || echo dev)
APP_VERSION ?= $(VERSION)
# A CI caller may pass APP_VERSION as an empty string (an unset reusable-workflow
# input renders to ""); fall back to the git-describe VERSION so the guard below
# never sees a blank value.
APP_VERSION := $(or $(strip $(APP_VERSION)),$(VERSION))

# Guard against shell-metachar / whitespace injection through APP_VERSION
# into the -ldflags string. Allowed grammar tracks the characters that
# appear in real git tags (semver + pre-release + build-metadata).
#
# Order matters. The grammar check below interpolates the value into a
# single-quoted shell word, so a value containing a single quote would close
# that quoting and run the remainder — reject the quote first, with Make's own
# $(findstring), before any shell sees the value. With no quote present, every
# other metacharacter is inert inside the single quotes.
#
# What this guard structurally CANNOT catch: a value carrying Make syntax.
# APP_VERSION arrives from the environment or the command line, so Make has
# already expanded `$(...)` in it by the time any check here runs — the guard
# only ever sees the result. The pre-expansion grammar check therefore belongs
# in the caller, which is why .github/workflows/gates.yml validates
# GITHUB_REF_NAME before invoking make. Git ref names permit `$`, `(` and `)`.
_SQUOTE := '
ifeq ($(strip $(APP_VERSION)),)
$(error APP_VERSION must not be empty)
endif
ifneq (,$(findstring $(_SQUOTE),$(APP_VERSION)))
$(error APP_VERSION "$(APP_VERSION)" contains a single quote; allowed grammar: [A-Za-z0-9._+-]+)
endif
ifneq ($(shell printf '%s' '$(APP_VERSION)' | grep -Eq '^[A-Za-z0-9._+-]+$$' && echo ok),ok)
$(error APP_VERSION "$(APP_VERSION)" contains unsafe characters; allowed grammar: [A-Za-z0-9._+-]+)
endif

LDFLAGS     := -X main.Version=$(APP_VERSION)

# Docs toolchain (Docusaurus). Contributors install Node dependencies into
# ./node_modules via `npm ci`; Node version is pinned in .nvmrc.
NPM ?= npm

# Node runtime for the framework-free web unit tests (go/nl6/web/*.test.js).
NODE    ?= node
WEB_DIR := go/nl6/web

UNAME_S := $(shell uname -s)

.PHONY: all build reconcile e2e yang-cache gen-gnmi-catalog test-gnmi-drift gen-junos-chassis gen-xr-chassis gen-walk-profile gen-walk-profile-rules check-capture-leak run test test-race test-web test-fleet test-setup-e2e marketplace-check check-headers check-guard-file tidy check-tidy dist packages smoke set-nix-version set-ansible-version nix-vendor-hash check-ansible-version sbom-curate check-sbom-coverage check-ansible clean docker-build docker-push docker-up docker-down help version \
        check-go check-docker check-buildx check-linux check-node check-node-runtime \
        docs-install docs-serve docs-build docs-e2e-schema docs-typecheck docs-test docs-check-orphans docs-check-csp docs-audit-overrides docs-audit-overrides-test docs-clean \
        check-release-integrity check-release-integrity-test \
        tools-quality fmt-check lint vuln sec lint-actions check-check-run-names quality

all: build

## build: Cross-compile the simulator binary for Linux (GOOS=linux GOARCH=amd64)
# GOTOOLCHAIN=auto is Go's own default, stated explicitly because callers do
# override it: CodeQL sets GOTOOLCHAIN=local, and with a bundled Go older than
# go.mod requires the build aborts with "go.mod requires go >= 1.27.0".
#
# This line is NOT what fixes CodeQL — .github/workflows/codeql.yml sets the
# variable job-wide, which is the only place that also reaches the extractor's
# own go invocations. It is kept because a build target should be able to
# honour the toolchain its go.mod pins whatever the caller's environment says.
build: check-go
	cd $(BUILD_DIR) && GOTOOLCHAIN=auto CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -ldflags "$(LDFLAGS)" -o $(BINARY) .

## reconcile: Build the nl6-reconcile CLI (report ⋈ received-counts loss diff)
reconcile: check-go
	cd $(GO_DIR) && CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -ldflags "$(LDFLAGS)" -o nl6-reconcile ./cmd/nl6-reconcile

## e2e: Build the nl6-e2e CLI (declarative e2e test runner)
e2e: check-go
	cd $(GO_DIR) && CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -ldflags "$(LDFLAGS)" -o nl6-e2e ./cmd/nl6-e2e

# Pinned Juniper/yang commit for the MX10004 catalogue; bump deliberately.
JUNIPER_YANG_COMMIT ?= 96ad7badc2603aa1033476103aeded2632db9a9a
YANG_CACHE ?= $(HOME)/.cache/nl6-yang

$(YANG_CACHE)/juniper:
	git clone --filter=blob:none --sparse https://github.com/Juniper/yang $@
	cd $@ && git sparse-checkout set 24.2/24.2R1.17 && git checkout $(JUNIPER_YANG_COMMIT)

# Pinned YangModels/yang commit for the cisco_asr9902 catalogue (IOS-XR
# 24.2.2, vendor/cisco/xr/2422); bump deliberately.
CISCO_YANG_COMMIT ?= b5465a86cd2457352dcd18a42043e40f0bab65ab
CISCO_YANG_DIR = $(YANG_CACHE)/yangmodels/vendor/cisco/xr/2422

$(YANG_CACHE)/yangmodels:
	git clone --filter=blob:none --sparse https://github.com/YangModels/yang $@
	cd $@ && git sparse-checkout set vendor/cisco/xr/2422 && git checkout $(CISCO_YANG_COMMIT)

## gen-junos-chassis: Regenerate the juniper_mx10004 hardware files from go/cmd/junos-chassis/models, then the gnmi.json the runtime serves
gen-junos-chassis: check-go
	cd go && go run ./cmd/junos-chassis -out nl6/resources/juniper_mx10004
	@$(MAKE) --no-print-directory gen-gnmi-catalog

## gen-xr-chassis: Regenerate the cisco_asr9902 hardware files from go/cmd/xr-chassis/models, then the gnmi.json the runtime serves
gen-xr-chassis: check-go
	cd go && go run ./cmd/xr-chassis -out nl6/resources/cisco_asr9902
	@$(MAKE) --no-print-directory gen-gnmi-catalog

## yang-cache: Clone the pinned Juniper/yang and YangModels/yang checkouts into $(YANG_CACHE), moving each to its pinned commit
yang-cache: $(YANG_CACHE)/juniper $(YANG_CACHE)/yangmodels
	@if [ "$$(git -C $(YANG_CACHE)/juniper rev-parse HEAD)" != "$(JUNIPER_YANG_COMMIT)" ]; then \
	  echo "YANG cache not at $(JUNIPER_YANG_COMMIT); fetching"; \
	  git -C $(YANG_CACHE)/juniper fetch --depth 1 origin $(JUNIPER_YANG_COMMIT) && \
	  git -C $(YANG_CACHE)/juniper checkout $(JUNIPER_YANG_COMMIT); \
	fi
	@if [ "$$(git -C $(YANG_CACHE)/yangmodels rev-parse HEAD)" != "$(CISCO_YANG_COMMIT)" ]; then \
	  echo "YANG cache not at $(CISCO_YANG_COMMIT); fetching"; \
	  git -C $(YANG_CACHE)/yangmodels fetch --depth 1 origin $(CISCO_YANG_COMMIT) && \
	  git -C $(YANG_CACHE)/yangmodels checkout $(CISCO_YANG_COMMIT); \
	fi

## gen-gnmi-catalog: Regenerate resources/*/gnmi.json from YANG + bindings
gen-gnmi-catalog: check-go yang-cache
	cd go && go run ./cmd/gnmi-catalog \
	  -yang $(abspath $(YANG_CACHE))/juniper/24.2/24.2R1.17/openconfig/models,$(abspath $(YANG_CACHE))/juniper/24.2/24.2R1.17/ietf \
	  -path $(abspath $(YANG_CACHE))/juniper/24.2/24.2R1.17/native/jti/models \
	  -bindings nl6/resources/juniper_mx10004/gnmi-bindings.json \
	  -out nl6/resources/juniper_mx10004/gnmi.json
	cd go && go run ./cmd/gnmi-catalog \
	  -yang $(abspath $(CISCO_YANG_DIR)) -modules cmd/xr-chassis/yang-modules.txt \
	  -bindings nl6/resources/cisco_asr9902/gnmi-bindings.json \
	  -out nl6/resources/cisco_asr9902/gnmi.json

## gen-walk-profile: Render the walk models of go/cmd/walk-profile/models into resource parts, and list the rows left out
gen-walk-profile: check-go
	cd go && go run ./cmd/walk-profile render -models cmd/walk-profile/models -resources nl6/resources

## gen-walk-profile-rules: Regenerate the snapshot of nl6's typing and engine rules that go/cmd/walk-profile embeds
gen-walk-profile-rules: check-go
	cd go && NL6_UPDATE_WALK_PROFILE_RULES=1 go test ./nl6/ -run '^TestWalkProfileRulesSnapshot$$' -count=1

## test-gnmi-drift: Regenerate every generated gnmi.json from the pinned YANG and fail on a difference (a missing cache fails, never skips)
test-gnmi-drift: check-go yang-cache
	cd $(GO_DIR) && YANG_CACHE=$(abspath $(YANG_CACHE)) NL6_REQUIRE_YANG_CACHE=1 go test -count=1 -run '^TestGnmiCatalogNotDrifted$$' ./nl6/

LEAK_BASE ?= origin/main

## check-capture-leak: Refuse a change carrying a token from the gnmic capture in CAPTURE (prints file and line, never the token)
check-capture-leak: check-go
	@test -n "$(CAPTURE)" || { echo "usage: make check-capture-leak CAPTURE=<dir> [LEAK_BASE=origin/main] [LEAK_ALLOW=<file>]"; exit 2; }
	cd $(GO_DIR) && go run ./cmd/gnmi-shape leak -capture "$(CAPTURE)" -repo .. -base "$(LEAK_BASE)" $(if $(LEAK_ALLOW),-allow "$(LEAK_ALLOW)")

## version: Print the resolved version string (useful for CI diagnostics)
version:
	@echo $(APP_VERSION)

## tidy: Sync go.mod and go.sum
tidy: check-go
	cd $(GO_DIR) && go mod tidy

## check-tidy: Verify go.mod and go.sum are up to date (fails if tidy would change them)
check-tidy: check-go
	cd $(GO_DIR) && go mod tidy
	git diff --exit-code $(GO_DIR)/go.mod $(GO_DIR)/go.sum || { \
	  echo "go.mod or go.sum is out of date — run 'make tidy' and commit the result."; \
	  exit 1; \
	}

## dist: Build the simulator, nl6-reconcile and nl6-e2e release binaries into dist/
# The simulator ships for linux amd64/arm64, nl6-reconcile for
# linux/darwin/windows × amd64/arm64, and nl6-e2e for linux/darwin ×
# amd64/arm64.
dist: check-go
	mkdir -p dist
	# Apache 2.0 section 4: the release carries the license and NOTICE next to
	# the bare binaries, which cannot hold them. NOTICE names AUTHORS.md.
	cp LICENSE NOTICE AUTHORS.md dist/
	cd $(GO_DIR) && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o ../dist/$(BINARY)-linux-amd64 ./nl6
	cd $(GO_DIR) && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o ../dist/$(BINARY)-linux-arm64 ./nl6
	# nl6-reconcile is pure Go (no TUN/netns/root) and runs where the operator
	# diffs — laptop, CI, monitor host — so ship it for every OS/arch, unlike
	# the Linux-only simulator.
	@for os in linux darwin windows; do \
	  for arch in amd64 arm64; do \
	    ext=""; [ "$$os" = "windows" ] && ext=".exe"; \
	    echo "dist: nl6-reconcile-$$os-$$arch$$ext"; \
	    ( cd $(GO_DIR) && CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o ../dist/nl6-reconcile-$$os-$$arch$$ext ./cmd/nl6-reconcile ) || exit 1; \
	  done; \
	done
	# nl6-e2e runs where the team's commands run (laptop, CI runner), so it
	# ships for Linux and macOS. No Windows binary: a run step executes
	# through sh -c, and the process-group handling is Unix-only.
	@for os in linux darwin; do \
	  for arch in amd64 arm64; do \
	    echo "dist: nl6-e2e-$$os-$$arch"; \
	    ( cd $(GO_DIR) && CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o ../dist/nl6-e2e-$$os-$$arch ./cmd/nl6-e2e ) || exit 1; \
	  done; \
	done

# Native OS packages (.deb + .rpm) are built with nfpm from a single spec at
# deploy/packages/nfpm.yaml. Pinned so local and CI builds match; not tracked
# by Dependabot's `go install` blind spot.
NFPM_VERSION ?= v2.43.0
PKG_DIR      := deploy/packages
# nfpm/rpm versions must not carry a leading `v`. APP_VERSION is already
# validated against [A-Za-z0-9._+-]+ above.
PKG_VERSION  := $(patsubst v%,%,$(APP_VERSION))

## packages: Build .deb and .rpm packages (amd64 + arm64) into dist/ via nfpm
packages: dist
	GOBIN=$(GOBIN_DIR) go install github.com/goreleaser/nfpm/v2/cmd/nfpm@$(NFPM_VERSION)
	@for arch in amd64 arm64; do \
	  cp dist/$(BINARY)-linux-$$arch dist/nl6-pkgstage; \
	  for fmt in deb rpm; do \
	    echo "nfpm: nl6 $(PKG_VERSION) $$arch ($$fmt)"; \
	    VERSION=$(PKG_VERSION) ARCH=$$arch $(GOBIN_DIR)/nfpm package \
	      -f $(PKG_DIR)/nfpm.yaml -p $$fmt -t dist/ || exit 1; \
	  done; \
	done; \
	rm -f dist/nl6-pkgstage

# Distro images exercised by `make smoke`. Override to trim/extend the matrix.
SMOKE_DEB_IMAGES ?= debian:13 ubuntu:24.04 ubuntu:26.04
# quay.io/centos/centos:stream10 is removed on purpose (nl6#610). On 2026-09-02
# the CentOS Stream 10 tags were republished broken: the image's single "layer"
# is an OCI image layout (blobs/, index.json, oci-layout) rather than a root
# filesystem, so the container has no userland at all and `docker run` fails at
# init with `exec: "bash": executable file not found in $PATH`. Both stream10
# and stream10-minimal are affected and stream9 is not, which is what localises
# the fault to the upstream publish rather than to smoke-test.sh. Quay no
# longer serves the previous manifest, so there is no good digest to pin.
# EL10 coverage is unchanged: rockylinux:10 and almalinux:10 both remain.
# Restore the image once this prints ok:
#   docker run --rm quay.io/centos/centos:stream10 sh -c 'echo ok'
SMOKE_RPM_IMAGES ?= quay.io/rockylinux/rockylinux:10 almalinux:10

## smoke: Install the built packages in clean distro containers and assert (requires docker)
smoke: packages check-docker
	@case $$(uname -m) in \
	  aarch64|arm64) deb=$$(ls -t dist/*_arm64.deb | head -1); rpm=$$(ls -t dist/*.aarch64.rpm | head -1) ;; \
	  x86_64|amd64)  deb=$$(ls -t dist/*_amd64.deb | head -1); rpm=$$(ls -t dist/*.x86_64.rpm  | head -1) ;; \
	  *) echo "smoke: unsupported host arch $$(uname -m)"; exit 1 ;; \
	esac; \
	for img in $(SMOKE_DEB_IMAGES); do $(PKG_DIR)/smoke-test.sh "$$deb" "$$img" || exit 1; done; \
	for img in $(SMOKE_RPM_IMAGES); do $(PKG_DIR)/smoke-test.sh "$$rpm" "$$img" || exit 1; done

## set-nix-version: Write the release version (from APP_VERSION) into the Nix package
# Release helper so the Nix `version` is never hand-edited: it tracks the same
# APP_VERSION the deb/rpm/Docker artifacts use. Run before tagging, e.g.
#   make set-nix-version APP_VERSION=vX.Y.Z
# then commit the change. The `git describe` dev form (vX.Y.Z-N-gSHA) is
# rejected — pass an explicit release tag.
set-nix-version:
	@case '$(PKG_VERSION)' in \
	  *-[0-9]*-g[0-9a-f]*) \
	    echo "set-nix-version: APP_VERSION '$(APP_VERSION)' is a dev version ($(PKG_VERSION))."; \
	    echo "                 Pass an explicit release tag: make set-nix-version APP_VERSION=vX.Y.Z"; \
	    exit 1 ;; \
	esac
	@sed -E 's/(version [?] )"[^"]*"/\1"$(PKG_VERSION)"/' $(PKG_DIR)/nix/package.nix > $(PKG_DIR)/nix/package.nix.tmp \
	  && mv $(PKG_DIR)/nix/package.nix.tmp $(PKG_DIR)/nix/package.nix
	@echo "set-nix-version: deploy/packages/nix/package.nix -> $(PKG_VERSION)"
	@grep -nE 'version [?] "' $(PKG_DIR)/nix/package.nix

## set-ansible-version: Write the release version (from APP_VERSION) into the Ansible collection
# Keeps galaxy.yml `version` and the role default `nl6_version` in lockstep with
# the nl6 release. Same input as set-nix-version:
#   make set-ansible-version APP_VERSION=vX.Y.Z
# then commit the change. Dev versions (vX.Y.Z-N-gSHA) are rejected.
set-ansible-version:
	@case '$(PKG_VERSION)' in \
	  *-[0-9]*-g[0-9a-f]*) \
	    echo "set-ansible-version: APP_VERSION '$(APP_VERSION)' is a dev version ($(PKG_VERSION))."; \
	    echo "                     Pass an explicit release tag: make set-ansible-version APP_VERSION=vX.Y.Z"; \
	    exit 1 ;; \
	esac
	@sed -E 's/^version:.*/version: $(PKG_VERSION)/' deploy/ansible/galaxy.yml > deploy/ansible/galaxy.yml.tmp \
	  && mv deploy/ansible/galaxy.yml.tmp deploy/ansible/galaxy.yml
	@sed -E 's/^nl6_version:.*/nl6_version: "$(PKG_VERSION)"/' deploy/ansible/roles/nl6/defaults/main.yml > deploy/ansible/roles/nl6/defaults/main.yml.tmp \
	  && mv deploy/ansible/roles/nl6/defaults/main.yml.tmp deploy/ansible/roles/nl6/defaults/main.yml
	@echo "set-ansible-version: galaxy.yml and nl6_version -> $(PKG_VERSION)"

## nix-vendor-hash: Print the correct buildGoModule vendorHash for package.nix
# Required after ANY go.mod/go.sum change (Dependabot bumps included) — a
# stale vendorHash makes the Nix build substitute the previous cached vendor
# tree and fail with "inconsistent vendoring". Runs Nix inside Docker, so no
# local Nix install is needed. The fake-hash substitution runs on the host
# into a mktemp file bind-mounted over package.nix (nixos/nix:latest ships no
# sed in PATH, and the real work tree is never modified either way). Copy the
# printed "got:" value into `vendorHash` in deploy/packages/nix/package.nix.
nix-vendor-hash: check-docker
	@echo "nix-vendor-hash: probing (builds the Go vendor set once; a few minutes)..."
	@tmp=$$(mktemp); \
	sed 's|vendorHash = ".*"|vendorHash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="|' \
	  $(PKG_DIR)/nix/package.nix > $$tmp; \
	out=$$(docker run --rm -v "$(CURDIR)":/repo:ro \
	  -v "$$tmp":/repo/deploy/packages/nix/package.nix:ro nixos/nix:latest sh -c "\
	  cp -r /repo /src && \
	  nix --extra-experimental-features 'nix-command flakes' build 'path:/src?dir=deploy/packages/nix#nl6' --no-link 2>&1"); \
	rm -f $$tmp; \
	echo "$$out" | grep -E 'specified:|got:' || { echo "$$out" | tail -20; exit 1; }
	@echo "nix-vendor-hash: copy the 'got:' value into vendorHash in $(PKG_DIR)/nix/package.nix"

## sbom-curate: Fill the product-SBOM licenses no module cache can resolve (SBOM=<path>)
# The main module, stdlib, and the scanned binary's file-root package are not
# downloadable modules, so syft can never resolve them; the script fills their
# declared/concluded licenses and fails if any target is absent. It curates
# <product>.sbom.spdx.json scanned from dist/<product>-linux-amd64. Runs in
# release.yml between SBOM generation and the blitsbom render, so the HTML
# reflects the curated document.
sbom-curate: check-node-runtime
	$(NODE) scripts/curate-product-sbom.mjs $(SBOM)

## check-sbom-coverage: Assert nl6-reconcile links no module the nl6 binary doesn't
# The release SBOM is derived from the nl6 binary alone (amd64/arm64 sets are
# identical). reconcile ships in the same release, so its third-party module
# set must stay a subset of nl6's or the SBOM under-reports what ships. Runs
# in release.yml before the SBOM step. nl6-e2e is not checked here: it links
# gopkg.in/yaml.v3, which nl6 does not, so it ships with an SBOM of its own.
check-sbom-coverage: check-go
	@set -e; cd $(GO_DIR); \
	tmp_nl6=$$(mktemp); tmp_rec=$$(mktemp); \
	trap 'rm -f "$$tmp_nl6" "$$tmp_rec"' EXIT; \
	go list -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}}{{end}}' ./nl6 | sort -u > "$$tmp_nl6"; \
	go list -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}}{{end}}' ./cmd/nl6-reconcile | sort -u > "$$tmp_rec"; \
	[ -s "$$tmp_nl6" ] || { echo "check-sbom-coverage: go list produced no modules for ./nl6 - the check cannot have run"; exit 1; }; \
	extra=$$(comm -13 "$$tmp_nl6" "$$tmp_rec"); \
	if [ -n "$$extra" ]; then \
	  echo "check-sbom-coverage: nl6-reconcile links modules absent from the nl6 binary,"; \
	  echo "so the binary-derived release SBOM would under-report what ships:"; \
	  echo "$$extra"; \
	  echo "Extend the SBOM strategy (per-binary SBOMs) before adding such a dependency."; \
	  exit 1; \
	fi; \
	echo "check-sbom-coverage: reconcile module set is a subset of the nl6 binary set"

## check-ansible: Lint the labmonkeys.nl6 Ansible collection (ansible-lint in a pinned venv)
ANSIBLE_VENV := build/ansible-venv
ANSIBLE_PYTHON ?= python3

$(ANSIBLE_VENV)/.stamp: deploy/ansible/requirements-dev.txt
	$(ANSIBLE_PYTHON) -m venv $(ANSIBLE_VENV)
	$(ANSIBLE_VENV)/bin/pip install --quiet -r deploy/ansible/requirements-dev.txt
	touch $@

check-ansible: $(ANSIBLE_VENV)/.stamp check-ansible-version
	cd deploy/ansible && ../../$(ANSIBLE_VENV)/bin/ansible-lint
	bash deploy/ansible/tests/check-role.sh

## check-ansible-version: Assert galaxy.yml and nl6_version agree (CHECK_RELEASE=1 also checks APP_VERSION)
check-ansible-version:
	bash deploy/ansible/tests/check-version.sh

## check-guard-file: Assert nl6#577's anti-test-deletion guard still exists
# go/nl6/test_inventory_test.go carries the test-count floor, the load-bearing
# guard manifest and the build-constraint census. It is the only thing that
# notices when a test disappears, and deleting the FILE removes all three plus
# its own four tests, with nothing left in the package to fail. That is nl6#577's
# asymmetry one level up, so the anchor has to sit outside the package.
#
# The Makefile was chosen over a CI-only grep because CI invokes Makefile targets
# here, so this runs identically on a laptop; and over CODEOWNERS because that
# asks a human to notice rather than failing. It runs on every platform, which
# matters: `make test` skips the Go suite entirely off Linux.
check-guard-file:
	@f=$(GO_DIR)/nl6/test_inventory_test.go; \
	if [ ! -f "$$f" ]; then \
	  echo "check-guard-file: $$f is gone."; \
	  echo "  It is nl6#577's guard against silent test loss: the count floor, the"; \
	  echo "  load-bearing guard manifest and the build-constraint census. Deleting it"; \
	  echo "  removes every signal that a test has disappeared, and nothing inside the"; \
	  echo "  package can notice, which is why this check lives here. Restore it, or"; \
	  echo "  remove this target in the same commit and say what replaces it."; \
	  exit 1; \
	fi; \
	missing=""; \
	for t in TestPackageTestInventoryHasNotShrunk TestLoadBearingGuardsArePresent \
	         TestBuildConstrainedTestFilesAreTheCommittedSet TestGuardManifestIsCurated; do \
	  grep -q "^func $$t(" "$$f" || missing="$$missing $$t"; \
	done; \
	if [ -n "$$missing" ]; then \
	  echo "check-guard-file: $$f exists but no longer declares:$$missing"; \
	  echo "  The file's own guards are as deletable as the ones they protect."; \
	  exit 1; \
	fi; \
	echo "check-guard-file: nl6#577 guard present with all four checks"

## test: Run the web JS unit tests and the fleet.sh import test (all platforms) + Go tests (nl6 package requires Linux)
test: check-go check-guard-file check-headers marketplace-check test-web test-fleet test-setup-e2e
ifneq ($(UNAME_S),Linux)
	@echo "Note: 'make test' runs Go tests on Linux only (CI parity). The suite"
	@echo "      itself passes on $(UNAME_S) — run 'cd $(GO_DIR) && go test ./...'"
	@echo "      directly; only the TUN/netns runtime paths are Linux-only."
	@echo "      (Web tests ran above.)"
else
	cd $(GO_DIR) && go test ./...
endif

## test-race: Run the Go tests under the race detector (Linux; CI gate — see gates.yml)
test-race: check-go check-guard-file
ifneq ($(UNAME_S),Linux)
	@echo "Note: 'make test-race' runs on Linux only (CI parity). The suite"
	@echo "      itself passes on $(UNAME_S) — run 'cd $(GO_DIR) && go test -race ./...'"
	@echo "      directly."
else
	cd $(GO_DIR) && go test -race ./...
endif

## test-interop: Exchange SNMPv3 with net-snmp (needs snmpget AND snmptrapd on PATH)
##
## THE ONLY CHECK THAT IS NOT nl6 READING ITS OWN OUTPUT. Every other SNMPv3
## test in the package parses nl6's bytes with nl6's parser, so a shared
## misunderstanding of RFC 3414 passes all of them — which is exactly how a v3
## stack that computed no digest stayed green for years (nl6#624/#625).
## net-snmp derives its own key, verifies our digest and builds its own IV.
##
## BOTH DIRECTIONS. snmpget POLLS nl6 (nl6#624); snmptrapd RECEIVES nl6's
## SNMPv3 notifications (nl6#98), which snmpget structurally cannot check —
## nothing polls a trap. On Debian and Ubuntu snmptrapd is in its OWN package,
## not in `snmp`, so both are named below; a missing snmptrapd FAILS the test
## rather than skipping it, because a silent skip is coverage that asserts
## nothing.
##
## Sibling: test-interop-pyroscope does the same for continuous profiling
## against real Pyroscope + Alloy containers (nl6#635).
test-interop: check-go
	@command -v snmpget >/dev/null 2>&1 || { \
	  echo "snmpget not found. Install net-snmp:"; \
	  echo "  Debian/Ubuntu: sudo apt-get install -y snmp"; \
	  echo "  macOS:         it ships with the system, or 'brew install net-snmp'"; \
	  exit 1; }
	@command -v snmptrapd >/dev/null 2>&1 || { \
	  echo "snmptrapd not found. It is a SEPARATE package from snmpget:"; \
	  echo "  Debian/Ubuntu: sudo apt-get install -y snmptrapd"; \
	  echo "  macOS:         it ships with the system, or 'brew install net-snmp'"; \
	  exit 1; }
	@command -v snmpset >/dev/null 2>&1 || { \
	  echo "snmpset not found. It ships with snmpget (net-snmp):"; \
	  echo "  Debian/Ubuntu: sudo apt-get install -y snmp"; \
	  echo "  macOS:         it ships with the system, or 'brew install net-snmp'"; \
	  exit 1; }
	@snmpget --version 2>&1 | head -1
	@snmptrapd --version 2>&1 | head -2 | tail -1
	cd $(GO_DIR) && NL6_SNMP_INTEROP=1 go test ./nl6/ \
	    -run 'TestUSMInterop|TestSNMPv3TrapInterop|TestSNMPSetInterop|TestEntityRootInterop' -count=1 -v
	@echo "  (TestSNMPSetInteropWriteCommunity and ...MinimumSecurityLevel are the nl6#690"
	@echo "   write-admission rows; the TestSNMPSetInterop prefix above already selects them)"

## test-interop-pyroscope: Push to and be scraped by REAL Pyroscope + Alloy containers (needs docker)
##
## The profiling sibling of test-interop (nl6#635): every other profiling test
## reads nl6's handlers with nl6's client, so a push that Pyroscope silently
## rejects, or a scrape path Alloy's default block does not ask for, passes
## them all. This starts grafana/pyroscope and grafana/alloy on the HOST
## network (the Alloy config targets 127.0.0.1:18080, where the test serves
## nl6's router), waits for Pyroscope's /ready (Pyroscope 2 holds it at 503
## for ~60 s after start), runs the three-row test, and tears both down in a
## trap. FAILS rather than skips when docker is missing. --network host needs
## Linux (the CI runner) or a Docker Desktop / OrbStack with host networking
## enabled; without it Alloy cannot reach the test's 127.0.0.1:18080 listener.
## The image pins are READ FROM examples/pyroscope/compose.yml, the single
## source Dependabot bumps (its docker-compose parser needs the literal
## `image:` form, so the compose file must not use an env default there).
PYROSCOPE_IMAGE = $(shell sed -n 's/^ *image: *\(grafana\/pyroscope:[^ ]*\).*/\1/p' examples/pyroscope/compose.yml)
ALLOY_IMAGE     = $(shell sed -n 's/^ *image: *\(grafana\/alloy:[^ ]*\).*/\1/p' examples/pyroscope/compose.yml)
test-interop-pyroscope: check-go check-docker
	@command -v curl >/dev/null 2>&1 || { echo "curl not found; it polls Pyroscope's /ready"; exit 1; }
	@[ -n "$(PYROSCOPE_IMAGE)" ] && [ -n "$(ALLOY_IMAGE)" ] || { echo "could not read the image pins from examples/pyroscope/compose.yml"; exit 1; }
	@echo "images: $(PYROSCOPE_IMAGE) $(ALLOY_IMAGE)"
	@set -e; \
	dump() { for c in nl6-interop-pyroscope nl6-interop-alloy; do echo "=== docker logs $$c (tail)"; docker logs "$$c" 2>&1 | tail -40 || true; done; }; \
	cleanup() { docker rm -f nl6-interop-pyroscope nl6-interop-alloy >/dev/null 2>&1 || true; }; \
	fail() { echo "$$1"; dump; exit 1; }; \
	trap cleanup EXIT; cleanup; \
	docker run -d --name nl6-interop-pyroscope --network host $(PYROSCOPE_IMAGE) >/dev/null; \
	sleep 1; [ "$$(docker inspect -f '{{.State.Running}}' nl6-interop-pyroscope 2>/dev/null)" = true ] || fail "Pyroscope container is not running"; \
	echo "waiting for Pyroscope /ready ..."; \
	for i in $$(seq 1 180); do \
	  curl -sf http://127.0.0.1:4040/ready >/dev/null 2>&1 && break; \
	  [ $$i -eq 180 ] && fail "Pyroscope did not become ready"; \
	  sleep 1; \
	done; \
	docker run -d --name nl6-interop-alloy --network host \
	  -v "$(CURDIR)/examples/pyroscope/alloy-scrape.alloy:/etc/alloy/config.alloy:ro" \
	  $(ALLOY_IMAGE) run --server.http.listen-addr=127.0.0.1:12345 /etc/alloy/config.alloy >/dev/null; \
	sleep 2; [ "$$(docker inspect -f '{{.State.Running}}' nl6-interop-alloy 2>/dev/null)" = true ] || fail "Alloy container is not running"; \
	( cd $(GO_DIR) && NL6_PYROSCOPE_INTEROP=1 go test ./nl6/ -run 'TestPyroscopeInterop' -count=1 -v -timeout 10m ) || fail "interop test failed"

## test-interop-ipfix: Decode nl6's IPFIX / NBAR2 export with a REAL IPFIXcol2 container (needs docker)
##
## The flow sibling of test-interop (nl6 NBAR2 Plan C): every other IPFIX/AVC
## test in the package decodes nl6's bytes with nl6's own decoder, so a shared
## misreading of RFC 7011 section 7 or of Cisco's PEN 9 element numbers passes
## all of them. This builds examples/ipfixcol2/Dockerfile (Debian forky's
## ipfixcol2 package with libfds's OWN cisco.xml; Ubuntu 24.04, the CI runner,
## does not package it), starts it on the HOST network (UDP 127.0.0.1:4739 in,
## NDJSON to the test's TCP listener on 127.0.0.1:14739 out), runs the two
## interop tests, and tears it down in a trap. FAILS rather than skips when
## docker is missing. --network host needs Linux (the CI runner) or a Docker
## Desktop / OrbStack with host networking enabled.
IPFIXCOL2_IMAGE = nl6-interop-ipfixcol2:local
test-interop-ipfix: check-go check-docker
	@set -e; \
	dump() { echo "=== docker logs nl6-interop-ipfixcol2 (tail)"; docker logs nl6-interop-ipfixcol2 2>&1 | tail -40 || true; }; \
	cleanup() { docker rm -f nl6-interop-ipfixcol2 >/dev/null 2>&1 || true; }; \
	fail() { echo "$$1"; dump; exit 1; }; \
	trap cleanup EXIT; cleanup; \
	docker build -q -t $(IPFIXCOL2_IMAGE) examples/ipfixcol2 >/dev/null || fail "could not build the IPFIXcol2 image from examples/ipfixcol2/Dockerfile"; \
	docker run -d --name nl6-interop-ipfixcol2 --network host $(IPFIXCOL2_IMAGE) >/dev/null; \
	sleep 2; [ "$$(docker inspect -f '{{.State.Running}}' nl6-interop-ipfixcol2 2>/dev/null)" = true ] || fail "IPFIXcol2 container is not running"; \
	docker exec nl6-interop-ipfixcol2 ipfixcol2 -V 2>&1 | head -1; \
	( cd $(GO_DIR) && NL6_IPFIX_INTEROP=1 go test ./nl6/ -run 'TestIPFIXInterop' -count=1 -v -timeout 10m ) || fail "interop test failed"

## test-interop-yangpush: Receive nl6's YANG-Push over UDP-notif with a REAL NetCalyx v0.4.0 collector (needs Linux, docker, sudo, ssh-keygen)
##
## The YANG-Push sibling of test-interop-ipfix: every other yangpush test
## decodes nl6's bytes with nl6's own code, so a shared misreading of
## draft-ietf-netconf-udp-notif, RFC 8641 or the VRP envelope passes all of
## them. This builds NetCalyx from
## its release .deb (examples/netcalyx/), starts it and Redpanda on the HOST
## network, generates a throwaway SSH key and starts nl6 with
## -netconf-enable -netconf-authorized-keys so NetCalyx can log in as simadmin
## and fetch each device's YANG library. The test then creates three
## huawei_ne8000 and three 6wind_vrouter devices with a yang_push block,
## waits 150 s, and checks
## NetCalyx's log, the Kafka JSON output, the segment counters and a
## subscription 11 message for an interface taken down. Everything is torn down
## in a trap. FAILS rather than skips when docker is missing. Needs a Linux host:
## nl6 devices need TUN and a network namespace, and the host-side veth address
## 10.254.0.1 is the collector address the devices send to.
YANGPUSH_DIR = $(CURDIR)/examples/netcalyx
test-interop-yangpush: check-go check-docker build
	@command -v ssh-keygen >/dev/null 2>&1 || { echo "ssh-keygen not found"; exit 1; }
	@[ "$$(uname -s)" = Linux ] || { echo "test-interop-yangpush needs a Linux host (nl6 devices need TUN and netns)"; exit 1; }
	@set -e; \
	keys=$$(mktemp -d); nl6log=$$(mktemp); nl6pid=; \
	dump() { echo "=== docker logs nl6-yangpush-netcalyx (tail)"; docker logs nl6-yangpush-netcalyx 2>&1 | tail -60 || true; echo "=== nl6 log (tail)"; tail -40 "$$nl6log" || true; }; \
	cleanup() { if [ -n "$$nl6pid" ]; then sudo kill "$$nl6pid" >/dev/null 2>&1 || true; fi; \
	  NL6_YANGPUSH_KEYDIR="$$keys" docker compose -f $(YANGPUSH_DIR)/compose.yml down -v >/dev/null 2>&1 || true; \
	  rm -f "$$keys"/id_ed25519 "$$keys"/id_ed25519.pub "$$keys"/authorized_keys "$$keys"/pid "$$nl6log"; rmdir "$$keys" 2>/dev/null || true; }; \
	fail() { echo "$$1"; dump; exit 1; }; \
	trap cleanup EXIT; \
	ssh-keygen -q -t ed25519 -N '' -C nl6-yangpush-interop -f "$$keys/id_ed25519"; \
	cp "$$keys/id_ed25519.pub" "$$keys/authorized_keys"; \
	export NL6_YANGPUSH_KEYDIR="$$keys"; \
	docker compose -f $(YANGPUSH_DIR)/compose.yml up -d --build || fail "could not start the NetCalyx stack"; \
	echo "waiting for Redpanda ..."; \
	for i in $$(seq 1 90); do \
	  docker exec nl6-yangpush-redpanda rpk cluster health >/dev/null 2>&1 && break; \
	  [ $$i -eq 90 ] && fail "Redpanda did not become ready"; \
	  sleep 1; \
	done; \
	docker exec nl6-yangpush-redpanda rpk topic create telemetry-message-json >/dev/null 2>&1 || true; \
	( cd $(BUILD_DIR) || exit 1; sudo ./$(BINARY) -port 18080 -netconf-enable -netconf-authorized-keys "$$keys/authorized_keys" >"$$nl6log" 2>&1 & echo $$! >"$$keys/pid" ); \
	nl6pid=$$(cat "$$keys/pid"); \
	for i in $$(seq 1 60); do \
	  curl -sf http://127.0.0.1:18080/api/v1/version >/dev/null 2>&1 && break; \
	  [ $$i -eq 60 ] && fail "nl6 did not start"; \
	  sleep 1; \
	done; \
	( cd $(GO_DIR) && NL6_YANGPUSH_INTEROP=1 NL6_YANGPUSH_API=http://127.0.0.1:18080 NL6_YANGPUSH_COLLECTOR=10.254.0.1:10000 \
	  go test ./nl6/ -run 'TestYangPushInterop' -count=1 -v -timeout 15m ) || fail "interop test failed"

## test-interop-netconf: Diff nl6's NETCONF (IOS XE dialect) against a REAL IOS XE device (needs uv and a reference device)
##
## The NETCONF sibling of test-interop: every other NETCONF test reads nl6's
## bytes with nl6's own client, so a shared misreading of the IOS XE draft
## dialect passes all of them. scripts/netconf-probe.py (paramiko via uv)
## sends the same requests and interface toggles to an in-process
## cisco_catalyst_9500 and to the reference device, and the test diffs the
## normalised replies and notifications. Needs NL6_NETCONF_REF (host),
## NL6_NETCONF_REF_PASSWORD, NL6_NETCONF_REF_PVE (ssh target of the Proxmox
## host), NL6_NETCONF_REF_VMID and NL6_NETCONF_REF_NIC (the qm --net1 spec);
## NL6_NETCONF_REF_USER defaults to admin. There are no lab defaults: the
## test skips when one is unset. It toggles the reference's carrier over ssh
## to the Proxmox host and its admin state over NETCONF. It restores both on
## a normal exit and on a test failure, but not on a -timeout or Ctrl-C.
test-interop-netconf: check-go
	@command -v uv >/dev/null 2>&1 || { \
	  echo "uv not found. It runs scripts/netconf-probe.py with ncclient (paramiko):"; \
	  echo "  https://docs.astral.sh/uv/getting-started/installation/"; \
	  exit 1; }
	cd $(GO_DIR) && NL6_NETCONF_INTEROP=1 go test ./nl6/ -run 'TestNetconfInteropAgainstReference' -count=1 -v -timeout 15m

## test-interop-netconf-junos: Diff nl6's NETCONF (Junos dialect, TLS and SSH) against a REAL Junos device (needs a reference device)
##
## The Junos sibling of test-interop-netconf. One Go client drives an
## in-process juniper_mx10004 and the reference over mutual TLS and over the
## SSH netconf subsystem: the hello, the Junos RPC table, close-session and a
## create-subscription across one disable and one enable of an interface.
## The test diffs the normalised streams. Needs NL6_NETCONF_JUNOS_REF and
## NL6_NETCONF_JUNOS_REF_SSH (host:port of TLS and SSH NETCONF),
## NL6_NETCONF_JUNOS_CLI, NL6_NETCONF_JUNOS_CLI_USER and
## NL6_NETCONF_JUNOS_CLI_PASSWORD (the CLI over SSH, also the NETCONF SSH
## login), NL6_NETCONF_JUNOS_CLIENT_CERT, NL6_NETCONF_JUNOS_CLIENT_KEY and
## NL6_NETCONF_JUNOS_CA (the TLS client identity, given to nl6 too) and
## NL6_NETCONF_JUNOS_REF_IF (the interface to flap). There are no lab
## defaults: the test skips when one is unset. It enables the interface
## again on a normal exit and on a test failure, but not on a -timeout or
## Ctrl-C.
test-interop-netconf-junos: check-go
	cd $(GO_DIR) && NL6_NETCONF_JUNOS_INTEROP=1 go test ./nl6/ -run 'TestNetconfJunosInteropAgainstReference' -count=1 -v -timeout 15m

## test-interop-netconf-junos-callhome: Diff nl6's NETCONF call home (SSH, Junos outbound-ssh) against a REAL Junos device
##
## Runs test-interop-netconf-junos over the call-home transport only. Needs
## the test-interop-netconf-junos variables plus
## NL6_NETCONF_JUNOS_CALLHOME_LISTEN, the host:port the reference's
## `outbound-ssh client ... services netconf` dials. The test listens there,
## so run it on a host the reference can reach. It compares the preamble
## before the SSH banner and checks that both sides dial within one 15 s
## cycle of the listener opening.
test-interop-netconf-junos-callhome: check-go
	cd $(GO_DIR) && NL6_NETCONF_JUNOS_INTEROP=1 NL6_NETCONF_JUNOS_TRANSPORTS=callhome go test ./nl6/ -run 'TestNetconfJunosInteropAgainstReference' -count=1 -v -timeout 15m

## test-fleet: Run scripts/fleet.sh import against a local stub server (needs sh, curl, jq)
test-fleet: check-node-runtime
	@for tool in sh curl jq; do command -v $$tool >/dev/null 2>&1 || { echo "Error: $$tool not found (test-fleet runs scripts/fleet.sh, which needs sh, curl and jq)"; exit 1; }; done
	$(NODE) scripts/fleet.test.mjs

## test-setup-e2e: Run the setup-nl6-e2e install script against stub tools (no network; needs sh)
test-setup-e2e:
	sh scripts/setup-nl6-e2e.test.sh

## marketplace-check: Fail if action.yml or the usage examples would break the GitHub Marketplace listing
marketplace-check: check-node-runtime
	$(NODE) scripts/check-marketplace.test.mjs
	$(NODE) scripts/check-marketplace.mjs

## check-headers: Fail on a source file without an allowed copyright and license header
## Runs everywhere, like check-guard-file, because `make test` skips the Go suite off Linux.
## The allowed forms are in the "Source file headers" section of CLAUDE.md.
check-headers: check-node-runtime
	$(NODE) scripts/check-headers.test.mjs
	$(NODE) scripts/check-headers.mjs

## test-web: Run the framework-free web unit tests (pure JS, runs on any platform)
test-web: check-node-runtime
	cd $(WEB_DIR) && for t in *.test.js; do \
	  echo "node $$t"; $(NODE) "$$t" || exit 1; \
	done

## bench-baseline: Capture the scenario fire-path benchmark (10 runs) for the benchstat baseline
## Output is committed as go/nl6/testdata/scenario-bench-baseline.txt — capture on the CI
## runner class (workflow: bench-baseline.yml), never on a laptop; benchstat comparisons
## must use the same runner class (scenario PR0 / NFR-P1).
bench-baseline: check-go
	cd $(GO_DIR) && go test ./nl6/ -bench=BenchmarkSyslogExporterFire -benchmem -count=10 -run='^$$' -timeout=20m

## run: Build and run the simulator (Linux only — requires root for TUN interfaces)
run: check-linux build
	cd $(BUILD_DIR) && sudo ./$(BINARY)

# ---------------------------------------------------------------------------
# Code quality tooling
# ---------------------------------------------------------------------------

# Tool versions are pinned here so local developers and CI run the same
# binaries. Bump in lockstep across all environments; Dependabot does not
# track these `go install` versions today.
#
# gosec is the exception: it is pinned in tools/gosec/go.mod, which Dependabot
# does track. Every gosec release up to v2.29.0 bundles golang.org/x/tools
# v0.49.0, which cannot read the export data Go 1.27.2 writes ("export data
# version 5 is greater than maximum supported version 4"), so the module forces
# x/tools v0.50.0 or later (v0.53.0 today). Once a gosec release requires
# x/tools >= v0.50.0 on its own, this can go back to a plain
# `go install ...@version`.
GOLANGCI_LINT_VERSION ?= v2.14.0
GOVULNCHECK_VERSION   ?= v1.7.0
GOIMPORTS_VERSION     ?= v0.45.0

GOBIN_DIR := $(shell go env GOPATH)/bin

## tools-quality: Install pinned code-quality tools (golangci-lint, govulncheck, gosec, goimports)
tools-quality: check-go
	GOBIN=$(GOBIN_DIR) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	GOBIN=$(GOBIN_DIR) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	cd tools/gosec && GOBIN=$(GOBIN_DIR) go install github.com/securego/gosec/v2/cmd/gosec
	GOBIN=$(GOBIN_DIR) go install golang.org/x/tools/cmd/goimports@$(GOIMPORTS_VERSION)

## fmt-check: Verify Go sources are gofmt- and goimports-clean
fmt-check: check-go
	@unformatted=$$(cd $(GO_DIR) && gofmt -l .); \
	if [ -n "$$unformatted" ]; then \
	  echo "The following files need 'gofmt -w':"; \
	  echo "$$unformatted"; \
	  exit 1; \
	fi
	@unimported=$$(cd $(GO_DIR) && $(GOBIN_DIR)/goimports -l .); \
	if [ -n "$$unimported" ]; then \
	  echo "The following files need 'goimports -w':"; \
	  echo "$$unimported"; \
	  exit 1; \
	fi

## lint: Run golangci-lint over the Go module
# The simulator is Linux-only (TUN/netns syscalls), and much of the package —
# including whole test files — sits behind `//go:build linux`. Linting with the
# host's own GOOS therefore analyses a DIFFERENT build than CI does, and reports
# findings CI will never see: code reachable only from a linux-tagged test reads
# as `unused` on macOS. Pin GOOS so a local run and CI agree by construction.
# CGO_ENABLED=0 is required to cross-analyse (cgo preprocessing cannot target
# linux from a darwin toolchain).
#
# Every static analyser here shares it, not just the linter. gosec and
# govulncheck are reachability-based: analysing the host build silently narrows
# what they inspect rather than reporting a false finding, so the failure mode is
# a MISSED vulnerability, not a noisy one. Measured on a darwin host, gosec saw
# 39,054 lines against 40,082 under GOOS=linux — 1,028 lines of Linux-only code
# were never scanned. Both were clean, so nothing was actually missed; the
# exposure was.
ANALYSIS_ENV := CGO_ENABLED=0 GOOS=linux

lint: check-go
	@cd $(GO_DIR) && $(ANALYSIS_ENV) $(GOBIN_DIR)/golangci-lint run ./... || { \
		status=$$?; \
		echo ""; \
		echo "lint failed — retrying once with a clean analysis cache."; \
		echo "A stale golangci-lint cache can report findings that do not exist"; \
		echo "(observed: ~100 phantom SA5011s on an otherwise clean tree)."; \
		$(GOBIN_DIR)/golangci-lint cache clean; \
		$(ANALYSIS_ENV) $(GOBIN_DIR)/golangci-lint run ./...; \
	}

## vuln: Run govulncheck against the Go module
vuln: check-go
	cd $(GO_DIR) && $(ANALYSIS_ENV) $(GOBIN_DIR)/govulncheck ./...

## sec: Run gosec static security analysis over the Go module
#
# Excluded rules and rationale:
#   G104 — duplicates golangci-lint errcheck; configured there.
#   G115 — integer overflow conversions: high false-positive rate on
#          SNMP/gNMI protocol encoding paths that already validate
#          ranges.
#   G404 — math/rand is intentional for non-crypto simulator paths
#          (flap timing, scenario jitter). crypto/rand is used where
#          it matters (SNMPv3 IV, TLS cert gen).
#   G204 — `exec.Command` with variable args: invocations pass
#          operator-controlled (CLI/REST) values only. Subprocess
#          execution is an explicit design choice for namespace / TUN
#          management.
#   G304 — file paths into `resources/`: internal data files only.
#   G401/G405/G501/G502/G505 — DES/MD5/SHA1 are MANDATED by SNMPv3
#          (RFC 3414/3826) for privacy and authentication; refusing
#          them would break interoperability with every SNMPv3 mgr.
#   G103 — unsafe.Pointer usage for TUN ioctl is required by the
#          ifr struct layout.
#   G706 — log injection via taint analysis: REST handlers parse
#          `ip` through net.ParseIP and `ifIndex` as int before any
#          log call, so no untrusted control characters can reach
#          log.Printf. gosec's taint analyzer does not follow the
#          validation, producing false positives.
sec: check-go
	cd $(GO_DIR) && $(ANALYSIS_ENV) $(GOBIN_DIR)/gosec \
	  -exclude=G104,G115,G404,G204,G304,G401,G405,G501,G502,G505,G103,G706 \
	  ./...

# GitHub Actions linters. actionlint (static + shellcheck on run-blocks) via
# `go install`; zizmor (security auditor) via `pipx run` — both preinstalled on
# GitHub's ubuntu runners.
ACTIONLINT_VERSION ?= v1.7.12
ZIZMOR_VERSION     ?= 1.28.0

# dependabot-vendorhash.yml picks the Nix Cache check runs out of a head SHA
# by a literal name prefix, and that prefix is nix-cache.yml's job `name:`
# before matrix expansion. Nothing in either file references the other, so
# renaming the job would leave the sweep matching zero check runs. It would
# then treat "no build has reported" as "not green", rebuild every candidate,
# and push onto branches whose build was already fine, with no error anywhere.
# Cheap to assert, invisible otherwise.
CHECK_RUN_NAME ?= Build & push

## check-check-run-names: Assert nix-cache.yml's job name still matches what dependabot-vendorhash.yml filters on
check-check-run-names:
	@grep -qF 'name: $(CHECK_RUN_NAME) (' .github/workflows/nix-cache.yml || { \
	  echo "lint: nix-cache.yml no longer defines a job named '$(CHECK_RUN_NAME) (...)'."; \
	  echo "      dependabot-vendorhash.yml selects its check runs by that prefix; update both."; \
	  exit 1; }
	@grep -qF 'startswith("$(CHECK_RUN_NAME)")' .github/workflows/dependabot-vendorhash.yml || { \
	  echo "lint: dependabot-vendorhash.yml no longer filters check runs on '$(CHECK_RUN_NAME)'."; \
	  echo "      That prefix is nix-cache.yml's job name; update both."; \
	  exit 1; }

## lint-actions: Lint the GitHub Actions workflows (actionlint + zizmor)
lint-actions: check-go check-check-run-names
	GOBIN=$(GOBIN_DIR) go install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
	$(GOBIN_DIR)/actionlint
	pipx run zizmor==$(ZIZMOR_VERSION) --persona=regular --config .github/zizmor.yml .github/workflows/

## quality: Run all code-quality checks (fmt-check, lint, vuln, sec)
quality: fmt-check lint vuln sec

## docker-build: Build the simulator Docker image for the host platform
docker-build: check-docker
	docker build --build-arg APP_VERSION=$(APP_VERSION) -t $(SIM_IMAGE) .

## docker-push: Build and push a multi-platform image (linux/amd64 + linux/arm64)
docker-push: check-buildx
	docker buildx build \
	  --platform linux/amd64,linux/arm64 \
	  --build-arg APP_VERSION=$(APP_VERSION) \
	  --push \
	  $(addprefix -t ,$(DOCKER_TAGS)) \
	  .

## docker-up: Start the simulator with docker compose
docker-up: check-docker
	docker compose up --build

## docker-down: Stop and remove the simulator container
docker-down: check-docker
	docker compose down

## clean: Remove build artefacts (binary and dist/)
clean:
	rm -f $(BUILD_DIR)/$(BINARY)
	rm -rf dist/

## docs-install: Install the Docusaurus toolchain via npm ci
docs-install: check-node node_modules/.package-lock.json

# node_modules/.package-lock.json is created by `npm ci`/`npm install` and
# rewritten on every install. Using it as the make target for
# node_modules freshness means `docs-serve` / `docs-build` automatically
# re-install when package-lock.json changes, without forcing `npm ci` on
# every invocation. Contributors with a stale tree no longer silently
# run against old deps.
node_modules/.package-lock.json: package-lock.json | check-node
	$(NPM) ci

# The site serves the nl6-e2e expected-file schema at the URL its $id names.
# It is copied on every docs build into a git-ignored path, so the published
# file cannot drift from the one the runner embeds. Phony, so a stale copy is
# never kept. The 1 in the name is the schema's major version.
E2E_SCHEMA_SRC  := go/cmd/nl6-e2e/expected.schema.json
E2E_SCHEMA_SITE := static/schemas/e2e-expected-1.json
docs-e2e-schema:
	mkdir -p $(dir $(E2E_SCHEMA_SITE))
	cp $(E2E_SCHEMA_SRC) $(E2E_SCHEMA_SITE)

## docs-serve: Run docusaurus start (live-reload) on http://localhost:3000
docs-serve: node_modules/.package-lock.json docs-e2e-schema
	$(NPM) run start

## docs-check-orphans: Fail if a docs/ page is missing from sidebars.ts, lacks a description, or cites a tracker issue
docs-check-orphans: check-node
	node scripts/check-doc-orphans.mjs

## docs-build: Build the docs site (onBrokenLinks=throw; fails on type errors / broken links / warnings / orphaned pages / missing CSP / off-site resources / emoji doc cards / a landing page that disagrees with the docs)
docs-build: node_modules/.package-lock.json docs-typecheck docs-test docs-check-orphans docs-e2e-schema
	$(NPM) run build
	cmp $(E2E_SCHEMA_SRC) build/schemas/e2e-expected-1.json
	node scripts/check-csp.mjs build
	node scripts/check-doc-cards.mjs build
	node --disable-warning=MODULE_TYPELESS_PACKAGE_JSON scripts/check-landing.mjs build

## docs-typecheck: Type-check the docs site sources with tsc (fails on any type error)
docs-typecheck: node_modules/.package-lock.json
	$(NPM) run typecheck

## docs-test: Unit-test the docs site sources under node (no build needed)
docs-test: node_modules/.package-lock.json
	@node scripts/check-node-version.mjs
	node --disable-warning=MODULE_TYPELESS_PACKAGE_JSON scripts/doc-card-icon.test.mjs
	node scripts/check-csp.test.mjs

## docs-check-csp: Verify every built page carries an enforceable CSP (needs a build in build/)
docs-check-csp: check-node
	node scripts/check-csp.mjs build

## docs-audit-overrides: Report which package.json overrides still change resolution (report-only, needs network)
# Deliberately NOT part of the CI gates: the result depends on the npm registry
# rather than on the commit, so it can change without anyone touching the repo.
docs-audit-overrides: check-node
	node scripts/check-npm-overrides.mjs

## docs-audit-overrides-test: Unit-test the overrides audit key parsing (no network)
docs-audit-overrides-test: check-node
	node scripts/check-npm-overrides.test.mjs

## check-release-integrity: Reconcile version tags against published releases (read-only; --dry-run touches no issue)
check-release-integrity: check-node
	node scripts/check-release-integrity.mjs --dry-run

## check-release-integrity-test: Unit-test the reconciliation (no network)
check-release-integrity-test: check-node
	node scripts/check-release-integrity.test.mjs

## docs-clean: Remove built docs artefacts and installed Node dependencies
docs-clean:
	rm -rf build/ .docusaurus/ node_modules/ static/schemas/

## help: Show this help
help:
	@sed -n 's/^## //p' $(MAKEFILE_LIST) | column -t -s ':' | sed -e 's/^/ /'

# ---------------------------------------------------------------------------
# Dependency guards
# ---------------------------------------------------------------------------

check-go:
	@command -v go >/dev/null 2>&1 || { \
	  echo "Error: 'go' not found."; \
	  echo "       Install Go from https://golang.org/dl/ and ensure it is on your PATH."; \
	  exit 1; \
	}

check-docker:
	@command -v docker >/dev/null 2>&1 || { \
	  echo "Error: 'docker' not found."; \
	  echo "       Install Docker from https://docs.docker.com/get-docker/ and ensure it is on your PATH."; \
	  exit 1; \
	}
	@docker info >/dev/null 2>&1 || { \
	  echo "Error: Docker daemon is not running."; \
	  echo "       Start Docker Desktop (or the Docker service) and retry."; \
	  exit 1; \
	}

check-buildx: check-docker
	@docker buildx version >/dev/null 2>&1 || { \
	  echo "Error: 'docker buildx' not available."; \
	  echo "       Install Docker Desktop >= 2.1 or the buildx plugin."; \
	  exit 1; \
	}
	@# On Linux, multi-platform emulation requires binfmt_misc + QEMU.
	@# On macOS, Docker Desktop and Orbstack provide this natively — no check needed.
	@if [ "$(UNAME_S)" = "Linux" ]; then \
	  docker buildx ls | grep -q 'linux/arm64' || { \
	    echo "Error: active buildx builder does not support linux/arm64."; \
	    echo "       Run: docker run --privileged --rm tonistiigi/binfmt --install all"; \
	    echo "       Then: docker buildx create --use --name multiplatform"; \
	    exit 1; \
	  }; \
	fi

check-linux:
	@[ "$(UNAME_S)" = "Linux" ] || { \
	  echo "Error: 'make run' requires Linux."; \
	  echo "       The simulator uses TUN interfaces and network namespaces"; \
	  echo "       that are not available on $(UNAME_S)."; \
	  echo "       Run it inside a Linux container or VM instead."; \
	  exit 1; \
	}

check-node:
	@command -v $(NPM) >/dev/null 2>&1 || { \
	  echo "Error: '$(NPM)' not found."; \
	  echo "       Install Node 22 LTS (see .nvmrc) — e.g. 'nvm install && nvm use'"; \
	  echo "       or 'brew install node@22' / the installer at https://nodejs.org/."; \
	  exit 1; \
	}

check-node-runtime:
	@command -v $(NODE) >/dev/null 2>&1 || { \
	  echo "Error: '$(NODE)' not found."; \
	  echo "       Install Node 22 LTS (see .nvmrc) — e.g. 'nvm install && nvm use'"; \
	  echo "       or 'brew install node@22' / the installer at https://nodejs.org/."; \
	  exit 1; \
	}
