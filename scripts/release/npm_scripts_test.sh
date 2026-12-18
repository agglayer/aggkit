#!/usr/bin/env bash
# Tests the scripts of the npm release pipeline: check_npm_target.sh, check_npm_package.sh,
# check_npm_unpublished.sh, verify_npm_package.sh and publish_npm_package.sh. The tools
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
  --version) echo "${STUB_NPM_VERSION:-11.6.0}" ;;
  view)
    [ -z "${STUB_VIEW_OUT:-}" ] || echo "$STUB_VIEW_OUT"
    exit "${STUB_VIEW_RC:-0}"
    ;;
  publish) exit "${STUB_PUBLISH_RC:-0}" ;;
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
expect "npmjs: publishes the tarball with provenance under the dist-tag" "$(logged "npm publish $TMP/sdk.tgz --registry https://registry.npmjs.org --userconfig [^ ]+ --tag beta --access public --provenance"; echo $?)"
publish NODE_AUTH_TOKEN=secret-token
expect "npmjs: a token in the environment is not used" "$(! grep -q 'secret-token' "$STUB_LOG"; echo $?)"
publish STUB_NPM_VERSION=11.5.0
expect "npmjs: npm older than 11.5.1: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish STUB_NPM_VERSION=10.9.9
expect "npmjs: npm 10: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
publish STUB_NPM_VERSION=11.15.0
expect "npmjs: npm 11.15: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
publish REGISTRY=https://npm.pkg.github.com
expect "npmjs mode with another registry: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish MODE=github-packages REGISTRY=https://registry.npmjs.org NODE_AUTH_TOKEN=t
expect "github packages mode with the public registry: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com
expect "github packages without a token: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish MODE=github-packages REGISTRY=https://npm.pkg.github.com NODE_AUTH_TOKEN=t
expect "github packages: exit 0" "$([ "$RC" -eq 0 ]; echo $?)"
expect "github packages: no provenance, no access flag, that registry" "$(logged "npm publish $TMP/sdk.tgz --registry https://npm.pkg.github.com --userconfig [^ ]+ --tag beta\$"; echo $?)"
publish STUB_VIEW_OUT=sha512-other VERIFY_ATTEMPTS=2
expect "another content in the registry: exit 1" "$([ "$RC" -eq 1 ] && has 'the tarball is'; echo $?)"
publish STUB_VIEW_OUT= VERIFY_ATTEMPTS=2
expect "nothing in the registry after the publish: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"
publish STUB_PUBLISH_RC=1
expect "a failed publish fails" "$([ "$RC" -eq 1 ]; echo $?)"
publish DIST_TAG=next
expect "an unknown dist-tag: exit 1" "$([ "$RC" -eq 1 ] && ! logged 'npm publish'; echo $?)"
publish MODE=other
expect "an unknown mode: exit 1" "$([ "$RC" -eq 1 ]; echo $?)"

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
