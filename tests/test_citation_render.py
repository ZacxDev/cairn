"""The per-bullet citation token's FORMAT, pinned against a literal, and its one spelling.

🔴 THIS FILE USED TO TEST THE RETIRED PYTHON RENDERER. Everything it asserted about where the
token lands in a rendered body, and that the body keeps every original byte, was about
`lib/subsystem_recall.py`; the Go renderer's equivalents are `internal/report`'s own tests
(`citationtoken_test.go`) and the frozen reader fixture. What survives is the one claim that was
about the GO side all along: the token is `" [cb:<id>]"`, spelled ONCE (`store.CitationToken`),
and the renderer reaches it through that function rather than open-coding it. The Go side is
read as TEXT because this tier has no Go toolchain.
"""
from __future__ import annotations

import re
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
GO_STORE_SOURCE = REPO / "internal" / "store" / "journal.go"
GO_REPORT_SOURCE = REPO / "internal" / "report" / "text.go"

#: The function as the Go source writes it, matched as a complete statement rather than by
#: hunting for `[cb:`, which also appears in doc comments and in `internal/write`'s strip
#: pattern. 🔴 THE LITERAL IS THE CONTRACT: every id ever printed into a report is read back by
#: an agent in this shape, and `internal/write` strips exactly this trailer on the way in.
CITATION_TOKEN_FUNC = re.compile(
    r'^func CitationToken\(id string\) string \{ return " \[cb:" \+ id \+ "\]" \}$', re.M
)


def test_the_token_format_is_the_literal() -> None:
    go = GO_STORE_SOURCE.read_text(encoding="utf-8")
    assert CITATION_TOKEN_FUNC.search(go), (
        "`internal/store.CitationToken` is not the one-line `\" [cb:\" + id + \"]\"` function "
        "this test pins — the printed token format moved, or the function was reshaped; "
        "re-derive the comparison rather than loosening the pattern"
    )
    # The POSITIVE CONTROL on that pattern: it must be able to MISS. A hand-written regex over
    # SOURCE TEXT is the one class here where a wrong pattern reports a confident PASS.
    assert not re.search(
        r'^func CitationToken\(id string\) string \{ return " \[cb\]" \+ id \+ "\]" \}$',
        go,
        re.M,
    )
    # " [cb:" + 8 hex + "]" is 14 bytes; every cost claim in this tree says 14.
    assert len(" [cb:" + "deadbeef" + "]") == 14


def test_the_renderer_reaches_the_format_through_ONE_function() -> None:
    """An open-coded `" [cb:"` in `internal/report` would satisfy every byte comparison while
    leaving two spellings of the format to drift."""
    report_go = GO_REPORT_SOURCE.read_text(encoding="utf-8")
    assert "store.CitationToken(id)" in report_go, (
        "`internal/report`'s emission site no longer calls `store.CitationToken`"
    )
    code = "\n".join(
        line for line in report_go.splitlines() if not line.lstrip().startswith("//")
    )
    assert '" [cb:"' not in code, (
        "`internal/report` open-codes the token format; it must go through "
        "`store.CitationToken` so there is one spelling"
    )
