#!/usr/bin/env bash
# Checks that the GitHub Release that started a run follows the release rules of a
# component: the title is "<component> v<version>", and the release is marked as a
# pre-release exactly when the version has a pre-release part. Whether a release
# is the latest one is set when the release is published and is not in the event;
# only the aggkit releases are meant to be marked Latest (see docs/release_lifecycle.md).
#
# Env:   COMPONENT    the component (required)
#        VERSION      the version without prefix, for example 1.2.3-rc.1 (required)
#        RELEASE_NAME the title of the release
#        RELEASE_PRERELEASE  true or false, the pre-release flag of the release
#        RELEASE_DRAFT       true or false (a draft never starts a run; refused anyway)
# Exit:  0 when the release is as expected, 1 otherwise (every problem is printed).
set -uo pipefail

component="${COMPONENT:?COMPONENT is not set}"
version="${VERSION:?VERSION is not set}"
name="${RELEASE_NAME-}"
prerelease="${RELEASE_PRERELEASE-}"
draft="${RELEASE_DRAFT:-false}"

problems=0
problem() { printf '::error::%s\n' "$*"; problems=$((problems + 1)); }

want_name="${component} v${version}"
[ "$name" = "$want_name" ] || problem "the title of the release is '${name}', it must be '${want_name}'"
[ "$draft" = false ] || problem "the release is a draft"

want_pre=false
[[ "$version" == *-* ]] && want_pre=true
if [ "$prerelease" != "$want_pre" ]; then
  if [ "$want_pre" = true ]; then
    problem "version ${version} has a pre-release part, so the release must be marked as a pre-release"
  else
    problem "version ${version} is not a pre-release, so the release must not be marked as a pre-release"
  fi
fi

[ "$problems" -eq 0 ] || exit 1
echo "ok: release '${name}' (pre-release: ${prerelease})"
