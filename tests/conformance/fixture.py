"""Build the fixture world the conformance corpus is replayed over.

🔴 THIS IS THE ONLY MODULE IN THE SUITE THAT KNOWS WHAT THE WORLD LOOKS LIKE ON
DISK. `cases.py` and `wire.py` speak HTTP and nothing else, so the runner can be
pointed at any server — the Go binary `run_go.sh` builds, or a pod — without a
line of this file being involved. What lives here is the one thing an HTTP suite
cannot avoid owning:

  * BUILDING THE WORLD. The store cannot be checked into git, because git
    stores no mtime and this contract depends on mtimes (see `world.json`). So
    the store is materialised from a declaration, and the server under test is
    served the same bytes with the same timestamps the goldens were recorded
    over.

(This module was split out of the one that also BOOTED the Python oracle; that
half was deleted with the oracle. `README.md`, "The frozen corpus".)

🔴 THE TOKENS ARE GENERATED, NEVER CHECKED IN. A real-looking 58-character
credential committed to a PUBLIC repository is a finding whether or not it ever
authenticated anything — `tests/leakscan.py` refuses one on sight, and it is
right to. So `write_token_file` mints fresh tokens per run and the request list
names principals SYMBOLICALLY; `principals_from_token_file` maps a name back to
whatever token the server under test was actually configured with, by reading
the same file the server reads. No response body or header in this contract
contains a token, so nothing about a golden depends on their value.
"""

from __future__ import annotations

import json
import os
import secrets
from dataclasses import dataclass
from pathlib import Path

#: `<root>/tests/conformance/fixture.py` -> `<root>`.
REPO_ROOT = Path(__file__).resolve().parents[2]
SUITE_DIR = Path(__file__).resolve().parent
WORLD_PATH = SUITE_DIR / "world.json"

#: The principal name a bare (legacy) token row is addressed by. A bare row has
#: no identity field in the file, so the suite needs one agreed word for it.
LEGACY_PRINCIPAL = "legacy"

# 🔴 THE SERVER CONFIGURATION IS PART OF THE CONTRACT THIS SUITE RECORDS, SO IT
# IS DECLARED RATHER THAN DEFAULTED, and the server under test MUST be started
# with the same values or the goldens do not apply to it. These are the values the
# frozen corpus was recorded under (the retired oracle was booted with exactly this
# table), so they are part of the freeze: change one and the frozen goldens stop
# describing the configuration they are replayed under.
#
# 🔴 `MAX_FAILURES` IS THE ONE THAT WOULD SILENTLY DESTROY A RUN. The lockout
# answers the SAME uniform 401 a bad token does — that is the design — so once
# it trips, a perfectly authorized request also answers 401 and matches no
# golden except by accident. This corpus issues 15 deliberate refusals from one
# client address, and the six that carry a WRONG-OR-ABSENT CREDENTIAL are the
# ones the limiter counts — over the production default of 5 per minute, which
# the limiter would turn into a lockout partway through the read phase.
# (A non-API path and a missing client IP are deliberately NOT counted.) Raising the ceiling is not a convenience: without
# it the suite cannot pass twice, and with it the LOCKOUT ITSELF becomes
# something the suite cannot see (`README.md` names it under that heading).
# `wire.py`'s canary is what keeps the raised ceiling honest rather than assumed.
#
# 🔴 `CAIRN_HOST` IS DEFENCE IN DEPTH, NOT THE FIX. Every report names the
# machine whose disk it read — deliberately, because a recall that does not
# would state one host's store as the fleet's. Setting the label keeps the real
# HOSTNAME out of the bytes the generator is about to write into a PUBLIC
# repository; the `report-host-identity` normalization is what actually makes a
# golden host-independent, because the machine-id prefix is appended regardless.
# `suite.check_no_host_leak` is what proves both worked instead of assuming it.
SERVER_ENV = {
    # 🔴 THE **CURRENT** SPELLINGS. `SUBSYSTEM_STORE_*` still resolves through
    # `internal/envalias`, whose own tests cover the alias direction.
    # ⚠ `conformance-oracle` IS A FROZEN LABEL, NOT A CLAIM ABOUT WHICH SERVER RUNS: it is
    # the host label the corpus was recorded under, normalised out of every body.
    "CAIRN_TRUSTED_PROXIES": "127.0.0.1/32",
    "CAIRN_MAX_FAILURES": "1000000",
    "CAIRN_HOST": "conformance-oracle",
}

class FixtureError(RuntimeError):
    """The fixture world or its token file is not what the corpus needs."""


def load_world(path: Path | None = None) -> dict:
    return json.loads((path or WORLD_PATH).read_text(encoding="utf-8"))


def _text(lines: list[str]) -> str:
    """Declared `text_lines` -> the file's exact contents.

    The lines are joined with `\\n` and NOTHING is appended, so a declaration
    ending in `""` produces a trailing newline and one that does not, does not.
    The same convention is used for golden bodies in `wire.py`, deliberately:
    one round-trip rule, in two places that both have to agree about a trailing
    newline.
    """
    return "\n".join(lines)


def build_store(dest: Path, world: dict | None = None) -> Path:
    """Materialise the declared world under `dest`. Returns `dest`.

    🔴 MTIMES ARE SET LAST AND EXPLICITLY. Writing a file sets its mtime to now,
    so a build that forgot this step would produce a store whose entry ORDER is
    whatever order the loop ran in — and `/snapshot`'s contract is that the
    order survives the archive. The declaration owns the order; nothing here
    derives it.
    """
    world = world if world is not None else load_world()
    dest.mkdir(parents=True, exist_ok=True)

    for scope, spec in world["scopes"].items():
        (dest / scope).mkdir(parents=True, exist_ok=True)
        head = spec.get("git_head_lines")
        if head is not None:
            # A real `.git` would need a real object database; `scope_revision`
            # reads `HEAD` directly and accepts a bare sha, so a bare sha is
            # what is written. Nothing here spawns git.
            git = dest / scope / ".git"
            git.mkdir(exist_ok=True)
            (git / "HEAD").write_text(_text(head), encoding="utf-8")

    stamp = world.get("seed_stamp")
    if stamp is not None:
        target = dest / stamp["name"]
        target.write_text(_text(stamp["text_lines"]), encoding="utf-8")
        os.utime(target, (stamp["mtime"], stamp["mtime"]))

    for entry in world["entries"]:
        target = dest / entry["path"]
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(_text(entry["text_lines"]), encoding="utf-8")

    # A second pass, AFTER every write: creating `beta-notes/newcomer-five.md`
    # inside a directory does not change a sibling's mtime, but writing a file
    # twice would, and a future declaration may list two rows for one path.
    for entry in world["entries"]:
        target = dest / entry["path"]
        os.utime(target, (entry["mtime"], entry["mtime"]))
    return dest


@dataclass(frozen=True)
class Principal:
    """One row of the token file, addressed by the name the request list uses."""

    name: str
    token: str
    identity: str | None
    scopes: tuple[str, ...] | None


def mint_tokens(world: dict | None = None) -> dict[str, str]:
    """A fresh token per declared principal. Never written to a tracked file."""
    world = world if world is not None else load_world()
    # 43 bytes of entropy renders as 58 characters, comfortably over the
    # server's 43-character floor. The server refuses a shorter one at startup.
    return {p["name"]: secrets.token_urlsafe(43) for p in world["principals"]}


def write_token_file(path: Path, tokens: dict[str, str], world: dict | None = None) -> Path:
    """Write the server's token file for the declared principals."""
    world = world if world is not None else load_world()
    rows = []
    for spec in world["principals"]:
        token = tokens[spec["name"]]
        if spec["kind"] == "legacy":
            rows.append(token)
        elif spec["kind"] == "mapped":
            rows.append(f"{token} {spec['identity']} {','.join(spec['scopes'])}")
        else:
            raise FixtureError(f"unknown principal kind {spec['kind']!r}")
    path.write_text("\n".join(rows) + "\n", encoding="utf-8")
    path.chmod(0o600)
    return path


def principals_from_token_file(path: Path, world: dict | None = None) -> dict[str, Principal]:
    """Read the token file the SERVER UNDER TEST was configured with.

    🔴 MATCHED BY IDENTITY, NOT BY LINE ORDER. The runner may be pointed at a
    server somebody else started, whose file lists the same principals in a
    different order or with extra rows this corpus does not address. A bare row
    is the legacy principal — that is the file format's own rule, not a
    convention invented here.

    Raises `FixtureError` when a principal the request list needs is absent,
    because the alternative is a run that silently sends no credential and
    records a corpus of 401s as if it were the contract.
    """
    world = world if world is not None else load_world()
    found: dict[str, Principal] = {}
    for raw in path.read_text(encoding="utf-8").splitlines():
        row = raw.strip()
        if not row:
            continue
        fields = row.split()
        if len(fields) == 1:
            found[LEGACY_PRINCIPAL] = Principal(LEGACY_PRINCIPAL, fields[0], None, None)
        elif len(fields) == 3:
            found[fields[1]] = Principal(
                fields[1], fields[0], fields[1], tuple(fields[2].split(","))
            )
    out: dict[str, Principal] = {}
    for spec in world["principals"]:
        key = LEGACY_PRINCIPAL if spec["kind"] == "legacy" else spec["identity"]
        if key not in found:
            raise FixtureError(
                f"the token file {path} has no row for principal {spec['name']!r} "
                f"(looked for {'a bare row' if spec['kind'] == 'legacy' else key!r}). "
                f"The server under test is not configured for this corpus."
            )
        out[spec["name"]] = found[key]
    return out
