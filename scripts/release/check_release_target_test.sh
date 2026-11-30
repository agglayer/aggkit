#!/usr/bin/env bash
# Tests check_release_target.sh: the release target must be named by the
# variables, belong to the configured project and never fall back to a default.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

FAILS=0
GOOD_PROJECT=acme-releases
GOOD_PROVIDER=projects/123456789/locations/global/workloadIdentityPools/github/providers/aggkit
GOOD_ACCOUNT=aggkit-publisher@acme-releases.iam.gserviceaccount.com
GOOD_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/aggkit

# run [VAR=value ...]: starts from a valid configuration and applies overrides;
# an override with an empty value unsets the variable. Sets OUT and RC.
run() {
  local -a overrides=("$@")
  rm -f "$TMP/output"
  OUT="$(env -i PATH="$PATH" GITHUB_OUTPUT="$TMP/output" \
    RELEASE_GCP_PROJECT_ID="$GOOD_PROJECT" RELEASE_GCP_LOCATION=europe \
    RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER="$GOOD_PROVIDER" RELEASE_GCP_SERVICE_ACCOUNT="$GOOD_ACCOUNT" \
    RELEASE_IMAGE="$GOOD_IMAGE" IMAGE_VARIABLE=RELEASE_IMAGE_AGGKIT \
    ${overrides[@]+"${overrides[@]}"} "$HERE/check_release_target.sh" 2>&1)"
  RC=$?
}
expect() { # description, condition result
  if [ "$2" -eq 0 ]; then echo "ok   $1"; else echo "FAIL $1"; FAILS=$((FAILS + 1)); fi
}
has() { grep -Eq "$1" <<<"$OUT"; }
rejected() { # description, pattern the error must match
  expect "$1: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
  expect "$1: error names the problem" "$(has "$2"; echo $?)"
  expect "$1: nothing is written to GITHUB_OUTPUT" "$([ ! -s "$TMP/output" ]; echo $?)"
}

run
expect "valid target: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "valid target: the image is printed" "$([ "$OUT" = "$GOOD_IMAGE" ]; echo $?)"
expect "valid target: outputs written" "$(grep -qx "image=$GOOD_IMAGE" "$TMP/output" && grep -qx "registry=europe-docker.pkg.dev" "$TMP/output" && grep -qx "service_account=$GOOD_ACCOUNT" "$TMP/output"; echo $?)"

run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/team/aggkit
expect "nested image path is accepted" "$([ "$RC" -eq 0 ]; echo $?)"

for var in RELEASE_GCP_PROJECT_ID RELEASE_GCP_LOCATION RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER RELEASE_GCP_SERVICE_ACCOUNT RELEASE_IMAGE; do
  run "$var="
  rejected "missing $var" "the repository variable .*is not set"
done
run RELEASE_IMAGE=
expect "missing image: the message names the image variable" "$(has 'RELEASE_IMAGE_AGGKIT is not set'; echo $?)"

# Public defaults and foreign registries.
run RELEASE_IMAGE=ghcr.io/agglayer/aggkit
rejected "ghcr.io target" "not in this repository's own registry"
run RELEASE_IMAGE=docker.io/agglayer/aggkit
rejected "Docker Hub target" "not in this repository's own registry"
run RELEASE_IMAGE=gcr.io/acme-releases/aggkit
rejected "Container Registry host" "not in this repository's own registry"
run RELEASE_IMAGE=europe-docker.pkg.dev/google-containers/aggkit/aggkit
rejected "another project" "not in this repository's own registry"
run RELEASE_IMAGE=us-docker.pkg.dev/acme-releases/aggkit/aggkit
rejected "another location" "not in this repository's own registry"
run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases-evil/aggkit/aggkit
rejected "project that only shares the prefix" "not in this repository's own registry"

# Shape.
run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit
rejected "repository without an image" "must be europe-docker.pkg.dev/acme-releases/"
run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/aggkit:1.0.0
rejected "image with a tag" "without tag or digest"
run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/aggkit@sha256:0000
rejected "image with a digest" "without tag or digest"
run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit//aggkit
rejected "empty path segment" "must be europe-docker.pkg.dev/acme-releases/"
run RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/AggKit/aggkit
rejected "upper case" "lower case"
# shellcheck disable=SC2016 # the command substitution must stay literal
run 'RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/aggkit $(id)'
rejected "shell metacharacters" "must be europe-docker.pkg.dev/acme-releases/"

run RELEASE_GCP_SERVICE_ACCOUNT=aggkit-publisher@other-project.iam.gserviceaccount.com
rejected "service account of another project" "not a service account of the project acme-releases"
run RELEASE_GCP_SERVICE_ACCOUNT=aggkit-publisher@acme-releases.iam.gserviceaccount.com.evil.example
rejected "service account with a suffix" "not a service account of the project"
run RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER=github
rejected "short provider name" "not a full workload identity provider name"
run RELEASE_GCP_PROJECT_ID=ACME
rejected "invalid project id" "not a Google Cloud project id"
run RELEASE_GCP_LOCATION=europe.evil
rejected "invalid location" "not an Artifact Registry location"

# The target must not move between the start of the run and the publication.
run EXPECTED_IMAGE="$GOOD_IMAGE"
expect "unchanged target: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
run EXPECTED_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/other
rejected "target changed after the run started" "changed since the release run started"

# No GITHUB_OUTPUT is fine.
OUT="$(env -i PATH="$PATH" RELEASE_GCP_PROJECT_ID="$GOOD_PROJECT" RELEASE_GCP_LOCATION=europe \
  RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER="$GOOD_PROVIDER" RELEASE_GCP_SERVICE_ACCOUNT="$GOOD_ACCOUNT" \
  RELEASE_IMAGE="$GOOD_IMAGE" "$HERE/check_release_target.sh" 2>&1)"
RC=$?
expect "works without GITHUB_OUTPUT" "$([ "$RC" -eq 0 ] && [ "$OUT" = "$GOOD_IMAGE" ]; echo $?)"

[ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed"; exit 1; }
echo "all tests passed"
