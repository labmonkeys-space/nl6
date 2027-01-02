# Releasing

Versions follow [SemVer](https://semver.org/), derived from Conventional Commits.

## Cutting a release

1. Ensure the pipeline on the default branch is green.
2. Open a merge request bumping the version in the package manifest to `X.Y.Z` (`chore(release): vX.Y.Z`) and merge it.
3. Tag the merged bump commit: `git tag -a vX.Y.Z -m "vX.Y.Z" && git push origin vX.Y.Z`.
   Tag only when the preview pipeline of that commit on the default branch is green.
4. The tag pipeline runs the gates, builds the artifacts and an SBOM, signs them, and pushes container images to the project's container registry, `$CI_REGISTRY_IMAGE`.
   Stable tags get the image tags `X.Y.Z`, `X.Y` and `latest`.
   The artifacts are uploaded to the generic package registry under `release/X.Y.Z`:
   - `<name>_<version>_<os>_<arch>` binaries
   - `checksums.txt`
   - `checksums.txt.sigstore.json`
   - `<name>-<version>.cdx.json`
   - `<name>-<version>-sbom.html`
5. GitLab has no draft releases.
   The pipeline creates the release at once with the notes "Release notes pending." and links each artifact to it.
6. Edit the release in the GitLab UI and add curated notes (TL;DR, breaking changes, features, fixes, security and performance, maintenance).

Prerelease tags (`vX.Y.Z-rc1`) never move `latest`.

Every push to the default branch publishes a preview image at `$CI_REGISTRY_IMAGE:rc`.
The `rc` tag is mutable and overwritten on each build.

## When the image scan stops a release

The release and preview jobs scan the image before they push it.
A HIGH or CRITICAL finding with a fix available stops the `release-image` job, and the image is not pushed.
The release and its signed files are still published, because they come from other jobs.
A secret that trivy finds in the image stops it too: remove the secret from the image.
An error of trivy itself, such as a failed database download, stops the job the same way: rerun the job.

For a finding:

- Fix the finding on the default branch, or accept it with a dated entry and a reason in `.trivyignore`.
- The tag `vX.Y.Z` stays where it is, because tags never move.
- Cut the release again as the next patch version, with its own bump merge request.

## Signing and provenance

Images and `checksums.txt` are signed with cosign keyless signing, using the GitLab OIDC identity of the tag pipeline.
Build provenance is not produced on GitLab.

## Verifying signatures

`$CI_REGISTRY_IMAGE` is the image path shown on the project's container registry page.

    cosign verify "$CI_REGISTRY_IMAGE:X.Y.Z" \
      --certificate-identity "https://<server>/<owner>/<repo>//.gitlab-ci.yml@refs/tags/vX.Y.Z" \
      --certificate-oidc-issuer https://<server>

    cosign verify-blob --bundle checksums.txt.sigstore.json \
      --certificate-identity "https://<server>/<owner>/<repo>//.gitlab-ci.yml@refs/tags/vX.Y.Z" \
      --certificate-oidc-issuer https://<server> \
      checksums.txt
