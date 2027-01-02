# Templates

Workflow files (gates, ci, preview, release) and the Makefile layer are not here: the `ci-standard` skill ships them under its `references/github/` and `references/mk/` and installs them with `bash scripts/apply.sh`. This file keeps the repo-level files that are not pipelines.

## .github/dependabot.yml

Include one entry per ecosystem present in the repo; `github-actions` is always required (it rewrites SHA pins *and* their version comments, which is the only thing that keeps pinning from rotting).

```yaml
version: 2
updates:
  - package-ecosystem: github-actions
    directory: /
    schedule:
      interval: weekly
    cooldown:
      default-days: 7        # zizmor dependabot-cooldown; also skips same-day bad releases
    open-pull-requests-limit: 5
    commit-message:
      prefix: chore          # -> "chore(deps): bump actions/checkout"
      include: scope
    groups:
      actions:
        patterns: ['*']      # one PR for all action bumps, not one per action
  - package-ecosystem: cargo        # or npm / gomod / pip / docker …
    directory: /
    schedule:
      interval: weekly
    cooldown:
      default-days: 7
    open-pull-requests-limit: 5
    commit-message:
      prefix: chore
      prefix-development: chore
      include: scope
    groups:
      minor-and-patch:
        update-types: [minor, patch]
```

Notes:
- `commit-message.prefix` is what makes bot commits satisfy Conventional Commits; without it Dependabot writes `Bump x from 1 to 2`, which fails a commitlint gate and pollutes release-note classification.
- Grouping `github-actions` with `patterns: ['*']` turns a dozen weekly pin bumps into one reviewable PR.
- **DCO interaction:** Dependabot commits carry no `Signed-off-by`, so a DCO check marks every bot PR as failing. Either configure the DCO app to exempt bots, or have the merger add the sign-off when landing. Decide this deliberately when enabling both — it's the most common reason a standards-compliant repo ends up with a permanently red dependency queue.

## Standard label set

Create missing ones with `gh label create <name> --color <hex> --description "…"`:

| Label | Purpose |
|---|---|
| `triage` | New, not yet classified |
| `bug` / `enhancement` / `question` | Type (GitHub defaults — keep) |
| `good-first-issue` | Curated newcomer-friendly work |
| `dependencies` | Bot update PRs (Dependabot sets this itself) |
| `breaking-change` | Requires a major bump |
| `prio:high` / `prio:low` | Priority (default is implicit medium) |
| `needs-info` | Waiting on reporter |

## .gitignore — AI tools block

```
# AI tools
_bmad-output/
_bmad/
openspec/
.claude/settings.local.json
```

## AGENTS.md — Comments & Documentation

Required verbatim in every repo (audit item 11).

```markdown
## Comments & Documentation
- Do NOT write comments that narrate *what* the code does (e.g., `// increment counter`, `# fetch user`). Let clear naming carry the intent.
- DO write brief comments explaining *why* non-obvious decisions exist (API quirks, race conditions, regulatory rules, performance trade-offs).
- Preserve all linter/compiler directives (`eslint-disable`, `type: ignore`, `@ts-expect-error`) and license headers.
- Update or delete adjacent comments whenever you modify the code they describe.
```

## CONTRIBUTING.md — DCO + AI section (skeleton)

```markdown
## Developer Certificate of Origin

All commits must be signed off (`git commit -s`), certifying the
[DCO](https://developercertificate.org/). The `Signed-off-by` trailer must name a
human identity — the person responsible for the contribution.

## AI-assisted contributions

AI assistance is welcome. Commits produced with an AI agent additionally carry an
`Assisted-by: <Agent>:<model>` trailer (e.g. `Assisted-by: ClaudeCode:claude-fable-5`).
The human signer reviews all AI-generated code and remains responsible for its
correctness and license compliance.
```

## .github/pull_request_template.md

```markdown
## Summary

<!-- What and why, in 2-3 sentences. -->

Closes #<issue>

## Checklist

- [ ] Linked issue exists and is referenced above with a closing keyword
- [ ] Tests cover the change (`make test` passes)
- [ ] Commits are signed off (DCO) and follow Conventional Commits
- [ ] Docs updated where behavior changed (README, RELEASING.md)
```

## RELEASING.md

The template is `references/github/RELEASING.md` in the `ci-standard` skill; its apply mode writes it with the repo's name and path filled in.
