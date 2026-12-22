#!/usr/bin/env bash
# Tests the scripts of the npm release pipeline: check_npm_target.sh, check_npm_package.sh,
# check_npm_unpublished.sh, check_npm_dist_tag.sh, verify_npm_package.sh, publish_npm_package.sh and verify_npm_published.sh. The tools
# they call (npm, gh) are stubs that record their arguments; nothing touches a network.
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
has() { grep -Eq "$1" <<<"$OUT"; }

# --- stubs -------------------------------------------------------------------------
BIN="$TMP/bin"
mkdir -p "$BIN"
cat >"$BIN/npm" <<'STUB'
#!/usr/bin/env bash
echo "npm $*" >>"$STUB_LOG"
case "$1" in
  --version) echo "${STUB_NPM_VERSION:-11.21.3}" ;;
  view)
    case "$*" in
      *dist.integrity*) out="${STUB_INTEGRITY-${STUB_VIEW_OUT:-}}" ;;
      *"dist-tags."*) out="${STUB_TAGGED-}" ;;
      *dist.attestations*) out="${STUB_ATT-}" ;;
      *) out="${STUB_VIEW_OUT:-}" ;;
    esac
    [ -z "$out" ] || echo "$out"
    exit "${STUB_VIEW_RC:-0}"
    ;;
  publish) exit "${STUB_PUBLISH_RC:-0}" ;;
  stage)
    [ "${STUB_STAGE_RC:-0}" -eq 0 ] && echo "+ @agglayer/sdk@1.0.0-beta.35 (staged)"
    exit "${STUB_STAGE_RC:-0}"
    ;;
  pack)
    : >agglayer-sdk-1.0.0-beta.35.tgz
    exit "${STUB_PACK_RC:-0}"
    ;;
  audit) exit "${STUB_AUDIT_RC:-0}" ;;
esac
STUB
cat >"$BIN/gh" <<'STUB'
#!/usr/bin/env bash
echo "gh $*" >>"$STUB_LOG"
exit "${STUB_GH_RC:-0}"
STUB
chmod +x "$BIN/npm" "$BIN/gh"
export STUB_LOG="$TMP/log"
: >"$STUB_LOG"
logged() { grep -Eq "$1" "$STUB_LOG"; }

# --- check_npm_target.sh -----------------------------------------------------------
target() { # [VAR=value ...]: Sets OUT and RC; the defaults are a copy of the repository
  rm -f "$TMP/output"
  OUT="$(env -i PATH="$PATH" GITHUB_OUTPUT="$TMP/output" RELEASE_REPOSITORY=agglayer/aggkit-staging \
    PACKAGE_NAME=@agglayer/sdk RELEASE_NPM_REGISTRY=https://npm.pkg.github.com "$@" "$HERE/check_npm_target.sh" 2>&1)"
  RC=$?
}
target
expect "github packages target: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "github packages target: registry printed" "$([ "$OUT" = https://npm.pkg.github.com ]; echo $?)"
expect "github packages target: outputs written" "$(grep -qx 'mode=github-packages' "$TMP/output" && grep -qx 'registry=https://npm.pkg.github.com' "$TMP/output"; echo $?)"
target RELEASE_NPM_REGISTRY=https://npm.pkg.github.com/
expect "trailing slash of the registry is accepted" "$([ "$RC" -eq 0 ]; echo $?)"
target RELEASE_NPM_REGISTRY=
expect "copy without the variable: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
expect "copy without the variable: message names it" "$(has 'RELEASE_NPM_REGISTRY is not set'; echo $?)"
target RELEASE_NPM_REGISTRY=https://registry.npmjs.org
expect "copy naming npmjs.org: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
expect "copy naming npmjs.org: message" "$(has 'never publishes to it'; echo $?)"
target RELEASE_NPM_REGISTRY=https://registry.npmjs.org/
expect "copy naming npmjs.org with a slash: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
target RELEASE_NPM_REGISTRY=https://registry.npmjs.com
expect "copy naming another npmjs host: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
target RELEASE_NPM_REGISTRY=https://npm.example.com
expect "copy naming another registry: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
target PACKAGE_NAME=@other/sdk
expect "package of another owner: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
expect "package of another owner: message" "$(has 'not scoped to the owner'; echo $?)"
target PACKAGE_NAME=sdk
expect "unscoped package: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
target RELEASE_REPOSITORY=Agglayer/Aggkit-Staging
expect "repository name in upper case is accepted" "$([ "$RC" -eq 0 ]; echo $?)"
target EXPECTED_REGISTRY=https://npm.example.com
expect "registry changed during the run: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
expect "registry changed during the run: message" "$(has 'changed since the run started'; echo $?)"
target RELEASE_REPOSITORY=agglayer/aggkit RELEASE_NPM_REGISTRY=
expect "public repository without the variable: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "public repository: npmjs.org" "$([ "$OUT" = https://registry.npmjs.org ] && grep -qx 'mode=npmjs' "$TMP/output"; echo $?)"
target RELEASE_REPOSITORY=agglayer/aggkit RELEASE_NPM_REGISTRY=https://registry.npmjs.org
expect "public repository naming npmjs.org: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
target RELEASE_REPOSITORY=agglayer/aggkit RELEASE_NPM_REGISTRY=https://npm.pkg.github.com
expect "public repository naming another registry: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
target RELEASE_REPOSITORY=agglayer/aggkit RELEASE_NPM_REGISTRY=
expect "public repository: GITHUB_OUTPUT has no stale values from a failure" "$(! grep -q 'mode=github-packages' "$TMP/output"; echo $?)"
target RELEASE_REPOSITORY=agglayer/aggkit RELEASE_NPM_REGISTRY=https://npm.pkg.github.com
expect "a failed check writes nothing to GITHUB_OUTPUT" "$([ ! -s "$TMP/output" ]; echo $?)"

# --- check_npm_package.sh ----------------------------------------------------------
manifest() { # version [repository-url] [directory] [extra JSON object merged in]
  jq -n --arg v "$1" --arg u "${2-git+https://github.com/agglayer/aggkit.git}" --arg d "${3-sdk}" --argjson x "${4:-{\}}" \
    '{name: "@agglayer/sdk", version: $v, publishConfig: {access: "public"}, repository: ({type: "git", url: $u} + (if $d == "" then {} else {directory: $d} end))} * $x'
}
tarball() { # file, manifest json
  rm -rf "$TMP/pkg"
  mkdir -p "$TMP/pkg/package/dist"
  printf '%s\n' "$2" >"$TMP/pkg/package/package.json"
  echo 'console.log(1)' >"$TMP/pkg/package/dist/index.js"
  tar -czf "$1" -C "$TMP/pkg" package
}
package() { # input [VAR=value ...]: Sets OUT and RC
  local input="$1"
  shift
  rm -f "$TMP/output"
  OUT="$(env -i PATH="$PATH" GITHUB_OUTPUT="$TMP/output" PACKAGE_NAME=@agglayer/sdk VERSION=1.0.0-beta.35 MODE=npmjs \
    RELEASE_REPOSITORY=agglayer/aggkit DIRECTORY=sdk "$@" "$HERE/check_npm_package.sh" "$input" 2>&1)"
  RC=$?
}
manifest 1.0.0-beta.35 >"$TMP/package.json"
package "$TMP/package.json"
expect "package.json: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "package.json: beta dist-tag in GITHUB_OUTPUT" "$(grep -qx 'dist_tag=beta' "$TMP/output"; echo $?)"
tarball "$TMP/ok.tgz" "$(manifest 1.0.0-beta.35)"
package "$TMP/ok.tgz"
expect "tarball: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
for pair in "1.0.0:latest" "2.3.4:latest" "1.0.0-alpha.1:alpha" "1.0.0-beta.0:beta" "1.0.0-beta.35:beta"; do
  manifest "${pair%%:*}" >"$TMP/package.json"
  package "$TMP/package.json" "VERSION=${pair%%:*}"
  expect "dist-tag of ${pair%%:*} is ${pair##*:}" "$(grep -qx "dist_tag=${pair##*:}" "$TMP/output"; echo $?)"
done
for v in 1.0.0-rc.1 1.0.0-dev.1 1.0.0-beta 1.0.0-beta.01 1.0.0-latest.1 1.0.0-beta.1.next; do
  manifest "$v" >"$TMP/package.json"
  package "$TMP/package.json" "VERSION=$v"
  expect "version $v has no dist-tag" "$([ "$RC" -eq 1 ] && has 'has no dist-tag'; echo $?)"
done
manifest 1.0.0-beta.34 >"$TMP/package.json"
package "$TMP/package.json"
expect "package.json with another version than the tag: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
expect "package.json with another version than the tag: message" "$(has "has version '1.0.0-beta.34'"; echo $?)"
manifest 1.0.0-beta.35 '' '' '{"name":"@agglayer/other"}' >"$TMP/package.json"
package "$TMP/package.json"
expect "another package name: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
manifest 1.0.0-beta.35 '' '' '{"private":true}' >"$TMP/package.json"
package "$TMP/package.json"
expect "private package: exit 1" "$([ "$RC" -eq 1 ] && has 'marked private'; echo $?)"
manifest 1.0.0-beta.35 'git+https://github.com/agglayer/aggkit.git' sdk '{"publishConfig":{"registry":"https://registry.npmjs.org/"}}' >"$TMP/package.json"
package "$TMP/package.json" MODE=github-packages RELEASE_REPOSITORY=agglayer/aggkit-staging
expect "publishConfig.registry: exit 1" "$([ "$RC" -eq 1 ] && has 'publishConfig.registry'; echo $?)"
manifest 1.0.0-beta.35 'git+https://github.com/agglayer/sdk.git' >"$TMP/package.json"
package "$TMP/package.json"
expect "npmjs: repository of another project: exit 1" "$([ "$RC" -eq 1 ] && has 'repository.url'; echo $?)"
manifest 1.0.0-beta.35 'git+https://github.com/agglayer/aggkit.git' '' >"$TMP/package.json"
package "$TMP/package.json"
expect "npmjs: repository without a directory: exit 1" "$([ "$RC" -eq 1 ] && has 'repository.directory'; echo $?)"
manifest 1.0.0-beta.35 'git+https://github.com/agglayer/aggkit.git' >"$TMP/package.json"
package "$TMP/package.json" MODE=github-packages RELEASE_REPOSITORY=agglayer/aggkit-staging
expect "github packages: the repository of the source is not checked" "$([ "$RC" -eq 0 ]; echo $?)"
tarball "$TMP/gh.tgz" "$(manifest 1.0.0-beta.35)"
package "$TMP/gh.tgz" MODE=github-packages RELEASE_REPOSITORY=agglayer/aggkit-staging
expect "github packages: the tarball must name this repository" "$([ "$RC" -eq 1 ] && has 'agglayer/aggkit-staging'; echo $?)"
tarball "$TMP/gh.tgz" "$(manifest 1.0.0-beta.35 git+https://github.com/agglayer/aggkit-staging.git)"
package "$TMP/gh.tgz" MODE=github-packages RELEASE_REPOSITORY=agglayer/aggkit-staging
expect "github packages: the rewritten tarball passes" "$([ "$RC" -eq 0 ]; echo $?)"
package "$TMP/missing.tgz"
expect "missing tarball: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
echo 'not json' >"$TMP/bad.json"
package "$TMP/bad.json"
expect "invalid package.json: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
printf 'x' >"$TMP/empty.tgz"
package "$TMP/empty.tgz"
expect "tarball without package.json: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
package "$TMP/package.json" MODE=other
expect "unknown mode: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

# --- check_npm_unpublished.sh ------------------------------------------------------
unpublished() { # [VAR=value ...]: Sets OUT and RC
  : >"$STUB_LOG"
  OUT="$(env -i PATH="$BIN:$PATH" STUB_LOG="$STUB_LOG" PACKAGE_NAME=@agglayer/sdk VERSION=1.0.0-beta.35 \
    REGISTRY=https://npm.pkg.github.com "$@" "$HERE/check_npm_unpublished.sh" 2>&1)"
  RC=$?
}
unpublished STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code E404'
expect "unpublished version (E404): exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "unpublished version: asked for the exact version of the registry" "$(logged 'npm view @agglayer/sdk@1.0.0-beta.35 version --registry https://npm.pkg.github.com'; echo $?)"
unpublished
expect "no match, empty answer: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
unpublished STUB_VIEW_OUT=1.0.0-beta.35
expect "published version: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
expect "published version: message" "$(has 'already published'; echo $?)"
unpublished STUB_VIEW_OUT=1.0.0-beta.36
expect "another answer: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
unpublished STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code E401'
expect "unreadable registry: exit 0 with a notice" "$([ "$RC" -eq 0 ] && has 'cannot read'; echo $?)"
unpublished STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code E403' STRICT=1
expect "unreadable registry, strict: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
unpublished STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code ECONNRESET'
expect "network error: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
unpublished STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code E404' NODE_AUTH_TOKEN=secret-token
expect "the token is never printed" "$(! has 'secret-token'; echo $?)"

# --- check_npm_dist_tag.sh ---------------------------------------------------------
disttag() { # VERSION CHANNEL [VAR=value ...]: Sets OUT and RC; the registry answers with STUB_VIEW_OUT
  local v="$1" c="$2"
  shift 2
  : >"$STUB_LOG"
  rm -f "$TMP/output"
  OUT="$(env -i PATH="$BIN:$PATH" STUB_LOG="$STUB_LOG" GITHUB_OUTPUT="$TMP/output" PACKAGE_NAME=@agglayer/sdk \
    VERSION="$v" DIST_CHANNEL="$c" REGISTRY=https://registry.npmjs.org "$@" "$HERE/check_npm_dist_tag.sh" 2>&1)"
  RC=$?
}
last() { tail -n1 <<<"$OUT"; }
TAGS='{"latest":"1.0.0-beta.22","beta":"1.0.0-beta.34","snapshot":"1.0.0-snapshot-ca6df75e","dev":"1.0.0-dev.20261029140601.c6cec56"}'
disttag 1.0.0-beta.35 beta STUB_VIEW_OUT="$TAGS"
expect "next beta: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "next beta: takes beta" "$([ "$(last)" = beta ]; echo $?)"
expect "next beta: output written" "$(grep -qx 'dist_tag=beta' "$TMP/output"; echo $?)"
expect "next beta: asked the registry for the dist-tags" "$(logged 'npm view @agglayer/sdk dist-tags --json --registry https://registry.npmjs.org'; echo $?)"
disttag 1.0.0-beta.10 beta STUB_VIEW_OUT='{"beta":"1.0.0-beta.9"}'
expect "beta.10 is higher than beta.9: takes beta" "$([ "$RC" -eq 0 ] && [ "$(last)" = beta ]; echo $?)"
disttag 2.0.0 latest STUB_VIEW_OUT="$TAGS"
expect "first stable after a pre-release latest: takes latest" "$([ "$RC" -eq 0 ] && [ "$(last)" = latest ]; echo $?)"
disttag 1.0.0 latest STUB_VIEW_OUT='{"latest":"1.0.0-rc.1"}'
expect "a stable version is higher than its pre-release: takes latest" "$([ "$RC" -eq 0 ] && [ "$(last)" = latest ]; echo $?)"
disttag 1.2.5 latest STUB_VIEW_OUT='{"latest":"2.0.0"}'
expect "hotfix of an older line: published under release-1.2" "$([ "$RC" -eq 0 ] && [ "$(last)" = release-1.2 ]; echo $?)"
expect "hotfix of an older line: output written" "$(grep -qx 'dist_tag=release-1.2' "$TMP/output"; echo $?)"
expect "hotfix of an older line: says latest does not move" "$(has 'does not move backwards'; echo $?)"
disttag 1.10.1 latest STUB_VIEW_OUT='{"latest":"1.9.0"}'
expect "1.10.1 is higher than 1.9.0 (numeric compare): takes latest" "$([ "$RC" -eq 0 ] && [ "$(last)" = latest ]; echo $?)"
disttag 1.2.0-beta.3 beta STUB_VIEW_OUT='{"beta":"2.0.0-beta.1"}'
expect "pre-release of an older line: release-1.2-beta" "$([ "$RC" -eq 0 ] && [ "$(last)" = release-1.2-beta ]; echo $?)"
disttag 1.0.0-beta.35 beta STUB_VIEW_OUT='{"beta":"1.0.0-beta.35"}'
expect "the same version as the channel is not higher: release-1.0-beta" "$([ "$RC" -eq 0 ] && [ "$(last)" = release-1.0-beta ]; echo $?)"
disttag 1.0.0-beta.1 beta STUB_VIEW_OUT='{"beta":"1.0.0-alpha.9"}'
expect "beta is higher than alpha: takes beta" "$([ "$RC" -eq 0 ] && [ "$(last)" = beta ]; echo $?)"
disttag 1.0.0-alpha.1 alpha STUB_VIEW_OUT="$TAGS"
expect "a channel without a version takes the version: alpha" "$([ "$RC" -eq 0 ] && [ "$(last)" = alpha ]; echo $?)"
disttag 1.0.0-beta.35 beta STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code E404'
expect "package not in the registry yet: takes the channel" "$([ "$RC" -eq 0 ] && [ "$(last)" = beta ]; echo $?)"
disttag 1.0.0-beta.35 beta STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code ECONNRESET'
expect "registry error: exit 1" "$([ "$RC" -eq 1 ] && has 'cannot read the dist-tags'; echo $?)"
disttag 1.0.0-beta.35 beta STUB_VIEW_RC=1 STUB_VIEW_OUT='npm error code E403'
expect "unreadable registry: exit 1, never a guess" "$([ "$RC" -eq 1 ]; echo $?)"
disttag 1.0.0-beta.35 beta STUB_VIEW_OUT='not json'
expect "an answer that is not dist-tags: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
disttag 1.0.0 latest STUB_VIEW_OUT='{"latest":"next-build"}'
expect "a channel that points to a non semver version: exit 1" "$([ "$RC" -eq 1 ] && has 'not a semver version'; echo $?)"
disttag 1.2.5 latest STUB_VIEW_OUT='{"latest":"2.0.0"}' EXPECTED_DIST_TAG=latest
expect "the dist-tag changed since the run started: exit 1" "$([ "$RC" -eq 1 ] && has 'changed since the run started'; echo $?)"
disttag 1.2.5 latest STUB_VIEW_OUT='{"latest":"2.0.0"}' EXPECTED_DIST_TAG=release-1.2
expect "the dist-tag is the one of the run: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
disttag 1.0.0 next STUB_VIEW_OUT="$TAGS"
expect "an unknown channel: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
disttag not-a-version latest STUB_VIEW_OUT="$TAGS"
expect "a version that is not semver: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
disttag 1.0.0-beta.35 beta STUB_VIEW_OUT="$TAGS" NODE_AUTH_TOKEN=secret-token REGISTRY=https://npm.pkg.github.com
expect "the token is never printed" "$(! has 'secret-token'; echo $?)"

# --- verify_npm_package.sh ---------------------------------------------------------
echo tgz >"$TMP/file.tgz"
verify() { # [VAR=value ...]: Sets OUT and RC
  : >"$STUB_LOG"
  OUT="$(env -i PATH="$BIN:$PATH" STUB_LOG="$STUB_LOG" REPOSITORY=agglayer/aggkit-staging \
    SIGNER_WORKFLOW=.github/workflows/release-component-npm.yml SOURCE_REF=refs/tags/sdk/v1.0.0-beta.35 \
    SOURCE_DIGEST=0123456789012345678901234567890123456789 "$@" "$HERE/verify_npm_package.sh" "$TMP/file.tgz" 2>&1)"
  RC=$?
}
verify
expect "verify: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "verify: repository, workflow, tag and commit are enforced" "$(logged "gh attestation verify $TMP/file.tgz --repo agglayer/aggkit-staging --signer-workflow agglayer/aggkit-staging/.github/workflows/release-component-npm.yml --source-ref refs/tags/sdk/v1.0.0-beta.35 --source-digest 0123456789012345678901234567890123456789"; echo $?)"
verify STUB_GH_RC=1
expect "verify: a failed attestation fails" "$([ "$RC" -eq 1 ]; echo $?)"

# --- publish_npm_package.sh --------------------------------------------------------
cp "$TMP/ok.tgz" "$TMP/sdk.tgz"
WANT="sha512-$(openssl dgst -sha512 -binary "$TMP/sdk.tgz" | base64 -w0)"
publish() { # [VAR=value ...]: Sets OUT and RC; npmjs by default
  : >"$STUB_LOG"
  OUT="$(env -i PATH="$BIN:$PATH" STUB_LOG="$STUB_LOG" PACKAGE_NAME=@agglayer/sdk VERSION=1.0.0-beta.35 MODE=npmjs \
    REGISTRY=https://registry.npmjs.org DIST_TAG=beta VERIFY_SLEEP=0 STUB_VIEW_OUT="$WANT" "$@" \
    "$HERE/publish_npm_package.sh" "$TMP/sdk.tgz" 2>&1)"
  RC=$?
}
publish
expect "npmjs: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "npmjs: stages the tarball with provenance under the dist-tag" "$(logged "npm stage publish $TMP/sdk.tgz --registry https://registry.npmjs.org --userconfig [^ ]+ --tag beta --access public --provenance"; echo $?)"
expect "npmjs: never publishes directly" "$(! logged 'npm publish'; echo $?)"
expect "npmjs: does not ask the registry, the version is not there until the approval" "$(! logged 'npm view'; echo $?)"
expect "npmjs: says that the approval on npm is needed" "$(has 'not on the registry until a maintainer approves'; echo $?)"
publish STAGE_LOG="$TMP/stage.log"
expect "npmjs: the output of npm stage publish goes to STAGE_LOG" "$(grep -q 'staged' "$TMP/stage.log"; echo $?)"
publish NODE_AUTH_TOKEN=secret-token
expect "npmjs: a token in the environment is not used" "$(! grep -q 'secret-token' "$STUB_LOG"; echo $?)"
publish STUB_NPM_VERSION=11.14.9
expect "npmjs: npm older than 11.15.0: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm stage'; echo $?)"
publish STUB_NPM_VERSION=10.9.9
expect "npmjs: npm 10: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
publish STUB_NPM_VERSION=11.15.0
expect "npmjs: npm 11.15.0: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
publish STUB_STAGE_RC=1
expect "npmjs: a failed stage fails" "$([ "$RC" -eq 1 ] && ! has 'staged ';  echo $?)"
publish REGISTRY=https://npm.pkg.github.com
expect "npmjs mode with another registry: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm stage'; echo $?)"
publish MODE=github-packages REGISTRY=https://registry.npmjs.org NODE_AUTH_TOKEN=t
expect "github packages mode with the public registry: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com
expect "github packages without a token: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com NODE_AUTH_TOKEN=t
expect "github packages: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "github packages: plain publish, no provenance, no access flag, that registry" "$(logged "npm publish $TMP/sdk.tgz --registry https://npm.pkg.github.com --userconfig [^ ]+ --tag beta\$"; echo $?)"
expect "github packages: no staging" "$(! logged 'npm stage'; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com NODE_AUTH_TOKEN=t STUB_VIEW_OUT=sha512-other VERIFY_ATTEMPTS=2
expect "github packages: another content in the registry: exit 1" "$([ "$RC" -eq 1 ] && has 'the tarball is'; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com NODE_AUTH_TOKEN=t STUB_VIEW_OUT= VERIFY_ATTEMPTS=2
expect "github packages: nothing in the registry after the publish: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com NODE_AUTH_TOKEN=t STUB_PUBLISH_RC=1
expect "github packages: a failed publish fails" "$([ "$RC" -eq 1 ]; echo $?)"
publish DIST_TAG=release-1.2
expect "a release-X.Y dist-tag is accepted" "$([ "$RC" -eq 0 ] && logged ' --tag release-1\.2( |$)'; echo $?)"
publish DIST_TAG=release-1.2-beta
expect "a release-X.Y-beta dist-tag is accepted" "$([ "$RC" -eq 0 ]; echo $?)"
publish DIST_TAG=release-x
expect "a malformed release dist-tag: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm stage'; echo $?)"
publish DIST_TAG=next
expect "an unknown dist-tag: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm stage'; echo $?)"
publish MODE=other
expect "an unknown mode: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

# --- verify_npm_published.sh -------------------------------------------------------
published() { # [VAR=value ...]: Sets OUT and RC; the registry has the version, the dist-tag and an attestation
  : >"$STUB_LOG"
  OUT="$(env -i PATH="$BIN:$PATH" STUB_LOG="$STUB_LOG" PACKAGE_NAME=@agglayer/sdk VERSION=1.0.0-beta.35 DIST_TAG=beta \
    EXPECTED_INTEGRITY="$WANT" VERIFY_ATTEMPTS=1 VERIFY_SLEEP=0 STUB_INTEGRITY="$WANT" STUB_TAGGED=1.0.0-beta.35 \
    STUB_ATT=https://registry.npmjs.org/-/npm/v1/attestations/@agglayer%2fsdk@1.0.0-beta.35 "$@" \
    "$HERE/verify_npm_published.sh" 2>&1)"
  RC=$?
}
published
expect "published: exit 0" "$([ "$RC" -eq 0 ] && has 'all checks passed'; echo $?)"
expect "published: asked for the integrity of that version" "$(logged 'npm view @agglayer/sdk@1.0.0-beta.35 dist.integrity'; echo $?)"
expect "published: audits the signatures" "$(logged 'npm audit signatures'; echo $?)"
expect "published: verifies the attestation of the packed tarball for the release tag" "$(logged 'gh attestation verify .*agglayer-sdk-1.0.0-beta.35.tgz --repo agglayer/aggkit --signer-workflow agglayer/aggkit/.github/workflows/release-component-npm.yml --source-ref refs/tags/sdk/v1.0.0-beta.35'; echo $?)"
published STUB_INTEGRITY=
expect "still staged (not on the registry): exit 1" "$([ "$RC" -eq 1 ] && has 'still staged'; echo $?)"
published STUB_INTEGRITY=sha512-other
expect "another integrity: exit 1" "$([ "$RC" -eq 1 ] && has 'the tarball that was built and attested'; echo $?)"
published STUB_TAGGED=1.0.0-beta.34
expect "the dist-tag points elsewhere: exit 1" "$([ "$RC" -eq 1 ] && has 'dist-tag beta points to'; echo $?)"
published STUB_ATT=
expect "no attestation on the registry: exit 1" "$([ "$RC" -eq 1 ] && has 'no attestation'; echo $?)"
published STUB_AUDIT_RC=1
expect "npm audit signatures fails: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
published STUB_GH_RC=1
expect "the GitHub attestation fails: exit 1" "$([ "$RC" -eq 1 ] && has 'gh attestation verify failed'; echo $?)"
published STUB_PACK_RC=1
expect "the tarball can not be downloaded: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

# --- audit_npm_signatures.sh -------------------------------------------------------
: >"$STUB_LOG"
OUT="$(env -i PATH="$BIN:$PATH" STUB_LOG="$STUB_LOG" "$HERE/audit_npm_signatures.sh" "$TMP/sdk.tgz" 2>&1)"
RC=$?
expect "audit: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "audit: installs the tarball without scripts, then audits the signatures" "$(logged "npm install --ignore-scripts --no-audit --no-fund --omit=dev $TMP/sdk.tgz" && logged 'npm audit signatures'; echo $?)"

echo
if [ "$FAILS" -ne 0 ]; then
  echo "$FAILS test(s) failed"
  exit 1
fi
echo "all npm script tests passed"
