"""The conformance suite is code, so it is tested like code.

🔴 WHAT THIS FILE IS FOR, STATED UP FRONT BECAUSE IT IS EASY TO CONFUSE WITH THE
SUITE ITSELF. `tests/conformance/` measures the SERVER. This file measures the
MEASURING INSTRUMENT, and the claims it makes about it are:

  * EVERY GUARD IN THE SUITE IS REACHABLE AND FAILS WITH ITS OWN MESSAGE. Each
    `TestCorpusGuards` case breaks one thing on purpose and asserts on the
    sentence THAT guard raises, never merely that something raised — a test
    satisfied by any exception is green when a neighbour's error arrives first.
  * THE FROZEN CORPUS CANNOT MOVE. The goldens recorded from the retired Python
    oracle are a fixed corpus (`tests/conformance/README.md`); `TestTheFrozenCorpus`
    proves the check refuses an edited, added or deleted one, and that `record`
    refuses to overwrite any golden.

⚠ WHAT THIS FILE NO LONGER DOES, AND WHERE IT WENT. Until the oracle was retired,
this file booted it to put a deliberately wrong server behind the suite (a negative
control) and an unmutated copy beside it (the positive one). This tier has no Go
toolchain, so it cannot boot the server that replaced it; the end-to-end controls
are the `go` CI job's: `run_go.sh` against the real server (the positive control,
with its PASS floor) and against a corpus with one golden deliberately broken (the
negative control, which must report exactly that case as FAIL).

⚠ WHICH OF THESE ARE INVARIANT GUARDS, labelled rather than counted as
regression coverage: `TestTheCorpusIsWellFormed`.
`TestTheFramingClaim::test_it_is_NOT_asserted_where_it_could_not_fail` is
regression coverage, for a VACUOUS guard in an earlier version of this suite.
Everything under `TestCorpusGuards`, `TestNormalizations` and `TestTheFrozenCorpus`
was watched to fail: each was run against the broken input before its assertion
was written.
"""

from __future__ import annotations

import json
import os
import re
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent))

from conformance import cases as cases_mod  # noqa: E402
from conformance import fixture, suite, wire  # noqa: E402

ROOT = Path(__file__).resolve().parents[1]
GOLDEN = ROOT / "tests" / "conformance" / "golden"

# 🔴 SPELLED OUT BY HAND, NEVER IMPORTED FROM THE THING UNDER TEST. These are the
# routes `cmd/cairn-server` declares today (`api.DeclaredRoutes()`). This tier has no
# Go toolchain to ask the binary, so the set the corpus addresses is checked against
# this literal here, and against the binary itself by `run_go.sh` and by
# `internal/api`'s `TestTheRouteLedgerMatchesTheConformanceCorpus`.
EXPECTED_ROUTES = {
    "GET recall", "HEAD recall",
    "GET search", "HEAD search",
    "GET snapshot", "HEAD snapshot",
    "GET sessions", "HEAD sessions",
    "GET arcs", "HEAD arcs",
    "GET arc", "HEAD arc",
    "GET sources", "HEAD sources",
    "GET whoami", "HEAD whoami",
    "GET memberships", "HEAD memberships",
    "POST entry",
    "PUT entry",
    "PUT arc",
}


@pytest.fixture(scope="module")
def corpus() -> cases_mod.Corpus:
    return cases_mod.load_corpus()


def _corpus_from(raw: dict, tmp_path: Path, **kwargs) -> cases_mod.Corpus:
    path = tmp_path / "requests.json"
    path.write_text(json.dumps(raw), encoding="utf-8")
    return cases_mod.load_corpus(path)


def _raw_corpus() -> dict:
    return json.loads(cases_mod.REQUESTS_PATH.read_text(encoding="utf-8"))


def _fake_binary(tmp_path: Path, stdout: str, rc: int = 0) -> Path:
    """An executable standing in for `cairn-server -routes`: prints `stdout`, exits `rc`."""
    path = tmp_path / "fake-cairn-server"
    path.write_text(
        "#!/bin/sh\n"
        f"[ \"$1\" = -routes ] || exit 64\n"
        f"printf '%b' {json.dumps(stdout)}\n"
        f"exit {rc}\n",
        encoding="utf-8",
    )
    path.chmod(0o755)
    return path


def _records_answering(corpus: cases_mod.Corpus, status: int) -> dict:
    """A record per case, all IDENTICAL apart from the id, answering `status`.

    Identical on purpose: it makes every between-responses comparison SUCCEED, so a
    failure from `check_scope_pairs` or `check_head_pairs` over these records can only
    come from the guard under test and not from the comparison the guard sits in front of.
    """
    return {
        case.id: {
            "case": case.id,
            "status": status,
            "reason": "synthetic",
            "headers": [],
            "body": {
                "kind": "text_lines",
                "text_lines": ["same"],
                "sha256": "x",
                "bytes": 4,
            },
        }
        for case in corpus.cases
    }


# ---------------------------------------------------------------------------


class TestTheCorpusIsWellFormed:
    """INVARIANT GUARDS: properties the declared list holds today."""

    def test_it_loads(self, corpus):
        assert len(corpus.cases) > 50
        assert corpus.uniform_401
        assert corpus.scope_pairs

    def test_every_declared_route_is_addressed_by_a_row(self, corpus):
        assert cases_mod.addressed_routes(corpus) == EXPECTED_ROUTES

    def test_every_case_has_a_golden_and_every_golden_has_a_case(self, corpus):
        declared = {c.id for c in corpus.cases}
        on_disk = {p.stem for p in GOLDEN.glob("*.json")}
        assert declared == on_disk

    def test_every_golden_is_internally_consistent(self, corpus):
        for case in corpus.cases:
            wire.read_golden(GOLDEN, case.id)

    def test_no_golden_carries_a_date_that_is_not_the_placeholder_or_the_year_2000(
        self, corpus
    ):
        """🔴 AGENTS.md: a fixture that needs a date uses an obviously-synthetic
        year-2000 one. A golden holding today's date would be a golden that goes
        stale at midnight — and the append case proves the point, since its
        rendered line is exactly where a live date would land."""
        offenders = []
        for case in corpus.cases:
            text = wire.golden_path(GOLDEN, case.id).read_text(encoding="utf-8")
            for match in wire._ISO_DATE.finditer(text):
                if not match.group(0).startswith("2000-"):
                    offenders.append(f"{case.id}: {match.group(0)}")
        assert offenders == []


class TestCorpusGuards:
    """Each guard, broken on purpose, asserting on ITS OWN message."""

    def test_a_duplicate_case_id_is_refused(self, tmp_path):
        raw = _raw_corpus()
        raw["cases"].append(dict(raw["cases"][0]))
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "duplicate case id" in str(exc.value)
        assert "overwrite" in str(exc.value)

    def test_a_read_after_a_write_is_refused(self, tmp_path):
        raw = _raw_corpus()
        # Move a `read` row to the end, after every `write` row.
        reads = [c for c in raw["cases"] if c["phase"] == "read"]
        raw["cases"] = [c for c in raw["cases"] if c is not reads[-1]] + [reads[-1]]
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "is a read at position" in str(exc.value)
        assert "entry-files" in str(exc.value)

    def test_a_route_the_list_does_not_address_is_refused(self, corpus):
        """The new-route blind spot. A route the server grows and the list does
        not name must fail LOUDLY, or the suite silently stops covering it."""
        with pytest.raises(cases_mod.CorpusError) as exc:
            cases_mod.validate_corpus(
                corpus, routes=EXPECTED_ROUTES | {"GET grants"}
            )
        assert "declares routes this request list never addresses" in str(exc.value)
        assert "GET grants" in str(exc.value)

    def test_a_route_the_server_no_longer_declares_is_refused(self, corpus):
        with pytest.raises(cases_mod.CorpusError) as exc:
            cases_mod.validate_corpus(corpus, routes=EXPECTED_ROUTES - {"GET search"})
        assert "addresses routes the server no longer declares" in str(exc.value)
        assert "GET search" in str(exc.value)

    def test_a_negative_route_row_that_names_a_real_route_is_refused(self, corpus):
        """`negative_route` excludes a row from the coverage ledger, so a row
        marked for a route that DOES exist would hide that route behind
        something that looks deliberate."""
        with pytest.raises(cases_mod.CorpusError) as exc:
            cases_mod.validate_corpus(
                corpus, routes=EXPECTED_ROUTES | {"GET raw_dump"}
            )
        assert "is marked negative_route" in str(exc.value)
        assert "GET raw_dump" in str(exc.value)

    def test_a_scope_pair_across_two_principals_is_refused(self, tmp_path):
        raw = _raw_corpus()
        raw["relations"]["refused_equals_absent"][0]["absent"] = "recall-empty-scope"
        raw["relations"]["refused_equals_absent"][0]["absent_scope"] = "hollow-set"
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "different principals" in str(exc.value)

    def test_a_pair_whose_scope_is_not_in_its_target_is_refused(self, tmp_path):
        raw = _raw_corpus()
        raw["relations"]["refused_equals_absent"][0]["refused_scope"] = "not-there"
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "does not appear in" in str(exc.value)

    def test_a_row_with_no_stated_reason_is_refused(self, tmp_path):
        raw = _raw_corpus()
        raw["cases"][0]["why"] = "   "
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "states why it is here" in str(exc.value)

    def test_the_route_ledger_refuses_a_binary_that_declares_nothing(self, tmp_path):
        """🔴 THE LEDGER'S OWN POSITIVE CONTROL. A discovery function that finds
        nothing reports FULL COVERAGE over an empty set — the reassuring zero.
        It must refuse instead. A stand-in executable prints no routes."""
        binary = _fake_binary(tmp_path, "")
        with pytest.raises(cases_mod.CorpusError) as exc:
            cases_mod.declared_routes(binary)
        assert "printed no routes" in str(exc.value)

    def test_the_route_ledger_reads_what_the_binary_prints(self, tmp_path):
        """…and the matching NEGATIVE control: it reads the lines that are there,
        so a green above is not `it never parses`."""
        binary = _fake_binary(tmp_path, "GET alpha\nHEAD alpha\nPOST beta\n")
        assert cases_mod.declared_routes(binary) == {"GET alpha", "HEAD alpha", "POST beta"}

    def test_the_route_ledger_refuses_a_binary_that_fails(self, tmp_path):
        binary = _fake_binary(tmp_path, "GET alpha\n", rc=78)
        with pytest.raises(cases_mod.CorpusError) as exc:
            cases_mod.declared_routes(binary)
        assert "exited 78" in str(exc.value)

    def test_a_row_carrying_an_unknown_key_is_refused(self, tmp_path):
        """A retired or misspelt mark must not linger reading as live: an unread key
        changes nothing while looking like it does."""
        raw = _raw_corpus()
        raw["cases"][0]["a_retired_mark"] = True
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "which this loader does not read" in str(exc.value)


class TestTheOracleSpecificMark:
    """🔴 THE ONE MECHANISM THAT IS ALLOWED TO SKIP A CASE, AND EVERY GUARD ON IT.

    A row marked `oracle_only` holds a FROZEN golden recording an answer that was
    `http.server`'s or CPython's own shape rather than a contract the Go server honours —
    an HTTP/0.9 response with no status line, a request line the framework rejects before
    a handler exists, a body quoting the `json` module's diagnostic. The oracle that could
    answer it is retired, so it is SKIPPED on every run, by id and with its reason.

    ⚠ IT IS THE LAST RESORT AND NOT THE FIRST. A response differing in ONE FIELD
    belongs in `wire.NORMALIZATIONS`, which keeps every other byte pinned; this mark
    stops the whole case being compared, so the guards below exist to make sure it
    cannot be used quietly.
    """

    def test_skipped_on_is_exactly_the_marked_set(self, corpus):
        assert suite.skipped_on(corpus) == {c.id for c in corpus.cases if c.oracle_only}

    def test_NO_shipped_row_carries_the_mark(self, corpus):
        """An INVARIANT GUARD on today's set, spelled by hand: EMPTY. The four rows that
        carried it (`raw-malformed-request-line`, `raw-malformed-absolute-target`,
        `post-bullets-not-json`, `post-bullets-deeply-nested-json`) were compared on no
        run and skipped on every one, so they were deleted with their frozen goldens
        (#327 audit, D1). The mechanism stays, with its guards below, so a future
        frozen record is still explicit — but a new row's golden is recorded FROM the
        Go server and cannot differ from it, so nothing should need it."""
        marked = {c.id for c in corpus.cases if c.oracle_only}
        assert marked == set()
        for case in corpus.cases:
            assert case.oracle_only == bool(case.oracle_only_why.strip())

    def test_a_mark_with_no_reason_is_refused(self, tmp_path):
        raw = _raw_corpus()
        for row in raw["cases"]:
            if row["id"] == "health-unauthenticated":
                row["oracle_only"] = True
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "states no reason" in str(exc.value)

    def test_a_reason_with_no_mark_is_refused(self, tmp_path):
        """The other direction: a reason on an unmarked row describes nothing, and
        the row IS compared against every implementation — so the prose would read
        as a licence that is not in force."""
        raw = _raw_corpus()
        for row in raw["cases"]:
            if row["id"] == "health-unauthenticated":
                row["oracle_only_why"] = "because reasons"
        with pytest.raises(cases_mod.CorpusError) as exc:
            _corpus_from(raw, tmp_path)
        assert "is not marked oracle_only" in str(exc.value)

    def test_a_relation_whose_every_member_is_skipped_FAILS(self, tmp_path):
        """🔴 THE ANTI-VACUITY GUARD ON THE MECHANISM. A relation left with no members
        asserts nothing at all, and reporting that as a pass is exactly the reassuring
        zero the rest of this suite is built to refuse."""
        raw = _raw_corpus()
        members = set(raw["relations"]["uniform_401"])
        for row in raw["cases"]:
            if row["id"] in members:
                row["oracle_only"] = True
                row["oracle_only_why"] = (
                    "a synthetic mark, used only to prove the relation refuses to "
                    "report a pass over an empty member set"
                )
        corpus = _corpus_from(raw, tmp_path)
        outcome = suite.Outcome()
        suite.check_uniform_401(corpus, {}, outcome, skipped=members)
        assert any("asserts nothing at all" in f for f in outcome.failures)

    def test_a_relation_between_two_FAILING_answers_says_so(self, tmp_path):
        """🔴 A RELATION BETWEEN TWO RESPONSES THAT BOTH FAILED THEIR OWN GOLDEN STILL
        PASSES, AND THE LINE HAS TO SAY SO. The claim is "these two answers are the
        SAME", which is true of two answers that are identically WRONG — so the verdict
        is not a defect, but a reader seeing `PASS relation refused-equals-absent
        recall` next to a failing `recall-refused-scope` would reasonably conclude the
        refusal path is correct. MEASURED on the Go port at P1a: both report relations
        passed while all four members answered `501 not-implemented`, because a
        not-implemented answer is beautifully uniform."""
        corpus = cases_mod.load_corpus()
        pair = corpus.scope_pairs[0]
        identical = {
            "case": "x",
            "status": 200,
            "reason": "OK",
            "headers": [],
            "body": {"kind": "text_lines", "text_lines": ["same"], "sha256": "x", "bytes": 4},
        }
        # Every pair needs a record, because the checker walks all of them — a
        # partial map would fail on a missing key instead of on the claim.
        records = {}
        for other in corpus.scope_pairs:
            records[other.refused] = dict(identical)
            records[other.absent] = dict(identical)

        clean = suite.Outcome()
        suite.check_scope_pairs(corpus, records, clean, skipped=set(), failed=set())
        assert any(
            ln == f"PASS relation refused-equals-absent {pair.name}" for ln in clean.lines
        ), clean.lines

        caveated = suite.Outcome()
        suite.check_scope_pairs(
            corpus, records, caveated,
            skipped=set(), failed={pair.refused, pair.absent},
        )
        assert any(
            ln.startswith(f"PASS relation refused-equals-absent {pair.name} (")
            and "both members failed their own golden" in ln
            for ln in caveated.lines
        ), caveated.lines


class TestARelationCannotBeSatisfiedByTwoSERVERERRORS:
    """🔴 THE CAVEAT ABOVE ANNOTATES A PASS; IT DOES NOT WITHHOLD ONE — so the two report
    relations really did report a property over four members that all answered
    `501 not-implemented`. A prose caveat on a green line is a comment competing with a
    verdict, and the deterministic fix beats the prose one: a relation now REFUSES to
    vouch for a set in which no member gave a real answer.

    Both directions are measured here, and the negative control comes first: a guard that
    has not been watched to go red is not known to be wired to anything.
    """

    @pytest.mark.parametrize("status", [500, 501, 503])
    def test_a_scope_pair_of_two_5xx_answers_is_a_FAILURE(self, corpus, status):
        outcome = suite.Outcome()
        suite.check_scope_pairs(
            corpus, _records_answering(corpus, status), outcome,
            skipped=set(), failed=set(),
        )
        # EVERY pair, not merely one: the mechanism is the status, so a guard that fired
        # on the first pair and not the rest would be a guard at one call site.
        assert len(outcome.failures) == len(corpus.scope_pairs), outcome.failures
        assert all("no member that gave a real answer" in f for f in outcome.failures)
        assert all(str(status) in f for f in outcome.failures)
        assert not any(ln.startswith("PASS relation refused-equals-absent") for ln in outcome.lines)

    @pytest.mark.parametrize("status", [500, 501, 503])
    def test_a_head_pair_of_two_5xx_answers_is_a_FAILURE(self, corpus, status):
        outcome = suite.Outcome()
        # 🔴 THE LENGTHS AGREE, which is what makes this the right control: the OLD claim
        # is satisfied and the relation must refuse anyway. Feeding mismatched lengths
        # would go red for the other reason and prove nothing about this guard.
        outcome.raw_lengths = {
            case.id: 41 for case in corpus.cases
        }
        suite.check_head_pairs(
            corpus, _records_answering(corpus, status), outcome,
            skipped=set(), failed=set(),
        )
        assert len(outcome.failures) == len(corpus.head_pairs), outcome.failures
        assert all("no member that gave a real answer" in f for f in outcome.failures)
        assert not any(ln.startswith("PASS relation head-matches-get") for ln in outcome.lines)

    def test_ONE_real_answer_is_enough_and_a_4xx_counts_as_one(self, corpus):
        """🔴 THE POSITIVE CONTROL, AND THE BOUNDARY IS 500 RATHER THAN 400 ON PURPOSE.
        A 4xx refusal IS an answer — the uniformity of this server's refusals is itself
        part of the contract — so a pair of 404s must still be compared. Only a 5xx says
        "the server did not answer the question", and only then is comparing two of them
        free.
        """
        for status in (200, 404, 428):
            outcome = suite.Outcome()
            suite.check_scope_pairs(
                corpus, _records_answering(corpus, status), outcome,
                skipped=set(), failed=set(),
            )
            assert outcome.failures == [], (status, outcome.failures)
            assert any(
                ln.startswith("PASS relation refused-equals-absent") for ln in outcome.lines
            ), (status, outcome.lines)

    def test_a_MIXED_pair_is_compared_rather_than_refused(self, corpus):
        """One real answer is the bar, so a 503 beside a 200 is still measured — and it
        FAILS, on the comparison, because a 503 and a 200 are not the same answer. That is
        the shape that must not be swallowed by the new guard: a refused scope answering
        503 while an absent one answers 200 is the enumeration API the relation exists to
        catch."""
        records = _records_answering(corpus, 200)
        pair = corpus.scope_pairs[0]
        records[pair.refused] = {**records[pair.refused], "status": 503, "reason": "x"}
        outcome = suite.Outcome()
        suite.check_scope_pairs(
            corpus, records, outcome, skipped=set(), failed=set(),
        )
        assert len(outcome.failures) == 1, outcome.failures
        assert "distinguishable from an" in outcome.failures[0]
        assert "no member that gave a real answer" not in outcome.failures[0]


class TestNormalizations:
    def test_the_bullet_date_normalization_maps_two_different_dates_together(self):
        """🔴 A TWO-POINT MEASUREMENT ON THE DIMENSION THAT MOVES. The generator
        ran at one clock instant, so the run itself cannot show that a golden
        recorded tomorrow would match one recorded today. Feeding the rule two
        different dates is what measures it."""
        def answer(date: str) -> wire.Response:
            return wire.Response(
                status=200,
                reason="OK",
                headers=(),
                body=f"- {date}: a bullet [cairn: who/what]\n".encode(),
            )

        first, fired = wire.apply_normalizations(answer("2026-09-14"), ["bullet-date"])
        second, _ = wire.apply_normalizations(answer("2031-02-28"), ["bullet-date"])
        assert "bullet-date" in fired
        assert first.body == second.body
        assert wire.TODAY_PLACEHOLDER.encode() in first.body
        # And it does NOT eat the rest of the line.
        assert b"[cairn: who/what]" in first.body

    def test_the_bullet_date_normalization_touches_only_the_leading_date(self):
        resp = wire.Response(
            status=200, reason="OK", headers=(),
            body=b"- 2026-09-14: see also 2026-09-15 and 2000-01-02\n",
        )
        out, _ = wire.apply_normalizations(resp, ["bullet-date"])
        assert out.body == (
            f"- {wire.TODAY_PLACEHOLDER}: see also 2026-09-15 and 2000-01-02\n"
        ).encode()

    def test_the_etag_mask_refuses_a_value_of_the_wrong_shape(self):
        """A normalization that masks a value it cannot pin must not mask one
        that is WRONG — otherwise it launders a malformed ETag into a pass."""
        resp = wire.Response(
            status=200, reason="OK", headers=(("ETag", '"not-a-digest"'),), body=b""
        )
        with pytest.raises(wire.WireError) as exc:
            wire.apply_normalizations(resp, ["append-etag"])
        assert "not the documented shape" in str(exc.value)

    def test_an_unknown_normalization_name_is_refused(self):
        resp = wire.Response(status=200, reason="OK", headers=(), body=b"")
        with pytest.raises(wire.WireError) as exc:
            wire.apply_normalizations(resp, ["ignore-everything"])
        assert "unknown normalization" in str(exc.value)

    def test_a_declared_normalization_that_matched_nothing_is_reported(self, corpus):
        """🔴 THE ANTI-WIDENING GUARD. A row that keeps a normalization it no
        longer needs stops comparing that field, invisibly."""
        case = corpus.by_id("health-unauthenticated")
        widened = type(case)(**{**case.__dict__, "normalize": ("bullet-date",)})
        answers = {widened.id: (wire.Response(200, "OK", (), b"ok\n"), set())}
        fake = type(corpus)(
            cases=(widened,), uniform_401=corpus.uniform_401,
            scope_pairs=corpus.scope_pairs,
        )
        problems = suite.check_declared_normalizations(fake, answers)
        assert len(problems) == 1
        assert "matched\nNOTHING" in problems[0] or "matched NOTHING" in problems[0]

    def test_every_declared_normalization_states_a_reason(self):
        for rule in wire.NORMALIZATIONS:
            assert len(rule.reason) > 40, rule.name
            assert rule.field

    def test_the_duplicate_append_golden_keeps_its_year_2000_date(self):
        """The mirror image of the date normalization: the `duplicate` verdict
        echoes a line ALREADY ON DISK, so its date is fixture data and stays
        pinned. A blanket date rule would have erased it."""
        rec = wire.read_golden(GOLDEN, "post-bullets-duplicate")
        body = "\n".join(rec["body"]["text_lines"])
        assert body.startswith("- 2000-01-02: ")
        assert wire.TODAY_PLACEHOLDER not in body


class TestTheFramingClaim:
    """`Content-Length` is checked against the bytes received, not a golden.

    That is what lets `report-content-length` drop a header whose VALUE is
    host-dependent without dropping the claim — so the check has to be shown to
    fail, or the normalization really is a widening.
    """

    def test_a_mismatched_content_length_is_caught(self, corpus):
        outcome = suite.Outcome()
        resp = wire.Response(
            status=200, reason="OK",
            headers=(("Content-Length", "99"),),
            body=b"these bytes are not 99",
        )
        suite._framing(corpus.by_id("raw-recall-read-to-eof"), resp, outcome)
        assert outcome.failures
        assert "smuggling primitive" in outcome.failures[0]

    def test_a_matching_content_length_passes_and_is_counted(self, corpus):
        outcome = suite.Outcome()
        body = b"exactly this long\n"
        resp = wire.Response(
            status=200, reason="OK",
            headers=(("Content-Length", str(len(body))),), body=body,
        )
        got = suite._framing(corpus.by_id("raw-recall-read-to-eof"), resp, outcome)
        assert outcome.failures == []
        assert outcome.assertions == 1
        assert got == len(body)

    def test_it_is_NOT_asserted_where_it_could_not_fail(self, corpus):
        """🔴 THE VACUOUS-ASSERTION GUARD, and it pins a measured fact rather than
        a preference. `http.client` reads exactly `Content-Length` bytes, so for a
        case issued through it the comparison asks the client whether it agrees
        with itself. Counting it would inflate the assertion total with 97 checks
        that cannot fail."""
        outcome = suite.Outcome()
        resp = wire.Response(
            status=200, reason="OK",
            headers=(("Content-Length", "99"),), body=b"nowhere near 99 bytes",
        )
        got = suite._framing(corpus.by_id("recall-authorized"), resp, outcome)
        assert outcome.failures == []
        assert outcome.assertions == 0
        assert got == 99

    def test_a_head_with_a_shorter_length_than_its_get_is_caught(self, corpus):
        outcome = suite.Outcome()
        outcome.raw_lengths = {
            "recall-authorized-head": 10,
            "recall-authorized": 3386,
            "search-authorized-head": 7,
            "search-authorized": 7,
            "sessions-authorized-head": 13,
            "sessions-authorized": 13,
            "arcs-authorized-head": 17,
            "arcs-authorized": 17,
            "arc-authorized-head": 19,
            "arc-authorized": 19,
            "sources-authorized-head": 23,
            "sources-authorized": 23,
            "whoami-authorized-head": 29,
            "whoami-authorized": 29,
            "memberships-authorized-head": 31,
            "memberships-authorized": 31,
            "arcs-json-declared-elsewhere-head": 37,
            "arcs-json-declared-elsewhere": 37,
        }
        suite.check_head_pairs(corpus, _records_answering(corpus, 200), outcome)
        assert len(outcome.failures) == 1
        assert "understates the length" in outcome.failures[0]
        assert [ln for ln in outcome.lines if ln.startswith("FAIL relation head")]


class TestGoldenIntegrity:
    def test_a_hand_edited_golden_is_refused(self, tmp_path):
        """🔴 FIXTURES ARE GENERATED, NEVER HAND-WRITTEN. An edited body no
        longer hashes to its recorded digest, and the runner says so instead of
        asserting what somebody believed."""
        rec = json.loads(
            wire.golden_path(GOLDEN, "health-unauthenticated").read_text("utf-8")
        )
        rec["body"]["text_lines"] = ["not ok", ""]
        wire.golden_path(tmp_path, "health-unauthenticated").write_text(
            wire.dumps(rec), encoding="utf-8"
        )
        with pytest.raises(wire.WireError) as exc:
            wire.read_golden(tmp_path, "health-unauthenticated")
        assert "INTERNALLY INCONSISTENT" in str(exc.value)
        assert "generated, never hand-written" in str(exc.value)

    def test_a_missing_golden_names_the_record_command(self, tmp_path):
        with pytest.raises(wire.WireError) as exc:
            wire.read_golden(tmp_path, "health-unauthenticated")
        assert "run_go.sh record health-unauthenticated" in str(exc.value)


class TestTheLeakGuard:
    def test_it_finds_a_planted_machine_id(self):
        secrets = suite._host_secrets()
        assert secrets, "this host offers no identifying string to guard against"
        planted = f"  host: conformance-oracle-{secrets[-1]}  (per-host cache)"
        assert suite.check_no_host_leak(planted, "a golden")

    def test_it_passes_clean_text(self):
        assert suite.check_no_host_leak("  host: <HOST-IDENTITY>  (x)", "a golden") == []

    def test_no_committed_golden_carries_this_machine(self, corpus):
        problems = []
        for case in corpus.cases:
            text = wire.golden_path(GOLDEN, case.id).read_text(encoding="utf-8")
            problems += suite.check_no_host_leak(text, case.id)
        assert problems == []


class TestTheWorldIsBuiltFromItsDeclaration:
    def test_mtimes_are_set_from_the_declaration(self, tmp_path):
        """🔴 THE ONE THING GIT CANNOT STORE. The snapshot contract depends on
        entry mtimes to sub-second precision, so a build that forgot to set them
        would produce a store whose order is whatever order the loop ran in."""
        world = fixture.load_world()
        root = fixture.build_store(tmp_path / "store", world)
        for entry in world["entries"]:
            declared = entry["mtime"]
            actual = (root / entry["path"]).stat().st_mtime
            assert abs(actual - declared) < 1e-6, entry["path"]

    def test_two_entries_share_a_whole_second_and_differ_in_the_fraction(self):
        """The fixture shape that a normalized tar destroys. If this ever stops
        holding, the snapshot ordering assertion loses the only input it can be
        wrong about."""
        world = fixture.load_world()
        mtimes = [e["mtime"] for e in world["entries"]]
        same_second = [m for m in mtimes if int(m) == int(mtimes[0])]
        assert len(same_second) >= 2
        assert len(set(same_second)) == len(same_second)

    def test_the_token_file_round_trips_every_declared_principal(self, tmp_path):
        world = fixture.load_world()
        tokens = fixture.mint_tokens(world)
        path = fixture.write_token_file(tmp_path / "tokens", tokens, world)
        found = fixture.principals_from_token_file(path, world)
        assert set(found) == {p["name"] for p in world["principals"]}
        assert found["legacy"].identity is None
        assert found["narrow-reader"].scopes == ("beta-notes",)

    def test_a_token_file_missing_a_principal_is_refused(self, tmp_path):
        """A run that silently sends no credential would record a corpus of 401s
        as if it were the contract."""
        path = tmp_path / "tokens"
        path.write_text("a" * 50 + " wide-reader alpha-notes\n", encoding="utf-8")
        with pytest.raises(fixture.FixtureError) as exc:
            fixture.principals_from_token_file(path)
        assert "not configured for this corpus" in str(exc.value)

    def test_no_declared_token_is_a_literal(self):
        """🔴 A REAL-LOOKING CREDENTIAL IS A FINDING IN A PUBLIC REPO whether or
        not it ever authenticated anything. The world declares principals, never
        tokens; the tokens are minted per run."""
        world = fixture.load_world()
        for spec in world["principals"]:
            assert "token" not in spec, spec["name"]
        # Nothing in the declaration is long enough to BE a credential: the
        # server's floor is 43 characters of `[A-Za-z0-9_-]`.
        text = (ROOT / "tests" / "conformance" / "world.json").read_text("utf-8")
        assert re.search(r"[A-Za-z0-9_-]{43,}", text) is None
        first = fixture.mint_tokens()
        second = fixture.mint_tokens()
        assert set(first.values()) & set(second.values()) == set()
        assert all(len(t) >= 43 for t in first.values())


# ---------------------------------------------------------------------------
# The frozen corpus, and the goldens recorded from the Go server.
# ---------------------------------------------------------------------------


#: 🔴 THE ROWS WHOSE GOLDENS WERE RECORDED FROM THE GO SERVER, SPELLED BY HAND — never
#: derived from the goldens under test, so a golden that lost (or gained) its stamp moves
#: the assertion that reads this. They are the routes added after the oracle stopped
#: being extended (sessions, the arc registry, code sources, whoami). A new row's golden
#: is recorded with `run_go.sh record` and moves this set in its commit.
GO_RECORDED_IDS = (
    "sessions-authorized", "sessions-authorized-head", "sessions-legacy-token",
    "sessions-refused-scope", "sessions-absent-scope", "sessions-empty-scope",
    "sessions-unreadable-scope", "sessions-unauthenticated", "sessions-arity-too-long",
    "arcs-authorized", "arcs-authorized-head", "arcs-declared-elsewhere", "arcs-hidden-home",
    "arcs-legacy-token", "arcs-refused-scope", "arcs-absent-scope", "arcs-no-arc",
    "arcs-unauthenticated",
    "sources-authorized", "sources-authorized-head", "sources-undeclared",
    "sources-refused-scope", "sources-absent-scope", "sources-unauthenticated",
    "whoami-authorized", "whoami-authorized-head", "whoami-narrow-reader",
    "whoami-legacy-token", "whoami-unauthenticated",
    "arcs-check-all-scopes", "arcs-check-scoped",
    "arcs-check-refused-scope", "arcs-check-absent-scope",
    "arc-authorized", "arc-authorized-head", "arc-unregistered-slug",
    "arc-refused-home", "arc-absent-home", "arc-unauthenticated", "arc-arity-too-short",
    "put-arc-registered", "put-arc-unchanged", "put-arc-malformed", "put-arc-refused-declared",
    "put-arc-refused-home", "put-arc-absent-home", "put-arc-legacy", "put-arc-unauthenticated",
    "memberships-authorized", "memberships-authorized-head", "memberships-narrow-member",
    "memberships-refused-session", "memberships-absent-session", "memberships-missing-session",
    "memberships-bad-session", "memberships-path-form", "memberships-unauthenticated",
    "arcs-json-declared-elsewhere", "arcs-json-declared-elsewhere-head", "arcs-json-hidden-home",
    "arcs-json-refused-scope", "arcs-json-absent-scope", "arcs-json-bad-format", "arcs-json-with-check",
)


class TestTheFrozenCorpus:
    """🔴 THE GOLDENS RECORDED FROM THE RETIRED ORACLE ARE A FIXED CORPUS.

    Nothing can re-record one: the reference server is deleted, and re-recording from the
    Go server would certify Go against itself. So the unstamped set is pinned by count
    and content, a stamp may name only `cmd/cairn-server`, and `record` refuses to
    overwrite anything."""

    def test_the_committed_corpus_is_the_frozen_one(self):
        assert suite.check_frozen_corpus(GOLDEN) == []
        assert suite.frozen_corpus_digest(GOLDEN) == (
            suite.FROZEN_ORACLE_GOLDENS, suite.FROZEN_ORACLE_DIGEST
        )

    def test_the_frozen_count_is_the_literal_124(self):
        """The constant spelled by hand once more, so an edit to it is a visible diff
        here as well as in `suite.py`."""
        assert suite.FROZEN_ORACLE_GOLDENS == 124

    def test_exactly_the_go_recorded_rows_are_stamped(self, corpus):
        stamped = []
        for case in corpus.cases:
            golden = wire.read_golden(GOLDEN, case.id)
            assert suite.check_golden_provenance(case, golden) is None, case.id
            if "recorded_from" in golden:
                assert golden["recorded_from"] == "cmd/cairn-server", case.id
                stamped.append(case.id)
        assert sorted(stamped) == sorted(GO_RECORDED_IDS)
        assert len(corpus.cases) == len(GO_RECORDED_IDS) + suite.FROZEN_ORACLE_GOLDENS

    def _copy(self, tmp_path: Path) -> Path:
        dest = tmp_path / "golden"
        dest.mkdir()
        for path in GOLDEN.glob("*.json"):
            (dest / path.name).write_bytes(path.read_bytes())
        return dest

    def test_RED_an_edited_frozen_golden_is_refused(self, tmp_path):
        golden = self._copy(tmp_path)
        path = golden / "recall-authorized.json"
        path.write_text(path.read_text("utf-8").replace('"status"', '"status" ', 1), "utf-8")
        problems = suite.check_frozen_corpus(golden)
        assert len(problems) == 1 and "one of them was edited" in problems[0]

    def test_RED_a_deleted_frozen_golden_is_refused(self, tmp_path):
        golden = self._copy(tmp_path)
        (golden / "recall-authorized.json").unlink()
        problems = suite.check_frozen_corpus(golden)
        assert len(problems) == 1 and "123 unstamped golden(s)" in problems[0]

    def test_RED_a_NEW_unstamped_golden_is_refused(self, tmp_path):
        """A golden added without a stamp would claim the reference implementation
        recorded it — which nothing can do any more."""
        golden = self._copy(tmp_path)
        rec = json.loads((golden / "sessions-authorized.json").read_text("utf-8"))
        del rec["recorded_from"]
        rec["case"] = "synthetic-new-row"
        (golden / "synthetic-new-row.json").write_text(wire.dumps(rec), "utf-8")
        problems = suite.check_frozen_corpus(golden)
        assert len(problems) == 1 and "125 unstamped golden(s)" in problems[0]

    def test_a_stamped_golden_moves_neither_number(self, tmp_path):
        """The control on the three REDs: a Go-recorded golden is outside the freeze, so
        adding one is not refused — the count is of the frozen set and nothing else."""
        golden = self._copy(tmp_path)
        rec = json.loads((golden / "sessions-authorized.json").read_text("utf-8"))
        rec["case"] = "synthetic-new-row"
        (golden / "synthetic-new-row.json").write_text(wire.dumps(rec), "utf-8")
        assert suite.check_frozen_corpus(golden) == []

    def test_RED_a_stamp_naming_anything_else_is_refused(self, corpus):
        case = corpus.by_id("recall-authorized")
        golden = dict(wire.read_golden(GOLDEN, case.id))
        golden["recorded_from"] = "server/server.py"
        problem = suite.check_golden_provenance(case, golden)
        assert problem and "nothing else records one" in problem

    def test_record_REFUSES_to_overwrite_a_frozen_golden(self, tmp_path):
        """🔴 THE ONE THING `record` MUST NEVER DO. It refuses before it sends a single
        request, so no server is needed to prove it."""
        with pytest.raises(suite.SuiteError) as exc:
            suite.record("http://127.0.0.1:9", tmp_path / "tokens",
                         ["recall-authorized"], GOLDEN)
        assert "already has a golden" in str(exc.value)
        assert "never re-recorded" in str(exc.value)

    def test_record_REFUSES_an_oracle_only_row(self, tmp_path):
        raw = _raw_corpus()
        for row in raw["cases"]:
            if row["id"] == "health-unauthenticated":
                row["oracle_only"] = True
                row["oracle_only_why"] = "a synthetic mark, used only to reach the refusal"
        corpus = _corpus_from(raw, tmp_path)
        with pytest.raises(suite.SuiteError) as exc:
            suite.record("http://127.0.0.1:9", tmp_path / "tokens",
                         ["health-unauthenticated"], tmp_path / "empty", corpus=corpus)
        assert "marked oracle_only" in str(exc.value)

    def test_record_REFUSES_an_empty_request(self, tmp_path):
        with pytest.raises(suite.SuiteError) as exc:
            suite.record("http://127.0.0.1:9", tmp_path / "tokens", [], GOLDEN)
        assert "no case id named" in str(exc.value)

    def test_run_and_record_REQUIRE_the_server_binary(self, capsys):
        """🔴 `--server-binary` is what keeps the route ledger inside the gate: without
        it the corpus would be replayed unvalidated against the routes the server
        declares."""
        for command in ("run", "record"):
            argv = [command, "--base-url", "http://127.0.0.1:9", "--token-file", "t"]
            if command == "record":
                argv.append("recall-authorized")
            with pytest.raises(SystemExit) as exc:
                suite.main(argv)
            assert exc.value.code == 2
            assert "--server-binary" in capsys.readouterr().err


def test_the_suite_does_not_import_a_deleted_module():
    """The oracle-booting module and the mutation helper went with the oracle; a
    stale import would make the suite unusable rather than wrong, but say so here."""
    root = ROOT / "tests" / "conformance"
    assert not (root / "oracle.py").exists()
    assert not (root / "mutate.py").exists()
    for path in root.glob("*.py"):
        text = path.read_text("utf-8")
        assert "import oracle" not in text and "oracle import" not in text, path.name
    assert os.access(root / "run_go.sh", os.X_OK)
