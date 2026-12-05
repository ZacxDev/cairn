"""Mechanical checks on a question set, run before any model sees it.

For every question:
  * schema: the required fields are present and `category` is one of the four; an optional
    `stratum` is one of `STRATA` and agrees with the measured `answer_in_cairn` and provenance;
  * secrets: no field matches a token / key / password / email pattern;
  * answer_in_cairn: MEASURED, never hand-set — true iff EVERY string in `cairn_tokens`
    occurs (case-insensitive) in ONE entry under the given cache root(s). Per-entry
    co-occurrence, because tokens scattered over unrelated entries are not the answer
    being in the curated store;
  * provenance: each `{"session": id, "quote": s}` must occur VERBATIM (case-sensitive, no
    wildcards) in that session's events — read from a transcripts JSONL (the synthetic
    world's form) or from a SQLite `events` table (a raw-log index); each
    `{"cairn": "<scope>/<entry>.md", "quote": s}` must occur in that entry.
"""
from __future__ import annotations

import json
import re
import sqlite3
from pathlib import Path

CATEGORIES = frozenset({"cairn_fact", "episodic", "supersession", "cross_session"})
#: The Phase 3 strata (design `plan-cairn-v1-phase3-slim-curated.md` §6.2 item 5), in report order.
#: OPTIONAL per question; when present it is checked against what was MEASURED:
#:   l0-unique  the answer is in the curated store (and, by the author's search, not in the raw log)
#:   l0-trap    a curated entry on the topic exists (`cairn_tokens` match it) but omits or contradicts
#:              a key specific only the raw log holds — the entry LOOKS complete and misleads
#:   l0-absent  the answer is only in the raw log: `cairn_tokens` must NOT co-occur in one entry
#:   both       answerable from either layer
STRATA = ("l0-unique", "l0-trap", "l0-absent", "both")
#: stratum -> the `answer_in_cairn` it requires (measured from `cairn_tokens`)
STRATUM_IN_CAIRN = {"l0-unique": True, "l0-trap": True, "l0-absent": False, "both": True}
REQUIRED = frozenset({"id", "category", "question", "gold", "stale_answer", "wrong_answer",
                      "cairn_tokens", "provenance", "answer_in_cairn"})
SECRET_PATTERNS = [
    re.compile(r"\b(sk|pk|ghp|gho|github_pat|xox[abp])[-_][A-Za-z0-9_-]{12,}"),
    re.compile(r"AKIA[0-9A-Z]{16}"),
    re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----"),
    re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[a-z]{2,}"),
    re.compile(r"(?i)(password|passwd|secret|token)\s*[:=]\s*\S{6,}"),
    re.compile(r"\beyJ[A-Za-z0-9_-]{20,}\."),  # JWT
]


def cairn_corpus(roots: list[Path]) -> list[tuple[str, str]]:
    out = []
    for root in roots:
        root = Path(root)
        if not root.is_dir():
            continue
        for f in sorted(root.rglob("*.md")):
            try:
                out.append((str(f.relative_to(root)), f.read_text(errors="replace")))
            except OSError:
                pass
    return out


def in_cairn(tokens: list[str], corpus) -> bool:
    low = [t.lower() for t in tokens]
    if not low:
        return False
    return any(all(t in text.lower() for t in low) for _, text in corpus)


def quote_in_session_db(con, session: str, quote: str) -> bool:
    # instr(): a VERBATIM, case-sensitive substring. LIKE is case-insensitive and reads
    # `%`/`_` in the quote as wildcards, so it could "verify" a quote that is not there.
    row = con.execute(
        "SELECT 1 FROM events WHERE session_id = ? AND (instr(text, ?) > 0 OR instr(tool_input, ?) > 0"
        " OR instr(tool_output, ?) > 0) LIMIT 1", (session, quote, quote, quote)).fetchone()
    return row is not None


def transcript_texts(path: Path) -> dict[str, list[str]]:
    by: dict[str, list[str]] = {}
    for line in Path(path).read_text().splitlines():
        if line.strip():
            e = json.loads(line)
            by.setdefault(e["session"], []).append(e.get("text") or "")
    return by


def secrets_in(q: dict) -> list[str]:
    blob = json.dumps(q, ensure_ascii=False)
    return [p.pattern for p in SECRET_PATTERNS if p.search(blob)]


def check(questions: list[dict], corpus, *, transcripts: Path | None = None, db: Path | None = None) -> list[dict]:
    entries = dict(corpus)
    texts = transcript_texts(transcripts) if transcripts else None
    con = sqlite3.connect(f"file:{db}?mode=ro", uri=True) if db else None
    rows = []
    for q in questions:
        prov = []
        for p in q.get("provenance", []):
            if "session" in p:
                if texts is not None:
                    prov.append(any(p["quote"] in t for t in texts.get(p["session"], [])))
                elif con is not None:
                    prov.append(quote_in_session_db(con, p["session"], p["quote"]))
                else:
                    prov.append(None)   # no session source given: unchecked, never "ok"
            else:
                prov.append(p["quote"].lower() in entries.get(p["cairn"], "").lower())
        schema = sorted(REQUIRED - set(q)) or ([] if q.get("category") in CATEGORIES
                                               else [f"category={q.get('category')!r}"])
        measured = in_cairn(q.get("cairn_tokens", []), corpus)
        stratum = q.get("stratum")
        if stratum is not None and stratum not in STRATA:
            schema.append(f"stratum={stratum!r}")
        elif stratum is not None and STRATUM_IN_CAIRN[stratum] != measured:
            schema.append(f"stratum={stratum} needs answer_in_cairn={STRATUM_IN_CAIRN[stratum]}, measured {measured}")
        elif stratum in ("l0-trap", "l0-absent") and not any("session" in p for p in q.get("provenance", [])):
            schema.append(f"stratum={stratum} needs a session provenance (the raw log holds the answer)")
        elif stratum == "l0-unique" and not any("cairn" in p for p in q.get("provenance", [])):
            schema.append("stratum=l0-unique needs a cairn provenance")
        rows.append({"id": q.get("id"),
                     "schema": schema,
                     "provenance_ok": prov,
                     "answer_in_cairn": measured,
                     "stratum": stratum,
                     "declared_in_cairn": q.get("answer_in_cairn"),
                     "secrets": secrets_in(q)})
    return rows


def ok(row: dict) -> bool:
    return (not row["schema"] and bool(row["provenance_ok"]) and all(x is True for x in row["provenance_ok"])
            and not row["secrets"] and row["answer_in_cairn"] == row["declared_in_cairn"])
