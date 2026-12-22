#!/usr/bin/env bash
# Creates the tagged manifest lists of a release in the release target from the
# staged platform images of the run (the digest files written by `build`, not a
# lookup by tag), one manifest list for the production variant (tags <version>
# and <version>-no_shell) and one for the development variant (<version>-dev).
# The staged images keep their SBOM and provenance manifests in the copy.
#
# Env:   STAGING_IMAGE  the staging package, without tag or digest (required)
#        RELEASE_IMAGE  the release target, without tag or digest (required)
#        TAGS_PROD      tags of the production variant, one per line (required)
#        TAGS_DEV       tags of the development variant, one per line (required, and
#                       empty with SINGLE_VARIANT=true)
#        DIGESTS_DIR    folder with the digest files named <digest>.<os>-<arch>[-dev]
#                       (required)
#        SINGLE_VARIANT true when only the production variant was built (default false):
#                       one manifest list with the production tags, and no development
#                       tag (the image has no variants to tell apart)
#        GITHUB_OUTPUT  receives digest_prod and digest_dev (manifest list digests; the
#                       same digest when SINGLE_VARIANT is true)
set -euo pipefail

staging="${STAGING_IMAGE:?STAGING_IMAGE is not set}"
release="${RELEASE_IMAGE:?RELEASE_IMAGE is not set}"
tags_prod="${TAGS_PROD:?TAGS_PROD is not set}"
tags_dev="${TAGS_DEV-}"
dir="${DIGESTS_DIR:?DIGESTS_DIR is not set}"
single="${SINGLE_VARIANT:-false}"
case "$single" in true | false) ;; *) echo "::error::SINGLE_VARIANT is true or false, not '$single'"; exit 1 ;; esac
if [ "$single" = false ] && [ -z "${tags_dev//[[:space:]]/}" ]; then
  echo "::error::TAGS_DEV is not set"
  exit 1
fi
if [ "$single" = true ] && [ -n "${tags_dev//[[:space:]]/}" ]; then
  echo "::error::development tags are given but only the production variant is released"
  exit 1
fi

if [ "$staging" = "$release" ]; then
  echo "::error::the staging package and the release target are the same: ${release}"
  exit 1
fi

promote() { # variant suffix tags
  local variant="$1" suffix="$2" tags="$3"
  local args=() tag first_tag="" path f digest manifest_digest sources=0
  while IFS= read -r tag; do
    tag="${tag//[[:space:]]/}"
    [ -n "$tag" ] || continue
    # Every tag must be in the release target, whatever the build job passed on.
    case "$tag" in
      "${release}:"*) ;;
      *) echo "::error::tag ${tag} is not in the release target ${release}"; exit 1 ;;
    esac
    args+=(-t "$tag")
    [ -n "$first_tag" ] || first_tag="$tag"
  done <<<"$tags"
  [ "${#args[@]}" -gt 0 ] || { echo "::error::no tags to publish for the ${variant} variant"; exit 1; }
  # Digest files are named <digest>.<os>-<arch><suffix>; take only the platform
  # images of this variant.
  for path in "$dir"/*; do
    f="$(basename "$path")"
    case "$f" in
      *-dev) [ "$suffix" = "-dev" ] || continue ;;
      *) [ -z "$suffix" ] || continue ;;
    esac
    digest="${f%%.*}"
    if ! [[ "$digest" =~ ^[0-9a-f]{64}$ ]]; then
      echo "::error::unexpected digest file name: $f"
      exit 1
    fi
    args+=("${staging}@sha256:${digest}")
    sources=$((sources + 1))
  done
  # One image per platform (linux/amd64 and linux/arm64).
  if [ "$sources" -ne 2 ]; then
    echo "::error::expected 2 staged platform images for the ${variant} variant, found ${sources}"
    exit 1
  fi
  echo "Copying ${sources} staged images of ${staging} to ${release}"
  docker buildx imagetools create "${args[@]}"
  manifest_digest="$(docker buildx imagetools inspect "$first_tag" --format '{{json .Manifest}}' | jq -er .digest)"
  echo "Manifest list of ${first_tag}: ${manifest_digest}"
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    echo "digest_${variant}=${manifest_digest}" >>"$GITHUB_OUTPUT"
  fi
}

if [ "$single" = true ]; then
  # One manifest list with the production tags, from the production images only: a
  # staged development image is an error.
  for path in "$dir"/*; do
    case "$(basename "$path")" in
      *-dev) echo "::error::a development image is staged but only the production variant is released: $(basename "$path")"; exit 1 ;;
    esac
  done
  promote prod "" "$tags_prod"
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    echo "digest_dev=$(sed -n 's/^digest_prod=//p' "$GITHUB_OUTPUT" | tail -n1)" >>"$GITHUB_OUTPUT"
  fi
else
  promote prod "" "$tags_prod"
  promote dev "-dev" "$tags_dev"
fi
