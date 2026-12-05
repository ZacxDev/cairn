"""The answering runtimes: headless `claude -p` and headless opencode, isolated alike.

A MODEL is `<backend>:<model-id>`; `MODELS` names the ones the recorded baselines used, and
`--models` also accepts a literal `claude:<id>` or `opencode:<provider>/<id>`.

`claude -p` isolation (each flag carried over from the harness this was ported from, where
each was measured; `tests/test_memeval_harness.py` pins every one at its REAL call site):
  --setting-sources ""     no user/project/local settings => no hooks, no permission rules
                           but the ones below
  --strict-mcp-config      no MCP servers
  --no-session-persistence the run leaves no session file behind
  --system-prompt          replaces the default prompt: no CLAUDE.md, no env block
  --tools / --allowedTools only Bash, and only the arm's verbs; every other builtin denied
  stdin closed             a piped stdin is APPENDED to the prompt
  cwd = a fresh scratch dir, PATH = the arm's shim dir + system dirs

opencode isolation:
  * HOME and every XDG_* dir point INTO the per-run scratch dir, so opencode reads none of
    the operator's config (instructions, plugins, MCP) and writes its session DB there —
    never into the real data dir, which a raw-log indexer may read.
  * `--standalone`: a private server, not a shared background one with the real config.
  * the scratch config defines ONE agent, `evalarm`: `* * deny`, then `shell` allows for
    exactly the arm's verbs (last match wins). `plugin: []`, no MCP, no instructions.
  * the system prompt is the agent MARKDOWN body — a `prompt` key in the JSON agent block
    was measured to be silently dropped.
  * the provider key travels in the child's env only; it is never written to the scratch dir.
  * stdin closed: `opencode run` APPENDS piped stdin to the message.
  * opencode takes its project dir from `$PWD`, not the process cwd.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import time
from dataclasses import dataclass, field
from pathlib import Path

from . import arms as A

MAX_TURNS = 25
TIMEOUT_S = 600
OC_TIMEOUT_S = 900
SYSTEM_PATH = "/run/current-system/sw/bin:/usr/bin:/bin"

#: Builtins every claude arm denies outright.
DENY = ["Read", "Grep", "Glob", "Write", "Edit", "NotebookEdit", "WebFetch", "WebSearch",
        "Task", "Agent", "Skill"]

MODELS = {
    "haiku": "claude:claude-haiku-4-5-20251001",
    "sonnet": "claude:claude-sonnet-5-5",
    "opus": "claude:claude-opus-5-5",
    "flash": "opencode:openrouter/deepseek/deepseek-v4-flash",
}


@dataclass(frozen=True)
class Model:
    key: str        # the label in run keys and reports
    backend: str    # "claude" | "opencode"
    model_id: str

    @property
    def anthropic(self) -> bool:
        return self.backend == "claude"


def resolve_model(spec: str) -> Model:
    full = MODELS.get(spec, spec)
    backend, sep, mid = full.partition(":")
    if not sep or backend not in ("claude", "opencode") or not mid:
        raise ValueError(f"unknown model {spec!r}: use one of {sorted(MODELS)} or claude:<id> / opencode:<id>")
    key = spec if spec in MODELS else mid.rsplit("/", 1)[-1]
    return Model(key, backend, mid)


@dataclass
class Binaries:
    #: argv PREFIXES, so a test can run a fake through the interpreter running the suite
    claude: list[str] = field(default_factory=lambda: [shutil.which("claude") or "claude"])
    opencode: list[str] = field(default_factory=lambda: [shutil.which("opencode") or "opencode"])
    #: opencode's credential file; the provider key is read from it at run time
    opencode_auth: Path = Path("~/.local/share/opencode/auth.json").expanduser()


# --------------------------------------------------------------------------- claude -p

def allowed_tools(arm: str, log_query: bool = True) -> list[str]:
    return [f"Bash({p}:*)" for p in A.command_prefixes(arm, log_query)]


def claude_argv(binary: list[str], arm: str, model_id: str, question: str, system_prompt: str,
                max_turns: int = MAX_TURNS, log_query: bool = True) -> list[str]:
    argv = [*binary, "-p", question,
            "--model", model_id,
            "--setting-sources", "",
            "--strict-mcp-config",
            "--no-session-persistence",
            "--system-prompt", system_prompt,
            "--output-format", "stream-json", "--verbose",
            "--max-turns", str(max_turns),
            "--disallowedTools", *DENY]
    if arm == "none":
        argv += ["--tools", ""]
    else:
        argv += ["--tools", "Bash", "--allowedTools", *allowed_tools(arm, log_query)]
    return argv


def claude_env(bin_dir: Path, extra: dict[str, str]) -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if not k.startswith(("CLAUDE_CODE_", "CLAUDECODE"))}
    env.update(extra)
    env["PATH"] = f"{bin_dir}:{SYSTEM_PATH}"
    return env


def parse_stream(lines: list[str]) -> dict:
    tools, result = [], {}
    for line in lines:
        try:
            d = json.loads(line)
        except ValueError:
            continue
        if d.get("type") == "assistant":
            for b in (d.get("message") or {}).get("content") or []:
                if b.get("type") == "tool_use":
                    tools.append({"name": b.get("name"), "input": b.get("input")})
        elif d.get("type") == "user":
            for b in (d.get("message") or {}).get("content") or []:
                if isinstance(b, dict) and b.get("type") == "tool_result" and tools:
                    c = b.get("content")
                    txt = c if isinstance(c, str) else json.dumps(c)
                    tools[-1].setdefault("result_head", (txt or "")[:300])
                    tools[-1]["is_error"] = bool(b.get("is_error"))
        elif d.get("type") == "result":
            result = d
    # No result event (killed at the timeout) -> cost UNKNOWN (None), never 0: a timed-out
    # run still spent money, and 0 would let the budget under-count it.
    return {"tools": tools, "result": result.get("result"),
            "cost": (result.get("total_cost_usd") or 0.0) if result else None,
            "turns": result.get("num_turns"), "duration_ms": result.get("duration_ms"),
            "is_error": result.get("is_error"), "subtype": result.get("subtype")}


def run_claude(bins: Binaries, model: Model, arm: str, question: str, system_prompt: str,
               cwd: Path, bin_dir: Path, extra_env: dict[str, str],
               max_turns: int = MAX_TURNS, log_query: bool = True) -> tuple[dict, list[str]]:
    t0 = time.time()
    try:
        p = subprocess.run(claude_argv(bins.claude, arm, model.model_id, question, system_prompt, max_turns,
                                       log_query),
                           cwd=cwd, env=claude_env(bin_dir, extra_env), stdin=subprocess.DEVNULL,
                           capture_output=True, text=True, timeout=TIMEOUT_S)
        lines, rc, err = p.stdout.splitlines(), p.returncode, p.stderr[-2000:]
    except subprocess.TimeoutExpired as e:
        out = e.stdout
        lines = (out.decode(errors="replace") if isinstance(out, bytes) else (out or "")).splitlines()
        rc, err = -1, "timeout"
    return {"rc": rc, "wall_s": round(time.time() - t0, 1), "stderr_tail": err, **parse_stream(lines)}, lines


# --------------------------------------------------------------------------- opencode

def shell_allow(arm: str, log_query: bool = True) -> list[str]:
    return [f"{p}*" for p in A.command_prefixes(arm, log_query)]


def opencode_config(arm: str, model_id: str, max_steps: int, log_query: bool = True) -> dict:
    perms = [{"action": "*", "resource": "*", "effect": "deny"}]
    perms += [{"action": "shell", "resource": r, "effect": "allow"} for r in shell_allow(arm, log_query)]
    return {
        "$schema": "https://opencode.ai/config.json",
        "model": model_id,
        "small_model": model_id,
        "update": "disable",
        "share": "disabled",
        "plugin": [],
        "mcp": {},
        "instructions": [],
        "permissions": [{"action": "*", "resource": "*", "effect": "deny"}],
        "agents": {
            "evalarm": {
                "description": "memory-eval answering arm",
                "mode": "primary",
                "model": model_id,
                "steps": max_steps,
                "permissions": perms,
            },
        },
    }


def provider_key(auth: Path, model_id: str) -> tuple[str, str]:
    """`(ENV_NAME, key)` for the model's provider, read from opencode's auth file."""
    provider = model_id.split("/", 1)[0]
    key = json.loads(Path(auth).read_text())[provider]["key"]
    return f"{provider.upper().replace('-', '_')}_API_KEY", key


def opencode_sandbox(base: Path, arm: str, model_id: str, system_prompt: str, max_steps: int,
                     bin_dir: Path, auth: Path, extra_env: dict[str, str], log_query: bool = True) -> dict:
    """Create base/{home,cwd}; return the child env."""
    home = base / "home"
    cfg = home / ".config" / "opencode"
    (cfg / "agent").mkdir(parents=True, exist_ok=True)
    (base / "cwd").mkdir(parents=True, exist_ok=True)
    os.chmod(base, 0o700)
    (cfg / "opencode.json").write_text(json.dumps(opencode_config(arm, model_id, max_steps, log_query), indent=1))
    (cfg / "agent" / "evalarm.md").write_text(
        "---\ndescription: memory-eval answering arm\nmode: primary\n---\n" + system_prompt + "\n")
    key_env, key = provider_key(auth, model_id)
    env = dict(extra_env)
    env.update({
        "HOME": str(home),
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_DATA_HOME": str(home / ".local" / "share"),
        "XDG_STATE_HOME": str(home / ".local" / "state"),
        "XDG_CACHE_HOME": str(home / ".cache"),
        "PATH": f"{bin_dir}:{SYSTEM_PATH}",
        key_env: key,
        "TERM": "dumb",
        "PWD": str(base / "cwd"),
    })
    return env


def parse_events(lines: list[str]) -> dict:
    """`opencode --format json` emits one JSON event per line: tool calls, the final text,
    token counts and cost (as opencode reports them)."""
    tools, texts, cost, steps = [], [], 0.0, 0
    tokens = {"input": 0, "output": 0, "reasoning": 0, "cache_read": 0}
    for line in lines:
        try:
            d = json.loads(line)
        except ValueError:
            continue
        t = d.get("type")
        part = d.get("part") or {}
        if t == "tool_use" or part.get("type") == "tool":
            st = part.get("state") or {}
            out = st.get("output")
            if out is None and isinstance(st.get("content"), list):
                out = "\n".join(c.get("text", "") for c in st["content"] if isinstance(c, dict))
            tools.append({"name": part.get("tool") or part.get("name"), "input": st.get("input"),
                          "result_head": (out or str(st.get("error") or ""))[:300],
                          "is_error": st.get("status") == "error"})
        elif t == "text" or part.get("type") == "text":
            if part.get("text"):
                texts.append(part["text"])
        if t in ("step_finish", "step-finish") or part.get("type") == "step-finish":
            steps += 1
            cost += float(part.get("cost") or 0.0)
            tk = part.get("tokens") or {}
            for k in ("input", "output", "reasoning"):
                tokens[k] += int(tk.get(k) or 0)
            tokens["cache_read"] += int(((tk.get("cache") or {}).get("read")) or 0)
    return {"tools": tools, "result": texts[-1] if texts else None, "cost": cost,
            "turns": steps, "tokens": tokens}


class ThirdPartyRefused(A.Refused):
    pass


def run_opencode(bins: Binaries, model: Model, arm: str, question: str, system_prompt: str,
                 base: Path, bin_dir: Path, extra_env: dict[str, str], allow_third_party_raw_log: bool,
                 max_steps: int = MAX_TURNS, log_query: bool = True) -> tuple[dict, list[str]]:
    # The second wall behind the runner's refusal: THIS function is the third-party path.
    if arm in A.RAW_LOG_ARMS and not allow_third_party_raw_log:
        raise ThirdPartyRefused(f"arm {arm!r} would send unredacted transcript text to {model.model_id}; "
                                "pass --allow-third-party-raw-log")
    env = opencode_sandbox(base, arm, model.model_id, system_prompt, max_steps, bin_dir,
                           bins.opencode_auth, extra_env, log_query)
    argv = [*bins.opencode, "run", "--standalone", "--format", "json", "--agent", "evalarm",
            "--model", model.model_id, "--title", "memory-eval", question]
    t0 = time.time()
    try:
        p = subprocess.run(argv, cwd=base / "cwd", env=env, stdin=subprocess.DEVNULL,
                           capture_output=True, text=True, timeout=OC_TIMEOUT_S)
        lines, rc, err = p.stdout.splitlines(), p.returncode, p.stderr[-2000:]
    except subprocess.TimeoutExpired as e:
        out = e.stdout
        lines = (out.decode(errors="replace") if isinstance(out, bytes) else (out or "")).splitlines()
        rc, err = -1, "timeout"
    rec = parse_events(lines)
    if rc == -1:
        rec["cost"] = None      # killed mid-run: the per-step sum is a lower bound, not the cost
    rec.update({"rc": rc, "wall_s": round(time.time() - t0, 1), "stderr_tail": err,
                "scratch_db_exists": (base / "home" / ".local" / "share" / "opencode").exists()})
    return rec, lines
