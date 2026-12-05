"""The arms: what each one may run, what its system prompt says, and the shims that enforce it.

An ARM is a set of memory tools handed to the answering model:

  l0      the curated store: `cairn recall | search | ls-entries`, read offline (`--no-sync`)
  l2      the raw event log through cairn: its `log` verbs (list | search | read | query)
  both    l0 + l2
  memlog  an EXTERNAL raw-log reader (`memlog list | search | read | query`), kept as the
          baseline the l2 arm is compared against; not part of cairn
  none    no tools at all — the negative control, which must score 0

The Phase 3a ablation arms (design `claudedocs/plan-cairn-v1-phase3-slim-curated.md` §6.3):

  both-slim        `both`, with the curated verbs reading the SLIM L0 (`kinds.py`: the frozen snapshot's cache
                   with every `other` bullet removed) instead of the full one
  both-slim+route  `both-slim`, plus §5.2's routing table in the tool text and §5.3's citation pointers and
                   explicit miss message, simulated on the curated verbs' output by `route.py`
  l2+handoff       the raw log plus `handoff list | search | read` over the handoff documents frozen at the
                   cutoff (`handoffs.py`) — Option C

`log query` can be withdrawn from every arm that has the log verbs (`ToolCommands.log_query = False`, `run
--no-query`): a frozen snapshot cannot serve it, and the tool text then matches the recorded baselines' exactly.

🔴 EACH ARM IS WALLED TWICE, AND THE TWO WALLS ARE INDEPENDENT. The model runtime's own
permission list (`allowed_tools` for `claude -p`, `shell_allow` for opencode) is the first;
the second is a PER-ARM shim directory on `PATH` whose wrappers refuse any verb outside the
arm's table. A runtime that mis-parsed its allowlist would still meet the shim, and an arm
whose directory has no `memlog` wrapper cannot reach one by name. (The harness this was
ported from used ONE shim directory for every arm; once `cairn` serves two arms with
different verbs, a shared directory would let the l0 arm's `cairn` reach its `log` verbs.)

🔴 THIRD-PARTY GUARD. The raw-log arms (`l2`, `both`, `memlog`) put UNREDACTED transcript
text in front of the model. On a non-Anthropic model that text leaves for a third party, so
`third_party_refusal` refuses the combination unless the caller opts in explicitly.
"""
from __future__ import annotations

import os
import shlex
import shutil
from dataclasses import dataclass, field
from pathlib import Path

ARMS = ("l0", "l2", "both", "memlog", "none", "both-slim", "both-slim+route", "l2+handoff")

#: arm -> {tool: verbs}. `log` is the l2 surface, reached as cairn's `log <verb>`.
L0_VERBS = ("recall", "search", "ls-entries")
LOG_VERBS = ("list", "search", "read", "query")
MEMLOG_VERBS = ("list", "search", "read", "query")
HANDOFF_VERBS = ("list", "search", "read")

#: The arms that show the model raw transcript text (handoff documents are the same class: they quote real work).
RAW_LOG_ARMS = frozenset({"l2", "both", "memlog", "both-slim", "both-slim+route", "l2+handoff"})
#: The arms whose curated verbs read the SLIM L0, never the full one.
SLIM_ARMS = frozenset({"both-slim", "both-slim+route"})
#: The arms whose curated output goes through `route.py` and whose tool text carries the routing table.
ROUTE_ARMS = frozenset({"both-slim+route"})
#: The arms with the `handoff` reader.
HANDOFF_ARMS = frozenset({"l2+handoff"})

_L0 = tuple(("cairn", v) for v in L0_VERBS)
_LOG = tuple(("cairn", "log", v) for v in LOG_VERBS)

#: Every command an arm may run, as `(tool, verb-words)` — the ONE table both walls read (via `arm_commands`).
ARM_COMMANDS: dict[str, tuple[tuple[str, ...], ...]] = {
    "l0": _L0,
    "l2": _LOG,
    "both": _L0 + _LOG,
    "memlog": tuple(("memlog", v) for v in MEMLOG_VERBS),
    "none": (),
    "both-slim": _L0 + _LOG,
    "both-slim+route": _L0 + _LOG,
    "l2+handoff": _LOG + tuple(("handoff", v) for v in HANDOFF_VERBS),
}
#: The arms that reach the served L2 (and so need its client config and, on a snapshot, a live server).
LOG_ARMS = frozenset(a for a, cs in ARM_COMMANDS.items() if any(c[:2] == ("cairn", "log") for c in cs))
_QUERY = ("cairn", "log", "query")


def arm_commands(arm: str, log_query: bool = True) -> tuple[tuple[str, ...], ...]:
    """The arm's commands; with `log_query=False`, without `cairn log query` — on EVERY wall at once, since the
    shim, the claude allowlist and the opencode permissions all read this one function."""
    return tuple(c for c in ARM_COMMANDS[arm] if log_query or c != _QUERY)

#: Output cap on every wrapped command, in bytes (the ported harness's value).
OUTPUT_CAP = 12000

# --------------------------------------------------------------------------- prompts

DEFAULT_PREAMBLE = (
    "You answer questions about past engineering work: earlier agent sessions and the notes "
    "they left. The answer to each question is somewhere in that past work history.\n\n")
DEFAULT_SCOPE_HINT = "Scopes are repo or subsystem names."

L0_TOOL = (
    "You can run one reader in a shell: `cairn`, a curated memory store of notes that past "
    "sessions wrote. Verbs: `cairn ls-entries [--scope S]` lists entries; `cairn recall --scope S` "
    "prints one scope's digest; `cairn search [--scope S | --all-scopes] QUERY` searches the notes. "
    "{scope_hint}\n")
#: The log tool text up to the `read` verb. Followed by "; " + `LOG_QUERY_TOOL` (with `query`) or by ".\n"
#: (without): the no-query text is byte-identical to what the recorded Phase 3 baseline was measured with.
LOG_TOOL_HEAD = (
    "You can run one reader in a shell: \"cairn log\", the raw log of every event of every past "
    "session. Verbs: \"cairn log list [--since DATE] [--until DATE] [--cwd PREFIX] [--limit N]\" lists "
    "sessions; \"cairn log search QUERY [--since DATE] [--until DATE] [--cwd PREFIX] [--session ID] "
    "[--limit N]\" is a full-text search whose hits read `<session> #<seq>  <ts>  <role>/<kind>  "
    "cwd=<cwd>` followed by a snippet; \"cairn log read SESSION --from SEQ [--to SEQ]\" or "
    "\"cairn log read SESSION --around SEQ [--context N]\" prints the verbatim events")
LOG_QUERY_TOOL = (
    "\"cairn log query "
    "\\\"SELECT ...\\\" [--limit N]\" runs ONE read-only SELECT (default 100 rows, at most 1000; a 5 s "
    "statement timeout, so filter by time or session before scanning text) over two views of your own "
    "sessions: log_sessions(session, host, runtime, cwd, first_prompt, first_at, last_at) and "
    "log_units(session, stream, seq, unit, at, class, tool_name, call_id, text, text_bytes, tsv_en), where "
    "class is one of human-text, assistant-text, agent-prompt, tool-call, tool-result, stream is \"main\" or "
    "a subagent's, seq is the number \"cairn log read\" takes, and tsv_en is a tsvector for "
    "tsv_en @@ websearch_to_tsquery('english', ...). query is NOT scoped to a repo: log_units has no cwd, so to "
    "narrow to a repo join log_sessions on session and filter on its cwd.\n")
LOG_TOOL = LOG_TOOL_HEAD + "; " + LOG_QUERY_TOOL


def log_tool(log_query: bool = True) -> str:
    return LOG_TOOL if log_query else LOG_TOOL_HEAD + ".\n"


#: §5.2's routing table, as tool text (`both-slim+route`). Its two rows about memos and resuming a thread name
#: tools no arm has, so they are left out; the rest is the table, worded for the verbs the arm can run.
ROUTE_TOOL = (
    "Which reader to use first:\n"
    "- \"where is X / how does X work / what did we decide / why\": `cairn recall` or `cairn search` (the curated "
    "store); if it has nothing, `cairn log search`.\n"
    "- \"what happened / when / what was measured / exact values / what is the latest\": `cairn log search` or "
    "`cairn log list`; then the curated store for the surrounding decision.\n"
    "- a curated note matches but the question asks for exact specifics: follow the note's citation — run the "
    "`cairn log read <session> --from 1` printed beside it.\n"
    "- the curated store has nothing on the topic: go straight to `cairn log`; do not keep searching the "
    "curated store.\n")
HANDOFF_TOOL = (
    "You can also run `handoff`, the handoff documents past sessions wrote at the end of their work (markdown, "
    "per repo, as of the corpus cutoff). Verbs: `handoff list [--repo R]` lists them as `<repo>/<file>`; "
    "`handoff search QUERY [--repo R] [--limit N]` prints the lines holding the most query words, as "
    "`<repo>/<file>:<line>  <text>`; `handoff read <repo>/<file> [--from LINE] [--to LINE]` prints a document "
    "with line numbers.\n")
MEMLOG_TOOL = (
    "You can run one reader in a shell: `memlog`, a raw log of every event of every past session. "
    "Verbs: `memlog list [--since DATE] [--until DATE] [--cwd TEXT] [--prompt TEXT]` lists sessions; "
    "`memlog search QUERY [--since DATE] [--until DATE] [--cwd TEXT]` is a full-text search (SQLite "
    "FTS5 syntax) returning session id and event seq; `memlog read SESSION --around SEQ` prints the "
    "verbatim events around a hit; `memlog query \"SELECT ...\"` runs read-only SQL over "
    "sessions(session_id, parent_session, cwd, git_branch, first_ts, last_ts, first_prompt, "
    "n_events) and events(session_id, seq, ts, cwd, role, kind, tool_name, tool_input, "
    "tool_output, text).\n")
TOOL_RULES = ("Each command's output is bounded. Pipes, redirection and other commands are not "
              "available.\n\n")
NO_TOOL = "You have no tools. Answer from what you already know.\n\n"
ASK = ("Answer concisely: one to three sentences with the specific numbers, names or causes asked "
       "for. If you cannot find the answer, reply exactly: unknown")


@dataclass(frozen=True)
class PromptProfile:
    """The two corpus-specific sentences. The defaults are generic; a PRIVATE profile (a JSON
    file beside the private question set, never in this repo) restores the exact wording a
    recorded baseline was measured with, so a reproduction asks the same question."""
    preamble: str = DEFAULT_PREAMBLE
    scope_hint: str = DEFAULT_SCOPE_HINT

    @classmethod
    def load(cls, path: Path | None) -> "PromptProfile":
        if path is None:
            return cls()
        import json
        d = json.loads(Path(path).read_text())
        unknown = set(d) - {"preamble", "scope_hint"}
        if unknown:
            raise ValueError(f"prompt profile {path}: unknown keys {sorted(unknown)}")
        return cls(**d)


def system_prompt(arm: str, profile: PromptProfile = PromptProfile(), log_query: bool = True) -> str:
    if arm == "none":
        return profile.preamble + NO_TOOL + ASK
    l0 = L0_TOOL.format(scope_hint=profile.scope_hint)
    log = log_tool(log_query)
    tools = {"l0": l0, "l2": log, "both": l0 + "\n" + log, "memlog": MEMLOG_TOOL,
             # `both-slim` reads a different store through the SAME surface: its text is `both`'s, on purpose
             "both-slim": l0 + "\n" + log,
             "both-slim+route": l0 + "\n" + log + "\n" + ROUTE_TOOL,
             "l2+handoff": log + "\n" + HANDOFF_TOOL}[arm]
    return profile.preamble + tools + TOOL_RULES + ASK


def command_prefixes(arm: str, log_query: bool = True) -> list[str]:
    return [" ".join(c) for c in arm_commands(arm, log_query)]


class Refused(Exception):
    """The harness declined to start: a guard, not a crash. Its own type, so a caller can
    never mistake an OS `PermissionError` from a run for a refusal (or the other way round)."""


def third_party_refusal(non_anthropic_models: list[str], arms: list[str], allowed: bool) -> str | None:
    bad_a = [a for a in arms if a in RAW_LOG_ARMS]
    if non_anthropic_models and bad_a and not allowed:
        return (f"refusing: model(s) {non_anthropic_models} are not Anthropic, and arm(s) {bad_a} send "
                "UNREDACTED transcript text to that third party. Pass --allow-third-party-raw-log to "
                "accept that exposure, or drop those arms/models.")
    return None


# --------------------------------------------------------------------------- shims

@dataclass
class ToolCommands:
    """How each wrapped tool is actually invoked. Each is an argv PREFIX (absolute paths:
    the agent's `PATH` holds only the shim dir and system dirs).

    `clean_env` runs the wrapped tool under `env -i` with exactly `env` — the hermetic form
    the synthetic world uses, so a developer's own `CAIRN_*` variables can never make the
    test world read a real store. Off (the default), the tool inherits the agent's
    environment with `env` applied on top, minus the two session-id variables that would
    make a cairn client append the eval's reads to the operator's read ledger.
    """
    cairn: list[str] = field(default_factory=list)
    cairn_log: list[str] | None = None   # None: the same binary as `cairn`, as `<cairn> log <verb>`
    memlog: list[str] = field(default_factory=list)
    env: dict[str, str] = field(default_factory=dict)
    clean_env: bool = False
    #: run the wrapped tool from this directory instead of the agent's scratch cwd
    cwd: str | None = None
    #: a FROZEN home (snapshot.l0_copy): the curated verbs run with `HOME` and `CAIRN_CONFIG` pointed
    #: into it, so EVERY instance's cache root (`~/.cache/subsystem-store[-<alias>]`) and the routing
    #: table are the pinned copies and never the host's live ones
    l0_home: str | None = None
    #: applied on top of `env` for the `log` verbs ONLY (the frozen L2 server's client config):
    #: the curated verbs never see the L2 credential
    log_env: dict[str, str] = field(default_factory=dict)
    #: the SLIM frozen home (kinds.slim_copy) the `both-slim*` arms' curated verbs read INSTEAD of `l0_home`.
    #: Unset, those arms refuse to build: they must never fall back to the full or the live cache.
    l0_slim_home: str | None = None
    #: argv of the `both-slim+route` output filter (`route.py --sessions FILE`); unset, that arm refuses
    route: list[str] | None = None
    #: argv prefix of the `handoff` reader (`handoffs.py --corpus DIR`)
    handoff: list[str] = field(default_factory=list)
    #: False withdraws `cairn log query` from every wall and from the tool text (`run --no-query`)
    log_query: bool = True


#: The default instance's config file inside a home; its `instances/` and `routes.json` sit beside it.
L0_CONFIG = ".config/subsystem-store/env"

#: Never handed to a wrapped tool: with a session id in its environment a cairn client
#: appends what it read to that session's read ledger.
SESSION_ENV = ("CLAUDE_CODE_SESSION_ID", "OPENCODE_SESSION_ID")


def _env_prefix(tc: ToolCommands, extra: dict[str, str] | None = None) -> str:
    parts = ["env"]
    if tc.clean_env:
        parts.append("-i")
    else:
        for n in SESSION_ENV:
            parts += ["-u", n]
    parts += [f"{k}={v}" for k, v in sorted({**tc.env, **(extra or {})}.items())]
    cd = f"cd {shlex.quote(tc.cwd)} && " if tc.cwd else ""
    return cd + " ".join(shlex.quote(p) for p in parts)


def _shim(name: str, verbs_case: str, refusal: str, invoke: str) -> str:
    return (
        "#!/usr/bin/env bash\n"
        f"# memeval shim for `{name}`: only the arm's verbs, output capped at {OUTPUT_CAP} bytes.\n"
        f"case \"$*\" in {verbs_case}) ;; *) echo {shlex.quote(refusal)} >&2; exit 2;; esac\n"
        f"{invoke} 2>&1 | head -c {OUTPUT_CAP}\n")


def _case_patterns(words: list[tuple[str, ...]]) -> str:
    # `case "$*"` sees the arguments joined by spaces; each pattern is the verb words
    # either alone or followed by a space and anything.
    pats = []
    for w in words:
        s = " ".join(w)
        pats += [shlex.quote(s), shlex.quote(s + " ") + "*"]
    return "|".join(pats)


def _env_shebang(exe: Path) -> str | None:
    """The interpreter NAME of a `#!/usr/bin/env NAME` script, else None."""
    try:
        with open(exe, "rb") as f:
            first = f.readline(256)
    except OSError:
        return None
    parts = first[2:].decode(errors="replace").split() if first.startswith(b"#!") else []
    if len(parts) >= 2 and Path(parts[0]).name == "env":
        rest = [x for x in parts[1:] if not x.startswith("-")]
        return rest[0] if rest else None
    return None


def check_tools(arm_list: list[str], tc: ToolCommands, shim_root: Path, agent_path: str | None = None) -> None:
    """Refuse (`Refused`) unless every tool the requested arms wrap resolves to an ABSOLUTE,
    executable file OUTSIDE `shim_root`.

    🔴 A BARE NAME IS A FORK BOMB HERE. The shim for `memlog` is itself named `memlog` and sits
    first on the agent's `PATH`, so a wrapped command spelled `memlog` (the old fallback when the
    reader was not installed) resolved back to the shim, which called itself without end — and the
    orphans outlived the run's timeout. Checked before any shim is written or process started."""
    need: list[tuple[str, list[str]]] = []
    for arm in arm_list:
        tools = {c[0] if c[0] != "cairn" or len(c) < 2 or c[1] != "log" else "cairn log" for c in ARM_COMMANDS[arm]}
        if "cairn" in tools:
            need.append(("cairn", tc.cairn))
        if "cairn log" in tools:
            need.append(("cairn log", tc.cairn_log if tc.cairn_log is not None else tc.cairn))
        if "memlog" in tools:
            need.append(("memlog", tc.memlog))
        if "handoff" in tools:
            need.append(("handoff", tc.handoff))
        if arm in ROUTE_ARMS:
            need.append(("route filter", tc.route or []))
        if arm in SLIM_ARMS and not (tc.l0_slim_home and Path(tc.l0_slim_home).is_dir()):
            raise Refused(f"refusing: arm {arm} reads the SLIM L0, and none is configured ({tc.l0_slim_home!r}) — "
                          "it must never fall back to the full or the live curated cache")
    root = Path(shim_root).resolve()
    for name, argv in need:
        exe = argv[0] if argv else ""
        if not exe or not Path(exe).is_absolute():
            raise Refused(f"refusing: the `{name}` tool is {exe or 'unset'!r}, not an absolute path — "
                          "it would resolve through the shim dir to the shim itself. Pass its full path.")
        real = Path(exe).resolve()
        if not real.is_file() or not os.access(real, os.X_OK):
            raise Refused(f"refusing: the `{name}` tool {exe!r} is not an executable file")
        if real == root or root in real.parents:
            raise Refused(f"refusing: the `{name}` tool {exe!r} is inside the shim dir {root}")
        # 🔴 A `#!/usr/bin/env NAME` SCRIPT RESOLVES NAME ON THE AGENT'S PATH (shim dir + system
        # dirs), NOT THIS SHELL'S. Measured: a reader script whose interpreter was not there failed
        # EVERY call with "env: 'python3': No such file or directory" — and the runs still recorded
        # rc 0, because the model answered anyway. Pass the interpreter's absolute path first.
        interp = _env_shebang(real) if agent_path is not None else None
        if interp and not shutil.which(interp, path=agent_path):
            raise Refused(f"refusing: the `{name}` tool {exe!r} runs `#!/usr/bin/env {interp}`, and `{interp}` is "
                          f"not on the agent's PATH ({agent_path}) — prefix the interpreter's absolute path")


def make_shims(bin_dir: Path, arm: str, tc: ToolCommands) -> Path:
    """Write `bin_dir` holding a wrapper for each tool the arm may run, and nothing else."""
    bin_dir.mkdir(parents=True, exist_ok=True)
    by_tool: dict[str, list[tuple[str, ...]]] = {}
    for cmd in arm_commands(arm, tc.log_query):
        by_tool.setdefault(cmd[0], []).append(cmd[1:])
    envp = _env_prefix(tc)
    if arm in SLIM_ARMS and not tc.l0_slim_home:
        raise Refused(f"refusing: arm {arm} has no slim L0 home")
    if arm in ROUTE_ARMS and not tc.route:
        raise Refused(f"refusing: arm {arm} has no route filter")
    home = tc.l0_slim_home if arm in SLIM_ARMS else tc.l0_home
    # the curated output's filter, run BEFORE the cap: a real §5.3 pointer would also spend output bytes
    route = f" | {shlex.join(tc.route)}" if arm in ROUTE_ARMS else ""
    for tool, verbs in by_tool.items():
        allowed = ", ".join(" ".join(v) for v in verbs)
        refusal = f"{tool}: only {allowed} are available"
        if tool in ("memlog", "handoff"):
            invoke = f"{envp} {shlex.join(tc.memlog if tool == 'memlog' else tc.handoff)} \"$@\""
        else:
            l0 = [v for v in verbs if v[0] != "log"]
            log = [v for v in verbs if v[0] == "log"]
            branches = []
            if log:
                # `$1` is `log`; the l2 binary is handed `log <verb> …` unchanged.
                log_cmd = tc.cairn_log if tc.cairn_log is not None else tc.cairn
                branches.append(f"  log) {_env_prefix(tc, tc.log_env)} {shlex.join(log_cmd)} \"$@\" 2>&1 "
                                f"| head -c {OUTPUT_CAP};;")
            if l0:
                # the curated reads stay OFFLINE: `--no-sync` is forced after the verb. With a frozen
                # snapshot, `HOME` and `CAIRN_CONFIG` point into its copy. NOT `--cache`: it is a
                # pre-verb option, and the client refuses it for `search --all-scopes` on a
                # multi-instance host (one directory cannot hold two instances' caches) — measured.
                # A model cannot re-point it: the wall above admits only `<verb> …`, so nothing can
                # precede the verb, and the client refuses `--cache` after one (measured on
                # search, recall and ls-entries).
                l0env = _env_prefix(tc, {"HOME": home, "CAIRN_CONFIG": f"{home}/{L0_CONFIG}"} if home else None)
                branches.append(f"  *) v=\"$1\"; shift; {l0env} {shlex.join(tc.cairn)} \"$v\" --no-sync \"$@\" "
                                f"2>&1{route} | head -c {OUTPUT_CAP};;")
            invoke = "case \"$1\" in\n" + "\n".join(branches) + "\nesac"
            text = (
                "#!/usr/bin/env bash\n"
                f"# memeval shim for `cairn` (arm {arm}): only {allowed}; output capped at {OUTPUT_CAP} bytes.\n"
                f"case \"$*\" in {_case_patterns(verbs)}) ;; *) echo {shlex.quote(refusal)} >&2; exit 2;; esac\n"
                f"{invoke}\n")
            (bin_dir / tool).write_text(text)
            continue
        (bin_dir / tool).write_text(_shim(tool, _case_patterns(verbs), refusal, invoke))
    for f in bin_dir.iterdir():
        f.chmod(0o755)
    return bin_dir
