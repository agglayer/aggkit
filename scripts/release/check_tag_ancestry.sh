#!/usr/bin/env bash
# Verify that a release tag points at a commit reachable from origin/develop
# or from an origin/release/* branch, and emit the version (without "v").
#
# Usage: GITHUB_REF=refs/tags/v1.2.3 check_tag_ancestry.sh
#        check_tag_ancestry.sh refs/tags/v1.2.3
# Env:   REMOTE (default: origin), SKIP_FETCH=1 to skip fetching branches.
#        RELEASE_TAG   the tag name of the published release (event payload); when
#                      set (even empty), the ref must be exactly refs/tags/<RELEASE_TAG>.
#        RELEASE_SHA   the commit the run was started for; when set (even empty),
#                      the tag must resolve to exactly this commit.
set -euo pipefail

ref="${1:-${GITHUB_REF:-}}"
remote="${REMOTE:-origin}"

if [[ -z "$ref" ]]; then
  echo "error: no ref given (set GITHUB_REF or pass it as first argument)" >&2
  exit 1
fi

# Strict semver: no leading zeros in X.Y.Z, dot-separated prerelease
# identifiers (numeric ones without leading zeros).
num='(0|[1-9][0-9]*)'
ident='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
re="^refs/tags/v${num}\\.${num}\\.${num}(-${ident}(\\.${ident})*)?\$"
if [[ ! "$ref" =~ $re ]]; then
  echo "error: '$ref' is not a release tag (expected refs/tags/vX.Y.Z or refs/tags/vX.Y.Z-<pre>, semver without leading zeros)" >&2
  exit 1
fi

# A prerelease named dev or ending in -dev would produce an image tag that
# collides with the dev variant of another version.
if [[ "$ref" =~ (-|\.)dev$ ]]; then
  echo "error: '$ref' has a prerelease that is or ends in 'dev', which is reserved for dev images" >&2
  exit 1
fi

tag="${ref#refs/tags/}"
version="${tag#v}"

if [[ -n "${RELEASE_TAG+x}" && "$RELEASE_TAG" != "$tag" ]]; then
  echo "error: the release is for tag '$RELEASE_TAG' but the run is for '$tag'" >&2
  exit 1
fi

if ! commit="$(git rev-parse --verify --quiet "refs/tags/${tag}^{commit}")"; then
  echo "error: cannot resolve tag '$tag' to a commit" >&2
  exit 1
fi

if [[ -n "${RELEASE_SHA+x}" && "$RELEASE_SHA" != "$commit" ]]; then
  echo "error: tag $tag resolves to $commit, not to the commit of the release ($RELEASE_SHA)" >&2
  exit 1
fi

if [[ "${SKIP_FETCH:-}" != "1" ]]; then
  git fetch --no-tags "$remote" \
    '+refs/heads/develop:refs/remotes/origin/develop' \
    '+refs/heads/release/*:refs/remotes/origin/release/*'
fi

bases=()
if git rev-parse --verify --quiet refs/remotes/origin/develop >/dev/null; then
  bases+=("origin/develop")
fi
while IFS= read -r b; do
  bases+=("$b")
done < <(git for-each-ref --format='%(refname:short)' 'refs/remotes/origin/release/*')

for base in "${bases[@]}"; do
  if git merge-base --is-ancestor "$commit" "refs/remotes/$base"; then
    echo "ok: tag $tag ($commit) is an ancestor of $base"
    if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
      echo "version=$version" >>"$GITHUB_OUTPUT"
    fi
    exit 0
  fi
done

echo "error: tag $tag (commit $commit) is not an ancestor of origin/develop or any origin/release/* branch" >&2
exit 1
