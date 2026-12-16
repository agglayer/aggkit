#!/usr/bin/env bash
# Lists every tag of an image with the registry API (OCI distribution, tags/list),
# following the pagination links. Used to decide the moving tags of a release, so
# it fails rather than return a partial list.
#
# Env:   IMAGE              the image without tag or digest, for example ghcr.io/agglayer/aggkit (required)
#        REGISTRY_USERNAME  user for the token request (optional; anonymous without it)
#        REGISTRY_PASSWORD  password or token for the token request (optional)
#        PAGE_SIZE          tags per request (default 1000)
# Output: one tag per line on stdout. An image that does not exist yet (NAME_UNKNOWN)
#         has no tags and is not an error.
# Exit:  0 on success, 1 when the registry cannot be read.
set -euo pipefail

image="${IMAGE:?IMAGE is not set}"
registry="${image%%/*}"
path="${image#*/}"
if [ "$registry" = "$image" ] || ! [[ "$registry" =~ ^[a-z0-9.-]+(:[0-9]+)?$ ]] || ! [[ "$path" =~ ^[a-z0-9][a-z0-9._/-]*$ ]]; then
  echo "::error::'$image' is not <registry>/<path>" >&2
  exit 1
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The token endpoint comes from the challenge of the registry (Bearer realm, service).
curl -sS -o /dev/null -D "$tmp/challenge" "https://${registry}/v2/" || true
challenge="$(tr -d '\r' <"$tmp/challenge" | grep -i '^www-authenticate:' | head -n1 || true)"
realm="$(sed -nE 's/.*realm="([^"]+)".*/\1/p' <<<"$challenge")"
service="$(sed -nE 's/.*service="([^"]+)".*/\1/p' <<<"$challenge")"
auth=()
if [ -n "$realm" ]; then
  creds=()
  if [ -n "${REGISTRY_USERNAME:-}" ]; then
    creds=(-u "${REGISTRY_USERNAME}:${REGISTRY_PASSWORD:-}")
  fi
  token="$(curl -fsS ${creds[@]+"${creds[@]}"} -G "$realm" \
    --data-urlencode "service=${service}" --data-urlencode "scope=repository:${path}:pull" \
    | jq -r '.token // .access_token // empty')" || token=""
  if [ -z "$token" ]; then
    echo "::error::no token from ${realm} to read ${image}" >&2
    exit 1
  fi
  auth=(-H "Authorization: Bearer ${token}")
fi

url="https://${registry}/v2/${path}/tags/list?n=${PAGE_SIZE:-1000}"
while [ -n "$url" ]; do
  code="$(curl -sS -o "$tmp/body" -D "$tmp/headers" -w '%{http_code}' ${auth[@]+"${auth[@]}"} "$url")" || code=000
  if [ "$code" = 404 ] && jq -e 'any(.errors[]?; .code == "NAME_UNKNOWN")' "$tmp/body" >/dev/null 2>&1; then
    echo "${image} does not exist yet: no tags" >&2
    exit 0
  fi
  if [ "$code" != 200 ]; then
    echo "::error::cannot list the tags of ${image} (HTTP ${code}): $(head -c 300 "$tmp/body" 2>/dev/null)" >&2
    exit 1
  fi
  jq -r '.tags // [] | .[]' "$tmp/body"
  next="$(tr -d '\r' <"$tmp/headers" | grep -i '^link:' | sed -nE 's/^[Ll]ink: *<([^>]+)>.*rel="next".*/\1/p' | head -n1 || true)"
  case "$next" in
    '') url="" ;;
    https://*) url="$next" ;;
    /*) url="https://${registry}${next}" ;;
    *) echo "::error::unexpected pagination link: $next" >&2; exit 1 ;;
  esac
done
