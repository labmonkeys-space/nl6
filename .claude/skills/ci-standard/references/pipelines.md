# Pipeline standard

Pipelines are thin shims over `make`.
Each repo has one home platform: GitHub, Forgejo or GitLab.

## Quality gates

Tier 1 runs on every PR and every push to main.
All Tier 1 checks are required to merge.

| Gate | Runs | Platform-native? |
|---|---|---|
| Check | `make check` | No. One job so the four steps share a cache and a checkout. |
| Commit lint | `make commitlint` | No. Same script on all platforms. |
| Dependency review | New dependencies against known vulnerabilities and a license allowlist | GitHub: `dependency-review-action`. GitLab: dependency scanning template. Forgejo: `make audit`. |
| Secret scan | Committed secrets | GitHub and GitLab: native push protection. Forgejo: `gitleaks` inside `make lint`. |

Tier 2 runs on push to main and on a weekly schedule.
Tier 2 does not block PRs.

| Gate | Runs |
|---|---|
| SAST | GitHub CodeQL where the language is supported, GitLab SAST template, Forgejo `make sast`. |
| Scorecard | OpenSSF Scorecard, public GitHub repos only. |
| Container scan | `make image-scan`. Release and preview scan again before they push, see "Release flow". |

Binding rules:

- Tier 1 jobs are defined once per platform in a reusable unit.
- The unit is a `workflow_call` workflow on GitHub and Forgejo, and a `.gitlab/ci/gates.yml` include on GitLab.
- The ci, preview and release pipelines all call that unit.
- No copy-pasted gate jobs.
- Release and preview jobs depend on the gates job.
- Nothing publishes on red.
- Branch protection on main requires the Tier 1 checks by name.
- The job names are `check`, `commitlint` and `audit`, identical on every platform.
- `actionlint` and `zizmor` run inside `make lint`, so Actions hygiene is enforced on every PR rather than by review.

## Tool provisioning

Every job provisions tools in one step.
Install mise pinned to `v2026.10.8`, unless the runner image already carries that version:

```sh
[ "$(mise --version 2>/dev/null | cut -d' ' -f1)" = "${MISE_VERSION#v}" ] || curl -fsSL https://mise.run | MISE_INSTALL_PATH=/usr/local/bin/mise sh
```

Set `MISE_VERSION` in the environment of that step.
On the no42 Forgejo runners the job images carry mise and the pinned tools ("Job images" in `makefile.md`), so the step and `make setup` install nothing there.
The install step carries a `# nosemgrep:` annotation for the curl-pipe-shell rule, because the installer is pinned by `MISE_VERSION` and verifies the binary checksum.
Then run `make setup` with `MISE_IDIOMATIC_VERSION_FILE_ENABLE_TOOLS=go,node,rust` set, and with the optional repository secrets `MISE_GITHUB_TOKEN` (a GitHub token for mise's release lookups past the anonymous rate limit) and `GIT_TOKEN` (a read token for git dependencies hosted on the instance) in the step's `env`; both are empty unless the repository defines them.
That lets mise read `go.mod`, `.nvmrc` and `rust-toolchain.toml`.
Put the mise shims on `PATH` for the steps that follow.
Release and preview jobs restore no cache.

Renovate owns the tool pins: `renovate.json` (from `references/renovate.json`) enables the `mise` manager with automerge, so a bump merges once the gates pass on its pull request; the gates are the only guard, a release age would hold a bump frozen and conflicting for days. A regex custom manager covers the one pin outside a manifest, the blitsbom report image the Forgejo release workflow runs from a `run:` step; it is not automerged, because `make check` never runs that image.
Branch protection on `main` must require the `check`, `commitlint` and `audit` statuses before the rule is enabled: without it, Forgejo's platform automerge merges the pull request the moment it opens, before any check has run (seen on cicd-images#15).

## Pipeline layout

Four pipelines plus the shared gates unit.
Same job names and triggers everywhere.

| Pipeline | Trigger | Jobs |
|---|---|---|
| gates | called, never triggered directly | `check`, `commitlint`, `audit` |
| ci | PR, push to main | gates, then Tier 2 scanners on main only |
| preview | push to main | gates, then `make release-build`, push the `rc` image (`make image-push` on GitHub and Forgejo, which scans; `make image image-scan` on GitLab), refresh rolling `preview` prerelease if the repo ships binaries |
| release | tag `v*.*.*` | gates, then `make release-build`, push the image (`make image-push` on GitHub and Forgejo, which scans; `make image image-scan` on GitLab), sign, SBOM, SBOM report, provenance, release (a draft on GitHub) |

The `check` and `audit` jobs restore the same cache (the paths from `make cache-info`, keyed by the lockfiles and `mise.toml`), so the second job of a run and every later run start with the compiled dependencies.
A changed lockfile or pin misses the exact key and falls back through `restore-keys` to the newest cache with the same lockfiles, then to any cache of the runner, so it starts warm and saves under its own key.
Mise's data directory is not cached: the tools come from the job image, and a repository that pins past the image installs them in the job.
A repository whose ecosystems cache nothing (container only) skips the cache step.

File locations:

- GitHub: `.github/workflows/gates.yml`, `ci.yml`, `preview.yml`, `release.yml`. `gates.yml` is a `workflow_call`.
- Forgejo: `.forgejo/workflows/` with the same four files.
- GitLab: `.gitlab-ci.yml` with stages `gates`, `test`, `scan`, `preview`, `release`.
- The `test` stage is there for the included GitLab templates.
- GitLab gate jobs live in `.gitlab/ci/gates.yml` and are pulled in by `include:`.

Forgejo amendment:

- Actions that exist on github.com keep short `uses:` names such as `actions/checkout@<sha>`. The runner resolves them through `DEFAULT_ACTIONS_URL`, and the SHAs are identical to the GitHub ones and exist on `code.forgejo.org`.
- An action that lives only on code.forgejo.org is named with its host, `https://code.forgejo.org/actions/forgejo-release@<sha>`, so Renovate resolves it there instead of failing the lookup on github.com. actionlint accepts only `owner/repo@ref`, so `mk/common.mk` ignores that one message for `code.forgejo.org` URLs; a URL on any other host still fails `make lint`.
- Actions that do not run on Forgejo are listed with their substitute in the Forgejo reference.
- Jobs run on the label of the repository's first ecosystem: `go-26.04`, `rust-26.04`, `maven-26.04`, `python-26.04`, `node-26.04` or `container-26.04`, else `ubuntu-26.04`. Apply mode writes it; the references keep `ubuntu-26.04`. `.forgejo/actionlint.yaml` lists the labels for actionlint.
- `actions/cache` needs the runner's built-in cache server; without it every job starts cold.
- A squash merge in the web UI takes its commit message from `.forgejo/default_merge_message/SQUASH_TEMPLATE.md`, which apply mode writes with the `Signed-off-by` of the applying maintainer, so the push to `main` passes commitlint. A different merger edits the trailer in the merge box.

GitHub amendment:

- For a container-only repo, apply mode removes the `codeql` job from `ci.yml`, because CodeQL finds no language there.

GitLab amendments:

- GitLab has no draft releases.
- The release job creates the release with the notes "Release notes pending." and the human edits them.
- GitLab cache keys are static.
- The cache is keyed on `$CI_COMMIT_REF_SLUG` and lives in `$CI_PROJECT_DIR/.cache/`.
- Jobs that need a Docker daemon use a `docker:28-dind` service.
- The GitLab preview is image-only.
- It pushes an `rc` image on the default branch.
- It has no rolling prerelease and does not sign the `rc` image.

The `check` job checks out the full history, because `git describe` needs the tags for `VERSION` and ecosystem checks such as `buf breaking` compare against `origin/main`.

## Hygiene rules

Applied to every platform:

- Actions pinned to a full commit SHA with the exact version in a trailing comment.
- Never a tag, never a major-only comment.
- Least-privilege permissions declared per job.
- A job-level block replaces the top-level one, so every job that checks out lists `contents: read`.
- Concurrency group with `cancel-in-progress: true` on ci and preview, `false` on release.
- `timeout-minutes` on every job.
- Runner image pinned, for example `ubuntu-24.04`, never `latest`.
- No user-controlled event data interpolated into shell.
- Route such data through `env:` and quote it.
- `persist-credentials: false` on checkout unless a later step pushes.
- Cache keys on the lockfile hash named by the ecosystem include.
- `build/` and `dist/` are never cached.

GitLab equivalents:

- `image:` pinned by digest.
- `project:` and `remote:` includes pinned to a commit SHA, by `ref:` for `project:` and in the URL for `remote:`.
- `template:` includes ship with the GitLab instance and cannot be pinned by `ref:` SHA.

## Release flow

Versioning:

- SemVer, derived from Conventional Commits since the last tag.
- A breaking change bumps major, `feat` bumps minor, anything else bumps patch.
- The version lives in the git tag.
- Manifests that carry a version are bumped in a `chore(release): vX.Y.Z` PR before tagging.
- That way the tagged tree self-reports correctly.

Trigger:

- Push of an annotated tag `vX.Y.Z` on the merged bump commit.
- Prerelease tags such as `v1.2.0-rc1` match the same glob.
- They publish as prerelease and never move `latest`.

Outputs on every platform:

- `dist/` from `make release-build`, with `checksums.txt`.
- A container image at the platform registry tagged `X.Y.Z`.
- On GitHub and Forgejo the image is one manifest list for `PLATFORMS` from `make image-push`, signed on its digest.
- GitHub runners build the foreign platform through QEMU, which `docker/setup-qemu-action` installs.
- The image is scanned before it is pushed, with the flags of `make image-scan`.
- On GitLab `make image-scan` runs between `make image` and `docker push`.
- On GitHub and Forgejo `make image-push` scans every platform in `PLATFORMS` from its builder's cache and pushes from that cache, so the scanned layers are the pushed layers.
- That holds while every build of the recipe resolves the same inputs, so base images are pinned by digest.
- trivy's secret scanner runs too, and a secret it finds in the image stops the job the same way.
- A finding or a trivy error stops the job.
- On GitHub and Forgejo nothing is pushed, signed or released.
- On GitLab the image is not pushed, but the release and its signed files are still published, because `release-build` and `release` are other jobs.
- No switch turns the scan off.
- A dated entry in `.trivyignore` at the repository root accepts a finding.
- A release the scan stopped is cut again as the next patch version.
- The tag stays where it is.
- Stable tags also get `X.Y` and `latest`.
- On GitHub and Forgejo those two tags are pushed last, after the release exists.
- The registry is `ghcr.io` on GitHub, the project registry on GitLab and the package registry on Forgejo.
- An SBOM in CycloneDX JSON from `make sbom` (`cargo cyclonedx` for Rust repositories, `syft` otherwise, supplier set from the repository owner), attached to the release.
- A human-readable SBOM report, `<name>-<version>-sbom.html`, generated from that SBOM with blitsbom and attached to the release.
- GitHub: the `no42-org/blitsbom` action, SHA-pinned like every other action, with `sbom` pointing at the syft output.
- Forgejo and GitLab: the matching generator image, with the SBOM copied into the container and the report copied out (no bind mount, because the daemon may not see the job's filesystem), `ghcr.io/no42-org/blitsbom:report-<version>` run directly, with `--project` and `--version` passed in.
- The generator fails on an unparseable SBOM, so a broken SBOM fails the release instead of shipping.
- Signatures on `checksums.txt` and the image.
- GitHub and GitLab: cosign keyless with OIDC.
- Forgejo: key-based `cosign sign-blob` with the private key in CI secrets and `cosign.pub` committed to the repo.
- Forgejo: the job token logs in to the package registry but cannot push, so image pushes use the repository secrets `REGISTRY_USERNAME` and `REGISTRY_TOKEN` (a user with package write) and fall back to the job token without them.
- Build provenance on GitHub via `actions/attest-build-provenance`.
- GitLab and Forgejo skip provenance and `RELEASING.md` says so.
- GitHub: a draft release with artifacts attached.
- The human publishes it after curating notes with the `repo-maintainer` release-notes template.
- Forgejo and GitLab: no draft state.
- The release is published at once with the notes "Release notes pending." and the human edits them with the same template.

Preview path:

- Every push to main overwrites a single `rc` image tag.
- The `rc` image is scanned before the push, the same way as a release image, so a finding shows up before a tag is cut.
- On GitHub and Forgejo, repos that ship binaries also refresh a rolling `preview` prerelease.
- GitLab publishes only the `rc` image.
- Neither touches `latest` or a stable version tag.
A repository that wants no rolling prerelease sets the Actions variable `PREVIEW_RELEASE` to `false`; the `rc` image is unaffected.

Boundary:

- `release-build`, `image`, `image-scan` and `image-push` are the only targets the release and preview jobs build and scan with.
- Signing, the SBOM report, provenance and publishing stay in the pipeline; the SBOM itself is `make sbom`, because its generator depends on the ecosystem.
- They need platform credentials or run after the artifacts exist.

## Commit range

`commitlint` checks a range of commits.

- `pull_request`: `origin/<base>..HEAD`.
- Push: `<before>..<sha>`.
- Tag push: `HEAD~1..HEAD`, because `before` is zero on a tag push.
- A push whose `before` is forty zeros, such as a new branch, falls back to `HEAD~1..HEAD`.

Commits authored by Renovate or Dependabot (`renovate@`, `dependabot@`, or a `[bot]@users.noreply.` address) need no `Signed-off-by`: a bot cannot certify the DCO.
The subject check still applies to them, and the squash merge carries the merging human's `Signed-off-by` onto the default branch.

Merges must keep the commit trailers, because the push to the default branch lints the merged commits.
GitHub's squash merge carries the commit bodies by default, so the trailers survive.
Forgejo's squash merge defaults to the pull request title alone, so paste the body with the `Assisted-by` and `Signed-off-by` trailers into the squash message, or pass it as `MergeMessageField` on the API (see `forgejo/substitutes.md`).
A squash commit without them fails `commitlint` on that push to main; the next signed push is green again.

## Platform matrix

| Capability | GitHub | Forgejo | GitLab |
|---|---|---|---|
| Dependency review | `dependency-review-action` | `make audit` | dependency scanning template |
| Secret scan | native push protection | `gitleaks` inside `make lint` | native push protection |
| SAST | CodeQL where the language is supported | `make sast` | SAST template |
| Scorecard | OpenSSF Scorecard, public repos | none | none |
| Signing | cosign keyless (OIDC) | cosign key-based, `cosign.pub` in repo | cosign keyless (OIDC) |
| Provenance | `actions/attest-build-provenance` | none | none |
| Release object | draft release | release with notes "Release notes pending." | release with notes "Release notes pending." |
| Registry | `ghcr.io` | package registry | project registry |
