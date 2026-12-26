#!/bin/sh
# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

# Tests .github/actions/setup-nl6-e2e/install.sh without a network or a release.
#
# Each case runs the script with a PATH that holds only the tools linked or
# stubbed below, so a real cosign or gh on the host cannot answer for a stub.
# The stub curl serves files from a fake release directory, and the stub
# cosign and gh record their arguments and exit as the case tells them to.
#
# Usage: sh scripts/setup-nl6-e2e.test.sh
# Prints one "ok" or "FAIL" line per case and exits 1 if any case failed.

set -eu

script="$(cd "$(dirname "$0")/.." && pwd)/.github/actions/setup-nl6-e2e/install.sh"
version=v9.9.9
asset=nl6-e2e-linux-amd64
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
failed=0

# new_case NAME: a fresh directory with the linked tools, the stub curl and a
# release that passes every check. Sets $c to the directory.
new_case() {
  c="$root/$1"
  mkdir -p "$c/tools" "$c/release" "$c/tmp"
  for file in calls.log path output; do : > "$c/$file"; done

  for tool in sh grep mkdir install cat cp sha256sum shasum; do
    real=$(command -v "$tool" || true)
    [ -n "$real" ] && ln -s "$real" "$c/tools/$tool"
  done

  cat > "$c/tools/curl" <<'EOF'
#!/bin/sh
# Serves "-o FILE ... URL" from $RELEASE by the last path segment of the URL.
out=
while [ $# -gt 1 ]; do
  [ "$1" = -o ] && out=$2
  shift
done
echo "curl $1" >> "$CALLS"
[ -f "$RELEASE/${1##*/}" ] || exit 22
cp "$RELEASE/${1##*/}" "$out"
EOF
  chmod +x "$c/tools/curl"

  printf '#!/bin/sh\necho "${FAKE_VERSION:-%s}"\n' "$version" > "$c/release/$asset"
  if command -v sha256sum > /dev/null; then
    sum=$(sha256sum "$c/release/$asset")
  else
    sum=$(shasum -a 256 "$c/release/$asset")
  fi
  {
    echo "0000000000000000000000000000000000000000000000000000000000000000  nl6-linux-amd64"
    echo "${sum%% *}  $asset"
  } > "$c/release/checksums.txt"
  echo bundle > "$c/release/checksums.txt.cosign.bundle"
}

# stub TOOL: put a cosign or gh on the case's PATH. It records its arguments
# and exits with $COSIGN_EXIT or $GH_EXIT, 0 when unset.
stub() {
  upper=$(echo "$1" | tr '[:lower:]' '[:upper:]')
  printf '#!/bin/sh\necho "%s $*" >> "$CALLS"\nexit "${%s_EXIT:-0}"\n' "$1" "$upper" > "$c/tools/$1"
  chmod +x "$c/tools/$1"
}

# run [VAR=value ...]: run the script in the current case. Sets $status and
# leaves stderr in $c/stderr.
run() {
  status=0
  env -i "$@" PATH="$c/tools" CALLS="$c/calls.log" RELEASE="$c/release" \
    NL6_E2E_VERSION="$version" GH_TOKEN=unused RUNNER_OS=Linux RUNNER_ARCH=X64 \
    RUNNER_TEMP="$c/tmp" GITHUB_PATH="$c/path" GITHUB_OUTPUT="$c/output" \
    /bin/sh "$script" > "$c/stdout" 2> "$c/stderr" || status=$?
}

# The assertions append to $why, and finish reports the case.
passed()     { [ "$status" -eq 0 ] || why="$why; exit $status, want 0"; }
refused()    { [ "$status" -ne 0 ] || why="$why; exit 0, want a failure"
               [ ! -s "$c/path" ] || why="$why; GITHUB_PATH is not empty"; }
has()        { grep -q -F -- "$2" "$c/$1" || why="$why; $1 lacks '$2'"; }
has_not()    { ! grep -q -F -- "$2" "$c/$1" || why="$why; $1 has '$2'"; }
finish() {
  if [ -z "$why" ]; then
    echo "ok   ${c##*/}"
  else
    echo "FAIL ${c##*/}$why"
    sed 's/^/       stderr: /' "$c/stderr"
    failed=1
  fi
  why=
}
why=

identity="--certificate-identity https://github.com/labmonkeys-space/nl6/.github/workflows/release.yml@refs/tags/$version"
issuer="--certificate-oidc-issuer https://token.actions.githubusercontent.com"
base="https://github.com/labmonkeys-space/nl6/releases/download/$version"

new_case cosign_ok; stub cosign; stub gh; run
installed="$c/tmp/nl6-e2e-$version"
passed
has path "$installed/bin"
has output "version=$version"
has calls.log "cosign verify-blob $installed/checksums.txt --bundle $installed/checksums.txt.cosign.bundle"
has calls.log "$identity"
has calls.log "$issuer"
has_not calls.log "attestation"
finish

new_case cosign_refuses; stub cosign; run COSIGN_EXIT=1
refused
has calls.log "cosign verify-blob"
finish

new_case gh_ok; stub gh; run
passed
has path "$c/tmp/nl6-e2e-$version/bin"
has calls.log "gh attestation verify"
has calls.log "--signer-workflow labmonkeys-space/nl6/.github/workflows/release.yml"
has calls.log "--source-ref refs/tags/$version"
has_not calls.log "release download"
finish

new_case gh_refuses; stub gh; run GH_EXIT=1
refused
has calls.log "gh attestation verify"
finish

new_case no_verifier; run
refused
has stderr cosign
has stderr gh
finish

new_case urls; stub cosign; run
has calls.log "curl $base/$asset"
has calls.log "curl $base/checksums.txt"
has calls.log "curl $base/checksums.txt.cosign.bundle"
finish

new_case tampered_binary; stub cosign
echo "# tampered" >> "$c/release/$asset"
run
refused
has stdout "$asset: FAILED"
finish

new_case asset_not_listed; stub cosign
grep -v " $asset\$" "$c/release/checksums.txt" > "$c/release/c" && mv "$c/release/c" "$c/release/checksums.txt"
run
refused
has stderr "does not list"
finish

new_case missing_bundle; stub cosign
rm "$c/release/checksums.txt.cosign.bundle"
run
refused
has calls.log "curl $base/checksums.txt.cosign.bundle"
has_not calls.log "cosign verify-blob"
finish

new_case wrong_version; stub cosign; run FAKE_VERSION=v0.0.1
refused
has stderr "reports version v0.0.1"
finish

exit "$failed"
