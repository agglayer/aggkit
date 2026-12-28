"""Publish the results of the agent gates, and the bypasses that people decide, on one commit of a pull request.

Each gate has one comment on the pull request, whose first line holds its history, and one commit status that links to
it. A status is only ever written on the commit that was captured when the command was admitted.

The calls for the same pull request must not overlap. Within that, every function can be repeated after a failure.

A review has three parts, which can run in different jobs:

- `start` reads the history and sets the pending status. It returns the ticket that identifies the review.
- `prepare` applies the policy and the privacy guard to the answer of the model. It needs no access to GitHub.
- `finish` checks the prepared result again and publishes it.

Error messages never contain text of a comment, a finding or a reason, so that they can be logged.
"""

from __future__ import annotations

import hashlib
import json
import re
import unicodedata
import urllib.error
import urllib.request
from dataclasses import asdict, dataclass, replace
from typing import Any, Callable, Iterable, Iterator, Mapping
from urllib.parse import quote, urlencode

import policy
from commands import ADMITTED, HOTFIX, OVERRIDE, RESERVED_CONTEXTS, Command, admit, clean_reason
from privacy import REPLACEMENT, guard

# What a review ends in. Only REVIEWED is a round and changes the history.
REVIEWED = "reviewed"
NOT_APPLICABLE = "not-applicable"
AGENT_ERROR = "agent-error"
INVALID = "invalid"
TOO_LONG = "too-long"
WITHHELD = "withheld"

HOTFIX_LABEL = "hotfix"
NEEDS_HUMAN = "needs a human decision"

# GitHub counts characters. Counting bytes is stricter.
MAX_BODY_LENGTH = 65_536
# A result travels in an environment variable, which Linux limits to 128 KiB.
MAX_RESULT_LENGTH = 100_000
MAX_DESCRIPTION_LENGTH = 140
PAGE_SIZE = 100

NO_METRICS = {"model": "none", "input_tokens": 0, "output_tokens": 0, "cost_microusd": 0, "duration_ms": 0}

_FIXED_STATUS = {
    NOT_APPLICABLE: ("success", "not applicable"),
    AGENT_ERROR: ("error", "agent error"),
    INVALID: ("error", "the result is missing or not valid"),
    TOO_LONG: ("error", "the result is too long to publish"),
    WITHHELD: ("error", "the result refers to a private issue"),
}
_NOT_PUBLISHED = ("error", "the result could not be published")
_BAD_HISTORY = ("error", "the history of the gate cannot be used")

_SHA = re.compile(r"[0-9a-f]{40}")
_REPOSITORY = re.compile(r"[A-Za-z0-9-]+/[A-Za-z0-9._-]+")
_CONTEXT = re.compile(r"gate/[a-z0-9][a-z0-9-]*")
# Text of the model is escaped, so it cannot contain this line.
_AUDIT_MARK = "<!-- agent-gates audit -->"
_MARKDOWN = re.compile(r"([\\`*_\[\]~|!$])")
_WORD_JOINER = "\u2060"


class PublishError(Exception):
    """Nothing more can be published for this request."""


class GitHubError(PublishError):
    """GitHub did not do what was asked."""

    def __init__(self, message: str, status: int | None = None) -> None:
        super().__init__(message)
        self.status = status


class StaleError(PublishError):
    """Something newer than this request was published. It must stay as it is."""


class TooLongError(PublishError):
    """The comment does not fit in GitHub."""


# --- GitHub -----------------------------------------------------------------------------------------------------------

# Sends a method, a path and a body, and returns the status code, the headers in lower case and the decoded answer.
Transport = Callable[[str, str, Any], "tuple[int, Mapping[str, str], Any]"]


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """A redirect would send the token to wherever it points."""

    def redirect_request(self, *_: Any) -> None:
        return None


def http_transport(token: str, api_url: str = "https://api.github.com") -> Transport:
    opener = urllib.request.build_opener(_NoRedirect)

    def send(method: str, path: str, body: Any) -> tuple[int, Mapping[str, str], Any]:
        request = urllib.request.Request(
            api_url + path,
            method=method,
            data=None if body is None else json.dumps(body).encode("utf-8"),
            headers={
                "Accept": "application/vnd.github+json",
                "Authorization": f"Bearer {token}",
                "Content-Type": "application/json",
                "X-GitHub-Api-Version": "2022-11-28",
            },
        )
        try:
            with opener.open(request, timeout=30) as response:
                headers = {name.lower(): value for name, value in response.headers.items()}
                return response.status, headers, json.loads(response.read() or b"null")
        except urllib.error.HTTPError as error:
            return error.code, {}, None
        except (OSError, ValueError):
            pass
        raise GitHubError(f"no valid answer from GitHub to {method}")

    return send


@dataclass(frozen=True)
class Pull:
    author: str | None
    # The last head, also once the pull request is merged.
    head: str
    labels: frozenset[str]


class GitHub:
    """The operations that the gates need in one repository. `bot` is the login that the token writes with."""

    def __init__(
        self, repository: str, bot: str, send: Transport, *, dry_run: bool = False, web_url: str = "https://github.com"
    ) -> None:
        if not _REPOSITORY.fullmatch(repository) or not bot:
            raise ValueError("a repository and the login of the bot are required")
        self.bot = bot
        self.dry_run = dry_run
        self.web = f"{web_url}/{repository}"
        self._root = f"/repos/{repository}"
        self._send = send

    def pull(self, pr: int) -> Pull:
        data = self._call("GET", f"/pulls/{pr:d}")
        try:
            result = Pull((data["user"] or {}).get("login"), data["head"]["sha"], _label_names(data))
        except (KeyError, TypeError, AttributeError):
            result = None
        if result is None or not _is_sha(result.head):
            raise GitHubError("unexpected answer about the pull request")
        return result

    def permission(self, actor: str) -> str | None:
        """Return the permission of a user in the repository. None means that GitHub does not know the user."""
        try:
            return self._call("GET", f"/collaborators/{quote(actor, safe='')}/permission")["permission"]
        except GitHubError as error:
            if error.status == 404:
                return None
            raise

    def comments(self, pr: int) -> list[dict]:
        """Return the comments of the bot. What anybody else writes is never read."""
        return [item for item in self._pages(f"/issues/{pr:d}/comments") if self._is_ours(item)]

    def create_comment(self, pr: int, body: str) -> dict:
        comment = self._call("POST", f"/issues/{pr:d}/comments", {"body": _fitting(body)})
        # With another login the next run would not find the comment and would write a new one every time.
        if not self._is_ours(comment):
            raise GitHubError("the comment was not written by the configured bot")
        return comment

    def update_comment(self, comment: dict, body: str) -> None:
        self._call("PATCH", f"/issues/comments/{comment['id']:d}", {"body": _fitting(body)})

    def comment_url(self, pr: int, comment: dict | None) -> str:
        return f"{self.web}/pull/{pr:d}" + (f"#issuecomment-{comment['id']:d}" if comment else "")

    def latest_status(self, sha: str, context: str) -> dict | None:
        """Return the current status of a context. GitHub lists the newest first."""
        return next((s for s in self._pages(f"/commits/{sha}/statuses") if s["context"] == context), None)

    def set_status(self, sha: str, context: str, state: str, description: str, url: str) -> None:
        if not _is_sha(sha) or not _CONTEXT.fullmatch(context):
            raise ValueError("a status needs a full commit SHA and the context of a gate")
        if len(description) > MAX_DESCRIPTION_LENGTH or "\n" in description:
            raise ValueError("a status needs a short description on one line")
        body = {"state": state, "context": context, "description": description, "target_url": url}
        self._call("POST", f"/statuses/{sha}", body)

    def add_label(self, pr: int, label: str) -> None:
        answer = self._call("POST", f"/issues/{pr:d}/labels", {"labels": [label]})
        if label not in _label_names({"labels": answer}):
            raise GitHubError("the label was not added")

    def follow_up(self, pr: int) -> dict | None:
        """Return the issue for the review of a hotfix after it is merged. The oldest one, if there were several."""
        found = [
            item
            for item in self._pages("/issues", state="all", labels=HOTFIX_LABEL)
            if self._is_ours(item) and "pull_request" not in item and item["title"] == _follow_up_title(pr)
        ]
        return min(found, key=lambda item: item["number"], default=None)

    def ensure_follow_up(self, pr: int, sha: str) -> int:
        """Create the issue, or add the commit to it. Whatever people wrote in it stays."""
        commit = f"- Commit: {self.web}/commit/{sha}"
        issue = self.follow_up(pr)
        if issue is None:
            body = f"- Pull request: {self.web}/pull/{pr:d}\n{commit}"
            issue = self._call(
                "POST", "/issues", {"title": _follow_up_title(pr), "body": body, "labels": [HOTFIX_LABEL]}
            )
            # GitHub drops the label without an error when the token cannot set it, and the next run looks for it.
            if HOTFIX_LABEL not in _label_names(issue) or not self._is_ours(issue):
                raise GitHubError("the follow-up issue was not created as expected")
        elif sha not in (issue["body"] or ""):
            body = f"{issue['body'] or ''}\n{commit}".lstrip()
            self._call("PATCH", f"/issues/{issue['number']:d}", {"body": body})
        return issue["number"]

    def _is_ours(self, item: Mapping[str, Any]) -> bool:
        user = item.get("user") or {}
        return user.get("login") == self.bot and user.get("type") == "Bot"

    def _pages(self, path: str, **query: str) -> Iterator[dict]:
        page = 1
        while True:
            parameters = urlencode({**query, "per_page": PAGE_SIZE, "page": page})
            headers, items = self._exchange("GET", f"{path}?{parameters}")
            if not isinstance(items, list):
                raise GitHubError("unexpected answer to a list")
            yield from items
            if 'rel="next"' not in headers.get("link", ""):
                return
            page += 1

    def _call(self, method: str, path: str, body: Any = None) -> Any:
        return self._exchange(method, path, body)[1]

    def _exchange(self, method: str, path: str, body: Any = None) -> tuple[Mapping[str, str], Any]:
        if self.dry_run and method != "GET":
            raise GitHubError("a dry run cannot write")
        status, headers, answer = self._send(method, self._root + path, body)
        if not 200 <= status < 300:
            raise GitHubError(f"GitHub answered {status:d} to {method} {path.split('?')[0]}", status)
        return headers, answer


def _label_names(item: Mapping[str, Any]) -> frozenset[str]:
    return frozenset(label["name"] for label in item.get("labels") or ())


def _follow_up_title(pr: int) -> str:
    return f"Post-merge review of hotfix #{pr:d}"


def _is_sha(value: Any) -> bool:
    return isinstance(value, str) and _SHA.fullmatch(value) is not None


def _fitting(body: str) -> str:
    if len(body.encode("utf-8")) > MAX_BODY_LENGTH:
        raise TooLongError("the comment is too long")
    return body


# --- Gates and history ------------------------------------------------------------------------------------------------


def known_contexts(registered: Mapping[str, str]) -> dict[str, str]:
    """Return the status context of every gate: the registered ones and the ones reserved for bypasses."""
    contexts = {**RESERVED_CONTEXTS, **registered}
    if any(contexts[gate] != context for gate, context in RESERVED_CONTEXTS.items()):
        raise ValueError("a reserved gate is registered with another context")
    if len(set(contexts.values())) != len(contexts) or not all(map(_CONTEXT.fullmatch, contexts.values())):
        raise ValueError("every gate needs a context of its own that starts with gate/")
    return contexts


def digest(state: dict) -> str:
    """Identify a history, to notice that it changed."""
    return hashlib.sha256(json.dumps(state, sort_keys=True).encode("utf-8")).hexdigest()


def find_history(comments: Iterable[dict], gate: str, pr: int) -> tuple[dict | None, dict]:
    """Return the comment of a gate and its state. The comments must be the ones of the bot."""
    found = []
    for comment in comments:
        state = policy.decode_state(comment["body"] or "", gate, pr)
        if state is not None:
            found.append((comment, state))
    if len(found) > 1:
        raise policy.StateError("state: more than one comment has it")
    return found[0] if found else (None, policy.new_state(gate, pr))


# --- Result -----------------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Ticket:
    """What a review is about. `history` is the digest of the state that the review starts from."""

    gate: str
    context: str
    pr: int
    sha: str
    run: str
    history: str


@dataclass(frozen=True)
class Result:
    """The public outcome of a review. The blocking findings are the open ones of the state."""

    gate: str
    pr: int
    sha: str
    run: str
    history: str
    kind: str
    metrics: dict
    summary: str = ""
    # Each one is a finding and the reason why it does not block.
    notes: tuple[dict, ...] = ()
    state: dict | None = None

    @property
    def blocking(self) -> list[dict]:
        return self.state["open"] if self.state else []

    @property
    def needs_human(self) -> bool:
        return bool(self.blocking) and self.state["round"] >= policy.RESTRICTED_ROUND

    @property
    def status(self) -> tuple[str, str]:
        """The state and the description of the commit status."""
        if self.kind != REVIEWED:
            return _FIXED_STATUS[self.kind]
        round_number = self.state["round"]
        if not self.blocking:
            return "success", f"passed in round {round_number}"
        text = f"{_count(len(self.blocking), 'blocking finding')} in round {round_number}"
        return "failure", f"{NEEDS_HUMAN}: {text}" if self.needs_human else text

    def encode(self) -> str:
        text = json.dumps(asdict(self), ensure_ascii=False, separators=(",", ":"))
        if len(text.encode("utf-8")) > MAX_RESULT_LENGTH:
            raise TooLongError("the result is too long")
        return text


def result_without_review(ticket: Ticket, kind: str, metrics: Mapping[str, Any] = NO_METRICS) -> Result:
    """Return a result that is not a round: the gate does not apply, or something failed."""
    if kind not in _FIXED_STATUS:
        raise ValueError("this kind of result needs a review")
    result = Result(ticket.gate, ticket.pr, ticket.sha, ticket.run, ticket.history, kind, dict(metrics))
    policy.validate(result.metrics, _metrics_schema(), "metrics")
    return result


def prepare(
    ticket: Ticket,
    state: dict,
    document: dict,
    *,
    changes: Mapping[str, policy.ChangedLines],
    metrics: Mapping[str, Any],
    private: Iterable[str],
) -> Result:
    """Apply the policy to a valid answer of the model, and withhold it if it shows any of the private texts.

    A PrivacyError means that there is nothing to publish.
    """
    if digest(state) != ticket.history:
        raise StaleError("the review did not start from this history")
    outcome = policy.evaluate(state, document, gate=ticket.gate, pr=ticket.pr, head=ticket.sha, changes=changes)
    result = replace(
        result_without_review(ticket, AGENT_ERROR, metrics),
        kind=REVIEWED,
        summary=document["summary"],
        notes=tuple({"finding": note, "reason": outcome.reasons[note["id"]]} for note in outcome.notes),
        state=outcome.state,
    )
    try:
        body = _fitting(render_review(result))
        result.encode()
    except (TooLongError, policy.StateError):
        return result_without_review(ticket, TOO_LONG, metrics)
    if guard(body, private, fields=_shown_fields(result), hidden=result.state).redacted:
        return result_without_review(ticket, WITHHELD, metrics)
    return result


def read_result(text: str | None, ticket: Ticket) -> Result:
    """Read a prepared result. One that is missing, or that is not about this ticket, is an INVALID result."""
    try:
        if text is None or len(text.encode("utf-8")) > MAX_RESULT_LENGTH:
            raise ValueError
        data = json.loads(text)
        policy.validate(data, _result_schema(), "result")
        result = Result(**{**data, "notes": tuple(data["notes"])})
        same = all(getattr(result, name) == getattr(ticket, name) for name in ("gate", "pr", "sha", "run", "history"))
        if not same or (result.kind == REVIEWED) != (result.state is not None):
            raise ValueError
        if result.state is not None:
            policy.check_state(result.state, ticket.gate, ticket.pr)
            if result.state["sha"] != ticket.sha:
                raise ValueError
        return result
    except (ValueError, RecursionError):
        return result_without_review(ticket, INVALID)


def _metrics_schema() -> dict:
    count = {"type": "integer", "minimum": 0}
    return _record(
        model={"type": "string", "pattern": r"^[A-Za-z0-9][A-Za-z0-9._:/@-]*$", "maxLength": 120},
        input_tokens=count,
        output_tokens=count,
        cost_microusd=count,
        duration_ms=count,
    )


def _result_schema() -> dict:
    verdict = policy.load_schema()["properties"]
    text = {"type": "string"}
    reasons = [policy.JUDGED_NOTE, policy.INCOMPLETE, policy.SETTLED, policy.UNCHANGED]
    return _record(
        gate=text,
        pr={"type": "integer"},
        sha=text,
        run=text,
        history=text,
        kind={"type": "string", "enum": [REVIEWED, *_FIXED_STATUS]},
        metrics=_metrics_schema(),
        summary={"type": "string", "maxLength": verdict["summary"]["maxLength"]},
        notes={
            "type": "array",
            "maxItems": verdict["findings"]["maxItems"],
            "items": _record(finding=verdict["findings"]["items"], reason={"type": "string", "enum": reasons}),
        },
        state={"type": ["object", "null"]},
    )


def _record(**properties: dict) -> dict:
    return {
        "type": "object",
        "additionalProperties": False,
        "required": list(properties),
        "properties": properties,
    }


# --- Text -------------------------------------------------------------------------------------------------------------


def render_review(result: Result, *, head: str | None = None, follow_up: int | None = None) -> str:
    """Return the comment after a review. `head` is the current head of the pull request, if it is known."""
    state = result.state
    lines = [f"## Gate `{result.gate}`: {'failed' if result.blocking else 'passed'}", ""]
    if head is not None and head != result.sha:
        lines += [
            "> [!WARNING]",
            f"> The pull request has moved to `{head}`. This result is only about the commit below.",
            "",
        ]
    lines += [f"Commit `{result.sha}`, round {state['round']}.", ""]
    if result.needs_human:
        lines += [f"This gate **{NEEDS_HUMAN}**: it still fails after {state['round']} rounds.", ""]
    lines += [f"Summary: {_plain(result.summary)}", ""]
    if result.blocking:
        lines += ["### Blocking findings", ""]
        for finding in result.blocking:
            lines += _finding_lines(finding)
        lines.append("")
    if result.notes:
        lines += [f"<details><summary>{_count(len(result.notes), 'note')}, not blocking</summary>", ""]
        for note in result.notes:
            lines += _finding_lines(note["finding"], note["reason"])
        lines += ["", "</details>", ""]
    lines += [metrics_line(result.metrics), ""]
    return _assemble(state, "\n".join(lines), follow_up)


def render_bypass(state: dict, previous: str | None, *, follow_up: int | None = None) -> str:
    """Return the comment after a bypass. The result of the last review stays in it."""
    shown = previous.partition("\n")[2].partition(_AUDIT_MARK)[0] if previous else _first_text(state["gate"])
    return _assemble(state, shown, follow_up)


def job_summary(result: Result) -> str:
    """Return the text for the summary of the job. It has no text of the model."""
    status, description = result.status
    return (
        f"### Gate `{result.gate}`: {status}\n\n{description}, commit `{result.sha}`.\n\n"
        f"{metrics_line(result.metrics)}\n"
    )


def metrics_line(metrics: Mapping[str, Any]) -> str:
    return (
        f"Model `{metrics['model']}`, {metrics['input_tokens']} input and {metrics['output_tokens']} output tokens,"
        f" ${metrics['cost_microusd'] / 1_000_000:.4f}, {metrics['duration_ms'] / 1000:.1f} s."
    )


def _assemble(state: dict, shown: str, follow_up: int | None) -> str:
    parts = [policy.encode_state(state), shown.rstrip("\n"), ""]
    if state["audit"]:
        parts += [_AUDIT_MARK, "### Bypasses", "", "Each one is only about its commit.", ""]
        for entry in state["audit"]:
            parts.append(
                f"- {entry['kind']} by `{entry['actor']}` at {entry['at']} on `{entry['sha']}`:"
                f" {_plain(entry['reason'])}"
            )
        if follow_up is not None:
            parts += ["", f"Review of the hotfix after the merge: #{follow_up:d}"]
    return "\n".join(parts)


def _first_text(gate: str) -> str:
    return f"## Gate `{gate}`\n\nNo review has finished yet. The commit status shows if one is running."


def _finding_lines(finding: dict, reason: str | None = None) -> list[str]:
    place = finding["file"] or ""
    if place and finding["line"]:
        place += f":{finding['line']}"
    tags = [f"`{finding['id']}`", finding.get("criticalKind"), _plain(place), reason]
    lines = [f"- **{_plain(finding['title'])}** ({', '.join(tag for tag in tags if tag)})"]
    for label in ("scenario", "fix"):
        if finding[label].strip():
            lines.append(f"  - {label.capitalize()}: {_plain(finding[label])}")
    return lines


def _shown_fields(result: Result) -> list[str]:
    fields = [result.summary]
    for finding in [*result.blocking, *(note["finding"] for note in result.notes)]:
        fields += [finding["title"], finding["file"] or "", finding["scenario"], finding["fix"]]
    return fields + _reasons(result.state)


def _reasons(state: dict) -> list[str]:
    return [entry["reason"] for entry in state["audit"]]


def _plain(text: str) -> str:
    """Return a text on one line that GitHub shows as it is: no markup, links, mentions or references."""
    visible = "".join(c for c in text if c.isspace() or not unicodedata.category(c).startswith("C"))
    line = _MARKDOWN.sub(r"\\\1", " ".join(visible.split()))
    line = line.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")
    # GitHub looks for these after it renders the text, so escaping them is not enough.
    return re.sub(r"([@#]|\bGH-|\bwww(?=\.)|:(?=//))", rf"\1{_WORD_JOINER}", line, flags=re.IGNORECASE)


def _count(number: int, noun: str) -> str:
    return f"{number} {noun}{'' if number == 1 else 's'}"


# --- Reviews ----------------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Published:
    """The commit status of a result. In a dry run, the one that it would have."""

    result: Result
    status: str
    description: str


def start(
    github: GitHub, *, gate: str, contexts: Mapping[str, str], pr: int, sha: str, run: str
) -> tuple[Ticket, dict]:
    """Set the pending status of a review and return its ticket with the state to start from."""
    context = known_contexts(contexts)[gate]
    if not _is_sha(sha):
        raise ValueError("a review needs a full commit SHA")
    comment, state = _read_history(github, gate, context, pr, sha)
    if not github.dry_run:
        if comment is None:
            comment = github.create_comment(pr, _assemble(state, _first_text(gate), None))
        github.set_status(sha, context, "pending", "review in progress", github.comment_url(pr, comment))
    return Ticket(gate, context, pr, sha, run, digest(state)), state


def finish(github: GitHub, ticket: Ticket, text: str | None) -> Published:
    """Publish a prepared result on the commit of its ticket. `text` is None when the review left no result."""
    result = read_result(text, ticket)
    comment, current = _read_history(github, ticket.gate, ticket.context, ticket.pr, ticket.sha)
    # The comment has the state of this result when an earlier attempt failed after writing it.
    written = result.state is not None and current == result.state
    if not written and digest(current) != ticket.history:
        raise StaleError("the history of the gate changed during the review")
    if result.state is not None and not written and not _follows(result.state, current):
        result = result_without_review(ticket, INVALID)
    if github.dry_run:
        return Published(result, *result.status)
    if comment is None:
        raise StaleError("the comment of the gate is gone")

    url = github.comment_url(ticket.pr, comment)
    try:
        if result.kind == REVIEWED and not written:
            body = render_review(
                result, head=github.pull(ticket.pr).head, follow_up=_follow_up_number(github, ticket.pr, [current])
            )
            github.update_comment(comment, body)
        elif result.kind == WITHHELD:
            url = github.comment_url(ticket.pr, _withhold(github, ticket.pr))
    except TooLongError:
        result = result_without_review(ticket, TOO_LONG, result.metrics)
    except GitHubError:
        _try_status(github, ticket.sha, ticket.context, _NOT_PUBLISHED, url)
        raise
    github.set_status(ticket.sha, ticket.context, *result.status, url)
    return Published(result, *result.status)


def _read_history(github: GitHub, gate: str, context: str, pr: int, sha: str) -> tuple[dict | None, dict]:
    try:
        return find_history(github.comments(pr), gate, pr)
    except policy.StateError:
        if not github.dry_run:
            _try_status(github, sha, context, _BAD_HISTORY, github.comment_url(pr, None))
        raise


def _follows(state: dict, current: dict) -> bool:
    """Whether a state can be the one after the next round. A review adds one round and no bypass."""
    return state["round"] == current["round"] + 1 and state["audit"] == current["audit"]


def _follow_up_number(github: GitHub, pr: int, states: Iterable[dict]) -> int | None:
    """Return the issue to link from comments that record a hotfix."""
    if not any(entry["kind"] == HOTFIX for state in states for entry in state["audit"]):
        return None
    issue = github.follow_up(pr)
    return issue["number"] if issue else None


def _withhold(github: GitHub, pr: int) -> dict:
    """Say that something is withheld, in a comment of its own so that the history of the gate stays."""
    existing = next((c for c in github.comments(pr) if c["body"] == REPLACEMENT), None)
    return existing or github.create_comment(pr, REPLACEMENT)


def _try_status(github: GitHub, sha: str, context: str, status: tuple[str, str], url: str) -> None:
    """Set the status of a failure that is already being raised."""
    try:
        github.set_status(sha, context, *status, url)
    except GitHubError:
        pass


# --- Bypasses ---------------------------------------------------------------------------------------------------------


def bypass(
    github: GitHub,
    command: Command,
    *,
    actor: str,
    pr: int,
    sha: str,
    at: str,
    contexts: Mapping[str, str],
    private: Iterable[str],
) -> str:
    """Record the decision of a person and set the statuses that it bypasses to success.

    `at` is when the command was given, so that a repeated run is the same decision. The answer is the one of
    `commands.admit`, or WITHHELD if the comment would show a private text. Only ADMITTED sets a status to success.
    """
    if command.kind not in (OVERRIDE, HOTFIX):
        raise ValueError("this command is not a bypass")
    if not _is_sha(sha):
        raise ValueError("a bypass needs a full commit SHA")
    reason, private = clean_reason(command.reason), list(private)
    known = known_contexts(contexts)
    gates = sorted(RESERVED_CONTEXTS) if command.kind == HOTFIX else command.gates
    pull = github.pull(pr)
    decision = admit(command, actor=actor, author=pull.author, permission=github.permission(actor))
    if decision != ADMITTED:
        return decision
    description = f"{'hotfix bypass' if command.kind == HOTFIX else 'overridden'} by @{actor}"

    # Everything that can be refused is checked for all the gates before the first write.
    entry = {"kind": command.kind, "actor": actor, "at": at, "sha": sha, "reason": reason}
    comments = github.comments(pr)
    histories, done = {}, set()
    for gate in gates:
        comment, state = find_history(comments, gate, pr)
        recorded = entry in state["audit"]
        if recorded:
            latest = github.latest_status(sha, known[gate])
            if latest and (latest["state"], latest["description"]) == ("success", description):
                done.add(gate)
            elif latest and latest["created_at"] >= comment["updated_at"]:
                raise StaleError("the gate has a newer result than this bypass")
        else:
            state = policy.record_bypass(state, gate=gate, pr=pr, **entry)
            body = _fitting(render_bypass(state, comment and comment["body"]))
            if guard(body, private, fields=_reasons(state), hidden=state).redacted:
                if not github.dry_run:
                    _withhold(github, pr)
                return WITHHELD
        histories[gate] = comment, state, recorded
    if github.dry_run:
        return ADMITTED

    if command.kind == HOTFIX:
        follow_up = github.ensure_follow_up(pr, sha)
        if HOTFIX_LABEL not in pull.labels:
            github.add_label(pr, HOTFIX_LABEL)
    else:
        follow_up = _follow_up_number(github, pr, [state for _, state, _ in histories.values()])
    for gate, (comment, state, recorded) in histories.items():
        if not recorded:
            body = render_bypass(state, comment and comment["body"], follow_up=follow_up)
            if comment is None:
                comment = github.create_comment(pr, body)
            else:
                github.update_comment(comment, body)
            histories[gate] = comment, state, True
    for gate, (comment, _, _) in histories.items():
        if gate not in done:
            github.set_status(sha, known[gate], "success", description, github.comment_url(pr, comment))
    return ADMITTED
