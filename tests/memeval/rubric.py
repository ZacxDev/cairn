"""EXPERIMENTAL — deterministic grading by KEY FACTS, patterns only. Not a valid gate grader yet (README).

A question's rubric is its `key_facts` list (1–3 facts):

    {"id": "port",                                     # unique within the question
     "fact": "the relay listens on port 4242",         # prose, for humans reading the rubric
     "match": ["4242", {"re": "port\\\\s*4242"}],          # ANY alternative satisfies the fact
     "forbid": [{"match": ["8080"], "verdict": "wrong"},
                {"match": [{"re": "retr(y|ies) .* 5 times"}], "verdict": "stale"}]}

A `match` alternative is a string (a case-insensitive SUBSTRING) or `{"re": PATTERN}` (a case-insensitive
regex, `re.search`). A `forbid` names patterns that catch a known wrong answer or the retracted (stale)
belief. There is no LLM tie-breaker: every fact must be expressible as a pattern (a `judge_ok` fact is
refused).

Label rule, in this order:
  1. abstain    the response is "unknown"-shaped (`UNKNOWN`);
  2. stale      any forbid with verdict `stale` hits;
  3. wrong      any forbid with verdict `wrong` hits;
  4. correct    every fact matched;
  5. wrong      otherwise.
A forbid therefore beats a matched fact: an answer that states the gold AND asserts the retracted belief
is `stale`. Write forbids as ASSERTIONS ("X was the bottleneck"), not mentions ("X"), or an answer that
names the old belief only to refute it is mislabelled — the `gold` control (gold -> correct) catches a
forbid that matches the gold's own refutation, but not an answer's.

A rubric is VALIDATED before it grades, on six control answers per question: gold -> correct,
stale_answer -> stale (when present), "unknown" -> abstain, wrong_answer -> wrong, plausible_wrong -> wrong,
and `terse_correct` (a short answer stating only the essentials) -> correct.
"""
from __future__ import annotations

import hashlib
import json
import re
from dataclasses import dataclass

UNKNOWN = re.compile(r"^[\W_]*unknown[\W_]*$", re.I)
RUBRIC_CONTROLS = (("gold", "gold", "correct"), ("stale", "stale_answer", "stale"),
                   ("unknown", None, "abstain"), ("wrong", "wrong_answer", "wrong"),
                   ("plausible_wrong", "plausible_wrong", "wrong"), ("terse_correct", "terse_correct", "correct"))


def _hit(alt, text: str) -> bool:
    if isinstance(alt, str):
        return alt.lower() in text.lower()
    if isinstance(alt, dict) and "re" in alt:
        return re.search(alt["re"], text, re.I | re.S) is not None
    raise ValueError(f"bad match alternative {alt!r}: a string or {{'re': PATTERN}}")


def matches(alts, text: str) -> bool:
    return any(_hit(a, text) for a in alts)


def check_rubric(q: dict) -> None:
    facts = q.get("key_facts")
    if not isinstance(facts, list) or not 1 <= len(facts) <= 3:
        raise ValueError(f"{q.get('id')}: key_facts must be a list of 1-3 facts")
    ids = [f.get("id") for f in facts]
    if len(set(ids)) != len(ids) or not all(ids):
        raise ValueError(f"{q.get('id')}: every fact needs a unique id")
    for f in facts:
        if "judge_ok" in f:
            raise ValueError(f"{q['id']}/{f['id']}: judge_ok is not supported — the rubric is patterns-only")
        if not f.get("match"):
            raise ValueError(f"{q['id']}/{f['id']}: a fact needs match alternatives")
        for fb in f.get("forbid", []):
            if fb.get("verdict") not in ("stale", "wrong") or not fb.get("match"):
                raise ValueError(f"{q['id']}/{f['id']}: a forbid needs `match` and verdict stale|wrong")
        for a in [*f["match"], *(m for fb in f.get("forbid", []) for m in fb["match"])]:
            _hit(a, "")     # raises on a malformed alternative or an invalid regex


@dataclass
class Verdict:
    label: str
    reason: str


def grade(q: dict, response: str) -> Verdict:
    text = response or ""
    if UNKNOWN.match(text.strip()):
        return Verdict("abstain", "unknown-shaped")
    facts = q["key_facts"]
    for verdict in ("stale", "wrong"):
        for f in facts:
            for fb in f.get("forbid", []):
                if fb["verdict"] == verdict and matches(fb["match"], text):
                    return Verdict(verdict, f"forbid on {f['id']}")
    missing = [f["id"] for f in facts if not matches(f["match"], text)]
    if not missing:
        return Verdict("correct", "every key fact matched")
    return Verdict("wrong", "missing " + ",".join(missing))


def rubric_sha(qs: list[dict]) -> str:
    keys = ("id", "key_facts", "gold", "stale_answer", "wrong_answer", "plausible_wrong", "terse_correct")
    blob = json.dumps([{k: q.get(k) for k in keys} for q in sorted(qs, key=lambda q: q["id"])], sort_keys=True)
    return hashlib.sha256(blob.encode()).hexdigest()


def controls(q: dict) -> list[tuple[str, str, str]]:
    out = []
    for cls, field, want in RUBRIC_CONTROLS:
        if field is None:
            out.append((cls, "unknown", want))
        elif q.get(field):
            out.append((cls, q[field], want))
    return out


def validate(qs: list[dict]) -> dict:
    """Every control of every question through `grade`. Passing needs full agreement AND a `terse_correct`
    and a `plausible_wrong` control for every question."""
    rows = []
    for q in qs:
        check_rubric(q)
        for cls, resp, want in controls(q):
            v = grade(q, resp)
            rows.append({"qid": q["id"], "control": cls, "want": want, "got": v.label, "reason": v.reason})
    per_class = {cls: {"n": sum(r["control"] == cls for r in rows),
                       "agree": sum(r["control"] == cls and r["want"] == r["got"] for r in rows)}
                 for cls, _, _ in RUBRIC_CONTROLS}
    return {"rubric_sha": rubric_sha(qs), "n_questions": len(qs), "n": len(rows),
            "agree": sum(r["want"] == r["got"] for r in rows), "per_class": per_class, "cost": 0.0, "rows": rows}


def passes(d: dict, qs: list[dict]) -> bool:
    pc = d.get("per_class") or {}
    need = all((pc.get(c) or {}).get("n") == len(qs) for c in ("terse_correct", "plausible_wrong"))
    return (d.get("rubric_sha") == rubric_sha(qs) and bool(d.get("n")) and d.get("agree") == d.get("n") and need)
