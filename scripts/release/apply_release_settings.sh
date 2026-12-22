#!/usr/bin/env bash
# Applies the repository settings that gate releases, idempotently.
# Without --apply it is a dry run: it reads the live settings (GET calls only),
# prints the change set as the `gh api` calls it would make, with a diff against
# the live state, and changes nothing.
#
# What it manages (repository level, through the REST API):
#   - the tag ruleset: creation, update, deletion and force pushes on the release
#     tags are limited to the release team (the only bypass actor, besides the
#     organization admins already listed in an existing ruleset)
#   - branch rules for develop, release/* (and release/*/* for components): a pull
#     request with at least one approval, no deletion, no force push. They are
#     added to the existing branch ruleset, never as a duplicate
#   - the release environments: required reviewers, prevent self review, no admin
#     bypass, and deployment only from the release tag pattern. The npm
#     environment (sdk) is reviewed by the organization team npm-publish-approvers
#     plus the owning team(s), at most six reviewers, and may also deploy from the
#     default branch
#   - immutable releases: GitHub Releases cannot be changed or deleted after they
#     are published (releases start the release workflows)
#   - the release target variables. RELEASE_REGISTRIES lists the registries a
#     release publishes to (ghcr when it is not set). The ghcr.io package of each
#     component is named by RELEASE_GHCR_IMAGE_<COMPONENT>: with --ghcr the script
#     sets it (aggkit: ghcr.io/<repository>; another component: ghcr.io/<owner>/<image>
#     for agglayer/aggkit, ghcr.io/<repository>/<image> for a copy). When
#     RELEASE_REGISTRIES names artifact-registry, the variables that name the Google
#     Artifact Registry image and the workload identity are reported, never written
# It never changes organization teams, Google Cloud resources, package settings,
# secrets or tokens, and the only variables it writes are those of --ghcr: for the
# rest it prints the request text to hand to whoever owns them. Images are published
# with the workflow token (ghcr.io) or GitHub OIDC and Workload Identity Federation
# (Artifact Registry), so there is no registry credential to create or store.
#
# Usage: apply_release_settings.sh [--repo owner/name] [--components list] [--ghcr] [--no-branch-rules] [--apply]
#   --repo        repository to configure (default agglayer/aggkit)
#   --components  comma separated list of: legacy, aggkit, ger_validator_signer,
#                 sdk, dev_ui (default legacy)
#                   legacy  environment `release`, tags `v*`
#                   <name>  environment `release-<name>`, tags `<name>/v*`
#                   sdk     reviewers are the npm teams (see NPM_APPROVERS_TEAM)
#                 The ruleset always covers `refs/tags/v*`; `refs/tags/*/v*` is
#                 added as soon as a component other than legacy is listed.
#   --ghcr        set RELEASE_GHCR_IMAGE_<COMPONENT>, the ghcr.io package each image
#                 component is published to with the workflow token
#   --no-branch-rules
#                 do not touch the branch rules (a throwaway copy where changes are merged
#                 without a second reviewer until the rules are wanted)
#   --apply       make the changes (default: dry run)
# Env:   APPROVERS_TEAM (release-approvers), RELEASE_TEAM (release-manager),
#        NPM_APPROVERS_TEAM (npm-publish-approvers), NPM_OWNER_TEAMS (space separated
#        slugs of the teams that own the npm package, default aggkit; empty for none),
#        TAG_RULESET_NAME (release-tags), BRANCH_RULESET_NAME (Merge only PR ruleset)
# Exit:  0 when the live state already matches or the changes were made (dry run:
#        always 0 unless a read fails); 1 when a call failed or a dependency
#        (a team) is missing so that part could not be applied; 2 on bad usage.
# Afterwards run check_release_settings.sh to confirm the result.
set -uo pipefail

REPO="agglayer/aggkit"
COMPONENTS="legacy"
APPLY=0
GHCR=0
BRANCH_RULES=1
APPROVERS_TEAM="${APPROVERS_TEAM:-release-approvers}"
RELEASE_TEAM="${RELEASE_TEAM:-release-manager}"
NPM_APPROVERS_TEAM="${NPM_APPROVERS_TEAM:-npm-publish-approvers}"
NPM_OWNER_TEAMS="${NPM_OWNER_TEAMS-aggkit}"
MAX_ENV_REVIEWERS=6
TAG_RULESET_NAME="${TAG_RULESET_NAME:-release-tags}"
BRANCH_RULESET_NAME="${BRANCH_RULESET_NAME:-Merge only PR ruleset}"
KNOWN_COMPONENTS="legacy aggkit ger_validator_signer sdk dev_ui"

usage() { sed -n '/^# Usage:/,/^# Afterwards/p' "$0" | sed 's/^# \{0,1\}//' >&2; }

while [ $# -gt 0 ]; do
  case "$1" in
    --repo) [ $# -ge 2 ] || { usage; exit 2; }; REPO="$2"; shift 2 ;;
    --repo=*) REPO="${1#--repo=}"; shift ;;
    --components) [ $# -ge 2 ] || { usage; exit 2; }; COMPONENTS="$2"; shift 2 ;;
    --components=*) COMPONENTS="${1#--components=}"; shift ;;
    --apply) APPLY=1; shift ;;
    --ghcr) GHCR=1; shift ;;
    --no-branch-rules) BRANCH_RULES=0; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage; exit 2 ;;
  esac
done

case "$REPO" in */*) ;; *) echo "--repo must be owner/name, got: $REPO" >&2; exit 2 ;; esac
ORG="${ORG:-${REPO%%/*}}"

for tool in gh jq diff; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing required tool: $tool" >&2; exit 2; }
done

TARGETS=()
HAS_COMPONENTS=0
HAS_NPM=0
IFS=',' read -r -a _requested <<<"$COMPONENTS"
for c in "${_requested[@]}"; do
  c="${c// /}"
  [ -n "$c" ] || continue
  case " $KNOWN_COMPONENTS " in
    *" $c "*) ;;
    *) echo "unknown component: $c (known: $KNOWN_COMPONENTS)" >&2; exit 2 ;;
  esac
  [ "$c" = legacy ] || HAS_COMPONENTS=1
  [ "$c" != sdk ] || HAS_NPM=1
  TARGETS+=("$c")
done
[ "${#TARGETS[@]}" -gt 0 ] || { echo "--components needs at least one value" >&2; exit 2; }

CHANGES=0
FAILED=0
SKIPPED=0
MODE="dry run"
[ "$APPLY" -eq 1 ] && MODE="apply"

section() { printf '\n== %s ==\n' "$1"; }
info() { printf '%s\n' "$*"; }
fail() { printf 'ERROR: %s\n' "$*" >&2; FAILED=1; }

API_STATUS=""
API_BODY=""
# api PATH [paginate]: GET. On success stores the body in API_BODY; otherwise
# sets API_STATUS to the HTTP status (or "error") and returns 1. With a second
# argument the endpoint is a JSON array fetched page by page and merged.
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

# mutate METHOD PATH [BODY]: prints the call; makes it only with --apply.
mutate() {
  local method="$1" path="$2" body="${3:-}"
  CHANGES=$((CHANGES + 1))
  if [ "$APPLY" -eq 1 ]; then printf '  run: '; else printf '  would run: '; fi
  printf 'gh api -X %s %s%s\n' "$method" "$path" "${body:+ --input -}"
  if [ -n "$body" ]; then jq . <<<"$body" | sed 's/^/        /'; fi
  [ "$APPLY" -eq 1 ] || return 0
  if [ -n "$body" ]; then
    printf '%s' "$body" | gh api -X "$method" "$path" --input - >/dev/null || fail "$method $path failed"
  else
    gh api -X "$method" "$path" >/dev/null || fail "$method $path failed"
  fi
}

show_diff() { # live desired
  diff -u --label live --label desired <(jq -S . <<<"$1") <(jq -S . <<<"$2") | tail -n +3 | sed 's/^/    /' || true
}

# --- teams -------------------------------------------------------------------
# A team id is a JSON number, or a quoted placeholder when the team cannot be
# read (the dry run then still prints the full change set).
NEEDS_ACCESS_TEAMS=""
APPROVERS_ID=""
RELEASE_ID=""
MISSING_TEAMS=""
NPM_TEAM_IDS="[]"
MISSING_NPM_TEAMS=""
resolve_teams() {
  section "Teams"
  if api "orgs/$ORG/teams/$RELEASE_TEAM"; then RELEASE_ID="$(jq -c '.id' <<<"$API_BODY")"; info "ok    team $RELEASE_TEAM (id $RELEASE_ID)"
  else RELEASE_ID="\"<id of team $RELEASE_TEAM>\""; MISSING_TEAMS="$MISSING_TEAMS $RELEASE_TEAM"
    info "MISSING team $RELEASE_TEAM (HTTP $API_STATUS); the API also answers this for a team the token cannot see"; fi
  if api "orgs/$ORG/teams/$APPROVERS_TEAM"; then APPROVERS_ID="$(jq -c '.id' <<<"$API_BODY")"; info "ok    team $APPROVERS_TEAM (id $APPROVERS_ID)"
  else APPROVERS_ID="\"<id of team $APPROVERS_TEAM>\""; MISSING_TEAMS="$MISSING_TEAMS $APPROVERS_TEAM"
    info "MISSING team $APPROVERS_TEAM (HTTP $API_STATUS)"; fi
  if [ -n "$MISSING_TEAMS" ]; then
    info "The tag ruleset and the environments need the teams: they are shown below with placeholder ids"
    [ "$APPLY" -eq 0 ] || info "and are NOT applied until the teams exist. Branch rules do not need them."
  fi
  if [[ "$APPROVERS_ID" =~ ^[0-9]+$ ]] && ! api "orgs/$ORG/teams/$APPROVERS_TEAM/repos/$REPO"; then
    info "note  team $APPROVERS_TEAM has no access to $REPO; reviewers must have at least read access (see the requests below)"
    NEEDS_ACCESS_TEAMS="$NEEDS_ACCESS_TEAMS $APPROVERS_TEAM"
  fi
  [ "$HAS_NPM" -eq 0 ] || resolve_npm_teams
}

# The npm environments are reviewed by the npm approvers team of the organization
# and by the team that owns the package. A team that cannot be read is shown as a
# placeholder; it blocks only the npm environments.
resolve_npm_teams() {
  local slug id
  for slug in "$NPM_APPROVERS_TEAM" $NPM_OWNER_TEAMS; do
    if api "orgs/$ORG/teams/$slug"; then
      id="$(jq -c '.id' <<<"$API_BODY")"; info "ok    team $slug (id $id)"
      if ! api "orgs/$ORG/teams/$slug/repos/$REPO"; then
        info "note  team $slug has no access to $REPO; reviewers must have at least read access (see the requests below)"
        NEEDS_ACCESS_TEAMS="$NEEDS_ACCESS_TEAMS $slug"
      fi
    else
      id="\"<id of team $slug>\""; MISSING_NPM_TEAMS="$MISSING_NPM_TEAMS $slug"
      info "MISSING team $slug (HTTP $API_STATUS)"
    fi
    NPM_TEAM_IDS="$(jq -c --argjson id "$id" '. + [$id]' <<<"$NPM_TEAM_IDS")"
  done
  if [ "$(jq 'length' <<<"$NPM_TEAM_IDS")" -gt "$MAX_ENV_REVIEWERS" ]; then
    fail "the npm environment would have more than $MAX_ENV_REVIEWERS reviewers; reduce NPM_OWNER_TEAMS"
  fi
}

DEFAULT_BRANCH=""
default_branch() {
  if [ -z "$DEFAULT_BRANCH" ]; then
    if api "repos/$REPO"; then DEFAULT_BRANCH="$(jq -r '.default_branch' <<<"$API_BODY")"; else DEFAULT_BRANCH=develop; fi
  fi
  printf '%s' "$DEFAULT_BRANCH"
}

# --- rulesets ------------------------------------------------------------------
# norm: the fields that matter, in a canonical order, so two rulesets compare equal.
NORM='{name, target, enforcement,
  conditions: {ref_name: {include: ((.conditions.ref_name.include // []) | sort), exclude: ((.conditions.ref_name.exclude // []) | sort)}},
  rules: ([.rules[]? | {type} + (if .parameters then {parameters} else {} end)] | sort_by(.type)),
  bypass_actors: ([.bypass_actors[]? | {actor_id, actor_type, bypass_mode: (.bypass_mode // "always")}] | sort_by(.actor_type, (.actor_id // 0)))}'

# body: what is sent. Rules without parameters carry none.
BODY='{name, target, enforcement,
  conditions: {ref_name: {include: ((.conditions.ref_name.include // []) | unique), exclude: (.conditions.ref_name.exclude // [])}},
  rules: [.rules[]? | if .parameters then {type, parameters} else {type} end],
  bypass_actors: [.bypass_actors[]? | {actor_id, actor_type, bypass_mode: (.bypass_mode // "always")}]}'

# find_ruleset NAME TARGET: stores the detail of the repository ruleset in
# RULESET_LIVE ("" when absent). Returns 1 when the ruleset list cannot be read.
RULESET_LIVE=""
RULESET_ID=""
find_ruleset() {
  RULESET_LIVE=""; RULESET_ID=""
  if ! api "repos/$REPO/rulesets?includes_parents=false" paginate; then
    fail "cannot list rulesets of $REPO (HTTP $API_STATUS); repository admin access is needed"
    return 1
  fi
  RULESET_ID="$(jq -r --arg n "$1" --arg t "$2" 'first(.[] | select(.name == $n and .target == $t and ((.source_type // "Repository") == "Repository")) | .id) // empty' <<<"$API_BODY")"
  [ -n "$RULESET_ID" ] || return 0
  if ! api "repos/$REPO/rulesets/$RULESET_ID"; then
    fail "cannot read ruleset $RULESET_ID of $REPO (HTTP $API_STATUS)"
    RULESET_ID=""
    return 1
  fi
  RULESET_LIVE="$API_BODY"
}

# upsert_ruleset LABEL DESIRED_NORMALISED_BODY: creates or updates RULESET_ID.
upsert_ruleset() {
  local label="$1" desired="$2" body
  body="$(jq -c "$BODY" <<<"$desired")"
  if [ -z "$RULESET_LIVE" ]; then
    info "CREATE $label"
    mutate POST "repos/$REPO/rulesets" "$body"
  elif [ "$(jq -cS "$NORM" <<<"$RULESET_LIVE")" = "$(jq -cS "$NORM" <<<"$desired")" ]; then
    info "ok     $label is up to date"
  else
    info "UPDATE $label (ruleset $RULESET_ID)"
    show_diff "$(jq "$NORM" <<<"$RULESET_LIVE")" "$(jq "$NORM" <<<"$desired")"
    mutate PUT "repos/$REPO/rulesets/$RULESET_ID" "$body"
  fi
}

ensure_tag_ruleset() {
  section "Tag ruleset '$TAG_RULESET_NAME'"
  if [ -n "$MISSING_TEAMS" ] && [ "$APPLY" -eq 1 ]; then info "SKIP   teams are missing"; SKIPPED=1; return; fi
  find_ruleset "$TAG_RULESET_NAME" tag || return
  local include='["refs/tags/v*"]'
  [ "$HAS_COMPONENTS" -eq 0 ] || include='["refs/tags/v*", "refs/tags/*/v*"]'
  local base="$RULESET_LIVE"
  [ -n "$base" ] || base='{"name":"","target":"tag","enforcement":"active","conditions":{"ref_name":{"include":[],"exclude":[]}},"rules":[],"bypass_actors":[]}'
  local desired
  desired="$(jq --arg name "$TAG_RULESET_NAME" --argjson inc "$include" --argjson rid "$RELEASE_ID" '
    .name = $name | .target = "tag" | .enforcement = "active"
    | .conditions.ref_name.include = ((.conditions.ref_name.include // []) + $inc | unique)
    | .conditions.ref_name.exclude = ((.conditions.ref_name.exclude // []) - $inc)
    | .rules = ((.rules // []) as $r
        | [$r[] | select(.type | IN("creation","update","deletion","non_fast_forward") | not)]
        + [{type:"creation"},{type:"update"},{type:"deletion"},{type:"non_fast_forward"}])
    | .bypass_actors = ([{actor_id: $rid, actor_type: "Team", bypass_mode: "always"}]
        + [(.bypass_actors // [])[] | select(.actor_type == "OrganizationAdmin")])' <<<"$base")"
  upsert_ruleset "tag ruleset covering $(jq -r '.conditions.ref_name.include | join(", ")' <<<"$desired")" "$desired"
}

ensure_branch_rules() {
  section "Branch rules in '$BRANCH_RULESET_NAME'"
  find_ruleset "$BRANCH_RULESET_NAME" branch || return
  local default_branch inc='["refs/heads/release/*"]'
  default_branch="$(default_branch)"
  [ "$HAS_COMPONENTS" -eq 0 ] || inc='["refs/heads/release/*", "refs/heads/release/*/*"]'
  local base="$RULESET_LIVE"
  [ -n "$base" ] || base='{"name":"","target":"branch","enforcement":"active","conditions":{"ref_name":{"include":[],"exclude":[]}},"rules":[],"bypass_actors":[]}'
  local desired
  desired="$(jq --arg name "$BRANCH_RULESET_NAME" --arg defb "$default_branch" --argjson inc "$inc" '
    .name = $name | .target = "branch" | .enforcement = "active"
    | (.conditions.ref_name.include // []) as $have
    | .conditions.ref_name.include =
        ($have + $inc
         + (if $defb == "develop" and ($have | index("~DEFAULT_BRANCH")) then [] else ["refs/heads/develop"] end)
         | unique)
    | .rules = (
        (.rules // [])
        | (if any(.[]; .type == "pull_request")
           then map(if .type == "pull_request" and ((.parameters.required_approving_review_count // 0) < 1)
                    then .parameters.required_approving_review_count = 1 else . end)
           else . + [{type: "pull_request", parameters: {required_approving_review_count: 1,
                dismiss_stale_reviews_on_push: true, require_code_owner_review: false,
                require_last_push_approval: false, required_review_thread_resolution: false}}] end)
        | (if any(.[]; .type == "deletion") then . else . + [{type: "deletion"}] end)
        | (if any(.[]; .type == "non_fast_forward") then . else . + [{type: "non_fast_forward"}] end))' <<<"$base")"
  [ -n "$RULESET_LIVE" ] || info "note   no ruleset named '$BRANCH_RULESET_NAME' exists yet, so one is created"
  upsert_ruleset "branch rules for $(jq -r '.conditions.ref_name.include | join(", ")' <<<"$desired")" "$desired"
}

# --- environments -------------------------------------------------------------
env_state() { # environment JSON (or null) -> comparable state
  jq -cS '{
    reviewers: ([.protection_rules[]? | select(.type == "required_reviewers") | .reviewers[]? | {type, id: .reviewer.id}] | sort_by(.type, .id)),
    prevent_self_review: (any(.protection_rules[]?; .type == "required_reviewers" and .prevent_self_review == true)),
    can_admins_bypass: (if .can_admins_bypass == false then false else true end),
    custom_branch_policies: (.deployment_branch_policy.custom_branch_policies // false)}' <<<"$1"
}

# ensure_environment NAME TAG_PATTERN REVIEWER_TEAM_IDS_JSON [with-default-branch]
# The deployment policies are exactly the tag pattern, plus the default branch
# when asked for.
ensure_environment() {
  local env="$1" pattern="$2" reviewer_ids="$3" with_branch="${4:-}" live="null" desired state_live state_desired body
  section "Environment '$env' (deploys from tags $pattern${with_branch:+ and the default branch})"
  if [ -n "$MISSING_TEAMS" ] && [ "$APPLY" -eq 1 ]; then info "SKIP   teams are missing"; SKIPPED=1; return; fi
  if [ -n "$with_branch" ] && [ -n "$MISSING_NPM_TEAMS" ] && [ "$APPLY" -eq 1 ]; then
    info "SKIP   teams are missing:$MISSING_NPM_TEAMS"; SKIPPED=1; return
  fi
  if api "repos/$REPO/environments/$env"; then live="$API_BODY"
  elif [ "$API_STATUS" != 404 ]; then fail "cannot read environment $env (HTTP $API_STATUS)"; return
  fi
  desired="$(jq -cn --argjson ids "$reviewer_ids" '{
    reviewers: [$ids[] | {type: "Team", id: .}], prevent_self_review: true,
    can_admins_bypass: false, custom_branch_policies: true}')"
  state_live="$(env_state "$live")"
  state_desired="$(jq -cS . <<<"$desired")"
  if [ "$live" = null ]; then
    info "CREATE environment $env"
  elif [ "$state_live" = "$state_desired" ]; then
    info "ok     environment protection rules are up to date"
  else
    info "UPDATE environment $env"
    show_diff "$state_live" "$state_desired"
  fi
  if [ "$live" = null ] || [ "$state_live" != "$state_desired" ]; then
    body="$(jq -c '{reviewers, prevent_self_review, can_admins_bypass,
      deployment_branch_policy: {protected_branches: false, custom_branch_policies: true}}' <<<"$desired")"
    mutate PUT "repos/$REPO/environments/$env" "$body"
  fi
  # Deployment policies: exactly the wanted ones, each present once.
  local policies="[]" id type name key
  local -A want=(["tag:$pattern"]=1)
  [ -z "$with_branch" ] || want["branch:$(default_branch)"]=1
  if [ "$live" != null ]; then
    if api "repos/$REPO/environments/$env/deployment-branch-policies"; then policies="$(jq -c '.branch_policies // []' <<<"$API_BODY")"
    else fail "cannot read deployment policies of $env (HTTP $API_STATUS)"; return; fi
  fi
  while IFS=$'\t' read -r id type name; do
    [ -n "$id" ] || continue
    key="$type:$name"
    if [ -n "${want[$key]:-}" ]; then unset "want[$key]"; info "ok     deployment policy $key"
    else info "REMOVE deployment policy $key"
      mutate DELETE "repos/$REPO/environments/$env/deployment-branch-policies/$id"; fi
  done < <(jq -r '.[] | [.id, (.type // "branch"), .name] | @tsv' <<<"$policies")
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    info "ADD    deployment policy $key"
    mutate POST "repos/$REPO/environments/$env/deployment-branch-policies" "$(jq -cn --arg n "${key#*:}" --arg t "${key%%:*}" '{name: $n, type: $t}')"
  done < <(printf '%s\n' "${!want[@]}" | sort)
}

# Releases are what starts the release workflows, so they must not be editable
# or deletable once published.
ensure_immutable_releases() {
  section "Immutable releases"
  if api "repos/$REPO/immutable-releases" && [ "$(jq -r '.enabled' <<<"$API_BODY")" = true ]; then
    info "ok     immutable releases are enabled"
  elif [ "$API_STATUS" = 200 ] || [ "$API_STATUS" = 404 ]; then
    info "ENABLE immutable releases"
    mutate PUT "repos/$REPO/immutable-releases"
  else
    fail "cannot read immutable releases of $REPO (HTTP $API_STATUS)"
  fi
}

# --- release target variables ---------------------------------------------------
# The release workflow publishes only to the targets named by repository variables
# (see select_release_registries.sh and check_release_target.sh). The ghcr.io
# packages are set by --ghcr. The Google Cloud values come from the Google Cloud
# owners, so they are only reported here, and only when RELEASE_REGISTRIES names
# artifact-registry. VARS_MISSING[component] lists what is not set.
declare -A VARS_MISSING=()
PUBLIC_REPOSITORY=agglayer/aggkit
SELECT_REGISTRIES="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/select_release_registries.sh"
image_variable() { # component
  case "$1" in
    legacy|aggkit) echo RELEASE_IMAGE_AGGKIT ;;
    ger_validator_signer) echo RELEASE_IMAGE_GER_VALIDATOR_SIGNER ;;
    dev_ui) echo RELEASE_IMAGE_DEV_UI ;;
  esac
}
ghcr_image_variable() { # component
  case "$1" in
    legacy|aggkit) echo RELEASE_GHCR_IMAGE_AGGKIT ;;
    ger_validator_signer) echo RELEASE_GHCR_IMAGE_GER_VALIDATOR_SIGNER ;;
    dev_ui) echo RELEASE_GHCR_IMAGE_DEV_UI ;;
  esac
}
# The ghcr.io package of a component. aggkit shares the package of the repository
# with the plain v* releases; the other components have a package of their own,
# next to it in the owner's namespace for agglayer/aggkit and under the repository
# for a copy (check_release_target.sh keeps a copy inside its own namespace).
ghcr_image_value() { # component
  local repo="${REPO,,}" name
  case "$1" in
    legacy|aggkit) echo "ghcr.io/${repo}"; return ;;
    ger_validator_signer) name=ger-validator-signer ;;
    dev_ui) name=agglayer-dev-ui ;;
  esac
  if [ "$repo" = "$PUBLIC_REPOSITORY" ]; then
    echo "ghcr.io/${repo%%/*}/${name}"
  else
    echo "ghcr.io/${repo}/${name}"
  fi
}
# ensure_ghcr_variable NAME VALUE
ensure_ghcr_variable() {
  local name="$1" value="$2"
  if api "repos/$REPO/actions/variables/$name" && [ "$(jq -r '.value' <<<"$API_BODY")" = "$value" ]; then
    info "ok     variable $name = $value"
  elif [ "$API_STATUS" = 200 ]; then
    info "UPDATE variable $name (was $(jq -r '.value' <<<"$API_BODY")) -> $value"
    mutate PATCH "repos/$REPO/actions/variables/$name" "$(jq -cn --arg n "$name" --arg v "$value" '{name: $n, value: $v}')"
  elif [ "$API_STATUS" = 404 ]; then
    info "CREATE variable $name = $value"
    mutate POST "repos/$REPO/actions/variables" "$(jq -cn --arg n "$name" --arg v "$value" '{name: $n, value: $v}')"
  else
    fail "cannot read the repository variable $name (HTTP $API_STATUS)"
  fi
}
check_release_variables() {
  local c name image_var any=0 registries selection ghcr_on ar_on
  local -A seen=()
  section "Release target variables"
  if api "repos/$REPO/actions/variables/RELEASE_REGISTRIES"; then
    registries="$(jq -r '.value' <<<"$API_BODY")"
  elif [ "$API_STATUS" = 404 ]; then
    registries=""
  else
    fail "cannot read the repository variable RELEASE_REGISTRIES (HTTP $API_STATUS)"
    return
  fi
  if ! selection="$(RELEASE_REGISTRIES="$registries" "$SELECT_REGISTRIES" 2>&1)"; then
    fail "RELEASE_REGISTRIES '$registries' is not valid: ${selection//::error::/}"
    return
  fi
  ghcr_on="$(sed -n 's/^ghcr=//p' <<<"$selection")"
  ar_on="$(sed -n 's/^artifact_registry=//p' <<<"$selection")"
  info "registries: ${registries:-ghcr (RELEASE_REGISTRIES is not set)}"
  for c in "${TARGETS[@]}"; do
    [ "$c" != sdk ] || continue
    any=1
    image_var="$(ghcr_image_variable "$c")"
    [ -z "${seen[$image_var]:-}" ] || continue
    seen[$image_var]=1
    if [ "$GHCR" -eq 1 ]; then
      ensure_ghcr_variable "$image_var" "$(ghcr_image_value "$c")"
    elif [ "$ghcr_on" = true ]; then
      if api "repos/$REPO/actions/variables/$image_var"; then
        info "ok     variable $image_var = $(jq -r '.value' <<<"$API_BODY")"
      else
        info "MISSING variable $image_var (run with --ghcr to set it to $(ghcr_image_value "$c"))"
      fi
    fi
  done
  [ "$any" -eq 1 ] || info "no image component selected"
  [ "$GHCR" -eq 0 ] || return
  if [ "$ar_on" != true ]; then
    [ "$any" -eq 0 ] || info "Artifact Registry is not in RELEASE_REGISTRIES: its variables are not needed"
    return
  fi
  seen=()
  for c in "${TARGETS[@]}"; do
    [ "$c" != sdk ] || continue
    image_var="$(image_variable "$c")"
    for name in RELEASE_GCP_PROJECT_ID RELEASE_GCP_LOCATION RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER RELEASE_GCP_SERVICE_ACCOUNT "$image_var"; do
      if api "repos/$REPO/actions/variables/$name"; then
        [ -n "${seen[$name]:-}" ] || info "ok     variable $name"
      elif [ "$name" = RELEASE_GCP_SERVICE_ACCOUNT ] && [ "$c" != legacy ] && [ "$c" != aggkit ] \
        && api "repos/$REPO/environments/release-$c/variables/$name"; then
        [ -n "${seen[$name]:-}" ] || info "ok     variable $name (on the environment release-$c)"
      elif [ "$API_STATUS" = 404 ]; then
        [ -n "${seen[$name]:-}" ] || info "MISSING variable $name (set by the Google Cloud request below)"
        VARS_MISSING[$c]="${VARS_MISSING[$c]:-} $name"
      else
        [ -n "${seen[$name]:-}" ] || info "UNREADABLE variable $name (HTTP $API_STATUS)"
        VARS_MISSING[$c]="${VARS_MISSING[$c]:-} $name"
      fi
      seen[$name]=1
    done
  done
}

# --- requests for other people -------------------------------------------------
# What this script cannot do. Printed text is meant to be forwarded as is.
print_requests() {
  section "Requests for others (this script never changes these)"
  local c env image_var ar_repo ar_image workflow tag_prefix t any=0
  local -A REQUESTED=()
  if [ -n "$MISSING_TEAMS" ]; then
    any=1
    cat <<EOF
To the organization owners ($ORG admins):
  Create the teams:${MISSING_TEAMS} in $ORG (secret or closed, as usual) and tell us who the members are:
    release-approvers  people who may approve a release; keep it small
    release-manager    people who may create and delete release tags; keep it smaller
  Give both teams at least read access to $REPO (release-approvers needs it to be a reviewer):
    gh api -X PUT orgs/$ORG/teams/release-approvers/repos/$REPO -f permission=push
    gh api -X PUT orgs/$ORG/teams/release-manager/repos/$REPO -f permission=push
  Then run this script again.

EOF
  fi
  if [ -n "$NEEDS_ACCESS_TEAMS" ] && [ -z "$MISSING_TEAMS" ]; then
    any=1
    printf 'To the organization owners (%s admins):\n  Give these teams at least read access to %s:\n' "$ORG" "$REPO"
    for t in $NEEDS_ACCESS_TEAMS; do
      printf '    gh api -X PUT orgs/%s/teams/%s/repos/%s -f permission=push\n' "$ORG" "$t" "$REPO"
    done
    printf '\n'
  fi
  if [ -n "$MISSING_NPM_TEAMS" ]; then
    any=1
    cat <<EOF
To the organization owners ($ORG admins):
  Create the team(s):${MISSING_NPM_TEAMS} in $ORG and tell us who the members are:
    $NPM_APPROVERS_TEAM  people who may approve an npm publish, shared across the organization's
    npm packages; keep it small
  The npm environment is reviewed by $NPM_APPROVERS_TEAM plus the owning team(s) ($NPM_OWNER_TEAMS), at most
  $MAX_ENV_REVIEWERS reviewers. Give each team at least read access to $REPO. Then run this script again.

EOF
  fi
  for c in "${TARGETS[@]}"; do
    case "$c" in
      legacy) env=release; image_var=RELEASE_IMAGE_AGGKIT; ar_repo=aggkit; ar_image=aggkit; workflow=release.yml; tag_prefix=v ;;
      aggkit) env=release-aggkit; image_var=RELEASE_IMAGE_AGGKIT; ar_repo=aggkit; ar_image=aggkit; workflow=release-component.yml; tag_prefix=aggkit/v ;;
      ger_validator_signer) env=release-ger_validator_signer; image_var=RELEASE_IMAGE_GER_VALIDATOR_SIGNER; ar_repo=ger-validator-signer; ar_image=ger-validator-signer; workflow=release-component.yml; tag_prefix=ger_validator_signer/v ;;
      dev_ui) env=release-dev_ui; image_var=RELEASE_IMAGE_DEV_UI; ar_repo=dev-ui; ar_image=dev-ui; workflow=release-component.yml; tag_prefix=dev_ui/v ;;
      sdk) env=release-sdk; image_var="" ;;
    esac
    if [ -n "$image_var" ]; then
      if [ -n "${REQUESTED[$image_var]:-}" ] || [ -z "${VARS_MISSING[$c]:-}" ]; then continue; fi
      REQUESTED[$image_var]=1
      any=1
      cat <<EOF
To the Google Cloud owners (agglayer-infra / polygon-devops), for $c:
  Create the public-read Artifact Registry Docker repository that holds the release images, with immutable tags,
  and the identity that may write to it. Nothing here uses a key or a stored credential:
    - repository: format DOCKER, location <location>, e.g. <location>-docker.pkg.dev/<project>/$ar_repo; grant
      roles/artifactregistry.reader to allUsers (check the organization policy on allowed IAM member domains) so
      consumers pull and verify anonymously; enable immutable tags; no cleanup policy that deletes untagged images
    - a Workload Identity pool and an OIDC provider for https://token.actions.githubusercontent.com, mapping
      google.subject=assertion.sub, attribute.repository, attribute.environment, attribute.ref and
      attribute.job_workflow_ref, with this attribute condition (and nothing wider):
        assertion.repository == "$REPO" && assertion.environment == "$env" &&
        assertion.ref.startsWith("refs/tags/$tag_prefix") &&
        assertion.job_workflow_ref.startsWith("$REPO/.github/workflows/$workflow@refs/tags/$tag_prefix")
    - a service account with the single role roles/artifactregistry.writer on that repository only and no
      keys (the organization policy does not block key creation, so check that
      "gcloud iam service-accounts keys list --managed-by=user" is empty for it);
      roles/iam.workloadIdentityUser for the principal set
      principalSet://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/attribute.repository/$REPO
    - an audit-log alert for writes to the repository that do not come from this service account
  Keep the group that can administer Google Cloud and GitHub settings small: they can still bypass this gate.
  Then set the repository variables (not secrets; none of them is sensitive) and run this script again:
    gh variable set RELEASE_GCP_PROJECT_ID --repo $REPO --body '<project id>'
    gh variable set RELEASE_GCP_LOCATION --repo $REPO --body '<location>'
    gh variable set RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER --repo $REPO --body 'projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>'
    gh variable set RELEASE_GCP_SERVICE_ACCOUNT --repo $REPO --body '<service account email>'
    gh variable set $image_var --repo $REPO --body '<location>-docker.pkg.dev/<project>/$ar_repo/$ar_image'
  Other than the service account of a component with its own push service account, which may be a variable of the
  environment $env, do not set any of them on the environment: environment variables would shadow these.

EOF
    else
      any=1
      cat <<EOF
To the npm owners of @agglayer/sdk ($c):
  In the package settings on npmjs.com, add a trusted publisher (GitHub Actions) for repository $REPO, workflow
  filename sdk-release.yml and environment name $env (the allowed action is npm stage publish, which npm always
  allows, so the default is right), and set publishing access to "Require two-factor authentication and disallow
  tokens". A trusted publisher that has no successful publish within 2 days of its creation expires, so it is added
  right before the first publish. The release stages the package with npm stage publish, and a maintainer of the
  package approves the staged version on npm with two-factor authentication. The earlier trusted publisher stays
  until the first publish from this repository has succeeded. After that, delete it, revoke the publish tokens
  that exist and review the maintainers of the package.

EOF
    fi
  done
  [ "$any" -eq 1 ] || info "none"
}

# --- run -----------------------------------------------------------------------
info "Release settings for $REPO ($MODE), components: ${TARGETS[*]}"
[ "$APPLY" -eq 1 ] || info "Nothing is changed in a dry run. Add --apply to make the changes listed below."

resolve_teams
ensure_tag_ruleset
if [ "$BRANCH_RULES" -eq 1 ]; then ensure_branch_rules; else section "Branch rules"; info "skipped (--no-branch-rules)"; fi
for c in "${TARGETS[@]}"; do
  case "$c" in
    legacy) ensure_environment release 'v*' "[$APPROVERS_ID]" ;;
    sdk) ensure_environment release-sdk 'sdk/v*' "$NPM_TEAM_IDS" with-default-branch ;;
    *) ensure_environment "release-$c" "$c/v*" "[$APPROVERS_ID]" ;;
  esac
done
ensure_immutable_releases
check_release_variables
print_requests

section "Summary"
if [ "$APPLY" -eq 1 ]; then
  info "$CHANGES call(s) made."
else
  info "$CHANGES call(s) would be made."
fi
[ "$SKIPPED" -eq 0 ] || { info "Some parts were not applied because a team is missing."; FAILED=1; }
[ "$CHANGES" -ne 0 ] || [ "$FAILED" -ne 0 ] || info "The live settings already match."
info "Afterwards run: scripts/release/check_release_settings.sh"
exit "$FAILED"
