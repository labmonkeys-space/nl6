# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Rust. Toolchain pinned by rust-toolchain.toml. Tools: cargo-nextest, cargo-audit, cargo-cyclonedx via mise.
# Cross-compiling needs a linker per target, so RUST_TARGETS defaults to the host; CI sets it per runner.
# A crate without a binary target (a library) is built and tested but ships no artifact.
CARGO ?= cargo
RUST_TARGETS ?= $(shell rustc -vV | sed -n 's/^host: //p')
# Number of bin targets in the package; 0 for a library crate. cargo prints compact JSON.
RUST_HAS_BIN := $(shell $(CARGO) metadata --no-deps --format-version 1 2>/dev/null | grep -c '"kind":\["bin"\]')
CACHE_PATHS += ~/.cargo/registry ~/.cargo/git target
LOCKFILES += Cargo.lock

# A git dependency on a host that requires sign-in: GIT_TOKEN_HOSTS lists such hosts (set it below the
# include line). On a runner, setup maps their https URLs onto GIT_TOKEN, the read token the workflow passes
# from the repository secret of that name, before cargo fetches; without one it tries the job token, which
# on Forgejo reads only the repository it runs in. Pair it with `[net] git-fetch-with-cli = true` in
# .cargo/config.toml. A laptop never has GITHUB_ACTIONS set, so its git configuration is left alone.
GIT_TOKEN_HOSTS ?=

setup::
	rustup show >/dev/null
	@if [ -n "$$GITHUB_ACTIONS" ]; then if [ -n "$$GIT_TOKEN" ]; then tok="$$GIT_TOKEN"; src=GIT_TOKEN; else tok="$$GITHUB_TOKEN"; src="the job token"; fi; \
	  [ -n "$$tok" ] && for h in $(GIT_TOKEN_HOSTS); do git config --global "url.https://x-access-token:$${tok}@$$h/.insteadOf" "https://$$h/" && echo "rust: git fetches from $$h use $$src"; done; fi; true
	$(CARGO) fetch --locked

fmt::
	$(CARGO) fmt

fmt-check::
	$(CARGO) fmt --check

lint::
	$(CARGO) clippy --locked --all-targets -- -D warnings

test::
	@$(call require,cargo-nextest)
	@mkdir -p build/reports
	$(CARGO) nextest run --locked --profile ci; s=$$?; cp target/nextest/ci/junit.xml build/reports/junit.xml 2>/dev/null; exit $$s

build::
	@mkdir -p build
	$(CARGO) build --release --locked
	@if [ "$(RUST_HAS_BIN)" != 0 ]; then cp target/release/$(NAME) build/$(NAME); else echo "rust: library crate, no binary copied"; fi

audit::
	@$(call require,cargo-audit)
	$(CARGO) audit

# cargo-cyclonedx reads the crate metadata, so every component carries its licence and authors;
# syft's Cargo.lock cataloger knows neither. The file lands in each crate root first: in a workspace one per
# member, of which the package named $(NAME) is kept, since it lists everything its binary links.
sbom::
	@$(call require,cargo-cyclonedx)
	@mkdir -p dist
	$(CARGO) cyclonedx --format json --spec-version 1.5 --override-filename $(NAME)-$(VERSION).cdx
	dir=$$($(CARGO) pkgid $(NAME) 2>/dev/null | sed 's|^path+file://||; s|#.*||'); \
	mv "$${dir:-.}/$(NAME)-$(VERSION).cdx.json" $(SBOM_FILE)
	find . -name '$(NAME)-$(VERSION).cdx.json' -not -path './dist/*' -delete

release-build::
	@mkdir -p dist
	@[ "$(RUST_HAS_BIN)" != 0 ] || { echo "rust: library crate, no binaries"; exit 0; }; \
	for t in $(RUST_TARGETS); do \
	  arch=$${t%%-*}; case $$arch in x86_64) arch=amd64;; aarch64) arch=arm64;; esac; os=$$(echo $$t | cut -d- -f3); ext=; [ "$$os" = windows ] && ext=.exe; \
	  rustup target add $$t >/dev/null; \
	  $(CARGO) build --release --locked --target $$t || exit 1; \
	  cp target/$$t/release/$(NAME)$$ext dist/$(NAME)_$(VERSION)_$${os}_$${arch}$$ext || exit 1; \
	done
