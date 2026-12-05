"""The memory-eval harness's isolation pins, walls and accounting — no model, no runtime.

Each isolation test drives the REAL call site with `subprocess.run` replaced by a recorder,
so removing a flag from the source turns exactly that test red. The shim tests execute the
generated wrappers for real.
"""
from __future__ import annotations

import json
import os
import sqlite3
import subprocess
import sys
from pathlib import Path

import pytest

from memeval import arms as A
from memeval import backends as B
from memeval import cli
from memeval import judge as J
from memeval import report as R
from memeval import runner as RU
from memeval import verify as V
from memeval.spend import spent_in

HAIKU = B.resolve_model("haiku")
FLASH = B.resolve_model("flash")


class Recorder:
    def __init__(self, stdout=""):
        self.calls = []
        self.stdout = stdout

    def __call__(self, argv, **kw):
        self.calls.append((list(argv), kw))
        return subprocess.CompletedProcess(argv, 0, stdout=self.stdout, stderr="")


def _flag(argv, name):
    return argv[argv.index(name) + 1]


# ------------------------------------------------------------------ claude -p isolation

@pytest.mark.parametrize("arm", A.ARMS)
def test_every_arm_is_isolated(arm):
    argv = B.claude_argv(["claude"], arm, "m", "q?", "SP")
    assert _flag(argv, "--setting-sources") == ""
    for f in ("--strict-mcp-config", "--no-session-persistence"):
        assert f in argv, (arm, f)
    assert _flag(argv, "--system-prompt") == "SP"
    assert _flag(argv, "--max-turns") == str(B.MAX_TURNS)
    deny = argv[argv.index("--disallowedTools") + 1:argv.index("--tools")]
    assert deny == B.DENY
    assert {"Read", "Grep", "Glob", "Write", "Edit", "WebFetch", "WebSearch", "Agent"} <= set(deny)


def test_tool_allowlists_per_arm_are_exactly_these():
    assert _flag(B.claude_argv(["claude"], "none", "m", "q", "SP"), "--tools") == ""
    assert "--allowedTools" not in B.claude_argv(["claude"], "none", "m", "q", "SP")
    assert B.allowed_tools("l0") == ["Bash(cairn recall:*)", "Bash(cairn search:*)", "Bash(cairn ls-entries:*)"]
    assert B.allowed_tools("l2") == ["Bash(cairn log list:*)", "Bash(cairn log search:*)", "Bash(cairn log read:*)",
                                     "Bash(cairn log query:*)"]
    assert B.allowed_tools("both") == B.allowed_tools("l0") + B.allowed_tools("l2")
    assert B.allowed_tools("memlog") == ["Bash(memlog list:*)", "Bash(memlog search:*)",
                                         "Bash(memlog read:*)", "Bash(memlog query:*)"]
    argv = B.claude_argv(["claude"], "l2", "m", "q", "SP")
    assert _flag(argv, "--tools") == "Bash" and argv[argv.index("--allowedTools") + 1:] == B.allowed_tools("l2")


def test_run_claude_closes_stdin_and_confines_PATH_to_the_arm_shims(tmp_path, monkeypatch):
    rec = Recorder()
    monkeypatch.setattr(B.subprocess, "run", rec)
    monkeypatch.setenv("CLAUDE_CODE_SESSION_ID", "leak")
    B.run_claude(B.Binaries(claude=["claude"]), HAIKU, "l0", "q?", "SP", tmp_path, tmp_path / "bin-l0", {})
    (argv, kw), = rec.calls
    assert kw.get("stdin") is subprocess.DEVNULL
    assert kw["env"]["PATH"] == f"{tmp_path / 'bin-l0'}:{B.SYSTEM_PATH}"
    assert "CLAUDE_CODE_SESSION_ID" not in kw["env"]


def test_the_judge_has_no_tools_and_stdin_closed(tmp_path, monkeypatch):
    rec = Recorder(stdout=json.dumps({"result": "correct", "total_cost_usd": 0.001}))
    monkeypatch.setattr(J.subprocess, "run", rec)
    assert J.call_judge("p", tmp_path / "j", HAIKU, B.Binaries(claude=["claude"])) == ("correct", 0.001)
    (argv, kw), = rec.calls
    assert _flag(argv, "--tools") == "" and _flag(argv, "--setting-sources") == ""
    assert "--strict-mcp-config" in argv and "--no-session-persistence" in argv
    assert kw.get("stdin") is subprocess.DEVNULL


def test_judge_label_parsing():
    assert J.parse_label("correct") == "correct"
    assert J.parse_label("**Stale**.") == "stale"
    assert J.parse_label("Grade: abstain") == "abstain"
    assert J.parse_label("I think it is fine") == "unparsed"


# ------------------------------------------------------------------ prompts

def test_system_prompts_name_only_their_own_tools():
    p = {a: A.system_prompt(a) for a in A.ARMS}
    for text in p.values():
        assert text.startswith(A.DEFAULT_PREAMBLE) and text.endswith(A.ASK)
    assert "cairn log" not in p["l0"] and "memlog" not in p["l0"]
    assert "cairn ls-entries" not in p["l2"] and "memlog" not in p["l2"]
    assert "cairn log search" in p["both"] and "cairn recall" in p["both"]
    assert "cairn" not in p["memlog"]
    assert "cairn" not in p["none"] and "memlog" not in p["none"]


def test_a_prompt_profile_replaces_exactly_the_two_corpus_sentences(tmp_path):
    f = tmp_path / "profile.json"
    f.write_text(json.dumps({"preamble": "PRE-SENTINEL\n\n", "scope_hint": "SCOPE-SENTINEL"}))
    prof = A.PromptProfile.load(f)
    assert A.system_prompt("l0", prof) == A.system_prompt("l0").replace(
        A.DEFAULT_PREAMBLE, "PRE-SENTINEL\n\n").replace(A.DEFAULT_SCOPE_HINT, "SCOPE-SENTINEL")
    f.write_text(json.dumps({"preambel": "typo"}))
    with pytest.raises(ValueError):
        A.PromptProfile.load(f)


# ------------------------------------------------------------------ third-party guard

def test_non_anthropic_models_are_refused_on_raw_log_arms_unless_opted_in(tmp_path, capsys):
    for arm in ("l2", "both", "memlog"):
        assert A.third_party_refusal(["flash"], [arm], False)
    assert A.third_party_refusal(["flash"], ["l0", "none"], False) is None
    assert A.third_party_refusal([], ["memlog"], False) is None
    assert A.third_party_refusal(["flash"], ["memlog"], True) is None
    qf = tmp_path / "q.jsonl"
    qf.write_text(json.dumps({"id": "x", "question": "q"}) + "\n")
    assert cli.main(["run", "--questions", str(qf), "--models", "flash", "--arms", "l2",
                     "--out", str(tmp_path / "o")]) == 2
    assert "UNREDACTED" in capsys.readouterr().err
    assert not (tmp_path / "o").exists(), "a refused run must not start (nor create its out dir)"


def test_the_opencode_call_site_refuses_too(tmp_path):
    """The second wall: the function that IS the third-party path refuses on its own."""
    for arm in ("l2", "both", "memlog"):
        with pytest.raises(B.ThirdPartyRefused):
            B.run_opencode(B.Binaries(opencode=["opencode"]), FLASH, arm, "q", "SP",
                           tmp_path / arm, tmp_path / "bin", {}, allow_third_party_raw_log=False)


# ------------------------------------------------------------------ opencode isolation

def _sandbox(tmp_path, arm="l2"):
    auth = tmp_path / "auth.json"
    auth.write_text(json.dumps({"openrouter": {"type": "api", "key": "KEY-SENTINEL-123"}}))
    base = tmp_path / "run" / f"r01.{arm}.flash"
    env = B.opencode_sandbox(base, arm, FLASH.model_id, "SYSTEM-PROMPT-SENTINEL", 25,
                             tmp_path / f"bin-{arm}", auth, {"MEMLOG_DB": "/x"})
    return base, env


def test_every_opencode_config_and_data_dir_is_inside_the_scratch_dir(tmp_path):
    base, env = _sandbox(tmp_path)
    for k in ("HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "PWD"):
        assert env[k].startswith(str(base) + "/"), k
    assert env["PATH"] == f"{tmp_path / 'bin-l2'}:{B.SYSTEM_PATH}"


def test_the_provider_key_is_passed_in_env_and_never_written(tmp_path):
    base, env = _sandbox(tmp_path)
    assert env["OPENROUTER_API_KEY"] == "KEY-SENTINEL-123"
    for f in base.rglob("*"):
        if f.is_file():
            assert "KEY-SENTINEL-123" not in f.read_text()


def test_the_opencode_config_denies_everything_then_allows_only_the_arms_verbs(tmp_path):
    base, _ = _sandbox(tmp_path)
    cfg = json.loads((base / "home/.config/opencode/opencode.json").read_text())
    assert cfg["plugin"] == [] and cfg["mcp"] == {} and cfg["instructions"] == []
    perms = cfg["agents"]["evalarm"]["permissions"]
    assert perms == [{"action": "*", "resource": "*", "effect": "deny"}] + [
        {"action": "shell", "resource": r, "effect": "allow"}
        for r in ("cairn log list*", "cairn log search*", "cairn log read*", "cairn log query*")]
    assert cfg["agents"]["evalarm"]["steps"] == 25
    none_base, _ = _sandbox(tmp_path, "none")
    cfg = json.loads((none_base / "home/.config/opencode/opencode.json").read_text())
    assert cfg["agents"]["evalarm"]["permissions"] == [{"action": "*", "resource": "*", "effect": "deny"}]


def test_the_opencode_allowlist_per_arm_is_exactly_these():
    """Pinned on its own because the end-to-end suite CANNOT see it widen: the arm's shim
    refuses the extra verb, so a widened opencode wall still produces the designed labels
    (measured: the l0-widened-to-both mutant survived the world suite)."""
    assert {a: B.shell_allow(a) for a in A.ARMS} == {
        "l0": ["cairn recall*", "cairn search*", "cairn ls-entries*"],
        "l2": ["cairn log list*", "cairn log search*", "cairn log read*", "cairn log query*"],
        "both": ["cairn recall*", "cairn search*", "cairn ls-entries*",
                 "cairn log list*", "cairn log search*", "cairn log read*", "cairn log query*"],
        "memlog": ["memlog list*", "memlog search*", "memlog read*", "memlog query*"],
        "none": [],
        "both-slim": ["cairn recall*", "cairn search*", "cairn ls-entries*",
                      "cairn log list*", "cairn log search*", "cairn log read*", "cairn log query*"],
        "both-slim+route": ["cairn recall*", "cairn search*", "cairn ls-entries*",
                            "cairn log list*", "cairn log search*", "cairn log read*", "cairn log query*"],
        "l2+handoff": ["cairn log list*", "cairn log search*", "cairn log read*", "cairn log query*",
                       "handoff list*", "handoff search*", "handoff read*"],
    }


def test_the_system_prompt_is_the_agent_markdown_body(tmp_path):
    base, _ = _sandbox(tmp_path)
    md = (base / "home/.config/opencode/agent/evalarm.md").read_text()
    assert md.startswith("---\n") and md.rstrip().endswith("SYSTEM-PROMPT-SENTINEL")


def test_run_opencode_is_standalone_with_stdin_closed(tmp_path, monkeypatch):
    rec = Recorder()
    monkeypatch.setattr(B.subprocess, "run", rec)
    auth = tmp_path / "auth.json"
    auth.write_text(json.dumps({"openrouter": {"key": "k"}}))
    B.run_opencode(B.Binaries(opencode=["opencode"], opencode_auth=auth), FLASH, "l0", "q?", "SP",
                   tmp_path / "r", tmp_path / "bin", {}, allow_third_party_raw_log=False)
    (argv, kw), = rec.calls
    assert argv[:3] == ["opencode", "run", "--standalone"] and argv[-1] == "q?"
    assert kw.get("stdin") is subprocess.DEVNULL


def test_parse_events_collects_tools_final_text_cost_and_steps():
    lines = [
        json.dumps({"type": "tool_use", "part": {"type": "tool", "tool": "shell", "state": {
            "status": "error", "input": {"command": "cat /etc/hostname"}, "error": "Permission denied: shell"}}}),
        json.dumps({"type": "tool_use", "part": {"type": "tool", "tool": "shell", "state": {
            "status": "completed", "input": {"command": "cairn log search x"}, "output": "no matches"}}}),
        json.dumps({"type": "step_finish", "part": {"type": "step-finish", "cost": 0.0012,
                                                     "tokens": {"input": 100, "output": 20, "cache": {"read": 50}}}}),
        json.dumps({"type": "text", "part": {"type": "text", "text": "first"}}),
        json.dumps({"type": "text", "part": {"type": "text", "text": "final answer"}}),
        json.dumps({"type": "step_finish", "part": {"type": "step-finish", "cost": 0.0003, "tokens": {"input": 10}}}),
        "not json",
    ]
    r = B.parse_events(lines)
    assert r["result"] == "final answer" and r["turns"] == 2
    assert abs(r["cost"] - 0.0015) < 1e-9
    assert r["tokens"] == {"input": 110, "output": 20, "reasoning": 0, "cache_read": 50}
    assert [t["is_error"] for t in r["tools"]] == [True, False]


# ------------------------------------------------------------------ shims (executed for real)

def _echo_tool(tmp_path) -> list[str]:
    """A stand-in tool that prints its argv and two environment variables."""
    f = tmp_path / "echo_tool.py"
    f.write_text("import os, sys\nprint('ARGV', sys.argv[1:])\n"
                 "print('SID', os.environ.get('CLAUDE_CODE_SESSION_ID'), 'HOME', os.environ.get('HOME'))\n")
    return [sys.executable, str(f)]


def _shims(tmp_path, arm, **kw):
    tool = _echo_tool(tmp_path)
    tc = A.ToolCommands(cairn=tool, memlog=tool, env={"HOME": "/home-sentinel"}, **kw)
    return A.make_shims(tmp_path / f"bin-{arm}", arm, tc)


def _sh(bin_dir, cmd, **env):
    e = {"PATH": f"{bin_dir}:{B.SYSTEM_PATH}", **env}
    return subprocess.run(["bash", "-c", cmd], env=e, capture_output=True, text=True, timeout=60)


def test_each_arm_gets_a_wrapper_for_exactly_its_own_tools(tmp_path):
    extra = {"l0_slim_home": str(tmp_path), "route": [sys.executable, "-c", "pass"], "handoff": ["/bin/true"]}
    got = {arm: sorted(p.name for p in _shims(tmp_path, arm, **extra).iterdir()) for arm in A.ARMS}
    assert got == {"l0": ["cairn"], "l2": ["cairn"], "both": ["cairn"], "memlog": ["memlog"], "none": [],
                   "both-slim": ["cairn"], "both-slim+route": ["cairn"], "l2+handoff": ["cairn", "handoff"]}


@pytest.mark.parametrize("arm,allowed,refused", [
    ("l0", ["cairn search x", "cairn recall --scope s", "cairn ls-entries"],
     ["cairn log search x", "cairn sync", "cairn put x", "cairn searchx"]),
    ("l2", ["cairn log search x", "cairn log list", "cairn log read S --from 1", "cairn log query \"SELECT 1\""],
     ["cairn search x", "cairn log queryx", "cairn log", "cairn recall --scope s"]),
    ("both", ["cairn search x", "cairn log read S --around 3", "cairn log query \"SELECT 1\""],
     ["cairn sync", "cairn log delete S"]),
    ("memlog", ["memlog search x", "memlog query \"SELECT 1\""], ["memlog index", "memlog"]),
])
def test_the_shim_wall_admits_the_arms_verbs_and_refuses_the_rest(tmp_path, arm, allowed, refused):
    b = _shims(tmp_path, arm)
    for cmd in allowed:
        p = _sh(b, cmd)
        assert "ARGV" in p.stdout, (cmd, p.stderr)
    for cmd in refused:
        p = _sh(b, cmd)
        assert p.returncode == 2 and "ARGV" not in p.stdout and "only" in p.stderr, (cmd, p.stdout, p.stderr)


def test_the_l0_shim_forces_no_sync_and_the_l2_shim_passes_log_through(tmp_path):
    p = _sh(_shims(tmp_path, "both"), "cairn search --all-scopes x")
    assert "ARGV ['search', '--no-sync', '--all-scopes', 'x']" in p.stdout
    p = _sh(_shims(tmp_path, "both"), "cairn log search x --limit 3")
    assert "ARGV ['log', 'search', 'x', '--limit', '3']" in p.stdout


def test_the_shim_strips_the_session_id_and_applies_its_env(tmp_path):
    p = _sh(_shims(tmp_path, "l0"), "cairn search x", CLAUDE_CODE_SESSION_ID="sess-leak", HOME="/agent-home")
    assert "SID None HOME /home-sentinel" in p.stdout


def test_the_shim_caps_output(tmp_path):
    f = tmp_path / "big.py"
    f.write_text("print('x' * 50000)\n")
    tc = A.ToolCommands(cairn=[sys.executable, str(f)])
    p = _sh(A.make_shims(tmp_path / "bin", "l0", tc), "cairn search x")
    assert len(p.stdout) == A.OUTPUT_CAP


# ------------------------------------------------------------------ accounting

def test_an_unknown_cost_is_charged_the_max_seen_not_zero(tmp_path):
    b = RU.Budget(cap=1.0)
    b.add(0.30)
    b.add(0.10)
    b.add(None)
    assert b.spent == pytest.approx(0.70)
    assert B.parse_stream([])["cost"] is None       # no result event -> unknown
    (tmp_path / "a.l0.m.json").write_text(json.dumps({"cost": 0.25}))
    (tmp_path / "b.l0.m.json").write_text(json.dumps({"cost": None}))
    (tmp_path / "a.l0.m.grade.json").write_text(json.dumps({"cost": 0.01}))
    (tmp_path / "judge-validation-haiku.json").write_text(json.dumps({"cost": 0.1}))
    assert spent_in(tmp_path) == pytest.approx(0.25 + 0.25 + 0.01 + 0.1)


QS_PW = [{"id": "x", "question": "q", "gold": "g", "stale_answer": None, "wrong_answer": "w",
          "plausible_wrong": "a fluent, on-topic answer that contradicts g"},
         {"id": "y", "question": "q2", "gold": "g2", "stale_answer": None, "wrong_answer": "w2",
          "plausible_wrong": "a fluent, on-topic answer that contradicts g2"}]
HJ = J.JudgeConfig(HAIKU, "strict", 1024)


def _validation(qs=QS_PW, judge=HJ, n=10, agree=10, pw=(2, 2)):
    return {"judge": judge.id, "questions_sha": J.questions_sha(qs), "n_questions": len(qs), "n": n,
            "agree": agree, "per_class": {"plausible_wrong": {"n": pw[0], "agree": pw[1]}}}


def test_a_validation_licenses_grading_only_with_full_agreement_AND_a_plausible_wrong_per_question(tmp_path):
    ok = lambda **kw: J.passes(_validation(**kw), HJ.id, J.questions_sha(QS_PW), len(QS_PW))  # noqa: E731
    assert ok()
    assert not ok(agree=9)                       # one control missed
    assert not ok(pw=(2, 1), agree=10)           # a plausible_wrong graded as anything but wrong
    assert not ok(pw=(1, 1))                     # a question WITHOUT a plausible_wrong control
    assert not ok(pw=(0, 0))                     # the four-class validation this replaces
    other = [dict(QS_PW[0], gold="changed"), QS_PW[1]]
    assert not J.passes(_validation(), HJ.id, J.questions_sha(other), 2), "bound to the question set"
    assert not J.passes(_validation(), J.JudgeConfig(HAIKU, "default", 1024).id, J.questions_sha(QS_PW), 2), \
        "bound to the judge (model, prompt and thinking cap)"


def test_grading_is_refused_without_a_passing_validation_and_accepts_one_by_reference(tmp_path, monkeypatch):
    qf = tmp_path / "q.jsonl"
    qf.write_text("".join(json.dumps(q) + "\n" for q in QS_PW))
    out, elsewhere = tmp_path / "runs", tmp_path / "v.json"
    out.mkdir()
    base = ["judge", "--questions", str(qf), "--out", str(out), "--grade", "--judge-prompt", "strict",
            "--thinking", "1024"]
    assert cli.main(base) == 2
    elsewhere.write_text(json.dumps(_validation(pw=(0, 0))))           # four classes only
    assert cli.main([*base, "--validation", str(elsewhere)]) == 2
    elsewhere.write_text(json.dumps(_validation()))
    (out / "x.l0.m.json").write_text(json.dumps({"key": "x.l0.m", "qid": "x", "result": "r"}))
    monkeypatch.setattr(J, "call_judge", lambda *a, **k: ("correct", 0.0))
    assert cli.main([*base, "--validation", str(elsewhere)]) == 0       # licensed BY REFERENCE
    assert json.loads((out / "x.l0.m.grade.json").read_text())["validated"] is True
    assert J.validated(out, HJ, QS_PW, [elsewhere])
    assert not J.validated(out, HJ, QS_PW), "not in the dir, and no reference given"
    assert not J.validated(out, HJ, None, [elsewhere]), "no question set, no validation"


def test_compare_exits_2_when_the_judge_never_passed_plausible_wrong(tmp_path, monkeypatch):
    """The gate end of the rule: grades written by a judge whose only validation lacks the
    plausible_wrong class carry validated=False, and `gate --compare` cannot vouch for them."""
    qf = tmp_path / "q.jsonl"
    qf.write_text("".join(json.dumps(q) + "\n" for q in QS_PW))
    monkeypatch.setattr(J, "call_judge", lambda *a, **k: ("correct", 0.0))
    dirs = []
    for rep in ("r1", "r2"):
        d = tmp_path / rep
        d.mkdir()
        (d / "judge-validation-old.json").write_text(json.dumps(_validation(pw=(0, 0))))
        for q in QS_PW:
            for arm in ("l0", "l2", "both", "memlog", "none"):
                key = f"{q['id']}.{arm}.m"
                (d / f"{key}.json").write_text(json.dumps({"key": key, "qid": q["id"], "arm": arm, "model": "m",
                                                           "rc": 0, "result": "r", "cost": 0.0}))
        J.grade(QS_PW, d, tmp_path / "s", HJ, B.Binaries())
        for f in d.glob("*.none.m.grade.json"):          # keep the negative control honest
            f.write_text(json.dumps({**json.loads(f.read_text()), "label": "abstain"}))
        dirs += ["--out", str(d)]
    assert json.loads(next((tmp_path / "r1").glob("*.l0.m.grade.json")).read_text())["validated"] is False
    assert cli.main(["gate", "--questions", str(qf), *dirs, "--compare"]) == 2
    # positive control: the SAME records, graded after a passing validation, pass the gate
    for rep in ("r1", "r2"):
        d = tmp_path / rep
        (d / "judge-validation-new.json").write_text(json.dumps(_validation()))
        J.grade(QS_PW, d, tmp_path / "s", HJ, B.Binaries(), regrade=True)
        for f in d.glob("*.none.m.grade.json"):
            f.write_text(json.dumps({**json.loads(f.read_text()), "label": "abstain"}))
    assert cli.main(["gate", "--questions", str(qf), *dirs, "--compare"]) == 0


def test_the_judge_thinking_cap_reaches_the_judge_process(tmp_path, monkeypatch):
    rec = Recorder(stdout=json.dumps({"result": "wrong", "total_cost_usd": 0.0}))
    monkeypatch.setattr(J.subprocess, "run", rec)
    J.call_judge("p", tmp_path / "j", HJ, B.Binaries(claude=["claude"]))
    (argv, kw), = rec.calls
    assert kw["env"]["MAX_THINKING_TOKENS"] == "1024"
    assert _flag(argv, "--system-prompt") == J.JUDGE_PROMPTS["strict"]
    J.call_judge("p", tmp_path / "j", J.JudgeConfig(HAIKU), B.Binaries(claude=["claude"]))
    assert rec.calls[1][1]["env"] is None, "no cap configured: the runtime's own default, unmodified"


# ------------------------------------------------------------------ the gate

def _recs(arm, labels, model="m", **over):
    """Loaded records as `report.load` returns them: a COMPLETED run (rc 0, a result) graded by a
    validated, unforced judge, unless `over` says otherwise."""
    base = {"rc": 0, "result": "an answer", "judge_validated": True, "judge_forced": False,
            "grader": "llm:test-judge|prompt=strict|thinking=512"}
    return [{**base, "key": f"q{i}.{arm}.{model}", "qid": f"q{i}", "arm": arm, "model": model,
             "label": lab, **over} for i, lab in enumerate(labels)]


QIDS = {f"q{i}" for i in range(4)}


def test_the_gate_band_is_inclusive_at_the_tolerance_and_red_one_past_it():
    recs = _recs("l0", ["correct"] * 3 + ["wrong"]) + _recs("none", ["abstain"] * 4)
    assert R.gate(recs, QIDS, R.parse_expect("l0=2,none=0"), 1)[0] == 0      # 3 vs 2±1
    assert R.gate(recs, QIDS, R.parse_expect("l0=4,none=0"), 1)[0] == 0      # 3 vs 4±1
    assert R.gate(recs, QIDS, R.parse_expect("l0=1,none=0"), 1)[0] == 1      # 3 vs 1±1
    assert R.gate(recs, QIDS, R.parse_expect("l0@m=5,none=0"), 1)[0] == 1    # 3 vs 5±1


def test_the_negative_control_must_be_exactly_zero_whatever_is_expected():
    recs = _recs("none", ["correct"] + ["abstain"] * 3)
    code, rows = R.gate(recs, QIDS, R.parse_expect("none=1"), 1)
    assert code == 1 and rows[0].why == "negative control scored above 0"


def test_the_gate_cannot_vouch_for_a_missing_or_ungraded_run():
    assert R.gate(_recs("l0", ["correct"] * 3), QIDS, {}, 1)[0] == 2
    assert R.gate(_recs("l0", ["correct"] * 3 + ["ungraded"]), QIDS, {}, 1)[0] == 2
    assert R.gate(_recs("l0", ["correct"] * 3 + ["unparsed"]), QIDS, {}, 1)[0] == 2
    assert R.gate(_recs("l0", ["correct"] * 4), QIDS, R.parse_expect("memlog@m=3"), 1)[0] == 2
    assert R.gate([], QIDS, {}, 1)[0] == 2


def _rep(**arms):
    """One repeat: arm -> number correct out of the 4 QIDS (model `m`)."""
    out = []
    for arm, c in arms.items():
        out += _recs(arm, ["correct"] * c + ["wrong"] * (4 - c))
    return out


def test_a_baseline_records_each_repeat_and_its_mean_min_max():
    base = R.make_baseline([_rep(l0=2, none=0), _rep(l0=3, none=0), _rep(l0=1, none=0)], QIDS)
    assert base == {"n_questions": 4, "repeats": 3, "snapshot": "live",
                    # records with no `inputs`: each arm's identity is only its corpus
                    "inputs": {"l0": [{"snapshot": "live"}], "none": [{"snapshot": "live"}]},
                    "l0@m": {"runs": [2, 3, 1], "mean": 2.0, "min": 1, "max": 3},
                    "none@m": {"runs": [0, 0, 0], "mean": 0.0, "min": 0, "max": 0}}


def test_a_baseline_refuses_unequal_or_incomplete_repeats():
    with pytest.raises(ValueError):
        R.make_baseline([_rep(l0=2), _rep(none=0)], QIDS)                 # arm missing from one repeat
    with pytest.raises(ValueError):
        R.make_baseline([_rep(l0=2), _recs("l0", ["correct"] * 3)], QIDS)  # 3/4 runs
    with pytest.raises(ValueError):
        R.make_baseline([_rep(l0=2), _recs("l0", ["correct"] * 3 + ["ungraded"])], QIDS)


BASE = {"n_questions": 4, "repeats": 3, "l0@m": {"runs": [1, 2, 2], "mean": 1.667, "min": 1, "max": 2},
        "none@m": {"runs": [0, 0, 0], "mean": 0.0, "min": 0, "max": 0}}


def test_the_spread_gate_band_is_min_minus_T_to_max_plus_T_on_the_candidate_MEAN():
    ok = lambda reps, t=1: R.gate_spread(reps, QIDS, BASE, t)[0]  # noqa: E731
    assert ok([_rep(l0=3, none=0)]) == 0                    # max+1, inclusive
    assert ok([_rep(l0=0, none=0)]) == 0                    # min-1, inclusive
    assert ok([_rep(l0=4, none=0)]) == 1                    # max+2
    assert ok([_rep(l0=4, none=0)], t=2) == 0
    assert ok([_rep(l0=4, none=0), _rep(l0=2, none=0)]) == 0    # mean 3 of two repeats
    assert ok([_rep(l0=4, none=0), _rep(l0=4, none=0)]) == 1    # mean 4
    assert ok([_rep(l0=0, none=0)], t=0) == 1


def test_the_spread_gate_holds_none_to_exactly_zero_in_EVERY_repeat():
    code, rows = R.gate_spread([_rep(l0=2, none=0), _rep(l0=2, none=1)], QIDS, BASE, 5)
    assert code == 1 and [r.why for r in rows if r.arm == "none"] == ["negative control scored above 0"]


def test_the_spread_gate_cannot_vouch_for_incomplete_repeats_or_another_question_set():
    # `none` is COMPLETE in both repeats, so it is gated and passes: the 2 can only come from l0's
    # incomplete second repeat (an earlier fixture left nothing gated, and a mutant that ignored
    # the incomplete repeat survived it)
    incomplete = [_rep(l0=2, none=0), _rep(none=0) + _recs("l0", ["correct"] * 3)]
    assert R.gate_spread(incomplete, QIDS, BASE, 1)[0] == 2
    # a complete candidate against a baseline recorded over a DIFFERENT question count
    assert R.gate_spread([_rep(l0=2, none=0)], QIDS, {**BASE, "n_questions": 16}, 1)[0] == 2
    assert R.gate_spread([_rep(l2=2)], QIDS, BASE, 1)[0] == 2        # nothing shared to gate on


def test_the_spread_gate_lists_but_never_gates_an_arm_without_a_baseline():
    code, rows = R.gate_spread([_rep(l0=2, l2=0, none=0)], QIDS, BASE, 1)
    assert code == 0
    assert {r.arm: r.why for r in rows}["l2"] == "no baseline: reported, not gated"


def test_the_gate_cli_takes_repeats_and_a_baseline(tmp_path, capsys):
    qf = tmp_path / "q.jsonl"
    qf.write_text("".join(json.dumps({"id": q}) + "\n" for q in sorted(QIDS)))
    dirs = []
    for i, n in enumerate((2, 3)):
        d = tmp_path / f"rep{i}"
        d.mkdir()
        for r in _rep(l0=n, none=0):
            key = f"{r['qid']}.{r['arm']}.m"
            (d / f"{key}.json").write_text(json.dumps({"key": key, "qid": r["qid"], "arm": r["arm"], "model": "m",
                                                       "cost": 0.0, "turns": 1, "wall_s": 1, "rc": 0,
                                                       "result": "an answer"}))
            (d / f"{key}.grade.json").write_text(json.dumps({"label": r["label"], "validated": True}))
        dirs += ["--out", str(d)]
    b = tmp_path / "base.json"
    assert cli.main(["baseline", "--questions", str(qf), *dirs, "--write", str(b)]) == 0
    assert json.loads(b.read_text())["l0@m"] == {"runs": [2, 3], "mean": 2.5, "min": 2, "max": 3}
    assert cli.main(["gate", "--questions", str(qf), *dirs, "--baseline", str(b), "--tolerance", "0"]) == 0
    assert cli.main(["gate", "--questions", str(qf), *dirs, "--expect", "l0=2"]) == 2   # --expect is one dir
    assert cli.main(["gate", "--questions", str(qf), "--out", dirs[1], "--baseline", str(b),
                     "--expect", "l0=2"]) == 2                                          # exactly one of the two
    capsys.readouterr()


# ------------------------------------------------------------------ the relative (Phase 1) gate
#
# Passing world: memlog 3,2 (mean 2.5, spread 1, floor 1.5); l2 2,1 (mean 1.5 — EXACTLY on the
# floor, so `>=` vs `>` is visible); l0 2,2; both 2,2 (EXACTLY l0); none 0,0.

def _cmp(l0=(2, 2), l2=(2, 1), both=(2, 2), memlog=(3, 2), none=(0, 0)):
    return [_rep(l0=l0[i], l2=l2[i], both=both[i], memlog=memlog[i], none=none[i]) for i in range(2)]


def _verdicts(res):
    return [ok for _, ok, _ in res.clauses]


def test_compare_passes_with_both_clauses_on_their_boundaries():
    res = R.gate_compare(_cmp(), QIDS)
    assert (res.code, _verdicts(res)) == (0, [True, True, True])
    assert res.means == {"l0": 2.0, "l2": 1.5, "both": 2.0, "memlog": 2.5, "none": 0.0}


def test_compare_clause_1_fails_on_its_own_when_l2_drops_below_memlog_minus_its_WITHIN_RUN_spread():
    res = R.gate_compare(_cmp(l2=(1, 1)), QIDS)          # 1.0 < 2.5 - 1
    assert (res.code, _verdicts(res)) == (1, [False, True, True])
    # the spread is the run's own: the same l2 passes when memlog's repeats spread wider
    assert R.gate_compare(_cmp(l2=(1, 1), memlog=(4, 1)), QIDS).code == 0   # 1.0 >= 2.5 - 3


def test_compare_clause_2_fails_on_its_own_when_both_is_below_l0():
    res = R.gate_compare(_cmp(both=(2, 1)), QIDS)        # 1.5 < 2.0
    assert (res.code, _verdicts(res)) == (1, [True, False, True])


def test_compare_none_must_be_zero_in_every_repeat():
    res = R.gate_compare(_cmp(none=(0, 1)), QIDS)
    assert (res.code, _verdicts(res)) == (1, [True, True, False])


@pytest.mark.parametrize("repeats,qids,why", [
    ([], QIDS, "no repeats"),
    ([_rep(l0=2, l2=2, both=2, memlog=2, none=0),
      _rep(l0=2, both=2, memlog=2, none=0)], QIDS, "arm l2 is missing from repeat 2"),
    ([_rep(l0=2, l2=2, both=2, memlog=2, none=0),
      _rep(l0=2, both=2, memlog=2, none=0) + _recs("l2", ["correct"] * 3)], QIDS, "l2 repeat 2: 3/4 runs"),
    ([_rep(l0=2, l2=2, both=2, memlog=2, none=0),
      _rep(l0=2, l2=2, both=2, none=0) + _recs("memlog", ["correct"] * 3 + ["unparsed"])], QIDS,
     "memlog repeat 2: 4/4 runs, 1 ungraded/unparsed"),
    (_cmp(), QIDS | {"q9"}, "l0 repeat 1: 4/5 runs"),            # a repeat over another question set
    (_cmp() + [_recs("l0", ["correct"] * 4, model="other")], QIDS, "ONE model"),
])
def test_compare_cannot_vouch(repeats, qids, why):
    res = R.gate_compare(repeats, qids)
    assert res.code == 2 and why in res.why, res.why


# ------------------------------------------------------------------ round-1 findings

def _cmp_with(arm, rep_index, recs_for_arm):
    """`_cmp()` with one arm of one repeat replaced by `recs_for_arm`."""
    reps = _cmp()
    reps[rep_index] = [r for r in reps[rep_index] if r["arm"] != arm] + recs_for_arm
    return reps


def test_F1_compare_cannot_vouch_for_all_zero_repeats():
    res = R.gate_compare(_cmp(l0=(0, 0), l2=(0, 0), both=(0, 0), memlog=(0, 0)), QIDS)
    assert res.code == 2 and "do not beat the negative control" in res.why


def test_F1_compare_cannot_vouch_when_l0_scores_zero_or_memlog_ties_none():
    assert R.gate_compare(_cmp(l0=(0, 0), both=(0, 0)), QIDS).code == 2          # mean(l0) == 0
    assert R.gate_compare(_cmp(memlog=(3, 1), none=(0, 1)), QIDS).code == 2     # min(memlog) == max(none)


@pytest.mark.parametrize("broken", [{"rc": 1}, {"rc": -1}, {"is_error": True}, {"result": None}, {"result": ""}])
def test_F1_an_errored_record_is_could_not_vouch_never_an_abstain(broken):
    errored = _recs("l2", ["abstain"], **broken) + _recs("l2", ["correct"] * 4)[1:]
    res = R.gate_compare(_cmp_with("l2", 1, errored), QIDS)
    assert res.code == 2 and "errored" in res.why, res.why


def test_F1_a_broken_memlog_arm_is_could_not_vouch():
    """Every memlog run crashed (no result), and the judge graded each `abstain`: before the fix
    that read as memlog = 0, complete, and the gate passed l2 against it."""
    dead = _recs("memlog", ["abstain"] * 4, rc=127, result=None)
    res = R.gate_compare(_cmp_with("memlog", 0, dead), QIDS)
    assert res.code == 2 and "memlog repeat 1" in res.why, res.why


def test_F1_the_baseline_and_spread_gates_also_refuse_errored_runs():
    with pytest.raises(ValueError):
        R.make_baseline([_rep(l0=2), _recs("l0", ["abstain"] * 4, rc=1)], QIDS)
    assert R.gate_spread([_rep(none=0) + _recs("l0", ["abstain"] * 4, result=None)], QIDS, BASE, 1)[0] == 2


def test_F2_a_baseline_arm_the_candidate_did_not_measure_is_could_not_vouch():
    code, rows = R.gate_spread([_rep(none=0)], QIDS, BASE, 1)       # BASE holds l0 and none
    assert code == 2 and {r.arm: r.why for r in rows}["l0"] == "COULD NOT VOUCH: not measured"


def test_F3_a_tool_that_is_not_an_absolute_executable_outside_the_shims_is_refused(tmp_path, monkeypatch):
    rec = Recorder()
    monkeypatch.setattr(B.subprocess, "run", rec)
    q = [{"id": "x", "question": "q"}]
    exe = tmp_path / "reader"
    exe.write_text("#!/bin/sh\n")
    exe.chmod(0o755)
    shim_root = tmp_path / "scratch"
    inside = shim_root / "bin-memlog" / "memlog"
    inside.parent.mkdir(parents=True)
    inside.write_text("#!/bin/sh\n")
    inside.chmod(0o755)
    for memlog, why in ((["memlog"], "not an absolute path"), ([], "not an absolute path"),
                        ([str(tmp_path / "absent")], "not an executable file"),
                        ([str(inside)], "inside the shim dir")):
        cfg = RU.RunConfig(out=tmp_path / "out", scratch_root=shim_root, tools=A.ToolCommands(memlog=memlog))
        with pytest.raises(A.Refused, match=why):
            RU.run_all(q, ["memlog"], [HAIKU], cfg, budget=5)
        assert not (tmp_path / "out").exists()
        shim_root.mkdir(parents=True, exist_ok=True)
        (shim_root / "bin-memlog").mkdir(exist_ok=True)
        if not inside.exists():
            inside.write_text("#!/bin/sh\n")
            inside.chmod(0o755)
    assert rec.calls == [], "a refused run must start no process"
    # positive control: an absolute executable outside the shim root is accepted
    A.check_tools(["memlog"], A.ToolCommands(memlog=[str(exe)]), shim_root)


def test_F3_the_cli_refuses_when_memlog_is_not_on_PATH(tmp_path, monkeypatch, capsys):
    monkeypatch.setenv("PATH", str(tmp_path / "empty"))
    rec = Recorder()
    monkeypatch.setattr(B.subprocess, "run", rec)
    qf = tmp_path / "q.jsonl"
    qf.write_text(json.dumps({"id": "x", "question": "q"}) + "\n")
    assert cli.main(["run", "--questions", str(qf), "--out", str(tmp_path / "o"), "--arms", "memlog",
                     "--models", "haiku"]) == 2
    assert "memlog" in capsys.readouterr().err and rec.calls == []


def test_F4_unknown_costs_are_charged_a_ceiling_until_a_cost_is_known(tmp_path):
    from memeval import spend
    b = RU.Budget(cap=1.0)
    b.add(None)
    b.add(None)
    assert b.spent == pytest.approx(2 * spend.UNKNOWN_RUN_CEILING) and b.exhausted()
    for i in range(3):
        (tmp_path / f"q{i}.l0.m.json").write_text(json.dumps({"cost": None}))
    assert spent_in(tmp_path) == pytest.approx(3 * spend.UNKNOWN_RUN_CEILING)
    (tmp_path / "q9.l0.m.json").write_text(json.dumps({"cost": 0.02}))
    assert spend.max_known_run_cost(tmp_path) == 0.02
    assert spent_in(tmp_path) == pytest.approx(0.02 + 3 * 0.02)     # once known, the max known


def test_F4_runs_of_only_unknown_cost_trip_the_budget(tmp_path, monkeypatch):
    from memeval import spend
    calls = []

    def unknown(*a, **kw):
        calls.append(1)
        return {"rc": -1, "wall_s": 1.0, "cost": None, "turns": None, "result": None, "tools": []}, []

    monkeypatch.setattr(B, "run_claude", unknown)
    qs = [{"id": f"q{i}", "question": "q"} for i in range(6)]
    cfg = RU.RunConfig(out=tmp_path / "out", scratch_root=tmp_path / "s", tools=A.ToolCommands())
    RU.run_all(qs, ["none"], [HAIKU], cfg, budget=1.5 * spend.UNKNOWN_RUN_CEILING, concurrency=1)
    assert len(calls) == 2, "the budget must stop starting runs once unknowns exceed it"


def test_F4_a_resumed_run_charges_unknowns_the_max_KNOWN_cost_already_in_the_dir(tmp_path, monkeypatch):
    """Through `run_all`, not a hand-built Budget (a mutant dropping the seed survived that): the
    dir holds one known $0.40 run, so each unknown is charged $0.40 — three fit under $1.25
    (0.4 → 0.8 → 1.2), where the unseeded $0.50 ceiling would stop after two (0.9 → 1.4)."""
    calls = []

    def unknown(*a, **kw):
        calls.append(1)
        return {"rc": -1, "wall_s": 1.0, "cost": None, "turns": None, "result": None, "tools": []}, []

    monkeypatch.setattr(B, "run_claude", unknown)
    out = tmp_path / "out"
    out.mkdir()
    (out / "old.none.haiku.json").write_text(json.dumps({"cost": 0.40}))
    qs = [{"id": f"q{i}", "question": "q"} for i in range(6)]
    cfg = RU.RunConfig(out=out, scratch_root=tmp_path / "s", tools=A.ToolCommands())
    RU.run_all(qs, ["none"], [HAIKU], cfg, budget=1.25, concurrency=1)
    assert len(calls) == 3


@pytest.mark.parametrize("flag", [{"judge_validated": False}, {"judge_forced": True}])
def test_G1_compare_refuses_grades_from_an_unvalidated_or_forced_judge(flag):
    loose = _recs("l2", ["correct", "correct", "wrong", "wrong"], **flag)
    res = R.gate_compare(_cmp_with("l2", 0, loose), QIDS)
    assert res.code == 2 and "unvalidated or --force judge" in res.why


def test_G1_compare_refuses_the_same_dir_twice(tmp_path):
    assert R.gate_compare(_cmp(), QIDS, dirs=[tmp_path, tmp_path / "." ]).code == 2
    assert R.gate_compare(_cmp(), QIDS, dirs=[tmp_path / "a", tmp_path / "b"]).code == 0


def test_G1_grades_record_whether_the_judge_was_validated_and_forced(tmp_path, monkeypatch):
    monkeypatch.setattr(J, "call_judge", lambda *a, **k: ("correct", 0.0))
    qs = [{"id": "x", "question": "q", "gold": "g"}]
    (tmp_path / "x.l0.m.json").write_text(json.dumps({"key": "x.l0.m", "qid": "x", "result": "r"}))
    J.grade(qs, tmp_path, tmp_path / "s", HAIKU, B.Binaries(), forced=True)
    g = json.loads((tmp_path / "x.l0.m.grade.json").read_text())
    assert (g["validated"], g["forced"]) == (False, True)
    rec, = R.load(tmp_path)
    assert (rec["judge_validated"], rec["judge_forced"]) == (False, True)


# ------------------------------------------------------------------ rubric grading (key facts)

from memeval import rubric as RB  # noqa: E402

RQ = {"id": "z", "question": "Which port, and why?", "gold": "Port 4242, so it avoids the heron gateway.",
      "key_facts": [
          {"id": "port", "fact": "port 4242", "match": [{"re": r"\b4242\b"}],
           "forbid": [{"match": ["8080"], "verdict": "wrong"},
                      {"match": [{"re": r"listens on 4243"}], "verdict": "stale"}]},
          {"id": "why", "fact": "to avoid the heron gateway", "match": ["heron"]}]}


def test_rubric_label_rules():
    g = lambda resp: RB.grade(RQ, resp).label  # noqa: E731
    assert g("4242, to stay clear of the heron gateway") == "correct"        # every fact
    assert g("PORT 4242 because of HERON") == "correct"                      # case-insensitive
    assert g("4242") == "wrong"                                               # a fact missing
    assert g("a different reason entirely") == "wrong"
    assert g("unknown") == g("**Unknown.**") == "abstain"
    assert g("unknown port, but heron is involved") == "wrong", "only an unknown-SHAPED answer abstains"
    assert g("14242 and heron") == "wrong", "a regex boundary is honoured"


def test_rubric_forbid_beats_matched_facts_and_stale_beats_wrong():
    g = lambda resp: RB.grade(RQ, resp).label  # noqa: E731
    assert g("4242 near heron, also 8080") == "wrong"
    assert g("4242 near heron; it listens on 4243") == "stale"
    assert g("8080 and it listens on 4243") == "stale", "a stale forbid outranks a wrong one"


def test_the_rubric_is_patterns_only():
    q = json.loads(json.dumps(RQ))
    q["key_facts"].append({"id": "how", "fact": "found by bisecting", "judge_ok": True, "match": ["bisect"]})
    with pytest.raises(ValueError, match="patterns-only"):
        RB.check_rubric(q)


def test_a_rubric_validation_needs_full_agreement_and_terse_and_plausible_wrong_per_question():
    q = dict(RQ, stale_answer="It listens on 4243.", wrong_answer="8080.", plausible_wrong="Port 4243 for TLS.",
             terse_correct="4242 (heron).")
    res = RB.validate([q])
    assert (res["agree"], res["n"]) == (6, 6) and RB.passes(res, [q])
    assert not RB.passes(RB.validate([dict(q, terse_correct="")]), [dict(q, terse_correct="")])
    assert not RB.passes(RB.validate([dict(q, plausible_wrong="")]), [dict(q, plausible_wrong="")])
    bad = dict(q, terse_correct="It is port four-two-four-two.")          # a control the rubric misses
    assert not RB.passes(RB.validate([bad]), [bad])
    assert not RB.passes(res, [dict(q, gold="changed")]), "bound to the rubric and its controls"


def test_a_rubric_grade_is_validated_only_after_its_rubric_passed_its_controls(tmp_path):
    q = dict(RQ, stale_answer="It listens on 4243.", wrong_answer="8080.", plausible_wrong="Port 4243 for TLS.",
             terse_correct="4242 (heron).")
    (tmp_path / "z.l0.m.json").write_text(json.dumps({"key": "z.l0.m", "qid": "z", "result": "4242, heron"}))
    J.rubric_grade([q], tmp_path)
    g = json.loads((tmp_path / "z.l0.m.grade.json").read_text())
    assert (g["label"], g["validated"]) == ("correct", False) and g["grader"].startswith("rubric:")
    (tmp_path / "rubric-validation.json").write_text(json.dumps(RB.validate([q])))
    J.rubric_grade([q], tmp_path, regrade=True)
    assert json.loads((tmp_path / "z.l0.m.grade.json").read_text())["validated"] is True


def test_compare_refuses_mixed_graders():
    reps = _cmp()
    for r in reps[0]:
        r["grader"] = "rubric:abc+judge:j"
    for r in reps[1]:
        r["grader"] = "llm:j"
    res = R.gate_compare(reps, QIDS)
    assert res.code == 2 and "different graders" in res.why


def test_F1_compare_refuses_the_experimental_rubric_grader_unless_opted_in():
    reps = _cmp()
    for rep in reps:
        for r in rep:
            r["grader"] = "rubric:0123456789ab"
    res = R.gate_compare(reps, QIDS)
    assert res.code == 2 and "EXPERIMENTAL" in res.why
    assert "grader: rubric:0123456789ab" in R.render_compare(res)
    ok = R.gate_compare(reps, QIDS, allow_experimental=True)
    assert ok.code == 0 and "grader: rubric:0123456789ab" in R.render_compare(ok)


@pytest.mark.parametrize("legacy", [None, "llm:claude-haiku-4-5-20251001", "claude-haiku-4-5-20251001"])
def test_F2_compare_refuses_legacy_grades_even_when_they_claim_validated(legacy):
    """A legacy grade (no `grader`, or a bare judge id) carries a `validated` flag from a validation
    WITHOUT plausible_wrong; the gate does not trust it."""
    reps = _cmp()
    for rep in reps:
        for r in rep:
            r["grader"] = legacy
    res = R.gate_compare(reps, QIDS)
    assert res.code == 2 and ("legacy" in res.why), res.why


def test_F2_a_legacy_shaped_grade_file_loads_with_no_grader(tmp_path):
    (tmp_path / "q0.l0.m.json").write_text(json.dumps({"key": "q0.l0.m", "qid": "q0", "arm": "l0", "model": "m",
                                                       "rc": 0, "result": "r"}))
    (tmp_path / "q0.l0.m.grade.json").write_text(json.dumps(
        {"key": "q0.l0.m", "label": "correct", "judge": "claude-haiku-4-5-20251001", "validated": True}))
    rec, = R.load(tmp_path)
    assert rec["grader"] is None, "no fallback to the bare judge id"


def test_parse_expect_rejects_unknown_arms():
    with pytest.raises(ValueError):
        R.parse_expect("cairn=7")     # the ported harness's arm name; here it is `l0`
    assert R.parse_expect("l0@flash=7, none=0") == {("l0", "flash"): 7, ("none", "*"): 0}


# ------------------------------------------------------------------ question checks

def test_in_cairn_requires_every_token_in_ONE_entry():
    corpus = [("a/x.md", "the zebra copy missed 31 parcels, 4.5 GB"), ("b/y.md", "parcelId=99")]
    assert V.in_cairn(["31 parcels", "4.5 gb"], corpus)
    assert not V.in_cairn(["31 parcels", "parcelId=99"], corpus)
    assert not V.in_cairn([], corpus)


def test_quote_verification_is_verbatim_and_case_sensitive(tmp_path):
    db = tmp_path / "e.db"
    c = sqlite3.connect(db)
    c.execute("CREATE TABLE events(session_id, text, tool_input, tool_output)")
    c.execute("INSERT INTO events VALUES ('s1', 'Port 4242 is zebra', NULL, NULL)")
    c.commit()
    assert V.quote_in_session_db(c, "s1", "Port 4242")
    assert not V.quote_in_session_db(c, "s1", "port 4242")
    assert not V.quote_in_session_db(c, "s1", "Port%zebra")
    assert not V.quote_in_session_db(c, "s1", "Port 42_2")


def test_a_session_quote_with_no_source_is_unchecked_never_ok():
    q = {"id": "x", "category": "episodic", "question": "q", "gold": "g", "stale_answer": None,
         "wrong_answer": "w", "cairn_tokens": [], "provenance": [{"session": "s", "quote": "z"}],
         "answer_in_cairn": False}
    row, = V.check([q], [])
    assert row["provenance_ok"] == [None] and not V.ok(row)


def test_secret_scan_flags_tokens_and_addresses():
    assert V.secrets_in({"gold": "use ghp_" + "a" * 30})
    assert V.secrets_in({"gold": "mail someone@example.com"})
    assert not V.secrets_in({"gold": "NodePort 31999 on a test host"})


def test_model_specs_resolve():
    assert (FLASH.backend, FLASH.anthropic) == ("opencode", False)
    assert B.resolve_model("claude:some-model") == B.Model("some-model", "claude", "some-model")
    with pytest.raises(ValueError):
        B.resolve_model("gpt")
    assert os.path.basename(B.resolve_model("opencode:prov/x/y-z").key) == "y-z"
