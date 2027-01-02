# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Node with npm. Runtime pinned by .nvmrc, package manager by packageManager, deps by package-lock.json.
# The include delegates to package.json scripts: fmt, fmt:check, lint, test, build.
NPM ?= npm
CACHE_PATHS += ~/.npm
LOCKFILES += package-lock.json

setup::
	$(NPM) ci

# A fresh clone has no node_modules, so the script targets install from the lockfile first.
node_modules: package-lock.json
	$(NPM) ci
	@touch node_modules

fmt:: node_modules
	$(NPM) run fmt

fmt-check:: node_modules
	$(NPM) run fmt:check

lint:: node_modules
	$(NPM) run lint

test:: node_modules
	@mkdir -p build/reports
	$(NPM) test

build:: node_modules
	$(NPM) run build

audit::
	$(NPM) audit --audit-level=high

release-build::
	@mkdir -p dist
	$(NPM) pack --pack-destination dist
