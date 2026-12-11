#!/usr/bin/env python3
"""The ledgers a COMPILED program can only answer by printing them — read out of the binaries.

🔴 WHY THIS FILE EXISTS. The capability ledger (`testlib/capability_ledger.LEDGER`) and the
exit-code model are contracts with a caller; nothing about a declaration is load-bearing until
something fails when it stops being true. A compiled program has no source an introspection can
ask, so the binaries print their own tables — `cairn -verbs`, `cairn -exit-codes`,
`cairn-server -routes` — built from the very tables the dispatchers use, and this file reads them
out of the RUNNING processes and compares them against the ledger in BOTH directions.

(Until the Python client was retired, half of each comparison was the Python parser, the Python
server's tables or the `cairn` script's AST, and a Go-only verb or route was legal only if a
Go-only-marked row declared it. With one implementation left the comparisons were RE-POINTED at the
ledger, not deleted — the retirement ledger said so, `claudedocs/plan-cairn-v1-event-log.md` §6.3 — and the Go-only mark
was folded away.)

🔴 THIS FILE IS MEASURED IN THE JOB THAT OWNS ITS DEPENDENCY, AND A SKIP IS REFUSED THERE. Whether
it skips in the `tests` job depends on whether that runner image happens to ship a `go` toolchain —
not something this repository controls, and therefore not something asserted anywhere. The `go` job
runs this file explicitly and REFUSES on a skip, because a skip nobody counts is indistinguishable
from a pass. Greening one tier while the other stays unobservable moves a bug rather than removing
it. The synthetic RED/GREEN cases for every comparator are in `tests/test_capability_ledger.py`,
which needs no compiler.
"""

from __future__ import annotations

import re
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

GO_MISSING = (
    "no `go` toolchain on PATH. This file is the ONLY thing that reads the Go binaries' own verb, "
    "route and exit-code tables in pytest, so a skip here is a REAL hole in the capability gate "
    "and in the shared-exit-code ledger — not a detail. The `go` CI job runs this file "
    "explicitly; if you are reading this skip in the `tests` job, that is the job that measures it."
)


@pytest.fixture(scope="module")
def go_client(tmp_path_factory) -> str:
    # ⚠ `tmp_path_factory`, NOT `mkdtemp`, BECAUSE THE BINARY IS ~9 MB AND THIS RAN FOR MONTHS.
    # The previous spelling never removed its directory, so every invocation of this file left
    # one behind: measured at 156 directories and 1.4 GB on one developer host. pytest's factory
    # is module-scoped-compatible and reclaims on a retention policy, so the leak closes without
    # a finalizer nobody would notice had stopped running.
    if shutil.which("go") is None:
        pytest.skip(GO_MISSING)
    binary = str(tmp_path_factory.mktemp("cairn-go-ledger") / "cairn-go")
    proc = subprocess.run(
        ["go", "build", "-C", str(ROOT), "-o", binary, "./cmd/cairn"],
        capture_output=True, text=True,
    )
    if proc.returncode != 0:
        pytest.fail(f"the Go client did not build, so neither ledger below can be read:\n"
                    f"{proc.stderr}")
    return binary


def _lines(binary: str, flag: str) -> list[str]:
    proc = subprocess.run([binary, flag], capture_output=True, text=True, check=True)
    out = [line for line in proc.stdout.splitlines() if line.strip()]
    # 🔴 THE POSITIVE CONTROL ON THE INSTRUMENT. A binary that printed NOTHING would make every
    # comparison below pass vacuously, which is the reassuring zero this repository keeps finding —
    # and `-routes` on the server side has the same assertion for the same reason.
    assert out, (
        f"`cairn {flag}` printed NOTHING, so a ledger built from this output would agree with "
        f"anything"
    )
    return out


#: The client's two LEDGER flags. 🔴 PUBLIC SURFACE, BY DECISION: each exits 0 with its table on
#: stdout, and `README.md`'s verb section documents them. They were a declared divergence from the
#: Python client (which refused them at exit 2) until that client was retired; the decision that
#: retirement owed — document them, or gate them — was taken as "document", because they are what
#: this file and `checks.go-client-declares-its-verbs` read, and a gated flag would need a second
#: spelling of the same table.
LEDGER_FLAGS = ("-verbs", "-exit-codes")

#: The one place the Go client dispatches them, read as SOURCE rather than trusted. 🔴 THE PROBE SET
#: IS BUILT FROM THIS, NEVER FROM `LEDGER_FLAGS`: a first cut of this guard built its probes out of
#: its own declaration, so shrinking the tuple shrank what was measured and the mutant SURVIVED.
GO_CLIENT_MAIN = ROOT / "cmd" / "cairn" / "main.go"


def _ledger_flags_from_source() -> set[str]:
    text = GO_CLIENT_MAIN.read_text(encoding="utf-8")
    # The dispatch must still BE here, or a relocation would silently empty this set.
    assert "switch argv[0] {" in text, (
        f"{GO_CLIENT_MAIN} no longer contains the `switch argv[0]` ledger-flag dispatch. If it "
        f"moved, this discovery now returns nothing and the comparison below goes vacuous — point "
        f"GO_CLIENT_MAIN at wherever it went."
    )
    found = set(re.findall(r'case "(-[A-Za-z0-9-]+)":', text))
    assert found, (
        f"no single-dash `case` literal found in {GO_CLIENT_MAIN}; the discovery is broken, and an "
        f"empty set compares equal to an empty declaration"
    )
    return found


def test_the_ledger_flags_are_exactly_the_declared_set(go_client):
    """🔴 NO THIRD SINGLE-DASH FLAG MAY ANSWER 0 UNDECLARED. A token that used to be refused at
    exit 2 starting to answer 0 with output on stdout changes the CLI contract, so the set is pinned,
    not the wording. Three operands, two discovered: what `cmd/cairn/main.go` dispatches, what this
    file declares, and what the binary actually does when handed each probe — the source's flags,
    one `-<verb>` per verb (the `-routes`-shaped mistake), and the words such a flag tends to be
    called. `-h` is excluded by name: it is the help flag, and answers 0 by design.

    ⚠ THE LIMIT, STATED: a future flag dispatched somewhere OTHER than that switch is invisible to
    the source half; the probe half still sees it if its spelling is among the probes.

    ⚠ INVARIANT GUARD, NOT REGRESSION COVERAGE: no defect ever added a third flag.
    """
    from_source = _ledger_flags_from_source()
    assert from_source == set(LEDGER_FLAGS), (
        f"the Go client's ledger-flag dispatch and this file's declaration disagree.\n"
        f"  dispatched in {GO_CLIENT_MAIN.relative_to(ROOT)}: {sorted(from_source)}\n"
        f"  declared here:                    {sorted(LEDGER_FLAGS)}"
    )
    probes = set(from_source)
    probes |= {f"-{row.split()[0]}" for row in _lines(go_client, "-verbs")}
    probes |= {"-routes", "-version", "-json", "-cache", "-help", "-ledger", "-codes", "-verb"}
    answering, broken = set(), []
    for probe in sorted(probes):
        proc = subprocess.run([go_client, probe], capture_output=True, text=True)
        if proc.returncode == 0:
            answering.add(probe)
            if not proc.stdout.strip():
                broken.append(f"{probe}: exits 0 with an EMPTY stdout")
    # The positive control on the probe loop: a harness that could not observe an answering flag
    # would report an empty set, and an empty set compares equal to an empty declaration.
    assert answering, "no probe answered 0 — the probe loop is measuring nothing"
    assert not broken, "\n  ".join(broken)
    assert answering == set(LEDGER_FLAGS), (
        f"the set of single-dash flags answering 0 MOVED: {sorted(answering)}, declared "
        f"{sorted(LEDGER_FLAGS)}. Declare a new one here and in README.md, or stop accepting it."
    )


def test_the_go_clients_verbs_are_EXACTLY_the_ledgers(go_client):
    """🔴 BOTH DIRECTIONS, AND THE WRITE FLAG. `cairn -verbs` prints the table the dispatcher is
    built from (`client.Verbs()`); the ledger declares every capability. A verb with no row is an
    undeclared capability; a row with no verb is a promised capability that was deleted; a flipped
    write flag turns an unreachable store's exit 7 into 3."""
    from testlib.capability_ledger import ledger_verbs, parse_verbs_table, verb_problems

    go_verbs = parse_verbs_table(_lines(go_client, "-verbs"))
    problems = verb_problems(ledger_verbs(), go_verbs)
    assert not problems, "\n  ".join(problems)
    # 🔴 THE POSITIVE CONTROL ON THE DISCOVERY, A PIN AND NOT A FLOOR: both sides truncated in
    # agreement would satisfy the equality above. `==` reds when the set grows as well as when it
    # shrinks, so a legitimate verb addition is sent here to move the number in the same commit.
    # It is deliberately NOT derived from either side.
    assert len(go_verbs) == 28, (  # 23 + `refs` + `parse` + `fold` (#326) + `hostid` (#333) + `arc-memberships`
        f"discovered {len(go_verbs)} verb(s): {sorted(go_verbs)}. If a verb was ADDED, move this "
        f"number in the same commit; if one was LOST from both the binary and the ledger at once, "
        f"the equality above cannot see it and this is the only line that can."
    )


@pytest.fixture(scope="module")
def go_server(tmp_path_factory) -> str:
    if shutil.which("go") is None:
        pytest.skip(GO_MISSING)
    binary = str(tmp_path_factory.mktemp("cairn-go-server-ledger") / "cairn-server")
    proc = subprocess.run(
        ["go", "build", "-C", str(ROOT), "-o", binary, "./cmd/cairn-server"],
        capture_output=True, text=True,
    )
    if proc.returncode != 0:
        pytest.fail(f"the Go server did not build, so its route ledger cannot be read:\n"
                    f"{proc.stderr}")
    return binary


def test_the_go_servers_routes_are_EXACTLY_the_ledgers_and_the_corpus(go_server):
    """🔴 THE ROUTE TRIANGLE, READ OUT OF THE RUNNING BINARY. `cairn-server -routes` must equal the
    routes the capability ledger names AND the routes the conformance corpus addresses — three
    operands, each declared or discovered independently. (`internal/api`'s
    `TestTheRouteLedgerMatchesTheConformanceCorpus` holds the corpus edge in-process; this is the
    only place all three are read at once.)"""
    from conformance import cases as cases_mod
    from testlib.capability_ledger import ledger_route_names, route_problems

    go_routes = set(_lines(go_server, "-routes"))
    problems = route_problems(ledger_route_names(), go_routes)
    corpus_routes = cases_mod.addressed_routes(cases_mod.load_corpus())
    if corpus_routes != go_routes:
        problems.append(
            f"the conformance corpus addresses {sorted(corpus_routes ^ go_routes)} differently "
            f"from what the Go server declares"
        )
    assert not problems, "\n  ".join(problems)


def test_the_go_clients_exit_codes_keep_the_shared_set_at_0_and_9(go_client):
    """THE DOCUMENTED `{0, 9}` OVERLAP, computed over the binary's own two tables, failing in both
    directions. (The retired Python client's ledger computed the same intersection over ITS codes;
    this one is the Go side's, and since the retirement the only one.)
    """
    rows = _lines(go_client, "-exit-codes")
    client: dict[str, int] = {}
    doctor: dict[str, int] = {}
    for row in rows:
        side, name, value = row.split()
        target = client if side == "client" else doctor
        assert side in ("client", "doctor"), f"unparseable row {row!r}"
        target[name] = int(value)

    assert len(client) >= 9 and len(doctor) >= 3, (
        f"discovered {len(client)} client and {len(doctor)} doctor codes; a truncated read would "
        f"pass the intersection below vacuously"
    )
    shared = set(doctor.values()) & set(client.values())
    assert shared == {0, 9}, (
        f"the Go side's shared exit-code set is {sorted(shared)}, not [0, 9]. GROWN means a new "
        f"overlap nobody documented — and it can have arrived from either side; SHRUNK means the 9 "
        f"was renumbered and the comment that states the overlap is now false."
    )
    # 🔴 1 AND 2 MUST BOTH STAY CLEAR OF DOCTOR'S CODES, and the intersection above is blind to 1:
    # it is not a client code, so an `EXIT_DOCTOR_* = 1` leaves the shared set at {0, 9}. A doctor
    # code of 1 is indistinguishable from a crash, and one of 2 from a usage error.
    for name, value in doctor.items():
        assert value not in (1, 2), (
            f"the Go doctor code {name}={value} collides with the interpreter's crash code or "
            f"with a usage error, which no caller can tell apart"
        )
