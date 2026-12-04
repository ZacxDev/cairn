"""The nuance-ceiling badge on the index row, pinned against LITERALS.

🔴 THIS FILE USED TO PIN TWO RENDERERS AGAINST EACH OTHER. The retired Python client could not
import `internal/report`, so it carried its own ceiling and badge, and a ceiling that moved on
one side only would not error, drop an entry or change an exit code — it would change ONE badge
on SOME rows, which reads as a stale cache. With one renderer left a cross-renderer comparison
is `x == x`, so the expectations below are the literals a reader of the index sees.

⚠ IT READS THE GO SIDE AS TEXT, so it cannot see a wiring mistake that still produces a
well-formed badge — the emitter moved to a different branch, or compared against the wrong
field. `internal/report`'s own tests (the frozen reader fixture holds entries on both sides of
the boundary) are what render it.
"""

from __future__ import annotations

import re
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
GO_SOURCE = REPO / "internal" / "report" / "text.go"

#: 🔴 SPELLED BY HAND. The ceiling, and the badge an entry over it renders — the whole string.
CEILING = 30
BADGE = "⚠ OVER 30 nuance — prune or split"


# --- reading the GO spelling -------------------------------------------------

_CEILING = re.compile(r"^const NuanceBulletCeiling = (\d+)$", re.MULTILINE)
#: The emitting line, as the Go source actually writes it. It is matched as a WHOLE
#: statement rather than by hunting for the prose: the point of the comparison is the
#: literal fragments AROUND the interpolation, and a looser pattern would match the
#: identical sentence sitting in the doc comment above it.
_BADGE = re.compile(
    r'badges = append\(badges, '
    r'"((?:[^"\\]|\\.)*)"\+strconv\.Itoa\(NuanceBulletCeiling\)\+"((?:[^"\\]|\\.)*)"\)'
)
_PREDICATE = re.compile(r"if entry\.BulletCount (>=?) NuanceBulletCeiling \{")


@pytest.fixture(scope="module")
def go_source() -> str:
    return GO_SOURCE.read_text(encoding="utf-8")


def _go_ceiling(src: str) -> int:
    m = _CEILING.search(src)
    assert m is not None, (
        "no `const NuanceBulletCeiling = <int>` in internal/report/text.go — the Go side of "
        "this pin has moved or been renamed, and a pin that cannot find its operand must "
        "refuse rather than pass"
    )
    return int(m.group(1))


def _go_badge(src: str) -> str:
    """The Go badge, RESOLVED — the two literals with the constant substituted in.

    ⚠ THE SOURCE IS MATCHED AS WRITTEN, NOT WHITESPACE-STRIPPED. A first draft collapsed
    spaces before matching, which silently ate the ones INSIDE the literals (`"⚠ OVER "`
    became `"⚠OVER"`) and would have compared a badge neither renderer emits.
    """
    m = _BADGE.search(src)
    assert m is not None, (
        "could not find the badge's emitting statement in internal/report/text.go. It is "
        "matched as a whole statement on purpose; if gofmt or an edit reshaped it, update "
        "the pattern rather than loosening it to a substring search"
    )
    return m.group(1) + str(_go_ceiling(src)) + m.group(2)


# --- the instrument's own controls -------------------------------------------
#
# 🔴 A REASSURING PASS HERE IS INDISTINGUISHABLE FROM A REGEX THAT MATCHES NOTHING, because
# every assertion below compares two values this file EXTRACTS. So the extractors are
# exercised against a deliberately mutated source first, and the answer has to MOVE.


class TestTheExtractorsAreInstruments:
    def test_it_finds_a_ceiling_at_all(self, go_source: str) -> None:
        assert _go_ceiling(go_source) > 0

    def test_it_finds_the_badge_at_all(self, go_source: str) -> None:
        assert "nuance" in _go_badge(go_source)

    def test_a_mutated_ceiling_moves_the_answer(self, go_source: str) -> None:
        mutated = go_source.replace(
            "const NuanceBulletCeiling = 30", "const NuanceBulletCeiling = 29"
        )
        assert mutated != go_source, "the mutation did not apply — the control is inert"
        assert _go_ceiling(mutated) == 29
        # …and the rendered badge follows it, which is the whole reason the Go side
        # interpolates the constant instead of spelling the number.
        assert "29" in _go_badge(mutated)

    def test_a_mutated_badge_text_moves_the_answer(self, go_source: str) -> None:
        mutated = go_source.replace(" nuance — prune or split", " nuance — SPLIT IT")
        assert mutated != go_source, "the mutation did not apply — the control is inert"
        assert _go_badge(mutated) != _go_badge(go_source)

    def test_a_hardcoded_bar_is_visible_to_the_extractor(self, go_source: str) -> None:
        """🔴 THE FAILURE THE INTERPOLATION RULE EXISTS FOR, as a positive control.

        A Go side that spelled the number instead of interpolating it is exactly the
        silent drift this pin is about — the badge would go on PRINTING a bar the
        predicate no longer uses. The emitting statement then stops matching, and the
        extractor REFUSES rather than quietly comparing a stale literal.
        """
        mutated = go_source.replace(
            '"⚠ OVER "+strconv.Itoa(NuanceBulletCeiling)+" nuance — prune or split"',
            '"⚠ OVER 30 nuance — prune or split"',
        )
        assert mutated != go_source, "the mutation did not apply — the control is inert"
        with pytest.raises(AssertionError):
            _go_badge(mutated)


# --- the pin itself ----------------------------------------------------------


class TestTheBadgeIsPinned:
    def test_the_ceiling_is_the_literal(self, go_source: str) -> None:
        assert _go_ceiling(go_source) == CEILING, (
            "the nuance-bullet ceiling moved. Every index row over it renders the badge, so "
            "this is a visible contract change — move this literal deliberately."
        )

    def test_the_rendered_badge_is_the_whole_string(self, go_source: str) -> None:
        """🔴 THE WHOLE NORMALISED STRING, NOT A KEYWORD: a guard on words is walkable by
        rewording. A cosmetic reword therefore fails this test, and that cost is paid on
        purpose."""
        assert _go_badge(go_source) == BADGE, f"the rendered badge is {_go_badge(go_source)!r}"

    def test_the_predicate_is_STRICTLY_over(self, go_source: str) -> None:
        """`OVER` is a word, and `>=` would make it false at exactly one count."""
        m = _PREDICATE.search(go_source)
        assert m is not None, "no `if entry.BulletCount <op> NuanceBulletCeiling` found"
        assert m.group(1) == ">", (
            "the Go predicate is not strictly greater-than, so an entry AT the ceiling "
            "renders a badge reading `OVER <ceiling>` about itself"
        )
