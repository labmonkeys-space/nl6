# Forgejo substitutes

The Forgejo workflows match the GitHub ones except where GitHub-only features have no Forgejo equivalent.

| GitHub | Forgejo | Why |
| --- | --- | --- |
| `dependency-review-action` | `make audit` | Forgejo has no dependency review service. The audit gate already runs on every PR. |
| CodeQL | `make sast` (semgrep) | CodeQL is a GitHub service. |
| Scorecard | none | Scorecard is a GitHub-only service. |
| `attest-build-provenance` | none | Forgejo has no attestation service. `RELEASING.md` states the gap. |
| cosign keyless | key-based cosign with the `COSIGN_PRIVATE_KEY` and `COSIGN_PASSWORD` secrets and a committed `cosign.pub` | Forgejo runners have no OIDC identity that Sigstore trusts. |
| `gh release` | `https://code.forgejo.org/actions/forgejo-release` | The `gh` CLI talks to GitHub only. The action is named with its host, so Renovate looks it up on code.forgejo.org. |
| blitsbom action | `ghcr.io/no42-org/blitsbom:report-<version>` generator image | The action is GitHub-only. The image runs anywhere with Docker. |
| `ghcr.io` | `<server>/<owner>/<repo>` package registry | Images live in the Forgejo instance. |
| `commit-range` input on the gates | derived inside `gates.yml` from the `github` context | forgejo-runner evaluates a caller's `with:` without the `github` context, so the input arrives as `..` and `git rev-list` fails. |

The release action has no draft flag.
The release is published as soon as the workflow finishes, with the placeholder notes "Release notes pending."
The human edits the notes after the fact.
The preview prerelease uses `override: true`, which replaces the release's assets each run.

## Runner requirements

Map the `ubuntu-24.04` label to Forgejo's mirrored Node image, which has `git`, `curl`, `make`, `python3` and the `node` the actions need:

```yaml
runner:
  labels:
    - "ubuntu-24.04:docker://data.forgejo.org/oci/node:24-bookworm"
container:
  docker_host: automount
```

`make setup` installs every other tool through mise, including the docker CLI for the `image` jobs.
`docker_host: automount` mounts the host's Docker socket into the job container; the default `-` leaves the `image`, `image-scan` and publish steps without a daemon.
Leave `DEFAULT_ACTIONS_URL` at its default so short action names resolve through `https://code.forgejo.org`.
Enable the cache server so `actions/cache` works.

## Generating the signing key

Run `cosign generate-key-pair`.
Commit `cosign.pub` to the repo root.
Store the private key as the repository secret `COSIGN_PRIVATE_KEY` and the password as `COSIGN_PASSWORD`.

## Merging pull requests

Forgejo's squash merge uses the message you give it; the default is the pull request title alone, which has no `Signed-off-by` and fails `commitlint` on the push to main.
In the web UI, paste the body with the `Assisted-by` and `Signed-off-by` trailers into the squash message box.
Through the API, pass them in `MergeMessageField`, with the subject in `MergeTitleField`.
The field names are CamelCase; `merge_message_field` is accepted silently and ignored, and the commit then carries only the title.

```sh
curl -X POST -H "Authorization: token $TOKEN" -H 'Content-Type: application/json' \
  -d '{"Do": "squash", "MergeTitleField": "feat: ... (#7)", "MergeMessageField": "...\n\nAssisted-by: ...\nSigned-off-by: ...", "delete_branch_after_merge": true}' \
  "$SERVER/api/v1/repos/$OWNER/$REPO/pulls/7/merge"
```

Signing uploads nothing to the public Rekor transparency log (`--use-signing-config=false --tlog-upload=false`), because a self-hosted runner may not reach it and the committed `cosign.pub` is the trust anchor; verification therefore passes `--insecure-ignore-tlog`.
