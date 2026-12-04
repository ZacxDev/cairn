#!/usr/bin/env python3
"""The HTTP conformance suite: replay the goldens against a running Go server.

    tests/conformance/run_go.sh                       # build, boot, replay (the gate)
    tests/conformance/run_go.sh record <case-id>...   # record NEW goldens from Go
    python3 tests/conformance/suite.py normalizations # print the declared table
    python3 tests/conformance/suite.py build-store DIR # materialise the world

🔴 THE CORPUS IS FROZEN AT THE RETIRED ORACLE, AND `record` IS THE ONLY WAY A GOLDEN
IS EVER WRITTEN NOW. The goldens with no `recorded_from` stamp were recorded from the
Python reference server before it was deleted (`README.md`, "The frozen corpus"); none
of them can be re-recorded, because re-recording from the Go server would certify Go
against itself. `record` writes a golden only for a row that has NONE, stamps it
`recorded_from: cmd/cairn-server`, and refuses to overwrite any existing golden. There
is no flag that edits one, and `read_golden` refuses a file whose recorded body does
not hash to its recorded digest — a hand-edited golden is a golden that asserts what
somebody believed.

🔴 `run` MAKES FIVE KINDS OF CLAIM, AND THREE OF THEM NO GOLDEN FILE CAN HOLD:

  1. PER-RESPONSE — each normalized answer equals its golden.
  2. FRAMING — `Content-Length` equals the length of the body ACTUALLY RECEIVED.
     Asserted ONLY on the `raw_request` cases, which read to EOF: through an HTTP
     client the header DICTATES how many bytes are read, so the comparison would
     be vacuous. See `_framing`; it was vacuous, and a mutation measured it.
  3. REFUSED == ABSENT — a scope the caller may not see answers exactly what a
     scope that never existed answers, IN THE SAME RUN. Recording the two in
     separate goldens and comparing each to its own file passes even when they
     diverge, because whoever regenerated captured the divergence.
  4. THE UNIFORM 401 — a bad token, a non-API path, a missing client IP, an
     unparseable target and an invented verb are INDISTINGUISHABLE on the wire.
     Same shape of claim, same reason it cannot live in a per-case file.
  5. HEAD == GET — a HEAD reports the `Content-Length` its GET would have sent.
     Both values are host-dependent in LENGTH (a report body names the machine
     and the store path), so neither can live in a golden; they can still be
     compared to each other.

`record` checks 3, 4 and 5 as well, and refuses to record while the server violates
any of them. Otherwise the first divergence would be baked in and the suite would
then defend it.
"""

from __future__ import annotations

import argparse
import difflib
import hashlib
import json
import socket
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any

if __package__ in (None, ""):  # pragma: no cover - direct `python3 suite.py`
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    __package__ = "conformance"

from . import cases as cases_mod  # noqa: E402
from . import fixture, wire  # noqa: E402

SUITE_DIR = Path(__file__).resolve().parent
GOLDEN_DIR = SUITE_DIR / "golden"


class SuiteError(RuntimeError):
    """The suite could not run. Distinct from `a server answered wrongly`."""


@dataclass
class Outcome:
    """What one run measured. Counts are reported, never inferred."""

    requests: int = 0
    assertions: int = 0
    failures: list[str] = None  # type: ignore[assignment]
    lines: list[str] = None  # type: ignore[assignment]
    #: Cases NOT compared on this run because they are marked `oracle_only` — frozen
    #: records of the retired oracle's own shape (see `skipped_on`). 🔴 REPORTED BY ID
    #: IN THE SUMMARY AND
    #: NAMED WITH ITS REASON ON ITS OWN LINE, because a skip nobody can see is
    #: indistinguishable from a pass — which is the whole failure mode this suite is
    #: built against, arriving through the one mechanism that is allowed to skip.
    skipped: list[str] = None  # type: ignore[assignment]
    #: `Content-Length` as the server sent it, per case, BEFORE normalization.
    #: The HEAD/GET relation needs the un-normalized value and nothing else does.
    raw_lengths: dict[str, int | None] = None  # type: ignore[assignment]

    def __post_init__(self) -> None:
        if self.failures is None:
            self.failures = []
        if self.lines is None:
            self.lines = []
        if self.raw_lengths is None:
            self.raw_lengths = {}
        if self.skipped is None:
            self.skipped = []

    def line(self, text: str) -> None:
        self.lines.append(text)

    def fail(self, case_id: str, detail: str) -> None:
        self.failures.append(f"{case_id}: {detail}")


# ---------------------------------------------------------------------------
# Executing the corpus
# ---------------------------------------------------------------------------


def execute(
    base_url: str,
    principals: dict[str, Any],
    corpus: cases_mod.Corpus,
    outcome: Outcome,
) -> dict[str, tuple[wire.Response, set[str]]]:
    """Issue every case IN DECLARED ORDER and normalize each answer.

    🔴 THE ORDER IS THE CORPUS'S ORDER AND IT IS LOAD-BEARING. Write cases
    mutate the store; `validate_corpus` refuses a read placed after one. A
    parallel or shuffled runner would be a different measurement.
    """
    answers: dict[str, tuple[wire.Response, set[str]]] = {}
    for case in corpus.cases:
        resp = wire.issue(base_url, case, principals)
        outcome.requests += 1
        outcome.raw_lengths[case.id] = _framing(case, resp, outcome)
        normalized, fired = wire.apply_normalizations(resp, case.normalize)
        answers[case.id] = (normalized, fired)
    return answers


def _framing(case: cases_mod.Case, resp: wire.Response, outcome: Outcome) -> int | None:
    """Check `Content-Length` against the bytes RECEIVED. Returns the header.

    🔴 IT IS ASSERTED ONLY WHERE IT CAN FAIL, AND THE FIRST VERSION OF THIS
    FUNCTION ASSERTED IT EVERYWHERE — WHICH WAS VACUOUS FOR 95 OF 97 CASES.
    MEASURED, by mutating the server to send `Content-Length: len(body) - 1`:
    exactly ONE case failed. The reason is structural rather than a coding slip —
    `http.client` reads EXACTLY `Content-Length` bytes, so `len(resp.body)` IS
    the header, and comparing them asks the client whether it agrees with itself.
    A guard that reads as coverage while providing none is worse than none,
    because it stops anyone looking.

    So the comparison runs only for a `raw_request` case, where the response is
    read to EOF and the body's length is an independent observation. That is what
    `raw-recall-read-to-eof` exists for: it asks for `Connection: close` and
    therefore measures a REPORT body, which is the one place
    `report-content-length` drops the header from the golden.

    A HEAD is skipped either way: there is no body to measure, and a HEAD's
    length is covered by `check_head_pairs` instead.
    """
    raw = None
    for key, value in resp.headers:
        if key.lower() == "content-length":
            raw = int(value)
    if raw is None:
        return None
    if not case.is_raw or case.method == "HEAD":
        return raw
    outcome.assertions += 1
    if raw != len(resp.body):
        outcome.fail(
            case.id,
            f"Content-Length says {raw} and the body is {len(resp.body)} bytes. "
            f"A mis-framed response on a keep-alive connection is a smuggling "
            f"primitive, not a cosmetic error.",
        )
    return raw


def check_declared_normalizations(
    corpus: cases_mod.Corpus,
    answers: dict[str, tuple[wire.Response, set[str]]],
    skipped: "set[str] | None" = None,
) -> list[str]:
    """A declared normalization that changed nothing is a silent widening.

    🔴 THIS IS THE ANTI-WIDENING GUARD, and it is the reason the table can be
    trusted. A row that keeps a normalization it no longer needs carries a
    licence to differ that no reviewer can see — the field simply stops being
    compared. So every name a row declares must have actually fired on that
    row's answer.
    """
    problems: list[str] = []
    skipped = skipped or set()
    for case in corpus.cases:
        if case.id in skipped:
            # The case is not being compared at all, so a normalization that did not
            # fire on it carries no licence to differ — there is nothing left to
            # widen. Asserting here would turn every frozen oracle-specific row into a
            # failure about a field nobody is reading.
            continue
        _resp, fired = answers[case.id]
        for name in case.normalize:
            if name not in fired:
                problems.append(
                    f"{case.id}: declares normalization {name!r}, which matched "
                    f"NOTHING in the answer. An unused normalization is a licence "
                    f"to differ that nobody can see — delete it from the row, or "
                    f"fix the row."
                )
    return problems


# ---------------------------------------------------------------------------
# Which rows are not compared on this run, and why
# ---------------------------------------------------------------------------


def skipped_on(corpus: cases_mod.Corpus) -> set[str]:
    """The ids NOT compared on any run: the rows marked `oracle_only`.

    Each is a FROZEN record of an answer that was the retired oracle's own shape
    (`cases.Case.oracle_only`). The server that could reproduce it is gone, so the row is
    skipped — by id, with its reason, counted — and never silently. ⚠ It is never dropped
    from the REQUESTS — see `run`: its request still reaches the server, so a crash it
    provokes is still seen.
    """
    return {c.id for c in corpus.cases if c.oracle_only}


# ---------------------------------------------------------------------------
# The relational assertions
# ---------------------------------------------------------------------------


def _relational_form(
    rec: dict[str, Any],
    *,
    substitute: str | None = None,
    drop_headers: tuple[str, ...] = (),
) -> list[str]:
    """One recorded answer, reduced to what a BETWEEN-RESPONSES claim compares.

    Three things are removed, each for a stated reason:

      * `case` — the id is the one field that is SUPPOSED to differ.
      * `body.sha256` / `body.bytes` — both are derived from the body that is
        itself being compared line by line here, and a substitution below
        changes the bytes without changing the answer. Keeping them would make
        every pair fail on a digest of the thing already under comparison.
      * any header in `drop_headers` — used for `Content-Length` on the scope
        pairs ONLY, because the two scope names differ in length. The body
        comparison is what covers the bytes it measured.

    `substitute` replaces one scope name with `<SCOPE>`, which is the single
    licence the refused-vs-absent claim grants. See `check_scope_pairs`.
    """
    rec = {k: v for k, v in rec.items() if k != "case"}
    body = {k: v for k, v in rec["body"].items() if k not in ("sha256", "bytes")}
    rec["body"] = body
    rec["headers"] = [
        h for h in rec["headers"] if h[0].lower() not in drop_headers
    ]
    text = wire.dumps(rec)
    if substitute is not None:
        text = text.replace(substitute, "<SCOPE>")
    return text.splitlines()


def check_uniform_401(
    corpus: cases_mod.Corpus,
    records: dict[str, dict[str, Any]],
    outcome: Outcome,
    skipped: "set[str] | None" = None,
) -> None:
    """Every declared 401 case must be byte-identical to the first.

    🔴 A PER-RESPONSE GOLDEN CANNOT SEE THIS. Each of these cases has its own
    golden, and each would keep passing if one of them grew a distinguishing
    header — the regenerated golden would simply record the difference. The
    property is that they are the SAME answer, so it is asserted between them.
    """
    skipped = skipped or set()
    ids = [i for i in corpus.uniform_401 if i not in skipped]
    for case_id in corpus.uniform_401:
        if case_id in skipped:
            # 🔴 A MEMBER DROPPED FROM THIS RELATION IS A WEAKER CLAIM, SO IT IS SAID
            # OUT LOUD RATHER THAN LEFT TO BE COUNTED. The relation still holds over
            # the members that remain; what it no longer covers is this one, and the
            # row's own `oracle_only_why` has to say where that is covered instead.
            outcome.line(
                f"SKIP relation uniform-401 {case_id} "
                f"(oracle-specific; the relation is asserted over the "
                f"remaining {len(ids)} members)"
            )
    if not ids:
        outcome.fail(
            "uniform-401",
            "every member of the uniform-401 relation is skipped on this run "
            "(oracle-specific), so the relation asserts nothing at all",
        )
        outcome.line("FAIL relation uniform-401 (no members left to compare)")
        return
    reference = ids[0]
    ref = _relational_form(records[reference])
    outcome.assertions += 1
    if records[reference]["status"] != 401:
        outcome.fail(
            reference,
            f"the uniform-401 reference answered {records[reference]['status']}, "
            f"so every comparison below would pin the wrong shape",
        )
        outcome.line(f"FAIL relation uniform-401 {reference} (reference)")
    else:
        outcome.line(f"PASS relation uniform-401 {reference} (reference)")
    for case_id in ids[1:]:
        other = _relational_form(records[case_id])
        outcome.assertions += 1
        if other != ref:
            outcome.fail(
                case_id,
                "is distinguishable from the uniform 401 "
                f"({reference}). An error that discriminates is an enumeration "
                "API.\n" + _diff(ref, other, reference, case_id),
            )
            outcome.line(f"FAIL relation uniform-401 {case_id}")
        else:
            outcome.line(f"PASS relation uniform-401 {case_id}")


def check_scope_pairs(
    corpus: cases_mod.Corpus,
    records: dict[str, dict[str, Any]],
    outcome: Outcome,
    skipped: "set[str] | None" = None,
    failed: "set[str] | None" = None,
) -> None:
    """A refused scope must answer what a never-existed scope answers.

    The only licence granted is the SCOPE NAME ITSELF: a report echoes the name
    it was asked about, so the two answers can never be byte-identical and
    demanding it would be a test that cannot pass. Each pair declares the two
    names; every other byte, and every header, must match.
    """
    skipped = skipped or set()
    for pair in corpus.scope_pairs:
        if pair.refused in skipped or pair.absent in skipped:
            member = pair.refused if pair.refused in skipped else pair.absent
            outcome.line(
                f"SKIP relation refused-equals-absent {pair.name} "
                f"(oracle-specific: {member})"
            )
            continue
        outcome.assertions += 1
        if not _any_real_answer(records, pair.refused, pair.absent):
            outcome.fail(pair.refused, _NO_REAL_ANSWER.format(
                relation="refused-equals-absent",
                members=f"{pair.refused}, {pair.absent}",
                statuses=_statuses(records, pair.refused, pair.absent),
            ))
            outcome.line(
                f"FAIL relation refused-equals-absent {pair.name} "
                f"(every member answered 5xx, so the comparison is vacuous)"
            )
            continue
        left = _relational_form(
            records[pair.refused],
            substitute=pair.refused_scope,
            drop_headers=("content-length",),
        )
        right = _relational_form(
            records[pair.absent],
            substitute=pair.absent_scope,
            drop_headers=("content-length",),
        )
        outcome.assertions += 1
        if left != right:
            outcome.fail(
                pair.refused,
                f"a REFUSED scope ({pair.refused_scope}) is distinguishable from an "
                f"ABSENT one ({pair.absent_scope}) for the same caller. That is an "
                f"enumeration API: the answer tells an unauthorised caller which "
                f"scopes exist.\n"
                + _diff(left, right, pair.refused, pair.absent),
            )
            outcome.line(f"FAIL relation refused-equals-absent {pair.name}")
        else:
            outcome.line(
                f"PASS relation refused-equals-absent {pair.name}"
                + _both_wrong(pair.refused, pair.absent, failed)
            )


def check_head_pairs(
    corpus: cases_mod.Corpus,
    records: dict[str, dict[str, Any]],
    outcome: Outcome,
    skipped: "set[str] | None" = None,
    failed: "set[str] | None" = None,
) -> None:
    """A HEAD must report the Content-Length its GET would have sent.

    🔴 THE REASON THIS IS A RELATION AND NOT A GOLDEN. A report body carries the
    machine identity and the store's path, and both vary in LENGTH between hosts
    — so `Content-Length` is host-dependent even after the body normalizations
    make the BODY host-independent. Measured: two runs on one host agree
    (a same-host determinism check is structurally blind to it), and changing
    only `CAIRN_HOST` moved 21 goldens by exactly the difference in the label's
    length. Comparing the two answers to EACH OTHER keeps the claim and drops the
    dependence.
    """
    skipped = skipped or set()
    for pair in corpus.head_pairs:
        if pair.head in skipped or pair.get in skipped:
            member = pair.head if pair.head in skipped else pair.get
            outcome.line(
                f"SKIP relation head-matches-get {pair.name} "
                f"(oracle-specific: {member})"
            )
            continue
        outcome.assertions += 1
        if not _any_real_answer(records, pair.head, pair.get):
            outcome.fail(pair.head, _NO_REAL_ANSWER.format(
                relation="head-matches-get",
                members=f"{pair.head}, {pair.get}",
                statuses=_statuses(records, pair.head, pair.get),
            ))
            outcome.line(
                f"FAIL relation head-matches-get {pair.name} "
                f"(every member answered 5xx, so the comparison is vacuous)"
            )
            continue
        head = outcome.raw_lengths.get(pair.head)
        get = outcome.raw_lengths.get(pair.get)
        outcome.assertions += 1
        if head is None or get is None or head != get:
            outcome.fail(
                pair.head,
                f"the HEAD reported Content-Length {head!r} and its GET "
                f"({pair.get}) {get!r}. A HEAD that understates the length is how "
                f"a client truncates a report it never sees the rest of.",
            )
            outcome.line(f"FAIL relation head-matches-get {pair.name}")
        else:
            outcome.line(
                f"PASS relation head-matches-get {pair.name}"
                + _both_wrong(pair.head, pair.get, failed)
            )


#: 🔴 A RELATION BETWEEN TWO RESPONSES THAT BOTH FAILED THEIR OWN GOLDEN STILL
#: PASSES, AND SAYING SO ON THE LINE IS THE ONLY THING THAT STOPS IT READING AS
#: COVERAGE. The claim these relations make is "these two answers are the SAME"; it
#: is true of two answers that are identically WRONG, so the verdict is not a defect
#: — but a reader seeing `PASS relation refused-equals-absent recall` next to a
#: failing `recall-refused-scope` would reasonably conclude the refusal path is
#: correct. MEASURED, on the Go port at P1a: both report/relation pairs passed while
#: all four members answered `501 not-implemented`, because a not-implemented answer
#: is beautifully uniform. The per-case FAIL lines carried the information and the
#: relation line contradicted them; now it carries the caveat itself.
_BOTH_WRONG = (
    " (⚠ both members failed their own golden, so this compares two answers that "
    "are not the contract)"
)


def _both_wrong(left: str, right: str, failed: "set[str] | None") -> str:
    if failed and left in failed and right in failed:
        return _BOTH_WRONG
    return ""


#: 🔴 THE CAVEAT ABOVE WAS NOT ENOUGH, AND THIS IS THE DETERMINISTIC HALF OF THE SAME
#: FINDING. `_BOTH_WRONG` annotates a PASS; it does not withhold one, so the two report
#: relations still reported a property over four members that all answered
#: `501 not-implemented` — and a prose caveat on a green line is a comment competing with
#: a verdict. `claude/RULES.md` is explicit that the deterministic fix beats the prose one,
#: so a relation now REFUSES to vouch for a set in which no member gave a real answer.
#:
#: 5xx AND NOT "failed its own golden", deliberately, and the difference is what makes this
#: a different guard rather than a louder copy of `_BOTH_WRONG`: two members can fail their
#: goldens while still being real 200 answers whose SAMENESS is a genuine measurement, and
#: that case keeps its PASS plus the caveat. What cannot be a measurement is a pair of
#: server errors, because every 5xx this server emits is uniform BY DESIGN — a
#: not-implemented, a store-unreachable and an internal error each say nothing about a
#: scope, which is exactly why they compare equal for free.
_NO_REAL_ANSWER = (
    "the {relation} relation has no member that gave a real answer: {members} answered "
    "{statuses}. A 5xx is uniform BY DESIGN on this server — it names no scope — so two "
    "of them compare equal for free and the relation would vouch for a property nothing "
    "measured. At least one member must be non-5xx for this comparison to mean anything."
)

#: The floor. 5xx is "the server did not answer the question"; every code below it is an
#: answer, including the 4xx refusals whose uniformity is itself part of the contract.
_SERVER_ERROR_FLOOR = 500


def _any_real_answer(records: dict[str, dict[str, Any]], *ids: str) -> bool:
    return any(records[i]["status"] < _SERVER_ERROR_FLOOR for i in ids)


def _statuses(records: dict[str, dict[str, Any]], *ids: str) -> str:
    return ", ".join(str(records[i]["status"]) for i in ids)


def _diff(left: list[str], right: list[str], left_name: str, right_name: str) -> str:
    return "\n".join(
        difflib.unified_diff(
            left, right, fromfile=left_name, tofile=right_name, lineterm="", n=1
        )
    )


# ---------------------------------------------------------------------------
# The leak guard
# ---------------------------------------------------------------------------


#: Shortest machine-identifying string the leak guard will look for. Below this
#: a hostname is indistinguishable from ordinary text.
_MIN_SECRET_CHARS = 4


def _host_secrets() -> list[str]:
    """Strings that identify THIS machine and must never reach a golden.

    🔴 THE REPORT NAMES THE MACHINE ON PURPOSE, so the recorder runs on a host
    whose hostname and machine-id are in the bytes it is about to write to a
    PUBLIC repository. Two normalizations remove them; this guard is what proves
    the normalizations worked, rather than assuming they did.

    ⚠ WHAT IT CANNOT SEE: a hostname shorter than `_MIN_SECRET_CHARS`. A
    three-character host name is a substring of ordinary English and the guard
    would fire on every golden, so the short case is uncovered rather than
    wrongly covered. The direction of the residual error is stated because it is
    a choice: a legitimate golden containing the hostname as a substring fails
    the recorder and a human decides, which is the right way round for a public
    repository.
    """
    out = [socket.gethostname()]
    for candidate in ("/etc/machine-id", "/var/lib/dbus/machine-id"):
        try:
            value = Path(candidate).read_text(encoding="utf-8").strip()
        except OSError:
            continue
        if len(value) >= 12:
            # The display form is a 12-character prefix; see `internal/hostid`.
            out.append(value[:12])
            out.append(value)
    return [s for s in out if s and len(s) >= _MIN_SECRET_CHARS]


def check_no_host_leak(text: str, where: str) -> list[str]:
    problems = []
    for secret in _host_secrets():
        if secret in text:
            problems.append(
                f"{where} contains this machine's identity. The host and machine-id "
                f"normalizations did not cover it, and this repository is PUBLIC."
            )
    return problems


# ---------------------------------------------------------------------------
# the arc and code-sources journals
# ---------------------------------------------------------------------------


def write_arc_journal(path: Path, world: dict | None = None) -> Path:
    """Write the world's seeded arc-registry journal to `path`, one record per line.

    🔴 OUTSIDE THE STORE TREE, AND THAT IS NOT A CONVENIENCE: `cairn-server -arc-journal`
    refuses to start when the path resolves inside the store root (operator decision Q2 of
    the arcs/sessions plan), so `build-store` puts it beside the token file and `run_go.sh`
    passes it; the arc rows are recorded and replayed against a server holding exactly these
    records. Written with a trailing newline per record: a missing final newline is a TORN
    TAIL to the Go reader and would be ignored.
    """
    world = world if world is not None else fixture.load_world()
    path.parent.mkdir(parents=True, exist_ok=True)
    lines = [json.dumps(r, separators=(",", ":")) for r in world["arc_journal"]["records"]]
    path.write_text("".join(line + "\n" for line in lines), encoding="utf-8")
    return path


def write_source_journal(path: Path, world: dict | None = None) -> Path:
    """Write the world's seeded code-sources journal to `path`, one record per line.

    The arc journal's rule, for the arc journal's reasons: OUTSIDE the store tree (the Go
    server refuses $CAIRN_SOURCE_JOURNAL inside it), handed to the server by `run_go.sh`, and
    one trailing newline per record so the Go reader never sees a torn tail. It is an
    ENVIRONMENT VARIABLE on the Go server, not a flag (decision 1 of the scope-refs plan), so
    `run_go.sh` exports it rather than passing it.
    """
    world = world if world is not None else fixture.load_world()
    path.parent.mkdir(parents=True, exist_ok=True)
    lines = []
    for record in world["source_journal"]["records"]:
        record = dict(record)
        # `codesrc.Revision`'s digest: sha256 over the COMPACT JSON `[scope, sources]`. ⚠ Nothing
        # pins THIS spelling against Go's. `internal/codesrc`'s `TestTheRevisionIsALiteralDigest`
        # pins Go's `Revision` against LITERAL digests; the cross-check that this line agrees with
        # Go is the `sources-authorized` golden, which reads `sources-undeclared` if the fold skips a
        # seeded line for a wrong revision.
        canonical = json.dumps([record["scope"], record["sources"]], separators=(",", ":"), ensure_ascii=False)
        record["revision"] = "sha256:" + hashlib.sha256(canonical.encode("utf-8")).hexdigest()
        lines.append(json.dumps(record, separators=(",", ":")))
    path.write_text("".join(line + "\n" for line in lines), encoding="utf-8")
    return path


# ---------------------------------------------------------------------------
# provenance: the frozen corpus, and goldens recorded from the Go server
# ---------------------------------------------------------------------------

#: 🔴 THE PROVENANCE STAMP A GOLDEN RECORDED FROM THE GO SERVER CARRIES. A golden with NO
#: stamp was recorded from the retired Python oracle — the reference implementation — and
#: is a CONTRACT WITNESS: it says what the server must answer, independently of the server.
#: A stamped golden cannot be that: it was recorded from the implementation it now tests,
#: so it is a CHANGE DETECTOR — it pins that the served bytes did not move, never that they
#: are right — and it is admitted only after a human has read it (`README.md`). The house
#: rule is that an expectation is never derived from the implementation it tests; this
#: stamp is what keeps a reader from mistaking one for the other.
RECORDED_FROM_GO = "cmd/cairn-server"

#: 🔴 THE FROZEN CORPUS, PINNED BY COUNT AND BY CONTENT. Every unstamped golden was
#: recorded from the oracle at the last commit that had it (`README.md` names it); nothing
#: can regenerate one now, so the set must neither grow, shrink, nor change a byte. The
#: digest is sha256 over each unstamped golden's `<filename>\0<bytes>\0`, in sorted
#: filename order. A NEW unstamped golden moves both numbers, an edited one moves the
#: digest, and a deleted one moves both — each is refused by `check_frozen_corpus`.
#: ⚠ 128 -> 124 (#327 audit, D1): the four `oracle_only` rows and their goldens were deleted —
#: compared on no run, skipped on every one. Re-derived with `frozen_corpus_digest()` over the
#: remaining files, not by arithmetic.
FROZEN_ORACLE_GOLDENS = 124
FROZEN_ORACLE_DIGEST = "e6f4fe59f08b736d42b18fbfab9cf9e500dd91130f38bfad158b032365e4c436"


def frozen_corpus_digest(golden_dir: Path = GOLDEN_DIR) -> tuple[int, str]:
    """(count, digest) over the UNSTAMPED goldens in `golden_dir`. See the constants."""
    h = hashlib.sha256()
    count = 0
    for path in sorted(golden_dir.glob("*.json")):
        raw = path.read_bytes()
        if "recorded_from" in json.loads(raw):
            continue
        count += 1
        h.update(path.name.encode("utf-8") + b"\0" + raw + b"\0")
    return count, h.hexdigest()


def check_frozen_corpus(golden_dir: Path = GOLDEN_DIR) -> list[str]:
    """The frozen oracle corpus is exactly what it was frozen as. Returns the problems."""
    count, digest = frozen_corpus_digest(golden_dir)
    problems = []
    if count != FROZEN_ORACLE_GOLDENS:
        problems.append(
            f"{count} unstamped golden(s), not the {FROZEN_ORACLE_GOLDENS} frozen from the "
            f"retired oracle. A golden with no `recorded_from` claims it was recorded from the "
            f"reference implementation, and nothing can do that any more: record a new golden "
            f"with `run_go.sh record <id>` (it stamps `recorded_from: {RECORDED_FROM_GO}`), and "
            f"never delete a frozen one to make room."
        )
    elif digest != FROZEN_ORACLE_DIGEST:
        problems.append(
            f"the frozen oracle goldens' digest is {digest}, not {FROZEN_ORACLE_DIGEST}: one "
            f"of them was edited. They are a FIXED corpus recorded from a server that no "
            f"longer exists; re-recording one from the Go server would certify Go against "
            f"itself. Restore it from git."
        )
    return problems


def check_golden_provenance(case: cases_mod.Case, golden: dict[str, Any]) -> str | None:
    """A golden is either FROZEN (no stamp) or recorded from Go. Returns the problem, or None.

    Which unstamped goldens exist is `check_frozen_corpus`'s question; this one refuses a
    stamp that names anything else, since it would claim a provenance nothing can produce.
    """
    stamp = golden.get("recorded_from")
    if stamp is not None and stamp != RECORDED_FROM_GO:
        return (
            f"the golden for row {case.id!r} carries recorded_from={stamp!r}. A golden is "
            f"either frozen from the retired oracle (no stamp) or recorded from the Go "
            f"server by `run_go.sh record` (stamped {RECORDED_FROM_GO!r}); nothing else "
            f"records one."
        )
    return None


def record(
    base_url: str,
    token_file: Path,
    ids: list[str],
    golden_dir: Path = GOLDEN_DIR,
    corpus: cases_mod.Corpus | None = None,
) -> Outcome:
    """Record goldens for the NAMED rows — and only those — from a running Go server.

    🔴 THE WHOLE CORPUS IS ISSUED, IN ORDER, exactly as `run` issues it: the run's
    arithmetic (the limiter's view, the write phase) must be the one the goldens are
    replayed under, so a recorder that sent only the new rows would record answers from a
    different world. Only the named rows are WRITTEN.

    🔴 IT REFUSES TO RECORD when:
      * no id is named (nothing to record is a mistake, not a success);
      * a named id is not a declared row, is marked `oracle_only`, or ALREADY HAS A
        GOLDEN — a frozen one must never be re-recorded (it would certify Go against
        itself), and a Go-recorded one is changed by deleting it in a reviewed commit
        first, so the diff shows both the old and the new bytes;
      * a relation fails over this server's answers (refused-equals-absent,
        head-matches-get, uniform-401 — `oracle_only` rows skipped, as in `run`);
      * a declared normalization fires on nothing, or a recorded body names this
        machine.

    ⚠ A RECORDED GOLDEN IS A CHANGE DETECTOR UNTIL A HUMAN HAS READ IT. Nothing here can
    tell a right answer from a wrong one; `README.md` says what the review must check.
    """
    corpus = corpus or cases_mod.load_corpus()
    if not ids:
        raise SuiteError("refusing to record: no case id named")
    problems: list[str] = []
    for case_id in ids:
        case = corpus.by_id(case_id)
        if case.oracle_only:
            problems.append(f"{case_id} is marked oracle_only: a frozen record, never re-recorded")
        if wire.golden_path(golden_dir, case_id).exists():
            problems.append(
                f"{case_id} already has a golden. A frozen one is never re-recorded; a "
                f"Go-recorded one is changed by deleting it in a reviewed commit first."
            )
    if problems:
        raise SuiteError("refusing to record:\n  " + "\n  ".join(problems))
    principals = fixture.principals_from_token_file(token_file)
    outcome = Outcome()
    answers = execute(base_url, principals, corpus, outcome)
    skipped = skipped_on(corpus)
    problems += [
        p for p in check_declared_normalizations(corpus, answers, skipped)
        if p.split(":", 1)[0] in ids
    ]
    records = {
        c.id: wire.record(c, answers[c.id][0]) for c in corpus.cases if c.id not in skipped
    }
    check_uniform_401(corpus, records, outcome, skipped)
    check_scope_pairs(corpus, records, outcome, skipped)
    check_head_pairs(corpus, records, outcome, skipped)
    if outcome.failures:
        raise SuiteError(
            "refusing to record goldens: the Go server violates a relational "
            "property, so recording would bake the violation in.\n  "
            + "\n  ".join(outcome.failures)
        )
    texts: dict[str, str] = {}
    for case_id in ids:
        rec = dict(records[case_id])
        rec["recorded_from"] = RECORDED_FROM_GO
        text = wire.dumps(rec)
        problems += check_no_host_leak(text, f"the golden for {case_id!r}")
        texts[case_id] = text
    if problems:
        raise SuiteError("refusing to record goldens:\n  " + "\n  ".join(problems))
    for case_id, text in texts.items():
        path = wire.golden_path(golden_dir, case_id)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        outcome.line(f"WROTE {case_id} (recorded_from: {RECORDED_FROM_GO}) — REVIEW IT")
    outcome.line(
        f"RECORDED cases={len(texts)} requests={outcome.requests} "
        f"assertions={outcome.assertions}"
    )
    return outcome


# ---------------------------------------------------------------------------
# run
# ---------------------------------------------------------------------------


def compare(case: cases_mod.Case, resp: wire.Response, golden: dict[str, Any], outcome: Outcome) -> bool:
    """Compare one normalized answer against its golden. Counts every claim."""
    actual = wire.record(case, resp)
    ok = True
    for field in ("status", "reason", "headers"):
        outcome.assertions += 1
        if actual[field] != golden[field]:
            ok = False
            outcome.fail(
                case.id,
                f"{field}: got {actual[field]!r}, golden has {golden[field]!r}",
            )
    if golden["body"]["kind"] == "tar_gz_manifest":
        for field in ("members", "mtime_order"):
            outcome.assertions += 1
            if actual["body"].get(field) != golden["body"].get(field):
                ok = False
                outcome.fail(
                    case.id,
                    f"snapshot {field} differs:\n"
                    + _diff(
                        wire.dumps(golden["body"]).splitlines(),
                        wire.dumps(actual["body"]).splitlines(),
                        "golden",
                        "actual",
                    ),
                )
    else:
        outcome.assertions += 1
        if actual["body"]["sha256"] != golden["body"]["sha256"]:
            ok = False
            outcome.fail(
                case.id,
                "body differs:\n"
                + _diff(
                    golden["body"].get("text_lines", ["<binary>"]),
                    actual["body"].get("text_lines", ["<binary>"]),
                    "golden",
                    "actual",
                ),
            )
    return ok


def run(
    base_url: str,
    token_file: Path,
    golden_dir: Path = GOLDEN_DIR,
    corpus: cases_mod.Corpus | None = None,
) -> Outcome:
    """Replay the corpus against a running server and diff against the goldens.

    Every row is compared except those marked `oracle_only` — frozen records of the
    retired oracle's own shape — which are SKIPPED, named with their reason, and counted
    in the SUMMARY. The frozen corpus itself is checked first (`check_frozen_corpus`).
    """
    corpus = corpus or cases_mod.load_corpus()
    principals = fixture.principals_from_token_file(token_file)
    outcome = Outcome()
    for problem in check_frozen_corpus(golden_dir):
        outcome.failures.append(problem)
        outcome.line("FAIL frozen-corpus")
    answers = execute(base_url, principals, corpus, outcome)
    # 🔴 THE CASE IS STILL ISSUED. Only the COMPARISON is skipped — because the
    # request itself is part of the run's arithmetic: the corpus issues fifteen
    # deliberate refusals from one client address and the canary at the end is what
    # proves no lockout tripped. Dropping a request would change what the limiter
    # saw, so a skipped row would quietly alter the answers of the rows around it.
    skipped = skipped_on(corpus)
    for problem in check_declared_normalizations(corpus, answers, skipped):
        outcome.failures.append(problem)
        outcome.line("FAIL normalization " + problem.split(":")[0])
    records: dict[str, dict[str, Any]] = {}
    failed: set[str] = set()
    for case in corpus.cases:
        resp, _fired = answers[case.id]
        if case.id in skipped:
            outcome.skipped.append(case.id)
            outcome.line(f"SKIP {case.id} (oracle-specific: {case.oracle_only_why})")
            continue
        records[case.id] = wire.record(case, resp)
        golden = wire.read_golden(golden_dir, case.id)
        ok = compare(case, resp, golden, outcome)
        provenance = check_golden_provenance(case, golden)
        outcome.assertions += 1
        if provenance is not None:
            ok = False
            outcome.fail(case.id, provenance)
        if not ok:
            failed.add(case.id)
        outcome.line(("PASS " if ok else "FAIL ") + case.id)
    check_uniform_401(corpus, records, outcome, skipped)
    check_scope_pairs(corpus, records, outcome, skipped, failed)
    check_head_pairs(corpus, records, outcome, skipped, failed)

    # 🔴 THE CANARY, AND IT IS NOT DECORATION. The rate limiter answers the SAME
    # uniform 401 a bad token does, so once a lockout trips every authorized
    # request also answers 401 — and a corpus full of deliberate auth failures is
    # exactly what trips it. Re-issuing an AUTHENTICATED case at the END, and
    # requiring the same answer, is what makes `SUBSYSTEM_STORE_MAX_FAILURES`
    # something this run measured rather than something it assumed.
    # It has to be a case no WRITE can change, which rules out every report read:
    # their bodies carry `entry-files=` and `newest=`. See `requests.json`.
    for case in corpus.cases:
        if not case.canary:
            continue
        resp = wire.issue(base_url, case, principals)
        outcome.requests += 1
        normalized, _fired = wire.apply_normalizations(resp, case.normalize)
        golden = wire.read_golden(golden_dir, case.id)
        ok = compare(case, normalized, golden, outcome)
        outcome.line(("PASS " if ok else "FAIL ") + case.id + " (canary, re-issued last)")
        if not ok:
            outcome.fail(
                case.id,
                "the canary answered differently at the END of the run than at the "
                "start. Either a lockout tripped (every authorized request then "
                "answers the uniform 401) or the run mutated state a read depends "
                "on. Nothing after this point in the corpus can be trusted.",
            )
    outcome.line(
        f"SUMMARY requests={outcome.requests} assertions={outcome.assertions} "
        f"failures={len(outcome.failures)} skipped={len(outcome.skipped)}"
        + (" [" + ",".join(outcome.skipped) + "]" if outcome.skipped else "")
    )
    return outcome


# ---------------------------------------------------------------------------
# CLI
# ---------------------------------------------------------------------------


def _print_normalizations() -> None:
    print("DECLARED NORMALIZATIONS — each is a licence to differ, with its reason.")
    for rule in wire.NORMALIZATIONS:
        scope = "every case" if rule.always else "only cases that declare it"
        print(f"\n  {rule.name}  [{rule.field}]  ({scope})")
        print(f"      {rule.reason}")
    print("\nMEASURED DETERMINISTIC, THEREFORE PINNED:")
    for name, why in wire.NOT_NORMALIZED:
        print(f"\n  {name}\n      {why}")
    print("\nDELIBERATELY NOT ASSERTED:")
    for name, why in wire.NOT_ASSERTED:
        print(f"\n  {name}\n      {why}")


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(prog="conformance", description=__doc__)
    sub = p.add_subparsers(dest="command", required=True)

    # 🔴 `--server-binary` IS REQUIRED, AND THAT IS WHAT KEEPS THE ROUTE LEDGER IN THE GATE:
    # the corpus is validated against the routes that binary declares (`cairn-server
    # -routes`), so `run_go.sh` cannot replay a corpus that misses a declared route.
    r = sub.add_parser("run", help="replay the corpus and diff against the goldens")
    rec = sub.add_parser(
        "record",
        help="record goldens for NEW rows from a running Go server "
             "(use `tests/conformance/run_go.sh record <id>...`)",
    )
    rec.add_argument("ids", nargs="+", metavar="case-id")
    for q in (r, rec):
        q.add_argument("--base-url", required=True)
        q.add_argument("--token-file", type=Path, required=True)
        q.add_argument("--server-binary", type=Path, required=True)
        q.add_argument("--golden-dir", type=Path, default=GOLDEN_DIR)

    sub.add_parser("normalizations", help="print the declared normalization table")

    b = sub.add_parser("build-store", help="materialise the declared world")
    b.add_argument("dest", type=Path)

    args = p.parse_args(argv)
    if args.command == "normalizations":
        _print_normalizations()
        return 0
    if args.command == "build-store":
        root = fixture.build_store(args.dest)
        tokens = fixture.mint_tokens()
        token_file = fixture.write_token_file(args.dest.parent / "tokens", tokens)
        journal = write_arc_journal(args.dest.parent / "arcs" / "journal.jsonl")
        print(f"store={root}")
        print(f"token-file={token_file}")
        print(f"arc-journal={journal}")
        sources = write_source_journal(args.dest.parent / "sources" / "sources.jsonl")
        print(f"source-journal={sources}")
        print("env: " + " ".join(f"{k}={v}" for k, v in fixture.SERVER_ENV.items()))
        return 0
    corpus = cases_mod.load_corpus(routes=cases_mod.declared_routes(args.server_binary))
    if args.command == "record":
        outcome = record(args.base_url, args.token_file, args.ids, args.golden_dir, corpus)
        for line in outcome.lines:
            print(line)
        return 0
    outcome = run(args.base_url, args.token_file, args.golden_dir, corpus)
    for line in outcome.lines:
        print(line)
    if outcome.failures:
        print("\nFAILURES:")
        for failure in outcome.failures:
            print("  " + failure)
        return 1
    return 0


if __name__ == "__main__":  # pragma: no cover
    raise SystemExit(main())
