#!/usr/bin/env bash
# Computes the tags a release publishes in one release target.
#
# Every release gets its exact tags: <version> and <version>-no_shell on the
# production manifest list, <version>-dev on the development one. A stable release
# (no pre-release part) can also move tags, decided from the tags that are already
# in the target, so that the order of the releases does not matter:
#   X.Y, X.Y-no_shell, X.Y-dev  only when the version is the highest stable X.Y.*
#                               in the target (MOVING_TAGS=true)
#   latest                      on the production list only, when the version is the
#                               highest stable version in the target (LATEST_TAG=true)
# A pre-release never moves a tag. A lower stable version published later, for
# example a hotfix of an older line, leaves X.Y of the newer line and latest alone.
#
# Env:   RELEASE_IMAGE        the release target, without tag or digest (required)
#        VERSION              the version without prefix, for example 1.2.3 or 1.2.3-rc.1 (required)
#        MOVING_TAGS          true to move X.Y, X.Y-no_shell and X.Y-dev (default false)
#        LATEST_TAG           true to move latest (default false)
#        SINGLE_VARIANT       true for an image with no shell variant (default false): only
#                             <version>, X.Y and latest are published, with no -no_shell and no
#                             -dev tag, and tags_dev is empty
#        PUBLISHED_TAGS_FILE  the tags already in the target, one per line (required
#                             when MOVING_TAGS or LATEST_TAG is true and the version is stable)
# Output: tags_prod and tags_dev (one full image reference per line) to GITHUB_OUTPUT,
#         and a short explanation on stdout.
set -euo pipefail

image="${RELEASE_IMAGE:?RELEASE_IMAGE is not set}"
version="${VERSION:?VERSION is not set}"
moving="${MOVING_TAGS:-false}"
latest="${LATEST_TAG:-false}"
single="${SINGLE_VARIANT:-false}"

num='(0|[1-9][0-9]*)'
stable_re="^${num}\.${num}\.${num}$"
if ! [[ "$version" =~ ^${num}\.${num}\.${num}(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "::error::'$version' is not a release version"
  exit 1
fi
for flag in "$moving" "$latest" "$single"; do
  case "$flag" in true | false) ;; *) echo "::error::MOVING_TAGS, LATEST_TAG and SINGLE_VARIANT are true or false, not '$flag'"; exit 1 ;; esac
done

if [ "$single" = true ]; then
  prod=("${image}:${version}")
  dev=()
else
  prod=("${image}:${version}" "${image}:${version}-no_shell")
  dev=("${image}:${version}-dev")
fi

highest() { # prints the highest of the stable versions on stdin
  sort -V | tail -n1
}

if [[ "$version" =~ $stable_re ]] && { [ "$moving" = true ] || [ "$latest" = true ]; }; then
  file="${PUBLISHED_TAGS_FILE:?PUBLISHED_TAGS_FILE is not set}"
  [ -r "$file" ] || { echo "::error::cannot read $file"; exit 1; }
  stable="$(grep -E "$stable_re" "$file" || true)"
  minor="${version%.*}"
  if [ "$moving" = true ]; then
    top="$( { grep -E "^${minor//./\\.}\.${num}$" <<<"$stable" || true; echo "$version"; } | highest)"
    if [ "$top" = "$version" ]; then
      if [ "$single" = true ]; then
        prod+=("${image}:${minor}")
        echo "moves ${minor}: ${version} is the highest ${minor}.* in ${image}"
      else
        prod+=("${image}:${minor}" "${image}:${minor}-no_shell")
        dev+=("${image}:${minor}-dev")
        echo "moves ${minor}, ${minor}-no_shell and ${minor}-dev: ${version} is the highest ${minor}.* in ${image}"
      fi
    else
      echo "does not move ${minor}: ${top} is higher than ${version} in ${image}"
    fi
  fi
  if [ "$latest" = true ]; then
    top="$( { [ -z "$stable" ] || echo "$stable"; echo "$version"; } | highest)"
    if [ "$top" = "$version" ]; then
      prod+=("${image}:latest")
      echo "moves latest: ${version} is the highest stable version in ${image}"
    else
      echo "does not move latest: ${top} is higher than ${version} in ${image}"
    fi
  fi
elif ! [[ "$version" =~ $stable_re ]]; then
  echo "moves no tag: ${version} is a pre-release"
else
  echo "moves no tag: moving tags are off for ${image}"
fi

if [ -n "${GITHUB_OUTPUT:-}" ]; then
  delim="tags_$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  {
    echo "tags_prod<<${delim}"
    printf '%s\n' "${prod[@]}"
    echo "${delim}"
    echo "tags_dev<<${delim}"
    [ "${#dev[@]}" -eq 0 ] || printf '%s\n' "${dev[@]}"
    echo "${delim}"
  } >>"$GITHUB_OUTPUT"
fi
printf 'production: %s\n' "${prod[*]}"
printf 'development: %s\n' "${dev[*]:-}"
