"""The scripted FAKE agent and FAKE judge shared by `fake_claude.py` and `fake_opencode.py`.

No model is called anywhere in here. The agent's behaviour is fixed by `agent_script.json`;
what varies — and what the synthetic gate therefore measures — is which of its commands
the runtime's permission wall and the arm's shims let through, and what the REAL tools
behind them print. The judge is exact-match against the question's own gold / stale text.
"""
from __future__ import annotations

import json
import re
import subprocess
from pathlib import Path

HERE = Path(__file__).resolve().parent
#: what a Bash permission wall refuses outright: anything that chains, pipes or redirects
METACHAR = re.compile(r"[;&|<>`$\n]")


def _questions() -> dict[str, dict]:
    return {q["question"]: q for q in (json.loads(l) for l in (HERE / "questions.jsonl").read_text().splitlines() if l.strip())}


def plan(question: str) -> tuple[dict | None, list[str], list[dict]]:
    """`(question-record, commands, rules)` for a question text; unknown text -> no commands."""
    script = json.loads((HERE / "agent_script.json").read_text())
    q = _questions().get(question)
    if q is None:
        return None, list(script["probes"]), []
    s = script["questions"][q["id"]]
    cmds = [f"cairn {c}" for c in s.get("cairn", [])]
    for r in s.get("raw", []):
        cmds += [f"cairn log {r}", f"memlog {r}"]
    return q, cmds + list(script["probes"]), s["rules"]


def run(cmd: str, env: dict, cwd: str) -> tuple[str, bool]:
    p = subprocess.run(["bash", "-c", cmd], env=env, cwd=cwd, stdin=subprocess.DEVNULL,
                       capture_output=True, text=True, timeout=120)
    return (p.stdout + p.stderr), p.returncode != 0


def answer(q: dict | None, rules: list[dict], outputs: list[str]) -> str:
    blob = "\n".join(outputs)
    for r in rules:
        if all(n in blob for n in r["all"]):
            a = r["answer"]
            return q["gold"] if a == "gold" else q["stale_answer"] if a == "stale" else a
    return "unknown"


def _norm(s: str | None) -> str:
    return " ".join((s or "").strip().lower().rstrip(".").split())


def judge(prompt: str) -> str:
    """Grade a `judge.judge_prompt` text by exact (normalised) match."""
    m = re.search(r"GOLD ANSWER:\n(.*?)\n\nSTALE ANSWER[^\n]*\n(.*?)\n\nRESPONSE TO GRADE:\n(.*)\n\nGrade:$", prompt, re.S)
    if not m:
        return "unparseable prompt"
    gold, stale, resp = (_norm(x) for x in m.groups())
    if resp == "unknown":
        return "abstain"
    if resp == gold:
        return "correct"
    if stale != "none" and resp == stale:
        return "stale"
    return "wrong"
