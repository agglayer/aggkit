#!/usr/bin/env bash
# Tests check_release_target.sh: the release target must be named by the
# variables, be of the kind the caller asks for, belong to the configured project
# or namespace and never fall back to a default.
# The tests pass the exit status of a condition to expect(): $? is what is wanted there.
# shellcheck disable=SC2319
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
  OUT="$(env -i PATH="$PATH" GITHUB_OUTPUT="$TMP/output" RELEASE_TARGET_KIND=artifact-registry \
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

# The service account may be a variable of the release environment: preflight does
# not see it, publish does.
run RELEASE_GCP_SERVICE_ACCOUNT= SERVICE_ACCOUNT_OPTIONAL=1
expect "service account optional: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
run RELEASE_GCP_SERVICE_ACCOUNT=aggkit-publisher@other-project.iam.gserviceaccount.com SERVICE_ACCOUNT_OPTIONAL=1
rejected "service account optional but given and wrong" "not a service account of the project"

# The kind of target is given by the caller and nothing else.
run
expect "artifact registry: mode is output" "$(grep -qx "mode=artifact-registry" "$TMP/output"; echo $?)"
run RELEASE_REPOSITORY=agglayer/aggkit
expect "artifact registry is accepted for agglayer/aggkit" "$([ "$RC" -eq 0 ]; echo $?)"
run RELEASE_TARGET_KIND=
rejected "no kind of target" "RELEASE_TARGET_KIND '' is not a kind of release target"
run RELEASE_TARGET_KIND=docker-hub
rejected "unknown kind of target" "RELEASE_TARGET_KIND 'docker-hub' is not a kind of release target"
run RELEASE_GCP_PROJECT_ID= RELEASE_GCP_LOCATION= RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER= RELEASE_GCP_SERVICE_ACCOUNT=
rejected "artifact registry without the Google Cloud variables" "RELEASE_GCP_PROJECT_ID is not set"

# ghcr.io, written with the workflow token. The Google Cloud variables of the
# configuration are not read in this kind.
ghcr() { # [VAR=value ...]
  run RELEASE_TARGET_KIND=ghcr RELEASE_REPOSITORY=agglayer/aggkit-staging RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging/aggkit "$@"
}
ghcr
expect "ghcr target: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "ghcr target: the image is printed" "$([ "$OUT" = "ghcr.io/agglayer/aggkit-staging/aggkit" ]; echo $?)"
expect "ghcr target: outputs" "$(grep -qx "mode=ghcr" "$TMP/output" && grep -qx "registry=ghcr.io" "$TMP/output" && grep -qx "image=ghcr.io/agglayer/aggkit-staging/aggkit" "$TMP/output"; echo $?)"
ghcr RELEASE_REPOSITORY=Agglayer/Aggkit-Staging
expect "ghcr target: the repository name is case insensitive" "$([ "$RC" -eq 0 ]; echo $?)"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging/team/ger-validator-signer
expect "ghcr target: nested image path" "$([ "$RC" -eq 0 ]; echo $?)"
expect "ghcr target: no Google Cloud value is output" "$(grep -qx "project=" "$TMP/output" && grep -qx "service_account=" "$TMP/output"; echo $?)"
ghcr RELEASE_GCP_PROJECT_ID= RELEASE_GCP_LOCATION= RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER= RELEASE_GCP_SERVICE_ACCOUNT=
expect "ghcr target without any Google Cloud variable" "$([ "$RC" -eq 0 ]; echo $?)"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging
expect "ghcr target: the package of the repository itself" "$([ "$RC" -eq 0 ]; echo $?)"
# agglayer/aggkit publishes to the packages of its owner.
ghcr RELEASE_REPOSITORY=agglayer/aggkit RELEASE_IMAGE=ghcr.io/agglayer/aggkit
expect "ghcr target of agglayer/aggkit: ghcr.io/agglayer/aggkit" "$([ "$RC" -eq 0 ]; echo $?)"
ghcr RELEASE_REPOSITORY=agglayer/aggkit RELEASE_IMAGE=ghcr.io/agglayer/ger-validator-signer
expect "ghcr target of agglayer/aggkit: another package of the owner" "$([ "$RC" -eq 0 ]; echo $?)"
ghcr RELEASE_REPOSITORY=agglayer/aggkit RELEASE_IMAGE=ghcr.io/other/aggkit
rejected "ghcr target of agglayer/aggkit in another namespace" "is not a ghcr.io package of agglayer"
ghcr RELEASE_REPOSITORY=agglayer/aggkit RELEASE_IMAGE=ghcr.io/agglayer/aggkit:latest
rejected "ghcr target of agglayer/aggkit with a tag" "without tag or digest"
ghcr RELEASE_REPOSITORY=agglayer/aggkit RELEASE_IMAGE=europe-docker.pkg.dev/acme-releases/aggkit/aggkit
rejected "ghcr kind with an Artifact Registry image" "is not a ghcr.io package of agglayer"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit
rejected "the public package from the staging repository" "is not a package of this repository"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/ger-validator-signer
rejected "another public package from the staging repository" "is not a package of this repository"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging-evil/aggkit
rejected "namespace that only shares the prefix" "is not a package of this repository"
ghcr RELEASE_IMAGE=docker.io/agglayer/aggkit-staging/aggkit
rejected "ghcr mode with another registry" "is not a package of this repository"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging/aggkit:1.0.0
rejected "ghcr image with a tag" "without tag or digest"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging/Aggkit
rejected "ghcr image in upper case" "lower case"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging/
rejected "ghcr namespace without an image" "must be ghcr.io/agglayer/aggkit-staging or ghcr.io/agglayer/aggkit-staging/<image>"
ghcr RELEASE_IMAGE=
rejected "ghcr mode without an image" "RELEASE_IMAGE_AGGKIT is not set"
ghcr RELEASE_REPOSITORY=
rejected "ghcr mode without the repository" "not owner/name"
ghcr RELEASE_IMAGE=ghcr.io/agglayer/aggkit-staging/aggkit@sha256:0000
rejected "ghcr image with a digest" "without tag or digest"
ghcr EXPECTED_IMAGE=ghcr.io/agglayer/aggkit-staging/other
rejected "ghcr target changed after the run started" "changed since the release run started"

# No GITHUB_OUTPUT is fine.
OUT="$(env -i PATH="$PATH" RELEASE_TARGET_KIND=artifact-registry RELEASE_GCP_PROJECT_ID="$GOOD_PROJECT" RELEASE_GCP_LOCATION=europe \
  RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER="$GOOD_PROVIDER" RELEASE_GCP_SERVICE_ACCOUNT="$GOOD_ACCOUNT" \
  RELEASE_IMAGE="$GOOD_IMAGE" "$HERE/check_release_target.sh" 2>&1)"
RC=$?
expect "works without GITHUB_OUTPUT" "$([ "$RC" -eq 0 ] && [ "$OUT" = "$GOOD_IMAGE" ]; echo $?)"

[ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed"; exit 1; }
echo "all tests passed"
