# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Go. Toolchain pinned by the go.mod toolchain line. Tools: golangci-lint, gotestsum, govulncheck via mise.
GO ?= go
MAIN ?= .
PLATFORMS ?= linux/amd64 linux/arm64 darwin/arm64
CACHE_PATHS += ~/go/pkg/mod ~/.cache/go-build
LOCKFILES += go.sum

setup::
	$(GO) mod download

fmt::
	gofmt -w .

fmt-check::
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then echo "$$files"; echo "error: run 'make fmt'" >&2; exit 1; fi

lint::
	@$(call require,golangci-lint)
	golangci-lint run ./...

test::
	@$(call require,gotestsum)
	@mkdir -p build/reports
	gotestsum --junitfile build/reports/junit.xml -- ./...

build::
	@mkdir -p build
	$(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o build/$(NAME) $(MAIN)

audit::
	@$(call require,govulncheck)
	govulncheck ./...

release-build::
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; ext=; [ "$$os" = windows ] && ext=.exe; \
	  out=dist/$(NAME)_$(VERSION)_$${os}_$${arch}$$ext; echo "building $$out"; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $$out $(MAIN) || exit 1; \
	done
