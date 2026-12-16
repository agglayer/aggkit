#!/usr/bin/env bash
# Tests for check_tag_ancestry.sh using a throwaway repository and a fake origin.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$script_dir/check_tag_ancestry.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com
export GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com

git init -q --bare "$tmp/origin.git"
git init -q -b develop "$tmp/work"
cd "$tmp/work"
git remote add origin "$tmp/origin.git"

commit() { git commit -q --allow-empty -m "$1"; }

commit base
git tag v1.0.0
commit dev-only
git tag v1.1.0
git push -q origin develop

git checkout -q -b release/0.11 v1.0.0
commit rel-only
git tag v0.11.1
git tag v0.11.2-rc.1
git push -q origin release/0.11

git checkout -q -b release/aggkit/0.13 v1.0.0
commit aggkit-rel-only
git tag aggkit/v0.13.1
git push -q origin release/aggkit/0.13

git checkout -q develop
git tag aggkit/v1.2.0
git tag ger_validator_signer/v0.5.0-rc.1
git tag ger_validator_signer/v0.5.0-dev
git tag sdk/v2.0.0
git push -q origin develop

git checkout -q --orphan attacker
git rm -rfq . 2>/dev/null || true
commit evil
git tag v9.9.9
git tag aggkit/v9.9.9
git push -q origin attacker

git checkout -q develop

failures=0
run() { # name expected(0|1) ref
  local name="$1" want="$2" ref="$3" out got=0
  out="$tmp/gh_output"
  : >"$out"
  GITHUB_OUTPUT="$out" GITHUB_REF="$ref" "$script" >"$tmp/log" 2>&1 || got=$?
  if [[ "$got" -ne 0 ]]; then got=1; fi
  if [[ "$got" -eq "$want" ]]; then
    echo "PASS: $name"
  else
    echo "FAIL: $name (exit $got, wanted $want)"
    cat "$tmp/log"
    failures=$((failures + 1))
  fi
}

run "tag on develop" 0 refs/tags/v1.1.0
run "tag on develop and release" 0 refs/tags/v1.0.0
run "tag only on release/0.11" 0 refs/tags/v0.11.1
run "prerelease tag on release/0.11" 0 refs/tags/v0.11.2-rc.1
run "tag on unrelated branch" 1 refs/tags/v9.9.9
run "malformed tag" 1 refs/tags/v1.2
run "malformed tag prefix" 1 refs/tags/1.1.0
run "malformed prerelease" 1 'refs/tags/v1.1.0-bad_pre'
run "leading zero in major" 1 refs/tags/v01.2.3
run "leading zero in prerelease" 1 refs/tags/v1.2.3-rc.01
run "dev prerelease" 1 refs/tags/v1.2.3-dev
run "prerelease ending in dev" 1 refs/tags/v1.2.3-rc-dev
run "branch ref" 1 refs/heads/develop
run "empty ref" 1 ""

# Release event: the tag name and the commit of the release must match the tag.
run_release() { # name expected(0|1) ref release_tag release_sha
  local name="$1" want="$2" got=0
  : >"$tmp/gh_output"
  RELEASE_TAG="$4" RELEASE_SHA="$5" GITHUB_OUTPUT="$tmp/gh_output" GITHUB_REF="$3" "$script" >"$tmp/log" 2>&1 || got=$?
  if [[ "$got" -ne 0 ]]; then got=1; fi
  if [[ "$got" -eq "$want" ]]; then
    echo "PASS: $name"
  else
    echo "FAIL: $name (exit $got, wanted $want)"
    cat "$tmp/log"
    failures=$((failures + 1))
  fi
}
dev_sha="$(git rev-parse 'v1.1.0^{commit}')"
base_sha="$(git rev-parse 'v1.0.0^{commit}')"
run_release "release matches tag and commit" 0 refs/tags/v1.1.0 v1.1.0 "$dev_sha"
run_release "release for another tag" 1 refs/tags/v1.1.0 v1.0.0 "$dev_sha"
run_release "release commit differs from the tag" 1 refs/tags/v1.1.0 v1.1.0 "$base_sha"
run_release "release with empty tag name" 1 refs/tags/v1.1.0 "" "$dev_sha"
run_release "release with empty commit" 1 refs/tags/v1.1.0 v1.1.0 ""

# Component tags: <component>/vX.Y.Z on develop or on release/<component>/*.
run_component() { # name expected(0|1) component ref
  local name="$1" want="$2" got=0
  : >"$tmp/gh_output"
  COMPONENT="$3" GITHUB_OUTPUT="$tmp/gh_output" GITHUB_REF="$4" "$script" >"$tmp/log" 2>&1 || got=$?
  if [[ "$got" -ne 0 ]]; then got=1; fi
  if [[ "$got" -eq "$want" ]]; then
    echo "PASS: $name"
  else
    echo "FAIL: $name (exit $got, wanted $want)"
    cat "$tmp/log"
    failures=$((failures + 1))
  fi
}
run_component "component tag on develop" 0 aggkit refs/tags/aggkit/v1.2.0
run_component "component pre-release tag on develop" 0 ger_validator_signer refs/tags/ger_validator_signer/v0.5.0-rc.1
run_component "component tag only on release/aggkit/0.13" 0 aggkit refs/tags/aggkit/v0.13.1
run_component "component tag on an unrelated branch" 1 aggkit refs/tags/aggkit/v9.9.9
run_component "component dev pre-release" 1 ger_validator_signer refs/tags/ger_validator_signer/v0.5.0-dev
run_component "plain tag for a component" 1 aggkit refs/tags/v1.1.0
run_component "tag of another component" 1 aggkit refs/tags/sdk/v2.0.0
run_component "component tag without the leading v" 1 aggkit refs/tags/aggkit/1.2.0
run_component "component name that is not valid" 1 'Agg Kit' refs/tags/aggkit/v1.2.0
run "component tag without a component" 1 refs/tags/aggkit/v1.2.0
# A branch of one component is not a release branch of another.
git checkout -q -b release/ger_validator_signer/0.5 develop
commit ger-rel-only
git tag ger_validator_signer/v0.5.1
git push -q origin release/ger_validator_signer/0.5
git checkout -q develop
run_component "tag on the release branch of its own component" 0 ger_validator_signer refs/tags/ger_validator_signer/v0.5.1
git tag aggkit/v0.5.1 "$(git rev-parse 'ger_validator_signer/v0.5.1^{commit}')"
run_component "tag on the release branch of another component" 1 aggkit refs/tags/aggkit/v0.5.1

# Version output.
: >"$tmp/gh_output"
GITHUB_OUTPUT="$tmp/gh_output" GITHUB_REF=refs/tags/v0.11.2-rc.1 "$script" >/dev/null 2>&1
if grep -qx 'version=0.11.2-rc.1' "$tmp/gh_output"; then
  echo "PASS: version output"
else
  echo "FAIL: version output"
  failures=$((failures + 1))
fi

: >"$tmp/gh_output"
COMPONENT=aggkit GITHUB_OUTPUT="$tmp/gh_output" GITHUB_REF=refs/tags/aggkit/v1.2.0 "$script" >/dev/null 2>&1
if grep -qx 'version=1.2.0' "$tmp/gh_output"; then
  echo "PASS: version output of a component tag has no prefix"
else
  echo "FAIL: version output of a component tag"
  failures=$((failures + 1))
fi

# Works without fetching when remote refs are already present.
git fetch -q --no-tags origin '+refs/heads/develop:refs/remotes/origin/develop' '+refs/heads/release/*:refs/remotes/origin/release/*'
got=0
SKIP_FETCH=1 GITHUB_REF=refs/tags/v0.11.1 "$script" >/dev/null 2>&1 || got=$?
if [[ "$got" -eq 0 ]]; then echo "PASS: SKIP_FETCH"; else echo "FAIL: SKIP_FETCH"; failures=$((failures + 1)); fi

if [[ "$failures" -ne 0 ]]; then
  echo "$failures test(s) failed"
  exit 1
fi
echo "all tests passed"
