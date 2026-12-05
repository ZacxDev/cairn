"""A FROZEN corpus snapshot: both memory layers pinned, so runs on different days compare.

Why (design `claudedocs/plan-cairn-v1-phase3-slim-curated.md` §6.1–6.2): the `l0` arm used to read
the host's LIVE curated cache and the `l2` arm a live server behind a date clamp, so two runs a day
apart differed in their inputs as well as in sampling. A snapshot is a directory of ARTIFACTS plus
a `MANIFEST.json` naming each one's sha256 and size:

  * `l0`         — a tarball of a frozen HOME: every curated instance's read cache
                   (`.cache/subsystem-store[-<alias>]`) and the client config beside them
                   (`.config/subsystem-store/{env,routes.json,instances/}`, tokens replaced by a
                   placeholder — an offline read needs none). Each `run` extracts a FRESH copy and
                   the `l0` shim runs the curated verbs with `HOME`/`CAIRN_CONFIG` pointed into it
                   and `--no-sync`, so a reader can neither sync it nor write into the pinned bytes.
  * `l2-*`       — whatever the operator froze to serve `cairn log` (an archive tarball, an index
                   dump, a database directory). The harness does not interpret them: a separate
                   serve step stands a server up from them and writes `served.json`, and `run`
                   refuses an `l2`/`both` arm unless that file names THIS snapshot's id and a live
                   process.

The snapshot's IDENTITY is the sha256 of its canonical manifest (artifacts, cutoff, creation time
and sources), shortened to 16 hex digits. Every run record carries `{"id", "created", "cutoff"}`,
and `gate` refuses repeats taken on different snapshots — the whole point is that "same snapshot"
is checked, not assumed.

🔴 THE SNAPSHOT HOLDS REAL TRANSCRIPTS AND CREDENTIAL HASHES. It lives with the private question set
(`~/.cache/memory-eval/…`, mode 0700), never in a checkout; `freeze` creates it 0700 and its files
0600 and refuses a destination inside a git work tree.
"""
from __future__ import annotations

import hashlib
import json
import os
import shutil
import tarfile
from dataclasses import dataclass
from pathlib import Path

MANIFEST = "MANIFEST.json"
SERVED = "served.json"
L0 = "l0"
#: the artifact names a snapshot may carry besides `l0`: one prefix, so the harness never guesses
L2_PREFIX = "l2-"


class SnapshotError(Exception):
    """The snapshot cannot be vouched for: missing, altered, or not the one being served."""


def sha256_file(p: Path, bufsize: int = 1 << 20) -> str:
    h = hashlib.sha256()
    with open(p, "rb") as f:
        while chunk := f.read(bufsize):
            h.update(chunk)
    return h.hexdigest()


def _canonical(d: dict) -> bytes:
    return json.dumps(d, sort_keys=True, separators=(",", ":")).encode()


def snapshot_id(body: dict) -> str:
    """16 hex digits of sha256 over the manifest WITHOUT its own `id`."""
    return hashlib.sha256(_canonical({k: v for k, v in body.items() if k != "id"})).hexdigest()[:16]


def _inside_git_worktree(p: Path) -> bool:
    for d in [p, *p.parents]:
        if (d / ".git").exists():
            return True
    return False


def freeze(root: Path, artifacts: dict[str, Path], *, created: str, cutoff: str, l0_root: str,
           sources: dict | None = None, move: bool = False) -> dict:
    """Write `root/MANIFEST.json` over `artifacts` ({name: file}) and return it.

    `l0` is required (a tarball whose single top-level directory is `l0_root`); every other name must start
    `l2-`. Each file is copied (or moved) to `root/<name><suffix>`, chmod 0600, and hashed."""
    root = Path(root).expanduser().resolve()
    if _inside_git_worktree(root):
        raise SnapshotError(f"refusing: {root} is inside a git work tree — a snapshot holds real transcripts")
    if L0 not in artifacts:
        raise SnapshotError("refusing: a snapshot needs an `l0` artifact (the curated cache tarball)")
    bad = [n for n in artifacts if n != L0 and not n.startswith(L2_PREFIX)]
    if bad:
        raise SnapshotError(f"refusing: artifact names must be `l0` or start `{L2_PREFIX}`: {bad}")
    with tarfile.open(artifacts[L0]) as t:
        tops = {m.name.split("/", 1)[0] for m in t.getmembers()}
    if tops != {l0_root}:
        raise SnapshotError(f"refusing: the l0 tarball's top level is {sorted(tops)}, not [{l0_root!r}]")
    root.mkdir(parents=True, exist_ok=True)
    os.chmod(root, 0o700)
    entries = {}
    for name, src in sorted(artifacts.items()):
        src = Path(src)
        dest = root / (name + "".join(src.suffixes))
        if src.resolve() != dest:
            (shutil.move if move else shutil.copyfile)(str(src), str(dest))
        os.chmod(dest, 0o600)
        entries[name] = {"file": dest.name, "bytes": dest.stat().st_size, "sha256": sha256_file(dest)}
    body = {"format": 1, "created": created, "cutoff": cutoff, "l0_root": l0_root,
            "artifacts": entries, "sources": sources or {}}
    body["id"] = snapshot_id(body)
    m = root / MANIFEST
    m.write_text(json.dumps(body, indent=1, sort_keys=True) + "\n")
    os.chmod(m, 0o600)
    return body


@dataclass(frozen=True)
class Snapshot:
    root: Path
    manifest: dict

    @property
    def id(self) -> str:
        return self.manifest["id"]

    def identity(self) -> dict:
        """What every run record carries."""
        return {"id": self.id, "created": self.manifest["created"], "cutoff": self.manifest["cutoff"]}

    def artifact(self, name: str) -> Path:
        return self.root / self.manifest["artifacts"][name]["file"]


def load(root: Path, *, full: bool = False) -> Snapshot:
    """Read and CHECK a snapshot. Always: the manifest's id matches its body, and every artifact
    exists at its recorded size. With `full`, every artifact's sha256 too (seconds per GB).

    🔴 THE ID IS RECOMPUTED, NOT TRUSTED: a hand-edited manifest that kept its old id would
    otherwise let two different corpora carry one identity."""
    root = Path(root).expanduser().resolve()
    m = root / MANIFEST
    if not m.is_file():
        raise SnapshotError(f"no {MANIFEST} in {root}")
    body = json.loads(m.read_text())
    if body.get("id") != snapshot_id(body):
        raise SnapshotError(f"{m}: id {body.get('id')!r} does not match its body ({snapshot_id(body)})")
    for name, e in body.get("artifacts", {}).items():
        p = root / e["file"]
        if not p.is_file():
            raise SnapshotError(f"snapshot {body['id']}: artifact {name} ({e['file']}) is missing")
        if p.stat().st_size != e["bytes"]:
            raise SnapshotError(f"snapshot {body['id']}: artifact {name} is {p.stat().st_size} bytes, "
                                f"the manifest says {e['bytes']}")
        if full and sha256_file(p) != e["sha256"]:
            raise SnapshotError(f"snapshot {body['id']}: artifact {name}'s sha256 does not match the manifest")
    if L0 not in body.get("artifacts", {}):
        raise SnapshotError(f"snapshot {body['id']}: no l0 artifact")
    return Snapshot(root, body)


def l0_copy(snap: Snapshot, dest: Path) -> Path:
    """Extract a FRESH copy of the frozen l0 tree under `dest` and return its top directory.

    A copy per invocation, read-only, so nothing a reader does can alter the pinned bytes, and two
    concurrent harness runs never share one. The tarball's sha256 is re-checked first (it is small)."""
    p = snap.artifact(L0)
    if sha256_file(p) != snap.manifest["artifacts"][L0]["sha256"]:
        raise SnapshotError(f"snapshot {snap.id}: the l0 tarball's sha256 does not match the manifest")
    dest = Path(dest)
    dest.mkdir(parents=True, exist_ok=True)
    with tarfile.open(p) as t:
        t.extractall(dest, filter="data")
    cache = dest / snap.manifest["l0_root"]
    for d, dirs, files in os.walk(cache):
        for f in files:
            os.chmod(os.path.join(d, f), 0o444)
    return cache


def served(snap: Snapshot) -> dict:
    """The L2 server standing up THIS snapshot: `served.json` = `{"snapshot_id", "pid", "client_env"}`
    written by the serve step. Raises unless it names this snapshot, its process is alive, and its
    client env file exists — a stale file from an earlier serve must not vouch for a dead server."""
    f = snap.root / SERVED
    if not f.is_file():
        raise SnapshotError(f"snapshot {snap.id}: nothing is serving its L2 (no {SERVED}); run the serve step")
    s = json.loads(f.read_text())
    if s.get("snapshot_id") != snap.id:
        raise SnapshotError(f"{f} names snapshot {s.get('snapshot_id')!r}, not {snap.id}")
    pid = s.get("pid")
    try:
        os.kill(int(pid), 0)
    except (TypeError, ValueError, ProcessLookupError, PermissionError):
        raise SnapshotError(f"{f}: its server process {pid!r} is not running") from None
    if not Path(s.get("client_env", "")).is_file():
        raise SnapshotError(f"{f}: client env {s.get('client_env')!r} does not exist")
    return s


def write_served(snap: Snapshot, pid: int, client_env: Path, url: str) -> Path:
    f = snap.root / SERVED
    f.write_text(json.dumps({"snapshot_id": snap.id, "pid": pid, "client_env": str(client_env), "url": url},
                            indent=1) + "\n")
    os.chmod(f, 0o600)
    return f


def _main(argv=None) -> int:
    """`python3 -m memeval.snapshot freeze|show|served` — the manifest half; serving is separate."""
    import argparse
    import sys
    ap = argparse.ArgumentParser(prog="memeval-snapshot")
    sub = ap.add_subparsers(dest="cmd", required=True)
    f = sub.add_parser("freeze", help="write MANIFEST.json over the given artifacts")
    f.add_argument("--root", type=Path, required=True)
    f.add_argument("--artifact", action="append", default=[], metavar="NAME=FILE")
    f.add_argument("--l0-root", required=True, help="the l0 tarball's top-level directory name")
    f.add_argument("--created", required=True)
    f.add_argument("--cutoff", required=True)
    f.add_argument("--sources", type=Path, help="a JSON file of free-form provenance (image, revisions…)")
    f.add_argument("--move", action="store_true")
    s = sub.add_parser("show", help="check a snapshot and print its identity")
    s.add_argument("--root", type=Path, required=True)
    s.add_argument("--full", action="store_true", help="re-hash every artifact")
    w = sub.add_parser("served", help="record the process serving this snapshot's L2")
    w.add_argument("--root", type=Path, required=True)
    w.add_argument("--pid", type=int, required=True)
    w.add_argument("--client-env", type=Path, required=True)
    w.add_argument("--url", required=True)
    a = ap.parse_args(argv)
    try:
        if a.cmd == "freeze":
            arts = dict(x.split("=", 1) for x in a.artifact)
            body = freeze(a.root, {k: Path(v) for k, v in arts.items()}, created=a.created, cutoff=a.cutoff,
                          l0_root=a.l0_root, sources=json.loads(a.sources.read_text()) if a.sources else None,
                          move=a.move)
            print(f"snapshot {body['id']} created={body['created']} cutoff={body['cutoff']}")
        elif a.cmd == "show":
            snap = load(a.root, full=a.full)
            print(json.dumps(snap.identity()))
        else:
            snap = load(a.root)
            print(write_served(snap, a.pid, a.client_env, a.url))
    except SnapshotError as e:
        print(e, file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    import sys
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
    raise SystemExit(_main())
