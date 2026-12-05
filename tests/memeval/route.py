#!/usr/bin/env python3
"""The `both-slim+route` arm's SIMULATION of design §5.3 items 1–2 (`claudedocs/plan-cairn-v1-phase3-slim-curated.md`),
applied to the curated verbs' output in the arm's shim — the cairn client itself is not changed:

  1. CITATION POINTERS. Beside each recalled bullet whose attribution trailer (`[cairn: <who>/<session>]`) names a
     session the frozen L2 can open, append `→ cairn log read <session> --from 1`. The session set is a file
     derived from the SAME snapshot (`{"snapshot_id", "sessions"}`), refused if it names another one.
     ⚠ `--from 1` is not decoration: the client refuses a bare `log read SESSION` (it requires exactly one of
     `--from`/`--around`), so the pointer §5.3 sketches as `log read <session>` would be a usage error today.
  2. AN EXPLICIT MISS. When the curated read found nothing, append `MISS_MESSAGE`, so the agent is told to go to
     the log instead of searching the curated store until its turn cap.
     🔴 "FOUND NOTHING" MEANS NO INSTANCE HIT. `cairn search --all-scopes` prints one status line PER INSTANCE, so
     an answer held by one of two instances comes back as `status=search-hit` AND `status=search-no-match`. Keying
     on the miss status alone told the agent "no L0 entry" under real hits: 32 of the 86 messages a replay of the
     baseline's `both` calls produced (audit round 1, 🔴 1). A miss is a miss status with NO hit status anywhere.

Run as a filter: `route.py --sessions FILE < client-output`.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
from pathlib import Path

#: §5.3 item 2's wording, verbatim.
MISS_MESSAGE = "no L0 entry matches; try `cairn log search`"
#: A trailer, and the session it names (the part after `<who>/`).
TRAILER = re.compile(r"\[cairn: [^/\]\s]+/([A-Za-z0-9_-]+)\]")
#: The curated reads' "found nothing" answers: the renderer's miss statuses, and the routing refusal for a scope
#: no instance holds (`recall --scope <unknown>`). Each is a line the client prints itself.
MISS = re.compile(r"\bstatus=(search-no-match|scope-absent|scope-empty)\b|is not in the routing table")
#: The curated reads' "found something" statuses: any one of them in the output vetoes the miss message.
HIT = re.compile(r"\bstatus=(search-hit|recalled)\b")
#: An instance the client could NOT read: its own `PARTIAL` warning ("'no matches' above does not mean the query
#: matches nothing"), or an `*-unreadable` status. Then a miss from the others is not a CONFIRMED miss (round 2, 🟢 1).
UNREAD = re.compile(r"\bcairn: PARTIAL\b|\bstatus=[a-z-]*unreadable\b")


def missed(text: str) -> bool:
    """True when the curated read found NOTHING: a miss status, no hit status from any instance, and no instance
    left unread."""
    return bool(MISS.search(text)) and not HIT.search(text) and not UNREAD.search(text)


def pointer(session: str) -> str:
    return f"  → `cairn log read {session} --from 1`"


def load_sessions(path: Path, snapshot_id: str | None = None) -> tuple[frozenset[str], str]:
    """`(sessions, sha256 of the file)`. Refuses (ValueError) a file made for a different snapshot."""
    raw = Path(path).read_bytes()
    d = json.loads(raw)
    if snapshot_id is not None and d.get("snapshot_id") != snapshot_id:
        raise ValueError(f"{path}: session set is for snapshot {d.get('snapshot_id')!r}, not {snapshot_id}")
    return frozenset(d["sessions"]), hashlib.sha256(raw).hexdigest()


def rewrite(text: str, sessions: frozenset[str]) -> str:
    out = []
    for line in text.splitlines(keepends=True):
        sids = [s for s in dict.fromkeys(TRAILER.findall(line)) if s in sessions]
        if sids:
            nl = "\n" if line.endswith("\n") else ""
            line = line[:len(line) - len(nl)] + "".join(pointer(s) for s in sids) + nl
        out.append(line)
    res = "".join(out)
    if missed(res):
        res += ("" if not res or res.endswith("\n") else "\n") + MISS_MESSAGE + "\n"
    return res


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(prog="memeval-route")
    ap.add_argument("--sessions", type=Path, required=True)
    a = ap.parse_args(argv)
    sessions, _ = load_sessions(a.sessions)
    sys.stdout.write(rewrite(sys.stdin.read(), sessions))
    return 0


if __name__ == "__main__":
    import signal
    signal.signal(signal.SIGPIPE, signal.SIG_DFL)   # the shim's `head -c` closes the pipe early: exit quietly
    raise SystemExit(main())
