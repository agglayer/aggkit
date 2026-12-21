#!/usr/bin/env bash
# Tests check_release_metadata.sh, select_release_registries.sh, check_version_unpublished.sh,
# verify_staged_images.sh, promote_staged_images.sh, release_tags.sh and
# list_image_tags.sh with stub `docker`, `gh` and `curl`.
# The tests pass the exit status of a condition to expect(): $? is what is wanted there.
# shellcheck disable=SC2319
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FAILS=0

expect() { # description, condition result
  if [ "$2" -eq 0 ]; then echo "ok   $1"; else echo "FAIL $1"; FAILS=$((FAILS + 1)); fi
}
has() { grep -Eq -- "$1" <<<"$OUT"; }

# --- release metadata -----------------------------------------------------------
meta() { # name prerelease [draft]
  OUT="$(COMPONENT=aggkit VERSION="${VERSION:-1.2.3}" RELEASE_NAME="$1" RELEASE_PRERELEASE="$2" RELEASE_DRAFT="${3:-false}" "$HERE/check_release_metadata.sh" 2>&1)"
  RC=$?
}
meta "aggkit v1.2.3" false
expect "metadata: release as expected" "$([ "$RC" -eq 0 ]; echo $?)"
VERSION=1.2.3-rc.1 meta "aggkit v1.2.3-rc.1" true
expect "metadata: pre-release as expected" "$([ "$RC" -eq 0 ]; echo $?)"
meta "v1.2.3" false
expect "metadata: title without the component" "$([ "$RC" -eq 1 ] && has "must be 'aggkit v1.2.3'"; echo $?)"
meta "sdk v1.2.3" false
expect "metadata: title of another component" "$([ "$RC" -eq 1 ]; echo $?)"
meta "aggkit v1.2.3" true
expect "metadata: a final version marked as pre-release" "$([ "$RC" -eq 1 ] && has 'must not be marked as a pre-release'; echo $?)"
VERSION=1.2.3-rc.1 meta "aggkit v1.2.3-rc.1" false
expect "metadata: a pre-release version not marked" "$([ "$RC" -eq 1 ] && has 'must be marked as a pre-release'; echo $?)"
meta "aggkit v1.2.3" false true
expect "metadata: a draft" "$([ "$RC" -eq 1 ]; echo $?)"
meta "" false
expect "metadata: an empty title" "$([ "$RC" -eq 1 ]; echo $?)"

# --- stubs ----------------------------------------------------------------------
mkdir -p "$TMP/bin"
cat >"$TMP/bin/docker" <<'STUB'
#!/usr/bin/env bash
echo "docker $*" >>"$DOCKER_LOG"
[ "$1 $2" = "buildx imagetools" ] || exit 2
case "$3" in
  inspect)
    ref=""; raw=0; fmt=0
    for a in "${@:4}"; do case "$a" in --raw) raw=1 ;; --format) fmt=1 ;; -*|'{{json .Manifest}}') ;; *) ref="$a" ;; esac; done
    if [ "$raw" -eq 1 ]; then
      if [ "${RAW_PLATFORMS:-1}" -eq 2 ]; then
        printf '{"manifests":[{"platform":{"os":"linux","architecture":"amd64"},"digest":"sha256:%064d"},{"platform":{"os":"linux","architecture":"arm64"},"digest":"sha256:%064d"}]}' 1 2
      else
        printf '{"manifests":[{"platform":{"os":"linux","architecture":"amd64"},"digest":"sha256:%064d"},{"platform":{"os":"unknown","architecture":"unknown"},"digest":"sha256:%064d"}]}' 1 2
      fi
      exit 0
    fi
    if [ "$fmt" -eq 1 ]; then printf '{"digest":"sha256:%064d"}' 9; exit 0; fi
    # Published tags are listed in $PUBLISHED, other answers come from $INSPECT_ERROR.
    if [ -n "${PUBLISHED:-}" ] && grep -qxF "$ref" <<<"$PUBLISHED"; then echo "Name: $ref"; exit 0; fi
    echo "${INSPECT_ERROR:-ERROR: $ref: not found}" >&2
    exit 1 ;;
  create) exit 0 ;;
esac
exit 2
STUB
cat >"$TMP/bin/gh" <<'STUB'
#!/usr/bin/env bash
echo "gh $*" >>"$GH_LOG"
[ -z "${GH_FAIL:-}" ] || { echo "attestation verification failed" >&2; exit 1; }
STUB
chmod +x "$TMP/bin/docker" "$TMP/bin/gh"
export DOCKER_LOG="$TMP/docker.log" GH_LOG="$TMP/gh.log"
: >"$DOCKER_LOG"; : >"$GH_LOG"

# --- version not published ------------------------------------------------------
IMG=europe-docker.pkg.dev/acme/aggkit/aggkit
unpublished() { # [VAR=value ...]
  OUT="$(env PATH="$TMP/bin:$PATH" RELEASE_IMAGE="$IMG" VERSION=1.2.3 "$@" "$HERE/check_version_unpublished.sh" 2>&1)"
  RC=$?
}
unpublished
expect "unpublished: nothing found, exit 0" "$([ "$RC" -eq 0 ] && has "${IMG}:1.2.3-dev is not published yet"; echo $?)"
unpublished PUBLISHED="${IMG}:1.2.3-no_shell"
expect "unpublished: a published -no_shell tag fails" "$([ "$RC" -eq 1 ] && has 'already published'; echo $?)"
unpublished PUBLISHED="${IMG}:1.2.3"
expect "unpublished: the published version fails" "$([ "$RC" -eq 1 ] && has 'already published'; echo $?)"
unpublished INSPECT_ERROR="ERROR: unauthorized: not authenticated"
expect "unpublished: an unreadable registry is a notice without STRICT" "$([ "$RC" -eq 0 ] && has 'cannot read .* before the approval'; echo $?)"
unpublished STRICT=1 INSPECT_ERROR="ERROR: unauthorized: not authenticated"
expect "unpublished: an unreadable registry fails with STRICT" "$([ "$RC" -eq 1 ] && has 'cannot tell whether'; echo $?)"
unpublished INSPECT_ERROR="ERROR: dial tcp: i/o timeout"
expect "unpublished: another error fails" "$([ "$RC" -eq 1 ] && has 'cannot tell whether'; echo $?)"

# --- verify staged images -------------------------------------------------------
DIG="$TMP/digests"
mkdir -p "$DIG"
i=10
for v in linux-amd64 linux-arm64 linux-amd64-dev linux-arm64-dev; do i=$((i + 1)); touch "$DIG/$(printf '%064d' $i).$v"; done
verify() { # [VAR=value ...]
  : >"$GH_LOG"
  OUT="$(env PATH="$TMP/bin:$PATH" STAGING_IMAGE=ghcr.io/acme/widget/aggkit-dev DIGESTS_DIR="$DIG" REPOSITORY=acme/widget \
    SIGNER_WORKFLOW=.github/workflows/release-component.yml SOURCE_REF=refs/tags/aggkit/v1.2.3 SOURCE_DIGEST=abc123 \
    "$@" "$HERE/verify_staged_images.sh" 2>&1)"
  RC=$?
}
verify
expect "verify: four images verified" "$([ "$RC" -eq 0 ] && [ "$(grep -c '^gh attestation verify' "$GH_LOG")" -eq 4 ]; echo $?)"
expect "verify: bound to the repository, the workflow file, the tag and the commit" "$(grep -q -- '--repo acme/widget --signer-workflow acme/widget/.github/workflows/release-component.yml --source-ref refs/tags/aggkit/v1.2.3 --source-digest abc123' "$GH_LOG"; echo $?)"
expect "verify: the platform image digest is verified, not the index" "$(grep -q "oci://ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 1)" "$GH_LOG"; echo $?)"
verify GH_FAIL=1
expect "verify: a failed attestation fails the run" "$([ "$RC" -eq 1 ]; echo $?)"
verify EXPECTED=3
expect "verify: an unexpected number of images fails" "$([ "$RC" -eq 1 ] && has 'expected 3 staged platform images, verified 4'; echo $?)"
touch "$DIG/not-a-digest.linux-amd64"
verify
expect "verify: a file that is not a digest fails" "$([ "$RC" -eq 1 ] && has 'unexpected digest file name'; echo $?)"
rm -f "$DIG/not-a-digest.linux-amd64"

# --- verify published images ----------------------------------------------------
cat >"$TMP/bin/cosign" <<'STUB'
#!/usr/bin/env bash
echo "cosign $*" >>"$COSIGN_LOG"
[ -z "${COSIGN_FAIL:-}" ] || { echo "no matching signatures" >&2; exit 1; }
STUB
chmod +x "$TMP/bin/cosign"
export COSIGN_LOG="$TMP/cosign.log"
published() { # [VAR=value ...]
  : >"$GH_LOG"; : >"$COSIGN_LOG"
  OUT="$(env PATH="$TMP/bin:$PATH" RAW_PLATFORMS=2 RELEASE_IMAGE="$IMG" DIGEST_PROD="sha256:$(printf '%064d' 9)" DIGEST_DEV="sha256:$(printf '%064d' 8)" \
    REPOSITORY=acme/widget SIGNER_WORKFLOW=.github/workflows/release-component.yml SOURCE_REF=refs/tags/aggkit/v1.2.3 SOURCE_DIGEST=abc123 \
    "$@" "$HERE/verify_published_images.sh" 2>&1)"
  RC=$?
}
published
expect "published: both lists and four platform images verified" "$([ "$RC" -eq 0 ] && [ "$(grep -c '^cosign verify' "$COSIGN_LOG")" -eq 2 ] && [ "$(grep -c '^gh attestation verify' "$GH_LOG")" -eq 4 ]; echo $?)"
expect "published: the signature identity is the workflow at the release tag" "$(grep -q -- '--certificate-identity https://github.com/acme/widget/.github/workflows/release-component.yml@refs/tags/aggkit/v1.2.3 --certificate-oidc-issuer https://token.actions.githubusercontent.com' "$COSIGN_LOG"; echo $?)"
expect "published: both manifest lists are verified by digest" "$(grep -q "cosign verify ${IMG}@sha256:$(printf '%064d' 9)" "$COSIGN_LOG" && grep -q "cosign verify ${IMG}@sha256:$(printf '%064d' 8)" "$COSIGN_LOG"; echo $?)"
expect "published: the attestation is bound to the workflow, tag and commit" "$(grep -q -- '--repo acme/widget --signer-workflow acme/widget/.github/workflows/release-component.yml --source-ref refs/tags/aggkit/v1.2.3 --source-digest abc123' "$GH_LOG"; echo $?)"
published COSIGN_FAIL=1
expect "published: a signature that does not verify fails" "$([ "$RC" -eq 1 ]; echo $?)"
published GH_FAIL=1
expect "published: an attestation that does not verify fails" "$([ "$RC" -eq 1 ]; echo $?)"
published DIGEST_DEV=latest
expect "published: a tag instead of a digest is refused" "$([ "$RC" -eq 1 ] && has 'is not a digest'; echo $?)"

# --- promote staged images ------------------------------------------------------
TAGS_PROD="${IMG}:1.2.3
${IMG}:1.2.3-no_shell"
TAGS_DEV="${IMG}:1.2.3-dev"
promote() { # [VAR=value ...]
  : >"$DOCKER_LOG"; rm -f "$TMP/output"
  OUT="$(env PATH="$TMP/bin:$PATH" GITHUB_OUTPUT="$TMP/output" STAGING_IMAGE=ghcr.io/acme/widget/aggkit-dev RELEASE_IMAGE="$IMG" \
    TAGS_PROD="$TAGS_PROD" TAGS_DEV="$TAGS_DEV" DIGESTS_DIR="$DIG" "$@" "$HERE/promote_staged_images.sh" 2>&1)"
  RC=$?
}
promote
expect "promote: exit 0 and both digests are output" "$([ "$RC" -eq 0 ] && grep -qx "digest_prod=sha256:$(printf '%064d' 9)" "$TMP/output" && grep -qx "digest_dev=sha256:$(printf '%064d' 9)" "$TMP/output"; echo $?)"
expect "promote: the production list has both tags and only the production images" "$(grep -q "imagetools create -t ${IMG}:1.2.3 -t ${IMG}:1.2.3-no_shell ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 11) ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 12)\$" "$DOCKER_LOG"; echo $?)"
expect "promote: the development list has the -dev images" "$(grep -q "imagetools create -t ${IMG}:1.2.3-dev ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 13) ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 14)\$" "$DOCKER_LOG"; echo $?)"
promote TAGS_PROD="ghcr.io/agglayer/aggkit:1.2.3"
expect "promote: a tag outside the release target fails" "$([ "$RC" -eq 1 ] && has 'is not in the release target'; echo $?)"
expect "promote: nothing is created before the check fails" "$(! grep -q 'imagetools create' "$DOCKER_LOG"; echo $?)"
promote STAGING_IMAGE="$IMG"
expect "promote: the staging package must not be the target" "$([ "$RC" -eq 1 ] && has 'are the same'; echo $?)"
rm "$DIG/$(printf '%064d' 14).linux-arm64-dev"
promote
expect "promote: a missing platform image fails" "$([ "$RC" -eq 1 ] && has 'expected 2 staged platform images for the dev variant, found 1'; echo $?)"

# --- single variant (an image without a shell variant) --------------------------
SDIG="$TMP/single-digests"
mkdir -p "$SDIG"
printf '' >"$SDIG/$(printf '%064d' 11).linux-amd64"
printf '' >"$SDIG/$(printf '%064d' 12).linux-arm64"
promote_single() { # [VAR=value ...]
  : >"$DOCKER_LOG"; rm -f "$TMP/output"
  OUT="$(env PATH="$TMP/bin:$PATH" GITHUB_OUTPUT="$TMP/output" STAGING_IMAGE=ghcr.io/acme/widget/aggkit-dev RELEASE_IMAGE="$IMG" \
    TAGS_PROD="${IMG}:1.2.3" TAGS_DEV="" DIGESTS_DIR="$SDIG" SINGLE_VARIANT=true "$@" "$HERE/promote_staged_images.sh" 2>&1)"
  RC=$?
}
promote_single
expect "single: exit 0 and the same digest for both outputs" "$([ "$RC" -eq 0 ] && grep -qx "digest_prod=sha256:$(printf '%064d' 9)" "$TMP/output" && grep -qx "digest_dev=sha256:$(printf '%064d' 9)" "$TMP/output"; echo $?)"
expect "single: one manifest list with only the version tag" "$([ "$(grep -c 'imagetools create' "$DOCKER_LOG")" -eq 1 ] && grep -q "imagetools create -t ${IMG}:1.2.3 ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 11) ghcr.io/acme/widget/aggkit-dev@sha256:$(printf '%064d' 12)\$" "$DOCKER_LOG" && ! grep -q -e '-no_shell' -e '-dev ' "$DOCKER_LOG"; echo $?)"
promote_single TAGS_PROD="${IMG}:1.2.3
${IMG}:1.2
${IMG}:latest"
expect "single: the moving tags are in the same list" "$(grep -q "imagetools create -t ${IMG}:1.2.3 -t ${IMG}:1.2 -t ${IMG}:latest " "$DOCKER_LOG"; echo $?)"
promote_single TAGS_DEV="${IMG}:1.2.3-dev"
expect "single: a development tag is refused before anything is created" "$([ "$RC" -eq 1 ] && has 'only the production variant is released' && ! grep -q 'imagetools create' "$DOCKER_LOG"; echo $?)"
promote_single TAGS_PROD="ghcr.io/agglayer/aggkit:1.2.3"
expect "single: a tag outside the release target fails before anything is created" "$([ "$RC" -eq 1 ] && has 'is not in the release target' && ! grep -q 'imagetools create' "$DOCKER_LOG"; echo $?)"
printf '' >"$SDIG/$(printf '%064d' 13).linux-amd64-dev"
promote_single
expect "single: a staged development image fails" "$([ "$RC" -eq 1 ] && has 'a development image is staged' && ! grep -q 'imagetools create' "$DOCKER_LOG"; echo $?)"
rm -f "$SDIG/$(printf '%064d' 13).linux-amd64-dev"
promote_single SINGLE_VARIANT=maybe
expect "single: the flag is true or false" "$([ "$RC" -eq 1 ] && has 'true or false'; echo $?)"
promote SINGLE_VARIANT=false TAGS_DEV=""
expect "promote: development tags are required without the single variant" "$([ "$RC" -eq 1 ] && has 'TAGS_DEV is not set'; echo $?)"
rm "$SDIG/$(printf '%064d' 12).linux-arm64"
promote_single
expect "single: a missing platform image fails" "$([ "$RC" -eq 1 ] && has 'expected 2 staged platform images'; echo $?)"
# the staged images of a single variant are verified with EXPECTED=2
mkdir -p "$TMP/single-verify"
printf '' >"$TMP/single-verify/$(printf '%064d' 11).linux-amd64"
printf '' >"$TMP/single-verify/$(printf '%064d' 12).linux-arm64"
: >"$GH_LOG"
OUT="$(env PATH="$TMP/bin:$PATH" STAGING_IMAGE=ghcr.io/acme/widget/aggkit-dev DIGESTS_DIR="$TMP/single-verify" REPOSITORY=acme/widget \
  SIGNER_WORKFLOW=.github/workflows/release-component.yml SOURCE_REF=refs/tags/aggkit/v1.2.3 SOURCE_DIGEST=abc123 EXPECTED=2 \
  "$HERE/verify_staged_images.sh" 2>&1)"; RC=$?
expect "single: two staged images are verified when two are expected" "$([ "$RC" -eq 0 ] && [ "$(grep -c '^gh attestation verify' "$GH_LOG")" -eq 2 ]; echo $?)"
OUT="$(env PATH="$TMP/bin:$PATH" STAGING_IMAGE=ghcr.io/acme/widget/aggkit-dev DIGESTS_DIR="$TMP/single-verify" REPOSITORY=acme/widget \
  SIGNER_WORKFLOW=.github/workflows/release-component.yml SOURCE_REF=refs/tags/aggkit/v1.2.3 SOURCE_DIGEST=abc123 \
  "$HERE/verify_staged_images.sh" 2>&1)"; RC=$?
expect "single: two staged images fail when the default four are expected" "$([ "$RC" -eq 1 ] && has 'expected 4 staged platform images, verified 2'; echo $?)"
# the published list is verified once when both variants have the same digest
published DIGEST_DEV="sha256:$(printf '%064d' 9)"
expect "single published: one signature and two platform images verified" "$([ "$RC" -eq 0 ] && [ "$(grep -c '^cosign verify' "$COSIGN_LOG")" -eq 1 ] && [ "$(grep -c '^gh attestation verify' "$GH_LOG")" -eq 2 ]; echo $?)"
published DIGEST_DEV="sha256:$(printf '%064d' 9)" COSIGN_FAIL=1
expect "single published: a signature that does not verify fails" "$([ "$RC" -eq 1 ]; echo $?)"

# --- release registries ---------------------------------------------------------
registries() { # value (unset when no argument)
  rm -f "$TMP/output"
  if [ $# -eq 0 ]; then
    OUT="$(env -u RELEASE_REGISTRIES GITHUB_OUTPUT="$TMP/output" "$HERE/select_release_registries.sh" 2>&1)"
  else
    OUT="$(RELEASE_REGISTRIES="$1" GITHUB_OUTPUT="$TMP/output" "$HERE/select_release_registries.sh" 2>&1)"
  fi
  RC=$?
}
registries
expect "registries: unset is ghcr only" "$([ "$RC" -eq 0 ] && grep -qx ghcr=true "$TMP/output" && grep -qx artifact_registry=false "$TMP/output"; echo $?)"
registries ""
expect "registries: empty is ghcr only" "$([ "$RC" -eq 0 ] && grep -qx ghcr=true "$TMP/output"; echo $?)"
registries artifact-registry
expect "registries: Artifact Registry only" "$([ "$RC" -eq 0 ] && grep -qx ghcr=false "$TMP/output" && grep -qx artifact_registry=true "$TMP/output"; echo $?)"
registries "ghcr, artifact-registry"
expect "registries: both" "$([ "$RC" -eq 0 ] && grep -qx ghcr=true "$TMP/output" && grep -qx artifact_registry=true "$TMP/output"; echo $?)"
registries "ghcr,dockerhub"
expect "registries: an unknown registry fails" "$([ "$RC" -eq 1 ] && has "unknown registry 'dockerhub'" && [ ! -s "$TMP/output" ]; echo $?)"
registries "*"
expect "registries: a glob is not expanded" "$([ "$RC" -eq 1 ] && has "unknown registry '\*'"; echo $?)"
registries " , "
expect "registries: separators only fail" "$([ "$RC" -eq 1 ] && has 'names no registry'; echo $?)"

# --- release tags ---------------------------------------------------------------
GHCR=ghcr.io/acme/widget
printf '%s\n' 0.12.0 0.12.1 0.12.1-no_shell 0.12 latest 0.13.0-rc.1 develop_2026_01_01_00_00_abcdef0 >"$TMP/published"
tags() { # version [VAR=value ...]
  rm -f "$TMP/output"
  OUT="$(env GITHUB_OUTPUT="$TMP/output" RELEASE_IMAGE="$GHCR" VERSION="$1" MOVING_TAGS=true LATEST_TAG=true \
    PUBLISHED_TAGS_FILE="$TMP/published" "${@:2}" "$HERE/release_tags.sh" 2>&1)"
  RC=$?
  PROD="$(sed -n '/^tags_prod<</,/^tags_dev<</p' "$TMP/output" 2>/dev/null | sed '1d;$d' | sed '$d')"
  DEV="$(sed -n '/^tags_dev<</,$p' "$TMP/output" 2>/dev/null | sed '1d;$d')"
}
tags 0.13.0
expect "tags: a new highest stable moves X.Y and latest" "$([ "$RC" -eq 0 ] && [ "$PROD" = "${GHCR}:0.13.0
${GHCR}:0.13.0-no_shell
${GHCR}:0.13
${GHCR}:0.13-no_shell
${GHCR}:latest" ] && [ "$DEV" = "${GHCR}:0.13.0-dev
${GHCR}:0.13-dev" ]; echo $?)"
tags 0.13.0 LATEST_TAG=false
expect "tags: without latest for the component" "$([ "$RC" -eq 0 ] && ! grep -q ':latest$' <<<"$PROD" && grep -qx "${GHCR}:0.13" <<<"$PROD"; echo $?)"
printf '%s\n' 0.12.1 0.12 0.13.0 0.13 latest >"$TMP/published"
tags 0.12.2
expect "tags: a hotfix of an older line moves its X.Y and not latest" "$([ "$RC" -eq 0 ] && grep -qx "${GHCR}:0.12" <<<"$PROD" && grep -qx "${GHCR}:0.12-dev" <<<"$DEV" && ! grep -q ':latest$' <<<"$PROD" && has 'does not move latest: 0.13.0 is higher'; echo $?)"
printf '%s\n' 0.13.2 0.13 >"$TMP/published"
tags 0.13.1
expect "tags: a lower patch of a line moves nothing" "$([ "$RC" -eq 0 ] && [ "$(wc -l <<<"$PROD")" -eq 2 ] && [ "$(wc -l <<<"$DEV")" -eq 1 ] && has 'does not move 0.13: 0.13.2 is higher'; echo $?)"
printf '%s\n' 0.9.0 0.10.0 >"$TMP/published"
tags 0.10.1
expect "tags: versions compare as numbers, not as text" "$([ "$RC" -eq 0 ] && grep -qx "${GHCR}:latest" <<<"$PROD"; echo $?)"
tags 0.9.1
expect "tags: 0.9.1 is lower than 0.10.0" "$([ "$RC" -eq 0 ] && ! grep -q ':latest$' <<<"$PROD" && grep -qx "${GHCR}:0.9" <<<"$PROD"; echo $?)"
: >"$TMP/published"
tags 0.1.0
expect "tags: the first release of an empty package moves everything" "$([ "$RC" -eq 0 ] && grep -qx "${GHCR}:latest" <<<"$PROD" && grep -qx "${GHCR}:0.1" <<<"$PROD"; echo $?)"
tags 0.14.0-rc.1
expect "tags: a pre-release moves nothing" "$([ "$RC" -eq 0 ] && [ "$PROD" = "${GHCR}:0.14.0-rc.1
${GHCR}:0.14.0-rc.1-no_shell" ] && [ "$DEV" = "${GHCR}:0.14.0-rc.1-dev" ]; echo $?)"
tags 0.14.0 MOVING_TAGS=false LATEST_TAG=false PUBLISHED_TAGS_FILE=/nonexistent
expect "tags: moving tags off needs no listing" "$([ "$RC" -eq 0 ] && [ "$(wc -l <<<"$PROD")" -eq 2 ]; echo $?)"
tags 0.14.0 PUBLISHED_TAGS_FILE=/nonexistent
expect "tags: an unreadable listing fails" "$([ "$RC" -eq 1 ] && [ ! -s "$TMP/output" ]; echo $?)"
tags 0.14
expect "tags: not a version" "$([ "$RC" -eq 1 ]; echo $?)"
tags 0.14.0 MOVING_TAGS=yes
expect "tags: a flag that is not true or false" "$([ "$RC" -eq 1 ]; echo $?)"

# an image without a shell variant: no -no_shell and no -dev tag
printf '%s\n' 0.1.3 0.1 latest >"$TMP/published"
tags 0.1.4 SINGLE_VARIANT=true
expect "tags single: version, X.Y and latest only" "$([ "$RC" -eq 0 ] && [ "$PROD" = "${GHCR}:0.1.4
${GHCR}:0.1
${GHCR}:latest" ] && [ -z "$DEV" ]; echo $?)"
tags 0.1.4-rc.1 SINGLE_VARIANT=true
expect "tags single: a pre-release has only its version tag" "$([ "$RC" -eq 0 ] && [ "$PROD" = "${GHCR}:0.1.4-rc.1" ] && [ -z "$DEV" ]; echo $?)"
tags 0.1.2 SINGLE_VARIANT=true
expect "tags single: a lower patch keeps the moving tags of the higher one" "$([ "$RC" -eq 0 ] && [ "$PROD" = "${GHCR}:0.1.2" ] && has 'does not move 0.1: 0.1.3 is higher'; echo $?)"
tags 0.1.4 SINGLE_VARIANT=maybe
expect "tags single: the flag is true or false" "$([ "$RC" -eq 1 ]; echo $?)"

# --- list image tags ------------------------------------------------------------
cat >"$TMP/bin/curl" <<'STUB'
#!/usr/bin/env bash
# Serves the registry API from $REG: a challenge on /v2/, a token, and two pages of tags.
echo "curl $*" >>"$CURL_LOG"
out=""; hdr=""; url=""; fmt=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -D) hdr="$2"; shift 2 ;;
    -w) fmt="$2"; shift 2 ;;
    -u|-H|--data-urlencode) shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
emit() { # status headers body
  [ -z "$hdr" ] || printf 'HTTP/2 %s\r\n%b\r\n' "$1" "$2" >"$hdr"
  if [ -n "$out" ]; then printf '%s' "$3" >"$out"; else printf '%s' "$3"; fi
  [ -z "$fmt" ] || printf '%s' "$1"
}
case "$url" in
  https://ghcr.io/v2/) emit 401 'www-authenticate: Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:user/image:pull"\r\n' '' ;;
  https://ghcr.io/token) [ -z "${TOKEN_FAIL:-}" ] || exit 22; emit 200 '' '{"token":"t"}' ;;
  *missing/tags/list*) emit 404 '' '{"errors":[{"code":"NAME_UNKNOWN","message":"repository name not known to registry"}]}' ;;
  *broken/tags/list*) emit 500 '' 'oops' ;;
  *"tags/list?n=1000") emit 200 'link: </v2/acme/widget/tags/list?last=b&n=1000>; rel="next"\r\n' '{"tags":["a","b"]}' ;;
  *"last=b&n=1000") emit 200 '' '{"tags":["c"]}' ;;
  *) exit 7 ;;
esac
STUB
chmod +x "$TMP/bin/curl"
export CURL_LOG="$TMP/curl.log"
list() { # image [VAR=value ...]
  : >"$CURL_LOG"
  OUT="$(env PATH="$TMP/bin:$PATH" IMAGE="$1" REGISTRY_USERNAME=bot REGISTRY_PASSWORD=pw "${@:2}" "$HERE/list_image_tags.sh" 2>/dev/null)"
  RC=$?
}
list ghcr.io/acme/widget
expect "list: every page is read" "$([ "$RC" -eq 0 ] && [ "$OUT" = "a
b
c" ]; echo $?)"
expect "list: the token is asked with the credentials and the pull scope" "$(grep -q -- '-u bot:pw' "$CURL_LOG" && grep -q 'scope=repository:acme/widget:pull' "$CURL_LOG"; echo $?)"
list ghcr.io/acme/missing
expect "list: an image that does not exist has no tags" "$([ "$RC" -eq 0 ] && [ -z "$OUT" ]; echo $?)"
list ghcr.io/acme/broken
expect "list: a registry error fails" "$([ "$RC" -eq 1 ]; echo $?)"
list ghcr.io/acme/widget TOKEN_FAIL=1
expect "list: no token fails" "$([ "$RC" -eq 1 ]; echo $?)"
list ghcr.io/acme/widget:latest
expect "list: an image with a tag is refused" "$([ "$RC" -eq 1 ]; echo $?)"

[ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed"; exit 1; }
echo "all tests passed"
