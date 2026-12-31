# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Python with uv. Interpreter pinned by .python-version, dependencies by uv.lock.
# ruff and pytest come from the dev dependency group. pip-audit comes from mise.
UV ?= uv
# Extra pip-audit flags, for a repository that must document an exception: PIP_AUDIT_FLAGS := --ignore-vuln <id> below the include line.
PIP_AUDIT_FLAGS ?=
CACHE_PATHS += ~/.cache/uv .venv
LOCKFILES += uv.lock

setup::
	$(UV) sync --locked

fmt::
	$(UV) run --locked ruff format .
	$(UV) run --locked ruff check --fix .

fmt-check::
	$(UV) run --locked ruff format --check .

lint::
	$(UV) run --locked ruff check .

test::
	@mkdir -p build/reports
	$(UV) run --locked pytest --junitxml=build/reports/junit.xml

# uv build writes a .gitignore into the output directory; checksums and the release upload must not see it.
build::
	$(UV) build --out-dir build && rm -f build/.gitignore

audit::
	@$(call require,pip-audit)
	@mkdir -p build
	$(UV) export --locked --format requirements-txt --no-emit-project -o build/requirements.txt
	pip-audit --disable-pip $(PIP_AUDIT_FLAGS) -r build/requirements.txt

release-build::
	$(UV) build --out-dir dist && rm -f dist/.gitignore
