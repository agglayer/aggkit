#!/usr/bin/env bash
# Tests notify_release_settings.sh against stubs of `gh` and `curl`.
# shellcheck disable=SC2319
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

cat > "$TMP/gh" <<'STUB'
#!/usr/bin/env bash
case "$1" in
  api) [ -f "$CASE/artifacts" ] || exit 1; cat "$CASE/artifacts" ;;
  run) dir="${*: -1}"; cp "$CASE/previous" "$dir/state" ;;
esac
STUB
cat > "$TMP/curl" <<'STUB'
#!/usr/bin/env bash
cat >> "$CASE/posted"
cat "$CASE/answer"
STUB
chmod +x "$TMP/gh" "$TMP/curl"

FAILS=0
expect() { # description, condition result
  if [ "$2" -eq 0 ]; then echo "ok   $1"; else echo "FAIL $1"; FAILS=$((FAILS + 1)); fi
}
artifact() { # branch, head repository id
  jq -n --arg b "$1" --argjson h "$2" '{artifacts:[{expired:false,created_at:"2026-01-01T00:00:00Z",workflow_run:{id:7,head_branch:$b,head_repository_id:$h,repository_id:1}}]}'
}
new_case() { # name
  export CASE="$TMP/$1"
  mkdir -p "$CASE"
  echo '{"artifacts":[]}' > "$CASE/artifacts"
  echo '{"ok":true}' > "$CASE/answer"
  printf 'PASS a: fine\nFAIL b: broken\n' > "$CASE/result"
}
run() { # status
  rm -rf "$CASE/state" "$CASE/output" "$CASE/posted"
  : > "$CASE/output"
  PATH="$TMP:$PATH" REPO=acme/widget BRANCH=develop STATUS="$1" RESULT_FILE="$CASE/result" STATE_DIR="$CASE/state" \
    RUN_URL=https://example.invalid/run SLACK_CHANNEL=C1 SLACK_BOT_TOKEN="${TOKEN-token}" GITHUB_OUTPUT="$CASE/output" \
    "$HERE/notify_release_settings.sh" >"$CASE/log" 2>&1
  RC=$?
}
posted() { [ -f "$CASE/posted" ]; }
changed() { grep -qx 'changed=true' "$CASE/output"; }

new_case first
run 1
expect "first failure: posted with the FAIL lines only" "$([ "$RC" -eq 0 ] && grep -q 'FAIL b: broken' "$CASE/posted" && ! grep -q 'PASS a' "$CASE/posted"; echo $?)"
expect "first failure: state kept" "$(changed; echo $?)"
cp "$CASE/state/state" "$CASE/previous"

artifact develop 1 > "$CASE/artifacts"
run 1
expect "same failure: nothing posted, state not renewed" "$([ "$RC" -eq 0 ] && ! posted && ! changed; echo $?)"
printf 'FAIL c: other\n' > "$CASE/result"
run 1
expect "another failure: posted" "$(posted; echo $?)"
printf 'FAIL b: broken\n' > "$CASE/result"
artifact develop 2 > "$CASE/artifacts"
run 1
expect "state of a fork is ignored" "$(posted; echo $?)"
artifact other 1 > "$CASE/artifacts"
run 1
expect "state of another branch is ignored" "$(posted; echo $?)"

new_case recovered
artifact develop 1 > "$CASE/artifacts"
echo abc > "$CASE/previous"
run 0
expect "recovery: recorded without a message" "$([ "$RC" -eq 0 ] && ! posted && changed && grep -qx ok "$CASE/state/state"; echo $?)"

new_case unreadable
rm "$CASE/artifacts"
run 1
expect "unreadable state: posted" "$([ "$RC" -eq 0 ] && posted; echo $?)"

new_case unfinished
run ""
expect "check that did not finish: posted" "$(grep -q 'did not finish' "$CASE/posted"; echo $?)"

new_case refused
echo '{"ok":false,"error":"not_in_channel"}' > "$CASE/answer"
run 1
expect "Slack error: fails and keeps no state" "$([ "$RC" -eq 1 ] && ! changed; echo $?)"

new_case no_token
TOKEN="" run 1
expect "no token: fails and keeps no state" "$([ "$RC" -eq 1 ] && ! posted && ! changed; echo $?)"

[ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed"; exit 1; }
echo "all tests passed"
