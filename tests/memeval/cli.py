#!/usr/bin/env python3
"""memeval — the memory eval harness and regression gate. See `tests/memeval/README.md`.

    python3 tests/memeval/cli.py run      --questions Q --out DIR --arms l0,memlog,none --models flash ...
    python3 tests/memeval/cli.py judge    --questions Q --out DIR --validate | --grade
    python3 tests/memeval/cli.py report   --questions Q --out DIR [--aggregate-only]
    python3 tests/memeval/cli.py baseline --questions Q --out REP1 --out REP2 ... --write BASE.json
    python3 tests/memeval/cli.py gate     --questions Q --out DIR [--out DIR2 ...] --baseline BASE.json --tolerance 1
    python3 tests/memeval/cli.py verify   --questions Q --cache ROOT [--transcripts F | --db F]
    python3 tests/memeval/cli.py run --synthetic ...   # the in-repo synthetic world, no private data
"""
from __future__ import annotations

import argparse
import json
import os
import shlex
import shutil
import sys
import tempfile
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
    __package__ = "memeval"  # noqa: A001

from memeval import arms as A  # noqa: E402
from memeval import backends as B  # noqa: E402
from memeval import judge as J  # noqa: E402
from memeval import report as R  # noqa: E402
from memeval import runner as RU  # noqa: E402
from memeval import verify as V  # noqa: E402
from memeval import world as W  # noqa: E402
from memeval.spend import spent_in  # noqa: E402


def _bins(a) -> B.Binaries:
    b = B.Binaries()
    if a.claude_bin:
        b.claude = shlex.split(a.claude_bin)
    if getattr(a, "opencode_bin", None):
        b.opencode = shlex.split(a.opencode_bin)
    if getattr(a, "opencode_auth", None):
        b.opencode_auth = Path(a.opencode_auth)
    return b


def _common(p: argparse.ArgumentParser, questions_required: bool = True) -> None:
    p.add_argument("--questions", type=Path, required=questions_required,
                   help="question set (JSONL). Private sets live OUTSIDE the repo")
    p.add_argument("--out", type=Path, required=True, help="results dir (created 0700)")
    p.add_argument("--claude-bin", help="argv prefix for `claude` (default: `claude` on PATH)")


def cmd_run(a) -> int:
    models = [B.resolve_model(m) for m in a.models.split(",")]
    arm_list = a.arms.split(",")
    tmp = None
    if a.synthetic:
        tmp = Path(tempfile.mkdtemp(prefix="memeval-world-"))
        world = W.build(tmp)
        questions, tools = world.questions, world.tools
    else:
        if not a.questions:
            print("run: --questions is required (or --synthetic)", file=sys.stderr)
            return 2
        questions = a.questions
        cairn = shlex.split(a.cairn_cmd) if a.cairn_cmd else [shutil.which("cairn") or str(Path("~/.local/bin/cairn").expanduser())]
        # no bare-name fallback: an unresolved tool stays unset and `check_tools` refuses it
        memlog = shlex.split(a.memlog_cmd) if a.memlog_cmd else ([shutil.which("memlog")] if shutil.which("memlog") else [])
        tools = A.ToolCommands(cairn=cairn, cairn_log=shlex.split(a.cairn_log_cmd) if a.cairn_log_cmd else None,
                               memlog=memlog, env={"HOME": str(Path.home())})
    extra = {"MEMLOG_DB": os.environ["MEMLOG_DB"]} if os.environ.get("MEMLOG_DB") else {}
    cfg = RU.RunConfig(out=a.out, scratch_root=Path(tempfile.mkdtemp(prefix="memeval-run-")), tools=tools,
                       bins=_bins(a), profile=A.PromptProfile.load(a.prompt_profile), extra_env=extra,
                       allow_third_party_raw_log=a.allow_third_party_raw_log, max_turns=a.max_turns)
    qs = RU.load_questions(questions)
    if a.only:
        ids = set(a.only.split(","))
        qs = [q for q in qs if q["id"] in ids]
    try:
        RU.run_all(qs, arm_list, models, cfg, a.budget, a.concurrency)
    except A.Refused as e:
        print(e, file=sys.stderr)
        return 2
    finally:
        if tmp:
            shutil.rmtree(tmp, ignore_errors=True)
    return 0


def cmd_judge(a) -> int:
    cfg = J.JudgeConfig(B.resolve_model(a.judge_model), a.judge_prompt, a.thinking)
    qs = RU.load_questions(a.questions)
    if a.only:
        qs = [q for q in qs if q["id"] in set(a.only.split(","))]
    bins = _bins(a)
    a.out.mkdir(parents=True, exist_ok=True, mode=0o700)
    scratch = Path(tempfile.mkdtemp(prefix="memeval-judge-"))
    try:
        if a.rubric:
            return _rubric(a, qs)
        if a.validate:
            if spent_in(a.out) >= a.budget:
                print(f"judge: budget ${a.budget} already spent in {a.out}", file=sys.stderr)
                return 2
            out = a.out / f"judge-validation-{cfg.model.key}-{a.judge_prompt}-t{a.thinking}.json"
            res = J.validate(qs, out, scratch, cfg, bins, a.concurrency)
            print(f"judge controls ({cfg.id}): {res['agree']}/{res['n']} agree [{J.class_summary(res)}], "
                  f"${res['cost']:.4f}")
            for r in res["rows"]:
                if r["want"] != r["got"]:
                    print(f"  MISS {r['qid']} {r['control']}: want {r['want']} got {r['got']}")
            if not J.passes(res, cfg.id, J.questions_sha(qs), len(qs)):
                print("judge: this validation does NOT license grading (every control must agree, and every "
                      "question needs a plausible_wrong control)")
                return 1
        if a.grade:
            if not (a.force or J.validated(a.out, cfg, qs, a.validation)):
                print(f"judge: refusing to grade — no passing validation for {cfg.id} on this question set in "
                      f"{a.out} or --validation (run --validate first, or --force)", file=sys.stderr)
                return 2
            if spent_in(a.out) >= a.budget:
                print(f"judge: budget ${a.budget} already spent in {a.out}", file=sys.stderr)
                return 2
            cost = J.grade(qs, a.out, scratch, cfg, bins, a.concurrency, forced=a.force, regrade=a.regrade,
                           extra_validation=a.validation)
            print(f"grading spend: ${cost:.4f}")
    finally:
        shutil.rmtree(scratch, ignore_errors=True)
    print(f"total spend in {a.out}: ${spent_in(a.out):.4f}")
    return 0


def _rubric(a, qs) -> int:
    """`judge --rubric` (EXPERIMENTAL): validate the rubric on its six control classes, then grade by key-fact
    patterns. No LLM is consulted."""
    from memeval import rubric as RB
    if a.validate:
        res = RB.validate(qs)
        out = a.out / "rubric-validation.json"
        out.write_text(json.dumps(res, indent=1))
        out.chmod(0o600)
        print(f"rubric controls: {res['agree']}/{res['n']} agree [" +
              ", ".join(f"{c} {v['agree']}/{v['n']}" for c, v in res["per_class"].items() if v["n"]) + "]")
        for r in res["rows"]:
            if r["want"] != r["got"]:
                print(f"  MISS {r['qid']} {r['control']}: want {r['want']} got {r['got']} ({r['reason']})")
        if not RB.passes(res, qs):
            print("rubric: this validation does NOT license grading")
            return 1
    if a.grade:
        if not (a.force or J.rubric_validated(a.out, qs, a.validation)):
            print("judge: refusing to grade — no passing rubric validation (run --rubric --validate, or --force)",
                  file=sys.stderr)
            return 2
        n = J.rubric_grade(qs, a.out, forced=a.force, regrade=a.regrade, extra_validation=a.validation)
        print(f"rubric grading: {n} run(s) graded")
    return 0


def _recs_and_qs(a):
    qs = {q["id"]: q for q in RU.load_questions(a.questions)}
    return [r for r in R.load(a.out) if r["qid"] in qs], qs


def cmd_report(a) -> int:
    recs, qs = _recs_and_qs(a)
    print(R.render(recs, qs, per_question=not a.aggregate_only))
    print(f"total spend in {a.out} (runs + judging): ${spent_in(a.out):.4f}")
    return 0


def _repeats(a) -> tuple[list[list[dict]], set[str]]:
    qs = {q["id"] for q in RU.load_questions(a.questions)}
    return [[r for r in R.load(d) if r["qid"] in qs] for d in a.outs], qs


def cmd_gate(a) -> int:
    if sum(map(bool, (a.expect, a.baseline, a.compare))) != 1:
        print("gate: pass exactly one of --compare (Phase 1: relative, within one run's repeats), "
              "--baseline (Phase 0: a recorded spread) or --expect (point values)", file=sys.stderr)
        return 2
    reps, qids = _repeats(a)
    if a.compare:
        res = R.gate_compare(reps, qids, dirs=a.outs, allow_experimental=a.allow_experimental_grader)
        print(R.render_compare(res))
        return res.code
    if a.baseline:
        code, rows = R.gate_spread(reps, qids, json.loads(a.baseline.read_text()), a.tolerance)
        print(R.render_spread(code, rows))
        return code
    if len(reps) != 1:
        print("gate: --expect compares ONE results dir; use --baseline for repeats", file=sys.stderr)
        return 2
    code, rows = R.gate(reps[0], qids, R.parse_expect(a.expect), int(a.tolerance))
    print(R.render_gate(code, rows, int(a.tolerance)))
    return code


def cmd_baseline(a) -> int:
    reps, qids = _repeats(a)
    try:
        base = R.make_baseline(reps, qids)
    except ValueError as e:
        print(f"baseline: refusing — {e}", file=sys.stderr)
        return 2
    a.write.parent.mkdir(parents=True, exist_ok=True)
    a.write.write_text(json.dumps(base, indent=1) + "\n")
    a.write.chmod(0o600)
    for k, v in base.items():
        if isinstance(v, dict):
            print(f"{k}: runs={v['runs']} mean={v['mean']} min={v['min']} max={v['max']}")
    return 0


def cmd_verify(a) -> int:
    qs = RU.load_questions(a.questions)
    rows = V.check(qs, V.cairn_corpus(a.cache), transcripts=a.transcripts, db=a.db)
    bad = 0
    for r in rows:
        good = V.ok(r)
        bad += not good
        print(f"{r['id']}: schema={r['schema'] or 'ok'} provenance={r['provenance_ok']} "
              f"in_cairn={r['answer_in_cairn']} (declared {r['declared_in_cairn']}) "
              f"secrets={r['secrets'] or 'none'} {'OK' if good else 'FAIL'}")
    return 1 if bad else 0


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(prog="memeval")
    sub = ap.add_subparsers(dest="cmd", required=True)

    r = sub.add_parser("run")
    _common(r, questions_required=False)
    r.add_argument("--synthetic", action="store_true", help="the in-repo synthetic world (questions + tools)")
    r.add_argument("--arms", default="l0,l2,both,none", help=f"comma list of {','.join(A.ARMS)}")
    r.add_argument("--models", default="haiku", help=f"comma list of {sorted(B.MODELS)} or claude:<id>/opencode:<id>")
    r.add_argument("--only", help="comma-separated question ids")
    r.add_argument("--budget", type=float, default=3.0, help="stop starting runs once spend in --out reaches this (USD)")
    r.add_argument("--concurrency", type=int, default=3)
    r.add_argument("--max-turns", type=int, default=B.MAX_TURNS)
    r.add_argument("--prompt-profile", type=Path, help="JSON {preamble, scope_hint}; private, beside the set")
    r.add_argument("--cairn-cmd", help="argv prefix for the curated verbs (default: `cairn` on PATH)")
    r.add_argument("--cairn-log-cmd", help="argv prefix for `log <verb>` (default: the --cairn-cmd binary)")
    r.add_argument("--memlog-cmd", help="argv prefix for the external raw-log reader (default: `memlog` on PATH)")
    r.add_argument("--opencode-bin")
    r.add_argument("--opencode-auth", help="opencode auth.json holding the provider key")
    r.add_argument("--allow-third-party-raw-log", action="store_true",
                   help="let a non-Anthropic model run the l2/both/memlog arms (sends transcript text to it)")
    r.set_defaults(fn=cmd_run)

    j = sub.add_parser("judge")
    _common(j)
    j.add_argument("--validate", action="store_true")
    j.add_argument("--grade", action="store_true")
    j.add_argument("--force", action="store_true", help="grade without a full-agreement validation")
    j.add_argument("--judge-model", default=J.DEFAULT_JUDGE)
    j.add_argument("--judge-prompt", choices=sorted(J.JUDGE_PROMPTS), default="default",
                   help="`strict` lists the gold's key facts and requires each")
    j.add_argument("--thinking", type=int, help="the judge's MAX_THINKING_TOKENS (part of the judge's identity)")
    j.add_argument("--validation", type=Path, action="append", default=[],
                   help="a passing validation file from another results dir (same judge, same question set)")
    j.add_argument("--regrade", action="store_true", help="re-grade EVERY run, overwriting existing grades")
    j.add_argument("--rubric", action="store_true",
                   help="EXPERIMENTAL, not a valid gate grader yet (see README): grade by the questions' key_facts "
                        "patterns (rubric.py); no LLM is consulted")
    j.add_argument("--only")
    j.add_argument("--budget", type=float, default=3.0)
    j.add_argument("--concurrency", type=int, default=3)
    j.set_defaults(fn=cmd_judge)

    rp = sub.add_parser("report")
    _common(rp)
    rp.add_argument("--aggregate-only", action="store_true", help="omit the per-question table")
    rp.set_defaults(fn=cmd_report)

    for name, fn in (("gate", cmd_gate), ("baseline", cmd_baseline)):
        g = sub.add_parser(name)
        g.add_argument("--questions", type=Path, required=True)
        g.add_argument("--out", dest="outs", type=Path, action="append", required=True,
                       help="a results dir; repeat it once per repeat")
        if name == "gate":
            g.add_argument("--baseline", type=Path, help="recorded spread (JSON from `baseline --write`)")
            g.add_argument("--compare", action="store_true",
                           help="Phase 1 relative gate over the repeats of ONE run: l2 >= memlog - spread, "
                                "both >= l0, none == 0. Grade with a validated LLM judge: rubric grades "
                                "(judge --rubric) are EXPERIMENTAL and not a valid gate grader yet")
            g.add_argument("--allow-experimental-grader", action="store_true",
                           help="let --compare compute a verdict over rubric grades (EXPERIMENTAL; not a valid gate)")
            g.add_argument("--expect", help="point values arm[@model]=N,… for ONE results dir (the synthetic gate)")
            g.add_argument("--tolerance", type=float, default=1,
                           help="answers allowed outside the band: [min-T, max+T] for --baseline, N±T for --expect")
        else:
            g.add_argument("--write", type=Path, required=True, help="where to record the spread (private)")
        g.set_defaults(fn=fn)

    v = sub.add_parser("verify")
    v.add_argument("--questions", type=Path, required=True)
    v.add_argument("--cache", type=Path, action="append", default=[], help="curated cache root (repeatable)")
    v.add_argument("--transcripts", type=Path)
    v.add_argument("--db", type=Path)
    v.set_defaults(fn=cmd_verify)

    a = ap.parse_args(argv)
    return a.fn(a)


if __name__ == "__main__":
    sys.exit(main())
