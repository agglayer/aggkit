#!/usr/bin/env bash
# Audits the repository and organization settings that gate releases.
# Read-only: only GET calls are made through the GitHub CLI.
# Branch rules are read from rulesets only; classic branch protection is not checked.
#
# Usage: check_release_settings.sh [--repo owner/name] [--components list] [--no-branch-rules] [--json]
#   --repo        repository to check (same as the REPO variable)
#   --components  comma separated list of what to check, the same option and values
#                 as apply_release_settings.sh: `legacy` (environment `release`, tags
#                 `v*`), the image components `aggkit`, `ger_validator_signer` and
#                 `dev_ui` (environment `release-<component>`, tags `<component>/v*`)
#                 and `sdk` (the npm environment `release-sdk`: reviewed by the npm
#                 approvers team, at most six reviewers, deploys from tags `sdk/v*` and
#                 the default branch). Default: legacy
#   --no-branch-rules  do not check the branch rules (the same option as of
#                 apply_release_settings.sh, for a copy that does not have them yet)
# Env:   REPO (agglayer/aggkit), ORG (owner of REPO), APPROVERS_TEAM
#        (release-approvers), RELEASE_TEAM (release-manager), ENVIRONMENT (release),
#        NPM_APPROVERS_TEAM (npm-publish-approvers), NPM_ENVIRONMENT (release-sdk),
#        IMAGE_VARIABLE (RELEASE_IMAGE_AGGKIT) and GHCR_IMAGE_VARIABLE
#        (RELEASE_GHCR_IMAGE_AGGKIT), the repository variables that name the Artifact
#        Registry image and the ghcr.io package of the legacy environment
# For `legacy` and the image components it also checks the release targets: the
# registries listed by RELEASE_REGISTRIES (ghcr when it is not set), and for each one
# the repository variables that name the image and, for Artifact Registry, the
# workload identity (the same fail-closed check as the release workflow), and that
# the release environment holds no secrets and no variables of its own (an
# environment of a component may hold only RELEASE_GCP_SERVICE_ACCOUNT, because the
# push service account differs per component). Images are published with the
# workflow token to ghcr.io, or with GitHub OIDC to Artifact Registry, so no
# registry credential must exist.
# Besides the controls of the components, it checks that immutable releases are
# enabled: releases start the release workflows.
# Output: one line per control: PASS|FAIL|MANUAL <control>: <detail>
# Exit:   1 when any control FAILs, otherwise 0.
set -uo pipefail

REPO="${REPO:-agglayer/aggkit}"
APPROVERS_TEAM="${APPROVERS_TEAM:-release-approvers}"
RELEASE_TEAM="${RELEASE_TEAM:-release-manager}"
ENVIRONMENT="${ENVIRONMENT:-release}"
NPM_APPROVERS_TEAM="${NPM_APPROVERS_TEAM:-npm-publish-approvers}"
NPM_ENVIRONMENT="${NPM_ENVIRONMENT:-release-sdk}"
MAX_ENV_REVIEWERS=6
IMAGE_VARIABLE="${IMAGE_VARIABLE:-RELEASE_IMAGE_AGGKIT}"
GHCR_IMAGE_VARIABLE="${GHCR_IMAGE_VARIABLE:-RELEASE_GHCR_IMAGE_AGGKIT}"
TARGET_CHECK="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check_release_target.sh"
SELECT_REGISTRIES="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/select_release_registries.sh"

JSON=0
BRANCH_RULES=1
COMPONENTS=legacy
usage() { echo "usage: $0 [--repo owner/name] [--components legacy,aggkit,ger_validator_signer,dev_ui,sdk] [--no-branch-rules] [--json]" >&2; exit 2; }
while [ $# -gt 0 ]; do
  case "$1" in
    --json) JSON=1; shift ;;
    --no-branch-rules) BRANCH_RULES=0; shift ;;
    --repo) [ $# -ge 2 ] || usage; REPO="$2"; shift 2 ;;
    --repo=*) REPO="${1#--repo=}"; shift ;;
    --components) [ $# -ge 2 ] || usage; COMPONENTS="$2"; shift 2 ;;
    --components=*) COMPONENTS="${1#--components=}"; shift ;;
    *) usage ;;
  esac
done
ORG="${ORG:-${REPO%%/*}}"
CHECK_LEGACY=0
CHECK_NPM=0
IMAGE_COMPONENTS=()
TAG_PATTERNS=()
IFS=',' read -r -a _requested <<<"$COMPONENTS"
for c in "${_requested[@]}"; do
  case "${c// /}" in
    legacy) CHECK_LEGACY=1; TAG_PATTERNS+=('v*') ;;
    sdk) CHECK_NPM=1; TAG_PATTERNS+=('*/v*') ;;
    aggkit|ger_validator_signer|dev_ui) IMAGE_COMPONENTS+=("${c// /}"); TAG_PATTERNS+=('*/v*') ;;
    *) echo "unsupported --components '$COMPONENTS': known are legacy, aggkit, ger_validator_signer, dev_ui and sdk" >&2; exit 2 ;;
  esac
done
[ "$CHECK_LEGACY$CHECK_NPM${#IMAGE_COMPONENTS[@]}" != 000 ] || { echo "--components needs at least one value" >&2; exit 2; }
TAG_PATTERNS_JSON="$(printf '%s\n' "${TAG_PATTERNS[@]}" | sort -u | jq -R '"refs/tags/" + .' | jq -sc .)"

for tool in gh jq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing required tool: $tool" >&2; exit 2; }
done

RESULTS=()
FAILED=0

report() { # status control detail
  RESULTS+=("$(jq -cn --arg s "$1" --arg c "$2" --arg d "$3" '{status:$s,control:$c,detail:$d}')")
  [ "$1" = FAIL ] && FAILED=1
  [ "$JSON" -eq 1 ] || printf '%s %s: %s\n' "$1" "$2" "$3"
}

# api PATH: on success stores the body in API_BODY. On failure sets API_STATUS
# to the HTTP status (or "error") and returns 1. Never call it in a subshell.
API_STATUS=""
API_BODY=""
# api PATH [paginate]: with a second argument the endpoint is a JSON array that
# is fetched page by page and merged into one array.
api() {
  local err raw
  err="$(mktemp)"
  API_BODY=""
  if raw="$(gh api ${2:+--paginate} "$1" 2>"$err")"; then
    if [ -n "${2:-}" ]; then
      raw="$(jq -s 'add // []' <<<"$raw")" || { rm -f "$err"; API_STATUS=error; return 1; }
    fi
    API_BODY="$raw"
    rm -f "$err"; API_STATUS=200; return 0
  fi
  API_STATUS="$(grep -o 'HTTP [0-9]*' "$err" | head -n1 | cut -d' ' -f2)"
  API_STATUS="${API_STATUS:-error}"
  rm -f "$err"
  return 1
}

# ruleset_detail ID SOURCE_TYPE ORG: the detail of a ruleset that applies to REPO,
# stored in API_BODY. The repository endpoint serves rulesets inherited from the
# organization to anyone with read access; the organization endpoint needs more
# rights and is only the fallback.
# The same rulesets apply to every branch, so each one is read once: the check runs often and the
# workflow token has a low hourly limit.
declare -A RULESET_CACHE=()
ruleset_detail() {
  if [ -n "${RULESET_CACHE[$1]:-}" ]; then API_BODY="${RULESET_CACHE[$1]}"; return 0; fi
  if ! api "repos/$REPO/rulesets/$1"; then
    [ "$2" = Organization ] || return 1
    api "orgs/$3/rulesets/$1" || return 1
  fi
  RULESET_CACHE[$1]="$API_BODY"
}

# --- 4 (done first: the tag ruleset check needs the release team id) -------
TEAM_ID=""
check_teams() {
  local slug body missing=""
  local slugs=("$RELEASE_TEAM" "$APPROVERS_TEAM")
  [ "$CHECK_NPM" -eq 0 ] || [ "$NPM_APPROVERS_TEAM" = "$APPROVERS_TEAM" ] || slugs+=("$NPM_APPROVERS_TEAM")
  for slug in "${slugs[@]}"; do
    if api "orgs/$ORG/teams/$slug"; then body="$API_BODY"
      [ "$slug" = "$RELEASE_TEAM" ] && TEAM_ID="$(jq -r '.id' <<<"$body")"
    elif [ "$API_STATUS" = 404 ] || [ "$API_STATUS" = 403 ]; then
      missing="$missing $slug($API_STATUS)"
    else
      missing="$missing $slug(error)"
    fi
  done
  if [ -z "$missing" ]; then
    report PASS teams "${slugs[*]} exist in $ORG"
  else
    report MANUAL teams "could not read:$missing; the API answers 404 for a missing team and also for a team the token cannot see, so grant the token org read (read:org) or check https://github.com/orgs/$ORG/teams"
  fi
}

# --- 1 ---------------------------------------------------------------------
check_tag_ruleset() {
  local list ids id summary src detail found=0 best="" ok pats
  pats="$(jq -r 'join(", ")' <<<"$TAG_PATTERNS_JSON")"
  if ! api "repos/$REPO/rulesets?targets=tag&includes_parents=true" paginate; then
    report MANUAL tag-ruleset "cannot read rulesets (HTTP $API_STATUS); check https://github.com/$REPO/settings/rules"
    return
  fi
  list="$API_BODY"
  ids="$(jq -r '.[] | "\(.id)\t\(.source_type // "Repository")\t\(.source // "")"' <<<"$list")"
  while IFS=$'\t' read -r id summary src; do
    [ -n "$id" ] || continue
    ruleset_detail "$id" "$summary" "${src:-$ORG}" || continue
    detail="$API_BODY"
    ok="$(jq -r --argjson pats "$TAG_PATTERNS_JSON" '
      def covers($pat): ((.conditions.ref_name.include // []) | any(. == $pat or . == "~ALL" or . == "refs/tags/**" or . == "refs/tags/*"))
                  and (((.conditions.ref_name.exclude // []) | any(. == $pat)) | not);
      . as $rs
      | ([.rules[].type] ) as $t
      | if (.enforcement == "active") and ($pats | all(. as $p | $rs | covers($p)))
           and ($t | index("creation")) and ($t | index("update"))
           and ($t | index("deletion")) and ($t | index("non_fast_forward"))
        then "yes" else "no" end' <<<"$detail")"
    if [ "$ok" = yes ]; then found=1; best="$detail"; break; fi
  done <<<"$ids"
  if [ "$found" -eq 0 ]; then
    report FAIL tag-ruleset "no active tag ruleset covers $pats with creation, update, deletion and non_fast_forward rules"
    return
  fi
  # Organization admins may bypass the tag ruleset on purpose: that use is
  # recorded in the organization audit log. Any other actor is a failure.
  local name actors bad
  name="$(jq -r '.name' <<<"$best")"
  actors="$(jq -r '[.bypass_actors[]? | "\(.actor_type)#\(.actor_id // "-")(\(.bypass_mode // "always"))"] | if length == 0 then "none" else join(", ") end' <<<"$best")"
  if [ -z "$TEAM_ID" ]; then
    report MANUAL tag-ruleset "ruleset '$name' has the required rules; bypass actors: $actors; the id of team $RELEASE_TEAM is not readable, so verify the bypass list by hand"
    return
  fi
  bad="$(jq -r --argjson tid "$TEAM_ID" '[.bypass_actors[]? | select((.actor_type == "Team" and .actor_id == $tid) or .actor_type == "OrganizationAdmin" | not) | "\(.actor_type)#\(.actor_id // "-")"] | join(", ")' <<<"$best")"
  if ! jq -e --argjson tid "$TEAM_ID" 'any(.bypass_actors[]?; .actor_type == "Team" and .actor_id == $tid)' <<<"$best" >/dev/null; then
    report FAIL tag-ruleset "ruleset '$name' bypass actors: $actors; $RELEASE_TEAM is not among them"
  elif [ -n "$bad" ]; then
    report FAIL tag-ruleset "ruleset '$name' bypass is broader than $RELEASE_TEAM and org admins: $bad (all: $actors)"
  else
    report PASS tag-ruleset "ruleset '$name' is active on $pats with creation, update, deletion, non_fast_forward; bypass actors: $actors"
  fi
}

# --- 2 ---------------------------------------------------------------------
# check_environment CONTROL ENVIRONMENT REVIEWER_TEAM TAG_PATTERN [default-branch]
# The environment must be reviewed by the team, prevent self review, not let
# administrators bypass, and deploy only from the tag pattern (plus the default
# branch when asked for).
check_environment() {
  local control="$1" env_name="$2" team="$3" pattern="$4" with_branch="${5:-}" env pols problems="" want_branch="" where
  if ! api "repos/$REPO/environments/$env_name"; then
    report FAIL "$control" "environment $env_name not readable (HTTP $API_STATUS)"
    return
  fi
  env="$API_BODY"
  jq -e --arg t "$team" 'any(.protection_rules[]?; .type == "required_reviewers" and any(.reviewers[]?; .type == "Team" and (.reviewer.slug == $t or .reviewer.name == $t)))' <<<"$env" >/dev/null \
    || problems="$problems required reviewers do not include team $team;"
  jq -e --argjson max "$MAX_ENV_REVIEWERS" '([.protection_rules[]? | select(.type == "required_reviewers") | .reviewers[]?] | length) <= $max' <<<"$env" >/dev/null \
    || problems="$problems more than $MAX_ENV_REVIEWERS required reviewers;"
  jq -e 'any(.protection_rules[]?; .type == "required_reviewers" and .prevent_self_review == true)' <<<"$env" >/dev/null \
    || problems="$problems prevent_self_review is not enabled;"
  jq -e '.can_admins_bypass == false' <<<"$env" >/dev/null \
    || problems="$problems administrators can bypass the environment protection rules (can_admins_bypass is not false);"
  if [ -n "$with_branch" ]; then
    if api "repos/$REPO"; then want_branch="$(jq -r '.default_branch' <<<"$API_BODY")"; else want_branch=develop; fi
  fi
  if jq -e '.deployment_branch_policy.custom_branch_policies == true' <<<"$env" >/dev/null; then
    if api "repos/$REPO/environments/$env_name/deployment-branch-policies"; then pols="$API_BODY"
      jq -e --arg p "$pattern" --arg b "$want_branch" '(.branch_policies | length) > 0
        and all(.branch_policies[]; (.type == "tag" and .name == $p) or ($b != "" and .type == "branch" and .name == $b))' <<<"$pols" >/dev/null \
        || problems="$problems deployment policies are not restricted to tags $pattern${want_branch:+ and branch $want_branch} ($(jq -r '[.branch_policies[]? | "\(.type):\(.name)"] | join(",")' <<<"$pols"));"
    else
      problems="$problems cannot read deployment policies (HTTP $API_STATUS);"
    fi
  else
    problems="$problems no custom deployment policy;"
  fi
  where="tags $pattern${want_branch:+ and branch $want_branch}"
  if [ -z "$problems" ]; then
    report PASS "$control" "$env_name requires $team, prevents self review, admins cannot bypass, deploys only from $where"
  else
    report FAIL "$control" "$env_name:${problems%;}"
  fi
}

# The images are published with GitHub OIDC and Workload Identity Federation (or
# with the workflow token to the ghcr.io namespace of a copy of the repository),
# so a release environment needs no credential, and its variables would shadow
# the repository variables that name the release target. The one exception is the
# push service account of a component, which differs per component and may be set
# on its environment. Secret values are never readable; only the names are.
# check_environment_credentials SUFFIX ENVIRONMENT [ALLOWED_VARIABLE]
check_environment_credentials() {
  local control="environment-credentials$1" env_name="$2" allowed="${3:-}" secrets variables found="" hint
  hint="check https://github.com/$REPO/settings/environments that it has no secrets and no variables${allowed:+ except $allowed}"
  if ! api "repos/$REPO/environments/$env_name/secrets"; then
    report MANUAL "$control" "cannot read the secrets of environment $env_name (HTTP $API_STATUS); $hint"
    return
  fi
  secrets="$(jq -r '[.secrets[]?.name] | join(", ")' <<<"$API_BODY")"
  if ! api "repos/$REPO/environments/$env_name/variables"; then
    report MANUAL "$control" "cannot read the variables of environment $env_name (HTTP $API_STATUS); $hint"
    return
  fi
  variables="$(jq -r --arg ok "$allowed" '[.variables[]?.name | select(. != $ok)] | join(", ")' <<<"$API_BODY")"
  [ -z "$secrets" ] || found="$found secrets: $secrets;"
  [ -z "$variables" ] || found="$found variables: $variables;"
  if [ -z "$found" ]; then
    report PASS "$control" "environment $env_name has no secrets and no variables${allowed:+ except $allowed}; the publish job authenticates with OIDC (or the workflow token) and reads the repository variables"
  else
    report FAIL "$control" "environment $env_name must have no secrets and no variables${allowed:+ except $allowed} (the publish job needs no credential, and environment variables would shadow the repository variables):${found%;}"
  fi
}

# The release targets are named only by variables. Their values go through the same
# checks as the release workflow runs before publishing, so an unknown registry, a
# missing variable, a registry that is not the project's own Artifact Registry, a
# ghcr.io package outside the allowed namespace or a service account of another
# project fails here too.
# read_variable NAME [ENVIRONMENT]: sets VALUE; returns 1 (and reports MANUAL) when
# it cannot be read. A variable that does not exist is empty.
read_variable() {
  local name="$1" env_name="${2:-}"
  if [ -n "$env_name" ] && api "repos/$REPO/environments/$env_name/variables/$name"; then
    VALUE="$(jq -r '.value // ""' <<<"$API_BODY")"
  elif api "repos/$REPO/actions/variables/$name"; then
    VALUE="$(jq -r '.value // ""' <<<"$API_BODY")"
  elif [ "$API_STATUS" = 404 ]; then
    VALUE=""
  else
    return 1
  fi
}
# check_release_target SUFFIX AR_IMAGE_VARIABLE GHCR_IMAGE_VARIABLE [ENVIRONMENT]: the
# service account is the variable of the environment when it has one, otherwise the
# repository's.
check_release_target() {
  local control="release-target$1" image_var="$2" ghcr_var="$3" env_name="${4:-}" name out rc selection
  local -A vars=()
  if ! read_variable RELEASE_REGISTRIES; then
    report MANUAL "$control" "cannot read the repository variable RELEASE_REGISTRIES (HTTP $API_STATUS); check https://github.com/$REPO/settings/variables/actions"
    return
  fi
  if ! selection="$(RELEASE_REGISTRIES="$VALUE" "$SELECT_REGISTRIES" 2>&1)"; then
    selection="${selection//::error::/}"
    report FAIL "$control" "${selection//$'\n'/; }"
    return
  fi
  if grep -qx 'ghcr=true' <<<"$selection"; then
    if ! read_variable "$ghcr_var"; then
      report MANUAL "$control" "cannot read the repository variable $ghcr_var (HTTP $API_STATUS); check https://github.com/$REPO/settings/variables/actions"
    else
      out="$(env -i PATH="$PATH" RELEASE_TARGET_KIND=ghcr IMAGE_VARIABLE="$ghcr_var" RELEASE_REPOSITORY="$REPO" \
        RELEASE_IMAGE="$VALUE" "$TARGET_CHECK" 2>&1)"
      rc=$?
      if [ "$rc" -eq 0 ]; then
        report PASS "$control" "ghcr.io: the variables name the package $out, written with the workflow token"
      else
        out="${out//::error::/}"
        report FAIL "$control" "ghcr.io: ${out//$'\n'/; }"
      fi
    fi
  fi
  grep -qx 'artifact_registry=true' <<<"$selection" || return 0
  for name in RELEASE_GCP_PROJECT_ID RELEASE_GCP_LOCATION RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER RELEASE_GCP_SERVICE_ACCOUNT "$image_var"; do
    if [ "$name" = RELEASE_GCP_SERVICE_ACCOUNT ]; then
      read_variable "$name" "$env_name" || { report MANUAL "$control" "cannot read the variable $name (HTTP $API_STATUS); check https://github.com/$REPO/settings/variables/actions"; return; }
    else
      read_variable "$name" || { report MANUAL "$control" "cannot read the repository variable $name (HTTP $API_STATUS); check https://github.com/$REPO/settings/variables/actions"; return; }
    fi
    vars[$name]="$VALUE"
  done
  out="$(env -i PATH="$PATH" RELEASE_TARGET_KIND=artifact-registry IMAGE_VARIABLE="$image_var" RELEASE_REPOSITORY="$REPO" \
    RELEASE_GCP_PROJECT_ID="${vars[RELEASE_GCP_PROJECT_ID]}" \
    RELEASE_GCP_LOCATION="${vars[RELEASE_GCP_LOCATION]}" \
    RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER="${vars[RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER]}" \
    RELEASE_GCP_SERVICE_ACCOUNT="${vars[RELEASE_GCP_SERVICE_ACCOUNT]}" \
    RELEASE_IMAGE="${vars[$image_var]}" \
    "$TARGET_CHECK" 2>&1)"
  rc=$?
  if [ "$rc" -eq 0 ]; then
    report PASS "$control" "Artifact Registry: the variables name the release image $out and its workload identity; publication is limited to it"
  else
    out="${out//::error::/}"
    report FAIL "$control" "Artifact Registry: ${out//$'\n'/; }"
  fi
}

# --- 3 ---------------------------------------------------------------------
# Only rulesets are inspected (rules/branches returns ruleset rules); classic
# branch protection is not read and is reported as missing rules.
check_branch_rules() {
  local branch rules refs problems rid rsrc rbody bypass hidden branches=()
  if api "repos/$REPO/git/matching-refs/heads/release/" paginate; then refs="$API_BODY"
    while IFS= read -r branch; do
      [ -n "$branch" ] && branches+=("$branch")
    done < <(jq -r '.[].ref | sub("^refs/heads/"; "")' <<<"$refs" | sort -V)
  fi
  [ "${#branches[@]}" -gt 0 ] || report MANUAL branch-rules "no release/* branch found to check"
  for branch in develop "${branches[@]}"; do
    if ! api "repos/$REPO/rules/branches/$branch" paginate; then
      report MANUAL "branch-rules[$branch]" "cannot read effective rules (HTTP $API_STATUS)"
      continue
    fi
    rules="$API_BODY"
    problems=""
    hidden=""
    jq -e 'any(.[]; .type == "pull_request" and (.parameters.required_approving_review_count // 0) >= 1)' <<<"$rules" >/dev/null \
      || problems="$problems pull_request with at least 1 approval missing (found $(jq -r '[.[] | select(.type == "pull_request") | .parameters.required_approving_review_count] | if length == 0 then "no pull_request rule" else join(",") end' <<<"$rules"));"
    jq -e 'any(.[]; .type == "deletion")' <<<"$rules" >/dev/null || problems="$problems deletion not forbidden;"
    jq -e 'any(.[]; .type == "non_fast_forward")' <<<"$rules" >/dev/null || problems="$problems force push not forbidden;"
    # Bypass actors of every ruleset that contributes a rule to this branch.
    while IFS=$'\t' read -r rid rsrc; do
      [ -n "$rid" ] || continue
      ruleset_detail "$rid" "$rsrc" "$ORG" || { problems="$problems cannot read bypass actors of ruleset $rid (HTTP $API_STATUS);"; continue; }
      rbody="$API_BODY"
      if jq -e '.bypass_actors == null' <<<"$rbody" >/dev/null; then
        hidden="$hidden '$(jq -r '.name' <<<"$rbody")'"
        continue
      fi
      bypass="$(jq -r '[.bypass_actors[]? | "\(.actor_type)#\(.actor_id // "-")"] | join(", ")' <<<"$rbody")"
      [ -z "$bypass" ] || problems="$problems ruleset '$(jq -r '.name' <<<"$rbody")' has bypass actors: $bypass;"
    done < <(jq -r '[.[] | select(.ruleset_id != null) | "\(.ruleset_id)\t\(.ruleset_source_type // "Repository")"] | unique | .[]' <<<"$rules")
    if [ -z "$problems" ] && [ -n "$hidden" ]; then
      report MANUAL "branch-rules[$branch]" "pull_request with at least 1 approval, deletion and force push forbidden; the bypass actors of the organization ruleset$hidden are not visible with this token (they need organization admin), so confirm that list is empty at https://github.com/organizations/$ORG/settings/rules"
    elif [ -z "$problems" ]; then
      report PASS "branch-rules[$branch]" "pull_request with at least 1 approval, deletion and force push forbidden, no bypass actors"
    else
      problems="${problems# }"; report FAIL "branch-rules[$branch]" "${problems%;}"
    fi
  done
}

# Releases start the release workflows, so a published release must stay as it
# was published. 404 is what the API answers when the setting is off.
check_immutable_releases() {
  if api "repos/$REPO/immutable-releases"; then
    if [ "$(jq -r '.enabled' <<<"$API_BODY")" = true ]; then
      report PASS immutable-releases "immutable releases are enabled on $REPO"
    else
      report FAIL immutable-releases "immutable releases are not enabled on $REPO (Settings -> General -> Releases, or: gh api -X PUT repos/$REPO/immutable-releases)"
    fi
  elif [ "$API_STATUS" = 404 ]; then
    report FAIL immutable-releases "immutable releases are not enabled on $REPO (Settings -> General -> Releases, or: gh api -X PUT repos/$REPO/immutable-releases)"
  else
    report MANUAL immutable-releases "cannot read the setting (HTTP $API_STATUS); check https://github.com/$REPO/settings that immutable releases are enabled"
  fi
}

check_teams
check_tag_ruleset
if [ "$CHECK_LEGACY" -eq 1 ]; then
  check_environment environment "$ENVIRONMENT" "$APPROVERS_TEAM" 'v*'
  check_environment_credentials "" "$ENVIRONMENT"
  check_release_target "" "$IMAGE_VARIABLE" "$GHCR_IMAGE_VARIABLE"
fi
for component in ${IMAGE_COMPONENTS[@]+"${IMAGE_COMPONENTS[@]}"}; do
  case "$component" in
    aggkit) component_image_variable=RELEASE_IMAGE_AGGKIT ;;
    ger_validator_signer) component_image_variable=RELEASE_IMAGE_GER_VALIDATOR_SIGNER ;;
    dev_ui) component_image_variable=RELEASE_IMAGE_DEV_UI ;;
  esac
  component_ghcr_variable="RELEASE_GHCR_${component_image_variable#RELEASE_}"
  check_environment "environment[$component]" "release-$component" "$APPROVERS_TEAM" "$component/v*"
  check_environment_credentials "[$component]" "release-$component" RELEASE_GCP_SERVICE_ACCOUNT
  check_release_target "[$component]" "$component_image_variable" "$component_ghcr_variable" "release-$component"
done
if [ "$CHECK_NPM" -eq 1 ]; then
  check_environment environment-npm "$NPM_ENVIRONMENT" "$NPM_APPROVERS_TEAM" 'sdk/v*' default-branch
fi
if [ "$BRANCH_RULES" -eq 1 ]; then
  check_branch_rules
else
  report MANUAL branch-rules "not checked (--no-branch-rules)"
fi
check_immutable_releases

if [ "$JSON" -eq 1 ]; then
  printf '%s\n' "${RESULTS[@]}" | jq -s '.'
fi
exit "$FAILED"
