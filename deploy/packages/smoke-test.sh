#!/usr/bin/env bash
# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0
#
# Install a built nl6 package in a clean distro container and assert that the
# install is sane: dependencies resolved, binary runs, data and unit files land
# in the expected paths, and the systemd unit parses.
#
# Usage:
#   deploy/packages/smoke-test.sh <package-file> <docker-image>
#
# Examples:
#   deploy/packages/smoke-test.sh dist/nl6_0.13.0_arm64.deb       debian:12
#   deploy/packages/smoke-test.sh dist/nl6-0.13.0-1.aarch64.rpm   rockylinux:9
#
# The package arch must match the container arch (the host runs native
# containers; cross-arch needs emulation and is out of scope here).
set -euo pipefail

PKG="${1:?usage: smoke-test.sh <package-file> <docker-image>}"
IMAGE="${2:?usage: smoke-test.sh <package-file> <docker-image>}"

[ -f "$PKG" ] || { echo "smoke: package not found: $PKG" >&2; exit 1; }

PKG_DIR="$(cd "$(dirname "$PKG")" && pwd)"
PKG_BASE="$(basename "$PKG")"

echo "==> smoke: ${PKG_BASE} on ${IMAGE}"

# In-container assertions. $1 is the package basename under /work.
# shellcheck disable=SC2016
CONTAINER_SCRIPT='
set -eu
pkg="/work/$1"
. /etc/os-release

case "$pkg" in
  *.deb)
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    apt-get install -y -qq "$pkg"
    ;;
  *.rpm)
    dnf install -y -q "$pkg"
    ;;
  *) echo "FAIL: unknown package type: $pkg"; exit 1 ;;
esac

fail() { echo "FAIL [$PRETTY_NAME]: $1"; exit 1; }

# Declared runtime dependencies must be pulled in by the package manager.
command -v ip       >/dev/null 2>&1 || fail "iproute2/iproute not installed (ip missing)"
command -v iptables >/dev/null 2>&1 || fail "iptables not installed"
command -v sysctl   >/dev/null 2>&1 || fail "procps/procps-ng not installed (sysctl missing)"

# Binary present, executable, and self-reports a version (no root, no side effects).
[ -x /usr/bin/nl6 ] || fail "/usr/bin/nl6 missing or not executable"
ver="$(/usr/bin/nl6 -version)"
[ -n "$ver" ] || fail "nl6 -version printed nothing"
echo "    nl6 -version => $ver"

# Runtime data and config in the expected layout.
[ -f /usr/lib/systemd/system/nl6.service ] || fail "systemd unit not installed"
[ -f /etc/nl6/nl6.conf ]                   || fail "/etc/nl6/nl6.conf not installed"
[ -d /usr/share/nl6/web ]                  || fail "web/ data not installed"
# Apache 2.0 section 4: every package carries the license, NOTICE and the
# AUTHORS.md that NOTICE names. Check the package listing, not the install:
# Ubuntu container images tell dpkg to skip /usr/share/doc/* except copyright.
# The .deb carries its license in the DEP-5 copyright file, so no LICENSE;
# the .rpm carries LICENSE as a %license file.
case "$pkg" in
  *.deb) listing="$(dpkg-deb -c "$pkg" | awk "{print \$NF}" | sed "s#^\.##")" ;;
  *.rpm) listing="$(rpm -qlp "$pkg")" ;;
esac
has() { printf "%s\n" "$listing" | grep -qx "$1" || fail "$1 not in the package"; }
has /usr/share/doc/nl6/NOTICE
has /usr/share/doc/nl6/AUTHORS.md
case "$pkg" in
  *.deb)
    if printf "%s\n" "$listing" | grep -q "/LICENSE$"; then
      fail "the deb carries a LICENSE file; its license is the copyright file"
    fi
    ;;
  *.rpm)
    has /usr/share/licenses/nl6/LICENSE
    rpm -qp --licensefiles "$pkg" | grep -qx /usr/share/licenses/nl6/LICENSE \
      || fail "/usr/share/licenses/nl6/LICENSE is not marked as a license file"
    ;;
esac
# Debian Policy 12.5 — deb packages must ship a copyright file, and it must be
# machine-readable DEP-5. Presence alone is NOT enough to assert: a verbatim
# LICENSE sits at the same path and satisfies Policy, but syft reads the
# `License:` field rather than classifying full text, so the SBOM falls back to
# NOASSERTION. Both lines below are therefore checked — they are exactly what
# distinguishes the shipped file from the plain licence text.
case "$pkg" in
  *.deb)
    copyright=/usr/share/doc/nl6/copyright
    [ -f "$copyright" ] || fail "Debian copyright file missing"
    if ! grep -q "^Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/" "$copyright"; then
      fail "copyright file is not machine-readable DEP-5 (missing Format: header)"
    fi
    if ! grep -q "^License: Apache-2.0" "$copyright"; then
      fail "copyright file has no License: Apache-2.0 field; the SBOM would report NOASSERTION"
    fi
    # The shipped world-cities data is CC BY 4.0, not Apache-2.0. Without its
    # own stanza, `Files: *` would claim it.
    if ! grep -q "^Files: go/nl6/worldcities/\*" "$copyright"; then
      fail "copyright file has no Files: stanza for the CC BY 4.0 world-cities dataset"
    fi
    ;;
  *.rpm)
    # rpm tooling reads no DEP-5 file. The License header is the declaration,
    # and it must name the CC BY 4.0 world-cities dataset.
    lic="$(rpm -q --qf "%{LICENSE}" nl6)"
    case "$lic" in
      *CC-BY-4.0*) ;;
      *) fail "rpm License header ($lic) does not declare CC-BY-4.0 for the world-cities dataset" ;;
    esac
    ;;
esac
json="$(find /usr/share/nl6/resources -name "*.json" 2>/dev/null | wc -l)"
[ "$json" -gt 0 ] || fail "no resource JSON under /usr/share/nl6/resources"
# The binary falls back to 9 compiled-in cities when worldcities/ is missing,
# so an absent or empty directory still starts. Count shards, not the directory.
cities="$(find /usr/share/nl6/worldcities -name "[0-9]*.csv" 2>/dev/null | wc -l)"
[ "$cities" -gt 0 ] || fail "no world-cities CSV shards under /usr/share/nl6/worldcities"
[ -f /usr/share/nl6/worldcities/LICENSE.md ] || fail "world-cities CC BY 4.0 attribution (LICENSE.md) not installed"
echo "    resources: $json JSON files, worldcities: $cities CSV shards, web/ present"

# Best-effort unit-syntax check (systemd-analyze is absent on minimal images).
if command -v systemd-analyze >/dev/null 2>&1; then
  systemd-analyze verify /usr/lib/systemd/system/nl6.service \
    || fail "systemd-analyze verify reported errors"
  echo "    systemd unit verified"
fi

echo "PASS [$PRETTY_NAME]: $1"
'

docker run --rm \
  -v "${PKG_DIR}:/work:ro" \
  "${IMAGE}" \
  bash -c "${CONTAINER_SCRIPT}" _ "${PKG_BASE}"
