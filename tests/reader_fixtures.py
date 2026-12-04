#!/usr/bin/env python3
"""Materialise the reader fixture's synthetic WORLD from its FROZEN fixture file.

    python3 tests/reader_fixtures.py build-store DIR

🔴 THE FIXTURE IS FROZEN, AND THIS MODULE NO LONGER GENERATES IT.
`internal/report/testdata/reader_fixtures.json` holds a synthetic store (its `scopes` and
`entries`, every entry with its exact `mtime_ns`) and the bytes the retired Python oracle's
reader rendered over it (`cases[].expect`). `internal/report`'s Go test replays it, which made
that test a DIFFERENTIAL measurement against the implementation the renderer was ported from.
The oracle is deleted, so nothing can regenerate the `expect` bytes; the file is a FROZEN
CONTRACT recorded at the last commit that had the oracle (named in its own `_comment` and in
`internal/report/reader_fixtures_test.go`'s header), exactly like the HTTP conformance corpus.
Editing an `expect` by hand would make the Go test assert what somebody believed.

What survives here is the WORLD half, because two consumers need the store on disk rather than
as JSON: `uiaudit` walks the browser surface over it (`uiaudit/boot.go` imports this module and
calls `build_store`), and `flake.nix`'s screenshot derivation runs that walk in the sandbox with
`renameScope` as its provenance control (a `sed` over the copied fixture file, which this module
reads from beside itself). Reading the world OUT OF the fixture means the store uiaudit walks is
the store the renderer's expectations were recorded over — one definition, not two that agree.

(Until the oracle was retired this module DEFINED the world in Python and generated the fixture
from the oracle's reader; that generator, and the test that regenerated and diffed, went with the
oracle. The world it built was carried over byte-for-byte: every scope, path, byte and mtime.)
"""
from __future__ import annotations

import json
import os
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

#: The frozen fixture. Read relative to THIS file, so a tree that copies both (the screenshot
#: derivation does) reads its own copy.
FIXTURE = ROOT / "internal" / "report" / "testdata" / "reader_fixtures.json"


def load_world(path: Path | None = None) -> dict:
    """`scopes` and `entries` out of the fixture. Refuses an empty world: a walk over a store
    with no scopes captures the empty-surface page everywhere and reports a clean run."""
    fixture = json.loads((path or FIXTURE).read_text(encoding="utf-8"))
    scopes, entries = fixture["scopes"], fixture["entries"]
    if not scopes or not entries:
        raise SystemExit(f"{path or FIXTURE} declares no scopes or no entries")
    return {"scopes": scopes, "entries": entries}


def build_store(dest: Path, path: Path | None = None) -> Path:
    """Materialise the declared world. MTIMES ARE SET LAST AND FROM THE INTEGER.

    Writing a file sets its mtime to now, so the second pass is what makes the index order the
    declared one; `os.utime(ns=...)` takes the integer so no float rounding moves an mtime.
    """
    world = load_world(path)
    dest.mkdir(parents=True, exist_ok=True)
    for scope in world["scopes"]:
        (dest / scope).mkdir(parents=True, exist_ok=True)
    for entry in world["entries"]:
        target = dest / entry["path"]
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text("\n".join(entry["text_lines"]), encoding="utf-8")
    for entry in world["entries"]:
        target = dest / entry["path"]
        os.utime(target, ns=(entry["mtime_ns"], entry["mtime_ns"]))
    return dest


def main(argv: list[str]) -> int:
    if len(argv) != 2 or argv[0] != "build-store":
        print("usage: reader_fixtures.py build-store DIR", file=sys.stderr)
        return 2
    print(build_store(Path(argv[1])))
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
