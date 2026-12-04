"""The SYNTHETIC fixture world: an invented curated store and invented transcripts.

`build(dest)` materialises it under `dest` and returns the paths plus the `ToolCommands`
that wire each arm's shim to it:
  * the curated verbs run the REAL `cairn` client — the Go one, built from this tree by
    `client_binary` (or named by `$CAIRN_BIN`) — over a cache root built here, offline, so
    the l0 arm reads real `recall`/`search` output. (Until the Python client was retired
    this ran that client's script; the renderer is the same one, byte for byte.)
  * cairn's `log` verbs and `memlog` run `fixture/fake_raw_log.py`, a STUB over the same
    transcripts (the real `log` verbs are built elsewhere against the contract);
  * every wrapped tool runs under `env -i` with exactly the env below, so nothing from the
    developer's environment (a real `CAIRN_URL`, a session id that would write a read
    ledger) reaches it.

Every name, number and date in `fixture/` is invented; nothing here came from a transcript.
"""
from __future__ import annotations

import json
import os
import shutil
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

#: Where a built client is cached for the life of the process, so a test module building
#: several worlds compiles once.
_BUILT: dict[str, Path] = {}


def client_binary(dest: Path) -> Path:
    """The Go `cairn` client: `$CAIRN_BIN` if set, else `go build ./cmd/cairn` into `dest`.

    Refuses rather than falling back to anything: a world whose l0 arm answered from a stub
    would make every l0 score a statement about the stub.
    """
    named = os.environ.get("CAIRN_BIN")
    if named:
        return Path(named)
    if "go" in _BUILT and _BUILT["go"].exists():
        return _BUILT["go"]
    go = shutil.which("go")
    if go is None:
        raise RuntimeError(
            "no `go` toolchain on PATH and no $CAIRN_BIN: the synthetic world's l0 arm needs "
            "the real `cairn` client (cmd/cairn) to answer its verbs")
    out = Path(dest) / "bin" / "cairn"
    out.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run([go, "build", "-C", str(REPO), "-o", str(out), "./cmd/cairn"],
                   check=True, capture_output=True)
    _BUILT["go"] = out
    return out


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
    # ⚠ The client derives a scope from the cwd's git repo even for `search --all-scopes` on a
    # single-instance host, and outside a repo it REFUSES ("could not derive a scope from '.'")
    # — measured on the retired Python client, whose behaviour the Go one ports; the
    # multi-instance fan-out path does not. So the wrapped client runs from an empty repo
    # rather than the agent's scratch dir.
    repo = dest / "notes-repo"
    repo.mkdir(exist_ok=True)
    subprocess.run(["git", "init", "-q", str(repo)], check=True, capture_output=True,
                   env={"PATH": SYSTEM_PATH, "HOME": str(home), "GIT_CONFIG_NOSYSTEM": "1"})
    raw = [sys.executable, str(FIXTURE / "fake_raw_log.py"), "--transcripts", str(transcripts), "--flavor"]
    tools = ToolCommands(
        cairn=[str(client_binary(dest)), "--cache", str(cache), "--timeout", "2"],
        cairn_log=raw + ["cairn-log"],
        memlog=raw + ["memlog"],
        env={"HOME": str(home), "PATH": SYSTEM_PATH, "LANG": "C.UTF-8",
             # an unreadable config and a dead URL: the client can only ever read the cache
             "CAIRN_CONFIG": str(dest / "no-such-config"), "CAIRN_URL": "http://127.0.0.1:9"},
        clean_env=True, cwd=str(repo))
    return World(dest, cache, transcripts, FIXTURE / "questions.jsonl", tools)
