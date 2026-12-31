#!/usr/bin/env bash
# Posts a failure of the release settings check to Slack, once per set of failures.
#
# The set that was last notified is the file `state` of the artifact release-settings-state of an
# earlier run on the same branch. Nothing is posted while the failures are the same. When they differ,
# or the artifact has expired, this writes STATE_DIR/state and sets the output changed=true, so that
# the workflow uploads it. A passing check is recorded without a message, so the same failure coming
# back is notified. When the message cannot be sent, nothing is recorded and the next run tries again.
#
# Env: REPO, BRANCH, STATUS (exit status of the check; empty when it did not finish), RESULT_FILE
#      (its output), STATE_DIR, RUN_URL, SLACK_BOT_TOKEN, SLACK_CHANNEL, GH_TOKEN, GITHUB_OUTPUT
set -euo pipefail
: "${REPO:?}" "${BRANCH:?}" "${RESULT_FILE:?}" "${STATE_DIR:?}" "${RUN_URL:?}" "${SLACK_CHANNEL:?}" "${GITHUB_OUTPUT:?}"
STATUS="${STATUS:-}"
ARTIFACT=release-settings-state

fails="$(grep '^FAIL ' "$RESULT_FILE" 2>/dev/null | LC_ALL=C sort || true)"
if [ "$STATUS" = 0 ]; then
  state=ok
else
  state="$(printf '%s\n%s\n' "${STATUS:-unfinished}" "$fails" | sha256sum | cut -d' ' -f1)"
fi

# Only artifacts of this repository's own branch count: a fork can name its branch and its artifact
# the same. A state that cannot be read is unknown, which notifies.
previous=""
mkdir -p "$STATE_DIR/previous"
run_id="$(gh api "repos/$REPO/actions/artifacts?name=$ARTIFACT&per_page=100" \
  | jq -r --arg b "$BRANCH" '[.artifacts[] | select((.expired | not) and .workflow_run.head_branch == $b
      and .workflow_run.head_repository_id == .workflow_run.repository_id)] | sort_by(.created_at) | last | .workflow_run.id // empty')" || run_id=""
if [ -n "$run_id" ] && gh run download "$run_id" --repo "$REPO" --name "$ARTIFACT" --dir "$STATE_DIR/previous"; then
  previous="$(cat "$STATE_DIR/previous/state" 2>/dev/null || true)"
fi

if [ "$state" = "$previous" ]; then
  echo "Nothing new to notify."
  exit 0
fi

if [ "$state" != ok ]; then
  [ -n "${SLACK_BOT_TOKEN:-}" ] || { echo "::error::the release settings check failed and there is no Slack token to say so"; exit 1; }
  detail="$fails"
  [ -n "$STATUS" ] || detail="The check did not finish.
$fails"
  [ -n "$detail" ] || detail="The check stopped with exit status $STATUS and no FAIL line."
  text=":rotating_light: Release settings check failed on \`$REPO\`
$detail
<$RUN_URL|View the run>"
  answer="$(jq -n --arg c "$SLACK_CHANNEL" --arg t "$text" '{channel:$c,text:$t}' \
    | curl -sS --max-time 30 -H "Authorization: Bearer $SLACK_BOT_TOKEN" -H 'Content-Type: application/json; charset=utf-8' \
      --data @- https://slack.com/api/chat.postMessage)"
  jq -e '.ok == true' <<<"$answer" >/dev/null || { echo "::error::Slack refused the message: $(jq -r '.error // "unknown"' <<<"$answer")"; exit 1; }
  echo "Failure notified."
fi

printf '%s\n' "$state" > "$STATE_DIR/state"
echo "changed=true" >> "$GITHUB_OUTPUT"
