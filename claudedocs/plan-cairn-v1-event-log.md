# Plan: cairn v1 — memory as agentic search over an immutable event log

This is a DESIGN DOC. Nothing in it is built. Every claim about today's code was read off
`origin/main` at **`455ef1a`** and carries a `file:line` so it can be re-checked; anything that
could not be checked says so where it stands.

**Decision legend.** **[OPERATOR]** = needs or has an operator decision. **[AGENT]** = this
doc's recommendation, open to review.

**What the numbers are.** Two sources, kept apart:

- **The article** — "The Bitter Lesson for Agent Memory" (hatchery.build, blog). Its numbers are
  its own; this doc quotes its framing and conclusions, not its benchmark tables. Its own caveats
  are carried below: raw-log search costs more inference per query, and its L0/L1/L2 design is
  stated by its authors as **unimplemented and unevaluated**.
- **An internal eval over one operator's session history** — 16 questions in 4 categories, plus
  an earlier 12-question pilot. Only aggregate scores are reported here. No question, answer or
  transcript content is quoted. **The sample is small**: one category is 4 questions per model,
  so a difference of one or two answers is within noise. Treat every eval number here as a
  direction, not a measurement of effect size.

## 1. The problem

cairn captures two things about agent work, and has spent its effort on the wrong one.

- **The curated store** is `<scope>/<entry>.md` files (`internal/store/load.go:374`), each with a
  fixed section shape — `## What it is`, `## Pointers`, `## Nuance / work-history`
  (`internal/store/journal.go:16-20`) and `## Requirements` (`internal/store/requirements.go:23`);
  a closed three-term tag vocabulary (`internal/write/tagvocab.go:60`); dated, attributed
  bullets `[cairn: <identity>/<session>]` (`internal/write/revision.go:44`) carrying a
  `[cb:xxxxxxxx]` citation id (`internal/write/revision.go:99`); writes guarded by `If-Match`
  for replace and `If-None-Match: *` for create-if-absent (`internal/api/server.go:1895-1901`);
  and a client that syncs a whole-store snapshot into a host cache and renders from it with no
  network call (`internal/client/snapshot.go:332`, `internal/client/readstore.go:1-16`). It is
  served by a Go pod AND kept byte-identical to a Python oracle (`server/server.py`, the `cairn`
  script) by three gates: `tests/conformance/`, `tests/dualrun/`, `tests/parity/`.
- **The transcript archive** is what `cairn-capture` uploads: every byte of every Claude Code
  and opencode session, redacted on the host (`internal/capture/README.md:1-12`), stored per
  session on `cairn-ui` (`internal/transcript/archive/`), with 90-day retention and an instance
  quota (`cmd/cairn-ui/main.go:301-304`).

**The archive is the lossless record, and nobody can search it.** An agent reads a transcript
through `Store.Answer` (`internal/transcript/agent.go:1052`), which REQUIRES a session id
(`agent.go:1053-1056`) and then offers a skeleton, a page of records, or one tool call. That is
paging through a session you already know. There is no full-text index and no SQL over
transcripts anywhere in the repository: a `git grep` for `tsvector`, `tsquery`, `fts5`,
`to_tsvector`, `pg_trgm` and `full.text` over `*.go`, `*.py` and `*.sql` returns only
unrelated prose (the phrase "full text" in memo rendering), while the same tool finds the
`CREATE TABLE` statements in `internal/pgstore/migrate.go` (positive control). The only
listing an agent-facing surface has is "my own sessions", metadata only
(`internal/transcript/mine.go:58`).

**Scale.** One deployment measured the archive at about **10 GB over ~2.2k sessions**, against
about **14 MB** of curated entries — roughly **750×** larger. One deployment, one reading.

**Code effort tells the same story.** The curated write/read path (`internal/{write,store,snapshot,
report}`, non-test Go) is ~14.5k lines; the Python oracle (`server/server.py`, `cairn`, `lib/`)
is ~21k lines; the three parity/conformance gate directories are ~22.5k lines. The transcript
read side is one paging API.

## 2. What the article says, and where it transfers

The article frames memory as **encode → consolidate → retrieve**. Its finding: an agent given
only `sessions_list`, `sessions_search` (FTS5), `sessions_read` (verbatim windows) and
`sessions_query` (read-only SQL) over its own raw event log — no encode, no consolidate step —
matched or beat specialised memory systems at a fraction of the cost, and the gap widened as the
model got stronger. Sleep-time consolidation helped weaker models and did nothing for the
strongest. It proposes, without having built it:

- **L0** — a small hot set of materialised facts, each linking to the events it came from, and
  invalidated when a later event contradicts it;
- **L1** — an index of high-scent pointers (snippets, episode summaries) into the log;
- **L2** — the immutable, lossless event log, the source of truth.

### Our own eval agrees on direction

| model | curated only | raw-log only | both |
|---|---|---|---|
| DeepSeek flash | 7/16 | 12/16 | 12/16 |
| Haiku 4.5 | 7/16 | 5/16 | 12/16 |
| *pilot (12 q):* Sonnet | 8/12 | 8/12 | 11/12 |
| *pilot (12 q):* Haiku | 5/12 | 5/12 | 8/12 |

No-tools negative control: **0/32**. Per category, pooled over the two main-eval models (out of 8):

| category | curated | raw | both |
|---|---|---|---|
| facts that live in the curated store | 7 | 2 | 7 |
| episodic ("what happened when") | 1 | 3 | 4 |
| corrected beliefs | 4 | 6 | 8 |
| cross-session | 2 | 6 | 5 |

Raw-log answers with the cheap model cost roughly a tenth per answer of the comparison they
were reported against; the baseline of that ratio is not recorded with the numbers, so treat it
as indicative only.

**What it supports:** "both" never lost to either arm alone by more than one answer, and beat
"curated only" for every model. **What it does not support:** any claim about effect size, or
that the curated layer can go. ⚠ The raw arm searched the **host-local** session files, not
cairn's archive — so it measures the idea, not the system this doc proposes (Phase 1 closes
that gap).

### Where it transfers

- **Retrieval beats ingestion-time curation for a strong model.** Our DeepSeek row and the
  article agree. The structural reason holds here too: the curated layer is written once, by
  whoever happened to be working, under a strict protocol, and loses everything nobody thought
  to write down.
- **Corrected beliefs.** One might expect a curated store to win here, because the wrong belief
  was edited out. **Our eval did not show that**: curated 4/8, raw 6/8, both 8/8. A log holds the
  wrong belief AND its correction in time order; an agent that reads both can say which is
  current. The design must therefore keep event time on every hit (§3.1).

### Where it does not transfer, or only partly

1. **Multi-tenant, scoped sharing.** The article's setting is one agent over its own log. cairn
   shares scopes between principals (`internal/control/README.md:101-126`). A curated bullet is
   a **disclosure boundary**: a person chose to publish that sentence into that scope. A raw log
   has no such choice in it — it holds business detail, personal data and anything a tool
   printed. Visibility is already strict for transcripts (the viewer must read EVERY scope the
   session touched, `internal/transcript/visible.go:141-154`), but search changes the question
   from "may I open this session" to "may I grep everything I may open". And **a redaction
   miss stops being a needle in one file and becomes a search result** (§5).
2. **Weak models need a curated layer.** Haiku scored 5/16 on raw alone, under curated alone
   (7/16), and 12/16 with both. The article reports the same for consolidation. So L0/L1 stay;
   what changes is how they are produced.
3. **The log is incomplete, and that — more than curation quality — is why curated won its own
   category** (7/8 vs 2/8). Some of those facts predate the host-local log. The archive has the
   same gaps and more:
   - it holds only sessions from hosts that run `cairn-capture`, on instances where capture is
     armed (`cmd/cairn-ui/main.go:305-309`; arming is an operator act);
   - each instance has ONE capture owner (`cmd/cairn-ui/main.go:297-298`);
   - retention is 90 days after a session's last upload (`internal/transcript/archive/sweep.go:54-62`);
   - held sessions stay on their host by design (`claudedocs/plan-cairn-plugins.md`, O9).
   The article's L2 is lossless and permanent; ours is neither. A fact older than retention, or
   from an uncaptured host, exists only in L0. That is the strongest reason L0 survives.
4. **Cost and latency.** The article states raw-log search costs more inference per query and
   does not suit latency-sensitive use. cairn's `recall` today is a local render with no network
   call (`internal/client/readstore.go:12-16`). Agentic search is a tool loop. Both are kept.

## 3. Target architecture

```
           agent (CLI verb / client listener / MCP*)
                 │  sessions_list / search / read / query
                 ▼
   ┌──────────── cairn-ui ─────────────────────────────────┐
   │ query layer: caller → control.Resolve → visible set     │
   │   L0  facts (curated store, slimmed, cited)              │
   │   L1  session summaries + arcs (pointers)                │
   │   L2  event index (Postgres) ← derived from → archive    │
   └──────────────────────────────────────────────────────────┘
                 ▲ capture/v1 uploads (redacted on host)
           cairn-capture (per host)
```
\* MCP is on hold by operator decision O7 (§7, Q5).

### 3.1 L2 — the event index

**The archive stays the source of truth.** The index is DERIVED from it and can be dropped and
rebuilt at any time. Nothing is written to the index that is not in the archive, and nothing is
searched that the archive would not serve.

**Store: Postgres, not SQLite FTS5. [AGENT]** Reasons, in order of weight:

1. **Ranking must not leak.** FTS5's `bm25()` weighs a term by its frequency across the WHOLE
   table, so the order of my hits depends on documents I cannot see — a side channel on hidden
   sessions. Postgres `ts_rank` / `ts_rank_cd` score a document from its own vector and the
   query only, so ranking over a filtered set reveals nothing about the rest. (Per the
   respective engines' documented behaviour; to be pinned by a test in Phase 1, not measured
   here.)
2. **No new dependency.** `cairn-ui` already opens Postgres through `internal/pgstore` with
   `github.com/lib/pq` (`go.mod`). A SQLite driver is either cgo or a large pure-Go module, and
   either is a new row in `internal/depspolicy`'s allowlist.
3. **One operational store.** Sessions, invites, team links and memos already live there
   (`internal/pgstore/migrate.go:51-200`); backups and migrations already exist
   (`migrate.go` serialises on an advisory lock).

What Postgres costs: `tsvector` is weaker than a modern BM25 engine for code and identifiers
(stemming mangles them). Mitigation: index each unit with BOTH the `english` config and the
`simple` config (no stemming), and add `pg_trgm` only if Phase 1's eval shows identifier misses.

**Schema (normalised event, one row per classified UNIT, not per record):**

```sql
CREATE TABLE transcript_sessions (
  root            TEXT PRIMARY KEY,         -- session id, the archive's directory key
  owner_kind      TEXT NOT NULL,
  owner_id        TEXT NOT NULL,
  host_label      TEXT NOT NULL,
  runtime         TEXT NOT NULL,            -- claude-code | opencode
  repo            TEXT,                     -- as capture placed it, if any
  first_at        TIMESTAMPTZ,
  last_at         TIMESTAMPTZ,
  v_scopes        TEXT[] NOT NULL,          -- the stored half of V, grow-only
  v_unknown       BOOLEAN NOT NULL,         -- V holds '*'
  summary         TEXT                      -- L1: latest summary-plugin output, if any
);

CREATE TABLE transcript_events (
  root        TEXT    NOT NULL REFERENCES transcript_sessions ON DELETE CASCADE,
  stream      TEXT    NOT NULL,             -- 'main' | 'subagent:<id>' | opencode child id
  seq         BIGINT  NOT NULL,             -- archive record sequence
  unit        INT     NOT NULL,             -- unit index inside the record
  at          TIMESTAMPTZ,                  -- record timestamp
  class       TEXT    NOT NULL,             -- internal/transcript Class
  tool_name   TEXT,                         -- tool-call / tool-result only
  text        TEXT    NOT NULL,             -- bounded copy, see below
  text_bytes  INT     NOT NULL,             -- full size in the archive
  tsv_en      TSVECTOR GENERATED ALWAYS AS (to_tsvector('english', text)) STORED,
  tsv_simple  TSVECTOR GENERATED ALWAYS AS (to_tsvector('simple',  text)) STORED,
  PRIMARY KEY (root, stream, seq, unit)
);
-- GIN on tsv_en and tsv_simple; btree on (root, at) and (tool_name).

CREATE TABLE transcript_index_cursor (
  root TEXT, stream TEXT, indexed_through BIGINT, PRIMARY KEY (root, stream)
);
```

- **Classes come from the ONE classifier** — `ClassifyClaude` and `ClassifyOpencodePart`
  (`internal/transcript/classify.go:175`, `:301`), whose class set is closed
  (`classify.go:34-50`). A second classifier for the index would drift from the reading view.
- **Indexed:** `human-text`, `agent-prompt`, `assistant-text`, `tool-call` (name + input),
  `tool-result`. **Not indexed:** `bookkeeping`, `duplicate`, `binary`, `thinking`
  (open: Q3), `runtime`. A bounded copy of each unit's text (proposal: first 16 KiB) is indexed;
  `text_bytes` says how much more there is, and `sessions_read` fetches the rest from the archive.
- **No content goes into the index that the read path would not show.** The index stores the
  archive's already-redacted bytes; it never re-reads anything from a host.

**Incremental ingest.** The upload path commits records in `Archive.AppendRecords`
(`internal/transcript/archive/archive.go:948`) and blobs in `PutBlob` (`:1078`). After a
commit, the worker enqueues `(root, stream)`. An indexer goroutine in `cairn-ui` reads
`indexed_through+1 …` with `Archive.ScanStream` (`archive.go:1319`), classifies, and upserts
the rows and the cursor in ONE transaction, so a crash re-indexes a suffix rather than leaving
a gap. opencode units are re-read at their last stored version (an upsert on the unit key
covers a changed part). **Backfill is the same path from `seq 0`** over `Archive.Roots()`
(`archive.go:1368`) — one code path, so the backfill cannot index differently from live ingest.
⚠ The worker listener assumes ONE replica (`cmd/cairn-ui/main.go:294`); the indexer inherits
that assumption.

**Deletion and retention.** The archive has ONE deletion cascade, `deleteLocked`
(`internal/transcript/archive/sweep.go:195`), reached by retention, owner delete and
withdrawal. The index row delete goes **inside** that cascade, before the directory is removed;
a failure to delete index rows fails the deletion. Defence in depth: every hit is re-checked
through `Store.View` (§3.3), which returns nil for a deleted root, so an index row that
outlived its session can still not be served. The index has **no retention of its own**: it
lives exactly as long as the archive copy.

### 3.2 Agent tools

Four tools, named as the article names them so prompts transfer:

| tool | does | bounds |
|---|---|---|
| `sessions_list` | visible sessions, filter by time / repo / runtime / host / scope; newest first; each row carries its L1 summary | page of 50 |
| `sessions_search` | full-text over visible events; returns `(root, stream, seq, at, class, tool_name, snippet)` ranked, then time-ordered | 50 hits, snippet ≤ 300 B |
| `sessions_read` | a verbatim window around `(root, stream, seq)` | reuses `Store.Answer`'s page bounds (64 KiB default, 1 MiB max) |
| `sessions_query` | read-only SQL over scoped views | single-user instance only in v1 (§3.3) |

`sessions_read` is NOT new code: it is `Store.Answer`'s records route (`agent.go:1052`) with a
`from_seq`. The new parts are list, search and query.

**Surfaces.** Served on the client listener (`internal/clientapi`), which authenticates
machine tokens only, by type (`internal/clientapi/clientapi.go:14-21`), and already serves the
three transcript read routes (`clientapi.go:447-451`). CLI verbs on the Go client
(`cairn sessions list|search|read|query`), beside the existing `transcript` verb
(`internal/client/cli.go:176`). Go client only — no Python twin (§4). MCP: §7, Q5.

### 3.3 Authorization lives in the query layer, never in the prompt

Rules:

1. **Authority is resolved per request** through `control.Resolve`
   (`internal/control/resolve.go:192`) — the same one function everything else uses. No
   per-session ACL is cached in the index; `v_scopes` is a fact about the SESSION, not about
   any reader.
2. **Two-stage filter.**
   - *Prefilter in SQL*: a session row qualifies if the owner arm holds (`owner_kind/owner_id`
     match an un-narrowed caller, or any caller credential of the owner on a single-user
     instance — `visible.go:88`, `:141`), OR `NOT v_unknown AND cardinality(v_scopes) > 0 AND
     v_scopes <@ $caller_read_scopes`. This mirrors `Policy.Visible` (`visible.go:141-154`),
     including "empty V is owner-only".
   - *Authoritative re-check*: every session a result names is passed through `Store.View`
     (`visible.go:323`) before anything about it leaves. The prefilter is a performance step;
     `View` is the verdict. **The stored `v_scopes` can lag the live `V`**: `View` adds the
     store-wide trailer walk (`WrittenScopes`, `visible.go:177`), and a NEWLY found scope makes a
     session visible to FEWER readers. So the prefilter alone is too permissive, by design of
     `V`, and must never be the last check.
3. **Counts and aggregates are computed only over re-checked sessions.** "N hits" over hidden
   sessions is an enumeration channel.
4. **Non-enumeration.** Absent, hidden and deleted sessions answer `transcriptwire.UnseenBody`
   (`agent.go` uses it for every miss, `internal/transcript/README.md`, "The agent read API"),
   matching the pod's one-body refusal rule (`internal/api/server.go:19-22`). Search never
   reports "matches you cannot see". ⚠ **Honest residual:** timing. A GIN scan touches posting
   lists that include hidden rows before the filter, so latency correlates weakly with hidden
   content. Not closed by this design; bounded by caps, and stated.
5. **Resource caps.** `statement_timeout` (proposal 5 s), result row cap, snippet cap, a
   per-credential rate limit, and `work_mem` set per transaction.

**Free SQL is the hard part, and it is NOT safe to offer on a shared instance by the obvious
means.** The obvious design — a read-only transaction, a restricted role, views that filter on
a per-request setting or temp table — has three holes, per the Postgres documentation (not
measured here; Phase 2 measures them):

- any role can call `set_config()` on a custom setting, so a view filtering on
  `current_setting('cairn.visible_roots')` can be widened by the query itself;
- `SET ROLE` is undone by `RESET ROLE`, so a query on the service's own connection can drop the
  restriction;
- a read-only transaction may still WRITE temporary tables, so a temp-table allowlist built
  on the same connection can be edited.

So, **[AGENT]**: v1 offers `sessions_query` **only on a single-user instance**, on a separate
connection that logs in as a dedicated SELECT-only role with no other grants, where the owner
arm already admits every row and there is nothing to filter. On a shared instance `query` is
refused; `list/search/read` carry the agent there. How (or whether) to open SQL on shared
instances is Q2.

### 3.4 L1 — pointers

- **Session summaries** already exist as derived plugin outputs (`plugins/README.md`, plugin A:
  `cairn-summary`), served only on a `View` (`internal/transcript/README.md`, "Outputs").
  v1 copies the latest summary into `transcript_sessions.summary` at ingest so `sessions_list`
  rows carry scent; the re-check rule applies unchanged.
- **Arcs** — registered efforts with declared scopes and members (`internal/arcs/arcs.go:1-20`)
  — become a `sessions_list` filter. They are pointers, not memory.
- **Write edges** — which session wrote which bullet, read off attribution trailers
  (`internal/touch/touch.go:38-45`) — are the existing link from L0 back to L2.

### 3.5 L0 — curated entries shrink to cited facts

Today an entry is a structured document maintained by a strict per-agent write protocol. In v1
an L0 item is a **fact**: one or two sentences, in a scope, with:

- **citations** — one or more `(root, stream, seq)` events it was derived from (the existing
  `[cb:]` id stays as the fact's own id);
- **valid since** — the time of its newest cited event;
- **invalidated by** — empty, or the event(s) that contradict it, with the time.

**Produced by sleep-time consolidation, not by every agent at write time.** A consolidation
job — an out-of-process plugin like `cairn-summary` (O4: plugins are out of process) — reads
recent sessions, proposes new facts with citations, and for each existing fact in the touched
scopes asks "does anything since `valid since` contradict this?". The deterministic checks
around the model:

1. every cited event exists in the archive (resolved through the index);
2. **every cited event is visible to every reader of the fact's scope** — otherwise the fact
   discloses content its readers could not open. This is the L0 form of the disclosure
   boundary in §2, and it is checked by the same predicate, not by the prompt;
3. a contradiction marks the old fact invalidated; it is not deleted (the log is the record);
4. a fact whose citations have all been swept by retention is kept and marked "source expired"
   — that is exactly the case where L0 is the only memory left (§2, point 3).

Human/agent direct writes stay possible (the existing PUT/POST routes), so a weak-model agent
or a person can still pin a fact by hand.

### 3.6 Unchanged

**Memos** (scope mail, `internal/memo`, `pgstore` memos table), **presence**
(`internal/presence/presence.go:1-8`, ephemeral, one replica) and **plugins** stay as they are.
They are messaging and coordination, not memory. Memos are NOT indexed into L2.

## 4. What v1 removes, keeps, defers

| item | verdict | reason |
|---|---|---|
| Python oracle: `server/server.py`, `cairn`, `lib/` (~21k lines) | **remove** | Its job was to prove the Go port; the Go pod is deployed and the Go client is the default (`AGENTS.md`). Every v1 change to the curated layer would otherwise be written twice. This is the planned P8, brought forward. |
| `tests/conformance/`, `tests/dualrun/`, `tests/parity/` (~22.5k lines), the gzip/tar byte-identity gate between the two pods | **remove** with the oracle | They compare two implementations; with one, there is nothing to compare. ⚠ Keep the Go-side ledgers (`api.DeclaredRoutes()`, `cairn -verbs`, `-exit-codes`) and the LIVE half of `tests/test_flake_image_matches_dockerfile.py` (`AGENTS.md` says split it, never delete it). Follow the P8 retirement ledger in `tests/parity/README.md`, which is a list of decisions, not a delete script. |
| 4-section entry shape (`journal.go:16-20`, `requirements.go:23`) | **demote** | The reader keeps parsing existing entries. New L0 facts do not need the shape; the "🔴 NO <heading>" badge (`internal/report/prose.go:41-51`) stops applying to them. |
| Closed tag vocabulary (`tagvocab.go:60`) | **remove** from the write path | Three terms that restate scope; search and scope do the job. Low cost to keep, so this is a simplification, not a fix. |
| Strict append protocol: dated bullet opener, near-duplicate detection | **demote** | Consolidation writes facts; agents are no longer told to append on every session. |
| Attribution trailers `[cairn: identity/session]` and `[cb:]` ids | **keep** | The trailer walk is ONE write input to every transcript's visibility set `V` (`visible.go`, `WrittenScopes`). Removing a trailer WIDENS transcript visibility (`V` is "every scope must be readable", so a smaller `V` admits more readers; only an empty `V` narrows) — unless the scope is in `V` another way. ⚠ **Corrected 2026-12-04:** this row called the trailer walk THE write half. The client write ledger is a second, trailer-independent one: every write verb records its resolved scope, and the pod folds it into `V`. Measured on one host, trailers decided `V` for 0 of 4,120 sessions. Pinned by `TestEveryWriteVerbLedgersItsResolvedScope` and `TestAWriteWithNoTrailerKeepsItsScopeInV`; see the Phase 3 doc §8 Q7. Trailers stay as an extra, grow-only input. `[cb:]` becomes the fact id. |
| `If-Match` / `If-None-Match: *` writes | **keep** | Small, correct concurrency control; consolidation needs it more, not less. |
| Whole-store snapshot + host read-through cache | **defer** | Still the offline, zero-network recall path (`readstore.go:12-16`); L0 shrinking makes it cheaper. Revisit once agents use `sessions_*` routinely. |
| Control journal, `control.Resolve`, scope authz, non-enumeration | **keep** | The whole query layer stands on it. |
| Host redaction (`internal/redact`), pod re-check | **keep**, becomes load-bearing | §5. |
| `cairn-capture`, worker listener, archive | **keep** | It is L2. |
| Memos, presence, plugins, arcs | **keep** | §3.6, §3.4. |

## 5. Redaction becomes load-bearing

**Today** a secret the redactor misses is stored (accepted by operator decision O17) and sits in
one session's files, readable by paging to it. The redactor's last measurement on a fresh
held-back set was **157/190 leaks caught (82.6%), 18/175 clean lines damaged**, under the 90%
floor that was its original arming gate (`internal/redact/README.md`, "The gate FAILS").
Misses cluster in a secret in prose (11 of 15 missed), a PIN (9 of 10), a positional argument in
code (6 of 12); and secrets that are neither named nor random-looking are invisible to every rule
("What no rule here can see").

**With search, a miss becomes a query result.** `search "password"`, a regex in SQL, or a
search for a known token prefix turns "a needle somewhere in 10 GB" into "the first page of
hits". The threat model changes in three ways:

| threat | single-user instance | shared instance |
|---|---|---|
| T1: missed secret is found | the owner finds their own secret — no new reader | any principal whose scopes cover a session finds secrets they would never have paged to |
| T2: confidential non-secret content (business detail, personal data) | unchanged | grep across every visible session; redaction never covered it |
| T8: prompt injection in transcript text | own text into own agent | another person's transcript text enters MY agent's context through search hits |

**Single-user instances can go first** (the owner can already read every byte; search adds no
reader). **Before L2 search opens on a shared instance, all of these must hold:**

1. **Index less than the archive.** `tool-result` bodies are not indexed on shared instances (Q3)
   — the archive's own plan expected arming to mean "capture less, especially raw tool output"
   (O16). Tool results stay readable by `sessions_read` under `View`, but not searchable.
2. **A second redaction pass at index time** with the same rule table, so a rule added after
   capture applies to the searchable copy. (Stored bytes predating a rule are a stated residual
   today.)
3. **The held-back measurement is re-run against INDEXED text**, recorded, and reviewed by the
   operator. It is a measurement, not a gate — matching O17 — but it must exist before the
   decision.
4. **Per-session and per-scope opt-out of indexing**, owner-controlled, honoured in the
   deletion cascade.
5. **Search hits are delimited as untrusted data** in every tool response, and snippets never
   carry text the `View` re-check did not approve.
6. **An authz mutation battery** (§6, Phase 4) is green, with each guard proven reachable.

## 6. Migration, in phases

The eval becomes a **regression gate**: the question set stays private and off-repo; the harness
and a synthetic question set live in the repo; the gate's result line is aggregate scores per
arm and model, plus the no-tools negative control, which must stay at 0. Each phase names its
exit criterion.

| phase | what | exit criterion (measurable) |
|---|---|---|
| **0 — harness** | Port the eval harness: arms (L0 only, L2 only, both, none), pluggable models, synthetic fixture world. | Synthetic set runs green in CI; on the private set it reproduces the recorded baseline within ±1 answer per arm per model; no-tools arm = 0. |
| **1 — L2 single-user** — *closed on ordering, 2026-12-03 (§6.1)* | Index schema, ingest, backfill, deletion inside the cascade; `sessions_list/search/read`; CLI verbs on the client listener. Single-user instances only. | (a) per stream, indexed units = classifier output over the archive (count both, report the pair); (b) a deleted or swept session returns `UnseenBody` from all four tools — test shown RED before the cascade change; (c) a ranking test proves `ts_rank` order is unchanged by adding hidden rows; (d) eval, RELATIVE over N repeats of one run (`gate --compare`; the operator's choice, replacing absolute scores): mean(l2) ≥ mean(memlog) − (max − min of memlog within the run), mean(both) ≥ mean(l0), and the no-tools arm = 0 in every repeat — measured in §6.1. |
| **2 — SQL, single-user** — *built; the live verb answered the 2026-12-04 eval; battery met; eval run — no measurable lift (§6.2)* | `sessions_query` on a SELECT-only login role, caps. Shipped as `cairn log query SQL [--json]`. | An escape battery — `set_config` on any setting, `RESET ROLE`, temp-table writes, multi-statement, `pg_sleep` beyond the timeout, reading any table outside the views — each refused, each shown to succeed on a deliberately weakened role (positive control). Eval not lower than Phase 1. |
| **3 — L0 slim + consolidation** | Fact shape, citations, invalidation; consolidation plugin; agents stop the per-session append ritual. | 100% of new facts cite ≥1 event visible to every reader of their scope (checked, not sampled); seeded contradictions in a synthetic world are marked invalidated; eval "curated-store facts" category stays ≥ 7/8 pooled and weak-model "both" does not drop. |
| **4 — shared instances** | §5's six preconditions; a materialised, refreshed trailer-walk result so `View` re-checks are cheap at list scale. | Authz battery: each prefilter clause and the re-check mutated one at a time, each caught by its OWN failing test; identical bodies for absent/hidden/deleted across all tools; held-back re-measured on indexed text and recorded; operator decision recorded. |
| **5 — deletions** — *executed on `chore/delete-python-oracle` (§6.3); after the Stage 2 client-JSON work (#326) merged; merge-ordered after the consumer port* | §4's remove rows. Independent of 1–4; can run in parallel. | CI green with the oracle and its gates gone; the P8 retirement ledger has a disposition per row (§6.3); `leakscan` still passes with both controls. ⚠ One §4 row was NOT taken as written: `tests/conformance/` was KEPT, not removed — its Go half is the HTTP contract gate, and the goldens recorded from the oracle were FROZEN as a fixed corpus rather than deleted (§6.3). |

### 6.1 Phase 1 outcome — closed on ordering, 2026-12-03

Criterion (d) was run against the deployed L2 index with `gate --compare` (`tests/memeval/`): the private
16-question set, DeepSeek flash on all five arms, 3 repeats each. The `l2`/`both` arms read the live index
through a wrapper clamping every read to the private set's corpus cutoff (search and list forced to
`--until` the cutoff; `read` only for sessions that ended before it), proved first with a negative control
(question-specific tokens: hits unclamped, none through the clamp) and a positive one (pre-cutoff
provenance sessions still found and readable). The same 240 answers were graded three ways; no answering
run was repeated. Correct answers out of 16, mean over the repeats (min–max):

| arm | lenient LLM judge | strict LLM judge | key-fact rubric (experimental) |
|---|---|---|---|
| `l0` (curated) | 7.33 (6–8) | 5.67 (4–8) | 8.67 (7–10) |
| `l2` (cairn log) | 6.67 (5–9) | 4.67 (2–8) | 7.00 (7–7) |
| `both` | 12.67 (12–14) | 10.33 (10–11) | 12.33 (12–13) |
| `memlog` (external raw log) | 9.00 (6–11) | 8.00 (7–9) | 9.67 (7–11) |
| `none` (no tools) | 0.33 (0–1) | 0 (0–0) | 0.67 (0–1) |

The lenient judge passed its four control classes but credited a fabricated no-tools answer; the strict
judge (validated with the added `plausible_wrong` class) was hand-checked as over-penalising correct
answers that omit minor details; the rubric passed all six control classes and was hand-checked as wrong
on every record read where it disagreed with both judges (it is marked experimental in the harness).

**What all three graders agree on — the ordering:** curated + search (`both`) is best by a wide margin;
search alone through cairn (`l2`) trails the external raw-log reader (`memlog`); the no-tools arm is at or
near 0. `both` beat `l0` under every grader.

**Criterion (d) was NOT met as a formal gate.** Its clauses — `l2` ≥ `memlog` − spread, `both` ≥ `l0`,
`none` = 0 — come out PASS or FAIL depending on the grader (strict: `l2` fails clause 1; lenient and
rubric: `none` > 0 in a repeat), because the grading instrument moves an arm by 2–3 answers between
graders, which exceeds the margins the gate decides on. The numbers above are a measurement of the
ordering, not of those margins.

**Decision (operator, 2026-12-03): close Phase 1 on the ordering result.** A formal relative gate waits on
a grader whose noise is below the margin it gates.

### 6.2 Phase 2 — built; the battery is met; the eval shows no measurable lift

**The guarantee, as implemented** (`internal/pgstore/logquery.go`; `internal/transcript/README.md`, "The L2 SQL
route"). `cairn log query` runs ONE statement as a dedicated role on a **read-only physical standby** (operator
decision on #328). The role:

- holds SELECT on two views and nothing else outside the catalogs;
- is a member of no role and has no CREATE or TEMP;
- cannot execute `set_config`, the advisory locks, `pg_notify`, the backend-signal functions or the SPI functions
  (`*_to_xml*`, `ts_stat`, `ts_rewrite`);
- defaults to read-only, 5 s and a 256 MB temp-file limit.

The views are security barriers whose definitions filter on the one owner as a literal. The statement runs as a
subquery through one Parse, in `BEGIN READ ONLY`, always rolled back, on a connection per request. It is capped
at 1,000 rows and 1 MiB.

Provisioning is a one-shot operator mode against the PRIMARY (`cairn-ui -provision-log-query-role`). It is not a
migration, for three reasons: roles are cluster-wide, the password is a secret, and the PUBLIC REVOKEs need a
superuser. It grants the revoked functions back to the main role, named by the REQUIRED `-log-query-main-role`,
so `cairn-ui` never needs to be one. It never migrates, and it refuses to take over an existing role it did not
create. `cairn-ui` only verifies — when the route comes up and every 60 s while it serves — and it refuses a
query connection on its own server unless `-log-query-allow-shared-primary`.

🔴 **Any SQL-verb failure disables only the verb**: a 503 with the reason, a loud line per state change, and a
backoff re-verify. Only an unparseable DSN refuses to start.

🔴 **Memory is not bounded by any layer**: isolation confines the blast radius to the standby, and the standby's
limit is the operator's sizing decision.

**Why the view is search's guarantee here and only here:** aggregates name no session, so there is nothing for
`Store.View` to re-check. Under the single-user policy `View` admits every credential of the uploader for every
session the archive holds, so the owner filter IS the verdict, save a deletion in flight. On a shared instance it
would over-serve a narrowed credential (owner-only sessions) and could not express the scope arm.

**Exit criterion, battery half — met in the Postgres tier:** 33 escapes, each refused by the production executor
over the role as the operator mode provisions it, and reached by a weakened one (a superuser twin, or §3.3's
service-login-plus-`SET ROLE`). Each of the layers a row names refuses it alone (67 single-layer refusals). `LOCK`
is NOT refused by `READ ONLY` alone, and `NOTIFY` not by the role.

**Exit criterion, eval half (R9) — measured: `query` added no measurable lift.** The `l2` and `both`
arms now offer `cairn log query` (verb table and tool text in `tests/memeval/arms.py`: the two views and their
columns, the 5 s timeout, read-only over the caller's own sessions, not repo-scoped). Everything else was held to
the 2026-12-03 re-run of §6.1's setup (3 repeats, `gate --compare` PASS): the same private 16-question set, prompt
profile, harness code (`tests/memeval/` unchanged from that run but for `arms.py`), DeepSeek flash, the strict Haiku
judge (thinking 512) under the same validation, and the 2026-12-01 corpus clamp. Correct answers out of 16:

| arm | 2026-12-03 (no `query`) | 2026-12-04 (`query` offered) |
|---|---|---|
| `l0` | 5, 6, 6 → 5.67 | 6, 7, 6 → 6.33 |
| `l2` | 8, 9, 9 → 8.67 | 5, 10, 7 → 7.33 |
| `both` | 11, 11, 6 → 9.33 | 10, 10, 8 → 9.33 |
| `memlog` | 4, 7, 10 → 7.00 | 10, 8, 8 → 8.67 |
| `none` | 0, 0, 0 | 0, 0, 0 |

`gate --compare` on the new run: **PASS** (`l2` 7.33 ≥ `memlog` 8.67 − 2; `both` 9.33 ≥ `l0` 6.33; `none` 0 in every
repeat). `gate --baseline` (Phase 0 spread) also passes. The `l2` mean is 1.33 lower than the day before, inside
its own new spread (5–10); the two arms that did NOT change (`l0`, `memlog`) moved +0.67 and +1.67 between the
days, so the day-to-day drift is at least as large as the difference. Read: **no measurable lift, and no
measurable harm**, at 3 repeats.

Use: the model ran `query` in 21 of 48 `l2` runs and 11 of 48 `both` runs — 123 calls: 87 answered (9 with 0
rows), **28 hit the 5 s statement timeout** (mostly `ILIKE`/`LIKE` scans over `log_units.text` without a time or
session filter), 6 SQL errors (wrong column or type) and 2 commands the runtime's wall refused. Within the
questions where some repeats used `query` and some did not, the correct rate was the same (8/20 with, 9/22
without). Per-question results stay in the private results directory.

Held equal across the two days, and how: the client is built from `main` (4000d33), which has #329's repo-scoped
`log list|search`; the private clamp passes `--all-repos` whenever the model gives neither `--cwd` nor
`--all-repos`, which reproduces the earlier client (no repo filter) — measured: three queries, 20 hits each,
identical hit lines — and drops the new stderr coverage line. `query` goes through the same clamp: the model's
SQL runs under CTEs named `log_sessions`/`log_units` that keep only pre-cutoff rows (`first_at` before it, with
`last_at` capped; `at` before it), and a schema-qualified view or any `transcript_*` relation is refused.
Controls: a post-cutoff-only phrase found 15 times directly and 0 through the clamp; pre-cutoff counts identical
both ways (787,802 units; 3,396 sessions). Not held: the curated store the `l0` arm reads
offline (the host's cache, not pinned) and the day.

**Open from the #328 sandbox audit:** finding 🟢 7, recorded as open by the coordinator. Its text was not in this
branch's context; it is in the audit report.

### 6.3 Phase 5 outcome — the P8 retirement ledger, row by row

The ledger lived in `tests/parity/README.md`, which is deleted with that directory; its dispositions are
recorded here so they outlive it. "Frozen" below means: recorded from the retired Python implementation at
`ec1b756b15ea37469124c635d0d82f6e10d57899` (the last commit that had it), kept as a FIXED contract, pinned
by digest, and never re-recorded from Go (that would make the test agree with itself).

| ledger row | disposition |
|---|---|
| `tests/parity/` (harness, world, hostile, README) and the `parity` CI job | **deleted** — with one client there is nothing to compare. |
| `tests/dualrun/` (~2,900 lines), `tests/test_dualrun_harness.py`, the `dualrun` CI job | **deleted** — its second arm, `server/server.py`, is gone, so it cannot run. The audit-record `ts=` spelling guard was already Go-side (`internal/api`) and is untouched. ⚠ The two things the row asked to re-home were NOT re-homed: the mode-2 store generator (`genstore.py`) is deleted with the harness, and the "byte-identity is scoped to the uncompressed tar" lesson survives only as history in `server/README.md`. |
| `internal/store/pyoserror.go` | **kept** — live code reached from `internal/client` and `internal/doctor`. Decision: the CPython `[Errno N] …: '<path>'` spelling stays as the documented error contract; nothing re-records it. |
| `tests/test_go_client_ledgers.py`'s cross-client tests | **re-pointed** — the verb set and the routes are compared with `testlib/capability_ledger.LEDGER` (and the routes also with the conformance corpus), read out of the running binaries; the cross-client exit-code equality is deleted; `test_the_go_clients_exit_codes_keep_the_shared_set_at_0_and_9` **kept** as is. |
| residual 7 and `test_the_GO_ONLY_ledger_flags_are_exactly_the_declared_set` | **decided: public surface.** `-verbs` / `-exit-codes` are documented in `README.md`; the guard is re-pointed (no third single-dash flag may answer 0 undeclared), no longer a divergence check. |
| the Python half of the client READ LEDGER (S11) | **deleted** (`lib/read_ledger.py`, `tests/test_read_ledger.py`). `env_pin.READ_LEDGER_ENV` was not re-homed: `testlib/env_pin.py` had no consumer left and is deleted; the one remaining pytest driver of the client (`tests/memeval/world.py`) runs it under `env -i` with an explicit environment, which carries no session id. `internal/client/readledger.go` and its tests are untouched. |
| the `go_only` declaration machinery (residual 11) | **folded, not dropped** — every route, verb, row and golden stays; only the mark goes (`requests.json`, `capability_ledger`, the flake's `want-go-only*.txt` merged into one list each, `checkRouteLedger`'s go-only branch). `cases.load_corpus` refuses any unread row key, so the mark cannot linger. |
| the 31 narrower parity rows | **deleted** with the harness. |
| `testlib.capability_ledger.cli_verbs_from_parser`, `testlib.cairn_source` | **re-pointed, not deleted** — the ledger is asserted against `cairn -verbs` / `cairn-server -routes`; `cairn_source` (an AST reader of the Python script) is deleted. |
| `packages.cairn`, `checks.client-resolves-its-lib`, the `lib/` rule in `AGENTS.md` | **deleted** — both conditions met (default flipped earlier; `packages.cairn` now gone). `apps.cairn` and `packages.server-image` (+ its `cairn-store` publish leg) go too. |
| `report_json`'s key `"tasks"` | **deleted** with `lib/subsystem_recall.py`. The naming decision it deferred was taken by the Go client's `--json` document (Stage 2), which spells the field `refs`. |
| residuals 3, 4, 5, 6 | **deleted** with the table. Residual 3's ULP property remains measured by the frozen reader fixture (`st_mtime_hex` per entry). ⚠ The four unreadable-entry/scope-dir parity rows are gone with the harness. Replaced by Go tests through the CLI entry point: `internal/client`'s `TestAnUnreadableEntryIsReportedWithTheORACLESSentenceAtExitThree` (`validate` AND `recall`, unreadable entry) and `TestAnUnreadableScopeDirectoryIsReportedWithTheReadersSentenceAtExitThree` (both verbs, mode-000 scope directory: exit 3, the store-wide sentence, the CPython-spelled tail naming the directory); the env-alias deprecation line on stderr is `TestAnEnvironmentAliasIsAnnouncedOnStderrByTheCLI`. Each mutation-checked (scope-dir read error swallowed; the alias sweep removed from `Run`; the sink pointed at stdout; the raw Go error in the sentence — 4/4 killed). |
| residual 9 and its two paragraphs | **declarations deleted, behaviour kept** — `internal/client/verbs.go` (`opts.Ref` literal) and `snapshot.go` (literal prefix) now state the rule, not a divergence; the `fnmatch`/`filepath.Match`/`HasPrefix` measurement is re-homed in `snapshot.go` as a property of the matchers. |
| the Python half of the closed `tags:` vocabulary | **deleted**; `tests/test_tag_vocabulary.py` keeps the hand-typed `DECLARED`/`DECLARED_REFUSAL` literals against `internal/write`; the four `put-*-tag-*` goldens are in the frozen corpus. |
| the Python half of the CITATION ID | **option (a): kept the fixture, relabelled it a frozen contract** — `internal/store/citationid_test.go`'s header says so; `tests/test_citation_ids.py` pins the file's sha256; the generator is deleted. `internal/store` and `internal/pytext` untouched; `internal/pytext/testdata/decode_replace.json` is NOT frozen (it records the interpreter, still regenerated). |

Beyond the ledger: the conformance corpus's oracle-recorded goldens are frozen (124 after the #327 audit deleted the four never-compared `oracle_only` rows; count + digest,
`tests/conformance/README.md`); the reader fixture and the marker-sweep fixture are frozen the same way; the
seed tests and the CPython `re.I` sweep were split out of deleted files rather than dropped; the env-alias
removal anchor moved from "`packages.cairn` is retired" (met) to a CHANGELOG-announced release, aliases still
working (`internal/envalias`'s package doc names the next step).

## 7. Open questions for the operator

**Decided 2026-12-03.** The operator answered Q1, Q3, Q6, Q7 and Q8 directly and chose the scope
"Phase 0 + 1 now"; Q2, Q4 and Q5 were not put to the operator and take the recommendation below as
the working decision until revisited.

| # | decision |
|---|---|
| Q1 | **Postgres** `tsvector`, in the `cairn-ui` database. |
| Q2 | **No SQL on shared instances in v1** (recommendation, not asked). |
| Q3 | **Index user/assistant text and bounded tool results; skip thinking.** Single-user only until Phase 4. |
| Q4 | **Keep 90 days** for now (recommendation, not asked). |
| Q5 | **Keep the MCP hold (O7)**; CLI verbs + client listener only (recommendation, not asked). |
| Q6 | **Retire the oracle** — decided, executed as Phase 5 in its own PR, not inside Phases 0–1. |
| Q7 | **Leave existing entries readable; no mass migration.** |
| Q8 | **Arm capture on every host the operator runs agents on**, and record coverage beside each eval run. |

The questions as originally posed, with their recommendations:

| # | question | recommendation |
|---|---|---|
| Q1 | Postgres `tsvector` or SQLite FTS5 for L2? | **Postgres** (§3.1): no corpus-wide ranking stats to leak, no new dependency, one store. |
| Q2 | Free SQL on shared instances: never, a structured query DSL, or SQL parsed down to one SELECT over approved views with an allowlist of functions? | **Not in v1.** Ship list/search/read on shared instances; decide after Phase 2's escape battery shows how much SQL actually adds over search in the eval. |
| Q3 | Index `tool-result` and `thinking` text? | Single-user: index tool results (bounded), skip thinking. Shared: index neither. |
| Q4 | Retention. The article's L2 is permanent; ours is 90 days. Raise it? | On single-user instances, raise to an operator-chosen period after measuring growth against the quota for a month; keep 90 days on shared instances. L0 covers what expires. |
| Q5 | MCP surface: O7 put an MCP server on hold. Lift it for these four tools? | Keep O7 for now; ship CLI verbs + client listener. An MCP wrapper is thin and can come later without changing the query layer. |
| Q6 | Retire the Python oracle as part of v1 (P8 now)? | **Yes.** It doubles the cost of every curated-layer change v1 makes. |
| Q7 | Existing curated entries: migrate to facts, freeze, or leave? | **Leave readable, no mass migration.** New knowledge arrives via consolidation; old entries are rewritten only when consolidation touches their scope. |
| Q8 | Capture coverage: arm capture on every host the operator works on? | Yes, before claiming L2 covers anything; record a coverage number (hosts and sessions captured vs. sessions run) beside each eval run. |

## 8. Risks

1. **The evidence base is small.** 16 + 12 questions, one operator's history. The article's
   L0/L1/L2 design is, by its authors' account, unevaluated. Phase gates are the mitigation;
   do not delete the curated layer on these numbers.
2. **Redaction misses become discoverable** (§5). Measured catch rate 82.6% on a held-back set.
   Single-user first is the containment.
3. **Visibility drift between index and `V`.** The stored `v_scopes` can be narrower than live
   `V`; a prefilter-only query would over-share. Mitigated by the mandatory `View` re-check — and
   that re-check's cost (a whole-store walk per session outside the owner arm, `visible.go:173-178`)
   is unmeasured at list scale. Phase 4 must measure it before shared instances open.
4. **Prompt injection reach widens** from "the summariser" to "every agent that searches".
5. **SQL sandbox escape** (§3.3). The three holes listed are from documentation, not measured.
6. **Index size and ingest load are unmeasured.** 10 GB of archive is not 10 GB of indexed text
   (bookkeeping, binary and duplicates are excluded; units are bounded), but nobody has counted.
   Phase 1 reports index bytes per archive byte.
7. **Single replica.** The worker and presence already assume one `cairn-ui` replica; the indexer
   adds to that.
8. **Cost and latency.** A tool loop is slower and dearer per question than a local `recall`.
   The cheap-model ratio is encouraging but its baseline is not recorded.
9. **Timing side channel** on hidden sessions (§3.3 point 4) — stated, not closed.
10. **Removal regret.** Deleting the oracle and its gates loses a differential instrument.
    Mitigation: P8's ledger is followed row by row; the Go-side ledgers stay.

## What could not be verified here

- The article's benchmark figures (read, not reproduced).
- The internal eval's numbers (supplied as aggregates; the harness is not in this repo yet).
- The archive-size figure (one deployment's measurement, not re-measured).
- Postgres behaviour claimed in §3.1 (ranking) and §3.3 (the three SQL holes): from
  documentation, each assigned to a phase that must measure it.
