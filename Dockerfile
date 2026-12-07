# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

# Build stage runs on the host platform (native, no emulation needed).
# The binary is cross-compiled for the target platform.
# Digest-pinned (tag is in the reference; the `docker` Dependabot ecosystem
# keeps the digest current). Dockerfile has no inline comments, so the tag note
# lives on its own line.
FROM --platform=${BUILDPLATFORM} golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build

ARG TARGETARCH
# APP_VERSION is the build-time version string. The Makefile's docker
# targets pass it through from APP_VERSION resolved via
# `git describe --tags --abbrev=0` (or the CI tag-event override);
# unset here means the binary self-reports "dev".
ARG APP_VERSION=dev

WORKDIR /src

COPY go/ .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build \
    -ldflags "-X main.Version=${APP_VERSION}" \
    -o /nl6 ./nl6

# ----

# Digest-pinned (see note on the build stage above).
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

RUN apk add --no-cache iproute2 iptables

WORKDIR /app

COPY --from=build /nl6 /usr/local/bin/nl6
COPY go/nl6/resources/ /app/resources/
COPY go/nl6/web/ /app/web/
COPY go/nl6/worldcities/ /app/worldcities/
# Apache 2.0 section 4: a redistribution carries the license and the NOTICE file.
# AUTHORS.md names The nl6 Authors that NOTICE and every header refer to.
COPY LICENSE NOTICE AUTHORS.md /usr/share/doc/nl6/
# The same expression as nfpm.yaml and Nix meta.license: the image also ships
# the CC BY 4.0 world-cities data.
LABEL org.opencontainers.image.licenses="Apache-2.0 AND CC-BY-4.0"

EXPOSE 8080/tcp 161/udp

ENTRYPOINT ["/usr/local/bin/nl6"]
