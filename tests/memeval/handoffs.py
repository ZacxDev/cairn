#!/usr/bin/env python3
"""The `l2+handoff` arm's second reader (design `claudedocs/plan-cairn-v1-phase3-slim-curated.md` §4 Option C, §6.3):
a search over the HANDOFF DOCUMENTS past sessions wrote, as of the corpus cutoff.

FREEZE. `freeze` copies every `claudedocs/handoff-*.md` from each named repo AT ONE COMMIT: the last first-parent
commit of the repo's default branch whose COMMITTER date is before the cutoff. It writes `<dest>/<repo>/<file>` and
`HANDOFFS.json` = `{cutoff, repos: {name: {ref, commit, committed, files: {file: sha256}}}, id}`; the id hashes the
rest, as a snapshot's does. A working tree is never read: what a branch held at a commit is the only thing that can
be re-derived later.

READ. The agent runs `handoff list | search | read` through the arm's shim, which prefixes `--corpus DIR`. Every
call re-checks the manifest id and each file's sha256 (small files), so an edited copy is refused, not read.

🔴 THE CORPUS IS PRIVATE (handoffs quote real work). It lives beside the snapshot (`~/.cache/memory-eval/…`,
0700/0600); `freeze` refuses a destination inside a git work tree.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

MANIFEST = "HANDOFFS.json"
#: The files frozen from each repo: direct children of `claudedocs/` named `handoff-*.md`.
PATTERN = re.compile(r"^claudedocs/handoff-[^/]*\.md$")
SNIPPET = 240
DEFAULT_LIMIT = 20


class CorpusError(Exception):
    pass


def _sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def _id(body: dict) -> str:
    return _sha(json.dumps({k: v for k, v in body.items() if k != "id"}, sort_keys=True,
                           separators=(",", ":")).encode())[:16]


def _git(repo: Path, *args: str) -> bytes:
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True).stdout


def _inside_git(p: Path) -> bool:
    return any((d / ".git").exists() for d in [p, *p.parents])


def default_ref(repo: Path) -> str:
    """`origin/HEAD`'s target (e.g. `origin/main`); refuses a repo without one rather than guessing a branch."""
    try:
        return _git(repo, "symbolic-ref", "--short", "refs/remotes/origin/HEAD").decode().strip()
    except subprocess.CalledProcessError:
        raise CorpusError(f"{repo}: no refs/remotes/origin/HEAD — pass the ref explicitly (NAME=PATH@REF)") from None


def freeze(dest: Path, repos: dict[str, tuple[Path, str | None]], cutoff: str) -> dict:
    """`repos` = {name: (path, ref or None for origin/HEAD)}. `cutoff` is RFC 3339 (UTC)."""
    dest = Path(dest).expanduser().resolve()
    if _inside_git(dest):
        raise CorpusError(f"refusing: {dest} is inside a git work tree — handoff docs are private")
    cut = datetime.fromisoformat(cutoff.replace("Z", "+00:00"))
    if cut.tzinfo is None:
        raise CorpusError("the cutoff needs a timezone (e.g. 2000-01-01T00:00:00Z)")
    dest.mkdir(parents=True, exist_ok=True)
    os.chmod(dest, 0o700)
    out: dict = {}
    for name, (path, ref) in sorted(repos.items()):
        if not re.fullmatch(r"[A-Za-z0-9._-]+", name):
            raise CorpusError(f"repo name {name!r}: letters, digits, `.`, `_`, `-` only")
        ref = ref or default_ref(path)
        commit = _git(path, "rev-list", "-1", "--first-parent", f"--before={cut.isoformat()}", ref).decode().strip()
        if not commit:
            raise CorpusError(f"{name}: no commit on {ref} before {cutoff}")
        committed = int(_git(path, "show", "-s", "--format=%ct", commit).decode().strip())
        if committed >= cut.timestamp():             # `--before` is inclusive of the instant; the cutoff is not
            raise CorpusError(f"{name}: {commit} is not before the cutoff")
        names = [n for n in _git(path, "ls-tree", "-r", "--name-only", commit, "--", "claudedocs/").decode().splitlines()
                 if PATTERN.match(n)]
        d = dest / name
        d.mkdir(exist_ok=True)
        os.chmod(d, 0o700)
        files = {}
        for n in sorted(names):
            data = _git(path, "show", f"{commit}:{n}")
            f = d / Path(n).name
            f.write_bytes(data)
            os.chmod(f, 0o600)
            files[f.name] = _sha(data)
        out[name] = {"ref": ref, "commit": commit,
                     "committed": datetime.fromtimestamp(committed, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                     "files": files}
    body = {"format": 1, "cutoff": cutoff, "repos": out}
    body["id"] = _id(body)
    m = dest / MANIFEST
    m.write_text(json.dumps(body, indent=1, sort_keys=True) + "\n")
    os.chmod(m, 0o600)
    return body


def load(root: Path) -> dict:
    """The manifest, after checking its id and every file's sha256 (and that no file is missing or extra)."""
    root = Path(root).expanduser().resolve()
    m = root / MANIFEST
    if not m.is_file():
        raise CorpusError(f"no {MANIFEST} in {root}")
    body = json.loads(m.read_text())
    if body.get("id") != _id(body):
        raise CorpusError(f"{m}: id does not match its body")
    for name, r in body["repos"].items():
        present = {p.name for p in (root / name).glob("*.md")} if (root / name).is_dir() else set()
        if present != set(r["files"]):
            raise CorpusError(f"{name}: files on disk differ from the manifest")
        for f, sha in r["files"].items():
            if _sha((root / name / f).read_bytes()) != sha:
                raise CorpusError(f"{name}/{f}: sha256 does not match the manifest")
    return body


def identity(body: dict) -> dict:
    return {"id": body["id"], "cutoff": body["cutoff"],
            "commits": {n: r["commit"] for n, r in sorted(body["repos"].items())}}


# --------------------------------------------------------------------------- the reader

def _docs(root: Path, body: dict, repo: str | None):
    for name in sorted(body["repos"]):
        if repo and name != repo:
            continue
        for f in sorted(body["repos"][name]["files"]):
            yield f"{name}/{f}", (root / name / f)


def _terms(query: str) -> list[str]:
    return list(dict.fromkeys(t.lower() for t in re.findall(r"[\w][\w.-]*", query) if len(t) >= 2))


def cmd_list(root: Path, body: dict, a) -> int:
    for doc, p in _docs(root, body, a.repo):
        lines = p.read_text(errors="replace").splitlines()
        title = next((l.lstrip("# ").strip() for l in lines if l.startswith("#")), "")
        print(f"{doc}  {len(lines)} lines  {title[:120]}")
    return 0


def cmd_search(root: Path, body: dict, a) -> int:
    """Lines ranked by how many DISTINCT query words they contain (case-insensitive substrings); a line must hold
    at least half of them, rounded up. Ties keep document order."""
    terms = _terms(a.query)
    if not terms:
        print("handoff: search needs at least one word of two or more characters", file=sys.stderr)
        return 2
    need = max(1, (len(terms) + 1) // 2)
    hits = []
    for doc, p in _docs(root, body, a.repo):
        for i, line in enumerate(p.read_text(errors="replace").splitlines(), 1):
            low = line.lower()
            score = sum(t in low for t in terms)
            if score >= need:
                hits.append((-score, len(hits), doc, i, line.strip()))
    if not hits:
        print("no matches")
        return 0
    for _s, _o, doc, i, text in sorted(hits)[:a.limit]:
        print(f"{doc}:{i}  {text[:SNIPPET]}")
    if len(hits) > a.limit:
        print(f"({len(hits) - a.limit} more; narrow the query or pass --limit)")
    return 0


def cmd_read(root: Path, body: dict, a) -> int:
    repo, _, f = a.doc.partition("/")
    if repo not in body["repos"] or f not in body["repos"][repo]["files"]:
        print(f"handoff: no document {a.doc!r}; `handoff list` names them as <repo>/<file>", file=sys.stderr)
        return 4
    lines = (root / repo / f).read_text(errors="replace").splitlines()
    lo = max(1, a.from_)
    hi = min(len(lines), a.to if a.to else len(lines))
    for i in range(lo, hi + 1):
        print(f"{i}: {lines[i - 1]}")
    return 0


def reader(argv: list[str]) -> int:
    """`handoffs.py --corpus DIR <verb> …`. `--corpus` is accepted ONLY as the first two arguments (the shim's
    prefix); the verbs' own parser does not know it, so a model cannot re-point the reader after the verb."""
    if len(argv) < 2 or argv[0] != "--corpus":
        print("handoff: internal — the corpus is not configured", file=sys.stderr)
        return 2
    root = Path(argv[1])
    try:
        body = load(root)
    except CorpusError as e:
        print(f"handoff: refusing — {e}", file=sys.stderr)
        return 2
    ap = argparse.ArgumentParser(prog="handoff")
    sub = ap.add_subparsers(dest="verb", required=True)
    ls = sub.add_parser("list")
    ls.add_argument("--repo")
    se = sub.add_parser("search")
    se.add_argument("query")
    se.add_argument("--repo")
    se.add_argument("--limit", type=int, default=DEFAULT_LIMIT)
    rd = sub.add_parser("read")
    rd.add_argument("doc")
    rd.add_argument("--from", dest="from_", type=int, default=1)
    rd.add_argument("--to", type=int)
    a = ap.parse_args(argv[2:])
    return {"list": cmd_list, "search": cmd_search, "read": cmd_read}[a.verb](root.resolve(), body, a)


def _freeze_main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(prog="memeval-handoffs freeze")
    ap.add_argument("--out", type=Path, required=True)
    ap.add_argument("--cutoff", required=True, help="RFC 3339, e.g. 2000-01-01T00:00:00Z")
    ap.add_argument("--repo", action="append", default=[], metavar="NAME=PATH[@REF]", required=True)
    a = ap.parse_args(argv)
    repos = {}
    for spec in a.repo:
        name, _, rest = spec.partition("=")
        path, _, ref = rest.partition("@")
        repos[name] = (Path(path).expanduser(), ref or None)
    try:
        body = freeze(a.out, repos, a.cutoff)
    except (CorpusError, subprocess.CalledProcessError) as e:
        print(e, file=sys.stderr)
        return 2
    for n, r in body["repos"].items():
        print(f"{n}: {r['ref']} @ {r['commit'][:12]} ({r['committed']}): {len(r['files'])} handoff doc(s)")
    print(f"corpus {body['id']} cutoff {body['cutoff']}")
    return 0


if __name__ == "__main__":
    import signal
    signal.signal(signal.SIGPIPE, signal.SIG_DFL)   # the shim's `head -c` closes the pipe early: exit quietly
    args = sys.argv[1:]
    raise SystemExit(_freeze_main(args[1:]) if args[:1] == ["freeze"] else reader(args))
