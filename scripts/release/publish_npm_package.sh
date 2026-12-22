#!/usr/bin/env bash
# Publishes the package tarball that was built and attested by the build job, to the
# target that check_npm_target.sh validated. It builds nothing.
#
#   npmjs            trusted publishing with npm staged publishing: npm exchanges the GitHub
#                    OIDC token of the job for a short lived token and `npm stage publish`
#                    uploads the tarball to the staging queue of the package, with the
#                    provenance. The version is NOT on the registry yet: a maintainer of the
#                    package approves it on npm with two-factor authentication (`npm stage
#                    approve <stage-id>` or the Staged Packages tab of npmjs.com), and only
#                    then it is published. verify_npm_published.sh checks the result after
#                    the approval. No token exists in the job, and a NODE_AUTH_TOKEN in the
#                    environment is ignored. It needs npm 11.15.0 or later. The trusted
#                    publisher of the package only has to allow `npm stage publish`, which npm
#                    always allows.
#   github-packages  the workflow token, in a temporary npm configuration that holds
#                    only that token for that registry, with a plain `npm publish` (GitHub
#                    Packages has no staging), and a check that the registry holds the very
#                    same bytes. It has no provenance of its own: the attestation of the
#                    tarball is what was verified.
#
# Usage: publish_npm_package.sh <package.tgz>
# Env:   PACKAGE_NAME  the package, for example @agglayer/sdk (required)
#        VERSION       the version of the release (required)
#        MODE          npmjs or github-packages (required)
#        REGISTRY      the registry of the target (required)
#        DIST_TAG      the dist-tag to publish under (required)
#        NODE_AUTH_TOKEN  the workflow token (github-packages only)
#        STAGE_LOG     a file that receives the output of `npm stage publish` (npmjs only)
#        VERIFY_ATTEMPTS  tries of the check after the publish (github-packages only, default 6, 10 seconds apart)
# Exit:  0 when the package is staged (npmjs) or published and the registry holds the tarball
#        (github-packages), 1 otherwise.
set -euo pipefail

tarball="${1:?usage: publish_npm_package.sh <package.tgz>}"
package="${PACKAGE_NAME:?PACKAGE_NAME is not set}"
version="${VERSION:?VERSION is not set}"
mode="${MODE:?MODE is not set}"
registry="${REGISTRY:?REGISTRY is not set}"
dist_tag="${DIST_TAG:?DIST_TAG is not set}"
attempts="${VERIFY_ATTEMPTS:-6}"

[ -f "$tarball" ] || { echo "::error::$tarball does not exist"; exit 1; }
[[ "$dist_tag" =~ ^(alpha|beta|latest|release-[0-9]+\.[0-9]+(-alpha|-beta)?)$ ]] || { echo "::error::DIST_TAG '$dist_tag' is not alpha, beta, latest or release-X.Y[-alpha|-beta]"; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
rc="$tmp/npmrc"
: >"$rc"

case "$mode" in
  npmjs)
    [ "$registry" = "https://registry.npmjs.org" ] || { echo "::error::the public target is https://registry.npmjs.org, not $registry"; exit 1; }
    npm_version="$(npm --version)"
    if [ "$(printf '%s\n%s\n' 11.15.0 "$npm_version" | sort -V | head -n1)" != 11.15.0 ]; then
      echo "::error::npm $npm_version can not stage a publish, 11.15.0 or later is needed"
      exit 1
    fi
    unset NODE_AUTH_TOKEN NPM_TOKEN
    npm stage publish "$tarball" --registry "$registry" --userconfig "$rc" --tag "$dist_tag" --access public --provenance 2>&1 | tee "${STAGE_LOG:-/dev/null}"
    echo "staged ${package}@${version} under the dist-tag ${dist_tag}: it is not on the registry until a maintainer approves it on npm"
    exit 0
    ;;
  github-packages)
    [ "$registry" = "https://npm.pkg.github.com" ] || { echo "::error::a copy of the repository publishes to https://npm.pkg.github.com, not $registry"; exit 1; }
    [ -n "${NODE_AUTH_TOKEN:-}" ] || { echo "::error::NODE_AUTH_TOKEN is not set"; exit 1; }
    printf '//npm.pkg.github.com/:_authToken=%s\n' "$NODE_AUTH_TOKEN" >"$rc"
    npm publish "$tarball" --registry "$registry" --userconfig "$rc" --tag "$dist_tag"
    ;;
  *)
    echo "::error::MODE '$mode' is not npmjs or github-packages"
    exit 1
    ;;
esac

# What the registry holds must be the tarball that was approved.
want="sha512-$(openssl dgst -sha512 -binary "$tarball" | base64 -w0)"
got=""
for ((i = 1; i <= attempts; i++)); do
  if got="$(npm view "${package}@${version}" dist.integrity --registry "$registry" --userconfig "$rc" 2>/dev/null)" && [ -n "$got" ]; then
    break
  fi
  got=""
  [ "$i" -eq "$attempts" ] || sleep "${VERIFY_SLEEP:-10}"
done
if [ "$got" != "$want" ]; then
  echo "::error::the registry holds '${got:-nothing}' for ${package}@${version}, the tarball is ${want}"
  exit 1
fi
echo "published ${package}@${version} under the dist-tag ${dist_tag}; the registry holds ${want}"
