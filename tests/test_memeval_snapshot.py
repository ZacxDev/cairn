"""The frozen-snapshot harness (design `plan-cairn-v1-phase3-slim-curated.md` §6.2): a snapshot's
identity is checked rather than trusted, the l0 arm reads a copy of the PINNED cache and cannot be
re-pointed, the l2 arms refuse a snapshot nothing is serving, every record carries the corpus it was
answered on, the gates refuse repeats taken on different corpora, `--repeats` defaults to 6, and a
question's `stratum` is checked against what was measured. No model, no runtime, no private data.
"""
from __future__ import annotations

import io
import json
import os
import subprocess
import sys
import tarfile
from pathlib import Path

import pytest

from memeval import arms as A
from memeval import backends as B
from memeval import cli
from memeval import report as R
from memeval import runner as RU
from memeval import snapshot as S
from memeval import verify as V

from test_memeval_harness import QIDS, _cmp, _rep, _sh


# ------------------------------------------------------------------ fixtures

def _l0_tar(tmp_path, entries=None, top="home") -> Path:
    entries = entries or {".cache/subsystem-store/alpha-notes/kelp.md": "the kelp relay retries 3 times\n",
                          ".config/subsystem-store/env": "CAIRN_TOKEN=frozen-snapshot-placeholder\n"}
    p = tmp_path / "l0-src.tar"
    with tarfile.open(p, "w") as t:
        for name, text in entries.items():
            data = text.encode()
            ti = tarfile.TarInfo(f"{top}/{name}")
            ti.size = len(data)
            t.addfile(ti, io.BytesIO(data))
    return p


def _snap(tmp_path, name="snap", **over) -> S.Snapshot:
    src = tmp_path / f"{name}-src"
    src.mkdir()
    arch = src / "archive.tar"
    arch.write_bytes(b"pretend archive " + name.encode())
    kw = {"created": "2000-01-02T00:00:00Z", "cutoff": "2000-01-01T00:00:00Z", "l0_root": "home"}
    kw.update(over)
    S.freeze(tmp_path / name, {"l0": _l0_tar(src), "l2-archive": arch}, **kw)
    return S.load(tmp_path / name)


# ------------------------------------------------------------------ identity

def test_the_id_is_the_manifest_hash_and_moves_with_any_input(tmp_path):
    a = _snap(tmp_path, "a")
    b = _snap(tmp_path, "b")                                   # a different archive byte string
    c = _snap(tmp_path, "c", cutoff="2000-01-01T12:00:00Z")    # the same bytes, another cutoff
    assert len(a.id) == 16 and int(a.id, 16) >= 0
    assert len({a.id, b.id, c.id}) == 3
    assert a.identity() == {"id": a.id, "created": "2000-01-02T00:00:00Z", "cutoff": "2000-01-01T00:00:00Z"}
    assert stat_mode(a.root) == 0o700 and all(stat_mode(f) == 0o600 for f in a.root.iterdir())


def stat_mode(p: Path) -> int:
    return p.stat().st_mode & 0o777


def test_a_hand_edited_manifest_that_kept_its_id_is_refused(tmp_path):
    snap = _snap(tmp_path)
    m = snap.root / S.MANIFEST
    body = json.loads(m.read_text())
    body["cutoff"] = "2000-06-01T00:00:00Z"                     # the id left as it was
    m.write_text(json.dumps(body))
    with pytest.raises(S.SnapshotError, match="does not match its body"):
        S.load(snap.root)


def test_an_altered_artifact_is_refused_by_size_always_and_by_hash_with_full(tmp_path):
    snap = _snap(tmp_path)
    arch = snap.artifact("l2-archive")
    arch.write_bytes(arch.read_bytes() + b"!")
    with pytest.raises(S.SnapshotError, match="bytes, the manifest says"):
        S.load(snap.root)
    snap = _snap(tmp_path, "same-size")
    arch = snap.artifact("l2-archive")
    data = bytearray(arch.read_bytes())
    data[0] ^= 1                                                # same size, different bytes
    arch.write_bytes(bytes(data))
    S.load(snap.root)                                           # the cheap check cannot see it…
    with pytest.raises(S.SnapshotError, match="sha256 does not match"):
        S.load(snap.root, full=True)                            # …the full one does


def test_freeze_refuses_a_root_inside_a_git_work_tree_and_unknown_artifact_names(tmp_path):
    repo = tmp_path / "repo"
    (repo / ".git").mkdir(parents=True)
    tar = _l0_tar(tmp_path)
    kw = {"created": "x", "cutoff": "y", "l0_root": "home"}
    with pytest.raises(S.SnapshotError, match="git work tree"):
        S.freeze(repo / "snap", {"l0": tar}, **kw)
    with pytest.raises(S.SnapshotError, match="must be `l0` or start"):
        S.freeze(tmp_path / "s1", {"l0": tar, "archive": tar}, **kw)
    with pytest.raises(S.SnapshotError, match="needs an `l0`"):
        S.freeze(tmp_path / "s2", {"l2-x": tar}, **kw)
    with pytest.raises(S.SnapshotError, match="top level"):
        S.freeze(tmp_path / "s3", {"l0": tar}, **{**kw, "l0_root": "cache"})


def test_l0_copy_is_a_fresh_read_only_extraction_and_checks_the_tarball_hash(tmp_path):
    snap = _snap(tmp_path)
    one = S.l0_copy(snap, tmp_path / "c1")
    two = S.l0_copy(snap, tmp_path / "c2")
    kelp = ".cache/subsystem-store/alpha-notes/kelp.md"
    assert one != two and one.name == "home" and (one / kelp).read_text() == "the kelp relay retries 3 times\n"
    assert stat_mode(one / kelp) == 0o444
    t = snap.artifact("l0")
    data = bytearray(t.read_bytes())
    data[-1] ^= 1                                               # tar padding: size unchanged
    t.write_bytes(bytes(data))
    with pytest.raises(S.SnapshotError, match="l0 tarball's sha256"):
        S.l0_copy(snap, tmp_path / "c3")


def test_served_vouches_only_for_THIS_snapshot_and_a_LIVE_process(tmp_path):
    snap = _snap(tmp_path)
    env = tmp_path / "client.env"
    with pytest.raises(S.SnapshotError, match="nothing is serving"):
        S.served(snap)
    env.write_text("CAIRN_UI_URL=http://127.0.0.1:1\n")
    S.write_served(snap, os.getpid(), env, "http://127.0.0.1:1")
    assert S.served(snap)["client_env"] == str(env)
    other = _snap(tmp_path, "other")
    (other.root / S.SERVED).write_text((snap.root / S.SERVED).read_text())    # a stale copy
    with pytest.raises(S.SnapshotError, match="names snapshot"):
        S.served(other)
    dead = subprocess.Popen(["true"])
    dead.wait()
    S.write_served(snap, dead.pid, env, "u")
    with pytest.raises(S.SnapshotError, match="is not running"):
        S.served(snap)
    S.write_served(snap, os.getpid(), tmp_path / "missing.env", "u")
    with pytest.raises(S.SnapshotError, match="does not exist"):
        S.served(snap)


# ------------------------------------------------------------------ the shim

def _env_tool(tmp_path) -> list[str]:
    f = tmp_path / "env_tool.py"
    f.write_text("import os, sys\nprint('ARGV', sys.argv[1:])\n"
                 "print('HOME', os.environ.get('HOME'), 'CFG', os.environ.get('CAIRN_CONFIG'))\n")
    return [sys.executable, str(f)]


def test_the_l0_shim_reads_the_PINNED_home_offline_and_the_log_verbs_get_only_the_l2_config(tmp_path):
    tc = A.ToolCommands(cairn=_env_tool(tmp_path), env={"HOME": "/real-home"}, l0_home="/pinned/home",
                        log_env={"CAIRN_CONFIG": "/l2.env"})
    b = A.make_shims(tmp_path / "bin", "both", tc)
    out = _sh(b, "cairn search kelp").stdout
    assert "ARGV ['search', '--no-sync', 'kelp']" in out
    assert "HOME /pinned/home CFG /pinned/home/.config/subsystem-store/env" in out
    log = _sh(b, "cairn log search kelp").stdout
    assert "HOME /real-home CFG /l2.env" in log, "the log verbs read the served L2, never the frozen l0 home"
    # nothing can precede the verb, so a pre-verb `--cache` cannot re-point the curated verbs
    r = _sh(b, "cairn --cache /real-home/.cache/subsystem-store search kelp")
    assert r.returncode == 2 and "ARGV" not in r.stdout


def test_without_a_snapshot_the_l0_shim_reads_the_real_home(tmp_path):
    b = A.make_shims(tmp_path / "bin", "l0", A.ToolCommands(cairn=_env_tool(tmp_path), env={"HOME": "/h"}))
    out = _sh(b, "cairn search kelp").stdout
    assert "ARGV ['search', '--no-sync', 'kelp']" in out and "HOME /h CFG None" in out


# ------------------------------------------------------------------ run --snapshot / --repeats

@pytest.fixture
def capture_runs(monkeypatch):
    seen = []

    def fake(qs, arms, models, cfg, budget, conc=3):
        seen.append({"out": cfg.out, "budget": budget, "snapshot": cfg.snapshot, "l0_home": cfg.tools.l0_home,
                     "log_env": dict(cfg.tools.log_env),
                     "home_exists": bool(cfg.tools.l0_home) and Path(cfg.tools.l0_home, ".cache").is_dir()})
        return []
    monkeypatch.setattr(RU, "run_all", fake)
    return seen


def _qf(tmp_path):
    qf = tmp_path / "q.jsonl"
    qf.write_text(json.dumps({"id": "q0", "question": "q"}) + "\n")
    return qf


def _tool(tmp_path) -> str:
    t = tmp_path / "cairn-tool"
    t.write_text("#!/bin/sh\n")
    t.chmod(0o755)
    return str(t)


def test_run_defaults_to_SIX_repeats_each_in_its_own_dir_under_one_total_budget(tmp_path, capture_runs):
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "o"), "--arms", "l0",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--budget", "3"]) == 0
    assert [c["out"] for c in capture_runs] == [tmp_path / "o" / f"rep-{k}" for k in range(1, 7)]
    assert all(c["budget"] == 3 for c in capture_runs)      # nothing spent yet: the whole cap each time
    assert all(c["snapshot"] is None for c in capture_runs)
    capture_runs.clear()
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "one"), "--arms", "l0",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--repeats", "1"]) == 0
    assert [c["out"] for c in capture_runs] == [tmp_path / "one"]


def test_the_budget_is_shared_across_repeats(tmp_path, capture_runs):
    out = tmp_path / "o"
    (out / "rep-1").mkdir(parents=True)
    (out / "rep-1" / "q0.l0.haiku.json").write_text(json.dumps({"cost": 1.25}))
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(out), "--arms", "l0",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--budget", "3", "--repeats", "2"]) == 0
    assert [round(c["budget"], 2) for c in capture_runs] == [3.0, 1.75]


def test_run_with_a_snapshot_pins_l0_and_records_the_identity(tmp_path, capture_runs):
    snap = _snap(tmp_path)
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "o"), "--arms", "l0",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--repeats", "2",
                     "--snapshot", str(snap.root)]) == 0
    assert [c["snapshot"] for c in capture_runs] == [snap.identity()] * 2
    assert all(c["home_exists"] and c["l0_home"].endswith("/home") for c in capture_runs)
    assert capture_runs[0]["log_env"] == {}, "an l0-only run needs no L2 server and gets no L2 credential"
    assert not Path(capture_runs[0]["l0_home"]).exists(), "the l0 copy is removed when the run ends"


def test_an_l2_arm_on_a_snapshot_nothing_serves_is_refused_before_any_run(tmp_path, capture_runs, capsys):
    snap = _snap(tmp_path)
    for arm in ("l2", "both"):
        assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / arm), "--arms", arm,
                         "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--snapshot", str(snap.root)]) == 2
        assert "nothing is serving" in capsys.readouterr().err
    assert capture_runs == []
    env = tmp_path / "client.env"
    env.write_text("x")
    S.write_served(snap, os.getpid(), env, "u")
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "ok"), "--arms", "both",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--snapshot", str(snap.root),
                     "--repeats", "1"]) == 0
    assert capture_runs[0]["log_env"] == {"CAIRN_CONFIG": str(env), "MEMEVAL_SNAPSHOT_ID": snap.id}


def test_a_tampered_snapshot_is_refused_by_run(tmp_path, capture_runs, capsys):
    snap = _snap(tmp_path)
    snap.artifact("l2-archive").write_bytes(b"")
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "o"), "--arms", "l0",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--snapshot", str(snap.root)]) == 2
    assert "refusing" in capsys.readouterr().err and capture_runs == []


def test_every_record_carries_the_corpus_it_was_answered_on(tmp_path, monkeypatch):
    monkeypatch.setattr(B, "run_claude", lambda *a, **k: ({"rc": 0, "result": "r", "cost": 0.01, "turns": 1,
                                                           "wall_s": 1.0, "is_error": False}, []))
    ident = {"id": "00112233aabbccdd", "created": "c", "cutoff": "u"}
    for snap, out in ((ident, tmp_path / "frozen"), (None, tmp_path / "live")):
        cfg = RU.RunConfig(out=out, scratch_root=tmp_path / "s", tools=A.ToolCommands(), snapshot=snap)
        out.mkdir()
        RU.run_one({"id": "q0", "question": "q"}, "none", B.resolve_model("haiku"), cfg, tmp_path / "bin",
                   RU.Budget(1))
        assert json.loads((out / "q0.none.haiku.json").read_text())["snapshot"] == snap


# ------------------------------------------------------------------ repeat dirs

def test_expand_repeats_orders_numerically_and_refuses_an_ambiguous_dir(tmp_path):
    out = tmp_path / "o"
    for k in (1, 2, 10):
        (out / f"rep-{k}").mkdir(parents=True)
    (out / "rep-x").mkdir()
    assert cli.expand_repeats([out]) == [out / "rep-1", out / "rep-2", out / "rep-10"]
    plain = tmp_path / "plain"
    plain.mkdir()
    assert cli.expand_repeats([plain]) == [plain]
    (out / "q0.l0.m.json").write_text(json.dumps({"key": "q0.l0.m", "qid": "q0", "arm": "l0", "model": "m"}))
    with pytest.raises(SystemExit, match="both run records"):
        cli.expand_repeats([out])


# ------------------------------------------------------------------ the gates

def _tag(repeats, ids):
    return [[{**r, "snapshot": None if i is None else {"id": i}} for r in rep] for rep, i in zip(repeats, ids)]


def test_compare_refuses_repeats_answered_on_different_corpora():
    assert R.gate_compare(_tag(_cmp(), ["aaaa", "aaaa"]), QIDS).code == 0
    for ids in (["aaaa", "bbbb"], ["aaaa", None]):
        res = R.gate_compare(_tag(_cmp(), ids), QIDS)
        assert res.code == 2 and "different corpora" in res.why, ids
    res = R.gate_compare(_tag(_cmp(), ["aaaa", "aaaa"]), QIDS)
    assert "corpus: snapshot aaaa" in R.render_compare(res)
    assert "corpus: LIVE" in R.render_compare(R.gate_compare(_cmp(), QIDS))


def test_baseline_and_spread_gate_refuse_mixed_corpora_and_the_baseline_records_its_own():
    reps = [_rep(l0=2, none=0), _rep(l0=3, none=0)]
    assert R.make_baseline(_tag(reps, ["aaaa", "aaaa"]), QIDS)["snapshot"] == "aaaa"
    with pytest.raises(ValueError, match="different corpora"):
        R.make_baseline(_tag(reps, ["aaaa", "bbbb"]), QIDS)
    base = R.make_baseline(reps, QIDS)
    code, rows = R.gate_spread(_tag(reps, ["aaaa", None]), QIDS, base, 1)
    assert code == 2 and "different corpora" in rows[0].why


# ------------------------------------------------------------------ strata

def _q(qid, stratum, tokens, prov):
    return {"id": qid, "category": "episodic", "question": "q", "gold": "g", "stale_answer": None,
            "wrong_answer": "w", "cairn_tokens": tokens, "provenance": prov, "answer_in_cairn": None,
            "stratum": stratum}


CORPUS = [("alpha-notes/kelp.md", "the kelp relay retries 3 times")]
SESS = [{"session": "s1", "quote": "x"}]
CAIRN = [{"cairn": "alpha-notes/kelp.md", "quote": "kelp relay"}]


@pytest.mark.parametrize("stratum,tokens,prov,problem", [
    ("l0-unique", ["kelp", "3 times"], CAIRN, None),
    ("l0-trap", ["kelp"], SESS, None),
    ("l0-absent", ["heron"], SESS, None),
    ("both", ["kelp"], SESS + CAIRN, None),
    ("l0-absent", ["kelp"], SESS, "needs answer_in_cairn=False, measured True"),
    ("l0-unique", ["heron"], CAIRN, "needs answer_in_cairn=True, measured False"),
    ("l0-trap", ["kelp"], CAIRN, "needs a session provenance"),
    ("l0-unique", ["kelp"], SESS, "needs a cairn provenance"),
    ("l1-only", ["kelp"], SESS, "stratum='l1-only'"),
])
def test_a_stratum_must_agree_with_what_was_measured(stratum, tokens, prov, problem):
    row = V.check([_q("q0", stratum, tokens, prov)], CORPUS)[0]
    assert row["stratum"] == stratum
    if problem is None:
        assert row["schema"] == []
    else:
        assert any(problem in s for s in row["schema"]), row["schema"]


def test_a_question_without_a_stratum_is_still_valid():
    q = _q("q0", None, ["kelp"], SESS)
    del q["stratum"]
    assert V.check([q], CORPUS)[0]["schema"] == []


def test_the_report_breaks_results_down_by_stratum_when_the_set_has_them():
    qs = {f"q{i}": {"id": f"q{i}", "category": "episodic", "stratum": s}
          for i, s in enumerate(["l0-trap", "l0-trap", "l0-absent", "both"])}
    recs = [{"qid": f"q{i}", "arm": "l2", "model": "m", "label": lab, "cost": 0.0, "turns": 1, "wall_s": 1.0,
             "snapshot": {"id": "aaaa"}} for i, lab in enumerate(["correct", "wrong", "correct", "correct"])]
    out = R.render(recs, qs, per_question=False)
    assert "### Stratum x arm" in out
    assert "| l0-trap / l2 | 2 | 1 (50%)" in out and "| l0-absent / l2 | 1 | 1 (100%)" in out
    assert out.startswith("corpus: snapshot aaaa")
    del qs["q0"]["stratum"], qs["q1"]["stratum"], qs["q2"]["stratum"], qs["q3"]["stratum"]
    assert "Stratum x arm" not in R.render(recs, qs, per_question=False)


# ------------------------------------------------------------------ a reader the agent cannot run

def _script(tmp_path, name, shebang):
    f = tmp_path / name
    f.write_text(f"{shebang}\nprint('hi')\n")
    f.chmod(0o755)
    return str(f)


def test_a_reader_whose_env_shebang_the_AGENT_PATH_cannot_resolve_is_refused_before_any_run(tmp_path, capsys,
                                                                                          monkeypatch):
    """`run` refuses a wrapped tool that would fail EVERY call on the agent's PATH (measured: a clamp
    script with `#!/usr/bin/env python3` answered "No such file or directory" to all 11 l2 calls of a
    smoke run, which still recorded rc 0)."""
    monkeypatch.setattr(B, "run_claude", lambda *a, **k: pytest.fail("a model run started"))
    bad = _script(tmp_path, "clamp.py", "#!/usr/bin/env memeval-no-such-interpreter")
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "o"), "--arms", "l2",
                     "--models", "haiku", "--cairn-cmd", _tool(tmp_path), "--cairn-log-cmd", bad, "--repeats", "1"]) == 2
    err = capsys.readouterr().err
    assert "memeval-no-such-interpreter` is not on the agent's PATH" in err
    assert not (tmp_path / "o").exists()


def test_a_binary_has_no_shebang_to_resolve():
    sh = os.path.realpath("/bin/sh")
    assert A._env_shebang(Path(sh)) is None
    A.check_tools(["l2"], A.ToolCommands(cairn=[sh]), Path("/nonexistent-shim-root"), agent_path="/nonexistent")


def test_the_shebang_check_resolves_on_the_agent_path_not_this_shell(tmp_path):
    s = _script(tmp_path, "r.sh", "#!/usr/bin/env -S sh -e")
    A.check_tools(["l2"], A.ToolCommands(cairn=[s]), tmp_path / "shims", agent_path=B.SYSTEM_PATH)   # sh is there
    with pytest.raises(A.Refused, match="not on the agent's PATH"):
        A.check_tools(["l2"], A.ToolCommands(cairn=[s]), tmp_path / "shims", agent_path=str(tmp_path / "empty"))
    # with an absolute interpreter in FRONT, argv[0] is the interpreter and the script is not inspected
    py = _script(tmp_path, "c.py", "#!/usr/bin/env memeval-no-such-interpreter")
    A.check_tools(["l2"], A.ToolCommands(cairn=[sys.executable, py]), tmp_path / "shims", agent_path=B.SYSTEM_PATH)
