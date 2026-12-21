#!/usr/bin/env bash
# Fail-closed check of the release target of an npm package before anything is
# published. Like the image target, it is decided by the repository and by
# repository variables, never by a default in the workflow, so a missing or wrong
# variable stops the release instead of sending the package to the public registry.
#
# Two kinds of target exist:
#   npmjs            https://registry.npmjs.org, the public registry. It is the only
#                    target of agglayer/aggkit, and the publish job gets no token for
#                    it: npm exchanges the GitHub OIDC token (trusted publishing).
#                    RELEASE_NPM_REGISTRY must be unset there, or name the same registry.
#   github-packages  https://npm.pkg.github.com, the packages of this repository's
#                    owner, written with the workflow token. For copies of the
#                    repository (a staging or a private repository). RELEASE_NPM_REGISTRY
#                    must name it, the package must be scoped to the owner of the
#                    repository, and the public registry is refused for every
#                    repository except agglayer/aggkit.
#
# Env:   RELEASE_REPOSITORY    owner/name of the repository running the release (required)
#        PACKAGE_NAME          the npm package, for example @agglayer/sdk (required)
#        RELEASE_NPM_REGISTRY  the repository variable that names the registry
# Optional:
#        EXPECTED_REGISTRY     the registry the earlier jobs of the run used; the target
#                              must still be the same one
# Output: the registry on stdout; registry and mode are also appended to GITHUB_OUTPUT when set.
# Exit:   0 when the target is valid, 1 otherwise (every problem is printed).
set -uo pipefail

REPOSITORY="${RELEASE_REPOSITORY:-}"
PACKAGE="${PACKAGE_NAME:-}"
REGISTRY="${RELEASE_NPM_REGISTRY:-}"
EXPECTED_REGISTRY="${EXPECTED_REGISTRY:-}"
PUBLIC_REPOSITORY="agglayer/aggkit"
NPMJS="https://registry.npmjs.org"
GITHUB_PACKAGES="https://npm.pkg.github.com"

problems=0
problem() {
  printf '::error::%s\n' "$*"
  problems=$((problems + 1))
}

REPOSITORY="${REPOSITORY,,}"
if ! [[ "$REPOSITORY" =~ ^[a-z0-9][a-z0-9-]*/[a-z0-9._-]+$ ]]; then
  problem "RELEASE_REPOSITORY '$REPOSITORY' is not owner/name"
  REPOSITORY=""
fi
if ! [[ "$PACKAGE" =~ ^@[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$ ]]; then
  problem "PACKAGE_NAME '$PACKAGE' is not a scoped package name (@scope/name)"
  PACKAGE=""
fi
# Not a registry that can be written by mistake: only the two below exist.
REGISTRY="${REGISTRY%/}"

MODE=""
if [ -n "$REPOSITORY" ]; then
  if [ "$REPOSITORY" = "$PUBLIC_REPOSITORY" ]; then
    MODE=npmjs
    if [ -n "$REGISTRY" ] && [ "$REGISTRY" != "$NPMJS" ]; then
      problem "RELEASE_NPM_REGISTRY '$REGISTRY' is not the target of $REPOSITORY: it publishes only to $NPMJS (leave the variable unset)"
    fi
    REGISTRY="$NPMJS"
  else
    if [ -z "$REGISTRY" ]; then
      problem "the repository variable RELEASE_NPM_REGISTRY is not set; a copy of the repository publishes only to the target it names ($GITHUB_PACKAGES)"
    elif [ "$REGISTRY" = "$NPMJS" ] || [[ "$REGISTRY" == *npmjs.* ]]; then
      problem "RELEASE_NPM_REGISTRY '$REGISTRY' is a public registry: $REPOSITORY never publishes to it"
    elif [ "$REGISTRY" != "$GITHUB_PACKAGES" ]; then
      problem "RELEASE_NPM_REGISTRY '$REGISTRY' is not supported: a copy of the repository publishes only to $GITHUB_PACKAGES"
    else
      MODE=github-packages
      owner="${REPOSITORY%%/*}"
      if [ -n "$PACKAGE" ] && [ "${PACKAGE%%/*}" != "@${owner}" ]; then
        problem "the package $PACKAGE is not scoped to the owner of $REPOSITORY (@${owner}): GitHub Packages only accepts packages of the owner"
      fi
    fi
  fi
fi

if [ -n "$EXPECTED_REGISTRY" ] && [ -n "$REGISTRY" ] && [ "$REGISTRY" != "$EXPECTED_REGISTRY" ]; then
  problem "the release registry changed since the run started: it was '$EXPECTED_REGISTRY' and is now '$REGISTRY'"
fi

if [ "$problems" -ne 0 ]; then
  exit 1
fi

if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    echo "registry=${REGISTRY}"
    echo "mode=${MODE}"
  } >>"$GITHUB_OUTPUT"
fi
printf '%s\n' "$REGISTRY"
