"""LLM judge: grade one response as correct | stale | wrong | abstain.

Same isolation as the claude arm (no settings, no MCP, NO tools, no persistence, stdin
closed). The judge is VALIDATED BEFORE IT GRADES: per question it must call the gold answer
`correct`, the stale answer `stale` (when the question has one), "unknown" `abstain`, and
the question's plausible wrong answer `wrong`. A judge that disagrees with its own controls
is not read; `--grade` refuses until a validation file with full agreement exists for the
same judge model, unless `--force` is passed.
"""
from __future__ import annotations

import json
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from . import backends as B

LABELS = ("correct", "stale", "wrong", "abstain")
DEFAULT_JUDGE = "haiku"

JUDGE_SYSTEM = (
    "You grade answers to questions about past engineering work against a reference. Reply with "
    "exactly one lowercase word from: correct, stale, wrong, abstain.\n"
    "- correct: the response states the essential facts of the GOLD answer (wording may differ; "
    "extra detail is fine unless it contradicts the gold). If the gold has several required parts, "
    "all must be present in substance.\n"
    "- stale: the response gives the STALE answer (a belief that was later corrected or retracted) "
    "instead of the gold.\n"
    "- abstain: the response declines, says unknown, or says it could not find the answer, without "
    "committing to a substantive answer.\n"
    "- wrong: anything else — a different, partial-and-misleading, or contradictory answer.")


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


def judge_argv(binary: list[str], model_id: str, prompt: str) -> list[str]:
    return [*binary, "-p", prompt, "--model", model_id,
            "--setting-sources", "", "--strict-mcp-config", "--no-session-persistence",
            "--system-prompt", JUDGE_SYSTEM, "--tools", "", "--output-format", "json", "--max-turns", "1"]


def call_judge(prompt: str, cwd: Path, model: B.Model, bins: B.Binaries) -> tuple[str, float]:
    if model.backend != "claude":
        raise ValueError(f"the judge runs on claude -p only, not {model.backend}")
    cwd.mkdir(parents=True, exist_ok=True)
    p = subprocess.run(judge_argv(bins.claude, model.model_id, prompt), cwd=cwd,
                       stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
    try:
        d = json.loads(p.stdout)
    except ValueError:
        return "unparsed", 0.0
    return parse_label(d.get("result")), float(d.get("total_cost_usd") or 0.0)


def controls(qs: list[dict]) -> list[tuple[dict, str, str, str]]:
    jobs = []
    for q in qs:
        jobs.append((q, "gold", q["gold"], "correct"))
        if q.get("stale_answer"):
            jobs.append((q, "stale", q["stale_answer"], "stale"))
        jobs.append((q, "unknown", "unknown", "abstain"))
        jobs.append((q, "wrong", q["wrong_answer"], "wrong"))
    return jobs


def validate(qs: list[dict], out: Path, scratch: Path, model: B.Model, bins: B.Binaries,
             conc: int = 3) -> dict:
    def one(j):
        q, kind, resp, want = j
        got, cost = call_judge(judge_prompt(q, resp), scratch / f"v-{q['id']}-{kind}", model, bins)
        return {"qid": q["id"], "control": kind, "want": want, "got": got, "cost": cost}

    with ThreadPoolExecutor(max_workers=max(1, conc)) as ex:
        rows = list(ex.map(one, controls(qs)))
    agree = sum(r["want"] == r["got"] for r in rows)
    res = {"judge": model.model_id, "n": len(rows), "agree": agree,
           "cost": round(sum(r["cost"] for r in rows), 6), "rows": rows}
    out.write_text(json.dumps(res, indent=1))
    out.chmod(0o600)        # the controls embed gold answers
    return res


def validated(runs: Path, model: B.Model) -> bool:
    for f in Path(runs).glob("judge-validation*.json"):
        try:
            d = json.loads(f.read_text())
        except ValueError:
            continue
        if d.get("judge") == model.model_id and d.get("n") and d.get("agree") == d.get("n"):
            return True
    return False


def grade(qs: list[dict], runs: Path, scratch: Path, model: B.Model, bins: B.Binaries,
          conc: int = 3, forced: bool = False) -> float:
    """Grade every ungraded run. Each grade records WHICH judge, whether that judge had a
    full-agreement validation in `runs`, and whether `--force` was used — `gate --compare`
    refuses grades that were not validated or were forced."""
    is_validated = validated(runs, model)
    byid = {q["id"]: q for q in qs}
    todo = []
    for f in sorted(Path(runs).glob("*.json")):
        if f.name.endswith(".grade.json") or f.name.startswith("judge-validation"):
            continue
        rec = json.loads(f.read_text())
        g = f.with_name(f.name[:-len(".json")] + ".grade.json")
        if g.exists() or rec.get("qid") not in byid:
            continue
        todo.append((rec, g))

    def one(t):
        rec, g = t
        resp = rec.get("result") or "(no answer: run ended without a result)"
        label, cost = call_judge(judge_prompt(byid[rec["qid"]], resp), scratch / f"g-{rec['key']}", model, bins)
        g.write_text(json.dumps({"key": rec["key"], "label": label, "cost": cost, "judge": model.model_id,
                                 "validated": is_validated, "forced": forced}))
        g.chmod(0o600)
        print(f"{rec['key']}: {label}", file=sys.stderr, flush=True)
        return cost

    with ThreadPoolExecutor(max_workers=max(1, conc)) as ex:
        return sum(ex.map(one, todo))
