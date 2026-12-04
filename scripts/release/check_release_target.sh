#!/usr/bin/env bash
# Fail-closed check of the release image target before anything is published.
# The target is named only by repository variables, never by a default in the
# workflow, so a missing or wrong variable stops the release instead of sending
# the images to a public or foreign registry.
#
# Env (all required, values come from the repository variables):
#   RELEASE_GCP_PROJECT_ID                  Google Cloud project that owns the repository
#   RELEASE_GCP_LOCATION                    Artifact Registry location, for example europe
#   RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER  projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>
#   RELEASE_GCP_SERVICE_ACCOUNT             <name>@<project>.iam.gserviceaccount.com
#   RELEASE_IMAGE                           <location>-docker.pkg.dev/<project>/<repository>/<image>, no tag or digest
# Optional:
#   EXPECTED_IMAGE   the image the earlier jobs of the run were built for; the
#                    target must still be the same one
#   IMAGE_VARIABLE   name of the variable that holds RELEASE_IMAGE, used in messages
#                    (default RELEASE_IMAGE)
# Output: the validated image on stdout; image, registry, project, location,
#         provider and service account are also appended to GITHUB_OUTPUT when set.
# Exit:   0 when the target is valid, 1 otherwise (every problem is printed).
set -uo pipefail

IMAGE_VARIABLE="${IMAGE_VARIABLE:-RELEASE_IMAGE}"
PROJECT="${RELEASE_GCP_PROJECT_ID:-}"
LOCATION="${RELEASE_GCP_LOCATION:-}"
PROVIDER="${RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER:-}"
SERVICE_ACCOUNT="${RELEASE_GCP_SERVICE_ACCOUNT:-}"
IMAGE="${RELEASE_IMAGE:-}"
EXPECTED_IMAGE="${EXPECTED_IMAGE:-}"

problems=0
problem() {
  printf '::error::%s\n' "$*"
  problems=$((problems + 1))
}

require() { # variable-name value
  [ -n "$2" ] || problem "the repository variable $1 is not set; releases publish only to the target it names"
}
require RELEASE_GCP_PROJECT_ID "$PROJECT"
require RELEASE_GCP_LOCATION "$LOCATION"
require RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER "$PROVIDER"
require RELEASE_GCP_SERVICE_ACCOUNT "$SERVICE_ACCOUNT"
require "$IMAGE_VARIABLE" "$IMAGE"

# Shape of each value, so that nothing is interpolated into a pattern unchecked.
if [ -n "$PROJECT" ] && ! [[ "$PROJECT" =~ ^[a-z][a-z0-9-]{4,28}[a-z0-9]$ ]]; then
  problem "RELEASE_GCP_PROJECT_ID '$PROJECT' is not a Google Cloud project id"
  PROJECT=""
fi
if [ -n "$LOCATION" ] && ! [[ "$LOCATION" =~ ^[a-z]+(-[a-z0-9]+)*$ ]]; then
  problem "RELEASE_GCP_LOCATION '$LOCATION' is not an Artifact Registry location"
  LOCATION=""
fi
if [ -n "$PROVIDER" ] && ! [[ "$PROVIDER" =~ ^projects/[0-9]+/locations/global/workloadIdentityPools/[a-z0-9-]+/providers/[a-z0-9-]+$ ]]; then
  problem "RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER is not a full workload identity provider name (projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>)"
fi
if [ -n "$SERVICE_ACCOUNT" ] && [ -n "$PROJECT" ] \
  && ! [[ "$SERVICE_ACCOUNT" =~ ^[a-z][a-z0-9-]{4,28}[a-z0-9]@${PROJECT}\.iam\.gserviceaccount\.com$ ]]; then
  problem "RELEASE_GCP_SERVICE_ACCOUNT '$SERVICE_ACCOUNT' is not a service account of the project $PROJECT"
fi

# The image must be a path in this project's Artifact Registry host: no
# ghcr.io, Docker Hub, gcr.io or another project, and no tag or digest (tags are
# set by the workflow from the release version).
REGISTRY=""
if [ -n "$IMAGE" ] && [ -n "$PROJECT" ] && [ -n "$LOCATION" ]; then
  REGISTRY="${LOCATION}-docker.pkg.dev"
  prefix="${REGISTRY}/${PROJECT}/"
  if [ "${IMAGE#"$prefix"}" = "$IMAGE" ]; then
    problem "$IMAGE_VARIABLE '$IMAGE' is not in this repository's own registry: it must start with ${prefix}"
  elif ! [[ "${IMAGE#"$prefix"}" =~ ^[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._/-]*$ ]] || [[ "$IMAGE" == *//* ]] \
    || [[ "$IMAGE" == */ ]]; then
    problem "$IMAGE_VARIABLE '$IMAGE' must be ${prefix}<repository>/<image>, lower case, without tag or digest"
  fi
fi

if [ -n "$EXPECTED_IMAGE" ] && [ -n "$IMAGE" ] && [ "$IMAGE" != "$EXPECTED_IMAGE" ]; then
  problem "$IMAGE_VARIABLE changed since the release run started: it was '$EXPECTED_IMAGE' and is now '$IMAGE'"
fi

if [ "$problems" -ne 0 ]; then
  exit 1
fi

if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    echo "image=${IMAGE}"
    echo "registry=${REGISTRY}"
    echo "project=${PROJECT}"
    echo "location=${LOCATION}"
    echo "provider=${PROVIDER}"
    echo "service_account=${SERVICE_ACCOUNT}"
  } >>"$GITHUB_OUTPUT"
fi
printf '%s\n' "$IMAGE"
