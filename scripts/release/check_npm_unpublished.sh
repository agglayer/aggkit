#!/usr/bin/env bash
# Fails when the version of an npm package is already published: release versions
# are immutable, so a published version is never published again.
#
# Env:   PACKAGE_NAME   the package, for example @agglayer/sdk (required)
#        VERSION        the version without prefix, for example 1.0.0-beta.35 (required)
#        REGISTRY       the registry to ask (required)
#        NODE_AUTH_TOKEN  a token that can read the registry (GitHub Packages needs one)
#        STRICT=1       a registry that refuses the read (unauthorized, forbidden) fails
#                       the check. Without it the answer "cannot tell" is accepted with a
#                       notice; the publish job checks again, strictly, after the approval.
# Exit:  0 when the version does not exist (or, without STRICT, cannot be read), 1 otherwise.
set -uo pipefail

package="${PACKAGE_NAME:?PACKAGE_NAME is not set}"
version="${VERSION:?VERSION is not set}"
registry="${REGISTRY:?REGISTRY is not set}"
strict="${STRICT:-}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
rc="$tmp/npmrc"
: >"$rc"
if [ -n "${NODE_AUTH_TOKEN:-}" ]; then
  host="${registry#*://}"
  printf '//%s/:_authToken=%s\n' "${host%/}" "$NODE_AUTH_TOKEN" >"$rc"
fi

# The version is a path of its own: npm view of a range could answer for another version.
if out="$(npm view "${package}@${version}" version --registry "$registry" --userconfig "$rc" 2>&1)"; then
  if [ "$out" = "$version" ]; then
    echo "::error::${package}@${version} is already published; release versions are immutable, tag a new version instead"
    exit 1
  fi
  if [ -z "$out" ]; then
    echo "${package}@${version} is not published yet"
    exit 0
  fi
  echo "::error::cannot tell whether ${package}@${version} is already published, the registry answered:"
  echo "$out"
  exit 1
fi

if grep -Eqi 'E404|not found|404' <<<"$out"; then
  echo "${package}@${version} is not published yet"
elif [ -z "$strict" ] && grep -Eqi 'E401|E403|unauthorized|forbidden|not authenticated|401|403' <<<"$out"; then
  echo "::notice::cannot read ${package} before the approval (the registry needs a login); it is checked again when the release is published"
else
  echo "::error::cannot tell whether ${package}@${version} is already published:"
  echo "$out"
  exit 1
fi
