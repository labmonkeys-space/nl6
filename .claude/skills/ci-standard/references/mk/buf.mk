# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Buf. Protobuf schemas linted, built, generated and checked for breaking changes with buf, pinned in mise.toml.
# Generated code under BUF_OUT is committed; build regenerates it and fails on drift.
BUF ?= buf
BUF_OUT ?= gen
BUF_BREAKING_AGAINST ?= .git\#branch=origin/main
CACHE_PATHS += ~/.cache/buf
LOCKFILES += buf.lock

fmt::
	@$(call require,buf)
	$(BUF) format -w

fmt-check::
	@$(call require,buf)
	$(BUF) format -d --exit-code

lint::
	@$(call require,buf)
	$(BUF) lint
	$(BUF) build
	@if git rev-parse -q --verify origin/main >/dev/null 2>&1; then \
	  echo "buf breaking --against '$(BUF_BREAKING_AGAINST)'"; $(BUF) breaking --against '$(BUF_BREAKING_AGAINST)'; \
	else echo "buf breaking: origin/main not found, skipped"; fi

build::
	@$(call require,buf)
	$(BUF) generate
	@if [ -n "$$(git status --porcelain -- $(BUF_OUT))" ]; then \
	  git status --short -- $(BUF_OUT); echo "error: generated code under $(BUF_OUT)/ is stale; commit the output of make build" >&2; exit 1; fi

release-build::
	@$(call require,buf)
	@mkdir -p dist
	$(BUF) build -o dist/$(NAME)_$(VERSION).binpb
