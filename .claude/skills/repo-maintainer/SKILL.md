---
name: repo-maintainer
description: Audit and fix a GitHub repository against maintainer standards (DCO/AI-contribution policy, RELEASING.md, tag-driven release pipeline with GHCR images, quality gates, Dependabot/Renovate, code scanning, SBOM/provenance, README/CLAUDE.md hygiene, issue-driven PRs, labels, repo settings), cut releases with curated notes and cosign-signed artifacts, triage issues, shepherd dependency-update PRs, report repo health, and clean up stale branches. The Makefile contract, pipeline layout and Actions hygiene are delegated to the `ci-standard` skill. Use when asked to audit a repo, bring a project up to standard, set up release/CI pipelines, create/publish a release, triage issues, handle Dependabot/Renovate PRs, check repo health, or prune old branches.
---

# GitHub Maintainer

Six modes. Pick from the request:

- **Audit mode** — "audit this repo", "bring it up to standard", "set up releases/CI": walk the checklist below, report each item as ✅ pass / ❌ gap with evidence (file + line or missing file), then offer to fix the gaps. Fix in small, separately-committable units.
- **Release mode** — "cut a release", "release vX.Y.Z", "publish": follow the release procedure below.
- **Triage mode** — "triage this repo", "clean up the issues": follow the triage procedure below.
- **Dependency-PR mode** — "handle the Dependabot PRs", "shepherd dependency updates": follow the dependency-PR procedure below.
- **Health-report mode** — "how is this repo doing", "repo health": follow the health-report procedure below.
- **Branch cleanup mode** — "clean up branches", "prune stale branches": follow the branch cleanup procedure at the end.

Workflow files, the Makefile contract and the release pipeline come from the `ci-standard` skill: its apply mode writes them and its audit mode checks them. Use it for every item marked "ci-standard" below, and keep its two rules in anything you write yourself: every `uses:` pinned to a commit SHA with the full version in a comment, and every CI step calling a `make` target. Repo-level templates that are not pipelines (Dependabot, labels, `.gitignore`, the `AGENTS.md` comments section, `CONTRIBUTING.md`, PR template) live in [references/templates.md](references/templates.md).

## Audit checklist

### 1. AI contribution & DCO

- `CONTRIBUTING.md` exists and documents: DCO sign-off required (`git commit -s`, `Signed-off-by` from a human identity), and the AI-assistance policy — AI-assisted commits carry an `Assisted-by: <Agent>:<model>` trailer, and the human signer remains responsible for review and license compliance.
- `.gitignore` contains an `# AI tools` block excluding AI working directories (`_bmad-output/`, `_bmad/`, `openspec/`, `.claude/settings.local.json`, and any others found in the working tree).

### 2. RELEASING.md

Exists and documents, accurately for *this* repo: versioning scheme (SemVer from Conventional Commits), how a release is triggered (push a `vX.Y.Z` tag), what the pipeline produces (binaries, container images, SBOM), where artifacts land (GitHub Release, GHCR), the container tagging scheme (§4), and how to verify cosign signatures (§12). If the pipeline changes, this file changes in the same PR. The `ci-standard` audit row `releasing` grades the signing-mode and provenance statements.

### 3. Release pipeline (ci-standard)

Delegated: the tag-triggered release, the preview path and the gate dependency are defined by `ci-standard` (`references/pipelines.md` there, "Release flow"); its audit rows `callers`, `depends` and `concurrency` grade this item, and the `rc`/`latest` tagging rules stay in §4 and §5.

### 4. Container images — releases

- Images publish to `ghcr.io/<owner>/<repo>`.
- A `vX.Y.Z` tag produces image tags `X.Y.Z`, `X.Y`, and moves `latest`. `latest` is a **floating tag that always equals the most recent released version** — it is never written by main/preview builds.

### 5. Container images — main

- Main builds push a single mutable `rc` tag that **overwrites** the previous one (no per-commit tags) to save registry space — that overwrite *is* the space control.
- Flag as a **defect** any blanket untagged-version cleanup (`actions/delete-package-versions` with `delete-only-untagged-versions: true`): multi-arch images are a tagged manifest list plus untagged per-architecture children, so pruning untagged versions breaks already-published releases. Pruning, if truly needed, must target `rc`-only versions with a `min-versions-to-keep` floor.

### 6. Quality gates (ci-standard)

Delegated: `make check` and the reusable gates unit come from `ci-standard` (audit rows `gates-unit`, `callers`, `depends`); what stays here is branch protection on `main` requiring the checks `check`, `commitlint` and `audit` by name (`gh api repos/{owner}/{repo}/branches/main/protection` to verify; fix via `gh api -X PUT` or point the user to Settings if permissions are missing).

### 7. Dependency updates

Exactly one of Dependabot or Renovate is configured. Choose:

- **Renovate** if the org already uses it (a `renovate.json` in sibling/org repos), the repo is a monorepo, or grouped/scheduled updates are wanted.
- **Dependabot** (`.github/dependabot.yml`) otherwise — the GitHub-native default.

Whichever is chosen MUST cover the `github-actions` ecosystem so SHA pins (+ version comments) stay current, plus every package ecosystem present (cargo, npm, gomod, pip, docker, …).

### 8. Code quality & security scanning

- CodeQL for languages CodeQL supports: the `codeql` job in the `ci-standard` ci workflow (removed by its apply mode for container-only repos).
- `dependency-review-action` on PRs.
- Secret scanning + push protection enabled (`gh api repos/{owner}/{repo} --jq .security_and_analysis`; enable via API or flag for the user if admin rights are missing).
- Private vulnerability reporting enabled (`gh api repos/{owner}/{repo}/private-vulnerability-reporting`), and a `SECURITY.md` pointing reporters at it.
- Public repos: the OpenSSF Scorecard job in the `ci-standard` ci workflow, an external auditor grading much of this same checklist; treat its findings as audit input.

### 9. README.md

Order and content: project name + one-sentence pitch; badges (CI status, latest release, license) right under the title; a short "what/why" paragraph; Quick Start that works via copy-paste (install + minimal usage); links out to deeper docs (RELEASING.md, CONTRIBUTING.md) instead of inlining them; License section naming the license. No stale badges, no commands that no longer exist — spot-check every command against the repo.

### 10. Issues & PRs

- Enhancements/bugs are tracked as GitHub issues; work starts from an issue, not a drive-by PR.
- `.github/ISSUE_TEMPLATE/` has at least bug + enhancement forms; `.github/pull_request_template.md` contains a `Closes #<issue>` line so merged PRs auto-resolve their issue.
- When *you* open a PR in a standards-compliant repo: ensure an issue exists first (create one if needed) and reference it with a closing keyword.

### 11. CLAUDE.md / AGENTS.md

One of the two exists (prefer `AGENTS.md` with a one-line `CLAUDE.md` pointing to it — `@AGENTS.md` — for multi-tool compatibility; keep a plain `CLAUDE.md` if it's already established). Content best practices:

- Build/test/lint commands (the `make` targets), including how to run a single test.
- Architecture in a few sentences: the main modules and how data flows — only what's not obvious from the file tree.
- Project-specific conventions and gotchas an agent would otherwise get wrong.
- A `## Comments & Documentation` section holding the four rules from [references/templates.md](references/templates.md) ("AGENTS.md — Comments & Documentation"), verbatim. A missing section, a missing rule or a reworded rule is a gap. Fix it by adding the template block to whichever file holds the content (`AGENTS.md`, or the plain `CLAUDE.md`).
- Everything outside that section is short — target under ~60 lines. No generic advice ("write clean code"), no content that duplicates README, nothing an agent can trivially discover itself.

### 12. Signing & supply chain

- The release workflow signs all release artifacts (checksums file at minimum) and pushed container images with **cosign keyless** (GitHub OIDC: `id-token: write`, `cosign sign --yes` / `cosign sign-blob`).
- `RELEASING.md` shows the matching `cosign verify` command with the expected `--certificate-identity-regexp` (the repo's workflow ref) and `--certificate-oidc-issuer https://token.actions.githubusercontent.com`.
- The release workflow attaches a CycloneDX SBOM from syft and the blitsbom HTML report to the GitHub Release, and SLSA build provenance via `actions/attest-build-provenance` (`attestations: write`) for the artifacts, verifiable with `gh attestation verify`.

### 13. License

- A `LICENSE` file exists and maps to a known SPDX identifier.
- The SPDX identifier used in source-file headers (see the `source-headers` skill) matches the `LICENSE` file, as does the license named in the package manifest (`Cargo.toml`, `package.json`, …) and the README's License section. One license, four places, zero disagreements.

### 14. Repo settings, labels & community files

- Merge strategy is deliberate — default: **squash-merge only** (keeps main linear, one commit per PR) — and "Automatically delete head branches" is on. Check/fix via `gh api repos/{owner}/{repo}` (`allow_squash_merge`, `allow_merge_commit`, `allow_rebase_merge`, `delete_branch_on_merge`).
- Repo description and topics are set (`gh repo edit --description … --add-topic …`) so the repo is findable.
- A standard label set exists beyond GitHub defaults: `triage`, `good-first-issue`, `dependencies`, `breaking-change`, priority labels. Create missing ones with `gh label create`.
- Public repos: `CODE_OF_CONDUCT.md` and `SUPPORT.md` (where do questions go — issues, discussions, elsewhere) exist.

### 15. GitHub Actions hygiene (ci-standard)

Delegated: from the `ci-standard` skill directory (the sibling `general/ci-standard` of this skill, or wherever it is installed) run `bash scripts/audit.sh [--no-gate] <repo>` (`--no-gate` when the repo must stay untouched, since `make check` writes `build/` and `dist/`) and report its rows `pinned-uses`, `runner`, `timeouts`, `permissions`, `concurrency`, `credentials` and `injection` as this item, each with the evidence it prints; `make lint` runs actionlint and zizmor on every PR, so a repo without that gate is a gap.

### 16. Makefile contract (ci-standard)

Delegated: the same `audit.sh` run grades the Makefile layer (`root-makefile`, `includes`, `ecosystems`, `pins`, `tool-versions`, `prerequisites`, `ignores`, `gate`); report each row as pass or gap, and offer `ci-standard` apply mode to close the gaps.

## Release procedure (release mode)

1. **Preflight**: on `main`, clean working tree, up to date with origin; latest CI run on main is green (`gh run list --branch main --limit 1`). If audit-critical release infra is missing (release workflow, cosign), stop and fix that first.
2. **Version**: find the last tag (`git describe --tags --abbrev=0`), classify commits since then by Conventional Commit type — `BREAKING CHANGE`/`!` → major, `feat` → minor, else patch. Propose the version to the user.
3. **Curate release notes** — never a raw commit dump. Gather the commits with full bodies (`git log --format='%h %s%n%b' <last-tag>..HEAD`), the merged PRs (`gh pr list --state merged --limit 200 --search "merged:>=<last-tag-date>" --json number,title,labels,body`) and the issues they close since the last tag. Classify every item into a section with the mapping table in [references/release-notes.md](references/release-notes.md), then fill that file's template in its fixed order: header with compare link, TL;DR, breaking changes and deprecations with before/after snippets, features titled by outcome with a snippet, bug fixes as `[Component] Fixed issue where <trigger> caused <behaviour>. (#id)`, security with CVE id and severity, performance with numbers, maintenance with dependency bumps on one line. Drop empty sections. Write the TL;DR last. Read that file before writing the notes; the example in it is the target shape.
4. **Bump manifest versions**: update the version in every manifest that carries one (`Cargo.toml` + `Cargo.lock`, `package.json`, `pyproject.toml`, Helm `Chart.yaml`, …) to match the release — a `v0.4.0` tag on a tree whose `Cargo.toml` says `0.3.0` ships a binary that self-reports the wrong version. Commit as `chore(release): vX.Y.Z` (signed off, with trailers per convention). Main is protected in a standards-compliant repo (§6/§14), so land this **via a PR**, not a direct push: branch, push, `gh pr create`, merge once CI is green. The merged bump commit is what gets tagged.
5. **Confirm with the user**: show version + notes before anything is pushed. Tags and releases are outward-facing — do not push without explicit approval.
6. **Tag**: `git tag -a vX.Y.Z -m "vX.Y.Z"` on the merged bump commit (pull main first), then `git push origin vX.Y.Z`. This triggers the release workflow, which builds, signs, publishes images, and creates a **draft** release with the artifacts attached — do not try to create the release beforehand.
7. **Publish**: once the workflow is green, attach the curated notes and publish: `gh release edit vX.Y.Z --notes-file <notes> --draft=false`. Prerelease tags (`vX.Y.Z-rc1`) stay marked `--prerelease` and must not move `latest`.
8. **Verify**: watch the tag workflow to green (`gh run watch`), then confirm artifacts, the `checksums.txt.sigstore.json` bundle (cosign 3 writes one bundle, not `.sig` + `.pem`), SBOM, and provenance attestation are attached, GHCR shows `X.Y.Z` and (for a stable tag) a moved `latest`, and `cosign verify` passes on the new image. Report the evidence, not just "done".

## Triage procedure (triage mode)

Goal: every open issue is labeled, deduplicated, and either actionable or waiting on a named party. Sweep with `gh issue list --state open --limit 1000 --json number,title,labels,updatedAt,comments,author`. **`gh` defaults to 30 results** — always pass an explicit `--limit` (here and in every `gh issue/pr list` below), or a large backlog is silently truncated and reported as fully triaged. If the result hits the limit, page rather than pretending the rest don't exist.

1. **Label the unlabeled**: read each unlabeled issue, apply type (`bug`/`enhancement`/`question`) and any obvious priority/area labels from the repo's label set.
2. **Detect duplicates**: compare titles/bodies across open issues; for likely duplicates, comment linking the canonical issue and propose closing the newer one as duplicate.
3. **Flag the unanswered**: issues with no maintainer response in >30 days go on a "needs response" list for the user — draft a reply where the answer is clear from the codebase.
4. **Stale needs-info**: issues where the maintainer asked for information and got silence for >60 days are candidates to close with a polite "reopen if this still bites" comment.
5. **Curate `good-first-issue`**: tag small, well-scoped, low-context issues; ensure each has enough detail (repro/pointers) for a newcomer.
6. **Autonomy rails**: applying labels and posting duplicate-link comments is fine autonomously. **Closing issues and posting substantive replies always gets user confirmation first** — present the batch (issue, proposed action, draft comment) as one table and act on approval.
7. **Report**: counts (labeled, duped, flagged, closed) and the list of issues that need a human decision.

## Dependency-PR procedure (dependency-PR mode)

Goal: keep the Dependabot/Renovate queue near zero without rubber-stamping majors.

1. **Collect**: `gh pr list --state open --limit 200 --author app/dependabot` (and `app/renovate`), with `--json number,title,statusCheckRollup,labels`.
2. **Classify** each by bump type (patch/minor/major — from the title/branch) and CI status.
3. **Merge the safe set**: patch and minor bumps with green CI → squash-merge (`gh pr merge --squash`; add `--auto` only if auto-merge is enabled on the repo, otherwise gh errors out). Present the list first and merge on one approval for the whole batch — not one prompt per PR.
4. **Escalate majors**: for each major bump, read the linked release notes/changelog, summarize the breaking changes as they apply to *this* repo (search for actual usage of changed APIs), and recommend merge/hold. The user decides.
5. **Red CI**: rebase stale PRs (`@dependabot rebase` comment / `gh pr comment`); if genuinely failing, summarize why and flag — never merge red, never silently close.
6. **Report**: merged / escalated / failing, with links.

## Health-report procedure (health-report mode)

Read-only digest — no changes, just evidence. Useful standalone or on a schedule (pairs with `/loop` or a cron).

1. **Issue flow**: open count, opened vs closed in the last 30 days, median age of open issues, oldest untouched issue. (`gh issue list --limit 1000 …` — see the limit note in triage mode.)
2. **PR flow**: open count, median time-to-merge over the last 20 merged PRs (`gh pr list --state merged --limit 20 --json createdAt,mergedAt`), PRs waiting >7 days for review.
3. **CI health**: success rate and mean duration of the CI workflow (use the repo's actual workflow filename, not a hardcoded `ci.yml`) over the last ~50 runs: `gh run list --workflow <file> --limit 50 --json conclusion,startedAt,updatedAt,headSha,attempt`. Flaky-test suspects are SHAs with both a failed and a successful run — that needs `headSha` and `attempt` in the query, so don't drop them.
4. **Release cadence**: latest release, days since, unreleased commit count on main (`git rev-list --count <last-tag>..origin/main`) — nudge if there's substantial unreleased work.
5. **Dependency queue**: open bot PRs and their age (feed for dependency-PR mode).
6. **Deliver**: one compact report — number, trend arrow vs. the previous period where derivable, and at most three "worth acting on" bullets at the top. No wall of stats.

## Branch cleanup procedure (branch cleanup mode)

Goal: remove branches whose work is finished (merged) or abandoned (stale), locally and on origin. Never touch `main`/`master`, protected branches, the currently checked-out branch, or any branch with an **open** PR.

1. **Sync state**: `git fetch --prune origin` — this alone removes stale remote-tracking refs for branches already deleted on origin. Note it updates `origin/main` but **not** the local `main` ref, so compare against `origin/main` throughout; a local `main` that hasn't been checked out in weeks gives wrong verdicts.
2. **Classify local branches**:
   - *Merged*: `git branch --merged origin/main` (minus main/current).
   - *Squash-merged*: `git branch --merged` misses these. For each remaining branch, check for a merged PR from that head: `gh pr list --state merged --limit 100 --head <branch> --json number,mergedAt`. A branch with a merged PR counts as merged even though git says otherwise.
   - *Gone upstream*: `git branch -vv` lines marked `: gone]` — upstream was deleted (typically merged + auto-deleted on GitHub).
   - *Stale*: none of the above, last commit older than 90 days (`git for-each-ref --sort=committerdate refs/heads --format='%(refname:short) %(committerdate:iso)'`), and no open PR.
3. **Classify remote branches** the same way: `gh api repos/{owner}/{repo}/branches --paginate` (or `git for-each-ref refs/remotes/origin`), cross-checking each against merged/open PRs and last-commit age. Exclude protected branches (`gh api` reports `protected`).
4. **Present the plan before deleting anything**: one table — branch, local/remote, classification, last commit date, PR link if any, proposed action. Deleting branches is destructive (remote deletion especially); get explicit confirmation. For stale-but-unmerged branches, list the unmerged commit count (`git rev-list --count origin/main..<branch>`) so the user can spot work that would be lost — when in doubt, leave it and flag it.
5. **Delete**:
   - Local merged/gone: `git branch -d <branch>`; squash-merged needs `-D` (only after the merged-PR check in step 2 confirmed it).
   - Remote: `git push origin --delete <branch>` (or `gh api -X DELETE repos/{owner}/{repo}/git/refs/heads/<branch>`).
6. **Prevent recurrence**: if not already set, suggest enabling GitHub's "Automatically delete head branches" (`gh api -X PATCH repos/{owner}/{repo} -f delete_branch_on_merge=true`) and `git config fetch.prune true` locally.
7. **Report**: deleted vs kept (with reasons), and anything flagged for the user's judgment.
