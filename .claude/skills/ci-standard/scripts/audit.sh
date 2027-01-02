#!/usr/bin/env bash
# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Audit a repo against the ci-standard. One line per row: pass|gap|skip <row> <file[:line]> <detail>.
# Exit 1 when any row is a gap. Usage: audit.sh [--no-gate] <repo-dir>
set -euo pipefail
ref="$(cd "$(dirname "$0")/../references" && pwd)"
gate=1
[ "${1:-}" = "--no-gate" ] && { gate=0; shift; }
repo=${1:?usage: audit.sh [--no-gate] <repo-dir>}
cd "$repo"
status=0
pass() { printf 'pass  %-14s %s\n' "$1" "${2:-}"; }
gap()  { printf 'gap   %-14s %s\n' "$1" "$2"; status=1; }
skip() { printf 'skip  %-14s %s\n' "$1" "$2"; }
# hits <grep -n output>: every file:line, joined by ", ".
hits() { printf '%s\n' "$1" | cut -d: -f1,2 | paste -sd, - | sed 's/,/, /g'; }

ecos=$(sed -n 's/^ECOSYSTEMS := *//p' Makefile 2>/dev/null || true)
platform=""
[ -f .github/workflows/gates.yml ] && platform=github
[ -f .forgejo/workflows/gates.yml ] && platform=forgejo
[ -f .gitlab-ci.yml ] && platform=gitlab

# root-makefile: differs from the template only in the two per-repo lines and below the include.
if [ -f Makefile ]; then
  n=$( (grep -n '^include ' Makefile || true) | head -1 | cut -d: -f1); n=${n:-9999}
  d=$(diff <(head -n "$n" Makefile | grep -vE '^(ECOSYSTEMS :=|NAME \?=)') <(grep -vE '^(ECOSYSTEMS :=|NAME \?=)' "$ref/mk/Makefile") || true)
  [ -z "$d" ] && pass root-makefile Makefile || gap root-makefile "Makefile: differs from the reference above the include line"
else gap root-makefile "Makefile: missing"; fi

# includes: byte-identical to the reference.
ok=1
for f in $(for e in $ecos; do echo "$e.mk"; done) common.mk commitlint.sh; do
  if [ ! -f "mk/$f" ]; then gap includes "mk/$f: missing"; ok=0
  elif ! cmp -s "mk/$f" "$ref/mk/$f"; then gap includes "mk/$f: differs from the reference ($(cmp "mk/$f" "$ref/mk/$f" 2>&1 | sed -nE 's/.*line ([0-9]+).*/line \1/p;s/^cmp: EOF.*/at end of file/p' | head -1))"; ok=0; fi
done
[ $ok -eq 1 ] && pass includes "mk/"

# ecosystems: manifests equal ECOSYSTEMS.
det=""
[ -f go.mod ] && det="$det go"; [ -f Cargo.toml ] && det="$det rust"; [ -f pom.xml ] && det="$det maven"
{ [ -f build.gradle ] || [ -f build.gradle.kts ]; } && det="$det gradle"
[ -f pyproject.toml ] && det="$det python"; [ -f package.json ] && det="$det node"; [ -f buf.yaml ] && det="$det buf"; { [ -f Containerfile ] || [ -f Dockerfile ]; } && det="$det container"
det=${det# }
[ "$det" = "$ecos" ] && pass ecosystems "Makefile: $ecos" || gap ecosystems "Makefile: ECOSYSTEMS is '$ecos', manifests say '$det'"

# pins: the pin file (or go.mod toolchain line) per ecosystem.
ok=1 found=""
for e in $ecos; do
  case $e in
    go) grep -q '^toolchain ' go.mod || { gap pins "go.mod: no toolchain line"; ok=0; } ;;
    rust) [ -f rust-toolchain.toml ] || { gap pins "rust-toolchain.toml: missing"; ok=0; } ;;
    maven) [ -f mvnw ] && [ -f .mvn/wrapper/maven-wrapper.properties ] || { gap pins "mvnw or .mvn/wrapper/maven-wrapper.properties: missing"; ok=0; } ;;
    gradle) [ -f gradlew ] && [ -f gradle/wrapper/gradle-wrapper.properties ] || { gap pins "gradlew or gradle/wrapper/gradle-wrapper.properties: missing"; ok=0; } ;;
    python) [ -f .python-version ] && [ -f uv.lock ] || { gap pins ".python-version or uv.lock: missing"; ok=0; } ;;
    node) [ -f .nvmrc ] && grep -q '"packageManager"' package.json || { gap pins ".nvmrc or packageManager: missing"; ok=0; } ;;
    buf) ;;
    container) ;;
  esac
  case $e in
    buf) found="$found buf.yaml" ;;
    go) found="$found go.mod" ;; rust) found="$found rust-toolchain.toml" ;; maven) found="$found mvnw .mvn/wrapper/maven-wrapper.properties" ;;
    gradle) found="$found gradlew gradle/wrapper/gradle-wrapper.properties" ;; python) found="$found .python-version uv.lock" ;; node) found="$found .nvmrc package.json" ;;
  esac
done
found=${found# }
[ $ok -eq 1 ] && pass pins "${found:-none required}"

# tool-versions: mise.toml names the filtered reference's tools, every one pinned; versions are the repository's.
# Every other tool, a linter of the repository's own or a reference tool outside its ecosystems, needs a pin and nothing more.
pin_name() { sed -E 's/^"?([^"= ]+)"? *=.*/\1/'; }
want=$(awk -v ecos=" $ecos " '/^(#|\[|$)/ { next } { n = index($0, " # "); if (!n) { print; next } keep = 0; split(substr($0, n + 3), t, " "); for (i in t) if (index(ecos, " " t[i] " ")) keep = 1; if (keep) print }' "$ref/mk/mise.toml" | pin_name | sort)
ok=1
[ -f .tool-versions ] && { gap tool-versions ".tool-versions: replaced by mise.toml, remove it"; ok=0; }
if [ ! -f mise.toml ]; then gap tool-versions "mise.toml: missing"; ok=0
else
  lines=$(awk '/^\[/ { t = ($0 == "[tools]"); next } t && !/^(#|$)/' mise.toml)
  have=$(printf '%s\n' "$lines" | pin_name | sort)
  missing=$(comm -23 <(echo "$want") <(echo "$have") | paste -sd' ' -)
  own=$(comm -13 <(echo "$want") <(echo "$have") | paste -sd' ' -)
  # Pinned means a concrete version: a digit and a dot, not latest, not a bare major.
  unpinned=$(printf '%s\n' "$lines" | awk '{ l = $0; sub(/^"?[^"= ]+"? *= *"/, "", l); sub(/".*/, "", l); if (l == "" || l == "latest" || l !~ /[0-9]/ || l !~ /\./) { sub(/^"?/, ""); sub(/"? *=.*/, ""); printf " %s", $0 } }')
  if [ -n "$missing$unpinned" ]; then gap tool-versions "mise.toml: missing: ${missing:-none}; unpinned:${unpinned:- none}"; ok=0; fi
fi
[ $ok -eq 1 ] && pass tool-versions "mise.toml${own:+ (own tools: $own)}"

# prerequisites: the file and configuration items from makefile.md per ecosystem.
ok=1 checked=""
for e in $ecos; do
  case $e in
    rust) grep -q 'profile.ci.junit' .config/nextest.toml 2>/dev/null || { gap prerequisites ".config/nextest.toml: no [profile.ci.junit]"; ok=0; }
          grep -q 'clippy' rust-toolchain.toml 2>/dev/null || { gap prerequisites "rust-toolchain.toml: no rustfmt and clippy components"; ok=0; }
          [ -f Cargo.lock ] || { gap prerequisites "Cargo.lock: missing"; ok=0; } ;;
    maven) grep -q 'spotless-maven-plugin' pom.xml || { gap prerequisites "pom.xml: no spotless-maven-plugin"; ok=0; } ;;
    gradle) grep -q 'spotless' build.gradle build.gradle.kts 2>/dev/null || { gap prerequisites "build.gradle: no spotless plugin"; ok=0; }
            [ -f gradle.lockfile ] || { gap prerequisites "gradle.lockfile: missing"; ok=0; } ;;
    python) grep -qE 'requires *= *\[.*==' pyproject.toml || { gap prerequisites "pyproject.toml: build-system requires not pinned exactly"; ok=0; } ;;
    node) for s in fmt fmt:check lint test build; do grep -q "\"$s\"" package.json || { gap prerequisites "package.json: no $s script"; ok=0; }; done ;;
  esac
  case $e in
    rust) checked="$checked .config/nextest.toml rust-toolchain.toml Cargo.lock" ;; maven) checked="$checked pom.xml" ;;
    gradle) checked="$checked build.gradle gradle.lockfile" ;; python) checked="$checked pyproject.toml" ;; node) checked="$checked package.json" ;;
  esac
done
checked=${checked# }
[ $ok -eq 1 ] && pass prerequisites "${checked:-none required}"

# ignores
if grep -qx 'build/' .gitignore 2>/dev/null && grep -qx 'dist/' .gitignore 2>/dev/null; then pass ignores .gitignore; else gap ignores ".gitignore: build/ and dist/ not both ignored"; fi

# pipeline rows
if [ -z "$platform" ]; then
  gap gates-unit "no .github/workflows/gates.yml, .forgejo/workflows/gates.yml or .gitlab-ci.yml"
  for r in callers depends pinned-uses runner timeouts permissions concurrency credentials injection; do skip $r "no pipeline"; done
elif [ $platform = gitlab ]; then
  [ -f .gitlab/ci/gates.yml ] && pass gates-unit .gitlab/ci/gates.yml || gap gates-unit ".gitlab/ci/gates.yml: missing"
  grep -q 'local: .gitlab/ci/gates.yml' .gitlab-ci.yml && pass callers .gitlab-ci.yml || gap callers ".gitlab-ci.yml: does not include .gitlab/ci/gates.yml"
  grep -q '^stages: *\[gates' .gitlab-ci.yml && pass depends ".gitlab-ci.yml: gates stage first" || gap depends ".gitlab-ci.yml: gates is not the first stage"
  bad=$(grep -nE '^\s*(image|name):\s' .gitlab-ci.yml .gitlab/ci/gates.yml | grep -vE '@sha256:[0-9a-f]{64}' || true)
  [ -z "$bad" ] && pass pinned-uses "images by digest" || gap pinned-uses "$(hits "$bad"): image not pinned by digest"
  skip runner "GitLab"
  bad=$(for j in check commitlint audit image-scan preview-image release-build release-image release; do grep -A12 "^$j:" .gitlab-ci.yml .gitlab/ci/gates.yml | grep -q 'timeout:' || echo "$j"; done)
  [ -z "$bad" ] && pass timeouts ".gitlab-ci.yml .gitlab/ci/gates.yml" || gap timeouts "jobs without timeout: $(echo $bad)"
  skip permissions "GitLab"
  skip concurrency "GitLab"
  skip credentials "GitLab"
  skip injection "GitLab"
else
  wf=.$platform/workflows
  grep -q '^  workflow_call:' $wf/gates.yml && pass gates-unit $wf/gates.yml || gap gates-unit "$wf/gates.yml: not a workflow_call"
  ok=1
  for f in ci preview release; do
    [ -f $wf/$f.yml ] || { gap callers "$wf/$f.yml: missing"; ok=0; continue; }
    grep -q "uses: ./$wf/gates.yml" $wf/$f.yml || { gap callers "$wf/$f.yml: does not call gates.yml"; ok=0; }
  done
  [ $ok -eq 1 ] && pass callers "$wf: ci.yml preview.yml release.yml"
  ok=1
  for f in preview release; do
    [ -f $wf/$f.yml ] || continue
    grep -q 'needs: gates' $wf/$f.yml || { gap depends "$wf/$f.yml: no job needs gates"; ok=0; }
  done
  [ $ok -eq 1 ] && pass depends "$wf: preview.yml release.yml"
  bad=$(grep -nHE '^\s*-? *uses:' $wf/*.yml | grep -v 'uses: \./' | grep -vE '@[0-9a-f]{40}\s+# v[0-9]+\.[0-9]+\.[0-9]+' || true)
  [ -z "$bad" ] && pass pinned-uses "$wf" || gap pinned-uses "$(hits "$bad"): action not pinned to a SHA with a version comment"
  bad=$(grep -nHE 'runs-on:.*latest' $wf/*.yml || true)
  [ -z "$bad" ] && pass runner "$wf" || gap runner "$(hits "$bad"): runner is latest"
  ok=1
  for f in $wf/*.yml; do
    jobs=$(sed -n '/^jobs:/,$p' "$f" | grep -cE '^  [a-z-]+:$' || true); t=$(grep -c 'timeout-minutes:' "$f" || true); [ "$(basename "$f")" = gates.yml ] || jobs=$((jobs - 1))
    [ "$t" -ge "$jobs" ] || { gap timeouts "$f: $jobs jobs, $t timeout-minutes"; ok=0; }
  done
  [ $ok -eq 1 ] && pass timeouts "$wf"
  ok=1
  for f in $wf/*.yml; do grep -q '^permissions:' "$f" || { gap permissions "$f: no top-level permissions"; ok=0; }; done
  [ $ok -eq 1 ] && pass permissions "$wf"
  ok=1
  for f in ci preview; do [ -f $wf/$f.yml ] && ! grep -q 'cancel-in-progress: true' $wf/$f.yml && { gap concurrency "$wf/$f.yml: cancel-in-progress is not true"; ok=0; }; done
  [ -f $wf/release.yml ] && ! grep -q 'cancel-in-progress: false' $wf/release.yml && { gap concurrency "$wf/release.yml: cancel-in-progress is not false"; ok=0; }
  [ $ok -eq 1 ] && pass concurrency "$wf"
  co=$(grep -cH 'actions/checkout@' $wf/*.yml | awk -F: '{s+=$NF} END {print s+0}' || true); pc=$(grep -cH 'persist-credentials: false' $wf/*.yml | awk -F: '{s+=$NF} END {print s+0}' || true)
  [ "$pc" -ge "$co" ] && pass credentials "$wf" || gap credentials "$wf: $co checkouts, $pc with persist-credentials: false"
  sinks=$(grep -nHE '\$\{\{ *github\.event\.(pull_request|issue|comment|review|head_commit|commits|inputs)' $wf/*.yml || true)
  bad=$({ printf '%s\n' "$sinks" | grep -E '[[:space:]-]run:' || true; printf '%s\n' "$sinks" | grep -vE '^[^:]+:[0-9]+:[[:space:]]+[A-Za-z_-]+: ' || true; } | sed '/^$/d' | sort -u)
  [ -z "$bad" ] && pass injection "$wf" || gap injection "$(hits "$bad"): event data outside env:"
fi

# releasing
if [ ! -f RELEASING.md ]; then gap releasing "RELEASING.md: missing"
elif grep -qiE 'keyless|cosign\.pub' RELEASING.md && grep -qi 'provenance' RELEASING.md; then pass releasing RELEASING.md
else gap releasing "RELEASING.md: must name the signing mode (keyless or cosign.pub) and the provenance status"; fi

# renovate: the pins are Renovate's, bumped through the mise manager and merged on green.
if [ "$platform" = gitlab ]; then skip renovate "GitLab"
elif [ ! -f renovate.json ]; then gap renovate "renovate.json: missing"
elif python3 -c 'import json,sys; d=json.load(open("renovate.json")); sys.exit(0 if "mise" in d.get("enabledManagers", []) and any(r.get("automerge") is True and "mise" in r.get("matchManagers", []) for r in d.get("packageRules", [])) else 1)' 2>/dev/null; then pass renovate renovate.json
else gap renovate "renovate.json: the mise manager must be enabled and automerged (references/renovate.json)"; fi

# gate
if [ $gate -eq 0 ]; then skip gate "--no-gate"
elif out=$(make check 2>&1); then pass gate "make check"
elif echo "$out" | grep -q 'not found; run'; then skip gate "$(echo "$out" | grep -o "error: [a-z-]* not found" | head -1)"
else gap gate "make check failed: $(echo "$out" | tail -1)"; fi
exit $status
