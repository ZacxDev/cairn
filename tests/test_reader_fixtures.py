"""The reader fixture is a FROZEN CONTRACT now, and this is what keeps it one.

`internal/report/testdata/reader_fixtures.json` holds the retired Python oracle's own rendered
bytes over a synthetic world; `internal/report`'s Go test replays them. Until the oracle was
retired this file REGENERATED the fixture from it and diffed against what was committed. Nothing
can regenerate it now, so the claims left are:

  * the committed content (everything but the `_comment`) is exactly what was frozen — an edit
    to an expectation would make the Go test assert what somebody believed;
  * the world is synthetic and dated in the year 2000 (the repository is PUBLIC);
  * `tests/reader_fixtures.py` materialises that world faithfully, because uiaudit and the
    screenshot derivation walk it.
"""
from __future__ import annotations

import hashlib
import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import reader_fixtures  # noqa: E402

#: sha256 over the fixture's content WITHOUT its `_comment`, serialised with sorted keys. Recorded
#: at the freeze; equal to the same digest over the file at ec1b756, the last commit with the
#: oracle (only the comment was relabelled when it was frozen).
FROZEN_CONTENT_DIGEST = "19b85e3b430a44f7014a583bb8d263524b5d2f13e0eaa841c34447faee1550c6"


def _content_digest(fixture: dict) -> str:
    body = {k: v for k, v in fixture.items() if k != "_comment"}
    return hashlib.sha256(
        json.dumps(body, sort_keys=True, ensure_ascii=False).encode("utf-8")
    ).hexdigest()


@pytest.fixture(scope="module")
def committed() -> dict:
    return json.loads(reader_fixtures.FIXTURE.read_text(encoding="utf-8"))


def test_the_committed_fixture_is_the_frozen_one(committed):
    assert _content_digest(committed) == FROZEN_CONTENT_DIGEST, (
        "the reader fixture's content moved. It is a FROZEN record of the retired oracle's "
        "rendered bytes: a renderer change that disagrees with it is a contract change to argue "
        "in review, never a reason to edit the expectations."
    )


def test_the_digest_sees_an_edited_expectation(committed):
    """The negative control on the instrument above: one changed byte in one expectation."""
    edited = json.loads(json.dumps(committed))
    edited["cases"][0]["expect"]["text_lines"][0] += " "
    assert _content_digest(edited) != FROZEN_CONTENT_DIGEST


def test_the_fixture_world_is_synthetic_and_dated_year_2000(committed):
    """The repository is PUBLIC and was extracted from a private one. Every timestamp in
    the world is an offset from 2000-01-01, which is what `tests/leakscan.py` allows and
    what makes a real date in here unambiguous."""
    year_2001_ns = 978307200 * 1_000_000_000
    for entry in committed["entries"]:
        assert 946684800 * 1_000_000_000 <= entry["mtime_ns"] < year_2001_ns, entry["path"]
    for case in committed["cases"]:
        body = "\n".join(case["expect"]["text_lines"])
        # The only dates the bodies carry are the ones the entries declare.
        assert "2026-" not in body and "2025-" not in body, case["id"]


def test_build_store_materialises_every_entry_with_its_bytes_and_mtime(tmp_path, committed):
    root = reader_fixtures.build_store(tmp_path / "store")
    for scope in committed["scopes"]:
        assert (root / scope).is_dir(), scope
    for entry in committed["entries"]:
        path = root / entry["path"]
        assert path.read_text(encoding="utf-8") == "\n".join(entry["text_lines"]), entry["path"]
        assert path.stat().st_mtime_ns == entry["mtime_ns"], entry["path"]
    written = [p for p in root.rglob("*") if p.is_file()]
    assert len(written) == len(committed["entries"]) > 100


def test_the_provenance_controls_scope_is_in_the_world(committed):
    """`flake.nix`'s screenshot derivation renames `alpha-notes` in its copy of the fixture and
    requires the render to CHANGE; a world without that scope would make that control vacuous
    (the derivation also refuses, but this tier can say so without a nix build)."""
    assert "alpha-notes" in committed["scopes"]
