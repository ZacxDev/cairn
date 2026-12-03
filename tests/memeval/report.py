"""Aggregate graded runs: tables, and the regression GATE's verdict.

The gate's result line is aggregate only — correct counts per (arm, model) — so it is the
one output of a private-set run that may be quoted outside the results directory.
"""
from __future__ import annotations

import json
import statistics as st
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path

from .arms import ARMS

ABBREV = {"correct": "C", "stale": "S", "wrong": "W", "abstain": "A", "ungraded": "?", "unparsed": "!"}


def load(runs: Path) -> list[dict]:
    out = []
    for f in sorted(Path(runs).glob("*.json")):
        if f.name.endswith(".grade.json") or f.name.startswith("judge-validation"):
            continue
        rec = json.loads(f.read_text())
        g = f.with_name(f.name[:-len(".json")] + ".grade.json")
        rec["label"] = json.loads(g.read_text())["label"] if g.exists() else "ungraded"
        out.append(rec)
    return out


def _pct(n, d):
    return f"{100 * n / d:.0f}%" if d else "-"


def table(recs, keyf, keys, title) -> str:
    lines = [f"### {title}", "", "| " + " | ".join(["group", "n", "correct", "stale", "wrong", "abstain",
                                                       "mean $", "mean turns", "mean wall s"]) + " |",
             "|" + "---|" * 9]
    groups = defaultdict(list)
    for r in recs:
        groups[keyf(r)].append(r)
    for k in keys:
        g = groups.get(k, [])
        if not g:
            continue
        n = len(g)
        c = lambda lab: sum(r["label"] == lab for r in g)  # noqa: E731
        lines.append("| " + " | ".join([
            " / ".join(k) if isinstance(k, tuple) else str(k), str(n),
            f"{c('correct')} ({_pct(c('correct'), n)})", _pct(c("stale"), n), _pct(c("wrong"), n),
            _pct(c("abstain"), n), f"{st.mean((r['cost'] or 0.0) for r in g):.4f}",
            f"{st.mean((r['turns'] or 0) for r in g):.1f}", f"{st.mean(r['wall_s'] for r in g):.0f}"]) + " |")
    return "\n".join(lines) + "\n"


def render(recs: list[dict], qs: dict[str, dict], per_question: bool = True) -> str:
    """Markdown. `per_question=False` drops the per-question table, whose row ids would
    tie a private set's questions to outcomes — the form to use for anything shared."""
    models = sorted({r["model"] for r in recs})
    arms = [a for a in ARMS if any(r["arm"] == a for r in recs)]
    out = [table(recs, lambda r: (r["arm"], r["model"]), [(x, m) for m in models for x in arms], "Arm x model")]
    cats = sorted({q["category"] for q in qs.values()})
    out.append(table(recs, lambda r: (qs[r["qid"]]["category"], r["arm"]),
                     [(c, x) for c in cats for x in arms], "Category x arm (all models)"))
    if per_question:
        out.append(f"### Per question (label per arm, {' | '.join(models)})\n")
        out.append("| q | cat | in L0 | " + " | ".join(arms) + " |\n|" + "---|" * (3 + len(arms)))
        by = {(r["qid"], r["arm"], r["model"]): r["label"] for r in recs}
        for qid in sorted(qs):
            q = qs[qid]
            cells = [" ".join(ABBREV.get(by.get((qid, x, m), "?"), "?") for m in models) for x in arms]
            out.append(f"| {qid} | {q['category']} | {'yes' if q.get('answer_in_cairn') else 'no'} | "
                       + " | ".join(cells) + " |")
    total = sum((r["cost"] or 0.0) for r in recs)
    out.append(f"\nrun spend: ${total:.4f} over {len(recs)} runs")
    return "\n".join(out)


# --------------------------------------------------------------------------- the gate

@dataclass
class GateRow:
    arm: str
    model: str
    correct: int
    n: int
    expected: int | None
    ok: bool
    why: str


def parse_expect(s: str) -> dict[tuple[str, str], int]:
    """`l0@flash=7,memlog@flash=12,none@flash=0` (an entry without `@model` applies to every model)."""
    out: dict[tuple[str, str], int] = {}
    for part in filter(None, (p.strip() for p in s.split(","))):
        k, _, v = part.partition("=")
        arm, _, model = k.partition("@")
        if arm not in ARMS or not v.strip().lstrip("-").isdigit():
            raise ValueError(f"bad --expect entry {part!r}")
        out[(arm, model or "*")] = int(v)
    return out


def gate(recs: list[dict], qids: set[str], expect: dict[tuple[str, str], int], tolerance: int) -> tuple[int, list[GateRow]]:
    """`(exit, rows)`. Exit 0 = PASS, 1 = a score left its band, 2 = could not vouch.

    🔴 THE NEGATIVE CONTROL IS NOT A TOLERANCE BAND. The `none` arm must score EXACTLY 0
    for every model, whatever `--expect` says — a no-tools model answering correctly means
    the questions leak their answers or the tools leaked into that arm.

    🔴 EXIT 2 IS "COULD NOT VOUCH", NEVER A PASS: a group whose run count is not the
    question count (a missing or budget-skipped run), or any run left ungraded/unparsed,
    makes every score in the table unreadable as a measurement.
    """
    groups: dict[tuple[str, str], list[dict]] = defaultdict(list)
    for r in recs:
        if r["qid"] in qids:
            groups[(r["arm"], r["model"])].append(r)
    rows: list[GateRow] = []
    vouch = bool(groups)
    for (arm, model), g in sorted(groups.items()):
        c = sum(r["label"] == "correct" for r in g)
        bad = [r["label"] for r in g if r["label"] in ("ungraded", "unparsed")]
        exp = expect.get((arm, model), expect.get((arm, "*")))
        why, ok = "", True
        if len(g) != len(qids) or bad:
            vouch, ok = False, False
            why = f"COULD NOT VOUCH: {len(g)}/{len(qids)} runs, {len(bad)} ungraded/unparsed"
        elif arm == "none" and c != 0:
            ok, why = False, "negative control scored above 0"
        elif exp is not None and abs(c - exp) > tolerance:
            ok, why = False, f"outside {exp}±{tolerance}"
        rows.append(GateRow(arm, model, c, len(g), exp, ok, why))
    for (arm, model) in expect:
        if model != "*" and (arm, model) not in groups:
            vouch = False
            rows.append(GateRow(arm, model, 0, 0, expect[(arm, model)], False, "COULD NOT VOUCH: no runs"))
    if not vouch:
        return 2, rows
    return (0 if all(r.ok for r in rows) else 1), rows


def render_gate(code: int, rows: list[GateRow], tolerance: int) -> str:
    lines = ["| arm | model | correct | expected | verdict |", "|---|---|---|---|---|"]
    for r in rows:
        exp = "-" if r.expected is None else f"{r.expected} ±{tolerance}"
        if r.arm == "none":
            exp = "0 exactly"
        lines.append(f"| {r.arm} | {r.model} | {r.correct}/{r.n} | {exp} | {'ok' if r.ok else r.why} |")
    lines.append({0: "GATE: PASS", 1: "GATE: FAIL", 2: "GATE: COULD NOT VOUCH"}[code])
    return "\n".join(lines)
