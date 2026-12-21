#!/usr/bin/env bash
# Verifies the build provenance attestation that the build job of a release run
# made for the package tarball: the repository, the release workflow file, the release
# tag and the commit of the release. The tarball is published only when it verifies,
# so it is the file that was built and attested, not another one.
#
# Usage: verify_npm_package.sh <package.tgz>
# Env:   REPOSITORY       owner/name (default GITHUB_REPOSITORY)
#        SIGNER_WORKFLOW  repository relative path of the workflow that attested, for
#                         example .github/workflows/release-component-npm.yml (required)
#        SOURCE_REF       the release tag ref (default GITHUB_REF)
#        SOURCE_DIGEST    the release commit (default GITHUB_SHA)
#        GH_TOKEN         a token that can read attestations
set -euo pipefail

tarball="${1:?usage: verify_npm_package.sh <package.tgz>}"
repo="${REPOSITORY:-${GITHUB_REPOSITORY:?REPOSITORY is not set}}"
signer="${SIGNER_WORKFLOW:?SIGNER_WORKFLOW is not set}"
source_ref="${SOURCE_REF:-${GITHUB_REF:?SOURCE_REF is not set}}"
source_digest="${SOURCE_DIGEST:-${GITHUB_SHA:?SOURCE_DIGEST is not set}}"

[ -f "$tarball" ] || { echo "::error::$tarball does not exist"; exit 1; }

gh attestation verify "$tarball" \
  --repo "$repo" \
  --signer-workflow "${repo}/${signer}" \
  --source-ref "$source_ref" \
  --source-digest "$source_digest"
echo "verified $(basename "$tarball"): sha256:$(sha256sum "$tarball" | cut -d' ' -f1)"
