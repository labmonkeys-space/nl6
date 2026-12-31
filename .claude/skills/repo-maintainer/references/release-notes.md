# Release notes

One structure for every release. Sections keep this order; a section with no entries is dropped. Every entry links its PR or issue as `(#123)`.

## Template

```markdown
# vX.Y.Z (YYYY-MM-DD)

[Full changelog](https://github.com/<owner>/<repo>/compare/vPREV...vX.Y.Z) · [Milestone](https://github.com/<owner>/<repo>/milestone/<n>)

**TL;DR**

- <Theme 1, one sentence, user outcome>
- <Theme 2>
- <Theme 3>

## ❤️‍🔥 Breaking changes & deprecations

### <Exact key, flag, method or endpoint> <removed / renamed / now requires>

<What changed, one or two sentences. What happens on upgrade without the migration.> (#id)

Before:

~~~yaml
<old syntax>
~~~

After:

~~~yaml
<new syntax>
~~~

## 🚀 New features & enhancements

### <Outcome the user gets>

<Problem it solves, one sentence. How to turn it on, one sentence.> (#id)

~~~<lang>
<flag, config key or API response that shows it>
~~~

## 🐛 Bug fixes

- **[<Component>]** Fixed issue where <trigger condition> caused <undesired behaviour>. (#id)

## 👮 Security & performance

- **<CVE-YYYY-NNNNN or GHSA-id>, <Low / Medium / High / Critical>:** <affected dependency or component and the scope of the vulnerability>. <What the fix does.> (#id)
- **Performance:** <quantified change, before and after, with the workload>. (#id)

## 🧼 Maintenance & under the hood

- <Dependency updates collapsed to one line: "Dependency updates: cobra 1.9.1, x/net 0.33.0 (#54, #53)">
- <CI, refactoring, test coverage, docs: one line each, only when a contributor would notice>
```

The milestone link is dropped when the repo has no milestone for the version. The compare link is always present; for the first release compare against the root commit.

## Map each change to a section

Classify every commit and merged PR since the last tag, one row each, before writing a line of prose.

| Signal | Section |
| --- | --- |
| `BREAKING CHANGE:` footer, `!` after the type, or a removed or renamed key, flag, method or endpoint | Breaking changes & deprecations |
| Anything that still works but warns, or is announced for removal | Breaking changes & deprecations, marked **Deprecated:** and with the replacement |
| `feat` | New features & enhancements |
| `fix` or `build(deps)` that names a CVE or GHSA id, a Dependabot or Renovate security PR, or a `security` label | Security & performance, security entry |
| `fix` | Bug fixes |
| `perf`, or any commit whose body states a measured improvement | Security & performance, performance entry |
| `build(deps)` without a security id | Maintenance, collapsed into one dependency line |
| `chore`, `ci`, `build`, `refactor`, `test`, `docs`, `style` | Maintenance when it changes how a contributor builds, tests, reviews or releases; otherwise omitted |
| A commit that fits two rows | The row higher in this table |

A `fix` whose body says what the user saw goes in Bug fixes under the symptom. A `fix` that only describes internal code is Maintenance.

## Rules for the entries

1. **Breaking changes come first and name the exact identifier.** `upstream_token` removed, not "auth config changed". The migration path is a before-and-after snippet in the config or code format the user edits. A deprecation is the same entry with **Deprecated:** in front and the version or date of removal; when the source states none, the sentence is left out.
2. **Features are titled by outcome.** `### Preview deliveries without sending them`, not `### Add --dry-run flag`. The body names the flag, key or endpoint that activates it, and a snippet shows it whenever the change adds one.
3. **Bug fixes state the symptom.** The pattern is `[Component] Fixed issue where <trigger> caused <behaviour>.` Component is the scope from the commit or the user-facing area. The refactor that fixed it is not mentioned.
4. **Security entries carry the id, the severity and the scope.** Severity comes from the advisory, not a guess. Scope says which dependency or component and which inputs are affected. A security bump never hides in the dependency line.
5. **Performance entries carry the number.** Before, after, and the workload. A `perf` commit without a number is described as a change, and the missing number is asked of the maintainer at the confirmation step, not written into the notes.
6. **Maintenance is one line per item, dependency bumps on one line together.** Drop items no contributor would notice.
7. **TL;DR is written last.** One to three bullets naming the themes of the release, breaking change first when there is one. A number or identifier in the TL;DR is the one from its entry, unchanged.
8. **Every entry links its PR.** `(#47)` at the end of the line. When the PR closes an issue with a different number, both: `(#41, closes #40)`. A commit without a PR number links the short SHA.

## Example

```markdown
# v3.0.0 (2026-08-14)

[Full changelog](https://github.com/example/gatekeeper/compare/v2.7.1...v3.0.0) · [Milestone](https://github.com/example/gatekeeper/milestone/9)

**TL;DR**

- The `rate_limit` config key is replaced by a `limits` block; update your config before upgrading.
- Config changes are picked up without a restart with `--watch`, and `/readyz` reports upstream health.
- A high-severity JWT parsing vulnerability is patched and route matching is four times faster on large route tables.

## ❤️‍🔥 Breaking changes & deprecations

### `rate_limit` removed, replaced by `limits.requests_per_second`

Startup fails with `unknown key rate_limit` on the old key. (#212)

Before:

~~~yaml
rate_limit: 100
~~~

After:

~~~yaml
limits:
  requests_per_second: 100
  burst: 200
~~~

### Deprecated: `--config-dir`, replaced by `--config`

The old flag still works and logs a warning. It is removed in v4.0.0. (#219)

Before:

~~~bash
gatekeeper --config-dir /etc/gatekeeper
~~~

After:

~~~bash
gatekeeper --config /etc/gatekeeper/gatekeeper.yaml
~~~

## 🚀 New features & enhancements

### Reload routes without a restart

Route edits used to need a restart and dropped in-flight requests. Start with **`--watch`** and the gateway reloads the config file on change. (#205)

~~~bash
gatekeeper --config gatekeeper.yaml --watch
~~~

### Readiness endpoint that reflects upstream health

A load balancer can now take a gateway out of rotation when its upstreams are down. `GET /readyz` returns 503 with the failing upstreams listed. (#221)

~~~json
{"ready": false, "upstreams": {"billing": "timeout", "users": "ok"}}
~~~

## 🐛 Bug fixes

- **[router]** Fixed issue where a route with a trailing slash caused requests without the slash to return 404. (#208)
- **[tls]** Fixed issue where a certificate rotation caused the old certificate to be served until restart. (#215)

## 👮 Security & performance

- **CVE-2025-30204 (GHSA-mh63-6h87-95cp), High:** `github.com/golang-jwt/jwt` parsed a header with many periods in quadratic time, so a crafted token could exhaust CPU. Bumped to 5.2.2. (#217)
- **Performance:** route matching uses a radix tree; p99 match time dropped from 1.2 ms to 0.3 ms with 5000 routes. (#210)

## 🧼 Maintenance & under the hood

- Dependency updates: cobra 1.9.1, prometheus/client_golang 1.21.0 (#213, #214)
- CI actions pinned to commit SHAs with a concurrency group per workflow (#216)
- Router package split into matcher and dispatcher; integration test added for certificate rotation (#209, #218)
```
