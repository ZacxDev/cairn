"""Phase 3a ablation (design `claudedocs/plan-cairn-v1-phase3-slim-curated.md` §5.1, §6.3): label each
curated (L0) bullet with a KIND, and build the SLIM L0 — a frozen snapshot's curated cache with every
`other` bullet removed — as a derived, hashed artifact the `both-slim*` arms read instead of the full one.

KINDS. The four §5.1 keeps — `pointer` (where something lives), `decision` (what was chosen and why),
`gotcha` (a non-obvious rule), `conclusion` (root cause / fix / measured magnitude at the end of an arc) —
and `other`: a bullet carrying a leading `OPEN:`/`RESOLVED` lifecycle marker (the operator's literal cut,
2026-12-05). No unmarked bullet is ever `other`.

WHAT IS CLASSIFIED. Only the bullets of an entry's work-history section (`## Nuance / work-history`), the
one section the slimming policy writes to and cuts from. Every other section — `What it is`, `Pointers`,
`Invariants`, a README-shaped file's own headings — is curated structure, kept byte for byte and never
labelled. A bullet is its `- ` line plus the indented lines that continue it.

THE RULES ARE A ONE-OFF, NOT A CLASSIFIER ANYONE SHOULD TRUST UNCHECKED. They are cue words, so they are
SPELLED, not structural: a bullet can say "root cause" and be a work log. Their precision is measured by
hand on a random sample before the slim L0 is used (the run's private notes hold the sample and the
disagreements), and the slim artifact records the hash of the labels it was built from, so a relabel is
a different artifact.

🔴 THE LABELS AND THE SLIM TARBALL QUOTE THE PRIVATE STORE. They live beside the snapshot
(`~/.cache/memory-eval/…`, 0700/0600), never in a checkout; `build_slim` refuses a destination inside a git
work tree, as `snapshot.freeze` does.
"""
from __future__ import annotations

import hashlib
import io
import json
import os
import re
import sys
import tarfile
from dataclasses import dataclass
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
    __package__ = "memeval"  # noqa: A001

from memeval import snapshot as S  # noqa: E402

KINDS = ("pointer", "decision", "gotcha", "conclusion", "other")
KEPT = frozenset(KINDS) - {"other"}

#: The work-history section's heading. Matched on its first word, which every entry template spells the same.
HISTORY = re.compile(r"^##\s+Nuance\b")
#: Where a curated cache's entries live inside an l0 tarball: `<top>/.cache/subsystem-store[-<alias>]/…/*.md`.
CACHE_FILE = re.compile(r"^[^/]+/\.cache/subsystem-store(-[^/]+)?/.+\.md$")
#: A bullet's leading `- ` and date(s), which the rules skip. A date can repeat ("<written>: <observed>: …"),
#: and a lifecycle marker after the SECOND one is still a leading marker (measured on the dev sample).
DATE = re.compile(r"^-\s+(?:\d{4}-\d{2}-\d{2}:\s*)*")


# --------------------------------------------------------------------------- parsing

@dataclass
class Block:
    """A run of lines: `bullet` (a history bullet, with `n` its ordinal in the file) or `text`."""
    kind: str
    lines: list[str]
    n: int = -1

    @property
    def text(self) -> str:
        return "".join(self.lines)


def split(text: str) -> list[Block]:
    """The entry as blocks whose concatenation is `text`, byte for byte (`join(split(t)) == t`)."""
    blocks: list[Block] = []
    in_history = False
    n = 0
    cur: Block | None = None

    def flush():
        nonlocal cur
        if cur is not None:
            blocks.append(cur)
            cur = None

    for line in text.splitlines(keepends=True):
        if line.startswith("## ") or line.startswith("---"):
            flush()
            in_history = bool(HISTORY.match(line))
            blocks.append(Block("text", [line]))
            continue
        if in_history and line.startswith("- "):
            flush()
            cur = Block("bullet", [line], n)
            n += 1
            continue
        if cur is not None and line[:1] in (" ", "\t") and line.strip():
            cur.lines.append(line)            # an indented continuation of the open bullet
            continue
        flush()
        if blocks and blocks[-1].kind == "text":
            blocks[-1].lines.append(line)
        else:
            blocks.append(Block("text", [line]))
    flush()
    return blocks


def join(blocks: list[Block]) -> str:
    return "".join(b.text for b in blocks)


def bullet_sha(text: str) -> str:
    return hashlib.sha256(text.encode()).hexdigest()[:16]


# --------------------------------------------------------------------------- the rules

def _rx(*words: str) -> re.Pattern:
    return re.compile("|".join(words), re.I)


#: A leading lifecycle marker (after the date): the bullet tracks a task's state. §5.1 cuts these.
#: A marker can also sit after an emoji AND a date (`- 🔴 <date>: RESOLVED …`): `DATE` is anchored at `- `, so that
#: date survives `body` and is skipped here (audit round 1, 🟢 5: 2 bullets were kept through it).
LIFECYCLE = re.compile(r"^(?:\W{0,4})(?:\d{4}-\d{2}-\d{2}:\s*)*(OPEN\b|RESOLVED\b|PARTLY (?:RESOLVED|OPEN)\b|"
                       r"CLOSED\b|REOPENED\b|DONE\b|STILL OPEN\b|FIXED\b\s*[:(])", re.I)

CONCLUSION = _rx(r"\broot[- ]cause", r"\bcaused by\b", r"\bthe (?:real |actual )?cause\b", r"\bturned out\b",
                 r"\bwas (?:actually|really)\b", r"\bfalse (?:alarm|positive)", r"\bdiagnos", r"\bmeasured\b",
                 r"\bbecause\b", r"\bfixed (?:by|in|with)\b", r"\bthe fix\b", r"\bnot a\b.{0,40}\bbut\b",
                 r"\bexplains?\b", r"\bculprit\b", r"\bresult(?:ed)? in\b", r"\bso (?:every|any|the|a)\b",
                 r"\bCORRECTION\b", r"\bRETRACT", r"\b\d+(?:\.\d+)?\s?(?:%|ms|s|x|×|GB|MB|KB|TB|GiB|MiB)\b")
DECISION = _rx(r"\bdecided\b", r"\bdecision\b", r"\bchose\b", r"\bchosen\b", r"\bwe (?:use|keep|chose)\b",
               r"\binstead of\b", r"\bsupersed", r"\breplaced?\b", r"\bretired?\b", r"\bdeprecat",
               r"\bpolicy\b", r"\bagreed\b", r"\bapproved\b", r"\brejected\b", r"\bin favou?r of\b",
               r"\bon purpose\b", r"\bdeliberate(?:ly)?\b", r"\bby design\b")
GOTCHA = re.compile("|".join([r"🔴", r"⚠", r"\bnever\b", r"\bmust\b", r"\bdo not\b", r"\bdon'?t\b",
                              r"\bcannot\b", r"\bcan'?t\b", r"\btrap\b", r"\bgotcha\b", r"\bsilent(?:ly)?\b",
                              r"\binvariant\b", r"\bbeware\b", r"\balways\b", r"\bonly\b", r"\bunless\b",
                              r"\blesson\b", r"\bbefore (?:any|you|trusting|believing|claiming)\b",
                              r"\bwrong\b", r"\bdanger", r"\bfail(?:s|ed)?\b", r"\bbreaks?\b", r"\bleak",
                              r"\bstale\b", r"\bcapped\b", r"\blimit\b", r"\brefuses?\b",
                              r"\bis NOT\b", r"\bare NOT\b", r"\bNOT\b"]))
POINTER = _rx(r"\blives? (?:in|at|under)\b", r"\blocated\b", r"\bsource of truth\b", r"\bdashboard\b",
              r"\brunbook\b", r"\bowned by\b", r"\bsee `", r"\bis at `", r"\bendpoint\b", r"`[\w.-]+/[\w./-]+`")
#: Kept kinds in priority order: a bullet naming a root cause is a conclusion even when it also warns.
#: ⚠ THE SUB-KIND OF A KEPT BULLET IS UNVALIDATED and nothing reads it: the slim artifact keeps every kept kind
#: alike, so these cues only fill `SLIM.json`'s `by_kind` counts — and, in `content` mode, decide whether a marked
#: bullet has anything durable after its marker (the one place they change what is cut).
ORDER = (("conclusion", CONCLUSION), ("decision", DECISION), ("gotcha", GOTCHA), ("pointer", POINTER))


def body(bullet_text: str) -> str:
    """The bullet's text without its `- ` and leading date, continuation lines joined."""
    t = " ".join(l.strip() for l in bullet_text.splitlines())
    return DATE.sub("", t, count=1)


#: How a bullet carrying a leading lifecycle marker is labelled — a CHOICE with a large effect, so a parameter:
#:   cut      the bullet is `other` whatever follows the marker (the reading "OPEN:/RESOLVED bullets are other")
#:   content  the marker is task tracking and is ignored; the REST of the bullet is classified like any other
#:            (the reading "a session under the §5.1 policy would still write the conclusion, without the marker")
#: Hand-read on two random samples, most marked bullets carry a conclusion or gotcha after the marker, so the two
#: modes differ by most of the marked bullets — see the run's private notes for the measured share.
LIFECYCLE_MODES = ("cut", "content")


def classify(bullet_text: str, lifecycle: str = "cut") -> tuple[str, str]:
    """`(kind, rule)` for one history bullet. Deterministic; `rule` names what decided it.

    1. A leading lifecycle marker (`OPEN:`, `RESOLVED …`, after any emoji and date): with `lifecycle="cut"` →
       `other` (`lifecycle`); with `"content"` the marker is stripped, and a bullet with NO cue after it is
       `other` (`lifecycle+bare`); otherwise the rest goes through 2, its rule prefixed `lifecycle+`.
    2. Otherwise KEPT: the first kind with a cue, by priority conclusion > decision > gotcha > pointer, else
       `gotcha` (`default`).

    🔴 THERE IS NO "UNMARKED EVENT" CUT. A rule cutting an unmarked bullet that opens with an event verb and
    carries no cue cut 19 bullets on the real store, about half of them gotchas (audit round 0 D2, round 1 🟢 4),
    so it was deleted: in `cut` mode the slim L0 is exactly the operator's literal lifecycle cut.

    🔴 THE DEFAULT IS KEEP, AND THAT WAS MEASURED, NOT ASSUMED. A first draft cut every bullet with no cue word
    (and every event bullet whose only cue was a weak word like "only"); read by hand, those cuts were mostly
    terse gotchas ("the hourly column is `bucket`, not `hour`") — this store's history bullets are written as
    lessons, and the absence of a cue word is not evidence of a work log."""
    if lifecycle not in LIFECYCLE_MODES:
        raise ValueError(f"lifecycle must be one of {LIFECYCLE_MODES}, not {lifecycle!r}")
    b = body(bullet_text)
    prefix = ""
    m = LIFECYCLE.match(b)
    if m:
        if lifecycle == "cut":
            return "other", "lifecycle"
        b, prefix = b[m.end():].lstrip(" :-—"), "lifecycle+"
        if not b.strip():
            return "other", "lifecycle"
    hits = {k: len(rx.findall(b)) for k, rx in ORDER}
    if prefix and not any(hits.values()):
        return "other", "lifecycle+bare"            # a marker with nothing durable after it is pure tracking
    for k, _ in ORDER:
        if hits[k]:
            return k, prefix + k
    return "gotcha", prefix + "default"


# --------------------------------------------------------------------------- labelling a tarball

def _cache_members(t: tarfile.TarFile):
    for m in t.getmembers():
        if m.isfile() and CACHE_FILE.match(m.name):
            yield m


def label_tar(l0_tar: Path, lifecycle: str = "cut") -> list[dict]:
    """One row per history bullet of every curated entry in the l0 tarball:
    `{"file", "n", "sha", "kind", "rule", "lifecycle", "text"}`. `text` is the bullet verbatim (PRIVATE)."""
    rows = []
    with tarfile.open(l0_tar) as t:
        for m in sorted(_cache_members(t), key=lambda m: m.name):
            text = t.extractfile(m).read().decode()
            for b in split(text):
                if b.kind == "bullet":
                    kind, rule = classify(b.text, lifecycle)
                    rows.append({"file": m.name, "n": b.n, "sha": bullet_sha(b.text), "kind": kind,
                                 "rule": rule, "lifecycle": lifecycle, "text": b.text})
    return rows


def write_labels(rows: list[dict], dest: Path) -> str:
    """Write JSONL (0600) and return its sha256."""
    dest = Path(dest)
    _refuse_git(dest.parent)
    dest.write_text("".join(json.dumps(r, sort_keys=True) + "\n" for r in rows))
    os.chmod(dest, 0o600)
    return S.sha256_file(dest)


def read_labels(path: Path) -> list[dict]:
    rows = [json.loads(l) for l in Path(path).read_text().splitlines() if l.strip()]
    bad = [r for r in rows if r.get("kind") not in KINDS]
    if bad:
        raise S.SnapshotError(f"{path}: {len(bad)} label(s) outside {KINDS}, e.g. {bad[0].get('kind')!r}")
    return rows


def _refuse_git(p: Path) -> None:
    if S._inside_git_worktree(Path(p).expanduser().resolve()):
        raise S.SnapshotError(f"refusing: {p} is inside a git work tree — labels and the slim L0 quote the private store")


# --------------------------------------------------------------------------- the slim artifact

SLIM_MANIFEST = "SLIM.json"
SLIM_TAR = "l0-slim.tar"


def filter_entry(text: str, cut: set[int], shas: dict[int, str], where: str) -> tuple[str, int]:
    """Drop the history bullets whose ordinal is in `cut`. Refuses (SnapshotError) a bullet whose text does
    not hash to its label's `sha`: labels from another tarball must not silently cut the wrong lines."""
    out, dropped = [], 0
    for b in split(text):
        if b.kind == "bullet":
            want = shas.get(b.n)
            if want is None or want != bullet_sha(b.text):
                raise S.SnapshotError(f"{where} bullet {b.n}: no label with its text's hash — labels from another l0?")
            if b.n in cut:
                dropped += 1
                continue
        out.append(b)
    return join(out), dropped


def build_slim(snap: S.Snapshot, labels: Path, dest: Path) -> dict:
    """Write `dest/l0-slim.tar` (the snapshot's l0 tarball, every `other` history bullet removed, every other
    member and every tar header — mtimes included — unchanged) and `dest/SLIM.json`; return the manifest.

    🔴 MTIMES ARE PART OF WHAT A READER SEES: `cairn recall` lists a scope "newest-first by file mtime" and
    features the top entries in full, so a slim copy written with fresh mtimes would reorder recall itself
    and the arm would measure the reorder along with the slimming."""
    dest = Path(dest).expanduser().resolve()
    _refuse_git(dest)
    dest.mkdir(parents=True, exist_ok=True)
    os.chmod(dest, 0o700)
    rows = read_labels(labels)
    modes = sorted({r.get("lifecycle") for r in rows}, key=str)
    if len(modes) != 1 or modes[0] not in LIFECYCLE_MODES:
        raise S.SnapshotError(f"{labels}: labels carry lifecycle mode(s) {modes}; one of {LIFECYCLE_MODES} expected")
    by_file: dict[str, dict[int, dict]] = {}
    for r in rows:
        by_file.setdefault(r["file"], {})[r["n"]] = r
    counts = {"bullets": 0, "kept": 0, "cut": 0, "by_kind": {k: 0 for k in KINDS}}
    out_tar = dest / SLIM_TAR
    seen: set[str] = set()
    with tarfile.open(snap.artifact(S.L0)) as src, tarfile.open(out_tar, "w", format=src.format) as dst:
        for m in src.getmembers():
            if m.isfile() and CACHE_FILE.match(m.name):
                text = src.extractfile(m).read().decode()
                labs = by_file.get(m.name, {})
                cut = {n for n, r in labs.items() if r["kind"] not in KEPT}
                new, dropped = filter_entry(text, cut, {n: r["sha"] for n, r in labs.items()}, m.name)
                nb = sum(1 for b in split(text) if b.kind == "bullet")
                if nb != len(labs):
                    raise S.SnapshotError(f"{m.name}: {nb} history bullets, {len(labs)} labels")
                seen.add(m.name)
                counts["bullets"] += nb
                counts["cut"] += dropped
                counts["kept"] += nb - dropped
                for r in labs.values():
                    counts["by_kind"][r["kind"]] += 1
                data = new.encode()
                info = tarfile.TarInfo(m.name)
                for a in ("mode", "uid", "gid", "uname", "gname", "mtime", "type"):
                    setattr(info, a, getattr(m, a))
                info.size = len(data)
                dst.addfile(info, io.BytesIO(data))
            else:
                dst.addfile(m, src.extractfile(m) if m.isfile() else None)
    stray = sorted(set(by_file) - seen)
    if stray:
        raise S.SnapshotError(f"labels name {len(stray)} file(s) the l0 tarball does not hold, e.g. {stray[0]}")
    os.chmod(out_tar, 0o600)
    body = {"format": 1, "source_snapshot": snap.id,
            "source_l0_sha256": snap.manifest["artifacts"][S.L0]["sha256"],
            "labels_sha256": S.sha256_file(labels), "lifecycle": modes[0], "l0_root": snap.manifest["l0_root"],
            "counts": counts,
            "tar": {"file": SLIM_TAR, "bytes": out_tar.stat().st_size, "sha256": S.sha256_file(out_tar)}}
    body["id"] = S.snapshot_id(body)
    m = dest / SLIM_MANIFEST
    m.write_text(json.dumps(body, indent=1, sort_keys=True) + "\n")
    os.chmod(m, 0o600)
    return body


@dataclass(frozen=True)
class Slim:
    root: Path
    manifest: dict

    @property
    def id(self) -> str:
        return self.manifest["id"]

    def identity(self) -> dict:
        """What a run records about the slim L0 it read, and what `report`/`gate` refuse to pool across: the
        lifecycle mode (`cut` vs `content`) and the tarball's hash beside the id that covers them both."""
        return {"id": self.id, "source_snapshot": self.manifest["source_snapshot"],
                "labels_sha256": self.manifest["labels_sha256"], "lifecycle": self.manifest.get("lifecycle"),
                "tar_sha256": self.manifest["tar"]["sha256"]}


def load_slim(root: Path, snap: S.Snapshot) -> Slim:
    """Read and CHECK a slim artifact against the snapshot the run is on: its id matches its body, it was
    derived from THIS snapshot's l0 tarball, and its tarball hashes to the recorded sha256."""
    root = Path(root).expanduser().resolve()
    m = root / SLIM_MANIFEST
    if not m.is_file():
        raise S.SnapshotError(f"no {SLIM_MANIFEST} in {root}")
    body = json.loads(m.read_text())
    if body.get("id") != S.snapshot_id(body):
        raise S.SnapshotError(f"{m}: id {body.get('id')!r} does not match its body")
    if body.get("source_snapshot") != snap.id or \
            body.get("source_l0_sha256") != snap.manifest["artifacts"][S.L0]["sha256"]:
        raise S.SnapshotError(f"{m}: derived from snapshot {body.get('source_snapshot')!r}, not {snap.id} — "
                              "a slim L0 must be filtered from the l0 the run's other arms read")
    tar = root / body["tar"]["file"]
    if not tar.is_file() or S.sha256_file(tar) != body["tar"]["sha256"]:
        raise S.SnapshotError(f"{m}: its tarball is missing or does not hash to the recorded sha256")
    return Slim(root, body)


def slim_copy(slim: Slim, dest: Path) -> Path:
    """A FRESH read-only extraction of the slim tarball under `dest`; returns its top directory (the frozen
    HOME the l0 shim points at). The same treatment `snapshot.l0_copy` gives the full one."""
    dest = Path(dest)
    dest.mkdir(parents=True, exist_ok=True)
    with tarfile.open(slim.root / slim.manifest["tar"]["file"]) as t:
        t.extractall(dest, filter="data")
    home = dest / slim.manifest["l0_root"]
    for d, _dirs, files in os.walk(home):
        for f in files:
            os.chmod(os.path.join(d, f), 0o444)
    return home


# --------------------------------------------------------------------------- CLI

def _main(argv=None) -> int:
    """`python3 tests/memeval/kinds.py label|sample|slim …` — every output is PRIVATE (it quotes the store)."""
    import argparse
    import random
    ap = argparse.ArgumentParser(prog="memeval-kinds")
    sub = ap.add_subparsers(dest="cmd", required=True)
    lb = sub.add_parser("label", help="label every history bullet of a snapshot's l0 tarball")
    lb.add_argument("--snapshot", type=Path, required=True)
    lb.add_argument("--out", type=Path, required=True, help="labels JSONL (private)")
    lb.add_argument("--lifecycle", choices=LIFECYCLE_MODES, default="cut",
                    help="a bullet with a leading OPEN:/RESOLVED marker: `cut` it, or classify its `content`")
    sp = sub.add_parser("sample", help="a seeded random sample of history bullets, for a hand check")
    sp.add_argument("--labels", type=Path, required=True)
    sp.add_argument("--n", type=int, default=40)
    sp.add_argument("--seed", type=int, required=True)
    sp.add_argument("--out", type=Path, required=True, help="sample JSONL (private), labels HIDDEN as `rule_kind`")
    sl = sub.add_parser("slim", help="build the slim l0 artifact from a snapshot and a labels file")
    sl.add_argument("--snapshot", type=Path, required=True)
    sl.add_argument("--labels", type=Path, required=True)
    sl.add_argument("--out", type=Path, required=True)
    a = ap.parse_args(argv)
    try:
        if a.cmd == "label":
            snap = S.load(a.snapshot)
            rows = label_tar(snap.artifact(S.L0), a.lifecycle)
            sha = write_labels(rows, a.out)
            c = {k: sum(r["kind"] == k for r in rows) for k in KINDS}
            rules: dict[str, int] = {}
            for r in rows:
                rules[r["rule"]] = rules.get(r["rule"], 0) + 1
            print(f"labels {sha[:16]} (lifecycle={a.lifecycle}): {len(rows)} history bullets; kinds {c}; "
                  f"rules {dict(sorted(rules.items()))}")
        elif a.cmd == "sample":
            rows = read_labels(a.labels)
            pick = random.Random(a.seed).sample(rows, a.n)
            _refuse_git(a.out.parent)
            a.out.write_text("".join(json.dumps({"file": r["file"], "n": r["n"], "sha": r["sha"],
                                                 "rule_kind": r["kind"], "text": r["text"]}) + "\n" for r in pick))
            os.chmod(a.out, 0o600)
            print(f"sample of {a.n} (seed {a.seed}) -> {a.out}")
        else:
            body = build_slim(S.load(a.snapshot), a.labels, a.out)
            print(f"slim {body['id']} from snapshot {body['source_snapshot']}: {json.dumps(body['counts'])}")
    except S.SnapshotError as e:
        print(e, file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(_main())
