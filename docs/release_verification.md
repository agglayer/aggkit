# Verifying release images

This page is for people who run Aggkit. It explains which images are published, how to check that an image really came from the Aggkit release process, and how to pin it in a deployment.

## Published tags

Release images are published to a public Google Artifact Registry repository, one set of tags per release version `X.Y.Z` (for example `1.2.3`, or `1.2.3-rc.1` for a pre-release). The image is `<location>-docker.pkg.dev/<project>/<repository>/aggkit`; the exact path is in the notes of each release and in the repository variable `RELEASE_IMAGE_AGGKIT`. The commands on this page use it as `IMAGE`, and anyone can pull and verify it without logging in:

```bash
IMAGE=<location>-docker.pkg.dev/<project>/<repository>/aggkit
```

| Tag | Content |
| --- | --- |
| `X.Y.Z` | Production image, no shell. `linux/amd64` and `linux/arm64`. |
| `X.Y.Z-no_shell` | Alias of `X.Y.Z` (same image). |
| `X.Y.Z-dev` | Development image that includes a shell, for debugging. Not recommended for production. |

Only exact versions are published and a published version is never overwritten. The repository also lists signature and attestation artifacts next to these tags (for example `sha256-<digest>.sig` tags and referrers of the images); they are not extra versions.

Release images reach the Artifact Registry repository only through the release workflow, which starts when a release manager publishes a GitHub Release for the version, in this order: the platform images are built, attested and staged in `ghcr.io/agglayer/aggkit-dev` (see below), a reviewer approves them, and only then are the attestations of the staged images verified and the tags above created in `IMAGE` from those exact images and signed. A release that fails to build or is not approved never appears there. There is no stored credential: the publish job gets write access through GitHub OIDC and Workload Identity Federation, and Google Cloud only grants it to this repository's release workflow, run for a release tag and approved in the release environment. The workflow token of the repository, which builds and stages the images, cannot write to the repository.

If signing fails after the manifests were pushed, the version is visible but unsigned. Treat an unsigned version as unusable: it is either completed by re-running the failed jobs or replaced by a new version. Always verify the signature before using an image.

**Change:** the moving `X.Y` tags (for example `1.2`, `1.2-no_shell`, `1.2-dev`) and the `latest` tag are no longer published. Pin an exact version. Existing `X.Y` and `latest` tags in the registry are not updated any more, so a deployment that follows them silently stays on an old image.

Each platform image carries an SBOM and build provenance and has a GitHub build provenance attestation, and each manifest list is signed (see below).

The production tag `X.Y.Z` resolves to a manifest list that contains the production images only. The `-dev` platform images are assembled into their own manifest list under `X.Y.Z-dev`.

### Branch builds

`ghcr.io/agglayer/aggkit-dev` holds images built manually from a branch, tagged with the branch name, a timestamp and the commit. They are for testing only, are not release candidates and are not signed as releases. Do not use them in production.

### Staged release candidates

`aggkit-dev` is also the staging area of the release workflow. While a release is built and waiting for approval, its per-platform images are pushed there by digest, without a tag, next to the branch builds. These images are not published releases: they are unsigned, may belong to a release that is never approved, and can be written to by anyone who has write access to `aggkit-dev`. Use only the tags in `IMAGE`, and verify them as described below. The approved images are copied to `IMAGE` by digest, so the platform images in a published version are the ones that were built and reviewed in the same run.

### Images published to ghcr.io

Versions published before the move to Artifact Registry stay available at `ghcr.io/agglayer/aggkit`, but no new version is pushed there. Anything that appears in that package after the move did not come from the release workflow: do not use it, and use `IMAGE` instead. Update image references (deployments, compose files, kurtosis args) to `IMAGE` when you move to a newer version; the signature identity and the provenance checks below are the same.

### Images published before this change

Images published before signing was introduced are unsigned and have no attestation. `cosign verify` and `gh attestation verify` fail for them. The same holds for images published before the provenance attestation moved to the platform images: their attestation, if any, is on the manifest list, so verify those with `gh attestation verify oci://ghcr.io/agglayer/aggkit:<version>` (the old location). Use a version published after this change when you need verified images.

## Verify the signature

Every release image is signed with [cosign](https://docs.sigstore.dev/cosign/overview/) keyless signing. The signing identity is the release workflow of this repository, running at a `v*` tag (the tag of the GitHub Release the run was started for):

```bash
cosign verify "$IMAGE:<version>" \
  --certificate-identity-regexp '^https://github.com/agglayer/aggkit/.github/workflows/release.yml@refs/tags/v.*$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

A successful run prints the verified claims, including the workflow identity and the tag. Any other identity, issuer or an unsigned image makes the command fail.

## Verify build provenance

Each platform image of a release has a GitHub build provenance attestation, made by the build job of the release run and verified by the publish job before the image was promoted. The attestation is stored by GitHub and found by the digest of the platform image, which is listed in the manifest list of the tag (the entries whose platform is not `unknown/unknown`). Verify each one with the GitHub CLI:

```bash
for digest in $(docker buildx imagetools inspect --raw "$IMAGE:<version>" \
    | jq -r '.manifests[] | select(.platform.os != "unknown") | .digest'); do
  gh attestation verify "oci://${IMAGE}@${digest}" \
    --repo agglayer/aggkit \
    --signer-workflow agglayer/aggkit/.github/workflows/release.yml
done
```

The attestation is stored by GitHub and looked up by digest, so it is the same one that the publish job verified for the staged image: the copy in Artifact Registry has the same digest. This confirms each platform image was built by the release workflow of `agglayer/aggkit`. Add `--source-ref refs/tags/v<version>` to also require the release tag.

## Inspect the SBOM

The platform images carry a software bill of materials:

```bash
docker buildx imagetools inspect "$IMAGE:<version>" --format '{{ json .SBOM }}'
```

The build provenance of the platform images can be read the same way with `--format '{{ json .Provenance }}'`.

## Pin by digest

Tags can be moved by whoever has push access to the registry; a digest cannot. Resolve the digest of a version you verified and deploy that:

```bash
docker buildx imagetools inspect "$IMAGE:<version>" --format '{{json .Manifest}}' | jq -r .digest
```

Then reference the image as `$IMAGE@sha256:<digest>` (optionally keeping the tag for readability: `$IMAGE:<version>@sha256:<digest>`). Verify the signature against the digest, not only the tag:

```bash
cosign verify "$IMAGE@sha256:<digest>" \
  --certificate-identity-regexp '^https://github.com/agglayer/aggkit/.github/workflows/release.yml@refs/tags/v.*$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Enforce verification in the cluster

Running the commands above by hand only helps if someone remembers to do it. For deployments that matter, enforce the check at admission time, so an image that is unsigned or signed by a different identity is refused. Kubernetes admission controllers such as Sigstore policy-controller, Kyverno or Ratify can require a valid cosign signature with the same identity regexp and issuer shown above, and can require images to be referenced by digest.
