# Verifying release images

This page is for people who run the components of this repository. It explains which images are published, how to check that an image really came from the release process, and how to pin it in a deployment. The commands are the same for every component; only the image and the tag prefix change.

| Component | Tag prefix (`<component>`) | Image |
| --- | --- | --- |
| `aggkit` | `aggkit` | `ghcr.io/agglayer/aggkit` |
| `ger_validator_signer` | `ger_validator_signer` | `ghcr.io/agglayer/ger-validator-signer` |
| `dev_ui` | `dev_ui` | `ghcr.io/agglayer/agglayer-dev-ui` |

## Published tags

Release images are published to one public ghcr.io package per component (the table above), one set of tags per release version `X.Y.Z` of a component (for example `1.2.3`, or `1.2.3-rc.1` for a pre-release), and anyone can pull and verify them without logging in. A copy of the repository (for example `agglayer/aggkit-staging`) publishes to packages of its own, `ghcr.io/<owner>/<repository>[/<image>]`, which are private to that copy. The commands on this page use the image as `IMAGE`, the repository as `REPO` and the tag prefix as `COMPONENT`:

```bash
REPO=agglayer/aggkit
COMPONENT=aggkit
IMAGE=ghcr.io/agglayer/aggkit
```

| Tag | Content |
| --- | --- |
| `X.Y.Z` | Production image, no shell. `linux/amd64` and `linux/arm64`. |
| `X.Y.Z-no_shell` | Alias of `X.Y.Z` (same image). |
| `X.Y.Z-dev` | Development image that includes a shell, for debugging. Not recommended for production. |

The version of the git tag is the same: the release `aggkit/v1.2.3` publishes the tags `1.2.3`, `1.2.3-no_shell` and `1.2.3-dev` of the aggkit image, and the binary inside reports `v1.2.3`.

A published version is never overwritten: the release workflow refuses a version that is already in the package. The package also lists signature artifacts next to these tags (`sha256-<digest>.sig` tags); they are not extra versions.

A stable release also moves these tags:

| Tag | Points to |
| --- | --- |
| `X.Y`, `X.Y-no_shell`, `X.Y-dev` | the highest stable `X.Y.*` (production, alias, development; `dev_ui` has only `X.Y`) |
| `latest` | `aggkit` and `dev_ui`: the highest stable version of the package; `ger-validator-signer` has no `latest` |

Moving tags change with every release and can be overwritten by anyone who can write the package. Use them to find a version, then pin it (see below) and verify it.

Release images reach the package only through the release workflow, which starts when a release manager publishes the GitHub Release of a component tag, in this order: the platform images are built, attested and staged in a package of the repository (see below), a reviewer approves them, and only then are the attestations of the staged images verified and the tags above created in `IMAGE` from those exact images and signed. A release that fails to build or is not approved never appears there. There is no stored credential: the publish job writes with the short-lived token of the release run, after the approval of the environment of the component. The repository can also publish the same images to a Google Artifact Registry repository (`RELEASE_REGISTRIES`); its path is then given in the release notes, and the commands below work the same with that `IMAGE`.

If signing fails after the manifests were pushed, the version is visible but unsigned. Treat an unsigned version as unusable: it is either completed by re-running the failed jobs or replaced by a new version. Always verify the signature before using an image.

Each platform image carries an SBOM and build provenance and has a GitHub build provenance attestation, and each manifest list is signed (see below). The production tag `X.Y.Z` resolves to a manifest list that contains the production images only. The `-dev` platform images are assembled into their own manifest list under `X.Y.Z-dev`.

### Branch builds and staged release candidates

Each component has a staging package in the repository, `ghcr.io/<owner>/<repository>/<image>-dev` (`aggkit-dev`, `ger-validator-signer-dev` and `dev-ui-dev`). It holds the images built manually from a branch, tagged with the branch name, a timestamp and the commit: they are for testing only, are not release candidates and are not signed as releases.

It is also the staging area of the release workflow. While a release is built and waiting for approval, its per-platform images are pushed there by digest, without a tag, next to the branch builds. These images are not published releases: they are unsigned, may belong to a release that is never approved, and can be written to by anyone who has write access to the package. Use only the tags in `IMAGE`, and verify them as described below. The approved images are copied to `IMAGE` by digest, so the platform images in a published version are the ones that were built and reviewed in the same run.

### Plain `v*` versions of aggkit

`ghcr.io/agglayer/aggkit` also holds the versions released from plain `v*` tags (up to `v0.12.x`, released from the `release/0.12` branch until it is retired). They were published by the earlier release workflow, `release.yml`, and are not signed and have no attestation, so `cosign verify` and `gh attestation verify` fail for them. Only versions released from an `aggkit/v*` tag verify with the commands below.

## Verify the signature

Every release image is signed with [cosign](https://docs.sigstore.dev/cosign/overview/) keyless signing. The signing identity is the shared release workflow of the repository (`release-component.yml`), running at a tag of the component (the tag of the GitHub Release the run was started for):

```bash
cosign verify "$IMAGE:<version>" \
  --certificate-identity-regexp "^https://github.com/${REPO}/.github/workflows/release-component.yml@refs/tags/${COMPONENT}/v.*\$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

A successful run prints the verified claims, including the workflow identity and the tag. Any other identity, issuer or an unsigned image makes the command fail. Because the regular expression names the component, an image signed for another component, or by another repository, does not verify.

## Verify build provenance

Each platform image of a release has a GitHub build provenance attestation, made by the build job of the release run and verified by the publish job before the image was promoted. The attestation is stored by GitHub and found by the digest of the platform image, which is listed in the manifest list of the tag (the entries whose platform is not `unknown/unknown`). Verify each one with the GitHub CLI:

```bash
for digest in $(docker buildx imagetools inspect --raw "$IMAGE:<version>" \
    | jq -r '.manifests[] | select(.platform.os != "unknown") | .digest'); do
  gh attestation verify "oci://${IMAGE}@${digest}" \
    --repo "$REPO" \
    --signer-workflow "${REPO}/.github/workflows/release-component.yml" \
    --source-ref "refs/tags/${COMPONENT}/v<version>"
done
```

The attestation is stored by GitHub and looked up by digest, so it is the same one that the publish job verified for the staged image: the copy in the release target has the same digest. This confirms each platform image was built by the release workflow of the repository, for the tag of the component. Attestations of a private repository need GitHub Enterprise Cloud; where they are not available the build and publish jobs of the release run cannot attest or verify, and the run fails before anything is published.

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
  --certificate-identity-regexp "^https://github.com/${REPO}/.github/workflows/release-component.yml@refs/tags/${COMPONENT}/v.*\$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Enforce verification in the cluster

Running the commands above by hand only helps if someone remembers to do it. For deployments that matter, enforce the check at admission time, so an image that is unsigned or signed by a different identity is refused. Kubernetes admission controllers such as Sigstore policy-controller, Kyverno or Ratify can require a valid cosign signature with the same identity regexp and issuer shown above, and can require images to be referenced by digest.
