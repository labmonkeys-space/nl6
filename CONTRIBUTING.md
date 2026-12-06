# Contributing to nl6

Thanks for your interest in nl6. This document covers the essentials for
getting a change merged.

By participating you agree to the [Code of Conduct](CODE_OF_CONDUCT.md).

## Start from an issue

Work starts from a GitHub issue, not a drive-by PR. Before you write code:

- Search [existing issues](https://github.com/labmonkeys-space/nl6/issues) for
  the bug or feature.
- If none exists, open one (bug report or feature request) so the change can be discussed and scoped.
- Reference the issue from your PR with a closing keyword (`Closes #123`).

For security problems, **do not** open a public issue — see
[SECURITY.md](SECURITY.md).

## Develop

nl6 is a Go simulator; the docs site is Docusaurus. CI runs `make` targets, so
use the same ones locally.

```sh
# Build the simulator
cd go/nl6 && go mod tidy && go build -o nl6 .

# Run the full test suite
cd go && go test ./...

# Run a single test
go test ./nl6/ -run TestSomething
```

See [CLAUDE.md](CLAUDE.md) for the full build/run reference (flags, architecture,
conventions). Running the simulator needs root for TUN/network-namespace setup.

Before pushing, run the same quality gates CI does:

```sh
make fmt-check   # gofmt + goimports
make lint        # golangci-lint
make sec         # gosec
make vuln        # govulncheck
```

`lint`, `sec` and `vuln` all pin `CGO_ENABLED=0 GOOS=linux`. The simulator is
Linux-only and much of it — including whole test files — sits behind
`//go:build linux`, so analysing with a macOS host's own GOOS inspects a
different build than the one that ships. For the linter that means findings CI
will never see; for `gosec` and `govulncheck`, which work from reachability, it
instead means silently scanning less (measured: 1,028 fewer lines). `make lint`
also retries once with a clean analysis cache on failure, because a stale cache
can invent findings that do not exist.

New and edited source files carry an SPDX license header naming `The nl6 Authors`, the collective holder: the people in [AUTHORS.md](AUTHORS.md) and everyone in the git history, recorded by the DCO sign-off.
The "Source file headers" section of [CLAUDE.md](CLAUDE.md) gives the exact form.
Forked upstream files keep their original Apache header.
A forked file that came without a header names upstream's copyright holder, then `The nl6 Authors`.
`make check-headers`, part of `make test`, fails on a source file without one of these headers.

Docs diagrams are Mermaid and share one colour vocabulary.
Mark nodes with the classes `nl6`, `stack`, `device` and `person`.
Give an edge an id starting `send_` for what nl6 sends, or `ask_` for what a tool asks of it.
The header of [`src/css/mermaid.css`](src/css/mermaid.css) defines each one.

The docs site loads nothing from another host, so `make docs-build` fails when a
page or a stylesheet loads an image, a font, a script or a stylesheet from one,
a badge for example. Put the file in `static/` or `src/` instead. Links to other
sites are fine.

## Commit

Follow [Conventional Commits](https://www.conventionalcommits.org/):
`<type>[scope]: <description>`, where `type` is one of `feat`, `fix`, `docs`,
`style`, `refactor`, `perf`, `test`, `chore`, `ci`, `build`, `revert`. Breaking
changes append `!` or add a `BREAKING CHANGE:` footer.

Every commit needs two trailers, in this order:

```
Assisted-by: <Agent>:<model> [optional tools]
Signed-off-by: Your Name <you@example.com>
```

- **`Signed-off-by`** is the [Developer Certificate of Origin](https://developercertificate.org/)
  sign-off. Add it with `git commit -s`, using your real name and email. It
  certifies you have the right to submit the code under the project's license.
  **The DCO check is enforced on every commit** — a PR with an unsigned commit
  cannot merge.
- **`Assisted-by`** is required when a commit was written with AI assistance
  (e.g. `Assisted-by: ClaudeCode:claude-opus-4-8`). The human signer remains
  responsible for reviewing the change and for license compliance — the
  `Assisted-by` trailer records the tool, the `Signed-off-by` records the
  accountable human. Omit it for fully hand-written commits.

## Open a pull request

- Keep PRs focused — one logical change, separately reviewable.
- Add tests with the change.
  New functionality and bug fixes in the Go code come with Go tests in the same PR (`cd go && go test ./...`), and a fix should include a test that fails without it.
  Other changes (scripts, packaging, the docs site, dependency bumps) come with the check that fits them where one exists, such as a `*.test.mjs` or the Ansible role's `check-role.sh`.
  Once the package has more than 25 tests above `minimumTestFunctions`, `go/nl6/test_inventory_test.go` fails and names the value to raise it to.
- Fill in the [PR template](.github/pull_request_template.md); include the
  `Closes #<issue>` line.
- CI must be green: build, tests, and code quality all run as required checks,
  plus dependency review and Actions linting. `main` is protected and
  squash-merged.
- Update docs in the same PR as the behaviour they describe (a pipeline change
  updates `RELEASING.md`; a flag change updates `CLAUDE.md`).

## License

By contributing, you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE), the license this project ships under.
