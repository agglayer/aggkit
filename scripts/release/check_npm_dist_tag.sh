#!/usr/bin/env bash
# Decides the dist-tag that a release is published under, so that a release never moves a channel backwards.
#
# check_npm_package.sh names the channel of a version (latest for X.Y.Z, beta for X.Y.Z-beta.N, alpha for
# X.Y.Z-alpha.N). The channel is moved by this release only when the version has a higher semver precedence than the
# version that the channel points to in the registry now. Otherwise the release is a fix of an older line, for example
# 1.2.5 after 2.0.0, and it is published under a dist-tag of its own line, release-X.Y (release-X.Y-beta and
# release-X.Y-alpha for pre-releases), so that `npm install @agglayer/sdk` and the channels keep the newest version and
# the fix can still be installed with `npm install @agglayer/sdk@release-1.2`. It is published, not refused, because the
# pipeline is the only way to publish the package, so refusing would leave an old line without a way to get a fix out.
# A channel that has no version yet is simply taken.
#
# It fails closed: when the registry cannot be asked, or a channel points to something that is not a semver version, the
# release stops, because the answer would be a guess.
#
# Usage: check_npm_dist_tag.sh
# Env:   PACKAGE_NAME        the package, for example @agglayer/sdk (required)
#        VERSION             the version of the release, without prefix (required)
#        DIST_CHANNEL        the channel of the version, from check_npm_package.sh: latest, beta or alpha (required)
#        REGISTRY            the registry to ask (required)
#        NODE_AUTH_TOKEN     a token that can read the registry (GitHub Packages needs one)
#        EXPECTED_DIST_TAG   the dist-tag that the earlier jobs of the run decided; it must still be the same one
# Output: the dist-tag on stdout; dist_tag is also appended to GITHUB_OUTPUT when set.
# Exit:  0 when the dist-tag is decided, 1 otherwise (every problem is printed).
set -uo pipefail
export LC_ALL=C

package="${PACKAGE_NAME:?PACKAGE_NAME is not set}"
version="${VERSION:?VERSION is not set}"
channel="${DIST_CHANNEL:?DIST_CHANNEL is not set}"
registry="${REGISTRY:?REGISTRY is not set}"
expected="${EXPECTED_DIST_TAG:-}"

case "$channel" in alpha | beta | latest) ;; *) echo "::error::DIST_CHANNEL '$channel' is not alpha, beta or latest"; exit 1 ;; esac

SEMVER='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-([0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*))?(\+[0-9A-Za-z.-]+)?$'
[[ "$version" =~ $SEMVER ]] || { echo "::error::VERSION '$version' is not a semver version"; exit 1; }

# compare A B: prints 1 when A has the higher precedence, -1 when B has, 0 when they are equal (semver.org, rule 11).
compare() {
  local a="${1%%+*}" b="${2%%+*}" ca cb pa pb
  ca="${a%%-*}"
  cb="${b%%-*}"
  pa=""
  pb=""
  [[ "$a" == *-* ]] && pa="${a#*-}"
  [[ "$b" == *-* ]] && pb="${b#*-}"
  local -a na nb
  IFS=. read -r -a na <<<"$ca"
  IFS=. read -r -a nb <<<"$cb"
  local i
  for i in 0 1 2; do
    if ((10#${na[i]} > 10#${nb[i]})); then echo 1; return; fi
    if ((10#${na[i]} < 10#${nb[i]})); then echo -1; return; fi
  done
  if [ -z "$pa" ] && [ -z "$pb" ]; then echo 0; return; fi
  if [ -z "$pa" ]; then echo 1; return; fi
  if [ -z "$pb" ]; then echo -1; return; fi
  local -a ia ib
  IFS=. read -r -a ia <<<"$pa"
  IFS=. read -r -a ib <<<"$pb"
  local n=${#ia[@]} x y
  ((${#ib[@]} > n)) && n=${#ib[@]}
  for ((i = 0; i < n; i++)); do
    x="${ia[i]-}"
    y="${ib[i]-}"
    if [ -z "$x" ] && [ -n "$y" ]; then echo -1; return; fi
    if [ -n "$x" ] && [ -z "$y" ]; then echo 1; return; fi
    if [[ "$x" =~ ^[0-9]+$ ]] && [[ "$y" =~ ^[0-9]+$ ]]; then
      if ((10#$x > 10#$y)); then echo 1; return; fi
      if ((10#$x < 10#$y)); then echo -1; return; fi
    elif [[ "$x" =~ ^[0-9]+$ ]]; then
      echo -1; return
    elif [[ "$y" =~ ^[0-9]+$ ]]; then
      echo 1; return
    elif [[ "$x" > "$y" ]]; then
      echo 1; return
    elif [[ "$x" < "$y" ]]; then
      echo -1; return
    fi
  done
  echo 0
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
rc="$tmp/npmrc"
: >"$rc"
if [ -n "${NODE_AUTH_TOKEN:-}" ]; then
  host="${registry#*://}"
  printf '//%s/:_authToken=%s\n' "${host%/}" "$NODE_AUTH_TOKEN" >"$rc"
fi

current=""
if out="$(npm view "$package" dist-tags --json --registry "$registry" --userconfig "$rc" 2>&1)"; then
  if [ -n "$out" ]; then
    jq -e 'type == "object"' >/dev/null 2>&1 <<<"$out" || { echo "::error::the registry answered something that is not a list of dist-tags for ${package}:"; echo "$out"; exit 1; }
    current="$(jq -r --arg t "$channel" '.[$t] // empty' <<<"$out")"
  fi
elif grep -Eqi 'E404|not found|404' <<<"$out"; then
  echo "${package} is not in the registry yet"
else
  echo "::error::cannot read the dist-tags of ${package}, so the dist-tag of ${version} can not be decided:"
  echo "$out"
  exit 1
fi

dist_tag="$channel"
if [ -z "$current" ]; then
  echo "the dist-tag ${channel} has no version yet: ${version} takes it"
elif ! [[ "$current" =~ $SEMVER ]]; then
  echo "::error::the dist-tag ${channel} of ${package} points to '${current}', which is not a semver version: fix the dist-tag before releasing"
  exit 1
else
  result="$(compare "$version" "$current")"
  if [ "$result" = 1 ]; then
    echo "${version} is higher than ${current}, which the dist-tag ${channel} points to: ${version} takes it"
  else
    major_minor="${version%%.*}.$(cut -d. -f2 <<<"$version")"
    dist_tag="release-${major_minor}"
    [ "$channel" = latest ] || dist_tag="${dist_tag}-${channel}"
    echo "::notice::${version} is not higher than ${current}, which the dist-tag ${channel} points to: it is a release of an older line and is published under the dist-tag ${dist_tag}, so ${channel} does not move backwards"
  fi
fi

if [ -n "$expected" ] && [ "$dist_tag" != "$expected" ]; then
  echo "::error::the dist-tag changed since the run started: it was '${expected}' and is now '${dist_tag}' (another release moved ${channel}); run the release again"
  exit 1
fi

if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "dist_tag=${dist_tag}" >>"$GITHUB_OUTPUT"
fi
printf '%s\n' "$dist_tag"
