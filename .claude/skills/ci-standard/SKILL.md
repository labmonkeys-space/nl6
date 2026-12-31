---
name: ci-standard
description: Use when asked to set up CI for a repository, bring a repo onto the CI standard, set up the release pipeline, write GitHub Actions, Forgejo Actions or GitLab CI pipelines, add a Makefile contract so CI only calls make targets, make `make check` the PR gate, add an ecosystem (Go, Rust, Maven, Gradle, Python, Node, container) to a repo's Makefile, check whether a repo follows the standard, or when repo-maintainer delegates the Makefile contract audit.
---

# CI Standard

One root `Makefile` plus `mk/<ecosystem>.mk` includes is the only interface CI uses.
`make <target>` on a laptop runs the same recipe as the CI job.

`references/mk/` holds the root Makefile, the includes, `commitlint.sh` and `mise.toml`, the tool set with initial pins. `references/makefile.md` is the contract: public targets, variables, per-ecosystem prerequisites. Read it before either mode.

`references/pipelines.md` is the pipeline and release standard. `references/github/`, `references/forgejo/` and `references/gitlab/` hold the pipeline files and the `RELEASING.md` template per platform. `repo-maintainer` owns the GitHub-only operations: branch protection, labels, Dependabot and release notes.

## Pick a mode

| Request | Mode |
|---|---|
| "set up CI", "bring onto the standard", "set up the release pipeline", "add Rust to the build" | Apply |
| "is this repo on the standard", "audit the Makefile", audit item from `repo-maintainer` | Audit |

## Apply

1. **Detect ecosystems** from manifests in the repo root. `go.mod` is `go`, `Cargo.toml` is `rust`, `pom.xml` is `maven`, `build.gradle` or `build.gradle.kts` is `gradle`, `pyproject.toml` is `python`, `package.json` is `node`, `buf.yaml` is `buf`, `Containerfile` or `Dockerfile` is `container`. Pick the artifact name: the binary name, the Maven `artifactId` or the Gradle project name.
2. **Run the installer.** `bash scripts/apply.sh -n <name> [-p github|forgejo|gitlab] <repo>`. It prints `platform:`, `ecosystems:` and `name:`, one `wrote`, `kept` or `moved` line per file, then an `open:` block. Check the first three lines. Exit 2 means `origin` does not name the platform (pass `-p`) or the name is not `[A-Za-z0-9._-]`. Existing pipeline files and `RELEASING.md` print `kept ... (differs; -f overwrites)`. Pass `-f` only after reading the diff. Without an `origin` remote, replace `<owner>/<repo>` and `<image>` in `RELEASING.md` by hand.
3. **Merge `Makefile.orig`** when `apply.sh` printed `moved`. Its extra targets go below the `include` line of the new root Makefile. Drop targets that duplicate a public target. Done when `Makefile.orig` is deleted.
4. **Meet the ecosystem prerequisites** under "Per-ecosystem notes" in `references/makefile.md`. Done when every file and configuration item under the repo's ecosystem headings exists in the tree. Items marked optional are not required. `make setup` installs the named tools in step 6.
5. **Platform setup.** The `open:` block of the `apply.sh` output lists the platform steps. Forgejo needs a cosign key pair and a committed `cosign.pub`. GitLab needs the container registry enabled.
6. **Prove it.** Run `make setup`, then `make check`, then `make release-build`. Done means `make check` exits 0, `build/reports/` holds JUnit XML, and `dist/` holds the artifacts plus `checksums.txt`. `make lint` inside `make check` proves the workflow files pass `actionlint` and `zizmor`. A `require` failure that repeats after `make setup` means mise is not on `PATH`. Prefix the targets and `bash scripts/audit.sh` with `mise exec --`. Finish with the audit below. Done means no `gap` line and `pass gate`. A `skip gate` means the gate never ran.
7. **Report** the ecosystems, the files written, the prerequisites added, and the open items.

## Audit

Run `bash scripts/audit.sh [--no-gate] <repo>`. It prints one `pass`, `gap` or `skip` line per row, and exits 1 on any gap. Report the lines as printed. A gap may list several `file:line` hits. `--no-gate` skips `make check`. With no pipeline files, `gates-unit` is a gap and the other pipeline rows are `skip`.

Makefile rows:

| Row | Pass condition |
|---|---|
| `root-makefile` | Differs from `references/mk/Makefile` only in `ECOSYSTEMS :=`, `NAME ?=` and lines below `include`. |
| `includes` | Every `mk/` file the ecosystems need is byte-identical to the reference. |
| `ecosystems` | The manifests from Apply step 1 equal `ECOSYSTEMS`. |
| `pins` | Each ecosystem's pin file from `references/makefile.md` exists. |
| `tool-versions` | `mise.toml` names every tool of the reference filtered to the ecosystems, each with a concrete version; no `.tool-versions` remains. Any other tool may follow, pinned the same way. Versions are the repository's, Renovate bumps them. |
| `renovate` | `renovate.json` enables the `mise` manager and automerges it. |
| `prerequisites` | Apply step 4 holds. |
| `ignores` | `.gitignore` covers `build/` and `dist/`. |

Pipeline rows (GitLab skips the rows marked `*`):

| Row | Pass condition |
|---|---|
| `gates-unit` | The gates file exists and is a reusable unit. |
| `callers` | `ci`, `preview` and `release` call the gates unit. GitLab includes it. |
| `depends` | Preview and release jobs need the gates. GitLab runs the gates stage first. |
| `pinned-uses` | Actions are pinned to a SHA with a full version comment. GitLab images are pinned by digest. |
| `runner`* | No `runs-on` label uses `latest`. |
| `timeouts` | Every job sets a timeout. |
| `permissions`* | Every workflow sets top-level `permissions`. |
| `concurrency`* | CI and preview cancel in progress. Release does not. |
| `credentials`* | Every checkout sets `persist-credentials: false`. |
| `injection`* | Event data reaches scripts only through `env:`. |
| `releasing` | `RELEASING.md` names the signing mode and the provenance status. |
| `gate` | `make check` exits 0. |

An audit never runs `make setup`. A missing tool makes `gate` a `skip` naming the tool, not a gap.

## Common mistakes

- Setting `NAME` from the directory in a Maven or Gradle repo. The jar glob then matches nothing and `build` fails.
- Copying the reference `mise.toml` unfiltered. A Go repo then installs `cargo-audit` and `pip-audit` on every `make setup`.
- Editing a version in `mise.toml` by hand to match the reference. The reference carries initial pins; Renovate owns the repository's.
- Editing a `mk/*.mk` inside a repo to fix a recipe. The fix belongs in `references/mk/` and lands in every repo on the next apply. Run `bash scripts/test.sh` in this skill after changing a reference file.
- Writing pipeline jobs that run `go test` or `npm test` directly. A CI step calls a `make` target and nothing else.
- Restoring a cache in a release or preview job. Publishing jobs build from a clean runner.
