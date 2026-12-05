#!/usr/bin/env python3
"""A STUB raw-log reader over the synthetic transcripts — NOT an implementation of L2.

Two flavours, one corpus:
  --flavor cairn-log   argv `log list|search|read …`, printing the `log` contract's
                       shapes (the real verbs are built elsewhere; this stands in for them)
  --flavor memlog      argv `list|search|read|query …`, the external baseline reader's verbs

Search: every whitespace-separated term must occur (case-insensitive) in an event's text.
"""
from __future__ import annotations

import argparse
import json
import sys


def load(path):
    evs = [json.loads(l) for l in open(path, encoding="utf-8") if l.strip()]
    return evs


def header(e) -> str:
    kind = f"{e['role']}/{e['kind']}" + (f":{e['tool']}" if e.get("tool") else "")
    return f"{e['session']} #{e['seq']}  {e['ts']}  {kind}  cwd={e['cwd']}"


def filt(evs, a):
    out = []
    for e in evs:
        if getattr(a, "since", None) and e["ts"] < a.since:
            continue
        if getattr(a, "until", None) and e["ts"] >= a.until:
            continue
        if getattr(a, "cwd", None) and not e["cwd"].startswith(a.cwd):
            continue
        if getattr(a, "session", None) and e["session"] != a.session:
            continue
        out.append(e)
    return out


def cmd_list(evs, a):
    sessions: dict[str, list] = {}
    for e in filt(evs, a):
        sessions.setdefault(e["session"], []).append(e)
    rows = sorted(sessions.items(), key=lambda kv: kv[1][0]["ts"], reverse=True)[: a.limit]
    if not rows:
        print("no sessions")
    for sid, es in rows:
        print(f"{sid}  {es[0]['ts']} .. {es[-1]['ts']}  cwd={es[0]['cwd']}  events={len(es)}  {es[0]['text'][:80]}")


def cmd_search(evs, a):
    terms = [t.lower() for t in " ".join(a.query).replace('"', " ").split()]
    hits = [e for e in filt(evs, a) if terms and all(t in e["text"].lower() for t in terms)][: a.limit]
    if not hits:
        print("no matches")
    for e in hits:
        print(header(e))
        print("    " + e["text"])


def cmd_read(evs, a):
    es = [e for e in evs if e["session"] == a.session]
    if not es:
        print(f"no such session: {a.session}", file=sys.stderr)
        return 4
    if a.around is not None:
        lo, hi = a.around - a.context, a.around + a.context
    else:
        lo = a.from_ if a.from_ is not None else 0
        hi = a.to if a.to is not None else 10**9
    for e in es:
        if lo <= e["seq"] <= hi:
            print(header(e))
            print("    " + e["text"])
    return 0


def main(argv=None) -> int:
    top = argparse.ArgumentParser()
    top.add_argument("--flavor", choices=("cairn-log", "memlog"), required=True)
    top.add_argument("--transcripts", required=True)
    a, rest = top.parse_known_args(argv)
    if a.flavor == "cairn-log":
        if not rest or rest[0] != "log":
            print("fake cairn: only `log …` is stubbed", file=sys.stderr)
            return 2
        rest = rest[1:]
    p = argparse.ArgumentParser(prog="cairn log" if a.flavor == "cairn-log" else "memlog")
    sub = p.add_subparsers(dest="verb", required=True)
    for name in ("list", "search"):
        s = sub.add_parser(name)
        if name == "search":
            s.add_argument("query", nargs="+")
            s.add_argument("--session")
        s.add_argument("--since")
        s.add_argument("--until")
        s.add_argument("--cwd")
        s.add_argument("--prompt")
        s.add_argument("--limit", type=int, default=20)
    r = sub.add_parser("read")
    r.add_argument("session")
    r.add_argument("--from", dest="from_", type=int)
    r.add_argument("--to", type=int)
    r.add_argument("--around", type=int)
    r.add_argument("--context", type=int, default=3)
    q = sub.add_parser("query")
    q.add_argument("sql")
    q.add_argument("--limit", type=int)
    b = p.parse_args(rest)
    evs = load(a.transcripts)
    if b.verb == "list":
        cmd_list(evs, b)
    elif b.verb == "search":
        cmd_search(evs, b)
    elif b.verb == "read":
        return cmd_read(evs, b)
    else:
        print(f"{p.prog} query: not available in the synthetic world", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
