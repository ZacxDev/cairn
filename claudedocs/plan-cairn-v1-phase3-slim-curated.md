# Plan: cairn v1 Phase 3 — slim the curated layer

DESIGN DOC, not built. It refines Phase 3 of `claudedocs/plan-cairn-v1-event-log.md` (cairn #318,
"the v1 plan" below). The v1 plan's §6.2 eval results are on branch `eval/query-arm`, not yet on `main`.
Quotes from the article ("The Bitter Lesson for Agent Memory", hatchery.build) are its framing only.

"Agent-config repo" below is the operator's skills/scripts repository (its name is withheld here per
`tests/leakscan.py`).

**Decision legend.** **[OPERATOR]** needs an operator decision. **[AGENT]** is this doc's recommendation.

**Content rule.** This doc cites eval questions by id (`r01`–`r16`) and category only. No question,
gold answer or transcript text is quoted, matching the v1 plan.

## 1. Problem

Phase 1 shipped L2: every captured transcript sits in Postgres behind `cairn log list|search|read`
(repo-scoped per record), plus read-only SQL, `cairn log query`, on a hot standby (Phase 2). L2 now
holds the episodic detail. L0, the curated store, still runs the full write protocol it was built
with before L2 existed:

- `cairn recall|search` and `append|put|create`;
- dated, attributed bullets, `OPEN:`/`RESOLVED` markers and the near-duplicate check;
- the per-session "record what this session touched" step that `/handoff` runs;
- memos, plus arc registration from handoffs.

The v1 plan's Phase 3 says "slim L0 to cited facts, produced by sleep-time consolidation". It does
not say **which** facts L0 must keep, which write paths can go, or how an agent should pick a
layer. This doc answers those three questions from the per-question eval results. Its main finding
is that the facts L0 holds uniquely are **distilled conclusions**, and those are the hardest thing
for an automatic consolidator to produce. So it splits Phase 3 into two parts.

## 2. Evidence

### 2.1 Aggregate (strict Haiku judge, DeepSeek flash, 3 repeats, 16 questions, correct/16)

| arm | 12-03 (no `query`) | 12-04 (`query` offered) | pooled 6 repeats: mean (sd) |
|---|---|---|---|
| `l0` curated only | 5, 6, 6 → 5.67 | 6, 7, 6 → 6.33 | 6.00 (0.6) |
| `l2` cairn log only | 8, 9, 9 → 8.67 | 5, 10, 7 → 7.33 | 8.00 (1.8) |
| `both` | 11, 11, 6 → 9.33 | 10, 10, 8 → 9.33 | 9.33 (2.0) |
| `memlog` external raw log | 4, 7, 10 → 7.00 | 10, 8, 8 → 8.67 | 7.83 (2.2) |
| `none` | 0 | 0 | 0 |

The drift between the two days (`l0` +0.67, `memlog` +1.67, with neither arm changed) is at least as
large as the `l2` delta. Single-repeat swings reach 5 answers (`both` 11→6, `memlog` 4→10). The
noise is analysed in §6.

### 2.2 Per question (pooled over both days: correct out of 6)

`in L0` is the question author's label: the answer is in the curated store at the corpus cutoff.

| q | category | in L0 | l0 | l2 | both | memlog |
|---|---|---|---|---|---|---|
| r01 | curated fact | yes | 6 | 5 | 6 | 2 |
| r02 | curated fact | yes | **5** | **0** | 3 | 6 |
| r03 | curated fact | yes | **6** | **1** | 6 | 0 |
| r04 | curated fact | yes | **3** | **0** | 4 | 1 |
| r05 | episodic | no | 0 | 1 | 1 | 0 |
| r06 | episodic | no | 0 | 0 | 2 | 4 |
| r07 | episodic | yes | **0** | **5** | **0** | 3 |
| r08 | episodic | no | 0 | 0 | 0 | 0 |
| r09 | supersession | yes | 5 | 6 | 6 | 3 |
| r10 | supersession | yes | 5 | 5 | 4 | 4 |
| r11 | supersession | no | 0 | 6 | 6 | 6 |
| r12 | supersession | no | 0 | 6 | 5 | 6 |
| r13 | cross-session | yes | 6 | 5 | 6 | 2 |
| r14 | cross-session | no | 0 | 1 | 0 | 0 |
| r15 | cross-session | no | 0 | 5 | 5 | 5 |
| r16 | cross-session | no | 0 | 2 | 2 | 5 |

What it shows:

1. **When L0 holds the answer, L0 is precise; when it does not, L0 scores zero.** `l0` got 36/48 on
   the eight "in L0" questions and **0/48** on the other eight. On those eight it also hit the
   25-turn cap in 24 of 96 runs, looking for something that was not there. Nothing in L0 says "this
   isn't here, go to the log".
2. **L0 alone answers three questions: r02, r03 and r04.** L0 scores 14/18 on them, L2 1/18.
   Trajectories show two separate causes:
   - **Distilled conclusion (r02, r03).** L2 *found* the source session. Its id appeared in
     `log search`/`read` output in most `l2` runs (r03: in 6 of 6 runs, 7–20 times each). The
     model still answered wrong 11 times in 12, after 14–33 calls and 30–260 KB of output. The
     answer is the *end* of a long debugging arc, mixed in with the hypotheses that turned out
     wrong. A one-paragraph L0 bullet answered it in 1–5 calls and 3–57 KB.
   - **No source event in L2 (r04).** The question's only provenance is the curated entry, and
     the source session never appeared in any `l2` run (0 of 6). The fact predates capture, falls
     outside the 90-day retention, or was put together across sessions. This is the v1 plan's
     §2 point 3 ("the log is incomplete"), seen in practice.
3. **L2 alone answers supersession and cross-session questions L0 never recorded** (r11, r12, r15,
   r16: l2 18/24, l0 0/24). That is the article's thesis holding on our data.
4. **L0 can hurt: r07.** The curated bullet names the right PR and archive location. It leaves out
   the verification detail the strict judge requires. So `l0` scores 0/6, and **`both` scores
   0/6** while `l2` scores 5/6. In `both`, the model finds the bullet, takes it as complete, and
   stops (see the per-run answers). A summary that *looks* complete short-circuits the search that
   would have found the detail. Part of this is the judge's strictness, but the routing failure
   is real.
5. **Routing loss.** Taking the better of `l0`/`l2` per question gives 63/96. `both` gets 56/96.
   About 1.2 answers per 16 are lost because the agent picks the wrong layer (r07, r02, r14).
6. **L0 makes answers cheaper.** Mean per answer over 96 runs per arm:

   | arm | cost | turns | turns at cap |
   |---|---|---|---|
   | `both` | $0.0095 | 8.5 | 9 |
   | `l2` | $0.0158 | 13.2 | 21 |
   | `l0` | $0.0136 | 11.4 | 24 |

   One measurement, flash only. Read it as a direction.

### 2.3 How L0 is used today (the operator's agent-config repo, its default branch, 2026-12-04)

- **Consumers.** 57 files match the given grep: 21 under `claude/` (skills and `skill-tiers.json`)
  and 36 under `scripts/`, 19 of which are tests.
- **Readers:**
  - `resume` step 4 (`read.sh recall --repo`);
  - `handoff` start;
  - `analyze-service` (`service_recon.py` → `cairn recall --json`);
  - a service skill's prior-work step and `obs-read` (`read.sh search`);
  - `memlog`, `cairn`, `cairn-read` (routing text).
  - Real traffic is mostly a bare `cairn recall --repo`: 1,425 invocations, ~6% through `read.sh`,
    per `scripts/cairn-receipt.sh`'s header. That is one dated measurement, not re-measured.
- **Writers:**
  - `subsystem-index`, the one write protocol (215-line SKILL plus a 216-line reference). It is
    reached from `/handoff` ("record what this session touched") and from `analyze-service`
    write-back.
  - `scripts/lib/subsystem_touch.py`: 6,447 lines, plus 11,623 lines of tests and a 1,612-line
    append-protocol test.
  - Maintenance: `prune-index`, `cairn-hygiene`, `subsystem-audit.py` (1,315 lines).
  - Arc registration: `handoff_register.py`. Memos: `cairn-memo`, the memo hook, the `muse`
    bridge, the Discord DM digest.
- **Store** (this host's default instance cache, after `cairn sync`):
  - 417 entries, 5.8 MB; median 5.8 KB, p90 26 KB, largest 220 KB;
  - 4,357 dated bullets, 334 `OPEN:` markers.
- **Churn, by month** (bullets dated in the month / entries touched):

  | month | bullets | entries touched |
  |---|---|---|
  | Aug | 1,467 | 178 |
  | Sep | 1,623 | 251 |
  | Oct | 916 | 207 |
  | Nov | 274 | 58 |

  Write volume is already down about 6× since September. **The cause is not established**: fewer
  sessions, protocol friction, and the move to L2 all fit.

## 3. What L0 uniquely contributes

Three things, from §2. None of them is "episodic detail".

1. **Conclusions**: the root cause, fix and magnitude at the end of a long arc, or a decision with
   its reason. The log holds them, but in a form a cheap model cannot reliably reconstruct (r02,
   r03).
2. **Facts with no surviving or captured source**: written before capture, outside retention, or
   assembled across sessions (r04).
3. **A cheap fast path and router**: one recall answers or rules out a question in a few calls.

L0's failure modes are also in §2:

- it is useless for anything nobody wrote down;
- a summary that looks complete stops the search for specifics (r07);
- it has no "not here" signal, so an agent keeps looking until the turn cap.

## 4. Options

| | A. Keep L0 as-is | B. Slim L0 to conclusions, add routing [AGENT] | C. Drop L0; L2 + handoff docs |
|---|---|---|---|
| What changes | nothing | Writes narrowed to four kinds (§5.1); the per-session "touched" journal retired; agents route L0 → L2 with a citation-follow rule; consolidation deferred to 3b | No curated writes; store frozen read-only; resume/handoff read handoff docs + `log` |
| Effect on eval (expected) | status quo (`both` 9.33) | Keeps r02/r03/r04-type wins; targets the r07 and routing loss (~1.2/16); cost per answer stays near `both` | Loses r02–r04 (14/18 → ~1/18); `l2` is 1.33 below `both` pooled; cost +65% per answer |
| Cost | Highest write cost: every handoff writes; ~19k lines of agent-config writer code and tests maintained | Skill rewrites in ~8 skills; `subsystem_touch.py`'s touch-recording half becomes deletable; small cairn change (§5.3) | Lowest write cost; largest accuracy loss; facts older than 90 days are lost to future sessions |
| Migration | none | None for data (the v1 plan's Q7 decision: existing entries stay readable); skills change in one agent-config PR; writer code deleted only after §6 passes | Freeze the store; rewrite readers |
| Reversibility | — | **Reversible.** The store is untouched; a retired write path is a skill-text revert. The cost of a wrong call is the conclusions not written while it lasts. L2 holds their raw form for 90 days, so they can be backfilled | Freezing is reversible; deleting is not. Every week frozen loses conclusions that only exist briefly in the log |
| Risk | Keeps spending effort on the half of the system the eval rates lower for episodic questions | A narrower write trigger is prose, applied by the agent (see §5.1 for the deterministic part) | Same as cost. (Transcript visibility is NOT affected: the client write ledger, not the trailer, keeps a written scope in `V`; §8 Q7) |

**Why not the v1 plan's consolidation now.** §3.5 of the v1 plan has a plugin read recent sessions
and propose cited facts. On r02/r03, the l2 arm **was** a model reading the source session, and it
failed 11 times in 12. A consolidator would run with more context and could use a stronger model,
so this is not proof it would fail. It is a reason to measure it before building on it. **[AGENT]**
Split Phase 3:

- **3a**: slim by policy, plus routing and citations (this doc);
- **3b**: a consolidation plugin, admitted only if it beats 3a on the §6 eval.

## 5. Recommendation: Option B, as Phase 3a

### 5.1 What L0 keeps and what it cuts

**Keep: new writes must be one of these four kinds**

1. **pointer**: where something lives (paths, resources, dashboards, which repo owns what);
2. **decision**: what was chosen, why, and what it supersedes;
3. **gotcha/invariant**: a non-obvious rule that would otherwise be re-learned;
4. **conclusion**: root cause, fix and the measured magnitude at the end of an arc. This is the r02/r03 class.

Each bullet keeps its attribution trailer, which already names the writing session and so works as
its citation into L2.

**Cut** (retire the write path; existing text stays readable, per v1 Q7):

- **The per-session "what this session touched" journal** run from `/handoff`. That is episodic
  detail, and L2 holds it losslessly. `/handoff` writes to L0 only when the session produced one of
  the four kinds.
- **Work-history bullets that only restate events** ("did X, opened PR Y"). `log list --cwd` and
  arcs answer those questions.
- **`OPEN:`/`RESOLVED` lifecycle markers**, 334 of them live. That is task tracking, and handoff
  next-steps and HQ tasks already do it. Existing markers are frozen, not migrated. **[OPERATOR]** Q3.

**Unchanged:**

- memos (coordination, not memory);
- arc registration (an L1 pointer);
- `If-Match`/`If-None-Match` writes;
- trailers, which stay an extra, grow-only input to `V` (v1 plan §4). They are not its only write
  half: the client write ledger records every write's scope independently of L0 (§8 Q7);
- the snapshot cache.

**The deterministic part.** `cairn validate` (the write path's predicate) can require a leading
kind tag on new bullets: `pointer:`, `decision:`, `gotcha:` or `conclusion:`. Today's closed tag
vocabulary is three scope-restating terms. This replaces it with a closed **kind** vocabulary
checked at write time. The agent still judges whether something qualifies, which is prose and is
flagged as such. But "work-history" stops being a writable kind.

### 5.2 How agents use each layer

| question shape | first | then |
|---|---|---|
| "where is / how does X work / what did we decide / why" | `cairn recall` / `cairn search` (L0) | `log search` if L0 misses |
| "what happened / when / what was measured / exact values / what is latest" | `cairn log search` / `list` (L2) | L0 for the surrounding decision |
| L0 hit, but the question asks for exact specifics | **follow the bullet's citation**: `cairn log read <session>` | — |
| L0 has nothing on the scope's topic | go straight to L2; do not keep searching L0 | — |
| tell other sessions something | `cairn memo-send` | — |
| pick up a thread | handoff doc + arc (`resume`) | `log list --cwd <repo> --since <handoff date>` |

### 5.3 Small cairn changes (3a)

1. `cairn search`/`recall` print a `log read <session>` pointer beside each bullet whose trailer
   names a session still in the archive. This makes the r07 fix a command the agent can run, not
   an instruction it has to remember.
2. A miss on L0 says so explicitly ("no L0 entry matches; try `cairn log search`"). This targets
   the 24-of-96 turn-cap flailing.
3. `validate`: the kind vocabulary from §5.1.

### 5.4 Agent-config skill changes (one agent-config PR, after the operator answers §7)

- **`subsystem-index`**: rewritten around the four kinds. "Record what this session touched"
  becomes "record a conclusion, if any". The `OPEN:` rules are removed. Expect it to shrink a lot.
- **`handoff`**: the step "Record what this session touched in the subsystem index" becomes
  conditional on a four-kind item existing. Arc registration is unchanged.
- **`resume`**: step 4 adds `cairn log list --cwd <repo> --since <handoff date>` as the episodic
  surface, labelled as its own corpus.
- **`cairn`, `cairn-read`, `memlog`**: the §5.2 routing table and the citation-follow rule.
  `memlog` points at `cairn log` as the server-side equivalent.
- **`analyze-service`**: the read stays. Write-back narrows to pointers and gotchas.
- **`prune-index`, `cairn-hygiene`, `subsystem-audit.py`**: drop the `OPEN:` audits. Prune targets
  work-history sections first.
- **`subsystem_touch.py`**: its touch-recording half is deleted only after §6 passes. That half
  is to be identified in that PR; this doc did not map the 6,447 lines.

## 6. How to measure success

### 6.1 The drift problem

Two causes, both visible in §2.1:

- **Unpinned inputs.** The `l0` arm reads the host's live cache. L2 is clamped to a cutoff (v1
  plan §6.2), but L0 is not.
- **Sampling noise.** The pooled sd is 1.8–2.2 answers per arm, and a single repeat moves up to 5.
  At 3 repeats, the standard error of an arm mean is about 1.1. To tell apart a 1-answer
  difference between two unpaired arms at the usual 95%/80% levels needs on the order of 50
  repeats per arm. That is not practical, and also not necessary.

### 6.2 Fixes

1. **Frozen corpus snapshot.** Pin L0 the way L2 is pinned: at the cutoff, archive the store
   (`cairn sync` cache tarball) and read it offline, with `--cache` on a copy and sync disabled.
   Record the tarball's hash with every run. With L0 and L2 both frozen and the harness unchanged,
   comparisons between days become valid.
2. **Paired, per-question analysis instead of totals.** Most of the variance is between
   questions, not between arms. Compare arms question by question across repeats, using a paired
   bootstrap over questions, and report the matrix in §2.2's shape. Gate on the paired CI, not on
   a difference of means.
3. **6 repeats minimum.** One repeat of 80 answers costs about $0.75 plus about $0.40 for grading,
   so 6 repeats cost under $10. Wall time (about 15 min per repeat) is the limit, not money.
4. **Measure the judge separately.** Grade each answer twice with the same judge and report the
   agreement, so judge noise is not counted as arm noise (cf. v1 plan §6.1, where the graders
   alone moved arms 2–3 answers).
5. **A question set aimed at Phase 3.** Add strata that the slimming changes:
   - **L0-unique**: a conclusion at the end of a long arc, or a fact predating capture (like
     r02–r04);
   - **L0-trap**: an L0 summary that omits specifics only L2 has (like r07);
   - **L0-absent**: present only in L2 (like r11/r15).

   Aim for ~8 per stratum. The set stays private.

### 6.3 The Phase 3a experiment: ablation before retiring anything

Slimming can be **simulated offline**: filter the frozen L0 snapshot down to bullets of the four
kinds. Use a one-off classifier, hand-checked on a sample. Then run these arms on the same frozen
corpus, ≥6 repeats, paired:

| arm | what it reads |
|---|---|
| `both-full` | today's L0 + L2 |
| `both-slim` | filtered L0 + L2 |
| `both-slim+route` | `both-slim` plus §5.2's tool text and §5.3's citation pointers (simulated in the shim) |
| `l2+handoff` | L2 + handoff-doc search; this is Option C |
| `l2`, `none` | controls |

**Exit criteria:**

- (a) `both-slim+route` is not below `both-full` on the paired CI overall, nor on the L0-unique
  stratum;
- (b) `l2+handoff` is below `both-full` on L0-unique. This confirms C is worse; if it is not, C
  comes back on the table;
- (c) L0-trap improves under `+route`;
- (d) cost per answer of `both-slim+route` ≤ `both-full`;
- (e) `none` = 0 in every repeat.

**Outcome (run 2026-12-05, cairn#339 harness, $12.14 of a $14 cap).** Six repeats per arm; `both`
and `l2` pool the four baseline repeats with two top-up repeats, which the harness refuses unless
`--pool-clients` names the reason (only `log query` changed between the two clients, and every arm
ran `--no-query`). Paired bootstrap over questions, 20,000 resamples, differences in answers:

- (a) **Held only at the edge.** `both-slim+route` − `both-full`: overall −1.33, 95% CI
  [−4.17, +1.50]; L0-unique −1.33 [−3.17, +0.50]. Both point estimates are below full. Plain
  `both-slim` is significantly below full overall (−2.33 [−4.67, −0.17]) and on L0-unique
  (−1.33 [−2.67, −0.17]).
- (b) **Met.** `l2+handoff` − `both-full` on L0-unique: −5.50 [−6.83, −4.00]. C stays off the table.
- (c) **Not shown.** L0-trap under `+route`: +1.00 vs `both-slim` [−1.00, +2.67]; +0.33 vs full
  [−1.17, +1.67].
- (d) **Failed.** $0.0098 per answer for `both-slim+route` against $0.0087 for `both-full` ($0.0091
  against the same-day top-up runs alone).
- (e) **Met.** `none` scored 0 in all six repeats.

The slim artifact cut by the literal rule (operator decision): bullets carrying `OPEN:`/`RESOLVED`
count as `other` and were cut, along with every other non-kind bullet.

**Operator decision (2026-12-05): hold.** The kind check stays advisory (`write.KindEnforcement`
unchanged) and the per-handoff touch write is NOT retired; the warn-now counts keep accruing. The
marker freeze (§8 Q3) shipped independently of this gate: client in cairn#338 and the agent-config repo's skills, pod at
`sha-710d15c`.

**After rollout:** L0 bullets per week fall, with ≥90% of new bullets carrying a valid kind (checked
by `validate`, not sampled), and the next quarterly eval does not regress.

## 7. A note on `log query`

**Evidence** (v1 plan §6.2 on `eval/query-arm`):

- used in 21/48 `l2` runs, 123 calls;
- 28 calls hit the 5 s timeout, mostly unfiltered `LIKE`/`ILIKE` over `log_units.text`;
- no accuracy lift: 8/20 correct with `query`, 9/22 without, on the questions where repeats
  differed;
- no harm either.

The arm's tool text **already** told the model to filter by time or session and offered
`tsv_en @@ websearch_to_tsquery(...)`. It mostly ignored that. So more prose will not fix it.

**[AGENT] Keep, improve deterministically, and do not promote it in skills yet:**

1. **Reject scans before they run.** Run `EXPLAIN` on the statement first. If the plan
   sequentially scans `transcript_units` with no predicate on `at` or `session`, refuse at once
   with a fixed message naming both remedies: bound it by time/session, or use `tsv_en @@`. That
   turns the 28 five-second timeouts into instant, actionable errors. Error text steers a model
   better than tool text.
2. **Measure whether `@@` uses the GIN index through the view.** `log_units` is a
   `security_barrier` view, and the planner only pushes *leakproof* operators below the barrier.
   If `@@` is not leakproof, even a guided full-text query may scan. This is unmeasured; it is one
   `EXPLAIN` on the standby. If it does scan, the fix is a view variant that applies the owner
   filter in a way the planner can combine with the index, re-proved against the escape battery.
3. **Do not raise the timeout as the primary fix.** Memory on the standby is bounded by nothing
   but its sizing (v1 plan §6.2). Longer unfiltered scans cost more and, on this evidence, answer
   nothing new.
⚠ **CORRECTED (2026-12-05, cairn#337): points 1 and 2 above are superseded — do not follow the
`tsv_en @@` remedy.** The pre-flight shipped, but its refusal (400 `query-too-broad`, client exit
12) names a different pair of remedies: bound the statement by time/session, or use `log search`.
Point 2 was answered by a leak, not by an `EXPLAIN`: marking the full-text match functions
(`ts_match_vq`/`ts_match_qv`) LEAKPROOF so `@@` could go below the barrier let a caller probe
another owner's rows, because `TS_execute_recurse` short-circuits `&` and `check_stack_depth`
then acts as an error oracle. Provisioning now sets both NOT LEAKPROOF on every run
(`internal/pgstore/logquery.go`, guarded by `TestAFullTextProbeCannotTellWhetherAnotherOwnerHoldsAWord`
and `TestProvisioningClearsALeakproofMarkOnFullTextMatch`). So `@@` through `log_units` cannot use
the GIN index, and an unbounded full-text query is refused rather than scanned. The route is also
single-user only (`-transcript-single-user`), and the planner statistics exposed by the `EXPLAIN`
pre-flight are accepted under that gate (operator decision, documented in the same file).

4. **Retire criterion.** If after (1)–(2) the §6 eval still shows no paired lift at ≥6 repeats,
   take `query` out of the agent tool text. Keep the verb, since it is cheap and useful to
   operators, and keep the battery.

## 8. Open questions for the operator

1. **Split Phase 3** into 3a (slim by policy, routing, citation pointers) and 3b (a consolidation
   plugin, admitted only if it beats 3a on the eval)? Recommendation: yes.
2. **Retire the per-handoff "record what this session touched" write**, so that `/handoff` writes
   to L0 only when there is a pointer, decision, gotcha or conclusion? Recommendation: yes, after
   the §6.3 ablation passes.
3. **`OPEN:`/`RESOLVED` markers** (334 live): freeze them and move tracking to handoff next-steps
   and HQ tasks, or keep them as an L0 kind? Recommendation: freeze.
4. **Enforce the four kinds in `validate`** (a closed kind vocabulary replacing today's three
   tags), or leave the kind as guidance only? Recommendation: enforce.
5. **Retention.** L0's case for r04-type facts rests partly on the 90-day L2 retention. Raise
   single-user retention (v1 Q4) so fewer facts depend on L0, after measuring growth against the
   quota?
6. **Eval budget**: approve the frozen-snapshot harness change, ≥6 repeats per run, and roughly
   doubling the private question set with the three Phase 3 strata?
7. **Transcript visibility.** Fewer L0 writes means fewer attribution trailers. ⚠ **CORRECTED
   (2026-12-04): this question first said slimming would NARROW who can see a session. That was the
   wrong direction.** A non-owner sees a transcript only if `V` is non-empty and they can read
   EVERY scope in it (`Policy.Visible`), so a scope missing from `V` **widens** who can read it;
   only an EMPTY `V` narrows, to owner-only. And trailers are not the only write half: every client
   write verb (`append`, `put`, `create`, `arc-register`, `memo-send`, `memo-retract`) records the
   scope it resolved in the session's client ledger, which the pod folds into `V` with no L0
   involvement. That ledger is the trailer-independent write source. Measured on one host's capture
   state (4,120 sessions, each instance's own store snapshot): trailers decided `V` for **0** of
   them. Every session with a trailer either already had the trailer's scope from its ledger/headers
   (23) or had `*` and was owner-only regardless (539); none had a trailer as its only non-empty
   `V`. Deriving `V` from repo/arcs instead was measured too, and it would have changed 879 existing
   sessions (872 gain viewers, 7 lose), so it was not taken.
   - **Operator decision (cairn#334, item 2: "decouple first"), resolved:** already decoupled by the
     client write ledger; guards added (`TestEveryWriteVerbLedgersItsResolvedScope`,
     `TestAWriteWithNoTrailerKeepsItsScopeInV`). No session's visibility changes.
8. **`log query`**: approve the `EXPLAIN` pre-flight refusal and the GIN-through-barrier
   measurement, and keep `query` out of skills until an eval shows lift?

## What could not be verified here

- The cause of the write-volume drop (§2.3) and the date of the 1,425-invocation telemetry figure.
- ~~Whether `@@` on `tsv_en` uses the GIN index through the `security_barrier` view (§7 point 2).~~
  Resolved 2026-12-05 (cairn#337): it cannot, because `@@` must stay NOT LEAKPROOF; see §7.
- How much of r07's 0/6 is the strict judge rather than the routing failure. A lenient re-grade of
  those 12 answers would settle it.
- Whether a stronger consolidator would recover r02/r03-type conclusions (§4).
- The store figures cover this host's default instance cache only; the second configured instance's cache was
  not counted.
