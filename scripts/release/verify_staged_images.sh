#!/usr/bin/env bash
# Verifies, for every staged platform image of a release run, the build
# provenance attestation made by the build job of that run: the release workflow
# file, the release tag and the commit of the release. Nothing is promoted when
# one of them fails.
#
# The digest files are named <index digest>.<os>-<arch>[-dev]; each digest is the
# image index that `build` pushed to the staging package, which holds the platform
# image (the attested subject) next to its SBOM and provenance manifests.
#
# Env:   STAGING_IMAGE  the staging package, without tag or digest (required)
#        DIGESTS_DIR    folder with the digest files (required)
#        REPOSITORY     owner/name (default GITHUB_REPOSITORY)
#        SIGNER_WORKFLOW  repository relative path of the workflow that attested,
#                       for example .github/workflows/release-component.yml (required)
#        SOURCE_REF     the release tag ref (default GITHUB_REF)
#        SOURCE_DIGEST  the release commit (default GITHUB_SHA)
#        EXPECTED       number of staged platform images (default 4: two platforms,
#                       two variants)
#        GH_TOKEN       a token that can read attestations
set -euo pipefail

staging="${STAGING_IMAGE:?STAGING_IMAGE is not set}"
dir="${DIGESTS_DIR:?DIGESTS_DIR is not set}"
repo="${REPOSITORY:-${GITHUB_REPOSITORY:?REPOSITORY is not set}}"
signer="${SIGNER_WORKFLOW:?SIGNER_WORKFLOW is not set}"
source_ref="${SOURCE_REF:-${GITHUB_REF:?SOURCE_REF is not set}}"
source_digest="${SOURCE_DIGEST:-${GITHUB_SHA:?SOURCE_DIGEST is not set}}"
expected="${EXPECTED:-4}"

verified=0
for path in "$dir"/*; do
  f="$(basename "$path")"
  digest="${f%%.*}"
  if ! [[ "$digest" =~ ^[0-9a-f]{64}$ ]]; then
    echo "::error::unexpected digest file name: $f"
    exit 1
  fi
  image_digest="$(docker buildx imagetools inspect --raw "${staging}@sha256:${digest}" \
    | jq -er '[.manifests[]? | select(.platform.os != "unknown")] | if length == 1 then .[0].digest else error("expected one platform image") end')"
  gh attestation verify "oci://${staging}@${image_digest}" \
    --repo "$repo" \
    --signer-workflow "${repo}/${signer}" \
    --source-ref "$source_ref" \
    --source-digest "$source_digest"
  echo "verified ${f#*.}: ${image_digest}"
  verified=$((verified + 1))
done
if [ "$verified" -ne "$expected" ]; then
  echo "::error::expected ${expected} staged platform images, verified ${verified}"
  exit 1
fi
