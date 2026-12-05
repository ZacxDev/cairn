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
import hashlib
import json
import os
import re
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
from memeval import handoffs as H  # noqa: E402
from memeval import judge as J  # noqa: E402
from memeval import kinds as K  # noqa: E402
from memeval import report as R  # noqa: E402
from memeval import route as RT  # noqa: E402
from memeval import runner as RU  # noqa: E402
from memeval import snapshot as S  # noqa: E402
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


#: A run with N > 1 repeats writes repeat k to `<out>/rep-<k>`; every other verb, handed `<out>`,
#: reads those subdirectories as the repeats (see `expand_repeats`).
REPEAT_PREFIX = "rep-"
#: The operator's decision (cairn#334, decision 3): at least 6 repeats per arm by default. At 3,
#: one arm's mean carried a standard error of ~1.1 answers (design §6.1).
DEFAULT_REPEATS = 6


def repeat_dirs(out: Path, n: int) -> list[Path]:
    return [out] if n == 1 else [out / f"{REPEAT_PREFIX}{k}" for k in range(1, n + 1)]


def expand_repeats(dirs: list[Path]) -> list[Path]:
    """Each dir that holds `rep-<k>` subdirectories stands for those repeats, in k order; any other
    dir is one repeat. A dir holding BOTH run records and repeat subdirs is ambiguous and refused."""
    out: list[Path] = []
    for d in dirs:
        d = Path(d)
        reps = sorted((x for x in d.glob(f"{REPEAT_PREFIX}*") if x.is_dir()
                       and x.name[len(REPEAT_PREFIX):].isdigit()), key=lambda x: int(x.name[len(REPEAT_PREFIX):]))
        if reps and any(R.load(d)):
            raise SystemExit(f"{d}: holds both run records and {REPEAT_PREFIX}* repeat dirs; pass one or the other")
        out += reps or [d]
    return out


def _common(p: argparse.ArgumentParser, questions_required: bool = True) -> None:
    p.add_argument("--questions", type=Path, required=questions_required,
                   help="question set (JSONL). Private sets live OUTSIDE the repo")
    p.add_argument("--out", type=Path, required=True, help="results dir (created 0700)")
    p.add_argument("--claude-bin", help="argv prefix for `claude` (default: `claude` on PATH)")


HERE = Path(__file__).resolve().parent

#: A nix store path a wrapper script names: `/nix/store/<hash>-<name>`.
STORE_REF = re.compile(rb"/nix/store/[0-9a-z]{32}-([A-Za-z0-9+._?=-]+)")
#: Wrapper scripts are scanned for the store paths they name only up to this size (a client BINARY is not scanned).
SCAN_MAX = 1 << 20


def client_identity(argv: list[str]) -> dict:
    """What a run records as the `cairn` client it resolved (`inputs.cairn_client`), and what `report`/`gate` refuse
    to pool across (audit round 1, 🟡 3). Every argv element that is a file becomes `<name>@<sha256[:16]>`, `<name>`
    being its nix store directory (`<hash>-<pname>`) when it lives in the store, else its basename; other elements
    stay literal. CONTENT-BOUND, not path-bound: the same client built into two scratch dirs is the same client.

    `refs` names the `cairn` store paths a wrapper SCRIPT points at (the PATH `cairn` is `cairn-with-receipt`, which
    execs `…-cairn-go-<rev>/bin/cairn`): informative only — the wrapper's sha256 already changes with them."""
    parts, refs = [], set()
    for a in argv:
        f = Path(a)
        if not f.is_file():
            parts.append(a)
            continue
        real = f.resolve()
        data = real.read_bytes()
        name = real.parts[3] if real.parts[1:3] == ("nix", "store") and len(real.parts) > 3 else real.name
        parts.append(f"{name}@{hashlib.sha256(data).hexdigest()[:16]}")
        if len(data) <= SCAN_MAX and b"\0" not in data[:4096]:
            refs |= {m.decode() for m in STORE_REF.findall(data) if b"cairn" in m}
    return {"argv": parts, "refs": sorted(refs)}


def _ablation_inputs(a, arm_list: list[str], snap: S.Snapshot, tools: A.ToolCommands, tmp: Path) -> dict[str, dict]:
    """Wire the Phase 3a arms' extra inputs into `tools` and return `arm -> inputs` for the records. Every input is
    a FROZEN artifact checked against the run's snapshot; a missing one is a refusal (SnapshotError), never a
    fallback to the full or the live corpus."""
    inputs: dict[str, dict] = {}
    if set(arm_list) & A.SLIM_ARMS:
        if not a.l0_slim:
            raise S.SnapshotError(f"arm(s) {sorted(set(arm_list) & A.SLIM_ARMS)} need --l0-slim (kinds.py slim)")
        slim = K.load_slim(a.l0_slim, snap)
        tools.l0_slim_home = str(K.slim_copy(slim, tmp / "slim"))
        for arm in set(arm_list) & A.SLIM_ARMS:
            inputs.setdefault(arm, {})["l0_slim"] = slim.identity()
    if set(arm_list) & A.ROUTE_ARMS:
        if not a.route_sessions:
            raise S.SnapshotError(f"arm(s) {sorted(set(arm_list) & A.ROUTE_ARMS)} need --route-sessions")
        try:
            _, sha = RT.load_sessions(a.route_sessions, snap.id)
        except ValueError as e:
            raise S.SnapshotError(str(e)) from None
        copy = tmp / "route-sessions.json"           # a private copy: the file cannot change under the run
        shutil.copyfile(a.route_sessions, copy)
        copy.chmod(0o444)
        tools.route = [sys.executable, str(HERE / "route.py"), "--sessions", str(copy)]
        for arm in set(arm_list) & A.ROUTE_ARMS:
            inputs.setdefault(arm, {})["route_sessions_sha256"] = sha
    if set(arm_list) & A.HANDOFF_ARMS:
        if not a.handoff_corpus:
            raise S.SnapshotError(f"arm(s) {sorted(set(arm_list) & A.HANDOFF_ARMS)} need --handoff-corpus")
        try:
            body = H.load(a.handoff_corpus)
        except H.CorpusError as e:
            raise S.SnapshotError(f"handoff corpus: {e}") from None
        if body["cutoff"] != snap.manifest["cutoff"]:
            raise S.SnapshotError(f"handoff corpus cutoff {body['cutoff']} is not the snapshot's {snap.manifest['cutoff']}")
        tools.handoff = [sys.executable, str(HERE / "handoffs.py"), "--corpus", str(Path(a.handoff_corpus).resolve())]
        for arm in set(arm_list) & A.HANDOFF_ARMS:
            inputs.setdefault(arm, {})["handoff_corpus"] = H.identity(body)
    return inputs


def pin_argv(argv: list[str] | None) -> list[str] | None:
    """Every argv element that is a file, replaced by its FINAL path (symlinks resolved), once, at run start.

    🔴 THE SHIM MUST EXEC THE BYTES THAT WERE HASHED. The default client is `~/.local/bin/cairn`, a home-manager
    symlink every switch re-points; hashed once but exec'd through the symlink on every call, a switch landing
    mid-run changed the client while every record kept the start-of-run identity (audit round 2, 🟡 2). A store
    path does not change under a run. A private reader that names its OWN client (the L2 clamp) must take it as an
    argv element (`--client PATH`), so it is pinned and hashed here like the rest."""
    if argv is None:
        return None
    return [str(Path(x).resolve()) if Path(x).is_file() else x for x in argv]


def _run_inputs(tools: A.ToolCommands) -> dict:
    """The RUN-level inputs every record carries, whatever its arm: whether `log query` was offered, and the
    `cairn` client(s) the run resolved. Recorded for every arm alike, so a declared legacy record (`--legacy-inputs`)
    means the same thing in every arm."""
    out = {"log_query": tools.log_query, "cairn_client": client_identity(tools.cairn)}
    if tools.cairn_log is not None:
        out["cairn_log_client"] = client_identity(tools.cairn_log)
    return out


def cmd_run(a) -> int:
    models = [B.resolve_model(m) for m in a.models.split(",")]
    arm_list = a.arms.split(",")
    tmp = None
    snap_id = None
    arm_inputs: dict[str, dict] = {}
    new = sorted(set(arm_list) & (A.SLIM_ARMS | A.ROUTE_ARMS | A.HANDOFF_ARMS))
    if new and (a.synthetic or not a.snapshot):
        print(f"run: arm(s) {new} compare against the frozen corpus and need --snapshot", file=sys.stderr)
        return 2
    if a.synthetic:
        if a.snapshot:
            print("run: --snapshot does not apply to --synthetic (the synthetic world is already fixed)", file=sys.stderr)
            return 2
        tmp = Path(tempfile.mkdtemp(prefix="memeval-world-"))
        world = W.build(tmp)
        questions, tools = world.questions, world.tools
        tools.log_query = not a.no_query
    else:
        if not a.questions:
            print("run: --questions is required (or --synthetic)", file=sys.stderr)
            return 2
        questions = a.questions
        cairn = shlex.split(a.cairn_cmd) if a.cairn_cmd else [shutil.which("cairn") or str(Path("~/.local/bin/cairn").expanduser())]
        # no bare-name fallback: an unresolved tool stays unset and `check_tools` refuses it
        memlog = shlex.split(a.memlog_cmd) if a.memlog_cmd else ([shutil.which("memlog")] if shutil.which("memlog") else [])
        tools = A.ToolCommands(cairn=cairn, cairn_log=shlex.split(a.cairn_log_cmd) if a.cairn_log_cmd else None,
                               memlog=memlog, env={"HOME": str(Path.home())}, log_query=not a.no_query)
        if a.snapshot:
            try:
                snap = S.load(a.snapshot)
                if set(arm_list) & A.LOG_ARMS:
                    served = S.served(snap)
                    tools.log_env = {"CAIRN_CONFIG": served["client_env"], "MEMEVAL_SNAPSHOT_ID": snap.id}
                tmp = Path(tempfile.mkdtemp(prefix="memeval-l0-"))
                tools.l0_home = str(S.l0_copy(snap, tmp))
                arm_inputs = _ablation_inputs(a, arm_list, snap, tools, tmp)
            except S.SnapshotError as e:
                print(f"run: refusing — {e}", file=sys.stderr)
                if tmp:
                    shutil.rmtree(tmp, ignore_errors=True)
                return 2
            snap_id = snap.identity()
            print(f"run: snapshot {snap.id} (created {snap_id['created']}, cutoff {snap_id['cutoff']})", file=sys.stderr)
        else:
            print("run: ⚠ NO --snapshot — the LIVE corpus; these runs are not comparable with runs on another day",
                  file=sys.stderr)
    tools.cairn, tools.cairn_log = pin_argv(tools.cairn), pin_argv(tools.cairn_log)
    run_inputs = _run_inputs(tools)
    arm_inputs = {arm: {**arm_inputs.get(arm, {}), **run_inputs} for arm in arm_list}
    print(f"run: cairn client {' '.join(run_inputs['cairn_client']['argv'])}"
          + (f" (-> {', '.join(run_inputs['cairn_client']['refs'])})" if run_inputs['cairn_client']['refs'] else ""),
          file=sys.stderr)
    extra = {"MEMLOG_DB": os.environ["MEMLOG_DB"]} if os.environ.get("MEMLOG_DB") else {}
    qs = RU.load_questions(questions)
    if a.only:
        ids = set(a.only.split(","))
        qs = [q for q in qs if q["id"] in ids]
    if a.repeats < 1:
        print("run: --repeats must be at least 1", file=sys.stderr)
        return 2
    dirs = repeat_dirs(a.out, a.repeats)
    try:
        for i, d in enumerate(dirs):
            # --budget is the TOTAL over every repeat: each repeat may spend what the others left
            left = a.budget - sum(spent_in(x) for x in dirs if x != d)
            if a.repeats > 1:
                print(f"run: repeat {i + 1}/{a.repeats} -> {d}", file=sys.stderr)
            cfg = RU.RunConfig(out=d, scratch_root=Path(tempfile.mkdtemp(prefix="memeval-run-")), tools=tools,
                               bins=_bins(a), profile=A.PromptProfile.load(a.prompt_profile), extra_env=extra,
                               allow_third_party_raw_log=a.allow_third_party_raw_log, max_turns=a.max_turns,
                               snapshot=snap_id, arm_inputs=arm_inputs)
            RU.run_all(qs, arm_list, models, cfg, left, a.concurrency)
            if a.repeats > 1 and a.out.is_dir():
                os.chmod(a.out, 0o700)      # run_all made it as a PARENT, under the umask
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
    reps = expand_repeats([a.out])
    total = lambda: spent_in(a.out) + sum(spent_in(d) for d in reps if d != a.out)  # noqa: E731
    scratch = Path(tempfile.mkdtemp(prefix="memeval-judge-"))
    try:
        if a.rubric:
            return _rubric(a, qs)
        if a.validate:
            if total() >= a.budget:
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
            # a validation in `--out` itself licenses every repeat under it
            vals = list(a.validation) + [f for f in a.out.glob("judge-validation-*.json") if a.out not in reps]
            if not (a.force or J.validated(a.out, cfg, qs, vals)):
                print(f"judge: refusing to grade — no passing validation for {cfg.id} on this question set in "
                      f"{a.out} or --validation (run --validate first, or --force)", file=sys.stderr)
                return 2
            for d in reps:
                if total() >= a.budget:
                    print(f"judge: budget ${a.budget} already spent in {a.out}", file=sys.stderr)
                    return 2
                cost = J.grade(qs, d, scratch, cfg, bins, a.concurrency, forced=a.force, regrade=a.regrade,
                               extra_validation=vals)
                print(f"grading spend{'' if d == a.out else ' (' + d.name + ')'}: ${cost:.4f}")
    finally:
        shutil.rmtree(scratch, ignore_errors=True)
    print(f"total spend in {a.out}: ${total():.4f}")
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
    return [r for d in expand_repeats([a.out]) for r in R.load(d) if r["qid"] in qs], qs


def _legacy(a, verb: str) -> tuple[bool, dict | None]:
    try:
        legacy = json.loads(a.legacy_inputs) if a.legacy_inputs else None
    except json.JSONDecodeError as e:
        print(f"{verb}: --legacy-inputs is not JSON: {e}", file=sys.stderr)
        return False, None
    if legacy is not None and not isinstance(legacy, dict):
        print(f"{verb}: --legacy-inputs must be a JSON object", file=sys.stderr)
        return False, None
    return True, legacy


def _pool(a, recs: list[dict], verb: str) -> list[str] | None:
    """Print the pooling notes (overrides used) and return them, or print the refusal and return None."""
    ok, legacy = _legacy(a, verb)
    if not ok:
        return None
    why, notes = R.pool_check(recs, legacy, a.pool_clients)
    if why:
        print(f"{verb}: refusing — {why}", file=sys.stderr)
        return None
    for n in notes:
        print(f"pooling: {n}")
    return notes


def cmd_report(a) -> int:
    recs, qs = _recs_and_qs(a)
    if _pool(a, recs, "report") is None:
        return 2
    print(R.render(recs, qs, per_question=not a.aggregate_only))
    reps = expand_repeats([a.out])
    print(f"total spend in {a.out} (runs + judging): "
          f"${spent_in(a.out) + sum(spent_in(d) for d in reps if d != a.out):.4f}")
    return 0


def _repeats(a) -> tuple[list[list[dict]], set[str]]:
    qs = {q["id"] for q in RU.load_questions(a.questions)}
    a.outs = expand_repeats(a.outs)
    return [[r for r in R.load(d) if r["qid"] in qs] for d in a.outs], qs


def cmd_gate(a) -> int:
    if sum(map(bool, (a.expect, a.baseline, a.compare))) != 1:
        print("gate: pass exactly one of --compare (Phase 1: relative, within one run's repeats), "
              "--baseline (Phase 0: a recorded spread) or --expect (point values)", file=sys.stderr)
        return 2
    reps, qids = _repeats(a)
    cand = [r for rep in reps for r in rep]
    base = json.loads(a.baseline.read_text()) if a.baseline else None
    # --baseline: the candidate pools with the BASELINE's recorded inputs too, not only with its own repeats
    if _pool(a, cand + (R.baseline_records(base) if base is not None else []), "gate") is None:
        print("GATE: COULD NOT VOUCH")
        return 2
    if a.compare:
        res = R.gate_compare(reps, qids, dirs=a.outs, allow_experimental=a.allow_experimental_grader)
        print(R.render_compare(res))
        return res.code
    if a.baseline:
        code, rows = R.gate_spread(reps, qids, base, a.tolerance)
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
    notes = _pool(a, [r for rep in reps for r in rep], "baseline")
    if notes is None:
        return 2
    try:
        base = R.make_baseline(reps, qids, _legacy(a, "baseline")[1])
        if notes:
            base["pooling"] = notes
    except ValueError as e:
        print(f"baseline: refusing — {e}", file=sys.stderr)
        return 2
    a.write.parent.mkdir(parents=True, exist_ok=True)
    a.write.write_text(json.dumps(base, indent=1) + "\n")
    a.write.chmod(0o600)
    for k, v in base.items():
        if "@" in k:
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
              f"in_cairn={r['answer_in_cairn']} (declared {r['declared_in_cairn']}) stratum={r['stratum'] or '-'} "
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
    r.add_argument("--budget", type=float, default=3.0,
                   help="stop starting runs once spend in --out (ALL repeats together) reaches this (USD)")
    r.add_argument("--repeats", type=int, default=DEFAULT_REPEATS,
                   help=f"answer every (question, arm, model) this many times (default {DEFAULT_REPEATS}); "
                        f"with N > 1 repeat k goes to --out/{REPEAT_PREFIX}k")
    r.add_argument("--snapshot", type=Path,
                   help="a FROZEN corpus snapshot dir (MANIFEST.json): l0 reads a copy of its cache, l2/both "
                        "require its served L2, and every record carries its id. Without it: the live corpus")
    r.add_argument("--concurrency", type=int, default=3)
    r.add_argument("--max-turns", type=int, default=B.MAX_TURNS)
    r.add_argument("--prompt-profile", type=Path, help="JSON {preamble, scope_hint}; private, beside the set")
    r.add_argument("--cairn-cmd", help="argv prefix for the curated verbs (default: `cairn` on PATH)")
    r.add_argument("--cairn-log-cmd", help="argv prefix for `log <verb>` (default: the --cairn-cmd binary)")
    r.add_argument("--memlog-cmd", help="argv prefix for the external raw-log reader (default: `memlog` on PATH)")
    r.add_argument("--opencode-bin")
    r.add_argument("--opencode-auth", help="opencode auth.json holding the provider key")
    r.add_argument("--allow-third-party-raw-log", action="store_true",
                   help="let a non-Anthropic model run the raw-log arms (sends transcript text to it)")
    r.add_argument("--no-query", action="store_true",
                   help="withdraw `cairn log query` from every arm's walls and tool text (a frozen snapshot cannot "
                        "serve it); recorded in each record's `inputs`")
    r.add_argument("--l0-slim", type=Path, help="the slim L0 artifact dir (kinds.py slim) for the both-slim* arms")
    r.add_argument("--route-sessions", type=Path,
                   help="JSON {snapshot_id, sessions}: the sessions the citation pointers of both-slim+route name")
    r.add_argument("--handoff-corpus", type=Path, help="a frozen handoff corpus (handoffs.py freeze) for l2+handoff")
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

    def pooling(p: argparse.ArgumentParser) -> None:
        p.add_argument("--legacy-inputs", metavar="JSON",
                       help="records written before `inputs` existed carry none, and are refused beside recorded ones; "
                            "this DECLARES theirs (a JSON object, e.g. {\"log_query\": false, \"cairn_client\": "
                            "\"cairn-go-015c977\"}) and is printed in the output")
        p.add_argument("--pool-clients", metavar="REASON",
                       help="pool repeats whose `cairn_client` differs (or is unrecorded): only for clients KNOWN to be "
                            "equivalent for the verbs the arms run; the reason is printed in the output")

    rp = sub.add_parser("report")
    _common(rp)
    pooling(rp)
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
        pooling(g)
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
