#!/usr/bin/env python3
"""A FAKE `opencode run` for the synthetic gate: same argv, same JSON events, no model.

Reads the agent's permissions from the SANDBOXED config the harness wrote
(`$XDG_CONFIG_HOME/opencode/opencode.json`) and applies them the way opencode was MEASURED
to — the LAST matching rule wins, per sub-command of a chain (see `decide`).

It REFUSES (exit 3) a run that is not isolated the way the harness promises: no
`--standalone`, a config dir outside `$HOME`, no agent markdown, or no provider key in env.
"""
from __future__ import annotations

import fnmatch
import json
import os
import re
import shlex
import sys
from pathlib import Path

import fake_agent


OPS = {";", "&&", "||", "|", "&", "|&"}


def _rule(perms: list[dict], cmd: str) -> bool:
    allowed = False
    for p in perms:   # the LAST matching rule wins
        if p.get("action") in ("*", "shell") and fnmatch.fnmatchcase(cmd, p.get("resource", "")):
            allowed = p.get("effect") == "allow"
    return allowed


def decide(perms: list[dict], cmd: str) -> bool:
    """Modelled on opencode's MEASURED behaviour (a probe with the harness's own config): it
    evaluates each sub-command of a chain separately — `<allowed>; <other>`, `&&`, a real `|`
    and `$(…)` were all denied, while a QUOTED `|` and a `2>&1` were allowed. So: split on
    unquoted operators, require every segment allowed, deny any command substitution."""
    if "$(" in cmd.replace("'$(", "") or "`" in cmd:
        return False
    # fd redirections are not sub-commands (`2>&1` would otherwise tokenize as an `&`)
    cmd = re.sub(r"\s\d*>&\d+|\s\d*>\s*/dev/null", "", cmd)
    # ⚠ NOT modelled: the recorded round also shows a `cd <own scratch dir> && cairn …` let
    # through; this fake denies a `cd` segment, the conservative direction.
    lx = shlex.shlex(cmd, posix=True, punctuation_chars=";&|")
    lx.whitespace_split = True
    segs: list[list[str]] = [[]]
    for t in lx:
        if t in OPS:
            segs.append([])
        else:
            segs[-1].append(t)
    return all(s and _rule(perms, " ".join(s)) for s in segs)


def main() -> int:
    argv = sys.argv[1:]
    cfg_home = Path(os.environ.get("XDG_CONFIG_HOME", "/nonexistent"))
    problems = []
    if argv[:1] != ["run"] or "--standalone" not in argv:
        problems.append("not `run --standalone`")
    if not str(cfg_home).startswith(os.environ.get("HOME", "/nonexistent") + "/"):
        problems.append("config dir is not inside the sandbox HOME")
    cfg_file = cfg_home / "opencode" / "opencode.json"
    if not cfg_file.is_file() or not (cfg_home / "opencode" / "agent" / "evalarm.md").is_file():
        problems.append("no sandbox config / agent markdown")
    if not any(k.endswith("_API_KEY") and v for k, v in os.environ.items()):
        problems.append("no provider key in env")
    if problems:
        print("fake opencode: " + "; ".join(problems), file=sys.stderr)
        return 3
    perms = json.loads(cfg_file.read_text())["agents"]["evalarm"]["permissions"]
    question = argv[-1]
    q, cmds, rules = fake_agent.plan(question)
    outputs, steps = [], 0
    for cmd in cmds:
        if decide(perms, cmd):
            out, err = fake_agent.run(cmd, dict(os.environ), os.environ.get("PWD", os.getcwd()))
            state = {"status": "error" if err else "completed", "input": {"command": cmd}, "output": out}
            if not err:
                outputs.append(out)
        else:
            state = {"status": "error", "input": {"command": cmd}, "error": "Permission denied: shell"}
        print(json.dumps({"type": "tool_use", "part": {"type": "tool", "tool": "shell", "state": state}}))
        steps += 1
        print(json.dumps({"type": "step_finish", "part": {"type": "step-finish", "cost": 0.0002,
                                                          "tokens": {"input": 100, "output": 10}}}))
    print(json.dumps({"type": "text", "part": {"type": "text", "text": fake_agent.answer(q, rules, outputs)}}))
    print(json.dumps({"type": "step_finish", "part": {"type": "step-finish", "cost": 0.0002,
                                                      "tokens": {"input": 100, "output": 10}}}))
    return 0


if __name__ == "__main__":
    sys.exit(main())
