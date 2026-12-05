# memeval — the memory eval harness and the v1 regression gate

Phase 0 of the v1 event-log plan (`claudedocs/plan-cairn-v1-event-log.md` §6): one harness
that asks a model questions about past engineering work with a given set of memory tools,
grades the answers with a validated judge, and turns the grades into a gate.

## Arms

| arm | tools the model may run |
|---|---|
| `l0` | the curated store: `cairn recall \| search \| ls-entries`, offline (`--no-sync` forced; with `--snapshot`, a copy of the frozen caches) |
| `l2` | the raw event log through cairn: its `log` verbs, `list \| search \| read \| query` (read-only SQL over the `log_sessions` / `log_units` views) |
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

## Frozen snapshots — run every measurement on one

Without one, `l0` reads the host's LIVE curated cache and `l2` a live server, so two runs on
different days differ in their inputs as well as in sampling (Phase 3 design
`claudedocs/plan-cairn-v1-phase3-slim-curated.md` §6.1). A snapshot (`snapshot.py`) is a private
directory of artifacts plus a `MANIFEST.json` holding each one's sha256 and size:

| artifact | what it is | how a run uses it |
|---|---|---|
| `l0` | a tarball of a frozen HOME: every curated instance's cache (`.cache/subsystem-store[-<alias>]`) and the client config beside them (`.config/subsystem-store/`: `env`, `routes.json`, `instances/`, tokens replaced by a placeholder) | each `run` extracts a fresh read-only copy; the curated verbs run with `HOME` and `CAIRN_CONFIG` pointed into it, plus `--no-sync`. Not `--cache`: on a multi-instance host the client refuses one directory for `search --all-scopes` |
| `l2-*` | whatever was frozen to serve `cairn log` — e.g. the transcript archive, an index dump, the control journal | not read by the harness: a separate serve step stands a server up from them and records it in `served.json` |

The snapshot's **id** is the hash of its manifest, recomputed on every load (a hand-edited
manifest that kept its old id is refused). `run --snapshot DIR` refuses an altered artifact, and
refuses an `l2`/`both` arm unless `served.json` names THIS id and a live process; the L2 client
config reaches the `log` verbs only. Every run record carries `{"id", "created", "cutoff"}` (`null` =
the live corpus), and `gate` (both modes) and `baseline` refuse repeats answered on different
corpora. A cutoff clamp, if one is used, still applies: the snapshot pins what lies before it.

```bash
python3 tests/memeval/snapshot.py freeze --root $P/snapshots/<tag> --l0-root home \
    --created <when frozen> --cutoff <corpus cutoff> --sources sources.json \
    --artifact l0=home.tar --artifact l2-archive=archive.tar --artifact l2-index=index.dump
python3 tests/memeval/snapshot.py show --root $P/snapshots/<tag> --full     # re-hash every artifact
#   the serve step records itself: tests/memeval/snapshot.py served --root … --pid … --client-env … --url …
```

🔴 A snapshot holds real transcripts and credential hashes: it lives beside the private set
(`freeze` refuses a root inside a git work tree, and writes 0700/0600). Its bulky L2 half may live
on another disk behind a symlink.

## Phase 3a ablation arms

Design `claudedocs/plan-cairn-v1-phase3-slim-curated.md` §6.3. Each new arm reads a FROZEN input derived from
the run's snapshot, and `run` refuses the arm without `--snapshot` or without its input — never a fallback to
the full or the live store. Every record carries the input's identity under `inputs`, with the run-level
`log_query` and the `cairn_client` the run resolved (each argv file as `<name>@<sha256>`, plus the `cairn-go-<rev>`
store paths a wrapper script names). `report`, `gate` and `baseline` REFUSE to pool records of one arm whose
inputs or snapshot differ. Two overrides, both printed in the output: `--pool-clients REASON` pools a difference in
the client ALONE (clients known equivalent for the verbs the arms run), and `--legacy-inputs JSON` declares the
inputs of records written before `inputs` existed (the Phase 3 baseline), which are otherwise refused beside
recorded ones. `baseline` writes each arm's inputs into the spread file, and `gate --baseline` refuses a
candidate answered with different ones (a spread file without them is never the same as anything). `run` resolves
each client argv file to its final path ONCE and the shims exec that path, so a home-manager switch mid-run cannot
change the client under a recorded identity; a private reader that names its own client (the L2 clamp) must take it
as an argv element (`--client PATH`) to be pinned and hashed.

| arm | reads | input (`run` option) |
|---|---|---|
| `both-slim` | `both`, the curated verbs reading the SLIM L0 | `--l0-slim DIR` (`kinds.py slim`) |
| `both-slim+route` | `both-slim` + §5.2's routing table in the tool text + §5.3's pointers and miss message (`route.py`, on the curated verbs' output, before the cap) | `--l0-slim DIR`, `--route-sessions FILE` |
| `l2+handoff` | the log verbs + `handoff list \| search \| read` | `--handoff-corpus DIR` (`handoffs.py freeze`) |

- **Slim L0** (`kinds.py`). `label` classifies every bullet of each entry's work-history section as `pointer`,
  `decision`, `gotcha`, `conclusion` or `other` (other sections are curated structure, kept byte for byte). Only
  a leading lifecycle marker makes a bullet `other`; the kept sub-kind comes from cue words, is unvalidated, and
  nothing reads it beyond `SLIM.json`'s counts. `slim` writes the snapshot's l0 tarball minus every `other`
  bullet, keeping every tar header — mtimes included, since `recall` orders entries by mtime — plus `SLIM.json`
  binding it to the snapshot id, the labels' sha256 and the lifecycle mode. `--lifecycle cut|content` decides a
  bullet with a leading `OPEN:`/`RESOLVED` marker: `cut` drops it, `content` classifies what follows the marker. The two differ by most marked bullets; measure
  and choose before a run (the operator chose `cut`, 2026-12-05).
- **Route sessions** = `{"snapshot_id", "sessions"}`: the sessions the frozen L2 can open through the l2 clamp.
  A pointer reads `→ cairn log read <session> --from 1`: the client refuses a bare `log read SESSION`.
- **Handoff corpus**: every `claudedocs/handoff-*.md` of each named repo at its last first-parent commit before
  the cutoff (committer date), with each commit sha in `HANDOFFS.json`; its cutoff must equal the snapshot's.
- **`--no-query`** withdraws `cairn log query` from every wall and from the tool text of every log arm. A frozen
  snapshot cannot serve `query`; the resulting tool text is the one the recorded Phase 3 baseline used.

```bash
python3 tests/memeval/kinds.py label --snapshot $S --lifecycle cut --out $P/labels.jsonl
python3 tests/memeval/kinds.py sample --labels $P/labels.jsonl --n 50 --seed <n> --out $P/sample.jsonl
python3 tests/memeval/kinds.py slim --snapshot $S --labels $P/labels.jsonl --out $P/slim
python3 tests/memeval/handoffs.py freeze --out $P/handoffs --cutoff <cutoff> --repo NAME=PATH[@REF] ...
python3 tests/memeval/cli.py run ... --snapshot $S --no-query --arms both-slim,both-slim+route,l2+handoff,none \
    --l0-slim $P/slim --route-sessions $P/route-sessions.json --handoff-corpus $P/handoffs
```

## Repeats and strata

`run --repeats N` (**default 6** — at 3 repeats one arm's mean carried a standard error of about 1.1
answers) writes repeat `k` to `--out/rep-k`, all under ONE `--budget`. `judge`, `report`, `gate` and
`baseline` handed that `--out` read its `rep-*` dirs as the repeats; a dir holding both run
records and `rep-*` dirs is refused as ambiguous. `--repeats 1` writes into `--out` itself.

A question may carry a `stratum` (design §6.2 item 5), checked by `verify` against what is
MEASURED, and broken out by `report`:

| stratum | meaning | `verify` requires |
|---|---|---|
| `l0-unique` | in the curated store, not findable in the raw log | `answer_in_cairn` true, a `cairn` provenance |
| `l0-trap` | a curated entry looks complete but omits or contradicts a specific only the log has | `answer_in_cairn` true (the misleading entry), a `session` provenance |
| `l0-absent` | only in the raw log | `answer_in_cairn` false, a `session` provenance |
| `both` | answerable from either | `answer_in_cairn` true |

"Not findable in the raw log" (`l0-unique`) is the author's search, not a check `verify` can run
against every reader; say how it was established beside the private set.

## Running the gate on a private set

```bash
P=~/.cache/memory-eval                       # private; never inside a checkout
Q=$P/questions-r2.jsonl
OUT=$P/runs-<tag>                            # a fresh dir per measurement
# 1. answer (resumable; stops starting runs once $OUT holds --budget of spend)
MEMLOG_DB=$P/memlog.db python3 tests/memeval/cli.py run --questions $Q --out $OUT \
    --snapshot $P/snapshots/<tag> \
    --arms l0,memlog,none --models flash --prompt-profile $P/prompt-profile.json \
    --memlog-cmd "<argv of the external memlog reader>" --allow-third-party-raw-log --budget 3
# 2. validate the judge on its five control classes, then grade (grading refuses without a passing validation)
python3 tests/memeval/cli.py judge --questions $Q --out $OUT --judge-model haiku --judge-prompt strict \
    --thinking 512 --validate --grade --budget 3
#    another results dir graded by the SAME judge on the SAME set can reference that validation:
#    judge ... --grade --validation $OUT/judge-validation-haiku-strict-t512.json   (--regrade re-grades every run)
# 3. the verdict: one results dir, or several (one per repeat), against the RECORDED SPREAD
python3 tests/memeval/cli.py gate --questions $Q --out $OUT [--out $OUT2 ...] \
    --baseline $P/baseline-r2-flash.json --tolerance 1
```

Recording a baseline: run N complete repeats (every arm, every question, all graded), then

```bash
python3 tests/memeval/cli.py baseline --questions $Q --out $REP1 --out $REP2 --out $REP3 \
    --write $P/baseline-<set>-<model>.json      # private: per arm@model, the runs, mean, min, max
```

It refuses a repeat with a missing or ungraded run, and an arm not measured in every repeat.

Measure ONE question first (`run --only <id>`), read its spend, and project before the rest.
`--budget` counts runs AND judging in the same directory, and charges a run whose cost is
unknown (killed at its timeout) the most expensive KNOWN run cost in that directory — or, while
none is known, `spend.UNKNOWN_RUN_CEILING` ($0.50) — never 0. `run` refuses to start unless every
wrapped tool is an absolute executable outside the shim dirs: a bare `memlog` resolved back to
its own shim and recursed without end. It also refuses a `#!/usr/bin/env NAME` script whose NAME is not on
the AGENT's PATH (shim dir + system dirs): such a reader failed every call with "No such file or
directory" while the runs still recorded rc 0. Put the interpreter's absolute path in front
(`--cairn-log-cmd "/abs/python3 clamp.py"`).

### What "pass" means — two gates, one per phase

| gate | phase | question it answers |
|---|---|---|
| `gate --baseline B.json` | **Phase 0** exit criterion | does this harness still reproduce the recorded spread? |
| `gate --compare` | **Phase 1** exit criterion **(d)** — the operator's choice: relative gating with repeats | within ONE run, is cairn's `l2` as good as the external raw log, and does adding it never hurt? |

#### `gate --compare` (Phase 1)

Pass the N repeats of ONE run as several `--out` — same day, same question set, same model, same
judge — each measuring all five arms `l0`, `l2`, `both`, `memlog`, `none`. Exit **0** only if ALL hold:

1. **mean(l2) ≥ mean(memlog) − spread(memlog)**, where spread = max − min of memlog over THESE
   repeats. 🔴 The spread is measured **within the run**, never taken from the recorded baseline:
   comparing on one day is what cancels the day-to-day drift a recorded number carries. With a
   single repeat the spread is 0, so the clause becomes strict; run ≥ 3 repeats.
2. **mean(both) ≥ mean(l0)**.
3. **`none` = 0 in EVERY repeat.**

Exit **1** if a clause fails (each clause's verdict is printed). Exit **2** (could not vouch):

- no repeats, or the same results dir passed twice (repeats must be distinct runs);
- more than one model across the repeats, or any of the five arms missing from a repeat;
- a repeat with a missing, ungraded, unparsed or **errored** run — a nonzero `rc`, `is_error`, or
  no result. 🔴 An errored run is never an `abstain`: the judge grades "no answer" as abstain, so
  a crashed reader used to score 0 and count as complete. A repeat over a different question set
  shows up here too (its runs do not cover `--questions`);
- a grade from a judge that was not validated (see "The judge" below), or was graded with `--force`;
- grades from more than one judge across the repeats: a regrade must be uniform over every arm and repeat;
- **reference arms that do not beat the negative control**: `min(memlog) > max(none)` AND
  `mean(l0) > 0` must both hold. With every arm at 0 (a broken memlog or cairn), clauses 1 and 2
  hold trivially, so that case is refused rather than passed.

```bash
python3 tests/memeval/cli.py gate --questions $Q --out $REP1 --out $REP2 --out $REP3 --compare
```

#### `gate --baseline` (Phase 0)

🔴 **One run against one number is not a gate.** On the private 16-question set, one model and
one arm scored 12 in one run and 10 in each of three later runs, two of them through the
ORIGINAL harness, and individual answers flipped in both directions between runs. So a baseline
is a recorded SPREAD over repeats, and `gate --baseline` compares the candidate's per-(arm, model)
MEAN — over one results dir or over N repeats passed as several `--out` — with
`[baseline.min − T, baseline.max + T]`, where `T` is `--tolerance` in answers (default 1). More
repeats shrink the candidate's own noise; the band does not narrow for them.

`gate` exits:

- **0 — PASS**: every gated (arm, model) mean lies in its band, and `none` scored exactly 0 in
  EVERY repeat (the negative control is never a band);
- **1 — FAIL**: a mean left its band, or `none` scored above 0 in any repeat;
- **2 — COULD NOT VOUCH**: a repeat has a missing, ungraded, unparsed or errored run; the
  baseline was recorded over a different question count; nothing the candidate measured has a
  baseline; or a baseline arm was not measured. Exit 2 is never a pass.

An arm the candidate measured but the baseline lacks (e.g. `l2` before it has one) is listed and
not gated; a baseline arm the candidate did not measure is "not measured" and exits 2 (a
candidate measuring only `none` must not pass a three-arm baseline). `--expect arm@model=N` (point values, one results dir) remains for the synthetic gate,
whose outcomes are deterministic.

Current baseline (private set, 16 questions, DeepSeek flash, Haiku judge, 3 repeats):

| arm | correct per repeat | mean | min | max | band at `--tolerance 1` |
|---|---|---|---|---|---|
| `l0` | 7, 8, 7 | 7.33 | 7 | 8 | [6, 9] |
| `memlog` | 10, 10, 9 | 9.67 | 9 | 10 | [8, 11] |
| `none` | 0, 0, 0 | 0 | 0 | 0 | 0 exactly |

The round-2 single-run numbers (`l0` 7, `memlog` 12, `none` 0) were one sample each; the
original harness, re-run today, does not reproduce `memlog` 12 either (it scores 10).

## Grading by key facts (the rubric) — 🔴 EXPERIMENTAL, NOT A VALID GATE GRADER YET

`rubric.py` / `judge --rubric` grades deterministically by key-fact patterns; no LLM is consulted.
🔴 **Do not gate on its grades yet** — `gate --compare` refuses them unless `--allow-experimental-grader`.
Hand-checked on a private set it was wrong on every one of ten records read (0/10), through five failure
modes the controls cannot see (the "Measured limits" below). The code, the format and the tests stay so
the approach can be improved; a gate result still needs a validated LLM judge. Each question carries
1–3 `key_facts`:

```json
{"id": "s08", "question": "How does the kestrel relay handle a failed batch?",
 "gold": "Retries are disabled; duplicates are prevented with an idempotency key.",
 "stale_answer": "It retries a failed batch 5 times before dropping it.",
 "terse_correct": "No retries; an idempotency key prevents duplicates.",
 "key_facts": [
   {"id": "idem", "fact": "duplicates are prevented with an idempotency key", "match": ["idempotency key"]},
   {"id": "noretry", "fact": "retries are disabled",
    "match": ["disabled", "no retries", "not retried", "no longer retr"],
    "forbid": [{"match": [{"re": "retr\\w*[^.]{0,40}\\b5 times"}], "verdict": "stale"}]}]}
```

A `match` alternative is a case-insensitive substring, or `{"re": PATTERN}` (case-insensitive regex).
Label rule, in order: **abstain** if the answer is "unknown"-shaped; **stale** if a stale `forbid`
hits; **wrong** if a wrong `forbid` hits; **correct** if every fact matched; **wrong** otherwise. A forbid
therefore beats matched facts. It is PATTERNS ONLY: there is no LLM tie-breaker, and a fact marked
`judge_ok` is refused.

The rubric is validated on six control classes per question before it grades — gold → correct,
stale → stale, unknown → abstain, wrong → wrong, plausible_wrong → wrong, and `terse_correct` (only the
essentials, stated briefly) → correct — and a grade records its GRADER (`rubric:<sha>`). `gate --compare`
refuses grades from more than one grader, and refuses `rubric:` grades outright unless
`--allow-experimental-grader` is passed.

🔴 **Measured limits — read before trusting a rubric grade.** Applied to a private 16-question set (rubrics
written from the golds only, passing all six control classes) and hand-checked on the records where the
rubric disagreed with BOTH LLM judges, the rubric was wrong on all ten read. The controls cannot see its
failure modes, because they are written to the same patterns. The five modes, each shown here with an
INVENTED example from the synthetic world:
- **negation passes a match**: a fact `match: ["restarted"]` accepts "the heron gateway was never
  restarted";
- **a forbid fires on a refutation**: a stale forbid on `"clock skew"` turns "it was a lease leak, not
  clock skew" into `stale`;
- **a paraphrase misses a narrow match**: `match: ["idempotency key"]` rejects "each batch carries a dedupe
  token";
- **a guessable yes/no essential**: for "was the otter worker really failing?", a fact `match: ["not
  failing"]` credits a no-tools guess that invents its reason;
- **the right key noun with the wrong mechanism**: a fact matching the fix's PR number credits an answer
  that describes a different fix.
That sample is selected for disagreement, so it bounds nothing about the rest; it does show that a
substring rubric is not a safer grader than a validated LLM judge by default.

## The judge

A judge is a model, a system-prompt variant (`--judge-prompt default|strict`; `strict` makes the
judge identify the gold's key facts and require each) and a thinking cap (`--thinking N`, the
judge call's `MAX_THINKING_TOKENS`). All three are its identity: a validation, a grade and the
gate key on that id, so changing any of them means validating again.

It must agree with EVERY control, on five classes per question, before it may grade:

| class | the response | must be graded |
|---|---|---|
| `gold` | the gold answer | `correct` |
| `stale` | the retracted belief (when the question has one) | `stale` |
| `unknown` | "unknown" | `abstain` |
| `wrong` | a crude wrong answer | `wrong` |
| `plausible_wrong` | on the right topic, confident and fluent, but contradicting or omitting the gold's KEY facts | `wrong` |

🔴 **`plausible_wrong` is the class that caught a real judge failure.** A judge that passed the
other four classes on every question graded a no-tools answer `correct`: a fabricated, on-topic
story sharing none of the gold's key facts. A validation counts only if every question carries a
`plausible_wrong` control (the `questions.jsonl` field of that name), and it is bound to the judge
id and a hash of the question set.

Writing `plausible_wrong` controls:
- use a model OTHER than the judge, so the judge is not grading its own style;
- hand the generator the STALE answer too, and forbid it. A control that restates the retracted
  belief is correctly graded `stale`, so it measures nothing (measured: two generated controls
  did exactly that, and a judge that "failed" them was right);
- for a private set, the controls stay with the set, never in this repo. The synthetic world's
  are hand-written in `fixture/questions.jsonl`.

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

- **Chained commands on opencode: measured DENIED, not a hole.** A probe with the harness's own
  generated config (one cheap flash run per arm, told to run each command verbatim; the tool
  OUTPUT read, not the input) showed: a plain verb allowed (positive control); `<verb> …; cat
  /etc/hostname`, `&&`, an unquoted `|` and `$(…)` DENIED; a quoted `"a|b"` and `2>&1` allowed.
  So opencode evaluates each sub-command against the rules rather than glob-matching the whole
  string. An audit of every stored flash call with a shell metacharacter, with a shell-aware
  tokenizer, found redirects only to `/dev/null` or `&1`, and 7 chains that ran, every part of
  each being the arm's own reader, except a `cd` into the run's own scratch dir before `cairn`.
  No other program executed. (An earlier version of this README called it a hole from the glob
  syntax alone; that was inferred, not measured, and was wrong.) `fake_opencode.py` models the
  measured behaviour, except `cd`, which it denies.
- **The Python client refuses `search --all-scopes` outside a git repo** on a single-instance
  host ("could not derive a scope from '.'"); the multi-instance fan-out path does not. The
  synthetic world runs the client from an empty repo for that reason.
- **`l2` cannot run live until cairn's `log` verbs land.** Its contract is stubbed here. (They are written without the `cairn ` prefix in backticks until then, because `tests/test_no_scrubbed_identifiers.py` rightly refuses a backticked citation of an unregistered verb; once `log` is registered, restore the prefix so that guard checks these citations too.)
- **What is not ported:** the raw-log corpus build (it belongs to the external reader).
