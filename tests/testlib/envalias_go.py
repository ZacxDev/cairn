"""`internal/envalias`'s ledger, anchor and warning templates, READ AS TEXT from the Go source.

🔴 ONE READER, BECAUSE TWO TEST FILES ASK. `tests/test_env_aliases.py` pins the ledger and
the warning texts against literals, and `tests/test_server_deployment_defaults.py` bans every
name in the ledger (both columns) from the pod image's environment. Until the Python client was
retired both read `lib/env_aliases.py`, the Python twin of this package; with the twin gone the
Go source is the only spelling, and a second private parser in each file would be two
transcriptions of one grammar that could disagree.

🔴 A PARSER, NOT A `str.find`. The Go constants are written as concatenations across source
lines (`"…" + RemovalAnchor + "."`), which is how gofmt wants a long string, so "take the text
between two quotes" reads ONE fragment and silently compares a third of the sentence.
`concatenation` walks the tokens instead and resolves the identifier.

⚠ IT READS TEXT, so it is blind to a Go-side ARGUMENT-ORDER mistake in `EnvWarning` that still
renders well-formed English. `internal/envalias`'s `TestTheRenderedWarningsAreTheWholeSentence`
pins the RENDERED sentence for that reason.
"""
from __future__ import annotations

import re
from pathlib import Path

GO_SOURCE = Path(__file__).resolve().parents[2] / "internal" / "envalias" / "envalias.go"

_PAIR = re.compile(r'\{New:\s*"([A-Z0-9_]+)",\s*Old:\s*"([A-Z0-9_]+)"\}')
_ANCHOR = re.compile(r'const RemovalAnchor = "([^"]*)"')
_TOKEN = re.compile(r'"((?:[^"\\]|\\.)*)"|\b(RemovalAnchor)\b')


def source() -> str:
    return GO_SOURCE.read_text(encoding="utf-8")


def ledger(text: str | None = None) -> tuple[tuple[str, str], ...]:
    """Every `(new, old)` pair declared in the Go ledger, in source order."""
    return tuple(_PAIR.findall(source() if text is None else text))


def anchor(text: str | None = None) -> str:
    match = _ANCHOR.search(source() if text is None else text)
    assert match, "the Go source declares no RemovalAnchor — the extractor is reading the wrong file"
    return match.group(1)


def concatenation(text: str, const_name: str) -> str:
    """The value of a Go string constant written as a `+` concatenation."""
    start = text.index(f"{const_name} = ") + len(f"{const_name} = ")
    # A constant's value ends at the next line that is not a continuation: either the next
    # constant in the block, or the block's closing paren.
    rest = text[start:]
    end = len(rest)
    for terminator in ("\n\tenvWarningFormat", "\n\tfileWarningFormat", "\n)"):
        found = rest.find(terminator)
        if found != -1:
            end = min(end, found)
    body = rest[:end]
    resolved = anchor(text)
    out: list[str] = []
    for literal, identifier in _TOKEN.findall(body):
        out.append(resolved if identifier else literal.encode().decode("unicode_escape"))
    return "".join(out)


def env_warning(text: str, new: str, old: str) -> str:
    """The Go env warning for one pair, rendered from the extracted template.

    The `%s` order mirrors `EnvWarning`'s call; see the module docstring for what that is blind to.
    """
    return concatenation(text, "envWarningFormat") % (old, new, new)


def file_warning(text: str, new: str, old: str, path: str) -> str:
    return concatenation(text, "fileWarningFormat") % (old, path, new, new)
