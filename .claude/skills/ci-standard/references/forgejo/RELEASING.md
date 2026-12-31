# Releasing

Versions follow [SemVer](https://semver.org/), derived from Conventional Commits.

## Cutting a release

1. Ensure CI on `main` is green.
2. Open a PR bumping the version in the package manifest to `X.Y.Z` (`chore(release): vX.Y.Z`) and merge it.
3. Tag the merged bump commit: `git tag -a vX.Y.Z -m "vX.Y.Z" && git push origin vX.Y.Z`.
   Tag only when the preview run of that commit on `main` is green.
4. The `release` workflow runs the gates, builds the artifacts and an SBOM, signs them, and pushes container images to `<image>`.
   Stable tags get the image tags `X.Y.Z`, `X.Y` and `latest`.
   It then creates the Forgejo release with these files attached:
   - `<name>_<version>_<os>_<arch>` binaries
   - `checksums.txt`
   - `checksums.txt.sigstore.json`
   - `<name>-<version>.cdx.json`
   - `<name>-<version>-sbom.html`
5. The release is published right away with placeholder notes.
   Add curated notes (TL;DR, breaking changes, features, fixes, security and performance, maintenance) by editing the release in the Forgejo UI.

Prerelease tags (`vX.Y.Z-rc1`) are marked as prereleases and never move `latest`.

Every push to `main` publishes a preview image at `<image>:rc`.
The `rc` tag is mutable and overwritten on each build.
The same push refreshes the rolling `preview` prerelease with binaries from the latest main commit.

## When the image scan stops a release

The release and preview jobs scan the image before they push it.
A HIGH or CRITICAL finding with a fix available stops the job, and nothing is pushed, signed or released.
A secret that trivy finds in the image stops it too: remove the secret from the image.
An error of trivy itself, such as a failed database download, stops the job the same way: rerun the job, nothing was published.

For a finding:

- Fix the finding on `main`, or accept it with a dated entry and a reason in `.trivyignore`.
- The tag `vX.Y.Z` stays where it is, because tags never move.
- Cut the release again as the next patch version, with its own bump pull request.

## Signing and provenance

Images and `checksums.txt` are signed with key-based cosign.
The private key and its password are the repository secrets `COSIGN_PRIVATE_KEY` and `COSIGN_PASSWORD`.
Images are pushed as the user in the repository secret `REGISTRY_USERNAME` with its token `REGISTRY_TOKEN` (scope `write:package`), because the job token cannot push packages.
The public key is `cosign.pub` at the repo root.
Build provenance is not produced on Forgejo.
Signatures are not recorded in the public transparency log, so verification passes `--insecure-ignore-tlog`; trust rests on `cosign.pub` in this repository.

## Verifying signatures

    cosign verify --key cosign.pub --insecure-ignore-tlog <image>:X.Y.Z

    cosign verify-blob --key cosign.pub --insecure-ignore-tlog --bundle checksums.txt.sigstore.json checksums.txt
