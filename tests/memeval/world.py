"""The SYNTHETIC fixture world: an invented curated store and invented transcripts.

`build(dest)` materialises it under `dest` and returns the paths plus the `ToolCommands`
that wire each arm's shim to it:
  * the curated verbs run the REAL Python `cairn` client (the repo's oracle) over a cache
    root built here, offline — so the l0 arm reads real `recall`/`search` output;
  * cairn's `log` verbs and `memlog` run `fixture/fake_raw_log.py`, a STUB over the same
    transcripts (the real `log` verbs are built elsewhere against the contract);
  * every wrapped tool runs under `env -i` with exactly the env below, so nothing from the
    developer's environment (a real `CAIRN_URL`, a session id that would write a read
    ledger) reaches it.

Every name, number and date in `fixture/` is invented; nothing here came from a transcript.
"""
from __future__ import annotations

import json
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path

from .arms import ToolCommands
from .backends import SYSTEM_PATH

HERE = Path(__file__).resolve().parent
FIXTURE = HERE / "fixture"
REPO = HERE.parent.parent
CAIRN_CLIENT = REPO / "cairn"


@dataclass
class World:
    root: Path
    cache: Path
    transcripts: Path
    questions: Path
    tools: ToolCommands


def entry_text(e: dict) -> str:
    return "\n".join([
        "---", f"service: {e['service']}", f"scope: {e['scope']}", "sensitivity: internal", "---", "",
        "## What it is", e["what"], "",
        "## Pointers", *[f"- {p}" for p in e["pointers"]], "",
        "## Nuance / work-history", *e["nuance"], ""])


def build(dest: Path) -> World:
    dest = Path(dest)
    spec = json.loads((FIXTURE / "world.json").read_text())
    cache = dest / "cache"
    cache.mkdir(parents=True, exist_ok=True)
    for e in spec["entries"]:
        d = cache / e["scope"]
        d.mkdir(exist_ok=True)
        (d / f"{e['service']}.md").write_text(entry_text(e))
    # `cairn --no-sync` serves a cache only if `cairn sync` stamped it.
    (cache / ".sync-stamp").write_text(f"synced={int(time.time())}\n")
    transcripts = dest / "transcripts.jsonl"
    with transcripts.open("w") as f:
        for s in spec["sessions"]:
            for seq, ev in enumerate(s["events"], 1):
                f.write(json.dumps({"session": s["id"], "seq": seq, "cwd": s["cwd"], **ev}) + "\n")
    home = dest / "home"
    home.mkdir(exist_ok=True)
    # ⚠ The Python client derives a scope from the cwd's git repo even for `search
    # --all-scopes` on a single-instance host, and outside a repo it REFUSES ("could not
    # derive a scope from '.'") — measured; the multi-instance fan-out path does not. So the
    # wrapped client runs from an empty repo rather than the agent's scratch dir.
    repo = dest / "notes-repo"
    repo.mkdir(exist_ok=True)
    subprocess.run(["git", "init", "-q", str(repo)], check=True, capture_output=True,
                   env={"PATH": SYSTEM_PATH, "HOME": str(home), "GIT_CONFIG_NOSYSTEM": "1"})
    raw = [sys.executable, str(FIXTURE / "fake_raw_log.py"), "--transcripts", str(transcripts), "--flavor"]
    tools = ToolCommands(
        cairn=[sys.executable, str(CAIRN_CLIENT), "--cache", str(cache), "--timeout", "2"],
        cairn_log=raw + ["cairn-log"],
        memlog=raw + ["memlog"],
        env={"HOME": str(home), "PATH": SYSTEM_PATH, "LANG": "C.UTF-8",
             # an unreadable config and a dead URL: the client can only ever read the cache
             "CAIRN_CONFIG": str(dest / "no-such-config"), "CAIRN_URL": "http://127.0.0.1:9"},
        clean_env=True, cwd=str(repo))
    return World(dest, cache, transcripts, FIXTURE / "questions.jsonl", tools)
