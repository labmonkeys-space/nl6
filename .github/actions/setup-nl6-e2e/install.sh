#!/bin/sh
# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

# Installs the nl6-e2e binary of one nl6 release on a GitHub Actions or a
# Forgejo Actions runner.
#
# It downloads the binary for the runner's OS and architecture, checks it
# against the release's checksums.txt, verifies that the release workflow of
# labmonkeys-space/nl6 built it from that tag, and adds its directory to the PATH of the
# job's later steps. Any failed check stops the job before anything is on the
# PATH.
#
# The download needs no token. The build is verified with cosign where the
# runner has it and with gh otherwise, and a runner with neither fails.
#
# Environment: NL6_E2E_VERSION (a release tag), the runner's own RUNNER_OS,
# RUNNER_ARCH, RUNNER_TEMP, GITHUB_PATH and GITHUB_OUTPUT, and GH_TOKEN, which
# only gh reads.

set -eu

repo=labmonkeys-space/nl6
version=${NL6_E2E_VERSION:?the version input is required, for example v0.43.0}

case "$RUNNER_OS" in
  Linux) os=linux ;;
  macOS) os=darwin ;;
  *) echo "setup-nl6-e2e: no nl6-e2e binary for $RUNNER_OS: it needs sh" >&2; exit 1 ;;
esac
case "$RUNNER_ARCH" in
  X64) arch=amd64 ;;
  ARM64) arch=arm64 ;;
  *) echo "setup-nl6-e2e: no nl6-e2e binary for $RUNNER_ARCH" >&2; exit 1 ;;
esac
asset="nl6-e2e-$os-$arch"

dir="$RUNNER_TEMP/nl6-e2e-$version"
mkdir -p "$dir/bin"
for file in "$asset" checksums.txt checksums.txt.cosign.bundle; do
  curl -fsSL --retry 3 -o "$dir/$file" \
    "https://github.com/$repo/releases/download/$version/$file"
done

# Only the line of this asset: checksums.txt lists every file of the release,
# and a release without that line must fail and not pass as "nothing to check".
if ! grep " $asset\$" "$dir/checksums.txt" > "$dir/checksum"; then
  echo "setup-nl6-e2e: checksums.txt of $version does not list $asset" >&2
  exit 1
fi
if command -v sha256sum > /dev/null; then
  (cd "$dir" && sha256sum -c checksum)
else
  (cd "$dir" && shasum -a 256 -c checksum)
fi

# The checksum file comes from the same release as the binary, so on its own
# it proves a clean download and nothing more. Who built the binary, and from
# which tag, is proved in one of two ways. cosign verifies the signature of
# checksums.txt, which the check above has tied the binary to. gh verifies the
# attestation of the binary itself. Both name the tag: without it, a file the
# release workflow built for another release and uploaded under this tag
# would pass.
workflow="$repo/.github/workflows/release.yml"
if command -v cosign > /dev/null; then
  cosign verify-blob "$dir/checksums.txt" \
    --bundle "$dir/checksums.txt.cosign.bundle" \
    --certificate-identity "https://github.com/$workflow@refs/tags/$version" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
elif command -v gh > /dev/null; then
  gh attestation verify "$dir/$asset" --repo "$repo" \
    --signer-workflow "$workflow" \
    --source-ref "refs/tags/$version"
else
  echo "setup-nl6-e2e: needs cosign or gh on the PATH to verify the build provenance" >&2
  exit 1
fi

install -m 0755 "$dir/$asset" "$dir/bin/nl6-e2e"

# The binary runs before its directory reaches the PATH, so a binary that
# reports another version leaves the job without nl6-e2e.
built=$("$dir/bin/nl6-e2e" -version)
if [ "$built" != "$version" ]; then
  echo "setup-nl6-e2e: $asset of $version reports version $built" >&2
  exit 1
fi

echo "$dir/bin" >> "$GITHUB_PATH"
echo "version=$built" >> "$GITHUB_OUTPUT"
