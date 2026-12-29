#!/usr/bin/env bash
# Tests check_release_settings.sh against a stub `gh` that serves fixtures.
# The tests pass the exit status of a condition to expect(): $? is what is wanted there.
# shellcheck disable=SC2319
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Stub gh: `gh api [flags] PATH` prints testdata/$SCENARIO/<path> (falling back
# to testdata/pass), with '/', '?', '&' and '=' mapped to '_'. A file named
# <path>.404 or <path>.403 in a scenario makes the path answer with that status.
cat > "$TMP/gh" <<'STUB'
#!/usr/bin/env bash
[ "${1:-}" = api ] || { echo "stub gh: unsupported: $*" >&2; exit 2; }
shift
path=""
for a in "$@"; do case "$a" in -*) ;; *) path="$a"; break ;; esac; done
name="$(printf '%s' "$path" | tr '/?&=' '____')"
for dir in "$SCENARIO" pass; do
  for code in 404 403; do
    if [ -f "$TESTDATA/$dir/$name.$code" ]; then echo "gh: error (HTTP $code)" >&2; exit 1; fi
  done
  if [ -f "$TESTDATA/$dir/$name" ]; then cat "$TESTDATA/$dir/$name"; exit 0; fi
done
echo "gh: Not Found (HTTP 404)" >&2
exit 1
STUB
chmod +x "$TMP/gh"

export TESTDATA="$HERE/testdata" REPO=acme/widget
FAILS=0

run() { # scenario -> sets OUT and RC
  OUT="$(PATH="$TMP:$PATH" SCENARIO="$1" "$HERE/check_release_settings.sh" "${@:2}" 2>&1)"
  RC=$?
}
expect() { # description, condition result
  if [ "$2" -eq 0 ]; then echo "ok   $1"; else echo "FAIL $1"; FAILS=$((FAILS + 1)); fi
}
has() { grep -Eq "$1" <<<"$OUT"; }

run pass
expect "all-pass: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "all-pass: no FAIL lines" "$(has '^FAIL' && echo 1 || echo 0)"
expect "all-pass: tag ruleset PASS" "$(has '^PASS tag-ruleset' ; echo $?)"
expect "all-pass: environment PASS" "$(has '^PASS environment'; echo $?)"
expect "all-pass: environment credentials PASS" "$(has '^PASS environment-credentials'; echo $?)"
expect "all-pass: release target PASS" "$(has '^PASS release-target.*europe-docker.pkg.dev/acme-releases/aggkit/aggkit'; echo $?)"
expect "all-pass: teams PASS" "$(has '^PASS teams'; echo $?)"
expect "all-pass: both branch checks PASS" "$(has '^PASS branch-rules\[develop\]' && has '^PASS branch-rules\[release/1.1\]' && has '^PASS branch-rules\[release/1.2\]' && has '^PASS branch-rules\[release/1.10\]'; echo $?)"
expect "no registry secret control any more" "$(has 'REGISTRY_(USER|TOKEN)|personal access token' && echo 1 || echo 0)"
expect "all-pass: both registries are checked" "$(has '^PASS release-target: ghcr.io: .*ghcr.io/acme/widget,' && has '^PASS release-target: Artifact Registry: '; echo $?)"

run no_ruleset
expect "missing tag ruleset: FAIL line" "$(has '^FAIL tag-ruleset'; echo $?)"
expect "missing tag ruleset: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

run no_self_review
expect "no prevent-self-review: FAIL line" "$(has '^FAIL environment.*prevent_self_review'; echo $?)"
expect "no prevent-self-review: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

run env_secret
expect "secret in the release environment: FAIL line" "$(has '^FAIL environment-credentials.*secrets: SOME_TOKEN'; echo $?)"
expect "secret in the release environment: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
run env_variable
expect "variable in the release environment: FAIL line" "$(has '^FAIL environment-credentials.*variables: RELEASE_IMAGE_AGGKIT'; echo $?)"
expect "variable in the release environment: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

run no_variable
expect "missing variable: FAIL line names it" "$(has '^FAIL release-target.*RELEASE_GCP_PROJECT_ID is not set'; echo $?)"
expect "missing variable: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
run foreign_image
expect "image outside the project's registry: FAIL line" "$(has "^FAIL release-target.*RELEASE_IMAGE_AGGKIT 'ghcr.io/acme/widget' is not in this repository's own registry"; echo $?)"
expect "image outside the project's registry: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
run unreadable_variables
expect "unreadable variable: MANUAL, not PASS" "$(has '^MANUAL release-target.*RELEASE_GCP_LOCATION.*HTTP 403'; echo $?)"
expect "unreadable variable: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
IMAGE_VARIABLE=RELEASE_IMAGE_OTHER run pass
expect "another image variable: FAIL line names it" "$(has '^FAIL release-target.*RELEASE_IMAGE_OTHER is not set'; echo $?)"

run admin_bypass
expect "admin bypass on environment: FAIL line" "$(has '^FAIL environment.*can_admins_bypass'; echo $?)"
expect "admin bypass on environment: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

run branch_bypass
expect "branch ruleset bypass actor: FAIL line" "$(has '^FAIL branch-rules\[release/1.2\].*bypass actors'; echo $?)"
expect "branch ruleset bypass actor: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

run old_branch_weak
expect "older release branch without rules: FAIL line" "$(has '^FAIL branch-rules\[release/1.1\]'; echo $?)"
expect "older release branch without rules: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

run pass --json
expect "--json is a valid array" "$(jq -e 'type == "array" and length > 0' <<<"$OUT" >/dev/null; echo $?)"

run org_hidden
expect "org ruleset with hidden bypass actors: MANUAL, not PASS" "$(has '^MANUAL branch-rules\[develop\].*not visible'; echo $?)"
expect "org ruleset with hidden bypass actors: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"

run no_immutable
expect "immutable releases disabled: FAIL line" "$(has '^FAIL immutable-releases'; echo $?)"
expect "immutable releases disabled: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
run pass
expect "all-pass: immutable releases PASS" "$(has '^PASS immutable-releases'; echo $?)"
expect "all-pass: npm environment is not checked by default" "$(has 'environment-npm' && echo 1 || echo 0)"

run pass --components legacy,sdk
expect "sdk: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "sdk: npm environment PASS" "$(has '^PASS environment-npm: release-sdk requires npm-publish-approvers.*tags sdk/v\* and branch develop'; echo $?)"
expect "sdk: legacy environment still checked" "$(has '^PASS environment:'; echo $?)"
expect "sdk: the npm team is among the teams" "$(has '^PASS teams.*npm-publish-approvers'; echo $?)"
run npm_wrong_team --components sdk
expect "sdk without the npm approvers team: FAIL line" "$(has '^FAIL environment-npm.*do not include team npm-publish-approvers'; echo $?)"
expect "sdk without the npm approvers team: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
# agglayer/aggkit: the workflow and the preflight gate expect the release approvers on release-sdk.
NPM_APPROVERS_TEAM=release-approvers run npm_wrong_team --components sdk
expect "sdk reviewed by the release approvers, as expected: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "sdk reviewed by the release approvers: PASS, the team listed once" "$(has '^PASS environment-npm: release-sdk requires release-approvers' && has '^PASS teams: release-manager release-approvers exist'; echo $?)"
NPM_APPROVERS_TEAM=release-approvers run pass --components sdk
expect "sdk expecting the release approvers, without them: FAIL line" "$(has '^FAIL environment-npm.*do not include team release-approvers'; echo $?)"
run npm_many_reviewers --components sdk
expect "sdk with too many reviewers: FAIL line" "$(has '^FAIL environment-npm.*more than 6 required reviewers'; echo $?)"
run npm_policy --components sdk
expect "sdk with a stray branch policy: FAIL line" "$(has '^FAIL environment-npm.*deployment policies'; echo $?)"

run old_branch_weak --no-branch-rules
expect "--no-branch-rules: weak branch rules are not checked" "$([ "$RC" -eq 0 ] && has '^MANUAL branch-rules: not checked' && ! has 'branch-rules\['; echo $?)"

run pass --repo acme/widget --components legacy
expect "--repo and --components legacy are accepted" "$([ "$RC" -eq 0 ]; echo $?)"
run pass --components nothing
expect "unknown component: exit 2" "$([ "$RC" -eq 2 ]; echo $?)"

# Components: an environment, its credentials and its release target each.
run pass --components aggkit,ger_validator_signer,dev_ui
expect "components: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "components: no FAIL lines" "$(has '^FAIL' && echo 1 || echo 0)"
expect "components: the tag ruleset covers the component tags" "$(has '^PASS tag-ruleset.*refs/tags/\*/v\*'; echo $?)"
expect "components: environment of each component" "$(has '^PASS environment\[aggkit\]: release-aggkit requires release-approvers.*tags aggkit/v\*' && has '^PASS environment\[ger_validator_signer\]: release-ger_validator_signer' && has '^PASS environment\[dev_ui\]: release-dev_ui'; echo $?)"
expect "components: credentials of each environment" "$(has '^PASS environment-credentials\[aggkit\]' && has '^PASS environment-credentials\[dev_ui\]'; echo $?)"
expect "components: release target of each image" "$(has '^PASS release-target\[ger_validator_signer\].*europe-docker.pkg.dev/acme-releases/ger-validator-signer/ger-validator-signer'; echo $?)"
expect "components: legacy is not checked unless asked for" "$(has '^PASS environment:' && echo 1 || echo 0)"
run pass --components legacy,aggkit
expect "legacy and a component: both environments" "$(has '^PASS environment:' && has '^PASS environment\[aggkit\]'; echo $?)"
run no_ruleset --components aggkit
expect "component without a tag ruleset: FAIL line" "$(has '^FAIL tag-ruleset.*refs/tags/\*/v\*'; echo $?)"
run component_sa --components ger_validator_signer
expect "component service account on its environment: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "component service account on its environment: credentials PASS" "$(has '^PASS environment-credentials\[ger_validator_signer\].*except RELEASE_GCP_SERVICE_ACCOUNT'; echo $?)"
expect "component service account on its environment: release target PASS" "$(has '^PASS release-target\[ger_validator_signer\]'; echo $?)"
run component_env_variable --components ger_validator_signer
expect "other variable on a component environment: FAIL line" "$(has '^FAIL environment-credentials\[ger_validator_signer\].*variables: RELEASE_IMAGE_GER_VALIDATOR_SIGNER'; echo $?)"
run no_variable --components aggkit
expect "component with a missing variable: FAIL line" "$(has '^FAIL release-target\[aggkit\].*RELEASE_GCP_PROJECT_ID is not set'; echo $?)"
run foreign_image --components aggkit
expect "component with a foreign image: FAIL line" "$(has '^FAIL release-target\[aggkit\]'; echo $?)"
# A copy of the repository without a Google Cloud identity publishes to ghcr.io.
run ghcr --components aggkit,ger_validator_signer
expect "ghcr target: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "ghcr target: release target PASS" "$(has '^PASS release-target\[aggkit\].*ghcr.io/acme/widget/aggkit.*workflow token'; echo $?)"
expect "ghcr target: Artifact Registry is not checked without RELEASE_REGISTRIES" "$(! has 'Artifact Registry'; echo $?)"
run bad_registries --components aggkit
expect "unknown registry: FAIL line" "$([ "$RC" -eq 1 ] && has "^FAIL release-target\\[aggkit\\].*unknown registry 'quay'"; echo $?)"
run ghcr_foreign --components aggkit
expect "ghcr package of another repository: FAIL line" "$(has '^FAIL release-target\[aggkit\].*not a package of this repository'; echo $?)"

# The release-time gate runs with the workflow token: what it cannot read is MANUAL and lets the release
# through, a FAIL still stops it.
for component in aggkit ger_validator_signer dev_ui sdk; do
  run workflow_token --components "$component"
  expect "workflow token, $component: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
  expect "workflow token, $component: unreadable controls are MANUAL" "$(has '^MANUAL teams' && has '^MANUAL immutable-releases'; echo $?)"
done
run workflow_token_fail --components sdk
expect "workflow token with a wrong sdk environment: exit 1" "$([ "$RC" -eq 1 ] && has '^FAIL environment-npm'; echo $?)"

[ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed"; exit 1; }
echo "all tests passed"
