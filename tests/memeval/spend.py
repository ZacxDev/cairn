"""What a results directory has cost so far — runs AND judging, so one cap covers both.

Files under a results dir:
  <key>.json              a run record            (`cost`; None = unknown, see below)
  <key>.grade.json        the judge's grade of it (`cost`)
  judge-validation*.json  a judge control round   (`cost`, the round's total)

An UNKNOWN run cost (a run killed at its timeout) is charged the most expensive run cost
seen, never 0 — the same rule `runner.Budget` applies while running — and, while NO run cost is
known yet, `UNKNOWN_RUN_CEILING`: charging "the max seen" when nothing has been seen is charging $0,
so a directory of only killed runs used to read as free and never tripped the budget.
"""
from __future__ import annotations

import json
from pathlib import Path

#: Every non-run JSON a results dir holds: validations of the judge and of the rubric.
VALIDATION_PREFIXES = ("judge-validation", "rubric-validation")


def is_run_record(f: Path) -> bool:
    """THE one predicate for "this file is a run record", so a new validation file cannot be read as a run
    by one reader and skipped by another (a `rubric-validation.json` once loaded as a run)."""
    return (f.name.endswith(".json") and not f.name.endswith(".grade.json")
            and not f.name.startswith(VALIDATION_PREFIXES))


#: USD charged for a run of unknown cost while no run cost is known. Conservative on purpose: above
#: every per-run cost the recorded rounds measured for the cheap models (flash and Haiku runs were
#: cents), so an all-unknown directory trips a single-digit-dollar budget within a few runs.
UNKNOWN_RUN_CEILING = 0.50


def unknown_charge(max_known: float) -> float:
    return max_known if max_known > 0 else UNKNOWN_RUN_CEILING


def max_known_run_cost(d: Path) -> float:
    """The most expensive KNOWN run cost among the run records in `d` (0.0 if none)."""
    best = 0.0
    for f in Path(d).glob("*.json") if Path(d).is_dir() else []:
        if not is_run_record(f):
            continue
        try:
            c = json.loads(f.read_text()).get("cost")
        except ValueError:
            continue
        if c is not None:
            best = max(best, float(c))
    return best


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
        if not is_run_record(f):
            other += float(rec.get("cost") or 0.0)
        else:
            run_costs.append(rec.get("cost"))
    known = [c for c in run_costs if c is not None]
    worst = unknown_charge(max(known, default=0.0))
    return sum(known) + worst * (len(run_costs) - len(known)) + other
