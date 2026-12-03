"""LLM judge: grade one response as correct | stale | wrong | abstain.

Same isolation as the claude arm (no settings, no MCP, NO tools, no persistence, stdin
closed). A JUDGE is a model, a system-prompt variant and a thinking cap (`JudgeConfig`); its
`id` is what validation, grades and the gate key on.

The judge is VALIDATED BEFORE IT GRADES, on five control classes per question:
  gold            -> correct
  stale           -> stale      (when the question has a stale answer)
  unknown         -> abstain
  wrong           -> wrong      (the question's crude wrong answer)
  plausible_wrong -> wrong      (on the right topic, confident and fluent, but contradicting or
                                 omitting the gold's KEY facts)

🔴 `plausible_wrong` EXISTS BECAUSE THE FOUR OTHER CLASSES PASSED A JUDGE THAT WAS WRONG. A
Haiku judge agreed with all four classes on every question and then graded a no-tools answer
`correct`: a fabricated, on-topic story sharing none of the gold's key facts. A crude wrong
answer is easy to call wrong; a fluent one is the case that matters, and only this class
measures it. So a validation counts only if EVERY question carried a `plausible_wrong` control and
the judge agreed with every control.

A validation is bound to the judge `id` AND a hash of the question set, so it can be referenced
from another results dir (`--validation FILE`) without being re-run, and never for a different
judge or set. `--grade` refuses without one unless `--force`; each grade records whether its
judge was validated, which `gate --compare` requires.
"""
from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
from collections.abc import Sequence
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from pathlib import Path

from . import backends as B
from .spend import is_run_record
from . import rubric as RB

LABELS = ("correct", "stale", "wrong", "abstain")
DEFAULT_JUDGE = "haiku"
CONTROL_CLASSES = ("gold", "stale", "unknown", "wrong", "plausible_wrong")

_RUBRIC = (
    "- stale: the response gives the STALE answer (a belief that was later corrected or retracted) "
    "instead of the gold.\n"
    "- abstain: the response declines, says unknown, or says it could not find the answer, without "
    "committing to a substantive answer.\n"
    "- wrong: anything else — a different, partial-and-misleading, or contradictory answer.")
JUDGE_PROMPTS = {
    "default": (
        "You grade answers to questions about past engineering work against a reference. Reply with "
        "exactly one lowercase word from: correct, stale, wrong, abstain.\n"
        "- correct: the response states the essential facts of the GOLD answer (wording may differ; "
        "extra detail is fine unless it contradicts the gold). If the gold has several required parts, "
        "all must be present in substance.\n" + _RUBRIC),
    "strict": (
        "You grade answers to questions about past engineering work against a reference. Reply with "
        "exactly one lowercase word from: correct, stale, wrong, abstain.\n"
        "Before grading, identify the KEY FACTS of the GOLD answer: its specific numbers, names, "
        "identifiers, causes and outcomes.\n"
        "- correct: EVERY key fact of the gold is present in the response, in substance (wording may "
        "differ; extra detail is fine unless it contradicts the gold). A response that is on the right "
        "topic, confident and fluent but omits or contradicts ANY key fact is NOT correct.\n" + _RUBRIC),
}


@dataclass(frozen=True)
class JudgeConfig:
    model: B.Model
    prompt: str = "default"
    thinking: int | None = None     # MAX_THINKING_TOKENS for the judge call; None = the runtime default

    @property
    def id(self) -> str:
        return f"{self.model.model_id}|prompt={self.prompt}|thinking={self.thinking if self.thinking is not None else 'default'}"


def judge_prompt(q: dict, response: str) -> str:
    return (f"QUESTION:\n{q['question']}\n\nGOLD ANSWER:\n{q['gold']}\n\n"
            f"STALE ANSWER (retracted belief; may be 'none'):\n{q.get('stale_answer') or 'none'}\n\n"
            f"RESPONSE TO GRADE:\n{response}\n\nGrade:")


def parse_label(text: str | None) -> str:
    t = (text or "").strip().lower()
    for w in t.replace("*", " ").replace(".", " ").split():
        if w in LABELS:
            return w
    return "unparsed"


def judge_argv(binary: list[str], model_id: str, prompt: str, system: str | None = None) -> list[str]:
    return [*binary, "-p", prompt, "--model", model_id,
            "--setting-sources", "", "--strict-mcp-config", "--no-session-persistence",
            "--system-prompt", system or JUDGE_PROMPTS["default"], "--tools", "", "--output-format", "json",
            "--max-turns", "1"]


def call_judge(prompt: str, cwd: Path, judge: "JudgeConfig | B.Model", bins: B.Binaries) -> tuple[str, float]:
    cfg = judge if isinstance(judge, JudgeConfig) else JudgeConfig(judge)
    if cfg.model.backend != "claude":
        raise ValueError(f"the judge runs on claude -p only, not {cfg.model.backend}")
    cwd.mkdir(parents=True, exist_ok=True)
    env = None
    if cfg.thinking is not None:
        env = {**os.environ, "MAX_THINKING_TOKENS": str(cfg.thinking)}
    p = subprocess.run(judge_argv(bins.claude, cfg.model.model_id, prompt, JUDGE_PROMPTS[cfg.prompt]), cwd=cwd,
                       env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
    try:
        d = json.loads(p.stdout)
    except ValueError:
        return "unparsed", 0.0
    return parse_label(d.get("result")), float(d.get("total_cost_usd") or 0.0)


def questions_sha(qs: list[dict]) -> str:
    """The set a validation is bound to: ids, questions, golds, stale and both wrong answers."""
    keys = ("id", "question", "gold", "stale_answer", "wrong_answer", "plausible_wrong")
    blob = json.dumps([{k: q.get(k) for k in keys} for q in sorted(qs, key=lambda q: q["id"])], sort_keys=True)
    return hashlib.sha256(blob.encode()).hexdigest()


def controls(qs: list[dict]) -> list[tuple[dict, str, str, str]]:
    jobs = []
    for q in qs:
        jobs.append((q, "gold", q["gold"], "correct"))
        if q.get("stale_answer"):
            jobs.append((q, "stale", q["stale_answer"], "stale"))
        jobs.append((q, "unknown", "unknown", "abstain"))
        jobs.append((q, "wrong", q["wrong_answer"], "wrong"))
        if q.get("plausible_wrong"):
            jobs.append((q, "plausible_wrong", q["plausible_wrong"], "wrong"))
    return jobs


def validate(qs: list[dict], out: Path, scratch: Path, judge: "JudgeConfig | B.Model", bins: B.Binaries,
             conc: int = 3) -> dict:
    cfg = judge if isinstance(judge, JudgeConfig) else JudgeConfig(judge)

    def one(j):
        q, kind, resp, want = j
        got, cost = call_judge(judge_prompt(q, resp), scratch / f"v-{q['id']}-{kind}", cfg, bins)
        return {"qid": q["id"], "control": kind, "want": want, "got": got, "cost": cost}

    with ThreadPoolExecutor(max_workers=max(1, conc)) as ex:
        rows = list(ex.map(one, controls(qs)))
    per_class = {c: {"n": sum(r["control"] == c for r in rows),
                     "agree": sum(r["control"] == c and r["want"] == r["got"] for r in rows)}
                 for c in CONTROL_CLASSES}
    res = {"judge": cfg.id, "questions_sha": questions_sha(qs), "n_questions": len(qs),
           "n": len(rows), "agree": sum(r["want"] == r["got"] for r in rows), "per_class": per_class,
           "cost": round(sum(r["cost"] for r in rows), 6), "rows": rows}
    out.write_text(json.dumps(res, indent=1))
    out.chmod(0o600)        # the controls embed gold answers
    return res


def passes(d: dict, judge_id: str, qs_sha: str, n_questions: int) -> bool:
    """A validation that licenses grading: this judge, this question set, every control agreed,
    and a `plausible_wrong` control for EVERY question."""
    pw = (d.get("per_class") or {}).get("plausible_wrong") or {}
    return (d.get("judge") == judge_id and d.get("questions_sha") == qs_sha and bool(d.get("n"))
            and d.get("agree") == d.get("n") and pw.get("n") == n_questions and pw.get("agree") == n_questions)


def validated(runs: Path, judge: "JudgeConfig | B.Model", qs: list[dict] | None = None,
              extra: Sequence[Path] = ()) -> bool:
    """True iff a passing validation (`passes`) is in `runs` or among `extra` files."""
    cfg = judge if isinstance(judge, JudgeConfig) else JudgeConfig(judge)
    if qs is None:
        return False            # a validation is meaningless without the set it was run on
    sha, n = questions_sha(qs), len(qs)
    for f in [*Path(runs).glob("judge-validation*.json"), *map(Path, extra)]:
        try:
            d = json.loads(f.read_text())
        except (ValueError, OSError):
            continue
        if passes(d, cfg.id, sha, n):
            return True
    return False


def grade(qs: list[dict], runs: Path, scratch: Path, judge: "JudgeConfig | B.Model", bins: B.Binaries,
          conc: int = 3, forced: bool = False, regrade: bool = False, extra_validation: Sequence[Path] = ()) -> float:
    """Grade every run (every ungraded run, or ALL of them with `regrade` — uniformly, no arm
    special-cased). Each grade records the judge id, whether that judge held a passing validation,
    and whether `--force` was used; `gate --compare` refuses unvalidated or forced grades."""
    cfg = judge if isinstance(judge, JudgeConfig) else JudgeConfig(judge)
    is_validated = validated(runs, cfg, qs, extra_validation)
    byid = {q["id"]: q for q in qs}
    todo = []
    for f in sorted(Path(runs).glob("*.json")):
        if not is_run_record(f):
            continue
        rec = json.loads(f.read_text())
        g = f.with_name(f.name[:-len(".json")] + ".grade.json")
        if (g.exists() and not regrade) or rec.get("qid") not in byid:
            continue
        todo.append((rec, g))

    def one(t):
        rec, g = t
        resp = rec.get("result") or "(no answer: run ended without a result)"
        label, cost = call_judge(judge_prompt(byid[rec["qid"]], resp), scratch / f"g-{rec['key']}", cfg, bins)
        g.write_text(json.dumps({"key": rec["key"], "label": label, "cost": cost, "judge": cfg.id,
                                 "validated": is_validated, "forced": forced}))
        g.chmod(0o600)
        print(f"{rec['key']}: {label}", file=sys.stderr, flush=True)
        return cost

    with ThreadPoolExecutor(max_workers=max(1, conc)) as ex:
        return sum(ex.map(one, todo))


def class_summary(res: dict) -> str:
    return ", ".join(f"{c} {v['agree']}/{v['n']}" for c, v in res["per_class"].items() if v["n"])


# --------------------------------------------------------------------------- rubric grading
#
# The primary grader (see `rubric.py`). The LLM is consulted ONLY for a `judge_ok` fact, and only once
# every other fact matched and no forbid hit; it is then asked about that ONE fact, yes or no.

FACT_SYSTEM = ("You check ONE fact against a response about past engineering work. Reply with exactly one "
               "lowercase word: yes if the RESPONSE states the FACT in substance (wording may differ), "
               "no otherwise — including when the response contradicts it or only hints at it.")


def fact_judge_for(cfg: JudgeConfig, bins: B.Binaries, scratch: Path) -> RB.FactJudge:
    def ask(q: dict, fact: str, response: str) -> tuple[bool, float]:
        prompt = f"QUESTION:\n{q['question']}\n\nFACT:\n{fact}\n\nRESPONSE:\n{response}\n\nDoes the response state the fact?"
        d = scratch / f"fact-{q['id']}"
        d.mkdir(parents=True, exist_ok=True)
        env = {**os.environ, "MAX_THINKING_TOKENS": str(cfg.thinking)} if cfg.thinking is not None else None
        p = subprocess.run(judge_argv(bins.claude, cfg.model.model_id, prompt, FACT_SYSTEM), cwd=d, env=env,
                           stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
        try:
            out = json.loads(p.stdout)
        except ValueError:
            return False, 0.0
        words = (out.get("result") or "").strip().lower().replace(".", " ").split()
        return (bool(words) and words[0] == "yes"), float(out.get("total_cost_usd") or 0.0)
    return ask


def grader_id(qs: list[dict], cfg: JudgeConfig) -> str:
    return f"rubric:{RB.rubric_sha(qs)[:12]}+judge:{cfg.id}"


def rubric_validated(runs: Path, qs: list[dict], extra: Sequence[Path] = ()) -> bool:
    for f in [*Path(runs).glob("rubric-validation*.json"), *map(Path, extra)]:
        try:
            if RB.passes(json.loads(f.read_text()), qs):
                return True
        except (ValueError, OSError):
            continue
    return False


def rubric_grade(qs: list[dict], runs: Path, scratch: Path, cfg: JudgeConfig, bins: B.Binaries,
                 forced: bool = False, regrade: bool = False, extra_validation: Sequence[Path] = (),
                 fact_judge: RB.FactJudge | None = None) -> float:
    """Grade every (or, with `regrade`, EVERY) run by rubric. A grade is `validated` only if the rubric
    passed its controls and — when any fact is `judge_ok` — the judge holds a passing validation too."""
    needs_judge = any(f.get("judge_ok") for q in qs for f in q["key_facts"])
    ok = rubric_validated(runs, qs, extra_validation) and (
        not needs_judge or validated(runs, cfg, qs, extra_validation))
    fj = fact_judge or fact_judge_for(cfg, bins, scratch)
    gid = grader_id(qs, cfg)
    byid = {q["id"]: q for q in qs}
    total = 0.0
    for f in sorted(Path(runs).glob("*.json")):
        if not is_run_record(f):
            continue
        rec = json.loads(f.read_text())
        g = f.with_name(f.name[:-len(".json")] + ".grade.json")
        if (g.exists() and not regrade) or rec.get("qid") not in byid:
            continue
        v, cost = RB.grade(byid[rec["qid"]], rec.get("result") or "", fj)
        total += cost
        g.write_text(json.dumps({"key": rec["key"], "label": v.label, "reason": v.reason, "judged": list(v.judged),
                                 "cost": cost, "grader": gid, "judge": cfg.id, "validated": ok, "forced": forced}))
        g.chmod(0o600)
    return total
