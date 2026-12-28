"""Validate the verdict of a gate and decide what counts in each round.

Nothing here talks to GitHub or to a model. Error messages say which rule failed and where, never the value, so that
they can be logged.
"""

from __future__ import annotations

import base64
import binascii
import json
import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Iterable, Mapping

VERDICT_SCHEMA_PATH = Path(__file__).resolve().parents[2] / ".github" / "agent-gates" / "verdict.schema.json"

STATE_VERSION = 1
# From this round on, new findings are restricted and a failure needs a person.
RESTRICTED_ROUND = 3
MAX_DOCUMENT_LENGTH = 100_000
MAX_STATE_LENGTH = 40_000

NOTE = "note"
DROPPED = "dropped"

# Why a finding does not block.
JUDGED_NOTE = "judged a note"
INCOMPLETE = "no concrete scenario or fix"
SETTLED = "settled in an earlier round"
UNCHANGED = "not on lines changed since the previous round"

_SHA = "^[0-9a-f]{40}$"
_PLACEHOLDERS = frozenset({"na", "none", "null", "tbd", "todo", "unknown", "nothing"})
_TYPES = {"object": dict, "array": list, "string": str, "integer": int, "null": type(None)}
_KEYWORDS = frozenset(
    "$schema title description type enum properties required additionalProperties items"
    " maxItems minLength maxLength minimum pattern".split()
)
_HUNK = re.compile(r"@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")
_BLOCK_PREFIX = "<!-- agent-gate:"
_BLOCK_HEAD = re.compile(r"<!-- agent-gate:v\d+ gate=([a-z0-9-]+) ")
_BLOCK = re.compile(r"<!-- agent-gate:v(\d+) gate=([a-z0-9-]+) state=([A-Za-z0-9+/=]+) -->")


class InvalidDocument(ValueError):
    """The verdict or the stored state does not have the expected structure."""


class StateError(InvalidDocument):
    """The trusted history of a gate cannot be used."""


# --- Verdict ----------------------------------------------------------------------------------------------------------


def load_schema(path: Path = VERDICT_SCHEMA_PATH) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def parse_verdict(text: str, schema: dict | None = None) -> dict:
    """Read exactly one verdict document."""
    document = _load_json(text, MAX_DOCUMENT_LENGTH)
    validate(document, schema or load_schema())
    _require_unique(document["findings"], "findings")
    return document


def validate(value: Any, schema: Mapping[str, Any], where: str = "document") -> None:
    """Check a value against the subset of JSON Schema that this framework uses."""
    if not _KEYWORDS.issuperset(schema):
        raise ValueError(f"{where}: the schema uses an unsupported keyword")
    if "type" in schema:
        names = schema["type"] if isinstance(schema["type"], list) else [schema["type"]]
        if type(value) not in [_TYPES[name] for name in names]:
            raise InvalidDocument(f"{where}: wrong type")
    if "enum" in schema and value not in schema["enum"]:
        raise InvalidDocument(f"{where}: value not allowed")
    if isinstance(value, dict):
        properties = schema.get("properties", {})
        if not value.keys() >= set(schema.get("required", ())):
            raise InvalidDocument(f"{where}: missing property")
        if schema.get("additionalProperties") is False and not value.keys() <= properties.keys():
            raise InvalidDocument(f"{where}: unexpected property")
        for name, rule in properties.items():
            if name in value:
                validate(value[name], rule, f"{where}.{name}")
    elif isinstance(value, list):
        if len(value) > schema.get("maxItems", len(value)):
            raise InvalidDocument(f"{where}: too many items")
        for index, item in enumerate(value):
            validate(item, schema.get("items", {}), f"{where}[{index}]")
    elif isinstance(value, str):
        if not schema.get("minLength", 0) <= len(value) <= schema.get("maxLength", len(value)):
            raise InvalidDocument(f"{where}: wrong length")
        # Every pattern is anchored. fullmatch also rejects the final line break that `$` lets through.
        if "pattern" in schema and not re.fullmatch(schema["pattern"], value):
            raise InvalidDocument(f"{where}: wrong format")
    elif isinstance(value, int) and value < schema.get("minimum", value):
        raise InvalidDocument(f"{where}: too small")


def _load_json(text: str, limit: int) -> Any:
    def unique(pairs: list[tuple[str, Any]]) -> dict:
        result = dict(pairs)
        if len(result) != len(pairs):
            raise ValueError
        return result

    def refuse(_: str) -> None:
        raise ValueError

    problem = "not one JSON document"
    if len(text) > limit:
        problem = "too long"
    else:
        try:
            value = json.loads(text, object_pairs_hook=unique, parse_constant=refuse)
            # A lone surrogate is valid in a JSON escape, but it cannot be published.
            json.dumps(value, ensure_ascii=False).encode("utf-8")
            return value
        except (ValueError, RecursionError):
            pass
    # Raised outside of the handler: the original exception holds the text.
    raise InvalidDocument(f"document: {problem}")


def _require_unique(items: Iterable[Mapping[str, Any]], where: str) -> None:
    ids = [item["id"] for item in items]
    if len(set(ids)) != len(ids):
        raise InvalidDocument(f"{where}: repeated id")


# --- Changed lines ----------------------------------------------------------------------------------------------------


class ChangedLines:
    """The lines that changed between two commits.

    It is built from file entries with the fields of the GitHub API: `filename`, `status`, `previous_filename`,
    `changes` and `patch`. A file without a patch (binary, or too large) proves no change.
    """

    def __init__(self, files: Iterable[Mapping[str, Any]] = ()) -> None:
        self._removed: set[tuple[str, int]] = set()
        self._added: set[tuple[str, int]] = set()
        self._gaps: set[tuple[str, int]] = set()
        self._renamed: dict[str, str] = {}
        self._unproven: set[str] = set()
        # For each old path, from which old line on the numbers move, and by how much.
        self._shifts: dict[str, list[tuple[int, int]]] = {}
        for entry in files:
            path, status = entry["filename"], entry.get("status")
            # The original of a copy did not change.
            old_path = {"renamed": entry.get("previous_filename"), "copied": None}.get(status, path)
            if status == "renamed":
                self._renamed[old_path] = path
            if not entry.get("patch") and entry.get("changes") != 0 and old_path is not None:
                self._unproven.add(old_path)
            self._read(entry.get("patch") or "", old_path, path)

    def has_old(self, file: str | None, line: int | None) -> bool:
        """Whether a line of the old commit was changed or removed."""
        return (file, line) in self._removed

    def has_new(self, file: str | None, line: int | None) -> bool:
        """Whether a line of the new commit was added or changed."""
        return (file, line) in self._added

    def has_gap(self, file: str | None, line: int | None) -> bool:
        """Whether lines were removed right next to a line of the new commit."""
        return (file, line) in self._gaps

    def move(self, file: str | None, line: int | None) -> tuple[str | None, int | None]:
        """Return where a line of the old commit is in the new one, without a line if it cannot be known."""
        new_file = self._renamed.get(file, file)
        if file is None or line is None or file in self._unproven or self.has_old(file, line):
            return new_file, None
        shift = 0
        for start, value in self._shifts.get(file, ()):
            if start <= line:
                shift = value
        return new_file, line + shift

    def _read(self, patch: str, old_path: str | None, new_path: str) -> None:
        old_left = new_left = old = new = 0
        removed = added = False

        def close_run() -> None:
            nonlocal removed, added
            if removed and not added:
                self._gaps.update({(new_path, new - 1), (new_path, new)})
            if (removed or added) and old_path is not None:
                self._shifts.setdefault(old_path, []).append((old, new - old))
            removed = added = False

        for text in patch.split("\n"):
            if text.startswith("\\"):
                continue
            if not old_left and not new_left:
                close_run()
                if not text:
                    continue
                match = _HUNK.match(text)
                if match is None:
                    raise ValueError("invalid patch")
                old_left, new_left = (int(match.group(i) or 1) for i in (2, 4))
                # An empty side names the line before the hunk.
                old = int(match.group(1)) + (not old_left)
                new = int(match.group(3)) + (not new_left)
                continue
            if text.startswith("-"):
                if old_path is not None:
                    self._removed.add((old_path, old))
                old, old_left, removed = old + 1, old_left - 1, True
            elif text.startswith("+"):
                self._added.add((new_path, new))
                new, new_left, added = new + 1, new_left - 1, True
            else:
                close_run()
                old, old_left, new, new_left = old + 1, old_left - 1, new + 1, new_left - 1
            if old_left < 0 or new_left < 0:
                raise ValueError("invalid patch")
        if old_left or new_left:
            raise ValueError("invalid patch")
        close_run()


# --- State ------------------------------------------------------------------------------------------------------------


def new_state(gate: str, pr: int) -> dict:
    return {
        "version": STATE_VERSION,
        "gate": gate,
        "pr": pr,
        "round": 0,
        "sha": None,
        "open": [],
        "decisions": [],
        "audit": [],
    }


def check_state(state: Any, gate: str, pr: int) -> None:
    """Fail unless this is a well-formed state of the gate and the pull request."""
    try:
        validate(state, _state_schema(), "state")
        _require_unique(state["open"] + state["decisions"], "state")
    except InvalidDocument as error:
        raise StateError(str(error)) from None
    if (state["gate"], state["pr"]) != (gate, pr):
        raise StateError("state: it belongs to another gate or pull request")
    if (state["round"] == 0) != (state["sha"] is None):
        raise StateError("state: the round and the commit do not agree")
    if state["round"] == 0 and (state["open"] or state["decisions"]):
        raise StateError("state: findings without a round")


def encode_state(state: dict) -> str:
    """Return the hidden block, which must be the first line of the comment."""
    check_state(state, state["gate"], state["pr"])
    data = json.dumps(state, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    encoded = base64.b64encode(data).decode("ascii")
    if len(encoded) > MAX_STATE_LENGTH:
        raise StateError("state: too long")
    return f"{_BLOCK_PREFIX}v{STATE_VERSION} gate={state['gate']} state={encoded} -->"


def decode_state(body: str, gate: str, pr: int) -> dict | None:
    """Read the state of a gate from a comment. None means that the comment is not the one of this gate.

    The caller must have checked that the comment was written by the bot. Only the first line is read: the rest of the
    comment shows text of the model, which could contain a copy of a block.
    """
    line = body.split("\n", 1)[0].rstrip("\r")
    if not line.startswith(_BLOCK_PREFIX):
        return None
    head = _BLOCK_HEAD.match(line)
    if head is not None and head.group(1) != gate:
        return None
    block = _BLOCK.fullmatch(line)
    if block is None or int(block.group(1)) != STATE_VERSION:
        raise StateError("state: unreadable block")
    try:
        text = base64.b64decode(block.group(3), validate=True).decode("utf-8")
        state = _load_json(text, MAX_STATE_LENGTH)
    except (binascii.Error, ValueError):
        state = None
    check_state(state, gate, pr)
    return state


def record_bypass(
    state: dict | None, *, gate: str, pr: int, kind: str, actor: str, at: str, sha: str, reason: str
) -> dict:
    """Return the state with the bypass in its audit. A bypass is not a round and settles no finding."""
    previous = state if state is not None else new_state(gate, pr)
    check_state(previous, gate, pr)
    entry = {"kind": kind, "actor": actor, "at": at, "sha": sha, "reason": reason}
    result = {**previous, "audit": [*previous["audit"], entry]}
    check_state(result, gate, pr)
    return result


def _state_schema() -> dict:
    def record(**properties: dict) -> dict:
        return {
            "type": "object",
            "additionalProperties": False,
            "required": list(properties),
            "properties": properties,
        }

    finding = load_schema()["properties"]["findings"]["items"]
    fields = finding["properties"]
    sha = {"type": "string", "pattern": _SHA}
    return record(
        version={"type": "integer", "enum": [STATE_VERSION]},
        gate={"type": "string", "pattern": "^[a-z0-9][a-z0-9-]*$"},
        pr={"type": "integer", "minimum": 1},
        round={"type": "integer", "minimum": 0},
        sha={"type": ["string", "null"], "pattern": _SHA},
        open={"type": "array", "items": finding},
        decisions={
            "type": "array",
            "items": record(
                id=fields["id"],
                decision={"type": "string", "enum": [NOTE, DROPPED]},
                sha=sha,
                file=fields["file"],
                line=fields["line"],
                title=fields["title"],
            ),
        },
        audit={
            "type": "array",
            "items": record(
                kind={"type": "string", "enum": ["override", "hotfix"]},
                actor={"type": "string", "pattern": r"^[A-Za-z0-9_-]+(\[bot\])?$"},
                at={"type": "string", "pattern": r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$"},
                sha=sha,
                reason={"type": "string", "pattern": r"^[^\r\n]*\S[^\r\n]*$"},
            ),
        },
    )


# --- Rounds -----------------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Outcome:
    state: dict
    blocking: tuple[dict, ...]
    notes: tuple[dict, ...]
    # Why each note does not block, by id.
    reasons: dict[str, str]

    @property
    def passed(self) -> bool:
        return not self.blocking

    @property
    def needs_human(self) -> bool:
        return not self.passed and self.state["round"] >= RESTRICTED_ROUND


def comparison_shas(state: dict | None) -> set[str]:
    """Return the commits that must be compared with the head to evaluate the next round."""
    if state is None or state["sha"] is None:
        return set()
    return {state["sha"], *(decision["sha"] for decision in state["decisions"])}


def evaluate(
    state: dict | None,
    document: dict,
    *,
    gate: str,
    pr: int,
    head: str,
    changes: Mapping[str, ChangedLines],
) -> Outcome:
    """Apply the policy to a valid document and return the result with the state after this round.

    `changes` has, for each commit of `comparison_shas`, the lines that changed from it to the head. A commit that
    cannot be compared is left out, and then no change is assumed.
    """
    previous = state if state is not None else new_state(gate, pr)
    check_state(previous, gate, pr)
    if not re.fullmatch(_SHA, head):
        raise ValueError("the head is not a full commit SHA")

    round_number = previous["round"] + 1
    still_open = {finding["id"]: finding for finding in previous["open"]}
    decisions = {decision["id"]: decision for decision in previous["decisions"]}
    blocking, notes, reasons = [], [], {}

    for finding in document["findings"]:
        key = finding["id"]
        reason = _why_not_blocking(
            finding, key in still_open, decisions.get(key), round_number, previous["sha"], changes
        )
        still_open.pop(key, None)
        if reason is None:
            blocking.append({**finding})
            decisions.pop(key, None)
            continue
        notes.append({**finding})
        reasons[key] = reason
        # A settled finding keeps the commit of its decision, so that later changes are still compared with it.
        if reason != SETTLED:
            decisions[key] = _decision(finding, NOTE, head)

    for key, finding in still_open.items():
        # Its line is one of the previous commit, and the decision is about the head.
        since = changes.get(previous["sha"])
        place = since.move(finding["file"], finding["line"]) if since else (finding["file"], None)
        decisions[key] = _decision({**finding, "file": place[0], "line": place[1]}, DROPPED, head)

    result = {
        **previous,
        "round": round_number,
        "sha": head,
        "open": blocking,
        "decisions": list(decisions.values()),
    }
    check_state(result, gate, pr)
    return Outcome(result, tuple(blocking), tuple(notes), reasons)


def _why_not_blocking(
    finding: dict,
    was_open: bool,
    decision: dict | None,
    round_number: int,
    last_sha: str | None,
    changes: Mapping[str, ChangedLines],
) -> str | None:
    if finding["severity"] != "blocking":
        return JUDGED_NOTE
    if not (_says_something(finding["scenario"]) and _says_something(finding["fix"])):
        return INCOMPLETE
    if "criticalKind" in finding or was_open:
        return None
    place = finding["file"], finding["line"]
    if decision is not None:
        since = changes.get(decision["sha"], ChangedLines())
        if not (since.has_old(decision["file"], decision["line"]) or since.has_new(*place)):
            return SETTLED
    if round_number >= RESTRICTED_ROUND:
        since = changes.get(last_sha, ChangedLines())
        # Removed lines have no place in the new commit, so a finding about them is on the line next to them.
        if not (since.has_new(*place) or since.has_gap(*place)):
            return UNCHANGED
    return None


def _says_something(text: str) -> bool:
    letters = "".join(c for c in text.casefold() if c.isalnum())
    return bool(letters) and letters not in _PLACEHOLDERS


def _decision(finding: dict, kind: str, sha: str) -> dict:
    return {
        "id": finding["id"],
        "decision": kind,
        "sha": sha,
        "file": finding["file"],
        "line": finding["line"],
        "title": finding["title"],
    }
