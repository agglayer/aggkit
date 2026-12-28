"""Commands that a comment on a pull request can give to the agent gates.

Nothing here talks to GitHub. The registered gates are always an input, so a new gate needs no change in this file.
Error messages never repeat the text of the comment.
"""

from __future__ import annotations

import re
import unicodedata
from dataclasses import dataclass
from typing import Iterable

# The gates that /hotfix bypasses, and that /override accepts before they are registered.
RESERVED_CONTEXTS = {
    "code": "gate/code-review",
    "description": "gate/pr-description",
    "docs": "gate/docs-context",
    "tests": "gate/tests",
}

REVIEW = "review"
OVERRIDE = "override"
HOTFIX = "hotfix"

ADMITTED = "admitted"
NO_PERMISSION = "no-permission"
IS_AUTHOR = "is-author"

MAX_REASON_LENGTH = 500

_WRITERS = frozenset({"write", "maintain", "admin"})
_GATE_NAME = re.compile(r"[a-z0-9][a-z0-9-]*")
_COMMAND = re.compile(r"/(review|override|hotfix)(?:[ \t]+(.*))?")


class CommandError(ValueError):
    """The comment is a command, but not a valid one."""


@dataclass(frozen=True)
class Command:
    kind: str
    gates: tuple[str, ...]
    reason: str = ""


def select_gates(names: Iterable[str], registered: Iterable[str]) -> tuple[str, ...]:
    """Return the requested gates sorted and without duplicates, or every registered gate if none is requested."""
    known = _known(registered)
    if not known:
        raise CommandError("no gate is registered")
    requested = set(names)
    if not requested <= known:
        raise CommandError("unknown gate")
    return tuple(sorted(requested or known))


def parse_comment(body: str, registered: Iterable[str]) -> Command | None:
    """Read the command on the first line of a comment. None means that the comment is not a command."""
    match = _COMMAND.fullmatch(re.split(r"\r\n|\r|\n", body, maxsplit=1)[0].rstrip())
    if match is None:
        return None
    kind, arguments = match.group(1), (match.group(2) or "").strip()
    if kind == REVIEW:
        return Command(REVIEW, select_gates(arguments.split(), registered))
    if kind == HOTFIX:
        return Command(HOTFIX, tuple(sorted(RESERVED_CONTEXTS)), clean_reason(arguments))
    gate, reason = (arguments.split(maxsplit=1) + ["", ""])[:2]
    if gate not in _known(registered) | RESERVED_CONTEXTS.keys():
        raise CommandError("unknown gate")
    return Command(OVERRIDE, (gate,), clean_reason(reason))


def clean_reason(reason: str) -> str:
    """Return the reason on one line without invisible characters. A reason with nothing to read is an error."""
    visible = "".join(c for c in reason if c.isspace() or not unicodedata.category(c).startswith("C"))
    text = " ".join(visible.split())
    if not any(c.isalnum() for c in text):
        raise CommandError("a reason is required")
    if len(text) > MAX_REASON_LENGTH:
        raise CommandError("the reason is too long")
    return text


def admit(command: Command, *, actor: str, author: str | None, permission: str | None) -> str:
    """Decide whether the actor may give the command.

    `permission` is the one that the collaborator permission endpoint answers for the actor. Logins are compared
    without case, as GitHub does. A bypass needs a known author, to be sure that the actor is somebody else.
    """
    if not actor or permission not in _WRITERS:
        return NO_PERMISSION
    if command.kind != REVIEW and (not author or actor.casefold() == author.casefold()):
        return IS_AUTHOR
    return ADMITTED


def _known(registered: Iterable[str]) -> set[str]:
    if isinstance(registered, str):
        raise TypeError("the registered gates must be a collection of names")
    known = set(registered)
    if not all(_GATE_NAME.fullmatch(name) for name in known):
        raise ValueError("invalid name in the registered gates")
    return known
