"""Aggregate graded runs: tables, and the regression GATE's verdict.

The gate's result line is aggregate only — correct counts per (arm, model) — so it is the
one output of a private-set run that may be quoted outside the results directory.
"""
from __future__ import annotations

import json
import re
import statistics as st
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path

from .arms import ARMS
from .verify import STRATA
from .spend import is_run_record

ABBREV = {"correct": "C", "stale": "S", "wrong": "W", "abstain": "A", "ungraded": "?", "unparsed": "!"}


def load(runs: Path) -> list[dict]:
    out = []
    for f in sorted(Path(runs).glob("*.json")):
        if not is_run_record(f):
            continue
        rec = json.loads(f.read_text())
        g = f.with_name(f.name[:-len(".json")] + ".grade.json")
        gd = json.loads(g.read_text()) if g.exists() else {}
        rec["label"] = gd.get("label", "ungraded")
        rec["judge"] = gd.get("judge")
        rec["judge_validated"] = gd.get("validated") is True
        rec["judge_forced"] = gd.get("forced") is True
        # the GRADER: a rubric grade names itself; an LLM-only grade is its judge
        rec["grader"] = gd.get("grader")      # no fallback: a grade without one is legacy (gate refuses)
        out.append(rec)
    return out


def unvouchable(r: dict) -> bool:
    """A run the gates cannot read as a measurement: ungraded, an unparsed grade, or a run that
    ERRORED — a nonzero `rc`, `is_error`, or no result at all.

    🔴 AN ERRORED RUN IS NOT AN ABSTAIN. The judge is handed "(no answer: run ended without a
    result)" for such a run and grades it `abstain`, so a broken reader (a reference arm whose tool
    is missing, a runtime that crashed) scored 0 and counted as COMPLETE — and a relative gate
    then vouched for whatever it was compared with."""
    return (r.get("label") in ("ungraded", "unparsed") or r.get("rc") != 0
            or bool(r.get("is_error")) or not r.get("result"))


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
    strata = [s for s in STRATA if any(q.get("stratum") == s for q in qs.values())]
    if strata:
        out.append(table(recs, lambda r: (qs[r["qid"]].get("stratum") or "-", r["arm"]),
                         [(s, x) for s in strata for x in arms], "Stratum x arm (all models)"))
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
    snaps = sorted({((r.get("snapshot") or {}).get("id") or LIVE) for r in recs})
    out.insert(0, "corpus: " + (_corpus_line(snaps[0]) if len(snaps) == 1 else "MIXED " + ", ".join(snaps)) + "\n")
    out.append(f"\nrun spend: ${total:.4f} over {len(recs)} runs")
    return "\n".join(out)


# --------------------------------------------------------------------------- the corpus

LIVE = "live"


def snapshot_ids(repeats: list[list[dict]], qids: set[str]) -> set[str]:
    """The corpus every run was answered on: a frozen snapshot's id, or `live` (no snapshot, including
    records from before the field existed). 🔴 More than one value means the repeats did not see the
    same corpus, and a comparison across them measures the corpus drift as well as the arms."""
    return {((r.get("snapshot") or {}).get("id") or LIVE) for rep in repeats for r in rep if r["qid"] in qids}


def _snapshot_refusal(ids: set[str]) -> str | None:
    if len(ids) > 1:
        return (f"the repeats were answered on {len(ids)} different corpora ({', '.join(sorted(ids))}); "
                "run every repeat on ONE frozen snapshot")
    return None


# --------------------------------------------------------------------------- pooling repeats under one arm name

#: An input a record does not carry (written before `inputs` existed, or before that input was recorded).
UNRECORDED = "unrecorded"
#: The one input an operator may pool across, with a stated reason (`--pool-clients`): clients KNOWN equivalent
#: for the verbs the arms run. Every other input is what the arm IS, and a difference is never pooled.
CLIENT_AXES = frozenset({"cairn_client", "cairn_log_client"})


def pool_identity(r: dict, legacy: dict | None = None) -> dict:
    """What a record was answered WITH: its `inputs` (the slim L0, the route session set, the handoff corpus,
    `log_query`, the cairn client), plus the snapshot id. A record with no `inputs` at all takes the operator's
    DECLARATION for them (`--legacy-inputs`), else none — every input then reads `unrecorded`."""
    inp = dict(r["inputs"]) if "inputs" in r else dict(legacy or {})
    inp["snapshot"] = (r.get("snapshot") or {}).get("id") or LIVE
    return inp


def _show(v) -> str:
    if isinstance(v, dict) and "argv" in v:
        return " ".join(v["argv"]) + (f" (-> {', '.join(v['refs'])})" if v.get("refs") else "")
    return v if isinstance(v, str) else json.dumps(v, sort_keys=True)


def pool_check(recs: list[dict], legacy: dict | None = None, pool_clients: str | None = None
               ) -> tuple[str | None, list[str]]:
    """`(refusal, notes)`. 🔴 `report` and `gate` average every record of an arm together, so two runs of ONE arm
    name on different inputs — a `cut` and a `content` slim L0, a with-query top-up beside a `--no-query` run, two
    snapshots — would silently average two different arms (audit round 1, 🟡 2). Refuse unless every record of
    an arm has the same `pool_identity`. A difference in the cairn client ALONE pools with `pool_clients`, a stated
    reason that lands in `notes` (printed in the output), as does a `legacy` declaration that was used."""
    by_arm: dict[str, list[dict]] = defaultdict(list)
    for r in recs:
        by_arm[r["arm"]].append(pool_identity(r, legacy))
    problems, notes = [], []
    n_legacy = sum("inputs" not in r for r in recs)
    if n_legacy and legacy is not None:
        notes.append(f"{n_legacy} record(s) carry no recorded inputs; pooled with them DECLARED (--legacy-inputs) as "
                     f"{json.dumps(legacy, sort_keys=True)}")
    for arm, ids in sorted(by_arm.items()):
        diff: dict[str, list[str]] = {}
        for ax in sorted(set().union(*ids)):
            vals = {json.dumps(i.get(ax, UNRECORDED), sort_keys=True): i.get(ax, UNRECORDED) for i in ids}
            if len(vals) > 1:
                diff[ax] = [_show(v) for _, v in sorted(vals.items())]
        if not diff:
            continue
        said = "; ".join(f"{ax}: {' vs '.join(v)}" for ax, v in diff.items())
        if set(diff) - CLIENT_AXES:
            problems.append(f"arm {arm} pools records whose inputs differ ({said})")
        elif not pool_clients:
            problems.append(f"arm {arm} pools records from different cairn clients ({said}); pass --pool-clients "
                            "REASON only if they are KNOWN equivalent for the verbs the arms run")
        else:
            notes.append(f"arm {arm} POOLED ACROSS cairn clients ({said}) — stated reason: {pool_clients}")
    return ("; ".join(problems) if problems else None), notes


#: The axis a spread file written before it recorded inputs is given: a value no record can carry, so such a file
#: is never SAME as any candidate (round 2, 🟡 3) — and, not being a client axis, no override pools it.
SPREAD_WITHOUT_INPUTS = {"spread_inputs": "absent from the baseline file"}


def baseline_inputs(recs: list[dict], legacy: dict | None = None) -> dict[str, list[dict]]:
    """`arm -> [pool_identity, …]` (distinct, sorted) for a spread file, so `gate --baseline` can compare a candidate
    with what the baseline was answered WITH, not only with its scores."""
    out: dict[str, dict[str, dict]] = defaultdict(dict)
    for r in recs:
        i = pool_identity(r, legacy)
        out[r["arm"]][json.dumps(i, sort_keys=True)] = i
    return {arm: [v for _, v in sorted(ids.items())] for arm, ids in sorted(out.items())}


def baseline_records(baseline: dict) -> list[dict]:
    """The spread file's recorded inputs as records `pool_check` can pool a candidate with. A file without them
    stands for EVERY arm it scores, each carrying `SPREAD_WITHOUT_INPUTS`."""
    rows = []
    recorded = baseline.get("inputs")
    for k in baseline:
        if "@" not in k:
            continue
        arm = k.partition("@")[0]
        ids = (recorded or {}).get(arm) if recorded is not None else None
        for i in (ids if ids else [dict(SPREAD_WITHOUT_INPUTS, snapshot=baseline.get("snapshot") or LIVE)]):
            i = dict(i)
            snap = i.pop("snapshot", None) or LIVE
            rows.append({"arm": arm, "inputs": i, "snapshot": None if snap == LIVE else {"id": snap}})
    return rows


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
        bad = [r for r in g if unvouchable(r)]
        exp = expect.get((arm, model), expect.get((arm, "*")))
        why, ok = "", True
        if len(g) != len(qids) or bad:
            vouch, ok = False, False
            why = f"COULD NOT VOUCH: {len(g)}/{len(qids)} runs, {len(bad)} ungraded/unparsed/errored"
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


# --------------------------------------------------------------------------- the spread gate
#
# 🔴 ONE RUN AGAINST ONE NUMBER IS NOT A GATE. Measured on the private 16-question set with one
# model, the same arm scored 12 in one run and 10, 10 and 10 in three later runs (two of them
# through the ORIGINAL harness), and per-question outcomes flipped in both directions between
# runs. So a baseline is a RECORDED SPREAD over N repeats, and a candidate — one run or the mean
# of several — is compared against that spread.

def _repeat_scores(recs: list[dict], qids: set[str]) -> dict[tuple[str, str], tuple[int, int, int]]:
    """(arm, model) -> (correct, runs, ungraded-or-unparsed) for ONE repeat."""
    out: dict[tuple[str, str], list[dict]] = defaultdict(list)
    for r in recs:
        if r["qid"] in qids:
            out[(r["arm"], r["model"])].append(r)
    return {k: (sum(r["label"] == "correct" for r in g), len(g),
                sum(unvouchable(r) for r in g)) for k, g in out.items()}


def make_baseline(repeats: list[list[dict]], qids: set[str], legacy: dict | None = None) -> dict:
    """`{"<arm>@<model>": {"runs": [...], "mean", "min", "max"}, "n_questions": N, "repeats": R}`.

    Refuses (ValueError) a repeat with a missing, ungraded or unparsed run, and an (arm, model)
    not measured in EVERY repeat: a spread over unequal samples is not a spread."""
    why = _snapshot_refusal(snapshot_ids(repeats, qids))
    if why:
        raise ValueError(why)
    per = [_repeat_scores(r, qids) for r in repeats]
    keys = set().union(*per) if per else set()
    base: dict = {"n_questions": len(qids), "repeats": len(repeats),
                  "snapshot": next(iter(snapshot_ids(repeats, qids)), LIVE),
                  "inputs": baseline_inputs([r for rep in repeats for r in rep if r["qid"] in qids], legacy)}
    for k in sorted(keys):
        runs = []
        for i, p in enumerate(per):
            if k not in p:
                raise ValueError(f"{k[0]}@{k[1]} is missing from repeat {i + 1}")
            c, n, bad = p[k]
            if n != len(qids) or bad:
                raise ValueError(f"{k[0]}@{k[1]} repeat {i + 1}: {n}/{len(qids)} runs, {bad} ungraded/unparsed/errored")
            runs.append(c)
        base[f"{k[0]}@{k[1]}"] = {"runs": runs, "mean": round(sum(runs) / len(runs), 3),
                                  "min": min(runs), "max": max(runs)}
    return base


@dataclass
class SpreadRow:
    arm: str
    model: str
    runs: list[int]
    mean: float | None
    band: tuple[float, float] | None
    ok: bool
    why: str


def gate_spread(repeats: list[list[dict]], qids: set[str], baseline: dict, tolerance: float
                ) -> tuple[int, list[SpreadRow]]:
    """`(exit, rows)` — the candidate is one run or N repeats; its per-(arm, model) MEAN must lie in
    `[baseline.min - tolerance, baseline.max + tolerance]`.

    * `none` is never a band: EVERY candidate repeat must score exactly 0.
    * exit 2 (could not vouch) for: a candidate repeat with a missing/ungraded/unparsed run; a
      baseline for a different question count; no (arm, model) shared with the baseline.
    * an (arm, model) the candidate measured but the baseline lacks is listed, never gated; one the
      baseline has but the candidate did not measure is "not measured" and exits 2 — a candidate
      that measured only `none` must not pass a baseline holding three arms.
    """
    if baseline.get("n_questions") != len(qids):
        return 2, [SpreadRow("*", "*", [], None, None, False,
                             f"COULD NOT VOUCH: baseline is over {baseline.get('n_questions')} questions, "
                             f"this set has {len(qids)}")]
    why = _snapshot_refusal(snapshot_ids(repeats, qids))
    if why:
        return 2, [SpreadRow("*", "*", [], None, None, False, f"COULD NOT VOUCH: {why}")]
    per = [_repeat_scores(r, qids) for r in repeats]
    keys = sorted(set().union(*per)) if per else []
    rows: list[SpreadRow] = []
    vouch, gated = True, 0
    for k in keys:
        name = f"{k[0]}@{k[1]}"
        runs, bad = [], False
        for p in per:
            c, n, nb = p.get(k, (0, 0, 0))
            bad |= n != len(qids) or nb > 0
            runs.append(c)
        mean = sum(runs) / len(runs)
        b = baseline.get(name)
        if bad:
            vouch = False
            rows.append(SpreadRow(k[0], k[1], runs, mean, None, False,
                                  "COULD NOT VOUCH: a repeat has missing, ungraded, unparsed or errored runs"))
            continue
        if k[0] == "none":
            gated += 1
            ok = all(c == 0 for c in runs)
            rows.append(SpreadRow(k[0], k[1], runs, mean, (0, 0), ok, "" if ok else "negative control scored above 0"))
            continue
        if b is None:
            rows.append(SpreadRow(k[0], k[1], runs, mean, None, True, "no baseline: reported, not gated"))
            continue
        gated += 1
        lo, hi = b["min"] - tolerance, b["max"] + tolerance
        ok = lo <= mean <= hi
        rows.append(SpreadRow(k[0], k[1], runs, mean, (lo, hi), ok, "" if ok else f"mean outside [{lo:g}, {hi:g}]"))
    measured = {f"{a}@{m}" for a, m in keys}
    for name in sorted(k for k in baseline if "@" in k and k not in measured):
        a, _, m = name.partition("@")
        vouch = False
        rows.append(SpreadRow(a, m, [], None, None, False, "COULD NOT VOUCH: not measured"))
    if not vouch or not gated:
        return 2, rows
    return (0 if all(r.ok for r in rows) else 1), rows


def render_spread(code: int, rows: list[SpreadRow]) -> str:
    lines = ["| arm | model | correct per repeat | mean | band | verdict |", "|---|---|---|---|---|---|"]
    for r in rows:
        band = "-" if r.band is None else ("0 exactly" if r.arm == "none" else f"[{r.band[0]:g}, {r.band[1]:g}]")
        mean = "-" if r.mean is None else f"{r.mean:.2f}"
        lines.append(f"| {r.arm} | {r.model} | {', '.join(map(str, r.runs)) or '-'} | {mean} | {band} | "
                     f"{r.why or 'ok'} |")
    lines.append({0: "GATE: PASS", 1: "GATE: FAIL", 2: "GATE: COULD NOT VOUCH"}[code])
    return "\n".join(lines)


# --------------------------------------------------------------------------- the relative gate
#
# Phase 1's exit criterion (d), as the operator chose it: RELATIVE, over N repeats of ONE run
# (same day, same question set, same model, same judge), so drift between days cancels out.
# The memlog spread is measured WITHIN the run (max − min over its repeats), never taken from a
# recorded baseline: "same day" is the point.

COMPARE_ARMS = ("l0", "l2", "both", "memlog", "none")


@dataclass
class CompareResult:
    code: int
    model: str | None
    means: dict[str, float]
    runs: dict[str, list[int]]
    clauses: list[tuple[str, bool, str]]   # (name, ok, detail)
    why: str = ""
    grader: str | None = None
    snapshot: str | None = None


#: An LLM grader id is `llm:<model>|prompt=<p>|thinking=<t>` (judge.JudgeConfig.id). Anything else under
#: `llm:` is a LEGACY bare judge id from before the judge identity — and its grade-time `validated` flag
#: came from a validation WITHOUT the plausible_wrong class, so it is not trusted.
LLM_GRADER = re.compile(r"^llm:[^|]+\|prompt=[a-z]+\|thinking=\S+$")


def gate_compare(repeats: list[list[dict]], qids: set[str], dirs: list | None = None,
                 allow_experimental: bool = False) -> CompareResult:
    """Exit 0 only if ALL hold, over the repeats:
      (1) mean(l2) >= mean(memlog) − (max(memlog) − min(memlog))
      (2) mean(both) >= mean(l0)
      (3) none == 0 in EVERY repeat.
    Exit 2 (could not vouch): no repeats; the same results dir passed twice; more than one model;
    any of the five arms missing from a repeat; a repeat with a missing, ungraded, unparsed or
    ERRORED run (`unvouchable`); a grade from a judge that was not validated or was `--force`d;
    grades from more than one GRADER: a regrade must be uniform; a grade with NO grader, or a legacy
    bare judge id (its `validated` flag predates the plausible_wrong class); a `rubric:` grader —
    EXPERIMENTAL, not a valid gate grader — unless `allow_experimental`;
    or reference arms that do not beat the negative control — `min(memlog) > max(none)` and
    `mean(l0) > 0` must both hold, because every arm at 0 satisfies clauses 1 and 2 trivially."""
    grader: str | None = None

    snaps = snapshot_ids(repeats, qids)
    snapshot = next(iter(snaps)) if len(snaps) == 1 else None

    def refuse(why: str, model=None) -> CompareResult:
        return CompareResult(2, model, {}, {}, [], f"COULD NOT VOUCH: {why}", grader, snapshot)

    if not repeats:
        return refuse("no repeats")
    if _snapshot_refusal(snaps):
        return refuse(_snapshot_refusal(snaps))
    if dirs is not None:
        real = [str(Path(d).resolve()) for d in dirs]
        if len(set(real)) != len(real):
            return refuse("the same results dir was passed more than once; repeats must be distinct runs")
    for i, rep in enumerate(repeats):
        loose = [r["key"] for r in rep if r["qid"] in qids and r.get("label") != "ungraded"
                 and (not r.get("judge_validated") or r.get("judge_forced"))]
        if loose:
            return refuse(f"repeat {i + 1}: {len(loose)} grade(s) from an unvalidated or --force judge")
    graders = {r.get("grader") for rep in repeats for r in rep if r["qid"] in qids and r.get("label") != "ungraded"}
    if len(graders) > 1:
        return refuse(f"the grades come from {len(graders)} different graders; regrade every repeat with ONE")
    grader = next(iter(graders), None)
    if grader is None:
        return refuse("grades carry no `grader` (legacy grades): regrade with a validated judge")
    if grader.startswith("rubric:"):
        if not allow_experimental:
            return refuse("the rubric grader is EXPERIMENTAL and not a valid gate grader (README); "
                          "pass --allow-experimental-grader to compute it anyway")
    elif not LLM_GRADER.match(grader):
        return refuse(f"grader {grader!r} is a legacy judge id; its validation predates plausible_wrong — regrade")
    per = [_repeat_scores(r, qids) for r in repeats]
    models = {m for p in per for (_, m) in p}
    if len(models) != 1:
        return refuse(f"expected ONE model across the repeats, found {sorted(models) or 'none'}")
    model = models.pop()
    runs: dict[str, list[int]] = {}
    for arm in COMPARE_ARMS:
        runs[arm] = []
        for i, p in enumerate(per):
            if (arm, model) not in p:
                return refuse(f"arm {arm} is missing from repeat {i + 1}", model)
            c, n, bad = p[(arm, model)]
            if n != len(qids) or bad:
                return refuse(f"{arm} repeat {i + 1}: {n}/{len(qids)} runs, {bad} ungraded/unparsed/errored", model)
            runs[arm].append(c)
    mean = {a: sum(v) / len(v) for a, v in runs.items()}
    if not (min(runs["memlog"]) > max(runs["none"]) and mean["l0"] > 0):
        return refuse(f"the reference arms do not beat the negative control (memlog {runs['memlog']}, "
                      f"l0 {runs['l0']}, none {runs['none']}): min(memlog) > max(none) and mean(l0) > 0 "
                      "are required, or a broken reader makes both clauses pass trivially", model)
    spread = max(runs["memlog"]) - min(runs["memlog"])
    floor = mean["memlog"] - spread
    c1 = mean["l2"] >= floor
    c2 = mean["both"] >= mean["l0"]
    c3 = all(c == 0 for c in runs["none"])
    clauses = [
        ("l2 >= memlog - spread", c1, f"{mean['l2']:.2f} vs {mean['memlog']:.2f} - {spread} = {floor:.2f}"),
        ("both >= l0", c2, f"{mean['both']:.2f} vs {mean['l0']:.2f}"),
        ("none == 0 every repeat", c3, ", ".join(map(str, runs["none"]))),
    ]
    return CompareResult(0 if (c1 and c2 and c3) else 1, model, mean, runs, clauses, grader=grader, snapshot=snapshot)


def _corpus_line(snap: str | None) -> str:
    return "LIVE (unpinned — not comparable across days)" if snap == LIVE else f"snapshot {snap}"


def render_compare(r: CompareResult) -> str:
    if r.code == 2 and not r.clauses:
        return f"grader: {r.grader or 'none'}\ncorpus: {r.snapshot or 'mixed'}\n{r.why}\nGATE: COULD NOT VOUCH"
    lines = [f"grader: {r.grader}", f"corpus: {_corpus_line(r.snapshot)}", f"model {r.model}, {len(r.runs['l0'])} repeat(s)", "| arm | correct per repeat | mean |", "|---|---|---|"]
    lines += [f"| {a} | {', '.join(map(str, r.runs[a]))} | {r.means[a]:.2f} |" for a in COMPARE_ARMS]
    lines += ["", "| clause | verdict | detail |", "|---|---|---|"]
    lines += [f"| {n} | {'ok' if ok else 'FAIL'} | {d} |" for n, ok, d in r.clauses]
    lines.append({0: "GATE: PASS", 1: "GATE: FAIL"}[r.code])
    return "\n".join(lines)


def render_gate(code: int, rows: list[GateRow], tolerance: int) -> str:
    lines = ["| arm | model | correct | expected | verdict |", "|---|---|---|---|---|"]
    for r in rows:
        exp = "-" if r.expected is None else f"{r.expected} ±{tolerance}"
        if r.arm == "none":
            exp = "0 exactly"
        lines.append(f"| {r.arm} | {r.model} | {r.correct}/{r.n} | {exp} | {'ok' if r.ok else r.why} |")
    lines.append({0: "GATE: PASS", 1: "GATE: FAIL", 2: "GATE: COULD NOT VOUCH"}[code])
    return "\n".join(lines)
