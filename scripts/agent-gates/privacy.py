"""Keep the text of private issues out of public comments.

A public text leaks when it shares eight consecutive words with a private one. Exceptions never contain any of the
compared text, so that they can be logged.
"""

from __future__ import annotations

import html
import re
import unicodedata
from dataclasses import dataclass
from typing import Any, Iterable, Iterator
from urllib.parse import unquote

WINDOW = 8
REPLACEMENT = "This finding refers to a private issue; details are on that issue"

_WORD = re.compile(r"[^\W_]+")
_HTML_COMMENT = re.compile(r"<!--.*?(?:-->|\Z)", re.DOTALL)
_INLINE_TAG = re.compile(r"</?(?:a|b|code|del|em|i|ins|kbd|mark|s|small|span|strong|sub|sup|u)\b[^<>]*>", re.IGNORECASE)
_HTML_TAG = re.compile(r"<[^<>]*>")
_LINK_TARGET = re.compile(r"\]\([^()]*\)|\]\[[^\[\]]*\]")
_LIST_NUMBER = re.compile(r"^[ \t>]*\d+[.)][ \t]", re.MULTILINE)
_INLINE_MARKUP = re.compile(r"[*_~`\\]")


class PrivacyError(Exception):
    """The guard could not decide. Nothing may be published."""


@dataclass(frozen=True)
class Guarded:
    """The text to publish. When it is redacted, the state that was going to be stored must not be stored either."""

    text: str
    redacted: bool


def guard(body: str, private: Iterable[str], *, fields: Iterable[str] = (), hidden: Any = None) -> Guarded:
    """Return the body, or the fixed replacement if any part of what would be published leaks.

    `body` is the final text. `fields` are its pieces in the order in which they are shown, without the labels between
    them. `hidden` is the data of the hidden block before it is encoded.
    """
    try:
        if isinstance(private, str) or isinstance(fields, str):
            raise TypeError
        secrets = [_windows(text) for text in private]
        public = [body, "\n".join(fields), "\n".join(_strings(hidden))]
        leaked = any(not _windows(text).isdisjoint(secret) for text in public for secret in secrets)
    except Exception:
        failed = True
    else:
        failed = False
    # Raised outside of the handler: a chained exception could show the text.
    if failed:
        raise PrivacyError("the privacy check failed")
    return Guarded(REPLACEMENT, True) if leaked else Guarded(body, False)


def _windows(text: str) -> set[tuple[str, ...]]:
    """Return every run of eight words, both in the source of the text and in what a reader sees once rendered."""
    if not isinstance(text, str):
        raise TypeError
    rendered = _HTML_TAG.sub(" ", _INLINE_TAG.sub("", _HTML_COMMENT.sub("", text)))
    rendered = _LIST_NUMBER.sub("", _LINK_TARGET.sub("", rendered))
    windows = set()
    for view in (unquote(text), _INLINE_MARKUP.sub("", rendered)):
        words = _words(html.unescape(view))
        windows.update(tuple(words[i : i + WINDOW]) for i in range(len(words) - WINDOW + 1))
    return windows


def _words(text: str) -> list[str]:
    decomposed = unicodedata.normalize("NFKD", text)
    # Accents and invisible characters would otherwise split a word in two.
    plain = "".join(c for c in decomposed if unicodedata.category(c) not in ("Mn", "Cf"))
    return _WORD.findall(plain.casefold())


def _strings(value: Any) -> Iterator[str]:
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for item in value.values():
            yield from _strings(item)
    elif isinstance(value, (list, tuple)):
        for item in value:
            yield from _strings(item)
    elif value is not None and not isinstance(value, (bool, int, float)):
        raise TypeError
