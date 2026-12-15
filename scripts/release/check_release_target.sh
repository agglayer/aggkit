#!/usr/bin/env bash
# Fail-closed check of the release image target before anything is published.
# The target is named only by repository variables, never by a default in the
# workflow, so a missing or wrong variable stops the release instead of sending
# the images to a public or foreign registry.
#
# Two kinds of target exist:
#   artifact-registry  a path in the Google Artifact Registry of the project; the
#                      publish job authenticates with GitHub OIDC and Workload
#                      Identity Federation (no secret, no key, no token). This is
#                      the only kind agglayer/aggkit publishes to. It is selected
#                      when any of the RELEASE_GCP_* variables is set, and then all
#                      of them are required.
#   ghcr               an image under ghcr.io/<this repository>/, written with the
#                      workflow token. Only for copies of the repository (a staging
#                      or a private repository) that have no Google Cloud identity
#                      yet. It is used when no RELEASE_GCP_* variable is set. It can
#                      never name a package of another repository, so it cannot reach
#                      a public package, and it is refused for agglayer/aggkit.
#
# Env (values come from the repository variables):
#   RELEASE_REPOSITORY                      owner/name of the repository running the release
#   RELEASE_GCP_PROJECT_ID                  Google Cloud project that owns the repository
#   RELEASE_GCP_LOCATION                    Artifact Registry location, for example europe
#   RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER  projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>
#   RELEASE_GCP_SERVICE_ACCOUNT             <name>@<project>.iam.gserviceaccount.com
#   RELEASE_IMAGE                           <location>-docker.pkg.dev/<project>/<repository>/<image>
#                                           or ghcr.io/<owner>/<repo>/<image>, no tag or digest
# Optional:
#   EXPECTED_IMAGE   the image the earlier jobs of the run were built for; the
#                    target must still be the same one
#   IMAGE_VARIABLE   name of the variable that holds RELEASE_IMAGE, used in messages
#                    (default RELEASE_IMAGE)
#   SERVICE_ACCOUNT_OPTIONAL=1
#                    do not require RELEASE_GCP_SERVICE_ACCOUNT (still checked when set).
#                    The service account of a component may be a variable of its release
#                    environment, which only the publish job can read.
# Output: the validated image on stdout; image, mode, registry, project, location,
#         provider and service account are also appended to GITHUB_OUTPUT when set.
# Exit:   0 when the target is valid, 1 otherwise (every problem is printed).
set -uo pipefail

IMAGE_VARIABLE="${IMAGE_VARIABLE:-RELEASE_IMAGE}"
REPOSITORY="${RELEASE_REPOSITORY:-}"
PROJECT="${RELEASE_GCP_PROJECT_ID:-}"
LOCATION="${RELEASE_GCP_LOCATION:-}"
PROVIDER="${RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER:-}"
SERVICE_ACCOUNT="${RELEASE_GCP_SERVICE_ACCOUNT:-}"
IMAGE="${RELEASE_IMAGE:-}"
EXPECTED_IMAGE="${EXPECTED_IMAGE:-}"
SERVICE_ACCOUNT_OPTIONAL="${SERVICE_ACCOUNT_OPTIONAL:-}"
# The repositories whose images are public: they publish only to Artifact Registry.
PUBLIC_REPOSITORY="agglayer/aggkit"

problems=0
problem() {
  printf '::error::%s\n' "$*"
  problems=$((problems + 1))
}

require() { # variable-name value
  [ -n "$2" ] || problem "the repository variable $1 is not set; releases publish only to the target it names"
}

# Which kind of target the variables describe.
MODE=ghcr
if [ -n "$PROJECT$LOCATION$PROVIDER$SERVICE_ACCOUNT" ]; then
  MODE=artifact-registry
fi

REGISTRY=""
if [ "$MODE" = artifact-registry ]; then
  require RELEASE_GCP_PROJECT_ID "$PROJECT"
  require RELEASE_GCP_LOCATION "$LOCATION"
  require RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER "$PROVIDER"
  [ -n "$SERVICE_ACCOUNT_OPTIONAL" ] || require RELEASE_GCP_SERVICE_ACCOUNT "$SERVICE_ACCOUNT"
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
else
  # No Google Cloud identity: only a copy of the repository may publish, and only
  # to a package that belongs to the repository itself.
  require "$IMAGE_VARIABLE" "$IMAGE"
  REPOSITORY="${REPOSITORY,,}"
  if ! [[ "$REPOSITORY" =~ ^[a-z0-9][a-z0-9-]*/[a-z0-9._-]+$ ]]; then
    problem "RELEASE_REPOSITORY '$REPOSITORY' is not owner/name"
    REPOSITORY=""
  fi
  if [ "$REPOSITORY" = "$PUBLIC_REPOSITORY" ]; then
    problem "$REPOSITORY publishes only to Artifact Registry: set RELEASE_GCP_PROJECT_ID, RELEASE_GCP_LOCATION, RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER and RELEASE_GCP_SERVICE_ACCOUNT"
  elif [ -n "$REPOSITORY" ] && [ -n "$IMAGE" ]; then
    prefix="ghcr.io/${REPOSITORY}/"
    if [ "${IMAGE#"$prefix"}" = "$IMAGE" ]; then
      problem "$IMAGE_VARIABLE '$IMAGE' is not a package of this repository: without the RELEASE_GCP_* variables a release publishes only to ${prefix}<image> with the workflow token"
    elif ! [[ "${IMAGE#"$prefix"}" =~ ^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*)*$ ]]; then
      problem "$IMAGE_VARIABLE '$IMAGE' must be ${prefix}<image>, lower case, without tag or digest"
    else
      REGISTRY="ghcr.io"
    fi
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
    echo "mode=${MODE}"
    echo "registry=${REGISTRY}"
    echo "project=${PROJECT}"
    echo "location=${LOCATION}"
    echo "provider=${PROVIDER}"
    echo "service_account=${SERVICE_ACCOUNT}"
  } >>"$GITHUB_OUTPUT"
fi
printf '%s\n' "$IMAGE"
