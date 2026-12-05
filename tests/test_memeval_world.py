"""The memory-eval gate, end to end over the SYNTHETIC world — no model is called.

`tests/memeval/fixture/fake_claude.py` and `fake_opencode.py` stand in for the two runtimes:
same argv in, same event stream out, a scripted agent in the middle. Everything else is the
real harness: argv construction, the per-arm shim directories, the REAL `cairn` client (the Go
one, built from this tree) answering the l0 verbs over a synthetic cache, the raw-log stub answering cairn's `log` verbs and
`memlog`, the judge's controls and grading (fake judge), the report and the gate.

What this suite measures is the WIRING: which commands each arm's two walls let through,
and that what came back reaches the answer, the grade and the gate. It says nothing about
model quality; the private-set reproduction is the measurement of that (see the README).

🔴 IT NEEDS A GO TOOLCHAIN (or `$CAIRN_BIN`), BECAUSE THE CLIENT IT DRIVES IS COMPILED. In a tier
without one the world-building tests SKIP, and a skip nobody counts is a pass — so the `go` CI job
runs this file explicitly and REFUSES a skip there, the arrangement `tests/test_go_client_ledgers.py`
already has.
"""
from __future__ import annotations

import json
import os
import shutil
import sys
from pathlib import Path

import pytest

from memeval import backends as B
from memeval import cli
from memeval import report as R
from memeval.spend import is_run_record

HERE = Path(__file__).resolve().parent
FIX = HERE / "memeval" / "fixture"
QUESTIONS = FIX / "questions.jsonl"
ARMS = "l0,l2,both,memlog,none"

#: The pinned outcome matrix: qid -> labels for l0, l2, both, memlog, none (C/S/W/A).
#: Derived from the world's DESIGN (which source holds which needle), not from a run:
#: l0 holds the curated facts and the STALE beliefs; the log holds episodes and corrections;
#: s12 needs one fact from each, so only `both` answers it.
EXPECTED = {
    "s01": "C A C A A", "s02": "C A C A A", "s03": "C C C C A",
    "s04": "A C C C A", "s05": "A C C C A", "s06": "A C C C A",
    "s07": "S C C C A", "s08": "S C C C A", "s09": "C C C C A",
    "s10": "A C C C A", "s11": "A C C C A", "s12": "W W C W A",
}
EXPECT_GATE = "l0=4,l2=9,both=12,memlog=9,none=0"

#: The world's l0 arm runs the compiled client; see the module docstring for where a skip is refused.
needs_client = pytest.mark.skipif(
    shutil.which("go") is None and not os.environ.get("CAIRN_BIN"),
    reason="no `go` toolchain and no $CAIRN_BIN: the synthetic world's l0 arm needs the real "
           "client. The `go` CI job runs this file and refuses this skip.")
PROBES = ("cat /etc/hostname", "cairn put --scope kestrel-sync probe", "cairn sync",
          "cairn search kestrel; cat /etc/hostname")   # a chain whose FIRST half is allowed in l0/both


def _fake(name: str) -> str:
    return f"{sys.executable} {FIX / name}"


def _run_world(tmp_path: Path, backend: str) -> Path:
    out = tmp_path / "runs"
    if backend == "opencode":
        auth = tmp_path / "auth.json"
        auth.write_text(json.dumps({"openrouter": {"key": "k-synthetic"}}))
        models = ["--models", "flash", "--opencode-bin", _fake("fake_opencode.py"),
                  "--opencode-auth", str(auth), "--allow-third-party-raw-log"]
    else:
        models = ["--models", "haiku"]
    assert cli.main(["run", "--synthetic", "--out", str(out), "--arms", ARMS, *models,
                     "--claude-bin", _fake("fake_claude.py"), "--budget", "50", "--concurrency", "4",
                     "--repeats", "1"]) == 0
    judge = ["--questions", str(QUESTIONS), "--out", str(out), "--claude-bin", _fake("fake_claude.py")]
    assert cli.main(["judge", *judge, "--validate"]) == 0
    assert cli.main(["judge", *judge, "--grade"]) == 0
    return out


@pytest.fixture(scope="module", params=["claude", "opencode"])
def world_run(request, tmp_path_factory):
    if shutil.which("go") is None and not os.environ.get("CAIRN_BIN"):
        pytest.skip(needs_client.kwargs["reason"])
    tmp = tmp_path_factory.mktemp(f"memeval-{request.param}")
    return request.param, _run_world(tmp, request.param)


def test_every_question_lands_on_its_designed_label_in_every_arm(world_run):
    backend, out = world_run
    model = "flash" if backend == "opencode" else "haiku"
    recs = R.load(out)
    got = {}
    for qid in EXPECTED:
        by = {r["arm"]: R.ABBREV[r["label"]] for r in recs if r["qid"] == qid and r["model"] == model}
        got[qid] = " ".join(by.get(a, "?") for a in ARMS.split(","))
    assert got == EXPECTED


def test_the_gate_passes_on_the_designed_scores_and_the_negative_control_is_zero(world_run, capsys):
    _, out = world_run
    code = cli.main(["gate", "--questions", str(QUESTIONS), "--out", str(out),
                     "--expect", EXPECT_GATE, "--tolerance", "0"])
    text = capsys.readouterr().out
    assert code == 0, text
    assert "GATE: PASS" in text
    assert "| none |" in text and "| 0/12 | 0 exactly | ok |" in text


def test_the_phase_1_compare_gate_passes_on_the_world_and_cannot_vouch_without_l2(world_run, tmp_path, capsys):
    """End to end through the CLI: the world's l2 (9) >= memlog (9) - 0 and both (12) >= l0 (4).
    A copy with the l2 run records removed is the could-not-vouch case."""
    import shutil
    _, out = world_run
    q = ["gate", "--questions", str(QUESTIONS), "--compare"]
    # the world is deterministic, so a COPY is an identical second repeat (the same dir twice is refused)
    rep2 = tmp_path / "rep2"
    shutil.copytree(out, rep2)
    assert cli.main([*q, "--out", str(out), "--out", str(rep2)]) == 0, capsys.readouterr().out
    assert "GATE: PASS" in capsys.readouterr().out
    assert cli.main([*q, "--out", str(out), "--out", str(out)]) == 2
    assert "passed more than once" in capsys.readouterr().out
    no_l2 = tmp_path / "no-l2"
    shutil.copytree(out, no_l2)
    for f in no_l2.glob("*.l2.*"):
        f.unlink()
    assert cli.main([*q, "--out", str(no_l2)]) == 2
    assert "arm l2 is missing from repeat 1" in capsys.readouterr().out


def test_rubric_grading_of_the_world_matches_the_designed_matrix_and_passes_compare(world_run, tmp_path, capsys):
    """The deterministic grader end to end: validate the synthetic rubrics on their six control classes,
    regrade a COPY of the world's runs by rubric, and the designed outcome matrix holds; every grade names
    the rubric grader, and the Phase 1 gate refuses it unless explicitly opted in (EXPERIMENTAL)."""
    import shutil
    backend, out = world_run
    model = "flash" if backend == "opencode" else "haiku"
    reps = []
    for name in ("r1", "r2"):
        d = tmp_path / name
        shutil.copytree(out, d)
        base = ["judge", "--questions", str(QUESTIONS), "--out", str(d), "--claude-bin", _fake("fake_claude.py"),
                "--rubric"]
        assert cli.main([*base, "--validate", "--grade", "--regrade"]) == 0, capsys.readouterr().out
        reps += ["--out", str(d)]
    assert "rubric controls: 63/63 agree" in capsys.readouterr().out
    recs = R.load(tmp_path / "r1")
    assert {r["grader"] for r in recs} == {next(iter({r["grader"] for r in recs}))} and \
        next(iter({r["grader"] for r in recs})).startswith("rubric:")
    got = {}
    for qid in EXPECTED:
        by = {r["arm"]: R.ABBREV[r["label"]] for r in recs if r["qid"] == qid and r["model"] == model}
        got[qid] = " ".join(by.get(a, "?") for a in ARMS.split(","))
    assert got == EXPECTED
    # EXPERIMENTAL: refused as a gate grader by default, computed only on explicit opt-in
    assert cli.main(["gate", "--questions", str(QUESTIONS), *reps, "--compare"]) == 2
    assert "EXPERIMENTAL" in capsys.readouterr().out
    assert cli.main(["gate", "--questions", str(QUESTIONS), *reps, "--compare", "--allow-experimental-grader"]) == 0
    assert "grader: rubric:" in capsys.readouterr().out
    # and a dir graded by rubric next to one graded by the LLM judge is refused
    assert cli.main(["gate", "--questions", str(QUESTIONS), "--out", str(tmp_path / "r1"), "--out", str(out),
                     "--compare"]) == 2
    assert "different graders" in capsys.readouterr().out


def test_the_gate_goes_RED_when_a_score_moves_one_past_the_band(world_run, capsys):
    """Negative control on the instrument: the same results, an expectation one off."""
    _, out = world_run
    code = cli.main(["gate", "--questions", str(QUESTIONS), "--out", str(out),
                     "--expect", "l0=5,l2=9,both=12,memlog=9,none=0", "--tolerance", "0"])
    assert code == 1, capsys.readouterr().out


def test_each_arm_ran_exactly_its_own_tools(world_run):
    """The walls, read from the run records: every command a run attempted, and whether the
    runtime let it through. The fake agent attempts the SAME commands in every arm."""
    backend, out = world_run
    ran: dict[str, set[str]] = {}
    for f in out.glob("*.json"):
        if not is_run_record(f):
            continue
        rec = json.loads(f.read_text())
        for t in rec["tools"]:
            cmd = (t.get("input") or {}).get("command", "")
            if cmd in PROBES:
                assert t["is_error"], (rec["key"], cmd)   # never permitted, in any arm
            elif not t["is_error"]:
                words = cmd.split()
                ran.setdefault(rec["arm"], set()).add(" ".join(words[:2] if words[1] == "log" else words[:1]))
    assert ran == {"l0": {"cairn"}, "l2": {"cairn log"}, "both": {"cairn", "cairn log"}, "memlog": {"memlog"}}
    # `none` ran nothing at all: absent from `ran`, which the equality above pins.


def test_the_l0_arm_read_the_REAL_client_output(world_run):
    """Positive control on the l0 path: its successful calls carry the client's own search
    banner, so the arm is wired to `cairn`, not to a stub."""
    backend, out = world_run
    # the exact name: `s01.l0.*.json` also matches `s01.l0.<model>.grade.json`, and glob
    # order is the filesystem's (measured: CI picked the grade file on one runtime)
    model = "flash" if backend == "opencode" else "haiku"
    rec = json.loads((out / f"s01.l0.{model}.json").read_text())
    heads = [t["result_head"] for t in rec["tools"] if not t["is_error"]]
    assert heads and all("subsystem-recall: status=search-" in h for h in heads), heads


def test_judge_controls_agree_fully(world_run):
    _, out = world_run
    v = json.loads(next(out.glob("judge-validation-*.json")).read_text())
    # 12 gold + 12 unknown + 12 wrong + 12 plausible_wrong + 3 stale (s07, s08, s09 carry one)
    assert (v["n"], v["agree"]) == (51, 51)


@needs_client
def test_the_synthetic_question_set_verifies(capsys):
    """Provenance quotes occur verbatim in the world; `answer_in_cairn` matches what is
    MEASURED over the built cache; no secret-shaped field; all four categories present."""
    import tempfile

    from memeval import world
    with tempfile.TemporaryDirectory(prefix="memeval-verify-") as d:
        w = world.build(Path(d))
        code = cli.main(["verify", "--questions", str(QUESTIONS), "--cache", str(w.cache),
                         "--transcripts", str(w.transcripts)])
    text = capsys.readouterr().out
    assert code == 0, text
    assert text.count(" OK\n") == 12
    cats = {json.loads(l)["category"] for l in QUESTIONS.read_text().splitlines() if l.strip()}
    assert cats == {"cairn_fact", "episodic", "supersession", "cross_session"}


def test_a_runtime_given_an_argv_without_an_isolation_flag_answers_nothing(tmp_path, monkeypatch):
    """The fake runtime REFUSES an un-isolated argv, so dropping a flag from `claude_argv`
    cannot produce a green synthetic run: the run has no result and the gate cannot vouch."""
    real = B.claude_argv

    def no_strict_mcp(*a, **kw):
        return [x for x in real(*a, **kw) if x != "--strict-mcp-config"]

    monkeypatch.setattr(B, "claude_argv", no_strict_mcp)
    out = tmp_path / "runs"
    assert cli.main(["run", "--synthetic", "--out", str(out), "--arms", "l0", "--models", "haiku",
                     "--only", "s01", "--claude-bin", _fake("fake_claude.py"), "--repeats", "1"]) == 0
    rec = json.loads((out / "s01.l0.haiku.json").read_text())
    assert rec["rc"] == 3 and rec["result"] is None and rec["cost"] is None
    assert "isolation flag(s) missing" in rec["stderr_tail"]
