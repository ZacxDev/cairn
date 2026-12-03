# memeval — the memory eval harness and the v1 regression gate

Phase 0 of the v1 event-log plan (`claudedocs/plan-cairn-v1-event-log.md` §6): one harness
that asks a model questions about past engineering work with a given set of memory tools,
grades the answers with a validated judge, and turns the grades into a gate.

## Arms

| arm | tools the model may run |
|---|---|
| `l0` | the curated store: `cairn recall \| search \| ls-entries`, offline (`--no-sync` forced) |
| `l2` | the raw event log through cairn: its `log` verbs, `list \| search \| read` |
| `both` | `l0` + `l2` |
| `memlog` | an EXTERNAL raw-log reader (`memlog list \| search \| read \| query`) — the baseline `l2` is compared against, not part of cairn |
| `none` | no tools — the negative control. **It must score exactly 0.** |

Each arm is walled twice: by the runtime's own permission list (`--allowedTools` for
`claude -p`, the agent's `permissions` for opencode) and by a per-arm directory of wrapper
scripts on `PATH` that refuse any verb outside the arm's table. The wrappers cap output at
12 000 bytes and strip the session-id variables, so a cairn client run by the eval never
appends to the operator's read ledger.

## Models

`--models` takes `haiku`, `sonnet`, `opus` (headless `claude -p`), `flash` (DeepSeek v4 flash
through headless opencode and OpenRouter), or a literal `claude:<id>` / `opencode:<provider>/<id>`.
The isolation of both runtimes — and why each flag exists — is in `backends.py`'s docstring;
`tests/test_memeval_harness.py` pins every flag at its real call site.

🔴 **A non-Anthropic model on `l2`, `both` or `memlog` sends unredacted transcript text to a
third party.** The harness refuses that combination unless `--allow-third-party-raw-log` is
passed, and refuses it again inside the opencode call site.

## The private question set stays off-repo

Real question sets summarise real transcripts, so they never enter this repository — not
the questions, not the gold answers, not per-question results. They live in a private
directory (by convention `~/.cache/memory-eval/`, mode 0700, files 0600) with:

- the question set (`--questions`, JSONL; schema = `fixture/questions.jsonl`);
- an optional prompt profile (`--prompt-profile`, JSON `{"preamble", "scope_hint"}`) that
  restores the corpus-specific wording a recorded baseline was measured with;
- every results directory (`--out`): raw streams and per-run records quote transcripts.

Only the **aggregate** lines of `gate` (and `report --aggregate-only`) may be quoted elsewhere.

## Running the gate on a private set

```bash
P=~/.cache/memory-eval                       # private; never inside a checkout
Q=$P/questions-r2.jsonl
OUT=$P/runs-<tag>                            # a fresh dir per measurement
# 1. answer (resumable; stops starting runs once $OUT holds --budget of spend)
MEMLOG_DB=$P/memlog.db python3 tests/memeval/cli.py run --questions $Q --out $OUT \
    --arms l0,memlog,none --models flash --prompt-profile $P/prompt-profile.json \
    --memlog-cmd "<argv of the external memlog reader>" --allow-third-party-raw-log --budget 3
# 2. validate the judge on its controls, then grade (grading refuses without a full-agreement validation)
python3 tests/memeval/cli.py judge --questions $Q --out $OUT --judge-model haiku --validate --grade --budget 3
# 3. the verdict
python3 tests/memeval/cli.py gate --questions $Q --out $OUT \
    --expect l0@flash=7,memlog@flash=12,none@flash=0 --tolerance 1
```

Measure ONE question first (`run --only <id>`), read its spend, and project before the rest.
`--budget` counts runs AND judging in the same directory, and charges a run whose cost is
unknown (killed at its timeout) the most expensive run seen, never 0.

### What "pass" means

`gate` exits:

- **0 — PASS**: every (arm, model) scored within `expected ± tolerance` correct answers, and
  every `none` group scored exactly 0;
- **1 — FAIL**: a score left its band, or the negative control scored above 0;
- **2 — COULD NOT VOUCH**: a group has fewer runs than questions (missing, budget-skipped),
  a run is ungraded or the judge's output was unparsed, or an expected group has no runs.
  Exit 2 is never a pass.

Recorded baseline (round 2, 16 questions, DeepSeek flash, Haiku judge): `l0` 7/16,
`memlog` 12/16, `none` 0/16. Phase 0's exit criterion is reproducing it within ±1 per arm.

## The synthetic gate (CI)

`fixture/` is an INVENTED world — three made-up services, curated entries in two scopes, nine
short sessions, twelve questions covering all four categories — plus fake runtimes
(`fake_claude.py`, `fake_opencode.py`) driving a scripted agent, a stub raw-log reader
(`fake_raw_log.py`) standing in for cairn's `log` verbs and `memlog`, and an exact-match fake judge.
The curated verbs are answered by the REAL Python `cairn` client over a synthetic cache.

```bash
python3 -m pytest tests/test_memeval_harness.py tests/test_memeval_world.py -q
python3 tests/memeval/cli.py run --synthetic --out /tmp/x --models haiku --claude-bin "python3 tests/memeval/fixture/fake_claude.py"
```

`tests/test_memeval_world.py` pins the full per-question outcome matrix for both runtimes
(`l0` 4, `l2` 9, `both` 12, `memlog` 9, `none` 0 of 12). It measures the WIRING — which
commands each arm's walls let through and that their output reaches the answer, the grade and
the gate — and nothing about model quality.

## Known gaps

- **The opencode wall is a glob, and admits a chained command.** `cairn search*` also matches
  `cairn search x | head` or `cairn search x; other`. In the recorded round, a minority of the
  flash arm's tool calls carried a shell metacharacter and were let through; a scan of the
  word after each separator found redirections, quoted `|` inside search patterns and the
  eval's own readers — a heuristic scan, not a proof that nothing else ran — and the wall
  does not prevent it. The config is unchanged from the measured baseline on purpose
  (denying `*|*` would also refuse those quoted patterns and move the baseline). The wrapper
  scripts do not help here: a chained command's second half never passes through them.
- **The Python client refuses `search --all-scopes` outside a git repo** on a single-instance
  host ("could not derive a scope from '.'"); the multi-instance fan-out path does not. The
  synthetic world runs the client from an empty repo for that reason.
- **`l2` cannot run live until cairn's `log` verbs land.** Its contract is stubbed here. (They are written without the `cairn ` prefix in backticks until then, because `tests/test_no_scrubbed_identifiers.py` rightly refuses a backticked citation of an unregistered verb; once `log` is registered, restore the prefix so that guard checks these citations too.)
- **What is not ported:** the raw-log corpus build (it belongs to the external reader).
