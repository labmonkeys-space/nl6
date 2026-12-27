# Releasing nl6

There are only two things to know:

- **Stable releases are tag-driven.**
  Pushing a `vMAJOR.MINOR.PATCH` tag (e.g. `v0.3.2`) to `main` runs `.github/workflows/release.yml`.
  It runs the quality gates and builds the Linux amd64/arm64 simulator binaries, the cross-platform `nl6-reconcile` CLI, the `nl6-e2e` runner (Linux and macOS) and the `.deb`/`.rpm` packages.
  It **cosign-signs** the checksums file and the container image (keyless, via GitHub OIDC).
  It generates **SBOMs** for the simulator and for `nl6-e2e` with syft, each as SPDX JSON plus a self-contained HTML report, and **SLSA build provenance**.
  It creates a **draft** GitHub Release with everything attached, and pushes a multi-platform image to `ghcr.io/labmonkeys-space/nl6:<tag>` and the floating `:latest`.
  A maintainer then curates the notes, verifies the signatures, and **publishes** the draft.
  The public landing page advertises this version.
  **Prerelease tags** (`v…-rc1`, `-beta`, …) are excluded from the trigger.
  They never release and never move `:latest`.
- **Release candidates are `main`.** Every push to `main` runs
  `.github/workflows/ci.yml`, which (on success) publishes the floating
  Docker image `ghcr.io/labmonkeys-space/nl6:rc`. There are **no
  RC git tags, no numbered RCs, no pre-release GitHub Releases** — `:rc`
  always reflects the latest main and testers pull it to exercise
  unreleased work. The landing page is unaffected.

The docs site (`.github/workflows/docs.yml`) rebuilds after each successful
Release run so the landing-page hero eyebrow
(`v<stable-version> · Apache-2.0 · Go <minor>`) tracks the latest tag.

Values that used to drift between releases are now derived at build time:

| Value                               | Source                                  | Who updates it              |
| ----------------------------------- | --------------------------------------- | --------------------------- |
| App version on landing page         | `git describe --tags --abbrev=0`        | **automatic**               |
| Go version on landing page          | parsed from `go/go.mod`                 | **automatic**               |
| License on landing page             | constant in `docusaurus.config.ts`      | only on license change      |
| GitHub Release (draft)              | `softprops/action-gh-release` (`draft: true`) | **maintainer publishes** after curating notes + verifying signatures |
| Cosign signatures + SBOM + provenance | `release.yml` (cosign keyless, syft + blitsbom HTML report, attest-build-provenance) | **automatic**       |
| Docker `:latest` tag on GHCR        | pushed by `release.yml` on stable tag   | **automatic**               |
| Docker `:rc` tag on GHCR            | pushed by `ci.yml` on every main push   | **automatic**               |
| `.deb` / `.rpm` package version     | `APP_VERSION` (= tag) → `make packages` | **automatic**               |
| Nix package version                 | hardcoded in `deploy/packages/nix/package.nix` | **manual bump before tagging** (asserted in `release.yml`) |
| Helm chart `appVersion` / `version` | hardcoded in `deploy/helm/nl6-minion/Chart.yaml` | **manual bump before tagging** (not asserted) |
| Action usage examples (Marketplace listing) | `README.md`, `docs/reference/e2e-runner.md` | **manual bump before tagging** (asserted by `make marketplace-check`) |
| GitHub Marketplace listing          | root `action.yml` + the published release | **maintainer ticks the box** when publishing the draft |

The checklist below covers only what a human still has to decide or verify.

## When a tag produces no release

A tag push that fails a quality gate **skips** the publish jobs, so no GitHub
Release, image or artifact is created. The tag still exists, and
`https://github.com/labmonkeys-space/nl6/releases/tag/<tag>` renders a
normal-looking page for it — a tag page and a release page are hard to tell
apart at a glance. The Releases *list* only shows release objects, so the
failed tag simply never appears there, and `git describe --tags` on a fresh
clone reports it as the latest version. Three tags (`v0.28.1`, `v0.29.1`,
`v0.29.2`) sat in that state for up to two weeks because of this.

**If it happens:** fix the cause, delete the tag (`git push origin :refs/tags/<tag>`
and `git tag -d <tag>`), and re-tag on the commit that carries the fix. Leaving
the tag in place is what makes the next person believe the version shipped.

`.github/workflows/release-integrity.yml` reconciles tags against releases
weekly and opens a single issue when they disagree — for missing releases,
releases whose tag has been deleted, and releases carrying no assets. It
updates that issue in place and closes it when the findings clear, so an open
"Release integrity" issue always describes the current state. Run it on demand
with `workflow_dispatch`, or locally and read-only with
`make check-release-integrity`.

## Before you tag

1. **`main` is green.** Check the `CI` status on the most recent commit
   (`Release` only runs after a tag push, so it has nothing to report yet).
   Don't release on a red main.
2. **No release-blocking PRs open.** Skim
   [`gh pr list --repo labmonkeys-space/nl6`](https://github.com/labmonkeys-space/nl6/pulls)
   for anything labelled `release-blocker` or in-flight that should ship
   together with the tag.
3. **Pick a version.** Follow [SemVer](https://semver.org/):
   - `MAJOR` — breaking CLI flag or HTTP API changes
   - `MINOR` — new device types, new protocols, new flags that default off
   - `PATCH` — bug fixes, doc-only changes, no behavioural surprises
   Check the last tag with `git describe --tags --abbrev=0` and increment.
4. **Bump the Nix package version.** Run the release helper and commit the
   result to `main` **before** tagging:

   ```sh
   make set-nix-version APP_VERSION=vX.Y.Z
   git commit -s deploy/packages/nix/package.nix -m "chore(release): nix vX.Y.Z"
   ```

   This writes `X.Y.Z` into
   [`deploy/packages/nix/package.nix`](deploy/packages/nix/package.nix) from the
   same `APP_VERSION` the deb/rpm/Docker artifacts use — no hand-editing. Nix is
   the *only* package whose version isn't derived from the tag at build time (a
   flake can't read the git tag), so this string is committed; `release.yml`
   asserts it equals the tag and fails the release if it drifts. The `.deb`/
   `.rpm` and Docker versions need no edit. Note: `vendorHash` in the same file
   is **not** a release step — only touch it when `go.mod`/`go.sum` changes.

   In the same commit, set `appVersion` in
   [`deploy/helm/nl6-minion/Chart.yaml`](deploy/helm/nl6-minion/Chart.yaml) to
   `vX.Y.Z` **with** the `v` prefix, and bump the chart `version`. The chart
   pulls `nl6:<appVersion>` when `nl6.image.tag` is empty, and GHCR publishes
   only `v`-prefixed tags, so `X.Y.Z` pulls an image that does not exist.
   Nothing asserts this, and it drifted from v0.29.1 to v0.31.0 unnoticed.

   Also in the same commit, bump the Ansible collection
   ([`deploy/ansible`](deploy/ansible)) so it ships the same version:

   ```sh
   make set-ansible-version APP_VERSION=vX.Y.Z
   git add deploy/ansible
   ```

   This writes `X.Y.Z` into `galaxy.yml` `version` and the role default
   `nl6_version`. `make check-ansible` fails if the two differ. `release.yml`
   also fails the release if either differs from the tag.

   Move the `Unreleased` section of
   [`deploy/ansible/CHANGELOG.md`](deploy/ansible/CHANGELOG.md) under a new
   `X.Y.Z` heading in the same commit.

   Also in the same commit, move the action's usage examples to `vX.Y.Z`.
   The README is the body of the GitHub Marketplace listing, so an example left behind advertises a superseded release there.
   `make marketplace-check` names every stale line in `README.md` and `docs/reference/e2e-runner.md`, and `make test` runs it, so the bump PR fails until they match `galaxy.yml`.
   Lines in a blockquote are exempt: they are notes about the past.
5. **Optional: skim the auto-generated release notes.** On GitHub, draft a
   release against `main` without publishing to preview what
   `generate_release_notes: true` will produce. If the output is noisy (lots
   of `chore:` / `docs:` commits drowning out user-visible changes), plan to
   edit the notes post-publish.

## Cut a release

Annotated tags don't need their own sign-off — DCO is enforced per-commit on
`main`, not on the tag object.

```sh
# Fetch the latest main
git checkout main
git pull --ff-only

# Create an annotated tag (annotated, not lightweight — we want metadata)
git tag -a vX.Y.Z -m "vX.Y.Z"

# Push the tag to origin — this is what fires release.yml
git push origin vX.Y.Z
```

## Exercising pre-release changes

There is no separate RC release step. Every merge to `main` triggers
`ci.yml`, which on success publishes `ghcr.io/labmonkeys-space/nl6:rc`.
Testers who want the latest unreleased work pull:

```sh
docker pull ghcr.io/labmonkeys-space/nl6:rc
```

The `:rc` tag is always overwritten in place — it points at whatever `main`
last built successfully. There are no immutable pre-release tags; rollback
to a specific pre-release commit is via `@<sha256:...>` digest on the image
or by rebuilding from the corresponding `main` commit. `:latest` and the
landing page are never affected by pre-release activity. And should a
prerelease tag (`v…-rc1`, `-beta`, …) ever be pushed by accident, the Release
trigger's `!v*-*` filter ignores it — no release, no moved `:latest`.

## After you tag

Watch the two workflows that run in sequence:

1. **`Release`** (`.github/workflows/release.yml`) — triggered by the tag push.
   Builds binaries, creates the GH Release, publishes the Docker image. Expect
   ~5–10 min.
2. **`Docs`** (`.github/workflows/docs.yml`) — triggered via `workflow_run`
   after `Release` succeeds. Rebuilds the Docusaurus site and deploys to
   `gh-pages`. The landing-page hero eyebrow will now read `vX.Y.Z`.

The Release is created as a **draft** — review it, verify the artifacts, then
publish:

- [ ] The draft Release has the correct tag and attaches the binaries (`nl6-linux-amd64/arm64`, `nl6-reconcile-<os>-<arch>`, `nl6-e2e-<os>-<arch>` for linux and darwin), `.deb`/`.rpm`, `LICENSE`, `NOTICE` and `AUTHORS.md`, `checksums.txt` + `checksums.txt.cosign.bundle` (also attached as `checksums.txt.sigstore.json`, the same file under the name Scorecard recognises), `nl6.sbom.spdx.json`, and `nl6.sbom.report.html` (open it: it is the readable view of the SPDX JSON and needs no tooling), plus `nl6-e2e.sbom.spdx.json` and `nl6-e2e.sbom.report.html`.
- [ ] **Verify the signatures + provenance** (see the next section). Do this on
      the draft assets before publishing.
- [ ] **Product-SBOM sanity** — `nl6.sbom.spdx.json` describes the shipped binary, not the repo.
      Check: the main module `github.com/labmonkeys-space/nl6/go` carries the tag's version, no package has version `UNKNOWN`, there are zero npm packages, and no package has `licenseConcluded: NOASSERTION` (syft concludes cache-resolved modules; the main module, stdlib, and the file-root package are filled by `make sbom-curate`, which fails the release if they go missing).
      Run the same checks on `nl6-e2e.sbom.spdx.json`.
      It must list `gopkg.in/yaml.v3`, the one module the runner links and the simulator does not.
      Its file-root package name is `nl6-e2e-linux-amd64`, the simulator's pattern (`nl6-linux-amd64` from `dist/nl6-linux-amd64`).
      A local scan with syft 1.58.0 gave that name, and `scripts/curate-product-sbom.mjs` curated the result.
      The workflow pins an older syft, which has not yet scanned the runner in a release.
      If syft names it differently, `make sbom-curate` fails in the "Curate nl6-e2e SBOM licenses" step, before the draft release is created.
      The failure names the missing target.
      Then change the file-root entry in `scripts/curate-product-sbom.mjs` to the name syft gives, and tag a new patch release.
      Note `licenseDeclared` stays `NOASSERTION` on most Go modules by design — buildinfo carries no declarations — so grep the concluded field, not the whole file.
      The website has its own SBOM, retained as a workflow artifact (`nl6-website-sbom`) on each docs-deploy run — it is not a release asset and deliberately not published on the site.
- [ ] Curate the release notes.
      The auto-generated list is a starting point; trim `chore:`/`docs:`/deps noise down to user-visible highlights.
      Every merged PR labelled `breaking-change` (`gh pr list --state merged --label breaking-change`) gets an entry under **Upgrade notes**; its body carries the text to lift.
- [ ] `ghcr.io/labmonkeys-space/nl6:vX.Y.Z` and `:latest` both updated
      (check the "Packages" panel on the repo page).
- [ ] **List it on the GitHub Marketplace.**
      On the draft's edit page, tick "Publish this Action to the GitHub Marketplace" before publishing.
      GitHub validates `action.yml` there and shows what it rejects.
      The first time, an owner of `labmonkeys-space` must accept the GitHub Marketplace Developer Agreement on that page, and the account needs two-factor authentication.
      The box is per release: a release published without it is not the listing's latest version.
- [ ] **Publish** the draft.
      With release immutability enabled in the repository settings, publishing locks the release: its assets can no longer be changed or deleted, and its tag can no longer be moved or deleted.
      The title and notes stay editable.
      A tag of a deleted immutable release cannot be reused, so a mistake found after publishing ships as the next patch release.
      Check every asset on the draft first.

      ```sh
      gh release edit vX.Y.Z --draft=false --repo labmonkeys-space/nl6
      gh release verify vX.Y.Z --repo labmonkeys-space/nl6  # immutable releases only
      ```

      `gh release verify` checks the release attestation GitHub generates for an immutable release.

- [ ] <https://labmonkeys-space.github.io/nl6/> hero eyebrow shows
      `vX.Y.Z · Apache-2.0 · Go <minor>`. If the site didn't refresh,
      retrigger the docs workflow manually:
      `gh workflow run docs.yml --repo labmonkeys-space/nl6`.

## Verify a release

Signatures are **keyless** (Sigstore + GitHub OIDC); there is no long-lived
public key. Verification pins the signing identity to this repo's release
workflow and the GitHub Actions OIDC issuer.

```sh
IDENTITY='^https://github.com/labmonkeys-space/nl6/.github/workflows/release.yml@refs/tags/v.*$'
ISSUER='https://token.actions.githubusercontent.com'

# 1. Checksums file (cosign sign-blob, new bundle format). Then check the
#    artifacts against it. checksums.txt.sigstore.json is the same bundle and
#    verifies the same way.
cosign verify-blob checksums.txt \
  --bundle checksums.txt.cosign.bundle \
  --certificate-identity-regexp "$IDENTITY" --certificate-oidc-issuer "$ISSUER"
sha256sum -c checksums.txt

# 2. Container image (cosign sign).
cosign verify ghcr.io/labmonkeys-space/nl6:vX.Y.Z \
  --certificate-identity-regexp "$IDENTITY" --certificate-oidc-issuer "$ISSUER"

# 3. SLSA build provenance (binaries + image), via the GitHub attestation API.
#
# CAVEAT (gh 2.96.0, #343): `gh attestation verify` prints its human summary
# ONLY on a terminal. Redirect it, pipe it, or run it from a script and it
# exits 0 with zero bytes on both streams — indistinguishable from a broken
# command. Verification still ran; only the report is suppressed. So do not
# judge success by output: use --format json and extract the result, which
# prints in every context.
gh attestation verify nl6-linux-amd64 --repo labmonkeys-space/nl6 \
  --format json --jq '.[].verificationResult.statement.predicateType'
# -> https://slsa.dev/provenance/v1   (anything else, or a non-zero exit, is a failure)

gh attestation verify oci://ghcr.io/labmonkeys-space/nl6:vX.Y.Z --repo labmonkeys-space/nl6 \
  --format json --jq '.[].verificationResult.statement.predicateType'

# The full verification detail (verified identity, timestamps, all subjects)
# is in the JSON if you drop the --jq filter.
```

## Troubleshooting

**Release workflow failed halfway through.** Delete the tag and re-cut:

```sh
git push origin :refs/tags/vX.Y.Z   # delete remote tag
git tag -d vX.Y.Z                   # delete local tag
# fix the underlying issue, then tag + push again
```

Do **not** force-push over a tag whose Release was already published —
downstreams may have pulled binaries. Bump the patch version instead
(`vX.Y.Z+1`).

**Docs site shows the old version after release succeeded.** The docs workflow
is triggered by `workflow_run` which runs on the default branch context. If
`main` advanced past the release commit and the latest tag is no longer
reachable from `HEAD` (rare — would require a revert), `git describe --tags
--abbrev=0` could resolve to an earlier tag. Check
<https://github.com/labmonkeys-space/nl6/actions/workflows/docs.yml> for
the last docs run's resolved version, and retrigger manually with
`gh workflow run docs.yml` if needed.

**Need a hotfix release against an older minor.** This project currently does
not maintain release branches; all releases are cut from `main`. If that
changes, update this document.

## What is *not* a manual step

If you find yourself editing any of the following during a release, stop and
fix the automation instead — drift here is exactly what this document exists
to prevent:

- A version string hardcoded in `src/**` or `docs/**`. (The one sanctioned
  exception is `deploy/packages/nix/package.nix` — a flake genuinely cannot
  read the git tag, so its version is bumped by hand per step 4 above and
  guarded by a `release.yml` assertion.)
- A Go version hardcoded in any docs page (parse from `go/go.mod`).
- A `:latest` or `:rc` Docker tag pushed from a workstation.
- A pre-release Git tag (`-rc`, `-beta`, etc.). The `:rc` image is fed by
  main pushes in `ci.yml`; there is no corresponding tag to cut, and
  `release.yml`'s `!v*-*` trigger filter ignores one if it's pushed anyway.
