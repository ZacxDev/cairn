"""The CLOSED `tags:` vocabulary on the write path, pinned against LITERALS.

🔴 THIS FILE USED TO PIN TWO SERVERS AGAINST EACH OTHER. The retired Python oracle carried its
own spelling of the vocabulary and the refusal (`lib/entry_shape.py`, `server.py`'s
`_validate_entry_bytes`), because the conformance goldens were recorded from it; this file ran
the oracle's validator and compared its refusal to the Go one's. With the oracle gone, those
cross-server pins collapsed to single-source assertions over `internal/write` — and the
LITERALS (`DECLARED`, `DECLARED_REFUSAL`) are now the only non-derived expectation, which is why
they stay hand-typed (the retirement ledger's tag-vocabulary row said exactly this).

What is pinned: the vocabulary and its ORDER (the refusal joins the terms with `|`, so order is
on the wire), and the refusal sentence as a WHOLE normalised string. The served bytes are also
pinned by the frozen conformance goldens `put-*-tag-*-the-vocabulary`, and the reader-side
"still loads an off-vocabulary tag" rule by `internal/store`'s tests.

⚠ THE GO SIDE IS READ AS SOURCE TEXT, because the `tests` CI job has no Go toolchain. Its
residual blind spot — an argument-ORDER mistake that still renders well-formed English — is
closed by `tests/conformance/`, which sends the body to the running server and compares the
answered bytes against the frozen golden.
"""
from __future__ import annotations

import re
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
GO_VOCAB_SOURCE = REPO / "internal" / "write" / "tagvocab.go"
GO_WRITE_SOURCE = REPO / "internal" / "write" / "write.go"

#: The vocabulary, SPELLED HERE BY HAND: an expectation derived from the implementation
#: asserts `x == x` and stays green through the exact edit this file exists to catch.
DECLARED = ("infra", "product", "tooling")

#: The refusal, likewise spelled by hand, with the two substitutions rendered as the server
#: renders them (the tag through `store.PyRepr`, the terms joined with `|`).
DECLARED_REFUSAL = (
    "tag 'marketing' is not one of infra|product|tooling — the tag "
    "vocabulary is CLOSED on the WRITE path, so widening it is a code change. An entry "
    "already carrying this tag still READS and still accepts appends; what is refused is "
    "this WRITE, re-sending such an entry unchanged included. Edit the tag to one of "
    "those terms and resend"
)


# --- reading the GO spelling -------------------------------------------------
#
# 🔴 A TOKEN WALKER, NOT A `str.find`. The Go message is written as a concatenation across
# source lines, which is how gofmt wants a long string, so "take the text between two
# quotes" reads ONE fragment and silently compares a third of the sentence.

_VOCAB_BLOCK = re.compile(r"var\s+tagVocabulary\s*=\s*\[\]string\{([^}]*)\}")
_QUOTED = re.compile(r'"((?:[^"\\]|\\.)*)"')
_ESCAPE = re.compile(r"\\(.)")
_ESCAPES = {"n": "\n", "t": "\t", '"': '"', "\\": "\\"}


def _unescape(text: str) -> str:
    """Resolve the Go escape sequences a source literal can carry.

    ⚠ NOT `codecs.unicode_escape`, AND THE DIFFERENCE IS A BUG THIS FILE ALREADY HAD.
    That codec decodes through latin-1, so the em dash in the refusal came back as three
    mojibake characters and the comparison failed on a message that was byte-for-byte
    correct. Only the escapes Go actually writes are resolved here; every other byte is
    already the UTF-8 the file holds.
    """
    return _ESCAPE.sub(lambda m: _ESCAPES.get(m.group(1), m.group(0)), text)


def _go_vocabulary() -> tuple[str, ...]:
    text = GO_VOCAB_SOURCE.read_text(encoding="utf-8")
    block = _VOCAB_BLOCK.search(text)
    assert block, (
        f"no `var tagVocabulary = []string{{…}}` in {GO_VOCAB_SOURCE.relative_to(REPO)}. "
        f"If the declaration was reshaped, reshape this extractor with it — a silent "
        f"no-match here would report agreement between two things it never read."
    )
    return tuple(m.group(1) for m in _QUOTED.finditer(block.group(1)))


def _go_refusal_template() -> str:
    """The Go format string, reassembled from its concatenated fragments.

    Bounded by the `fmt.Sprintf(` that opens the call and the first ARGUMENT after the
    format string (`store.PyRepr(`), so a later literal in the same function cannot be
    swept in.
    """
    text = GO_WRITE_SOURCE.read_text(encoding="utf-8")
    start = text.find("if tag, outside := tagOutsideVocabulary(")
    assert start != -1, (
        "no `tagOutsideVocabulary` call in internal/write/write.go — the write-time "
        "validator no longer consults the closed vocabulary, or this extractor is stale. "
        "Check the second before believing the first."
    )
    sprintf = text.find("fmt.Sprintf(", start)
    assert sprintf != -1, "the vocabulary refusal no longer formats a message"
    end = text.find("store.PyRepr(", sprintf)
    assert end != -1 and end > sprintf, (
        "the vocabulary refusal no longer interpolates `store.PyRepr(tag)`, so this "
        "extractor cannot find where the format string ends"
    )
    fragments = [m.group(1) for m in _QUOTED.finditer(text[sprintf:end])]
    assert fragments, "the refusal's format string extracted to NOTHING"
    return _unescape("".join(fragments))


def _normalize(text: str) -> str:
    """Collapse whitespace, so a line rewrap is not a difference and a reword is."""
    return " ".join(text.split())


# --- the pins ----------------------------------------------------------------


def test_the_extractors_can_observe_something():
    """🔴 THE POSITIVE CONTROL, FIRST. Every comparison below is between two values this
    file read out of source text, and a reassuring pass is indistinguishable from an
    extractor wired to nothing. So each is required to produce a NON-EMPTY, well-shaped
    value with the number of substitution points the message needs."""
    vocab = _go_vocabulary()
    assert len(vocab) >= 2, f"the Go vocabulary extracted to {vocab!r}"
    template = _go_refusal_template()
    assert template, "the Go refusal template extracted to the empty string"
    assert template.count("%s") == 2, (
        f"the Go refusal takes {template.count('%s')} substitution(s), not 2 (the tag and "
        f"the joined vocabulary): {template!r}"
    )
    # …and the negative control on `_normalize`: two genuinely different sentences must
    # not compare equal after it, or every whole-string comparison here is vacuous.
    assert _normalize("a  b") == _normalize("a\nb")
    assert _normalize("a b") != _normalize("a c")


def test_the_vocabulary_is_the_declared_set():
    """🔴 THE SET **AND ITS ORDER**, BECAUSE THE ORDER IS ON THE WIRE. The refusal joins
    the terms with `|`, so a reorder changes the served bytes."""
    assert _go_vocabulary() == DECLARED, (
        f"internal/write/tagvocab.go tagVocabulary={_go_vocabulary()!r}, want {DECLARED!r}"
    )


def test_the_refusal_sentence_is_the_declared_one():
    """The Go refusal, rendered for one tag and compared WHOLE. `repr("marketing")` is what
    `store.PyRepr` renders for an ASCII tag (`internal/store`'s own tests pin PyRepr)."""
    go_refusal = _go_refusal_template() % (repr("marketing"), "|".join(_go_vocabulary()))
    assert _normalize(go_refusal) == _normalize(DECLARED_REFUSAL), (
        "the GO refusal drifted from the declared sentence.\n"
        f"want: {_normalize(DECLARED_REFUSAL)}\n"
        f"got:  {_normalize(go_refusal)}"
    )


def test_a_reworded_refusal_is_visible_to_the_comparison():
    """The negative control: the whole-string comparison must move on a one-word reword."""
    reworded = DECLARED_REFUSAL.replace("CLOSED", "SEALED")
    assert reworded != DECLARED_REFUSAL
    assert _normalize(reworded) != _normalize(DECLARED_REFUSAL)
