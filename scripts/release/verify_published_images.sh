#!/usr/bin/env bash
# Verifies what a release run has just published, the way a consumer does: the
# cosign signature of each manifest list (the production and the development
# variant), and the build provenance attestation of each platform image in them.
# The signature must come from the release workflow of this repository at the
# release tag; the attestation from the same workflow, tag and commit.
#
# Env:   RELEASE_IMAGE  the release target, without tag or digest (required)
#        DIGEST_PROD    digest of the production manifest list, sha256:<hex> (required)
#        DIGEST_DEV     digest of the development manifest list (required); the same
#                       digest as DIGEST_PROD when the two variants are one image, which is
#                       then verified once
#        REPOSITORY     owner/name (default GITHUB_REPOSITORY)
#        SIGNER_WORKFLOW  repository relative path of the release workflow (required)
#        SOURCE_REF     the release tag ref (default GITHUB_REF)
#        SOURCE_DIGEST  the release commit (default GITHUB_SHA)
#        GH_TOKEN       a token that can read attestations
#        The registry login of the job is used to read the images.
set -euo pipefail

image="${RELEASE_IMAGE:?RELEASE_IMAGE is not set}"
repo="${REPOSITORY:-${GITHUB_REPOSITORY:?REPOSITORY is not set}}"
signer="${SIGNER_WORKFLOW:?SIGNER_WORKFLOW is not set}"
source_ref="${SOURCE_REF:-${GITHUB_REF:?SOURCE_REF is not set}}"
source_digest="${SOURCE_DIGEST:-${GITHUB_SHA:?SOURCE_DIGEST is not set}}"
digests=("${DIGEST_PROD:?DIGEST_PROD is not set}" "${DIGEST_DEV:?DIGEST_DEV is not set}")

for d in "${digests[@]}"; do
  [[ "$d" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "::error::'$d' is not a digest"; exit 1; }
done
if [ "${digests[0]}" = "${digests[1]}" ]; then
  digests=("${digests[0]}")
fi

attested=0
for d in "${digests[@]}"; do
  cosign verify "${image}@${d}" \
    --certificate-identity "https://github.com/${repo}/${signer}@${source_ref}" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com >/dev/null
  echo "signature of ${image}@${d} verified"
  platform_digests="$(docker buildx imagetools inspect --raw "${image}@${d}" \
    | jq -er '[.manifests[]? | select(.platform.os != "unknown") | .digest] | if length == 2 then .[] else error("expected two platform images") end')"
  for p in $platform_digests; do
    gh attestation verify "oci://${image}@${p}" \
      --repo "$repo" \
      --signer-workflow "${repo}/${signer}" \
      --source-ref "$source_ref" \
      --source-digest "$source_digest" >/dev/null
    echo "attestation of ${image}@${p} verified"
    attested=$((attested + 1))
  done
done
if [ "$attested" -ne $((2 * ${#digests[@]})) ]; then
  echo "::error::expected $((2 * ${#digests[@]})) attested platform images, verified ${attested}"
  exit 1
fi
