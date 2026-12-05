"""The Phase 3a ablation harness (design `plan-cairn-v1-phase3-slim-curated.md` §6.3): the kind classifier and the
SLIM L0 it builds, the `both-slim+route` output filter, the handoff corpus and its reader, `--no-query`, and the
`run` wiring that refuses every new arm unless its frozen input is present and derived from the run's snapshot.
No model, no runtime, no private data — every name and date below is invented (year 2000 on purpose).
"""
from __future__ import annotations

import hashlib
import io
import json
import os
import shlex
import shutil
import subprocess
import sys
import tarfile
from pathlib import Path

import pytest

from memeval import arms as A
from memeval import backends as B
from memeval import cli
from memeval import handoffs as H
from memeval import kinds as K
from memeval import route as RT
from memeval import runner as RU
from memeval import snapshot as S
from memeval import world as W

from test_memeval_harness import _sh

HERE = Path(__file__).resolve().parent / "memeval"

# ------------------------------------------------------------------ a synthetic curated entry

ENTRY = """---
service: kelp-relay
scope: alpha-notes
---

## What it is
The kelp relay forwards batches.

## Pointers
- `relay/kelp.yaml` — the config
  (wrapped pointer line)

## Nuance / work-history
- 2000-01-02: OPEN: migrate the kelp relay off the old queue
- 2000-01-03: 🔴 the kelp relay NEVER retries a batch twice; a second retry duplicates it.
  continuation of the never-retries bullet
- 2000-01-04: kelp relay v1.2.3 shipped (#12) and rolled out to the edge.
- 2000-01-05: RESOLVED abc123: the backlog's root cause was a clock skew on the edge hosts.

- 2000-01-06: the hourly column is `bucket`, not `hour`.
"""
SECOND = """---
service: otter-worker
scope: beta-notes
---

## Nuance / work-history
- 2000-01-07: 2000-01-06: OPEN: decide the otter retention
- 2000-01-08: decided to keep otter retention at 9 days because the disk saturates above that.
"""


def test_split_round_trips_byte_for_byte_and_only_history_lines_are_bullets():
    for text in (ENTRY, SECOND, ENTRY.rstrip("\n"), ""):
        assert K.join(K.split(text)) == text
    bullets = [b for b in K.split(ENTRY) if b.kind == "bullet"]
    assert [b.n for b in bullets] == [0, 1, 2, 3, 4]
    assert "wrapped pointer line" not in "".join(b.text for b in bullets), "a Pointers bullet is never classified"
    assert bullets[1].text.endswith("continuation of the never-retries bullet\n"), "a continuation stays with its bullet"


@pytest.mark.parametrize("text,kind,rule", [
    ("- 2000-01-02: OPEN: migrate the relay", "other", "lifecycle"),
    ("- 2000-01-02: RESOLVED abc123: root cause was a clock skew", "other", "lifecycle"),
    ("- 2000-01-07: 2000-01-06: OPEN: decide the retention", "other", "lifecycle"),   # a second date
    ("- 🔴 2000-01-02: RESOLVED abc123: root cause was a clock skew", "other", "lifecycle"),   # emoji, THEN date
    ("- 2000-01-02: 🔴 2000-01-01: OPEN: decide the retention", "other", "lifecycle"),
    ("- ⚠ 2000-01-02: the relay is OPEN to every host", "gotcha", "gotcha"),      # a marker must LEAD
    # no "unmarked event" cut (round 0 D2): an event-led bullet with no cue is KEPT like any other
    ("- 2000-01-04: kelp relay v1.2.3 shipped (#12) and rolled out to the edge.", "gotcha", "default"),
    ("- 2000-01-05: the backlog's root cause was a clock skew.", "conclusion", "conclusion"),
    ("- 2000-01-08: decided to keep retention at 9 days.", "decision", "decision"),
    ("- 2000-01-03: 🔴 the relay retries a batch twice", "gotcha", "gotcha"),
    ("- 2000-01-09: the runbook for the relay lives in `ops/relay.md`.", "pointer", "pointer"),
    ("- 2000-01-06: the hourly column is `bucket`.", "gotcha", "default"),        # no cue, no event: KEPT
])
def test_classify_cut_mode(text, kind, rule):
    assert K.classify(text) == (kind, rule)


@pytest.mark.parametrize("text,kind,rule", [
    ("- 2000-01-05: RESOLVED abc123: the backlog's root cause was a clock skew", "conclusion", "lifecycle+conclusion"),
    ("- 2000-01-02: OPEN: migrate the relay", "other", "lifecycle+bare"),           # nothing durable after the marker
    ("- 🔴 2000-01-02: OPEN: migrate the relay", "other", "lifecycle+bare"),
    ("- 2000-01-02: OPEN:", "other", "lifecycle"),
    ("- 2000-01-03: kelp relay shipped (#12).", "gotcha", "default"),               # unmarked bullets: as in cut mode
])
def test_classify_content_mode_classifies_what_follows_the_marker(text, kind, rule):
    assert K.classify(text, "content") == (kind, rule)


def test_classify_refuses_an_unknown_lifecycle_mode():
    with pytest.raises(ValueError, match="lifecycle must be"):
        K.classify("- x", "keep")


# ------------------------------------------------------------------ the slim artifact

ENTRY_PATH = ".cache/subsystem-store/alpha-notes/kelp-relay.md"
SECOND_PATH = ".cache/subsystem-store-beta/beta-notes/otter-worker.md"


def _tar(path: Path, files: dict[str, tuple[str, int]]) -> Path:
    with tarfile.open(path, "w") as t:
        for name, (text, mtime) in files.items():
            data = text.encode()
            ti = tarfile.TarInfo(f"home/{name}")
            ti.size, ti.mtime = len(data), mtime
            t.addfile(ti, io.BytesIO(data))
    return path


def _snap(tmp_path, name="snap", entry=ENTRY) -> S.Snapshot:
    src = tmp_path / f"{name}-src"
    src.mkdir()
    l0 = _tar(src / "l0.tar", {ENTRY_PATH: (entry, 946_771_200), SECOND_PATH: (SECOND, 946_857_600),
                               ".config/subsystem-store/env": ("CAIRN_TOKEN=placeholder\n", 946_684_800)})
    S.freeze(tmp_path / name, {"l0": l0}, created="2000-01-10T00:00:00Z", cutoff="2000-01-09T00:00:00Z",
             l0_root="home")
    return S.load(tmp_path / name)


def _labels(tmp_path, snap, mode="cut") -> Path:
    rows = K.label_tar(snap.artifact(S.L0), mode)
    out = tmp_path / f"labels-{mode}.jsonl"
    K.write_labels(rows, out)
    return out


def test_label_tar_labels_every_history_bullet_and_nothing_else(tmp_path):
    rows = K.label_tar(_snap(tmp_path).artifact(S.L0))
    assert [(r["file"], r["n"], r["kind"], r["rule"]) for r in rows] == [       # tar-name order: `-beta` < `/`
        (f"home/{SECOND_PATH}", 0, "other", "lifecycle"),
        (f"home/{SECOND_PATH}", 1, "conclusion", "conclusion"),      # "because" outranks "decided"
        (f"home/{ENTRY_PATH}", 0, "other", "lifecycle"),
        (f"home/{ENTRY_PATH}", 1, "gotcha", "gotcha"),
        (f"home/{ENTRY_PATH}", 2, "gotcha", "default"),
        (f"home/{ENTRY_PATH}", 3, "other", "lifecycle"),
        (f"home/{ENTRY_PATH}", 4, "gotcha", "default"),
    ]


def test_build_slim_removes_exactly_the_cut_bullets_and_keeps_headers_and_mtimes(tmp_path):
    snap = _snap(tmp_path)
    body = K.build_slim(snap, _labels(tmp_path, snap), tmp_path / "slim")
    assert body["source_snapshot"] == snap.id and body["counts"]["cut"] == 3 and body["counts"]["kept"] == 4
    assert body["lifecycle"] == "cut" and K.load_slim(tmp_path / "slim", snap).identity()["lifecycle"] == "cut"
    slim = K.load_slim(tmp_path / "slim", snap)
    with tarfile.open(slim.root / K.SLIM_TAR) as t:
        got = {m.name: (t.extractfile(m).read().decode(), m.mtime) for m in t.getmembers()}
    text, mtime = got[f"home/{ENTRY_PATH}"]
    assert mtime == 946_771_200, "recall orders entries by mtime: a slim copy must keep it"
    assert text == ENTRY.replace("- 2000-01-02: OPEN: migrate the kelp relay off the old queue\n", "") \
        .replace("- 2000-01-05: RESOLVED abc123: the backlog's root cause was a clock skew on the edge hosts.\n", "")
    assert "continuation of the never-retries bullet" in text and "(wrapped pointer line)" in text
    assert got[f"home/{SECOND_PATH}"][0] == SECOND.replace("- 2000-01-07: 2000-01-06: OPEN: decide the otter retention\n", "")
    assert got["home/.config/subsystem-store/env"] == ("CAIRN_TOKEN=placeholder\n", 946_684_800)


def test_content_mode_cuts_only_markers_with_nothing_durable_behind_them(tmp_path):
    snap = _snap(tmp_path)
    body = K.build_slim(snap, _labels(tmp_path, snap, "content"), tmp_path / "slim")
    assert body["counts"]["by_kind"]["other"] == 2      # the two bare OPEN tasks; RESOLVED and the event are kept
    assert body["lifecycle"] == "content"
    assert K.load_slim(tmp_path / "slim", snap).identity()["lifecycle"] == "content"


def test_build_slim_refuses_labels_of_mixed_lifecycle_modes(tmp_path):
    snap = _snap(tmp_path)
    rows = [dict(r, lifecycle="cut" if i else "content") for i, r in enumerate(K.label_tar(snap.artifact(S.L0)))]
    K.write_labels(rows, tmp_path / "mixed.jsonl")
    with pytest.raises(S.SnapshotError, match="lifecycle mode"):
        K.build_slim(snap, tmp_path / "mixed.jsonl", tmp_path / "slim")


def test_a_slim_artifact_is_bound_to_the_snapshot_it_was_cut_from(tmp_path):
    snap = _snap(tmp_path)
    K.build_slim(snap, _labels(tmp_path, snap), tmp_path / "slim")
    other = _snap(tmp_path, "other", entry=ENTRY.replace("kelp relay forwards", "kelp relay sends"))
    with pytest.raises(S.SnapshotError, match="derived from snapshot"):
        K.load_slim(tmp_path / "slim", other)
    # the SAME l0 bytes under another identity (a later cutoff): only the snapshot-id half can refuse it
    same_l0 = tmp_path / "same-l0"
    S.freeze(same_l0, {"l0": snap.artifact(S.L0)}, created="2000-01-10T00:00:00Z", cutoff="2000-01-09T12:00:00Z",
             l0_root="home")
    assert S.load(same_l0).manifest["artifacts"]["l0"]["sha256"] == snap.manifest["artifacts"]["l0"]["sha256"]
    with pytest.raises(S.SnapshotError, match="derived from snapshot"):
        K.load_slim(tmp_path / "slim", S.load(same_l0))
    tar = tmp_path / "slim" / K.SLIM_TAR
    data = bytearray(tar.read_bytes())
    data[-1] ^= 1
    tar.write_bytes(bytes(data))
    with pytest.raises(S.SnapshotError, match="does not hash"):
        K.load_slim(tmp_path / "slim", snap)


def test_labels_from_another_l0_are_refused_rather_than_cutting_the_wrong_lines(tmp_path):
    snap = _snap(tmp_path)
    other = _snap(tmp_path, "other", entry=ENTRY.replace("NEVER retries", "never retries"))
    with pytest.raises(S.SnapshotError, match="no label with its text's hash"):
        K.build_slim(snap, _labels(tmp_path, other), tmp_path / "slim")


def test_build_slim_refuses_a_destination_inside_a_git_work_tree(tmp_path):
    snap = _snap(tmp_path)
    (tmp_path / "repo" / ".git").mkdir(parents=True)
    with pytest.raises(S.SnapshotError, match="git work tree"):
        K.build_slim(snap, _labels(tmp_path, snap), tmp_path / "repo" / "slim")


def test_slim_copy_is_a_fresh_read_only_home(tmp_path):
    snap = _snap(tmp_path)
    K.build_slim(snap, _labels(tmp_path, snap), tmp_path / "slim")
    home = K.slim_copy(K.load_slim(tmp_path / "slim", snap), tmp_path / "x")
    assert home.name == "home" and (home / ENTRY_PATH).stat().st_mode & 0o777 == 0o444
    assert "OPEN: migrate" not in (home / ENTRY_PATH).read_text()


def test_the_real_client_reads_a_slim_cache(tmp_path):
    """The slim cache is still a cache the Go client serves: the kept bullet is recalled, the cut one is not."""
    snap = _snap(tmp_path)
    K.build_slim(snap, _labels(tmp_path, snap), tmp_path / "slim")
    home = K.slim_copy(K.load_slim(tmp_path / "slim", snap), tmp_path / "x")
    cache = home / ".cache/subsystem-store"
    os.chmod(cache, 0o755)
    (cache / ".sync-stamp").write_text("synced=946771200\n")
    client = W.client_binary(tmp_path)
    p = subprocess.run([str(client), "--cache", str(cache), "--timeout", "2", "recall", "--no-sync", "--scope",
                        "alpha-notes"], capture_output=True, text=True, timeout=60, cwd=tmp_path,
                       env={"HOME": str(tmp_path), "PATH": B.SYSTEM_PATH, "CAIRN_CONFIG": str(tmp_path / "none"),
                            "CAIRN_URL": "http://127.0.0.1:9"})
    out = p.stdout + p.stderr
    assert "NEVER retries a batch twice" in out, out[-2000:]
    assert "migrate the kelp relay" not in out and "rolled out to the edge" in out


# ------------------------------------------------------------------ route: citation pointers and the miss message

SID_IN, SID_OUT = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"


def _sessions(tmp_path, snapshot_id="00112233aabbccdd") -> Path:
    f = tmp_path / "route-sessions.json"
    f.write_text(json.dumps({"snapshot_id": snapshot_id, "sessions": [SID_IN]}))
    return f


def test_a_pointer_is_appended_only_for_a_session_the_frozen_l2_can_open():
    text = (f"- 2000-01-03: the relay never retries. [cairn: someone/{SID_IN}]\n"
            f"- 2000-01-04: unrelated. [cairn: someone/{SID_OUT}]\n"
            "- 2000-01-05: no trailer here\n")
    out = RT.rewrite(text, frozenset({SID_IN}))
    assert out.splitlines() == [
        f"- 2000-01-03: the relay never retries. [cairn: someone/{SID_IN}]  → `cairn log read {SID_IN} --from 1`",
        f"- 2000-01-04: unrelated. [cairn: someone/{SID_OUT}]",
        "- 2000-01-05: no trailer here"]
    assert RT.MISS_MESSAGE not in out


@pytest.mark.parametrize("miss", [
    "subsystem-recall: status=search-no-match scope=(all scopes) query='x'\nNO MATCH\n",
    "subsystem-recall: status=scope-absent scope=alpha\n",
    "subsystem-recall: status=scope-empty scope=alpha\n",
    "🔴 cairn: REFUSING — scope `x` is not in the routing table `/h/routes.json`.",
])
def test_a_curated_miss_says_so_and_names_the_log(miss):
    out = RT.rewrite(miss, frozenset())
    assert out.endswith("\n" + RT.MISS_MESSAGE + "\n") and out.startswith(miss)
    assert RT.MISS_MESSAGE == "no L0 entry matches; try `cairn log search`"


def test_a_hit_carries_no_miss_message():
    assert RT.rewrite("subsystem-recall: status=search-hit scope=(all scopes)\n- x\n", frozenset()).count("no L0") == 0


#: `cairn search --all-scopes` over a store with TWO instances prints one status line PER INSTANCE. When the answer
#: lives in only one of them, the output holds a hit AND a no-match (audit round 1, 🔴 1).
HIT_ALPHA = "subsystem-recall: status=search-hit scope=(all scopes) query='kelp'\n- 2000-01-03: the relay never retries\n"
MISS_BETA = "subsystem-recall: status=search-no-match scope=(all scopes) query='kelp'\nNO MATCH\n"


@pytest.mark.parametrize("parts,missed", [
    ((HIT_ALPHA, MISS_BETA), False),        # one instance hit: L0 HAS an entry, whatever the other one says
    ((MISS_BETA, HIT_ALPHA), False),        # instance order does not matter
    ((MISS_BETA, MISS_BETA), True),         # no instance hit: the miss message
    (("subsystem-recall: status=recalled scope=alpha\n- x\n", "subsystem-recall: status=scope-empty scope=b\n"), False),
    # an instance the client could NOT read: a miss from the other one is not a confirmed miss (round 2, 🟢 1)
    ((MISS_BETA, "🔴 cairn: PARTIAL — 1 of 2 instance(s) could not be read (alpha). Anything printed above is "
                 "what the instances that ANSWERED hold\n"), False),
    ((MISS_BETA, "subsystem-recall: status=search-unreadable scope=(all scopes) query='kelp'\n"), False),
])
def test_the_miss_message_needs_every_instance_to_miss(parts, missed):
    out = RT.rewrite("".join(parts), frozenset())
    assert (RT.MISS_MESSAGE in out) is missed, out


def test_the_route_filter_exits_quietly_when_the_cap_closes_its_pipe(tmp_path):
    """The shim's `head -c` closes the pipe early on a long output: no BrokenPipeError traceback for the agent."""
    big = tmp_path / "big.txt"
    big.write_text(("x" * 99 + "\n") * 2500)                                   # 250 KB, past any pipe buffer
    p = subprocess.run(["bash", "-c", f"{shlex.quote(sys.executable)} {shlex.quote(str(HERE / 'route.py'))} "
                        f"--sessions {shlex.quote(str(_sessions(tmp_path)))} < {shlex.quote(str(big))} | head -c 10"],
                       capture_output=True, text=True, timeout=60)
    assert p.stdout == "x" * 10 and "BrokenPipe" not in p.stderr and "Traceback" not in p.stderr, p.stderr


def test_a_session_set_for_another_snapshot_is_refused(tmp_path):
    f = _sessions(tmp_path)
    assert RT.load_sessions(f, "00112233aabbccdd")[0] == {SID_IN}
    with pytest.raises(ValueError, match="for snapshot"):
        RT.load_sessions(f, "ffffffffffffffff")


def _trailer_tool(tmp_path) -> list[str]:
    f = tmp_path / "trailer_tool.py"
    f.write_text("import os, sys\n"
                 f"print('ARGV', sys.argv[1:], 'HOME', os.environ.get('HOME'), '[cairn: someone/{SID_IN}]')\n")
    return [sys.executable, str(f)]


def _route_tc(tmp_path, **kw) -> A.ToolCommands:
    tool = _trailer_tool(tmp_path)
    return A.ToolCommands(cairn=tool, env={"HOME": "/real-home"}, l0_home="/full/home", l0_slim_home="/slim/home",
                          route=[sys.executable, str(HERE / "route.py"), "--sessions", str(_sessions(tmp_path))],
                          **kw)


def test_the_route_shim_reads_the_slim_home_and_filters_only_the_curated_verbs(tmp_path):
    b = A.make_shims(tmp_path / "bin", "both-slim+route", _route_tc(tmp_path))
    out = _sh(b, "cairn search kelp").stdout
    assert "HOME /slim/home" in out and f"→ `cairn log read {SID_IN} --from 1`" in out
    log = _sh(b, "cairn log search kelp").stdout
    assert "HOME /real-home" in log and "→" not in log, "the log verbs are not rewritten"
    plain = A.make_shims(tmp_path / "bin2", "both-slim", _route_tc(tmp_path))
    out = _sh(plain, "cairn search kelp").stdout
    assert "HOME /slim/home" in out and "→" not in out, "both-slim reads the slim home WITHOUT the route filter"
    full = A.make_shims(tmp_path / "bin3", "both", _route_tc(tmp_path))
    assert "HOME /full/home" in _sh(full, "cairn search kelp").stdout


def test_the_route_filter_runs_before_the_output_cap(tmp_path):
    f = tmp_path / "big.py"
    f.write_text(f"print(('x' * 100 + ' [cairn: someone/{SID_IN}]\\n') * 400)\n")
    tc = _route_tc(tmp_path)
    tc.cairn = [sys.executable, str(f)]
    b = A.make_shims(tmp_path / "bin", "both-slim+route", tc)
    out = subprocess.run(["bash", "-c", "cairn search x"], env={"PATH": f"{b}:{B.SYSTEM_PATH}"},
                         capture_output=True, timeout=60).stdout               # BYTES: the cap is `head -c`
    assert len(out) == A.OUTPUT_CAP and b"cairn log read" in out


def test_a_slim_or_route_arm_without_its_input_refuses_to_build(tmp_path):
    tc = A.ToolCommands(cairn=_trailer_tool(tmp_path), l0_home="/full/home")
    for arm in ("both-slim", "both-slim+route"):
        with pytest.raises(A.Refused, match="slim L0"):
            A.make_shims(tmp_path / arm, arm, tc)
        with pytest.raises(A.Refused, match="never fall back"):
            A.check_tools([arm], tc, tmp_path / "shims")
    tc.l0_slim_home = "/slim/home"
    with pytest.raises(A.Refused, match="route filter"):
        A.make_shims(tmp_path / "r", "both-slim+route", tc)


# ------------------------------------------------------------------ --no-query

#: The l2 tool text the recorded Phase 3 baseline was measured with (`query` withdrawn), verbatim.
BASELINE_LOG_TOOL = (
    "You can run one reader in a shell: \"cairn log\", the raw log of every event of every past "
    "session. Verbs: \"cairn log list [--since DATE] [--until DATE] [--cwd PREFIX] [--limit N]\" lists "
    "sessions; \"cairn log search QUERY [--since DATE] [--until DATE] [--cwd PREFIX] [--session ID] "
    "[--limit N]\" is a full-text search whose hits read `<session> #<seq>  <ts>  <role>/<kind>  "
    "cwd=<cwd>` followed by a snippet; \"cairn log read SESSION --from SEQ [--to SEQ]\" or "
    "\"cairn log read SESSION --around SEQ [--context N]\" prints the verbatim events.\n")
#: sha256 of the WITH-query text as it was before the split into head + query part: unchanged by it.
LOG_TOOL_SHA = "1aa9acddc8ac064707b1f47cc3d8d6d13c84af5b4dd522429436ae7224a17c56"


def test_no_query_reproduces_the_baseline_tool_text_and_leaves_the_query_text_unchanged():
    assert A.log_tool(False) == BASELINE_LOG_TOOL
    assert hashlib.sha256(A.log_tool(True).encode()).hexdigest() == LOG_TOOL_SHA
    for arm in sorted(A.LOG_ARMS):
        assert "cairn log query" not in A.system_prompt(arm, log_query=False), arm
        assert "cairn log query" in A.system_prompt(arm), arm


def test_no_query_withdraws_query_from_every_wall(tmp_path):
    assert A.LOG_ARMS == {"l2", "both", "both-slim", "both-slim+route", "l2+handoff"}
    for arm in A.LOG_ARMS:
        assert ("cairn", "log", "query") in A.arm_commands(arm)
        assert ("cairn", "log", "query") not in A.arm_commands(arm, log_query=False)
        assert "Bash(cairn log query:*)" not in B.allowed_tools(arm, log_query=False)
        assert "cairn log query*" not in B.shell_allow(arm, log_query=False)
        argv = B.claude_argv(["claude"], arm, "m", "q", "SP", log_query=False)
        assert "Bash(cairn log query:*)" not in argv
        perms = B.opencode_config(arm, "m", 25, log_query=False)["agents"]["evalarm"]["permissions"]
        assert {"action": "shell", "resource": "cairn log query*", "effect": "allow"} not in perms
    tool = [sys.executable, "-c", "import sys; print('ARGV', sys.argv[1:])"]
    b = A.make_shims(tmp_path / "bin", "l2", A.ToolCommands(cairn=tool, log_query=False))
    p = _sh(b, "cairn log query \"SELECT 1\"")
    assert p.returncode == 2 and "ARGV" not in p.stdout
    assert "ARGV" in _sh(b, "cairn log search x").stdout


def test_run_one_hands_no_query_to_the_backend_and_records_it(tmp_path, monkeypatch):
    seen = {}

    def fake(bins, model, arm, question, sp, cwd, bin_dir, extra, max_turns, log_query):
        seen.update(sp=sp, log_query=log_query)
        return {"rc": 0, "result": "r", "cost": 0.01, "turns": 1, "wall_s": 1.0, "is_error": False}, []
    monkeypatch.setattr(B, "run_claude", fake)
    cfg = RU.RunConfig(out=tmp_path / "o", scratch_root=tmp_path / "s", tools=A.ToolCommands(log_query=False),
                       arm_inputs={"l2": {"log_query": False}})
    (tmp_path / "o").mkdir()
    RU.run_one({"id": "q0", "question": "q"}, "l2", B.resolve_model("haiku"), cfg, tmp_path / "bin", RU.Budget(1))
    assert seen == {"sp": A.system_prompt("l2", log_query=False), "log_query": False}
    assert json.loads((tmp_path / "o" / "q0.l2.haiku.json").read_text())["inputs"] == {"log_query": False}


# ------------------------------------------------------------------ the handoff corpus

def _git(repo: Path, *args, date="2000-01-01T00:00:00Z"):
    env = {"PATH": B.SYSTEM_PATH, "HOME": str(repo.parent), "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
           "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
           "GIT_AUTHOR_DATE": date, "GIT_COMMITTER_DATE": date}
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True, env=env).stdout


def _repo(tmp_path) -> Path:
    r = tmp_path / "repo"
    (r / "claudedocs" / "sub").mkdir(parents=True)
    _git(r, "init", "-q", "-b", "main")
    (r / "claudedocs" / "handoff-kelp.md").write_text("# Handoff: kelp\nthe kelp relay retries 5 times\n")
    (r / "claudedocs" / "notes.md").write_text("not a handoff\n")
    (r / "claudedocs" / "sub" / "handoff-nested.md").write_text("nested, not frozen\n")
    _git(r, "add", "-A")
    _git(r, "commit", "-qm", "before", date="2000-01-05T00:00:00Z")
    (r / "claudedocs" / "handoff-kelp.md").write_text("# Handoff: kelp\nthe kelp relay retries 3 times\n")
    (r / "claudedocs" / "handoff-otter.md").write_text("# Handoff: otter\nafter the cutoff\n")
    _git(r, "add", "-A")
    _git(r, "commit", "-qm", "after", date="2000-01-10T00:00:00Z")
    return r


def test_freeze_takes_each_repo_at_its_last_commit_before_the_cutoff(tmp_path):
    r = _repo(tmp_path)
    before = _git(r, "rev-parse", "HEAD~1").strip()
    body = H.freeze(tmp_path / "corpus", {"alpha": (r, "main")}, "2000-01-09T00:00:00Z")
    assert body["repos"]["alpha"]["commit"] == before and body["repos"]["alpha"]["ref"] == "main"
    assert body["repos"]["alpha"]["committed"] == "2000-01-05T00:00:00Z"
    assert sorted(body["repos"]["alpha"]["files"]) == ["handoff-kelp.md"]
    assert (tmp_path / "corpus" / "alpha" / "handoff-kelp.md").read_text().endswith("retries 5 times\n")
    assert H.load(tmp_path / "corpus")["id"] == body["id"]
    assert H.identity(body) == {"id": body["id"], "cutoff": "2000-01-09T00:00:00Z", "commits": {"alpha": before}}


def test_freeze_refuses_a_repo_with_nothing_before_the_cutoff_and_a_dest_inside_git(tmp_path):
    r = _repo(tmp_path)
    with pytest.raises(H.CorpusError, match="no commit"):
        H.freeze(tmp_path / "c1", {"alpha": (r, "main")}, "2000-01-02T00:00:00Z")
    with pytest.raises(H.CorpusError, match="git work tree"):
        H.freeze(r / "corpus", {"alpha": (r, "main")}, "2000-01-09T00:00:00Z")


def test_load_refuses_an_edited_missing_or_extra_document(tmp_path):
    r = _repo(tmp_path)
    H.freeze(tmp_path / "c", {"alpha": (r, "main")}, "2000-01-09T00:00:00Z")
    doc = tmp_path / "c" / "alpha" / "handoff-kelp.md"
    os.chmod(doc, 0o600)
    doc.write_text(doc.read_text() + "edit\n")
    with pytest.raises(H.CorpusError, match="sha256"):
        H.load(tmp_path / "c")
    H.freeze(tmp_path / "d", {"alpha": (r, "main")}, "2000-01-09T00:00:00Z")
    (tmp_path / "d" / "alpha" / "handoff-extra.md").write_text("x")
    with pytest.raises(H.CorpusError, match="differ from the manifest"):
        H.load(tmp_path / "d")


def _reader(corpus: Path, *args: str) -> subprocess.CompletedProcess:
    return subprocess.run([sys.executable, str(HERE / "handoffs.py"), "--corpus", str(corpus), *args],
                          capture_output=True, text=True, timeout=60)


def test_the_reader_lists_searches_and_reads(tmp_path):
    H.freeze(tmp_path / "c", {"alpha": (_repo(tmp_path), "main")}, "2000-01-09T00:00:00Z")
    c = tmp_path / "c"
    assert _reader(c, "list").stdout == "alpha/handoff-kelp.md  2 lines  Handoff: kelp\n"
    assert _reader(c, "search", "kelp retries").stdout.splitlines() == [
        "alpha/handoff-kelp.md:2  the kelp relay retries 5 times",
        "alpha/handoff-kelp.md:1  # Handoff: kelp"]
    assert _reader(c, "search", "nothing-here").stdout == "no matches\n"
    assert _reader(c, "read", "alpha/handoff-kelp.md", "--from", "2").stdout == "2: the kelp relay retries 5 times\n"
    p = _reader(c, "read", "alpha/handoff-otter.md")
    assert p.returncode == 4 and "no document" in p.stderr
    p = _reader(c, "search", "kelp", "--corpus", "/")
    assert p.returncode == 2 and "unrecognized arguments" in p.stderr, "the corpus cannot be re-pointed after the verb"


def test_the_handoff_arm_walls_admit_only_its_verbs(tmp_path):
    tool = [sys.executable, "-c", "import sys; print('ARGV', sys.argv[1:])"]
    b = A.make_shims(tmp_path / "bin", "l2+handoff", A.ToolCommands(cairn=tool, handoff=tool + ["--corpus", "/c"]))
    assert "ARGV ['--corpus', '/c', 'search', 'kelp']" in _sh(b, "handoff search kelp").stdout
    assert "ARGV ['log', 'search', 'x']" in _sh(b, "cairn log search x").stdout
    for refused in ("cairn search x", "cairn recall --scope s", "handoff freeze --out /x", "handoff"):
        p = _sh(b, refused)
        assert p.returncode == 2 and "ARGV" not in p.stdout, refused


# ------------------------------------------------------------------ prompts and the third-party guard

def test_the_new_arms_prompts_name_exactly_their_tools():
    p = {a: A.system_prompt(a) for a in A.ARMS}
    assert p["both-slim"] == p["both"], "both-slim differs from both in the STORE it reads, never in its text"
    assert p["both-slim+route"] == p["both"].replace(A.TOOL_RULES, "\n" + A.ROUTE_TOOL + A.TOOL_RULES)
    assert A.ROUTE_TOOL not in p["both"] and A.ROUTE_TOOL not in p["both-slim"]
    assert "`handoff search" in p["l2+handoff"] and "cairn recall" not in p["l2+handoff"]
    assert all("`handoff" not in p[a] for a in A.ARMS if a != "l2+handoff")


def test_every_new_arm_is_a_raw_log_arm_for_the_third_party_guard():
    for arm in ("both-slim", "both-slim+route", "l2+handoff"):
        assert A.third_party_refusal(["flash"], [arm], False)
        with pytest.raises(B.ThirdPartyRefused):
            B.run_opencode(B.Binaries(opencode=["opencode"]), B.resolve_model("flash"), arm, "q", "SP",
                           Path("/nonexistent"), Path("/nonexistent"), {}, allow_third_party_raw_log=False)


# ------------------------------------------------------------------ run wiring

@pytest.fixture
def runs(monkeypatch):
    seen = []

    def fake(qs, arms, models, cfg, budget, conc=3):
        t = cfg.tools
        seen.append({"arms": arms, "inputs": cfg.arm_inputs, "log_query": t.log_query, "route": t.route,
                     "handoff": t.handoff, "slim": t.l0_slim_home, "full": t.l0_home,
                     "slim_text": (Path(t.l0_slim_home) / ENTRY_PATH).read_text() if t.l0_slim_home else None,
                     "log_env": dict(t.log_env)})
        shutil.rmtree(cfg.scratch_root, ignore_errors=True)     # what the real run_all's `finally` does
        return []
    monkeypatch.setattr(RU, "run_all", fake)
    return seen


def _served(tmp_path, snap):
    env = tmp_path / "client.env"
    env.write_text("x")
    S.write_served(snap, os.getpid(), env, "u")


def _qf(tmp_path):
    qf = tmp_path / "q.jsonl"
    qf.write_text(json.dumps({"id": "q0", "question": "q"}) + "\n")
    return qf


def _exe(tmp_path) -> str:
    t = tmp_path / "cairn-tool"
    t.write_text("#!/bin/sh\n")
    t.chmod(0o755)
    return str(t)


def _run(tmp_path, arms, *extra):
    return cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "o"), "--arms", arms,
                     "--models", "haiku", "--cairn-cmd", _exe(tmp_path), "--repeats", "1", *extra])


def _inputs(tmp_path):
    snap = _snap(tmp_path)
    _served(tmp_path, snap)
    K.build_slim(snap, _labels(tmp_path, snap), tmp_path / "slim")
    H.freeze(tmp_path / "corpus", {"alpha": (_repo(tmp_path), "main")}, "2000-01-09T00:00:00Z")
    return snap, ["--snapshot", str(snap.root), "--l0-slim", str(tmp_path / "slim"),
                  "--route-sessions", str(_sessions(tmp_path, snap.id)), "--handoff-corpus", str(tmp_path / "corpus")]


def test_run_wires_every_new_arm_to_its_frozen_input_and_records_their_identities(tmp_path, runs):
    snap, args = _inputs(tmp_path)
    assert _run(tmp_path, "both,both-slim,both-slim+route,l2+handoff", *args, "--no-query") == 0
    (r,) = runs
    assert r["log_query"] is False and r["slim"] != r["full"]
    assert "OPEN: migrate" not in r["slim_text"] and "NEVER retries" in r["slim_text"]
    assert r["route"][:2] == [sys.executable, str(HERE / "route.py")] and r["route"][2] == "--sessions"
    assert r["handoff"] == [sys.executable, str(HERE / "handoffs.py"), "--corpus", str((tmp_path / "corpus").resolve())]
    slim = K.load_slim(tmp_path / "slim", snap).identity()
    corpus = H.identity(H.load(tmp_path / "corpus"))
    sha = hashlib.sha256(_sessions(tmp_path, snap.id).read_bytes()).hexdigest()
    client = {"argv": ["cairn-tool@" + hashlib.sha256(b"#!/bin/sh\n").hexdigest()[:16]], "refs": []}
    run = {"log_query": False, "cairn_client": client}
    assert r["inputs"] == {
        "both": run,
        "both-slim": {"l0_slim": slim, **run},
        "both-slim+route": {"l0_slim": slim, "route_sessions_sha256": sha, **run},
        "l2+handoff": {"handoff_corpus": corpus, **run},
    }
    assert slim["lifecycle"] == "cut" and slim["tar_sha256"] == hashlib.sha256(
        (tmp_path / "slim" / K.SLIM_TAR).read_bytes()).hexdigest()
    assert r["log_env"]["MEMEVAL_SNAPSHOT_ID"] == snap.id


@pytest.mark.parametrize("arm,drop,why", [
    ("both-slim", "--l0-slim", "need --l0-slim"),
    ("both-slim+route", "--route-sessions", "need --route-sessions"),
    ("l2+handoff", "--handoff-corpus", "need --handoff-corpus"),
])
def test_run_refuses_a_new_arm_without_its_input(tmp_path, runs, capsys, arm, drop, why):
    _, args = _inputs(tmp_path)
    i = args.index(drop)
    assert _run(tmp_path, arm, *(args[:i] + args[i + 2:])) == 2
    assert why in capsys.readouterr().err and runs == []


def test_run_refuses_the_new_arms_without_a_snapshot(tmp_path, runs, capsys):
    for arm in ("both-slim", "both-slim+route", "l2+handoff"):
        assert _run(tmp_path, arm) == 2
        assert "need --snapshot" in capsys.readouterr().err
    assert runs == []


def test_run_refuses_inputs_derived_from_another_corpus(tmp_path, runs, capsys):
    snap, args = _inputs(tmp_path)
    (tmp_path / "x").mkdir()
    bad = _sessions(tmp_path / "x", "ffffffffffffffff")
    i = args.index("--route-sessions")
    assert _run(tmp_path, "both-slim+route", *(args[:i + 1] + [str(bad)] + args[i + 2:])) == 2
    assert "for snapshot" in capsys.readouterr().err
    H.freeze(tmp_path / "late", {"alpha": (tmp_path / "repo", "main")}, "2000-01-08T00:00:00Z")
    i = args.index("--handoff-corpus")
    assert _run(tmp_path, "l2+handoff", *(args[:i + 1] + [str(tmp_path / "late")] + args[i + 2:])) == 2
    assert "not the snapshot's" in capsys.readouterr().err
    assert runs == []


# ------------------------------------------------------------------ the cairn client a run resolved

def test_client_identity_is_content_bound_and_names_the_client_a_wrapper_execs(tmp_path):
    real = "/nix/store/" + "a" * 32 + "-cairn-go-0000001/bin/cairn"
    w = tmp_path / "one" / "cairn"
    w.parent.mkdir()
    w.write_text(f"#!/bin/sh\nexec {real} \"$@\"   # also /nix/store/{'b' * 32}-jq-1.7\n")
    copy = tmp_path / "two" / "cairn"
    copy.parent.mkdir()
    shutil.copyfile(w, copy)
    sha = hashlib.sha256(w.read_bytes()).hexdigest()[:16]
    assert cli.client_identity([str(w)]) == {"argv": [f"cairn@{sha}"], "refs": ["cairn-go-0000001"]}
    assert cli.client_identity([str(copy)]) == cli.client_identity([str(w)]), "content-bound, not path-bound"
    copy.write_text(copy.read_text().replace("0000001", "0000002"))
    assert cli.client_identity([str(copy)])["refs"] == ["cairn-go-0000002"]
    assert cli.client_identity([str(copy)])["argv"] != cli.client_identity([str(w)])["argv"]
    assert cli.client_identity(["/nonexistent/cairn", "--flag"]) == {"argv": ["/nonexistent/cairn", "--flag"],
                                                                     "refs": []}


def test_run_records_the_client_and_log_query_for_every_arm_even_without_a_snapshot(tmp_path, runs):
    assert _run(tmp_path, "l0,none") == 0
    (r,) = runs
    client = cli.client_identity([str(tmp_path / "cairn-tool")])
    assert r["inputs"] == {"l0": {"log_query": True, "cairn_client": client},
                           "none": {"log_query": True, "cairn_client": client}}


# ------------------------------------------------------------------ report/gate refuse to pool different inputs

CLIENT_A = {"argv": ["x-cairn-go-015c977@1111111111111111"], "refs": []}
CLIENT_B = {"argv": ["x-cairn-with-receipt@2222222222222222"], "refs": ["cairn-go-03827f8"]}
SLIM_CUT = {"id": "c" * 16, "lifecycle": "cut", "tar_sha256": "1" * 64}
SLIM_CONTENT = {"id": "d" * 16, "lifecycle": "content", "tar_sha256": "2" * 64}


def _write_rep(d: Path, arm: str, inputs, label="correct", snap="ea8991f781d18652", qids=("q0",)):
    """One repeat dir of graded run records. `inputs=None` writes a LEGACY record (no `inputs` key)."""
    d.mkdir(parents=True, exist_ok=True)
    for q in qids:
        key = f"{q}.{arm}.haiku"
        rec = {"key": key, "qid": q, "arm": arm, "model": "haiku", "model_id": "m", "rc": 0, "result": "r",
               "is_error": False, "cost": 0.01, "turns": 1, "wall_s": 1.0, "snapshot": {"id": snap}}
        if inputs is not None:
            rec["inputs"] = inputs
        (d / f"{key}.json").write_text(json.dumps(rec))
        (d / f"{key}.grade.json").write_text(json.dumps({"label": label, "validated": True,
                                                        "grader": "llm:haiku|prompt=strict|thinking=512"}))


def _base(tmp_path, arm: str, *inputs: dict, recorded: bool = True) -> str:
    """A recorded spread every candidate here sits inside, so `gate --baseline` can only refuse for pooling. Its
    `inputs` are the given identities (each answered on the fixtures' snapshot); `recorded=False` writes a spread
    file from before baselines recorded inputs."""
    b = tmp_path / "base.json"
    body = {"n_questions": 1, "repeats": 2, "snapshot": "ea8991f781d18652",
            f"{arm}@haiku": {"runs": [1, 1], "mean": 1, "min": 0, "max": 1}}
    if recorded:
        body["inputs"] = {arm: [dict(i, snapshot="ea8991f781d18652") for i in inputs]}
    b.write_text(json.dumps(body))
    return str(b)


def _qfile(tmp_path) -> Path:
    q = tmp_path / "q.jsonl"
    q.write_text(json.dumps({"id": "q0", "question": "q", "category": "c"}) + "\n")
    return q


@pytest.mark.parametrize("a,b,axis", [
    ({"l0_slim": SLIM_CUT, "log_query": False}, {"l0_slim": SLIM_CONTENT, "log_query": False}, "l0_slim"),
    ({"l0_slim": SLIM_CUT, "log_query": False}, {"l0_slim": dict(SLIM_CUT, tar_sha256="3" * 64), "log_query": False},
     "l0_slim"),
    ({"log_query": False}, {"log_query": True}, "log_query"),
])
def test_report_and_gate_refuse_to_pool_one_arm_over_different_inputs(tmp_path, capsys, a, b, axis):
    _write_rep(tmp_path / "o" / "rep-1", "both-slim", a)
    _write_rep(tmp_path / "o" / "rep-2", "both-slim", b)
    q = _qfile(tmp_path)
    assert cli.main(["report", "--questions", str(q), "--out", str(tmp_path / "o")]) == 2
    err = capsys.readouterr().err
    assert "arm both-slim pools records whose inputs differ" in err and f"{axis}:" in err, err
    assert cli.main(["gate", "--questions", str(q), "--out", str(tmp_path / "o"), "--baseline",
                     _base(tmp_path, "both-slim", a)]) == 2
    c = capsys.readouterr()
    assert "GATE: COULD NOT VOUCH" in c.out and "gate: refusing — arm both-slim pools" in c.err
    # a client override never pools a difference in what the arm IS
    assert cli.main(["report", "--questions", str(q), "--out", str(tmp_path / "o"), "--pool-clients", "x"]) == 2
    _write_rep(tmp_path / "o" / "rep-2", "both-slim", a)        # the same inputs: pooled
    assert cli.main(["report", "--questions", str(q), "--out", str(tmp_path / "o")]) == 0
    assert cli.main(["gate", "--questions", str(q), "--out", str(tmp_path / "o"), "--baseline",
                     _base(tmp_path, "both-slim", a)]) == 0


def test_two_snapshots_under_one_arm_are_refused(tmp_path, capsys):
    _write_rep(tmp_path / "o" / "rep-1", "l0", {"log_query": False})
    _write_rep(tmp_path / "o" / "rep-2", "l0", {"log_query": False}, snap="ffffffffffffffff")
    assert cli.main(["report", "--questions", str(_qfile(tmp_path)), "--out", str(tmp_path / "o")]) == 2
    assert "snapshot: ea8991f781d18652 vs ffffffffffffffff" in capsys.readouterr().err


def test_a_client_difference_pools_only_with_a_stated_reason_and_the_output_says_so(tmp_path, capsys):
    _write_rep(tmp_path / "o" / "rep-1", "both", {"log_query": False, "cairn_client": CLIENT_A})
    _write_rep(tmp_path / "o" / "rep-2", "both", {"log_query": False, "cairn_client": CLIENT_B})
    q, o = _qfile(tmp_path), str(tmp_path / "o")
    assert cli.main(["report", "--questions", str(q), "--out", o]) == 2
    assert "different cairn clients" in capsys.readouterr().err
    assert cli.main(["report", "--questions", str(q), "--out", o, "--pool-clients", "only `log query` differs"]) == 0
    out = capsys.readouterr().out
    assert "arm both POOLED ACROSS cairn clients" in out and "stated reason: only `log query` differs" in out
    assert "x-cairn-go-015c977@1111111111111111" in out and "cairn-go-03827f8" in out
    ab = {"log_query": False, "cairn_client": CLIENT_A}
    assert cli.main(["gate", "--questions", str(q), "--out", o, "--baseline", _base(tmp_path, "both", ab)]) == 2
    assert "different cairn clients" in capsys.readouterr().err
    assert cli.main(["gate", "--questions", str(q), "--out", o, "--baseline", _base(tmp_path, "both", ab),
                     "--pool-clients", "only `log query` differs"]) == 0
    assert "stated reason" in capsys.readouterr().out


def test_legacy_records_pool_only_as_declared_and_an_unrecorded_client_needs_the_override(tmp_path, capsys):
    """The recorded Phase 3 baseline carries no `inputs` (it predates them); a top-up run records them."""
    _write_rep(tmp_path / "o" / "rep-1", "l2", None)
    _write_rep(tmp_path / "o" / "rep-2", "l2", {"log_query": False, "cairn_client": CLIENT_B})
    q, o = _qfile(tmp_path), str(tmp_path / "o")
    assert cli.main(["report", "--questions", str(q), "--out", o]) == 2
    err = capsys.readouterr().err
    assert "log_query: false vs unrecorded" in err or "log_query: unrecorded vs false" in err, err
    # declared log_query, client left unrecorded: still a client difference -> the override, with its reason
    assert cli.main(["report", "--questions", str(q), "--out", o, "--legacy-inputs", '{"log_query": false}']) == 2
    assert "different cairn clients" in capsys.readouterr().err
    assert cli.main(["report", "--questions", str(q), "--out", o, "--legacy-inputs", '{"log_query": false}',
                     "--pool-clients", "baseline client unrecorded; 015c977..03827f8 changes only `log query`"]) == 0
    out = capsys.readouterr().out
    assert '1 record(s) carry no recorded inputs; pooled with them DECLARED (--legacy-inputs) as {"log_query": false}' in out
    assert "unrecorded vs" in out and "stated reason: baseline client unrecorded" in out
    # declared WITH the client's name: the output names it
    assert cli.main(["report", "--questions", str(q), "--out", o, "--legacy-inputs",
                     '{"log_query": false, "cairn_client": "cairn-go-015c977"}', "--pool-clients", "r"]) == 0
    assert "cairn-go-015c977 vs" in capsys.readouterr().out
    # a declaration that contradicts the recorded runs is still refused
    assert cli.main(["report", "--questions", str(q), "--out", o, "--legacy-inputs", '{"log_query": true}',
                     "--pool-clients", "r"]) == 2
    assert cli.main(["baseline", "--questions", str(q), "--out", o, "--write", str(tmp_path / "b.json")]) == 2


# ------------------------------------------------------------------ round 2: the baseline's inputs, the pinned clients

def test_baseline_records_its_inputs_and_gate_refuses_a_candidate_answered_with_others(tmp_path, capsys):
    q = _qfile(tmp_path)
    for k in (1, 2):
        _write_rep(tmp_path / "base" / f"rep-{k}", "both", {"log_query": True, "cairn_client": CLIENT_A})
    b = tmp_path / "spread.json"
    assert cli.main(["baseline", "--questions", str(q), "--out", str(tmp_path / "base"), "--write", str(b)]) == 0
    assert json.loads(b.read_text())["inputs"] == {
        "both": [{"log_query": True, "cairn_client": CLIENT_A, "snapshot": "ea8991f781d18652"}]}
    capsys.readouterr()
    # a `--no-query` candidate: its own repeats agree, so only the baseline's inputs can refuse it
    for k in (1, 2):
        _write_rep(tmp_path / "cand" / f"rep-{k}", "both", {"log_query": False, "cairn_client": CLIENT_A})
    c = ["gate", "--questions", str(q), "--out", str(tmp_path / "cand"), "--baseline", str(b)]
    assert cli.main(c) == 2
    out = capsys.readouterr()
    assert "GATE: COULD NOT VOUCH" in out.out and "log_query: false vs true" in out.err, out.err
    assert cli.main(c + ["--pool-clients", "r"]) == 2, "a client override never pools what the arm IS"
    for k in (1, 2):      # the same inputs as the baseline: gated
        _write_rep(tmp_path / "cand" / f"rep-{k}", "both", {"log_query": True, "cairn_client": CLIENT_A})
    assert cli.main(c) == 0
    for k in (1, 2):      # only the client differs: pooled with the override, said in the output
        _write_rep(tmp_path / "cand" / f"rep-{k}", "both", {"log_query": True, "cairn_client": CLIENT_B})
    capsys.readouterr()
    assert cli.main(c) == 2 and "different cairn clients" in capsys.readouterr().err
    assert cli.main(c + ["--pool-clients", "known equivalent"]) == 0
    assert "stated reason: known equivalent" in capsys.readouterr().out


def test_a_spread_file_without_inputs_is_never_the_same_as_a_candidate(tmp_path, capsys):
    """An absent field is "unrecorded", never SAME — even beside a candidate that recorded nothing either."""
    q = _qfile(tmp_path)
    old = _base(tmp_path, "both", recorded=False)
    for inputs in ({"log_query": True}, None):
        for k in (1, 2):
            _write_rep(tmp_path / "cand" / f"rep-{k}", "both", inputs)
        assert cli.main(["gate", "--questions", str(q), "--out", str(tmp_path / "cand"), "--baseline", old,
                         "--pool-clients", "r"]) == 2
        assert "spread_inputs: absent from the baseline file" in capsys.readouterr().err


def test_run_pins_the_clients_to_their_resolved_paths_so_a_switch_mid_run_changes_nothing(tmp_path, monkeypatch):
    """`~/.local/bin/cairn` is a symlink every home-manager switch re-points: the shim must exec the bytes the
    record hashed. The L2 reader names its own client as an argv element, so that is pinned and hashed too."""
    def exe(name, says):
        f = tmp_path / name
        f.write_text(f"#!/bin/sh\necho {says}\n")
        f.chmod(0o755)
        return f
    old, new = exe("cairn-go-old", "OLD-CLIENT"), exe("cairn-go-new", "NEW-CLIENT")
    link = tmp_path / "bin-link" / "cairn"
    link.parent.mkdir()
    link.symlink_to(old)
    l2 = exe("query-client", "L2")
    l2_link = tmp_path / "l2-link"
    l2_link.symlink_to(l2)
    clamp = exe("clamp.py", "x")
    seen = {}

    def fake(qs, arms, models, cfg, budget, conc=3):
        b = A.make_shims(tmp_path / "shims", "l0", cfg.tools)
        link.unlink()
        link.symlink_to(new)                          # the switch lands mid-run
        seen.update(tools=cfg.tools, inputs=cfg.arm_inputs, out=_sh(b, "cairn recall --scope s").stdout)
        shutil.rmtree(cfg.scratch_root, ignore_errors=True)
        return []
    monkeypatch.setattr(RU, "run_all", fake)
    assert cli.main(["run", "--questions", str(_qf(tmp_path)), "--out", str(tmp_path / "o"), "--arms", "l0",
                     "--models", "haiku", "--cairn-cmd", str(link), "--repeats", "1",
                     "--cairn-log-cmd", f"{sys.executable} {clamp} --client {l2_link}"]) == 0
    assert seen["tools"].cairn == [str(old)] and "OLD-CLIENT" in seen["out"]
    assert seen["tools"].cairn_log == [str(Path(sys.executable).resolve()), str(clamp), "--client", str(l2)]
    sha = lambda f: hashlib.sha256(f.read_bytes()).hexdigest()[:16]  # noqa: E731
    rec = seen["inputs"]["l0"]
    assert rec["cairn_client"]["argv"] == [f"cairn-go-old@{sha(old)}"]
    assert rec["cairn_log_client"]["argv"][1:] == [f"clamp.py@{sha(clamp)}", "--client", f"query-client@{sha(l2)}"]
