#!/usr/bin/env bash
# Fails when a version of the release image is already published: release
# versions are immutable, so a published version is never published again.
# The tags of a release are <version>, <version>-no_shell and <version>-dev.
#
# Env:   RELEASE_IMAGE  the image without tag or digest (required)
#        VERSION        the version without prefix, for example 1.2.3-rc.1 (required)
#        STRICT=1       a registry that refuses the read (unauthorized, denied) fails
#                       the check. Without it the answer "cannot tell" is accepted with
#                       a notice, for a registry that is not readable before the
#                       release is approved (the publish job checks again, strictly,
#                       after it has authenticated).
# Exit:  0 when none of the tags exists (or, without STRICT, cannot be read),
#        1 otherwise.
set -uo pipefail

image="${RELEASE_IMAGE:?RELEASE_IMAGE is not set}"
version="${VERSION:?VERSION is not set}"
strict="${STRICT:-}"

unknown=0
for tag in "${version}" "${version}-no_shell" "${version}-dev"; do
  ref="${image}:${tag}"
  if out="$(docker buildx imagetools inspect "$ref" 2>&1)"; then
    echo "::error::${ref} is already published; release versions are immutable, tag a new version instead"
    exit 1
  fi
  if grep -Eqi 'not found|manifest unknown|name unknown|404' <<<"$out"; then
    echo "${ref} is not published yet"
  elif [ -z "$strict" ] && grep -Eqi 'unauthorized|denied|forbidden|not authenticated|401|403' <<<"$out"; then
    echo "::notice::cannot read ${ref} before the approval (the registry needs a login); it is checked again when the release is published"
    unknown=1
  else
    echo "::error::cannot tell whether ${ref} is already published:"
    echo "$out"
    exit 1
  fi
done
[ "$unknown" -eq 0 ] || echo "the published tags were not readable"
exit 0
