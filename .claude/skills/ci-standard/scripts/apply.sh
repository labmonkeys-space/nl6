#!/usr/bin/env bash
# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Install the ci-standard Makefile layer and the home platform's pipeline files into a repo.
# Usage: apply.sh [-e "<ecosystems>"] [-n <name>] [-p github|forgejo|gitlab] [-f] <repo-dir>
#   -e  override detected ecosystems (space-separated from: go rust maven gradle python node container)
#   -n  artifact name for the NAME ?= line (default: directory name)
#   -p  home platform (default: from the origin remote host)
#   -f  overwrite pipeline files and RELEASING.md that already exist
set -euo pipefail
ref="$(cd "$(dirname "$0")/../references" && pwd)"
ecos="" name="" platform="" force=0
while getopts 'e:n:p:f' o; do
  case $o in
    e) ecos=$OPTARG ;; n) name=$OPTARG ;; p) platform=$OPTARG ;; f) force=1 ;;
    *) echo "usage: $0 [-e ecosystems] [-n name] [-p github|forgejo|gitlab] [-f] <repo-dir>" >&2; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
repo=${1:?usage: apply.sh [-e ecosystems] [-n name] [-p platform] [-f] <repo-dir>}
cd "$repo"

# detect_ecosystems: manifest files in the repo root, in include order.
detect_ecosystems() {
  local e=""
  [ -f go.mod ] && e="$e go"
  [ -f Cargo.toml ] && e="$e rust"
  [ -f pom.xml ] && e="$e maven"
  { [ -f build.gradle ] || [ -f build.gradle.kts ]; } && e="$e gradle"
  [ -f pyproject.toml ] && e="$e python"
  [ -f package.json ] && e="$e node"
  [ -f buf.yaml ] && e="$e buf"
  { [ -f Containerfile ] || [ -f Dockerfile ]; } && e="$e container"
  echo "${e# }"
}
# The origin remote host, empty without an origin.
host=$(git remote get-url origin 2>/dev/null | sed -E 's#^[a-z]+://##; s#^[^@]+@##; s#[:/].*$##' || true)
# detect_platform: from the origin remote host.
detect_platform() {
  case $host in
    github.com) echo github ;;
    gitlab.com|gitlab.*) echo gitlab ;;
    codeberg.org|*forgejo*) echo forgejo ;;
    *) echo "" ;;
  esac
}
# put <src> <dst>: copy unless identical; print wrote/kept.
put() {
  if [ -f "$2" ] && cmp -s "$1" "$2"; then echo "kept  $2"; else mkdir -p "$(dirname "$2")"; cp "$1" "$2"; echo "wrote $2"; fi
}
# put_once <src> <dst>: like put, but an existing different file stays unless -f.
put_once() {
  if [ -f "$2" ] && [ $force -eq 0 ]; then
    cmp -s "$1" "$2" && echo "kept  $2" || echo "kept  $2 (differs; -f overwrites)"
  else put "$1" "$2"; fi
}

[ -n "$ecos" ] || ecos=$(detect_ecosystems)
[ -n "$platform" ] || platform=$(detect_platform)
[ -n "$name" ] || name=$(basename "$PWD")
case $name in
  ''|*[!A-Za-z0-9._-]*) echo "error: name must match [A-Za-z0-9._-]" >&2; exit 2 ;;
esac
if [ -z "$platform" ]; then
  echo "error: cannot tell the platform from the origin remote; pass -p github|forgejo|gitlab" >&2; exit 2
fi
case $platform in github|forgejo|gitlab) ;; *) echo "error: unknown platform $platform" >&2; exit 2 ;; esac
echo "platform: $platform"
echo "ecosystems: ${ecos:-none}"
echo "name: $name"

# Root Makefile: the template with the two per-repo lines set. A standard Makefile keeps
# everything below its include line. A foreign Makefile is moved aside.
tmp=$(mktemp)
sed -e "s/^ECOSYSTEMS :=.*/ECOSYSTEMS :=${ecos:+ $ecos}/" -e "s/^NAME ?=.*/NAME ?= $name/" "$ref/mk/Makefile" > "$tmp"
if [ -f Makefile ] && grep -q '^# ci-standard root Makefile' Makefile; then
  awk 'tail { print } /^include / { tail = 1 }' Makefile >> "$tmp"
elif [ -f Makefile ]; then
  mv Makefile Makefile.orig
  echo "moved Makefile to Makefile.orig; merge its extra targets below the include line"
fi
put "$tmp" Makefile; rm -f "$tmp"
for e in $ecos; do put "$ref/mk/$e.mk" "mk/$e.mk"; done
put "$ref/mk/common.mk" mk/common.mk
put "$ref/mk/commitlint.sh" mk/commitlint.sh
# The pin file mise.toml belongs to the repository: Renovate bumps its versions. Apply adds the tools the
# ecosystems need, drops the reference tools they do not, keeps every other line and every version it finds,
# and converts a .tool-versions once, with the repository's versions.
pin_name() { sed -E 's/^"?([^"= ]+)"? *=.*/\1/'; }
req=$(mktemp); all=$(mktemp); cur=$(mktemp); tmp=$(mktemp)
awk -v ecos=" $ecos " '/^(#|\[)/ { next } { n = index($0, " # "); if (!n) { print; next } keep = 0; split(substr($0, n + 3), t, " "); for (i in t) if (index(ecos, " " t[i] " ")) keep = 1; if (keep) print }' "$ref/mk/mise.toml" > "$req"
grep -vE '^(#|\[|$)' "$ref/mk/mise.toml" | pin_name > "$all"
if [ -f mise.toml ]; then cat mise.toml > "$cur"
elif [ -f .tool-versions ]; then
  # A bare key may use [A-Za-z0-9_-]; a backend prefix such as cargo: needs quotes.
  { grep '^#' "$ref/mk/mise.toml"; echo '[tools]'
    grep -vE '^[[:space:]]*(#|$)' .tool-versions | sed -E 's/^([^ ]+) +([^ #]+)( *#.*)?$/\1 = "\2"\3/; s/^([^"= ]*[^A-Za-z0-9_= "-][^"= ]*) =/"\1" =/'; } > "$cur"
  rm -f .tool-versions; echo "converted .tool-versions to mise.toml"
else { grep '^#' "$ref/mk/mise.toml"; echo '[tools]'; } > "$cur"; fi
# Walk the current file: inside [tools], keep every line the repository has and say which ones go beyond the
# ecosystems' tools; append the missing required tools at the end of the table.
awk -v ecos="$ecos" '
  function name(l) { sub(/^"?/, "", l); sub(/"? *=.*/, "", l); return l }
  NR == FNR { req[name($0)] = $0; order[++n] = name($0); next }
  FILENAME == ARGV[2] { all[$0] = 1; next }
  /^\[/ { if (in_tools) flush(); in_tools = ($0 == "[tools]"); print; next }
  !in_tools || /^(#|$)/ { print; next }
  { t = name($0); seen[t] = 1
    if (t in all && !(t in req)) printf "kept %s (beyond the tools of the ecosystems %s)\n", t, ecos > "/dev/stderr"
    if (!(t in all)) printf "kept %s (a tool of the repository, not of the standard)\n", t > "/dev/stderr"
    print }
  function flush(  i) { for (i = 1; i <= n; i++) if (!seen[order[i]]) { print req[order[i]]; seen[order[i]] = 1 } }
  END { if (in_tools) flush() }
' "$req" "$all" "$cur" > "$tmp" 2> "$tmp.log"
[ -s "$tmp.log" ] && sed 's/^/  /' "$tmp.log"
put "$tmp" mise.toml; rm -f "$req" "$all" "$cur" "$tmp" "$tmp.log"
for line in build/ dist/; do
  if [ -s .gitignore ] && [ "$(tail -c1 .gitignore)" != "" ]; then echo >> .gitignore; fi
  grep -qxF "$line" .gitignore 2>/dev/null || { echo "$line" >> .gitignore; echo "wrote .gitignore ($line)"; }
done

# Pipeline files and RELEASING.md for the home platform.
remote=$( { git remote get-url origin 2>/dev/null || true; } | sed -E 's#^[a-z]+://[^/]+/##; s#^[^@]+@[^:]+:##; s#\.git$##')
# <image>: the registry path of the container image. OCI references are lowercase, while <owner>/<repo>
# keeps its case for the cosign certificate identities.
image=
if [ -n "$remote" ]; then
  lower=$(printf '%s' "$remote" | tr '[:upper:]' '[:lower:]')
  case $platform in github) image=ghcr.io/$lower ;; forgejo) image=$host/$lower ;; esac
fi
# Forgejo jobs run in the job image of the first ecosystem: the runner label <name>-26.04 serves
# quay.io/no42/<name>:current-26.04 for go, rust, maven, python, node and container. Everything else
# stays on ubuntu-26.04 (base), which the references keep as the written default.
label=ubuntu-26.04
if [ "$platform" = forgejo ]; then
  case ${ecos%% *} in go|rust|maven|python|node|container) label=${ecos%% *}-26.04 ;; esac
fi
case $platform in
  github|forgejo)
    for f in gates ci preview release; do
      src="$ref/$platform/$f.yml"
      # A container-only repo has no code for CodeQL to scan.
      if [ "$platform" = github ] && [ "$f" = ci ] && [ "$ecos" = container ]; then
        tmp=$(mktemp)
        awk '/^  codeql:$/ { skip = 1; next } skip && /^  [a-z-]+:$/ { skip = 0 } !skip' "$src" > "$tmp"
        src=$tmp
      fi
      # CodeQL cannot trace a Java build it does not run, and the runner's JDK is not the pinned one.
      # build-mode none analyzes Java from source. Go has no such mode, so a Go repo keeps the default.
      case " $ecos " in *" go "*) ;; *" maven "*|*" gradle "*)
        if [ "$platform" = github ] && [ "$f" = ci ]; then
          tmp=$(mktemp)
          awk '{ print } /^          queries: security-and-quality$/ { print "          build-mode: none" }' "$src" > "$tmp"
          src=$tmp
        fi ;;
      esac
      if [ "$label" != ubuntu-26.04 ]; then
        tmp=$(mktemp)
        sed "s/^    runs-on: ubuntu-26.04$/    runs-on: $label/" "$src" > "$tmp"
        src=$tmp
      fi
      put_once "$src" ".$platform/workflows/$f.yml"
      [ "$src" = "$ref/$platform/$f.yml" ] || rm -f "$src"
    done
    [ $platform = github ] && put_once "$ref/github/zizmor.yml" .github/zizmor.yml
    # Renovate owns the pins: the mise manager with automerge. A repository with its own rules merges this one by hand.
    put_once "$ref/renovate.json" renovate.json
    # actionlint finds its config only next to .github/workflows; mk/common.mk passes this one explicitly.
    [ $platform = forgejo ] && put_once "$ref/forgejo/actionlint.yaml" .forgejo/actionlint.yaml
    # A squash merge in the Forgejo web UI composes the commit message from the pull request and carries no
    # Signed-off-by, which commitlint then rejects on the push to main. The template adds the trailer with
    # the identity of whoever applies the standard: the maintainer who merges.
    if [ $platform = forgejo ]; then
      signer=$(git var GIT_COMMITTER_IDENT 2>/dev/null | sed -E 's/ [0-9]+ [-+][0-9]{4}$//')
      tmp=$(mktemp)
      sed "s#<signer>#$signer#" "$ref/forgejo/default_merge_message/SQUASH_TEMPLATE.md" > "$tmp"
      put_once "$tmp" .forgejo/default_merge_message/SQUASH_TEMPLATE.md; rm -f "$tmp"
    fi ;;
  gitlab)
    put_once "$ref/gitlab/gitlab-ci.yml" .gitlab-ci.yml
    put_once "$ref/gitlab/gates.yml" .gitlab/ci/gates.yml ;;
esac
tmp=$(mktemp)
sed -e "s#<name>#$name#g" ${remote:+-e "s#<owner>/<repo>#$remote#g"} ${host:+-e "s#<server>#$host#g"} ${image:+-e "s#<image>#$image#g"} "$ref/$platform/RELEASING.md" > "$tmp"
put_once "$tmp" RELEASING.md; rm -f "$tmp"

echo "open:"
echo "  run make setup, make check, make release-build"
[ -n "$remote" ] || echo "  set <owner>/<repo> and <image> in RELEASING.md"
[ -f Makefile.orig ] && echo "  merge Makefile.orig into the new Makefile below the include line"
case $platform in
  github) echo "  branch protection on main requiring check, commitlint, audit; GHCR write for the workflow token" ;;
  forgejo) echo "  cosign.pub at the repo root, COSIGN_PRIVATE_KEY and COSIGN_PASSWORD secrets; REGISTRY_USERNAME and REGISTRY_TOKEN secrets (a user with package write) for an image; branch protection on main" ;;
  gitlab) echo "  container registry enabled; protected tag v*; merge request approvals requiring the gates" ;;
esac
exit 0
