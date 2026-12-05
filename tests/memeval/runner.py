"""Answer every (question, arm, model) once, each in its own isolated process.

Raw output (`<key>.stream.jsonl`) and the per-run record (`<key>.json`) go under `--out`,
created 0700 and written 0600: on a real corpus they quote transcripts verbatim, so they
must stay beside the private question set and never enter a repository.

Resumable: a run whose record exists is not repeated. Stops STARTING runs once the spend in
`--out` (runs + judging, see `spend.spent_in`) reaches `--budget`.
"""
from __future__ import annotations

import json
import os
import shutil
import sys
import threading
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from pathlib import Path

from . import arms as A
from . import backends as B
from .spend import max_known_run_cost, spent_in, unknown_charge


class Budget:
    """Spend cap. A run whose cost is UNKNOWN (None: timed out) is charged the most
    expensive run seen — seeded from the records already in the results dir — or, while none is
    known, `spend.UNKNOWN_RUN_CEILING`; so an unknown never reads as free."""

    def __init__(self, cap: float, spent: float = 0.0, max_seen: float = 0.0):
        self.cap, self.spent, self.lock = cap, spent, threading.Lock()
        self.max_seen = max_seen

    def add(self, x: float | None):
        with self.lock:
            if x is None:
                self.spent += unknown_charge(self.max_seen)
            else:
                self.max_seen = max(self.max_seen, x)
                self.spent += x

    def exhausted(self) -> bool:
        with self.lock:
            return self.spent >= self.cap


@dataclass
class RunConfig:
    out: Path
    scratch_root: Path
    tools: A.ToolCommands
    bins: B.Binaries = field(default_factory=B.Binaries)
    profile: A.PromptProfile = field(default_factory=A.PromptProfile)
    extra_env: dict[str, str] = field(default_factory=dict)
    allow_third_party_raw_log: bool = False
    max_turns: int = B.MAX_TURNS
    #: the frozen snapshot's identity (`snapshot.Snapshot.identity()`), or None for the LIVE corpus.
    #: Written into EVERY record, so `gate` can refuse repeats taken on different corpora.
    snapshot: dict | None = None
    #: arm -> the identities of what that arm reads beyond the snapshot (the slim L0, the route session set,
    #: the handoff corpus, whether `log query` was offered). Written into the arm's records as `inputs`.
    arm_inputs: dict[str, dict] = field(default_factory=dict)


def load_questions(path: Path) -> list[dict]:
    return [json.loads(l) for l in Path(path).read_text().splitlines() if l.strip()]


def run_one(q: dict, arm: str, model: B.Model, cfg: RunConfig, bin_dir: Path, budget: Budget) -> dict | None:
    key = f"{q['id']}.{arm}.{model.key}"
    dest = cfg.out / f"{key}.json"
    if dest.exists():
        return json.loads(dest.read_text())
    if budget.exhausted():
        return None
    cwd = cfg.scratch_root / key
    cwd.mkdir(parents=True, exist_ok=True)
    lq = cfg.tools.log_query
    sp = A.system_prompt(arm, cfg.profile, lq)
    if model.backend == "opencode":
        rec0, lines = B.run_opencode(cfg.bins, model, arm, q["question"], sp, cwd, bin_dir, cfg.extra_env,
                                     cfg.allow_third_party_raw_log, cfg.max_turns, lq)
    else:
        rec0, lines = B.run_claude(cfg.bins, model, arm, q["question"], sp, cwd, bin_dir, cfg.extra_env,
                                   cfg.max_turns, lq)
    rec = {"key": key, "qid": q["id"], "arm": arm, "model": model.key, "model_id": model.model_id,
           "snapshot": cfg.snapshot, "inputs": cfg.arm_inputs.get(arm, {}), **rec0}
    budget.add(rec["cost"])
    raw = cfg.out / f"{key}.stream.jsonl"
    raw.write_text("\n".join(lines))
    raw.chmod(0o600)
    dest.write_text(json.dumps(rec, indent=1))
    dest.chmod(0o600)
    shutil.rmtree(cwd, ignore_errors=True)
    cost = "unknown" if rec["cost"] is None else f"${rec['cost']:.4f}"
    print(f"{key}: {cost} turns={rec['turns']} {rec['wall_s']:.0f}s spent=${budget.spent:.2f}",
          file=sys.stderr, flush=True)
    return rec


def run_all(questions: list[dict], arm_list: list[str], models: list[B.Model], cfg: RunConfig,
            budget: float, concurrency: int = 3) -> list[dict | None]:
    unknown = [a for a in arm_list if a not in A.ARMS]
    if unknown:
        raise ValueError(f"unknown arm(s) {unknown}; arms are {list(A.ARMS)}")
    why = A.third_party_refusal([m.key for m in models if not m.anthropic], arm_list,
                                cfg.allow_third_party_raw_log)
    if why:
        shutil.rmtree(cfg.scratch_root, ignore_errors=True)
        raise A.Refused(why)
    try:
        A.check_tools(arm_list, cfg.tools, cfg.scratch_root, agent_path=B.SYSTEM_PATH)
    except A.Refused:
        shutil.rmtree(cfg.scratch_root, ignore_errors=True)
        raise
    cfg.out.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(cfg.out, 0o700)
    bins = {arm: A.make_shims(cfg.scratch_root / f"bin-{arm}", arm, cfg.tools) for arm in arm_list}
    b = Budget(budget, spent_in(cfg.out), max_known_run_cost(cfg.out))
    jobs = [(q, arm, m) for q in questions for m in models for arm in arm_list]
    try:
        with ThreadPoolExecutor(max_workers=max(1, min(concurrency, 4))) as ex:
            return list(ex.map(lambda j: run_one(j[0], j[1], j[2], cfg, bins[j[1]], b), jobs))
    finally:
        shutil.rmtree(cfg.scratch_root, ignore_errors=True)
        print(f"total spend in {cfg.out}: ${b.spent:.4f}", file=sys.stderr)
