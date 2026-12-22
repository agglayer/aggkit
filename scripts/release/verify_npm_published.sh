#!/usr/bin/env bash
# Checks a version of an npm package after a maintainer approved its staged publish on npm. The
# release workflow only stages the package (`npm stage publish`), so nothing is on the registry
# until the approval, and these are the checks that the workflow can not make:
#
#   - the version is on the registry, and the registry holds the very tarball that the build job
#     attested (EXPECTED_INTEGRITY is in the summary of the release run)
#   - the dist-tag of the release points to the version
#   - the version has a provenance attestation, and `npm audit signatures` accepts the registry
#     signature and the provenance of the package and of its dependencies, installed the way a
#     consumer gets them (a scratch project, `--ignore-scripts`)
#   - the tarball that `npm pack` downloads has the GitHub build provenance attestation of the
#     release workflow of the repository, for the release tag (needs `gh`, logged in)
#
# It only reads: no token of the repository is needed, and it can be run by anyone, any time after
# the approval.
#
# Usage: verify_npm_published.sh
# Env:   PACKAGE_NAME         the package, for example @agglayer/sdk (required)
#        VERSION              the version of the release, without prefix (required)
#        DIST_TAG             the dist-tag of the release (required), for example beta
#        EXPECTED_INTEGRITY   sha512-... of the attested tarball, from the release run (required)
#        REPOSITORY           owner/name of the repository that released it (default agglayer/aggkit)
#        COMPONENT            the component of the tag (default sdk): the tag is <component>/v<version>
#        SIGNER_WORKFLOW      the workflow file that attested (default .github/workflows/release-component-npm.yml)
#        REGISTRY             the registry (default https://registry.npmjs.org)
#        VERIFY_ATTEMPTS      tries to see the version after the approval (default 6, 10 seconds apart)
# Exit:  0 when every check passes, 1 otherwise (every problem is printed).
set -uo pipefail

package="${PACKAGE_NAME:?PACKAGE_NAME is not set}"
version="${VERSION:?VERSION is not set}"
dist_tag="${DIST_TAG:?DIST_TAG is not set}"
expected="${EXPECTED_INTEGRITY:?EXPECTED_INTEGRITY is not set}"
repository="${REPOSITORY:-agglayer/aggkit}"
component="${COMPONENT:-sdk}"
signer="${SIGNER_WORKFLOW:-.github/workflows/release-component-npm.yml}"
registry="${REGISTRY:-https://registry.npmjs.org}"
attempts="${VERIFY_ATTEMPTS:-6}"

problems=0
problem() { printf '::error::%s\n' "$*"; problems=$((problems + 1)); }
ok() { printf 'ok: %s\n' "$*"; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# 1. The version is on the registry, with the attested bytes.
got=""
for ((i = 1; i <= attempts; i++)); do
  if got="$(npm view "${package}@${version}" dist.integrity --registry "$registry" 2>/dev/null)" && [ -n "$got" ]; then
    break
  fi
  got=""
  [ "$i" -eq "$attempts" ] || sleep "${VERIFY_SLEEP:-10}"
done
if [ -z "$got" ]; then
  problem "${package}@${version} is not on the registry: it is still staged, or it was rejected; check \`npm stage list ${package}\`"
elif [ "$got" != "$expected" ]; then
  problem "the registry holds '${got}' for ${package}@${version}, the tarball that was built and attested is ${expected}"
else
  ok "${package}@${version} is on the registry with the integrity of the attested tarball (${got})"
fi

# 2. The dist-tag.
tagged="$(npm view "$package" "dist-tags.${dist_tag}" --registry "$registry" 2>/dev/null || true)"
if [ "$tagged" = "$version" ]; then
  ok "the dist-tag ${dist_tag} points to ${version}"
else
  problem "the dist-tag ${dist_tag} points to '${tagged:-nothing}', the release is ${version}"
fi

# 3. The provenance that npm holds.
attestations="$(npm view "${package}@${version}" dist.attestations.url --registry "$registry" 2>/dev/null || true)"
if [ -n "$attestations" ]; then
  ok "the registry has an attestation (provenance) for ${version}: ${attestations}"
else
  problem "the registry has no attestation (provenance) for ${package}@${version}"
fi

# 4. The signatures and the provenance of what a consumer installs.
if [ -n "$got" ]; then
  mkdir "$tmp/project"
  if (cd "$tmp/project" && npm init --yes >/dev/null && npm install --ignore-scripts --no-audit --no-fund --omit=dev --registry "$registry" "${package}@${version}" >/dev/null && npm audit signatures --registry "$registry"); then
    ok "npm audit signatures accepts the installed tree of ${package}@${version}"
  else
    problem "npm audit signatures failed for a project that installs ${package}@${version}"
  fi

  # 5. The GitHub attestation of the tarball that the registry serves.
  mkdir "$tmp/pack"
  if (cd "$tmp/pack" && npm pack "${package}@${version}" --registry "$registry" --silent >/dev/null) && tgz="$(find "$tmp/pack" -name "*.tgz" -print -quit)" && [ -n "$tgz" ]; then
    if gh attestation verify "$tgz" --repo "$repository" --signer-workflow "${repository}/${signer}" --source-ref "refs/tags/${component}/v${version}"; then
      ok "the tarball has the build provenance attestation of ${repository}, ${signer}, refs/tags/${component}/v${version}"
    else
      problem "gh attestation verify failed for the tarball of ${package}@${version}"
    fi
  else
    problem "could not download the tarball of ${package}@${version} with npm pack"
  fi
fi

[ "$problems" -eq 0 ] || exit 1
echo "all checks passed for ${package}@${version}"
