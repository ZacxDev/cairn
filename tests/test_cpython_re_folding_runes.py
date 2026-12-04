"""The CPython facts `internal/store`'s marker transcriptions depend on, and their frozen fixture.

🔴 SPLIT OUT OF THE RETIRED ORACLE'S SWEEP TEST, NOT WRITTEN FRESH. `tests/test_marker_oracle_sweep.py`
re-derived `internal/store/testdata/marker_oracle_sweep.json`'s verdicts from the Python reader's
live patterns; that reader was retired, so that half went with it and the fixture is FROZEN (see
`internal/store/markersweep_test.go`). One test in that file was never about the reader: it
measures CPython's own `re.IGNORECASE` folding, which the Go transcriptions must keep matching for
as long as the frozen verdicts are CPython's answers — a property of the INTERPRETER, like
`internal/pytext`'s decode fixture, so it outlives the oracle. It is carried over verbatim.
"""
from __future__ import annotations

import hashlib
import re
from pathlib import Path

FIXTURE = Path(__file__).resolve().parents[1] / "internal" / "store" / "testdata" / "marker_oracle_sweep.json"

#: sha256 of the fixture's BYTES, frozen at ec1b756 (the last commit with the Python generator).
#: The Go sweep checks the corpus it assembles against the fixture's own `corpus_sha256`, which a
#: consistent edit of axes AND digest would satisfy; this pins the file itself.
FROZEN_SHA256 = "3fdb2135f3dd48d24fe5993c4cb73feb8040188ddda870e562099e792925660e"


def test_the_marker_sweep_fixture_is_the_frozen_one():
    assert hashlib.sha256(FIXTURE.read_bytes()).hexdigest() == FROZEN_SHA256, (
        "internal/store/testdata/marker_oracle_sweep.json moved. Its verdicts are CPython's, "
        "recorded by a generator that no longer exists; a mismatch in the Go sweep is a "
        "narrowing in the Go transcription, never a reason to re-record the fixture."
    )


def test_the_re_I_folding_runes_are_exactly_the_four_the_code_names():
    """🔴 THE ENUMERATION `internal/store.foldsToASCIILetter` PINS, RE-MEASURED.

    That function hardcodes U+0130, U+0131, U+017F and U+212A as the complete set of
    non-ASCII runes CPython's `re.IGNORECASE` folds into `[A-Za-z0-9_]`. It is a claim
    about the interpreter, not about the repo, so it is measured here rather than
    asserted there — a new Unicode version adding a fifth would otherwise make the Go
    walk silently wider than the oracle again, in exactly the direction that
    manufactures a declaration nobody typed.

    ⚠ Deliberately a FULL sweep of the codepoint space. Testing the four known ones
    proves they still fold and says nothing about a fifth, which is the failure mode.
    """
    klass = re.compile("[A-Za-z0-9_]", re.I)
    found = {c for c in range(0x110000) if c > 127 and klass.fullmatch(chr(c))}
    assert found == {0x0130, 0x0131, 0x017F, 0x212A}, sorted(hex(c) for c in found)

    # The negated form is the other half of the same fact, and it is the one
    # `terminatorColon` reads: `re.I` WIDENS the class, so it NARROWS the negation.
    negated = re.compile(r"[^A-Za-z0-9\n]", re.I)
    excluded = {c for c in (0x0130, 0x0131, 0x017F, 0x212A)
                if negated.fullmatch(chr(c))}
    assert excluded == set(), sorted(hex(c) for c in excluded)

    # 🔴 AND THE TARGET EACH ONE FOLDS ONTO, because a SET is not enough for the
    # sweep's attribution clause. `internal/store/markersweep_test.go`'s `reIFoldsOnto`
    # respells a divergent line the way `re.I` reads it and requires the divergence to
    # vanish; a wrong target there fails CLOSED (the divergence is reported as
    # undeclared) but for a reason no message would explain. Measured, not argued.
    #
    # 🔴 THIS CLAUSE PINS CPYTHON AGAINST A LITERAL *HERE*, AND THAT IS ALL IT DOES. It
    # does NOT read the Go map, and an earlier comment beside `reIFoldsOnto` claiming it
    # "checks this MAP's targets" was the F2 defect of ZacxDev/cairn#109 — a description
    # wider than its implementation, which is worse than no coverage because it stops
    # anyone looking. What covers the Go side is named where the map is; do not restate
    # it here, and do not read this clause as covering both.
    #
    # ⚠ A LIST PER RUNE, NEVER A SINGLE VALUE: a rune folding onto TWO ASCII letters
    # would make `reIFoldsOnto` ambiguous, and a dict comprehension would hide that by
    # keeping whichever came last.
    folds_onto = {
        c: [t for t in "abcdefghijklmnopqrstuvwxyz0123456789_"
            if re.compile(re.escape(t), re.I).fullmatch(chr(c))]
        for c in sorted(found)
    }
    assert folds_onto == {0x0130: ["i"], 0x0131: ["i"],
                          0x017F: ["s"], 0x212A: ["k"]}, folds_onto
