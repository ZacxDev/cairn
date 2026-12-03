"""What a results directory has cost so far — runs AND judging, so one cap covers both.

Files under a results dir:
  <key>.json              a run record            (`cost`; None = unknown, see below)
  <key>.grade.json        the judge's grade of it (`cost`)
  judge-validation*.json  a judge control round   (`cost`, the round's total)

An UNKNOWN run cost (a run killed at its timeout) is charged the most expensive run cost
seen, never 0 — the same rule `runner.Budget` applies while running.
"""
from __future__ import annotations

import json
from pathlib import Path


def spent_in(d: Path) -> float:
    d = Path(d)
    if not d.is_dir():
        return 0.0
    run_costs: list[float | None] = []
    other = 0.0
    for f in sorted(d.glob("*.json")):
        try:
            rec = json.loads(f.read_text())
        except ValueError:
            continue
        if f.name.endswith(".grade.json") or f.name.startswith("judge-validation"):
            other += float(rec.get("cost") or 0.0)
        else:
            run_costs.append(rec.get("cost"))
    known = [c for c in run_costs if c is not None]
    worst = max(known, default=0.0)
    return sum(known) + worst * (len(run_costs) - len(known)) + other
