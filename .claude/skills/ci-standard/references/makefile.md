# Makefile contract

The root Makefile is the only interface CI uses.
`make <target>` on a laptop runs the same recipe as the CI job.

## Public targets

| Target | Contract |
|---|---|
| `help` | Default target. Lists public targets with one-line descriptions parsed from `##` comments. |
| `setup` | Installs or verifies the pinned toolchain and dev dependencies. Idempotent. On a Forgejo runner it hides the instance-only `GITHUB_TOKEN` from mise, so GitHub-facing tools do not fail with 401 and fall back to rate-limited anonymous calls; `MISE_GITHUB_TOKEN`, a repository secret the workflows pass, lifts the anonymous limit. |
| `fmt` | Rewrites code to canonical format. |
| `fmt-check` | Fails if `fmt` would change anything. No writes. |
| `lint` | Static analysis: the language linter, `actionlint` and `zizmor` on the `*.yml` and `*.yaml` files in `.github/workflows/` and `.forgejo/workflows/`, `gitleaks`, and repo-specific linters. |
| `test` | Unit and integration tests. Writes JUnit XML to `build/reports/`. |
| `build` | Compiles or packages for the host platform. Output under `build/`. |
| `check` | The PR gate. Runs `fmt-check lint test build` in that order. CI gate jobs call only this. |
| `commitlint` | Validates commits in the PR range: Conventional Commit subject, `Signed-off-by` present (dependency bots exempt), `Assisted-by` trailer well-formed if present. Runs `mk/commitlint.sh`. |
| `audit` | Dependency vulnerability check with the ecosystem tool: `govulncheck`, `cargo audit`, `pip-audit`, `npm audit`, `trivy fs` for Maven and Gradle. |
| `sast` | Static security analysis with `semgrep`. Used where the platform has no native SAST. Excludes `renovate-missing-minimum-release-age`, because the reference `renovate.json` sets no release age on purpose. |
| `release-build` | Cross-platform artifacts into `dist/`, named `<name>_<version>_<os>_<arch>.<ext>`, plus `dist/checksums.txt`. `VERSION` comes from the git tag. |
| `image` | Builds the container image locally. Tag from `VERSION`, default `dev`. |
| `image-push` | Builds `PLATFORMS`, scans each platform with `trivy`, then pushes one manifest list as `$(IMAGE):$(IMAGE_TAG)` and writes the digest to `build/image-digest`. Pushes nothing on a finding. Release pipelines only. |
| `image-scan` | Runs `trivy` against the image built by `image`. Release and preview pipelines run it before `docker push`. |
| `sbom` | CycloneDX JSON SBOM of the tree into `dist/<name>-<version>.cdx.json`: `cargo cyclonedx` for the rust ecosystem, `syft` with the name and version as the root component otherwise, and the supplier set from the origin URL's owner (`SBOM_SUPPLIER` overrides). |
| `clean` | Removes `build/` and `dist/`. |

## Layout

```
Makefile          # identical in every repo except the ECOSYSTEMS and NAME lines
mk/
  common.mk       # ecosystem-neutral recipes, always included last
  go.mk  rust.mk  maven.mk  gradle.mk  python.mk  node.mk  container.mk
  commitlint.sh
```

The root `Makefile` declares every public target as an empty double-colon rule with a `##` description.
A repo lists its ecosystems in one variable and the Makefile derives the include lines from it:

```make
ECOSYSTEMS := go container
```

Valid names are `go rust maven gradle python node buf container`.
Each name maps to `mk/<name>.mk`.

The second per-repo line is `NAME ?=`:

```make
NAME ?= hello
```

The template line is `NAME ?= $(notdir $(CURDIR))`, which falls back to the directory name.
Set it to the artifact name when that differs from the directory, because a CI checkout directory is not always named after the repo.
Maven and Gradle select the jar by `$(NAME)`, so it must equal the `artifactId` or the Gradle project name.
A multi-module Maven build sets `MAVEN_ARTIFACT` below the `include` line instead (see the maven notes), and `NAME` then only names the files in `dist/`.

`mk/common.mk` is always included last.
Its `lint` recipe (workflow lint and secret scan) then runs after the language linters.
Its `release-build` recipe calls `checksums`, which must run after every ecosystem has written its files to `dist/`.
Its `cache-info` reads `CACHE_PATHS` and `LOCKFILES`, which the ecosystem includes have already extended with `+=`.

Make runs the recipes of all included files for a target in include order, so `ECOSYSTEMS := go container` runs the Go `lint` and then the container `lint`.
A target that no included file implements stays a no-op, so a repo without Rust never needs a Rust stub.
`check` is the only target that has prerequisites and no ecosystem recipe.
Its prerequisites `fmt-check lint test build` run in that order.

The root `release-build` declaration has one recipe line, `@rm -rf dist`.
Root recipes run first, so every `release-build` starts from an empty `dist/` and stale artifacts never reach `checksums.txt`.
The root `setup` declaration runs `mise install` for the same reason: root recipes run first, so every tool from `mise.toml` and the idiomatic version files exists before an ecosystem's `setup` recipe (such as `rustup show` or `cargo fetch`) runs.
Without this, a runner image that lacks a toolchain fails `make setup` before mise can install it.

`make help` parses the `##` comment on each declaration in the root Makefile.

## Variables

The variables in this table use `?=`, so the environment or the command line overrides them.

| Variable | Default | Set by |
|---|---|---|
| `NAME` | The per-repo `NAME ?=` line, else the name of the current directory | Set the line in the root Makefile when the directory name is not the artifact name. Exported to recipes. |
| `VERSION` | `git describe --tags --match 'v*' --always --dirty`, leading `v` removed, or `dev` outside a git work tree | The release pipeline sets it from the git tag. Evaluated once and never empty. Exported to recipes. |
| `COMMIT_RANGE` | `origin/main..HEAD` | CI overrides it with a PR range that exists in the checkout. |
| `GIT_TOKEN_HOSTS` | empty | rust: hosts of git dependencies that require sign-in, set below the `include` line. On a runner, `setup` rewrites their https URLs to carry `GIT_TOKEN` (the repository secret the workflows pass), else the job token, before `cargo fetch`. |
| `PLATFORMS` | `linux/amd64 linux/arm64 darwin/arm64` (Go) | Override to add or drop `<os>/<arch>` pairs. |
| `RUST_TARGETS` | The host triple from `rustc -vV` (Rust) | CI sets it per runner. Cross-compiling needs a linker per target. |
| `IMAGE` | `$(NAME)` in lowercase (container) | Override to push under a registry path. |
| `IMAGE_TAG` | `$(VERSION)`, or `dev` when `VERSION` is empty (container) | Override for a fixed tag. |
| `MAIN` | `.` (Go) | Override to build a `cmd/<name>` package. |

Tool variables follow the same rule: `GO`, `CARGO`, `MVN`, `MVN_FLAGS`, `GRADLE`, `GRADLE_FLAGS`, `UV`, `NPM`, `DOCKER`, `DOCKERFILE`.

`CACHE_PATHS` and `LOCKFILES` are not settings.
Each ecosystem include appends to them with `+=`, and `cache-info` reads them.

`make commitlint` passes `COMMIT_RANGE` to `mk/commitlint.sh`.
The script skips merge commits (`git rev-list --no-merges`).
An empty range exits 0 with a "no commits" notice.
A range that does not resolve makes the script exit non-zero, because git fails under `set -eu`.
CI must therefore set `COMMIT_RANGE` to a range that exists, with enough fetch depth to resolve it.

## Helper targets

These do not appear in `make help`.

`print-<VAR>` prints the value of any variable.
For example, `make print-VERSION` prints the version a release build would use.

`checksums` recomputes `dist/checksums.txt` over every file in `dist/` except itself.
`release-build` runs it last.
The release pipeline calls it again after adding the SBOM and the SBOM report.
It does nothing when `dist/` is missing or empty.

`cache-info` prints exactly two lines for CI cache steps:

```
paths=<space-separated CACHE_PATHS>
key=<16 hex chars>
```

`paths` is the list of directories to persist.
`key` is the first 16 hex characters of a SHA-256 over the contents of every file in `LOCKFILES` that exists.
With no lockfile present, the key is the hash of empty input.

## Job images

On the no42 Forgejo runners every job runs in a job image from https://git.no42.org/no42/cicd-images.
`quay.io/no42/base` carries mise at the workflows' `MISE_VERSION` and the untagged tools of `mk/mise.toml`, installed into mise's data directory at build time.
Six ecosystem images add the tagged lines and the toolchain of one ecosystem: `go`, `rust`, `maven`, `python`, `node` and `container`.
The runner label `<name>-26.04` serves each of them; `ubuntu-26.04` serves `base`.
Apply mode writes the label of the repository's first ecosystem into the Forgejo workflows; `gradle`, `buf` and a repository without an ecosystem stay on `ubuntu-26.04`.
`make setup` still runs `mise install` against the repository's `mise.toml`.
A pin the image carries is a no-op; a pin the image lacks (a newer version, or a tool of an ecosystem without an image) is installed in the job, on the slow path, never wrong.
The image manifests are `mise.toml` files of the same format; Renovate bumps them and the repositories alike, so the images lag a repository by at most the time to the next snapshot.

## Pins per ecosystem

| Ecosystem | Pin file |
|---|---|
| Go | `go.mod` toolchain line |
| Rust | `rust-toolchain.toml` |
| Maven | `mvnw` wrapper and `.mvn/wrapper/maven-wrapper.properties` |
| Gradle | `gradlew` wrapper and `gradle/wrapper/gradle-wrapper.properties` |
| Python | `.python-version` and `uv.lock` |
| Node | `.nvmrc` and `packageManager` in `package.json` |
| Buf | `buf.yaml` names the module; the `buf` version is the `# buf` line in `mise.toml` |
| Everything else | `mise.toml` for `mise` |

`mk/mise.toml` lists the tools outside any ecosystem, one per line in a `[tools]` table:

```toml
[tools]
actionlint = "1.7.12"
"cargo:cargo-audit" = "0.22.2" # rust
java = "temurin-25.0.4+101.0.LTS" # maven gradle
```

A bare key is the tool's name; a backend prefix such as `cargo:` or `go:` needs quotes.
The versions in the reference are initial pins only.
The repository's `mise.toml` is the pin file; Renovate bumps its versions through the `mise` manager and merges on green (`renovate.json`), so no human copies a version from the reference.

A trailing `# <ecosystem> [<ecosystem>...]` comment tags a line that only those ecosystems need.
Untagged lines are common to every repo.
`uv` is common because mise installs `semgrep` from PyPI through it; without `uv` the install needs a pre-installed `pipx`.
On macOS without `pipx`, the `uv`-built `semgrep` lacks its `semgrep-core` binary; install `pipx` there, or run `make sast` in CI only.
mise accepts the trailing comments.

Apply mode filters the reference by the repo's `ECOSYSTEMS`: untagged lines, and tagged lines when any of their tags is in `ECOSYSTEMS`, so a Go repo does not install `cargo-audit` or `pip-audit`.
It merges into the repository's file: a required tool that is missing is appended with the reference's version, and every line the repository already has keeps its place and its version.
A `.tool-versions` is converted once, keeping the repository's versions, and removed.
`fixture_setup` in `tests/lib.sh` implements the filter with the same `awk`.

A repository's own tools go in the same table: a linter for its playbooks, a shell checker, an infrastructure tool its own `lint` recipe below the include line runs, or a reference tool outside its ecosystems such as `hadolint` for a Dockerfile the repository builds itself.
They need an exact version and nothing more; apply mode keeps them, the audit passes them and names them, Renovate bumps them like the rest.
glasbox pins `ansible-core`, `ansible-lint`, `opentofu`, `hadolint` and `shellcheck` this way.

Install them with:

```
mise install
```

`make setup` runs `mise install` before the ecosystem's own setup step.

## Per-ecosystem notes

A recipe guards every tool it runs that is not an ecosystem tool with `$(call require,<tool>)`, so a missing tool fails with a pointer to `make setup` instead of a bare command-not-found.
The guarded tools are the `mise.toml` entries a recipe runs (`actionlint`, `zizmor`, `gitleaks`, `semgrep`, `golangci-lint`, `gotestsum`, `govulncheck`, `cargo-nextest`, `cargo-audit`, `pip-audit`, `hadolint`, `trivy`) plus `mise` itself in `setup`.
Ecosystem tools (`go`, `gofmt`, `cargo`, `rustup`, `mvn`, `gradle`, `uv`, `npm`, `docker`) are not guarded, because the runner image or the developer's toolchain provides them.
`syft` and `cosign` are pinned in `mise.toml` for the release pipeline and no Makefile recipe runs them.
`docker-cli` is common: the Forgejo and GitLab release pipelines run the blitsbom generator image with `docker run` for every repo, and the container ecosystem runs `image` and `image-scan` through it, on runner images that mount the Docker socket but ship no client.

**go.**
Needs `gofmt`, `golangci-lint`, `gotestsum` and `govulncheck`.
The toolchain comes from the `go.mod` toolchain line.
`test` writes `build/reports/junit.xml` through `gotestsum`.
`build` writes `build/$(NAME)` from `MAIN`.
`release-build` cross-compiles with `CGO_ENABLED=0` for each entry in `PLATFORMS` and adds `.exe` for `windows`.
A `.golangci.yml` is optional, since golangci-lint v2 runs without one.
The fixture ships a minimal one.

**rust.**
Needs `cargo-nextest`, `cargo-audit` and `cargo-cyclonedx`, installed by mise through `cargo-binstall`, which is pinned ahead of them: as prebuilt binaries they install in seconds, where `cargo install` compiles each for minutes on a cold runner and pushed the audit job past its timeout.
The toolchain comes from `rust-toolchain.toml`.
The project must define a `ci` profile in `.config/nextest.toml` with a JUnit report, because `test` copies `target/nextest/ci/junit.xml` to `build/reports/junit.xml`:

```toml
[profile.ci.junit]
path = "junit.xml"
```

`rust-toolchain.toml` must list `components = ["rustfmt", "clippy"]`, because `fmt`, `fmt-check` and `lint` need them.
A git dependency hosted where anonymous reads are refused (a Forgejo instance that requires sign-in) needs `GIT_TOKEN_HOSTS := <host>` below the `include` line, `[net] git-fetch-with-cli = true` in `.cargo/config.toml`, and the repository secret `GIT_TOKEN`, a read token for that host; `setup` maps the host onto it, and a laptop keeps using its own git credentials. The Forgejo job token reads only the repository it runs in, so it is not enough.
`Cargo.lock` must be committed.
Every `cargo fetch`, `clippy`, `nextest run` and `build` call passes `--locked`, so a drifted lockfile fails instead of re-resolving.
`lint` runs clippy with `-D warnings`.
`test` copies the JUnit XML even when a test fails, then exits with the test status.
`sbom` runs `cargo cyclonedx`, which reads the crate metadata and gives every component its SPDX licence expression and authors; syft's Cargo.lock cataloger knows neither, and syft has no Rust enrichment.
`release-build` builds only for `RUST_TARGETS`, which defaults to the host triple.
A crate without a binary target (`cargo metadata` lists no `bin` kind) is a library: `build` still compiles it in release mode but copies nothing to `build/`, and `release-build` skips the target loop, so `dist/` holds only what other ecosystems and `checksums` add.
It runs `rustup target add <triple>` before each build.
It maps the triple's arch to the Go name (`x86_64` to `amd64`, `aarch64` to `arm64`) and takes the OS from the third triple field.

**maven.**
Uses `./mvnw` when present, else `mvn`.
The build runs on the JDK pinned in `mise.toml` (25 LTS): `JAVA_HOME` follows `mise where java`, because runners preset their own JDK.
The bytecode target is the pom's business: set `maven.compiler.release` to the Java version the artifact must run on.
The pom must configure `spotless-maven-plugin`, because `fmt` and `fmt-check` call `spotless:apply` and `spotless:check`.
`lint` runs `verify` with unit and integration tests skipped (`-DskipTests -DskipITs`).
`test` runs `verify`, so failsafe integration tests (`*IT.java`) run against the packaged artifact, as Maven intends.
A shading or packaging mistake then fails the gate instead of the release.
`test` copies every `surefire-reports/TEST-*.xml` and `failsafe-reports/TEST-*.xml` to `build/reports/`, also when a test fails, then exits with the Maven status.
`build` and `release-build` expect exactly one artifact.
By default that is `target/$(NAME)-*.jar`, ignoring `-sources`, `-javadoc`, `-tests` and `-plain` jars.
A multi-module build sets `MAVEN_ARTIFACT` to a path glob below the `include` line, for example `MAVEN_ARTIFACT := assembly/kar/target/*.kar` for a Karaf KAR.
They fail when zero or several files match.
`release-build` renames it to `dist/$(NAME)_$(VERSION).<ext>` and keeps the artifact's extension.
`clean` also runs `mvn clean`, because a version bump leaves the old jar in `target/` and `build` then finds two artifacts.
`audit` runs `trivy fs --scanners vuln --exit-code 1 --severity HIGH,CRITICAL --ignore-unfixed --skip-dirs '**/target,build' .`, which skips the build output of every module.
It uses trivy because Sonatype OSS Index needs credentials and OWASP dependency-check needs an NVD key.
Trivy scans the tree, resolves `pom.xml` transitively and skips test-scope dependencies.

**gradle.**
Uses `./gradlew` when present, else `gradle`.
The build runs on the JDK pinned in `mise.toml` (25 LTS), which needs Gradle 9.1 or later.
Set the bytecode target with `options.release` on `JavaCompile`, not a Java toolchain: a toolchain asks for a JDK the runner does not have.
The build must apply the spotless plugin, because `fmt` and `fmt-check` call `spotlessApply` and `spotlessCheck`.
`test` copies every `test-results/test/TEST-*.xml` to `build/reports/`, also when a test fails, then exits with the Gradle status.
`build` and `release-build` expect exactly one `build/libs/$(NAME)-*.jar`, with the same exclusions and failure as Maven.
`audit` runs the same `trivy fs` command as Maven.
Trivy reads `gradle.lockfile`, so the build must enable `dependencyLocking { lockAllConfigurations() }` and commit the lockfile.
Test-scope dependencies are skipped.

**python.**
Uses `uv`.
`ruff` and `pytest` come from the project's dev dependency group.
`pip-audit` comes from `mise.toml`.
Every `uv run` and `uv export` passes `--locked`, so a drifted `pyproject.toml` fails instead of re-locking.
Pin the build backend exactly in `[build-system] requires` (for example `hatchling==1.27.0`), because uv does not lock build requirements.
`test` writes `build/reports/junit.xml` with `pytest --junitxml`.
`audit` exports the lock with hashes to `build/requirements.txt` and runs `pip-audit --disable-pip` on it.
The export is fully resolved, so pip-audit needs no resolver and no virtual environment; the Ubuntu 26.04 job images ship no `ensurepip`.

**node.**
Uses npm and delegates to `package.json` scripts: `fmt`, `fmt:check`, `lint`, `test`, `build`.
The `test` script is responsible for JUnit output under `build/reports/`.
Node's built-in `--test-reporter=junit` with `--test-reporter-destination=build/reports/junit.xml` works.
`setup` runs `npm ci`.
The `fmt`, `fmt-check`, `lint`, `test` and `build` recipes depend on a `node_modules` file target.
It runs `npm ci` when `node_modules` is missing or older than `package-lock.json`, so `make check` works on a fresh clone without `make setup`.
`audit` runs `npm audit --audit-level=high`.
`release-build` runs `npm pack` into `dist/`.

**buf.**
Needs `buf` from `mise.toml` and a `buf.yaml` at the repo root.
`fmt` and `fmt-check` run `buf format`.
`lint` runs `buf lint`, `buf build`, and `buf breaking` against `BUF_BREAKING_AGAINST` (default `.git#branch=origin/main`) when `origin/main` resolves, so a shallow clone skips the breaking check with a notice.
`build` runs `buf generate` and fails when the generated code under `BUF_OUT` (default `gen`) differs from the committed tree, because generated bindings are committed.
`release-build` writes the protobuf image `dist/$(NAME)_$(VERSION).binpb`.
A `buf.gen.yaml` with `remote:` plugins runs code generation on the Buf Schema Registry, which allows 10 unauthenticated generations per hour per IP and 960 authenticated ones.
Every `make check` spends one, and a push to main spends three (ci, preview and release gates), so set the repository secret `BUF_TOKEN` to a BSR token or switch to `local:` plugins installed through mise.
`test` and `audit` are no-ops.
A `buf.lock` keys the cache when the module has dependencies.

**container.**
Needs `hadolint` and `trivy`, and a `Containerfile` or a `Dockerfile` at the repo root; `Containerfile` wins when both exist (override with `DOCKERFILE`).
`lint` adds `hadolint`.
`image` builds `$(IMAGE):$(IMAGE_TAG)` with a `VERSION` build arg.
When `GIT_TOKEN` is set, `image` hands it to the build as the BuildKit secret `git_token`, so a multi-stage build can fetch git dependencies behind sign-in with `RUN --mount=type=secret,id=git_token`; the pipelines pass the repository secret `GIT_TOKEN` to every step that runs `make image` or `make image-push`.
`image-push` builds `PLATFORMS`, default `linux/amd64,linux/arm64`, with its own `docker-container` buildx builder, pushes one manifest list and writes its digest to `build/image-digest` for signing.
Before the push it exports each platform from the builder's cache to a tar and scans it with `trivy image --input`.
The tar lies in a temporary directory outside the build context, so an export never sees its own tar and a `COPY` of the context stays cached.
A finding or a trivy error ends the recipe: nothing is pushed and `build/image-digest` does not exist.
The exports and the push reuse the cache of the first build, so the scanned layers are the pushed layers.
This holds as long as every build in the recipe resolves the same inputs.
A `FROM` tag or an `ADD <url>` that changes between two builds, or a cache the builder dropped on a full disk, makes the push rebuild layers that were not scanned.
Pin base images by digest to rule out the first case.
One tar exists at a time, and its size is the size of the image.
A multi-platform image cannot be loaded into the local image store, so `image` stays a single-platform local build.
A repository that cannot build arm64 sets `PLATFORMS := linux/amd64` below the include line.
The runner needs QEMU binfmt handlers for the platforms it does not run natively; `image-push` checks the builder's platforms first and fails naming the missing one.
Every build stage that runs on a foreign platform runs under that emulation.
A stage that compiles runs on `$BUILDPLATFORM` and cross-compiles for `$TARGETARCH` instead.
A Rust image took 42 minutes emulated and 8 cross-compiled.
The GitHub and Forgejo preview and release jobs allow 60 minutes each.
The builder runs `BUILDKIT_IMAGE`, pinned by digest.
`image-scan` fails on fixed HIGH or CRITICAL findings.
`TRIVY_IMAGE_FLAGS` holds the flags of `image-scan` and of the scan in `image-push`.
A `.trivyignore` at the repo root accepts a finding for both.
Every recipe runs trivy through `TRIVY` from `mk/common.mk`.
On an instance that is not github.com it drops `GITHUB_TOKEN`, because a Forgejo runner's token is valid for its own instance only and `ghcr.io` denies the download of the vulnerability database when trivy sends it.
It adds nothing to `dist/`, because the image is the artifact.
It combines with any other ecosystem, for example `ECOSYSTEMS := go container`.

## Adding an ecosystem

1. Write `mk/<name>.mk`.
   Declare each target with a double colon (`lint::`), so it stacks with other includes.
2. Append the cache directories to `CACHE_PATHS` and the lockfiles to `LOCKFILES` with `+=`.
3. Guard every non-ecosystem tool the recipes run with `$(call require,<tool>)` and add it to `mise.toml`.
4. Write JUnit XML to `build/reports/` from `test`.
   Put build output under `build/` and release artifacts under `dist/` as `$(NAME)_$(VERSION)_<os>_<arch>.<ext>`.
5. Add the tool pins to `mk/mise.toml` with a trailing `# <name>` tag, and the pin file to the table above.
6. Add a fixture under `tests/fixtures/<name>/` with an `ECOSYSTEMS` file naming it and a `NAME` file holding the artifact name.
   Add `tests/test_<name>.sh`, which runs the targets against a copy of the fixture.
7. Add `<name>` to the list of valid names in the Layout section.
