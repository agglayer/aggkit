#!/usr/bin/env bash
# Reads the list of registries a release publishes to from the repository variable
# RELEASE_REGISTRIES and fails closed on anything it does not know. The value is a
# comma or space separated list of:
#   ghcr               the ghcr.io package named by RELEASE_GHCR_IMAGE_<COMPONENT>,
#                      written with the workflow token (job publish-ghcr)
#   artifact-registry  the Google Artifact Registry image named by
#                      RELEASE_IMAGE_<COMPONENT> and the RELEASE_GCP_* variables,
#                      written with GitHub OIDC and Workload Identity Federation (job
#                      publish)
# When the variable is not set, the release publishes to ghcr only.
#
# Env:    RELEASE_REGISTRIES  the value of the variable (unset or empty: ghcr)
# Output: ghcr=true|false and artifact_registry=true|false, on stdout and appended to
#         GITHUB_OUTPUT when it is set.
# Exit:   0 when the list is valid and not empty, 1 otherwise.
set -uo pipefail

value="${RELEASE_REGISTRIES:-ghcr}"
ghcr=false
artifact_registry=false
problems=0
IFS=$', \t' read -ra entries <<<"$value"
for entry in ${entries[@]+"${entries[@]}"}; do
  case "$entry" in
    ghcr) ghcr=true ;;
    artifact-registry) artifact_registry=true ;;
    '') ;;
    *)
      printf "::error::RELEASE_REGISTRIES has the unknown registry '%s'; the known ones are ghcr and artifact-registry\n" "$entry"
      problems=$((problems + 1))
      ;;
  esac
done
if [ "$problems" -eq 0 ] && [ "$ghcr" = false ] && [ "$artifact_registry" = false ]; then
  echo "::error::RELEASE_REGISTRIES names no registry"
  problems=1
fi
[ "$problems" -eq 0 ] || exit 1

out="ghcr=${ghcr}
artifact_registry=${artifact_registry}"
printf '%s\n' "$out"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  printf '%s\n' "$out" >>"$GITHUB_OUTPUT"
fi
