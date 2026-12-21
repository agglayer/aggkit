#!/usr/bin/env bash
# Checks the package that a release publishes, and names the dist-tag it is
# published under. The argument is the package.json of the tagged commit (the
# preflight of a release) or the tarball that was built and attested (the publish
# job, after the approval): the same rules hold for both.
#
#   - the name is the package of the component and the version is the version of
#     the release tag, so the tag, the package and the registry agree
#   - the package is not private and has no publishConfig that redirects it to
#     another registry
#   - the repository field points at the repository that runs the release and at
#     the folder of the component. Registries that link a package to a repository
#     (GitHub Packages) and provenance require it. In a copy of the repository
#     (mode github-packages) the build job rewrites it, so the package.json of the
#     source is not checked for it, and the tarball is
#   - the dist-tag comes from the version in package.json only: X.Y.Z-alpha.N is
#     alpha, X.Y.Z-beta.N is beta, X.Y.Z is latest, and any other pre-release is
#     refused, so a package can not be published under a tag chosen by the event
#
# Usage: check_npm_package.sh <package.json | package.tgz>
# Env:   PACKAGE_NAME        the package of the component, for example @agglayer/sdk (required)
#        VERSION             the version of the release, without prefix (required)
#        MODE                npmjs or github-packages (required)
#        RELEASE_REPOSITORY  owner/name of the repository running the release (required)
#        DIRECTORY           the folder of the component, for example sdk (required)
# Output: dist_tag, name and version are appended to GITHUB_OUTPUT when set.
# Exit:  0 when the package is as expected, 1 otherwise (every problem is printed).
set -uo pipefail

input="${1:?usage: check_npm_package.sh <package.json | package.tgz>}"
package="${PACKAGE_NAME:?PACKAGE_NAME is not set}"
version="${VERSION:?VERSION is not set}"
mode="${MODE:?MODE is not set}"
repository="${RELEASE_REPOSITORY:?RELEASE_REPOSITORY is not set}"
directory="${DIRECTORY:?DIRECTORY is not set}"
repository="${repository,,}"

problems=0
problem() { printf '::error::%s\n' "$*"; problems=$((problems + 1)); }

case "$mode" in npmjs | github-packages) ;; *) echo "::error::MODE '$mode' is not npmjs or github-packages"; exit 1 ;; esac

tarball=0
case "$input" in
  *.tgz | *.tar.gz)
    tarball=1
    if ! manifest="$(tar -xzOf "$input" package/package.json 2>/dev/null)" || [ -z "$manifest" ]; then
      echo "::error::$input has no package/package.json"
      exit 1
    fi
    ;;
  *)
    [ -f "$input" ] || { echo "::error::$input does not exist"; exit 1; }
    manifest="$(cat "$input")"
    ;;
esac
jq -e 'type == "object"' >/dev/null 2>&1 <<<"$manifest" || { echo "::error::the package.json of $input is not valid JSON"; exit 1; }

field() { jq -r "$1 // empty" <<<"$manifest"; }

name="$(field .name)"
actual_version="$(field .version)"
[ "$name" = "$package" ] || problem "the package is named '$name', the component publishes '$package'"
[ "$actual_version" = "$version" ] || problem "package.json has version '$actual_version', the release is for '$version': bump the version before the tag"
[ "$(jq -r '.private // false' <<<"$manifest")" = false ] || problem "the package is marked private"
registry_override="$(field .publishConfig.registry)"
[ -z "$registry_override" ] || problem "publishConfig.registry ('$registry_override') would redirect the publish: remove it"

# The repository the package says it comes from.
repo_url="$(jq -r 'if (.repository | type) == "string" then .repository else (.repository.url // empty) end' <<<"$manifest")"
repo_dir="$(jq -r 'if (.repository | type) == "object" then (.repository.directory // empty) else empty end' <<<"$manifest")"
normalized="${repo_url#git+}"
normalized="${normalized%.git}"
normalized="${normalized,,}"
if [ "$tarball" -eq 1 ] || [ "$mode" = npmjs ]; then
  [ "$normalized" = "https://github.com/${repository}" ] \
    || problem "repository.url is '$repo_url', it must be https://github.com/${repository} (the repository running the release)"
  [ "$repo_dir" = "$directory" ] || problem "repository.directory is '$repo_dir', it must be '$directory'"
fi

# The dist-tag, from the version alone.
dist_tag=""
if [[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  dist_tag=latest
elif [[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-alpha\.(0|[1-9][0-9]*)$ ]]; then
  dist_tag=alpha
elif [[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-beta\.(0|[1-9][0-9]*)$ ]]; then
  dist_tag=beta
else
  problem "version '$version' has no dist-tag: use X.Y.Z, X.Y.Z-alpha.N or X.Y.Z-beta.N"
fi

[ "$problems" -eq 0 ] || exit 1

if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    echo "dist_tag=${dist_tag}"
    echo "name=${name}"
    echo "version=${actual_version}"
  } >>"$GITHUB_OUTPUT"
fi
echo "ok: ${name}@${actual_version} is published under the dist-tag ${dist_tag}"
