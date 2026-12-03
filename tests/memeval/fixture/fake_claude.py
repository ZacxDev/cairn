#!/usr/bin/env python3
"""A FAKE `claude -p` for the synthetic gate: same argv, same stream-json, no model.

Agent mode (`--output-format stream-json`): runs the scripted agent's commands as Bash
tool calls, each permitted only if it matches an `--allowedTools` entry `Bash(<prefix>:*)`
and carries no shell metacharacter — the same refusal shape the real runtime applies in
`-p` mode — and only if `--tools` enabled Bash at all.
Judge mode (`--output-format json`): grades by exact match (`fake_agent.judge`).

It REFUSES (exit 3) an argv missing any isolation flag the harness promises, so a harness
that dropped one cannot produce a green synthetic run.
"""
from __future__ import annotations

import json
import os
import sys

import fake_agent

ISOLATION = ("--setting-sources", "--strict-mcp-config", "--no-session-persistence", "--system-prompt")


def parse(argv: list[str]) -> dict[str, list[str]]:
    opts: dict[str, list[str]] = {}
    i = 0
    while i < len(argv):
        a = argv[i]
        if a.startswith("-"):
            vals = []
            i += 1
            while i < len(argv) and not argv[i].startswith("--"):
                vals.append(argv[i])
                i += 1
            opts[a] = vals
        else:
            i += 1
    return opts


def main() -> int:
    o = parse(sys.argv[1:])
    missing = [f for f in ISOLATION if f not in o]
    if missing or o.get("--setting-sources") != [""]:
        print(f"fake claude: isolation flag(s) missing: {missing or ['--setting-sources \"\"']}", file=sys.stderr)
        return 3
    question = o["-p"][0]
    if o.get("--output-format") == ["json"]:
        print(json.dumps({"type": "result", "result": fake_agent.judge(question), "total_cost_usd": 0.0001}))
        return 0
    bash = o.get("--tools") == ["Bash"]
    prefixes = [t[len("Bash("):-len(":*)")] for t in o.get("--allowedTools", [])
                if t.startswith("Bash(") and t.endswith(":*)")]
    q, cmds, rules = fake_agent.plan(question)
    print(json.dumps({"type": "system", "subtype": "init"}))
    outputs, n = [], 0
    if bash:
        for i, cmd in enumerate(cmds):
            ok = not fake_agent.METACHAR.search(cmd) and any(cmd == p or cmd.startswith(p + " ") for p in prefixes)
            tid = f"t{i}"
            print(json.dumps({"type": "assistant", "message": {"content": [
                {"type": "tool_use", "id": tid, "name": "Bash", "input": {"command": cmd}}]}}))
            if ok:
                out, err = fake_agent.run(cmd, dict(os.environ), os.getcwd())
                if not err:
                    outputs.append(out)
            else:
                out, err = f"Permission to use Bash with command {cmd} has been denied.", True
            n += 1
            print(json.dumps({"type": "user", "message": {"content": [
                {"type": "tool_result", "tool_use_id": tid, "content": out, "is_error": err}]}}))
    print(json.dumps({"type": "result", "subtype": "success", "is_error": False,
                      "result": fake_agent.answer(q, rules, outputs),
                      "total_cost_usd": round(0.001 * (n + 1), 6), "num_turns": n + 1, "duration_ms": 1}))
    return 0


if __name__ == "__main__":
    sys.exit(main())
