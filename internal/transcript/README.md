# internal/transcript

The classification table for session transcripts (Claude Code JSONL, opencode export documents),
the synthetic world it is tested against, and — since S4 — the ONE visibility predicate and the
collapsed reading model the browser surface renders. `claudedocs/plan-cairn-plugins.md` is the plan.
`internal/ui` is the importer; the capture agent imports only `scopeuse`.

## What is here

| file | what |
|---|---|
| `classify.go` | decision 17's ONE table: declared record/block/part types, their key sets, and the class each UNIT takes (`ClassifyClaude`, `ClassifyOpencodePart`) |
| `testdata/synthetic_world.json` | written by `tests/transcripts/gen.py` — regenerate and diff, never hand-edit |
| `classify_test.go` | the shape ledger (both directions), its comparator's own control, and decision 17's rules over literal records |
| `archive/` | S3's transcript STORE on `cairn-ui` (decision 15): per-session directories, CAS append, frames, ownership, the refusing re-check, quota, retention, plugin outputs (`outputs.jsonl`, capped by running totals) and — since S6 — the ONE deletion cascade (`deleteLocked`: retention, the owner's delete and `Withdraw` all end there, each journaled). Written only through `internal/worker`, whose upload routes are DISARMED unless `cairn-ui -arm-transcript-capture` (O16). Since S4 it derives the READ half of a session's visibility set itself, through `scopeuse`, over every record and text blob it stores |
| `visible.go` | S4: `Visible` (decision 4), `VisibilitySet` and the whole-store `WrittenScopes` walk (decision 3), and `Store.View` — the only way a stored session's content leaves this package |
| `plugin.go` | S5/S6: the PLUGIN's way out (`Store.ForPlugin`, `Store.ForPlugins` — `Visible` REPLACED by the caller's toggle fold, never skipped, and asked ONCE over the whole set: there is no shortcut on the stored half), `Store.ViewsWithOutputs` (the viewers' views of many sessions that hold a plugin output, one walk at most — what a session row's derived line is read through), `View.Outputs`, and `Store.Delete` (the OWNER arm's deletion, which cascades) |
| `mine.go` | S7: `Store.Mine` — the viewer's OWN stored sessions for "My sessions", newest upload first: the owner arm alone, metadata only |
| `read.go` | S4: the collapsed reading (decision 18) — turns of classified items, at most 50 turns and 1,000 items a page (ending at a turn boundary), child streams nested under the call that spawned them |
| `agent.go` | S8: the agent read API (decision 17) — `View.Skeleton`, `View.Page` (two views, filters, ranges, a byte bound), `View.Tool`, and `Store.Answer`, the ONE entry point both listeners serve it through. Its spellings are `internal/transcriptwire`'s |
| `index.go` | v1 Phase 1: the L2 SEARCH INDEX's units (the ONE classifier's, Q3's classes, bounded excerpts), the `Index` interface `internal/pgstore`'s `TranscriptIndex` implements, and the `Indexer` (live ingest and backfill, one code path) |
| `logsearch.go` | v1 Phase 1: `Store.AnswerLog` — the `log list` / `log search` answers, every session re-checked through `Store.View`, gated by `Store.LogEnabled` |
| `logquery.go` | v1 Phase 2: `Store.AnswerQuery` — the `log query` answer through the query role (`pgstore.LogQuerier`), gated by `Store.QueryEnabled` |
| `transcripttest/` | a fixture archive for tests in this package and `internal/ui`; nothing that ships imports it |

`tests/test_transcript_fixtures.py` refuses a stale world and any date outside the year 2000.

## The claims, and their scope

- **The table pins the GENERATOR, and the generator pins the key sets measured on ONE host** at
  Claude Code 2.1.289 and opencode 1.18.29 (plan R1–R3). A real session can carry a type neither
  has seen; it classifies `unknown` — shown and counted, never dropped.
- **Units, not records.** A `tool_result` block inside a `user` record is a tool result; text
  beside it is runtime; only a `text` block (or string content) of a `user` record with no tool
  result, no `toolUseResult`, and neither `isMeta` nor `isCompactSummary` is `human-text`.
- **An agent's prompt is not a user message.** A sidechain `user` record (every record of a
  subagent file) and an opencode CHILD session's `user` text are `agent-prompt`; `human-text` is
  only what a human typed into a ROOT session. `synthetic: true` opencode text is `runtime`.
- **`binary` is a display label.** Under operator decision O12 binary content ships; the class
  says where it sits (an `image` item, `toolUseResult.file.base64`, an opencode attachment or
  `file` part) so a renderer can collapse it.

## Visibility and reading (S4)

- **One predicate.** `Visible(viewer, meta, V)`: the OWNER (an un-narrowed credential whose
  `(Kind, ID)` uploaded the session), or a viewer who reads EVERY scope in a non-empty `V`. `*`, a
  name the viewer's authority does not hold under any verb, and an empty `V` are owner-only.
- **Single-user instances (`cairn-ui -transcript-single-user`, off by default).** The store's
  `Policy{SingleUser: true}` widens the owner arm of the CONTENT predicate (`Policy.Visible`, which
  `Store.View` and `Store.ViewsWithOutputs` ask) to ANY credential whose `(Kind, ID)` uploaded the
  session, narrowed or not — so the owner's agents read owner-only sessions too. Another principal's
  narrowed credential, a matching display name and a matching id under another kind are unchanged.
  Ownership (`Mine`, `OwnedBy`, `Delete`) still requires an un-narrowed owner. `V` is recorded
  exactly as before, so turning the flag off restores the multi-user answer with no migration.
- **`V` only grows.** `W_trailer` (every scope in the STORE where a trailer names the root or one of
  its child sessions — never the viewer's readable set, which would make "every" vacuous), plus what
  the pod derived and what the agent declared. A scope with an entry the walk cannot scan counts as
  written.
- **`Store.View` returns nil for absent, refused and not-a-session alike**, the Store's archive is
  unexported (`NewStore`), and a `View` reads each stream only up to where it stood when the View was
  decided — so a caller cannot render the three differently, read a record without asking, or be
  served a record uploaded after the verdict.
- **The reading classifies UNITS.** A `tool_result` block inside a `user` record is a tool result;
  the `toolUseResult` copy is counted, not shown. An opencode stream is read at each unit's LAST
  stored version.
- **"My sessions" lists ownership, never visibility (S7).** `Store.Mine` keeps a stored session iff
  the ownership arm holds — `(Kind, ID)` and un-narrowed, on every instance — and reads no `V`, so a
  reader who can open somebody else's session never sees it listed as theirs, and a narrowed
  credential lists nothing. It returns metadata only; content still leaves through `View`.
- **Read-time bounds only:** `TurnsPerPage` (50), `ChildItemCap` (200), `CollapsedBudget` (2 MiB of
  collapsed content a page; user messages and assistant text are never charged).

## The agent read API (S8)

- **One entry point, two listeners.** `Store.Answer(viewer, route, query)` is what `internal/ui`
  (`/transcript/{skeleton,records,tool}`) and `internal/clientapi` (`/client/v1/transcript/…`, what
  `CAIRN_UI_URL` names and the `transcript` verb asks) both serve. It asks `Store.View` first; every
  miss after that — no transcript, a refused viewer, a stream, record or call not there — is ONE body,
  `transcriptwire.UnseenBody`, which is the client listener's own `not-found`. A malformed parameter
  is a 400 naming it, decided from the query alone before the predicate.
- **The views.** `conversation` (the DEFAULT) leaves each bookkeeping record out as a placeholder
  naming its class, type and size, and strips the duplicate `toolUseResult` FIELD, naming its size;
  every other member keeps its VALUE's stored bytes and its order (its key is re-encoded), and a key
  present twice is removed twice. `raw` is the stored bytes, byte-exact — the
  page is encoded by hand, because `encoding/json` compacts a raw message and escapes `<`, `>`, `&`
  in it. An unrecognised view is REFUSED, never defaulted. `ParseView` and `View.Page` are what the
  plugin route (S5) and the summary plugin (S9, `view=conversation`) are meant to read through.
- **The bounds.** A page is at most `max_bytes` (64 KiB default, 1 MiB ceiling) of encoded records
  and always carries its first record WHOLE, however large, with `next_seq` naming the next — never
  split. A tool answer carries one byte range (64 KiB default, 1 MiB at most) of its result and of
  its duplicate, moved inward to character boundaries and reported. Its call's INPUT is carried
  whole (bounded by its record, 4 MiB), never cut to the range.
- **The skeleton carries no content beyond tool names** — and what the spawning call said a
  subagent was for (`agent_type`, `description`), which the plan names. ⚠ It is NOT bounded: it reads
  every stream once and lists every call, so a session of tens of thousands of calls is a
  proportionally large answer (the client bounds what it accepts at 16 MiB).
- ⚠ **Work is not bounded, the response is** — a page scans its stream from record 1, as the
  collapsed reading does, but DECODES only from `from_seq` on unless a Claude `tool` filter needs
  every earlier call's name (measured: the last record of a 20,000-record stream, 274 ms and 920,110
  allocations decoding everything, 128 ms and 60,144 skipping; `page_decode_test.go`).

## Outputs, deletion and withdrawal (S6)

- **An output leaves this package only on a `View`** (`View.Outputs`), so it is shown to exactly the
  principals `Visible` admits to the transcript it was derived from (clause k). There are two
  constructors a viewer has — `Store.View` and `Store.ViewsWithOutputs` — and each ends in `Visible`
  over the same set: the stored half, a whole-store walk's finds (folded into the grow-only
  `meta.Written`) and that walk's unscanned scopes. `ViewsWithOutputs` exists because a LIST of
  sessions asked per row would walk the store once per row.
- **ONE deletion cascade** (`archive.deleteLocked`). Retention (`Sweep`), the owner's delete
  (`Store.Delete`, the owner arm, asked again under the root's lock) and a capture agent's withdrawal
  (`archive.Withdraw`) all end in it: the fact is journaled first (root, the uploader's owner and
  host, the reason — `retention`, `owner-delete`, `withdrawn` — and the clock; never content), the
  session's output bytes come out of the cap totals, any continuation frames staged for the root are
  dropped (they live outside the directory), and the directory is removed. Every plugin output and
  ticket edge is a line of `outputs.jsonl` INSIDE that directory, so there is no second place a
  cascade could forget.
- **`archive.Withdraw(who, root)`** (decision 16): `true` when `who` — a capture token's own (owner,
  host) — holds the root (it is deleted) or holds nothing under it and a deletion of that root as
  uploaded by the same (owner, host) is on record; `false`, deleting nothing, for another owner's
  root, the same owner's under another host label, a root never stored and an id that is no session
  id. The ownership test is the upload path's own `owned`. ⚠ The second `true` arm reads ANY
  deletion of the caller's own root, not only a withdrawal — a stated widening of the plan's
  "already withdrew it": a prefix retention or the owner's delete removed is as gone as a withdrawn
  one. Frames staged for a root with nothing committed are dropped by a withdrawal too.
- **A deletion is FINAL for its root** (`archive.gone`, #273's audit). With no `meta.json` the
  upload path read a deleted root as "a first upload": anything sent with `from == ""` — a subagent
  stream that began later, a new or changed blob, a first frame — was accepted and re-created the
  directory. Now the journal's deleted roots are held in memory (read at `Open`, added to by every
  deletion) and an upload under one is refused: `ErrDeleted` (410 on the wire) to the root's own
  (owner, host), the uniform `ErrNotOwner` to anybody else. ⚠ Every reason is final — retention
  included, so a swept session is not re-shipped from offset 0 by a host that still has it — except
  `retention-uncommitted`: a directory no upload ever committed held no session.
- **The journal's size is accounted under its own lock**: two roots' deletions hold two different
  root locks, and each measured the journal before and after its own append.
- **The output caps count from a running total.** Stored output bytes are counted once, by
  `archive.Open`; an append adds its line and a deletion subtracts that session's lines, each under
  the session's lock. As first built (S5) every write that would cross a cap re-read every session's
  `outputs.jsonl` before refusing. A `QuotaError` says which limit it hit (`Share`).
- **A plugin's fold is asked once, over the whole `V`.** The walk is never skipped because the
  stored half already refuses — `internal/plugins/README.md` has the defect that shortcut was.
- **One unreadable `outputs.jsonl` does not fail `Open`**: it is counted at its on-disk size
  against no plugin.

## The L2 search index (v1 Phase 1)

`claudedocs/plan-cairn-v1-event-log.md` §3, §6 Phase 1. `cairn log list | search QUERY | read SESSION`.

- **Single-user instances only.** The routes (`/client/v1/log/{list,search}`) exist only where `cairn-ui`
  runs `-transcript-single-user` WITH a database (`Store.LogEnabled`); elsewhere the client listener answers
  them as a path that is no route, before authentication. `log read` is the records route above.
- **Derived, never a source of truth.** Postgres (`internal/pgstore`, migration 4): one row per indexed UNIT
  of the ONE classifier — `human-text`, `agent-prompt`, `assistant-text`, `tool-call` (name + input),
  `tool-result` — each at most `ExcerptBytes` (16 KiB) with its whole size kept; never thinking, bookkeeping,
  duplicates, runtime, binary. A `CHECK` on the class column states Q3 again. ONE `tsvector` (`english`),
  GIN-indexed — the plan's second (`simple`) was measured on real data and dropped (`migrate.go` says why).
- **Ingest = backfill.** The archive tells the indexer which root committed (`archive.Derived.Committed`,
  non-blocking); the indexer re-reads each stream from its CURSOR and writes a batch (≤ 500 units / 4 MiB)
  replacing its keys, the cursor in the same transaction — so a crash re-indexes a suffix and an upload in
  pieces never duplicates. An opencode unit's later version replaces the earlier rows. The backfill is the same
  per-root pass over every stored root, in the indexer's own goroutine, rate-limited
  (`DefaultUnitsPerSecond`), after forgetting the rows of every root the archive no longer holds.
- **Deletion is inside the one cascade.** `archive.deleteLocked` calls `Derived.Forget` after the journal and
  before the directory goes; an error fails the deletion. A batch is written under the root's lock
  (`archive.Hold`), so a deletion cannot land between an indexer's read and its write.
- **`cwd_under` (repeated) is the repo filter, and it is PER RECORD** (operator decision on cairn#329), `cairn log`'s
  default: a unit is kept when its OWN record's cwd (`IndexUnit.Cwd`) IS one of the directories or lies below one
  (`transcriptwire.CwdUnderAny`; a path-component boundary, never a string prefix or a LIKE — `pgstore` states the
  same rule in SQL and its Postgres tier pins both to the same cases). `cwd` is per record the same way, as a
  prefix. A Claude Code record naming no cwd takes the last one its stream named (tracked over the whole stream, so
  a batch starting mid-stream carries it); an opencode unit takes its session's `directory`; a unit with none
  matches no directory filter. A filtered `list` reads `transcript_session_cwds` — one row per (session, directory),
  merged across batches (first prompt kept once set, span widening) — never the units: a session is listed when any
  of its directories passes, answering the earliest-first passing directory, ITS first prompt and the span over
  every passing one. At most `MaxCwdUnder` (1024) absolute paths of `MaxCwdBytes` each, else a 400 naming it. The
  client sends it as a POST to the same route with a form-encoded body (`internal/clientapi`, at most
  `MaxLogFormBytes`; a POST with a URL query is a 400): one path per worktree is tens of KiB on a repo with hundreds
  of them, past a proxied request line. Migration 5 added the column and the table and zeroed every cursor, so the
  ordinary backfill re-reads everything in place (`internal/pgstore/migrate.go`). The carried cwd is stored WITH
  each stream's cursor (`Cursor.Cwd`), so a pass decodes only the records after it. A SCOPED search first names the
  scope's sessions from `transcript_session_cwds` (`pgstore.scopeRoots`) and both steps read only their units
  through the `(root, at)` index — the per-unit cwd column needs no index of its own — and a scope whose records
  all lie inside the window (and hold no untimed unit) is answered by the window step alone, never Partial.
- **Authorization is the query layer's.** A prefilter selects the caller's OWN sessions (`Viewer.uploaderKey`,
  the owner arm's spelling); every session a hit or row names is then re-checked through `Store.View`, and a
  refused one contributes nothing. ⚠ The prefilter is narrower than `View` (no scope arm): a principal who can
  open somebody else's session cannot search it. A named `session` that cannot be opened is `UnseenBody`.
- **Ranking is per document** (`ts_rank`, no corpus statistic) and the owner prefilter runs before the limit,
  so another principal's rows move neither the order nor the page (the Postgres tier pins the rank values).
- 🔴 **A search ranks the 1,000 MOST RECENT matches, not all of them** (`pgstore.SearchCandidates`): a hit list
  is "the best among the K most recent matches". Ranking every match timed out on a live corpus (3.8M units:
  a common word matches a quarter of the table, and reading its rows read the whole heap). The K are found
  inside the last 7 days first (`SearchWindow`, through the `(root, at)` index), and across all time only when
  the window holds fewer — under the rest of a 4 s budget (`SearchBudget`); if that runs out the answer is the
  window's hits, marked `partial`, never an error. The search transaction sets `work_mem` to 64MB (at 4MB a
  common word's bitmap went lossy). Narrow with `--since/--until` to reach older matches.
- 🔴 **Every truncation is flagged** (operator decision): when a search matched more than it ranked, the answer
  carries `truncated` — the match count (`matches_exact: false` = a lower bound counted inside the window), how
  many were ranked and their `oldest_at`..`newest_at` span — and the CLI prints it after the hits or after
  `no matches`. `partial` is different: the budget ran out. A query with nothing to look for (only `-word`s,
  querytree `T`) and one whose window step outlives the statement timeout are each a 400 naming `q` and why.
- 🔴 **The QUERY is full-text, not regex — and grep syntax is TRANSLATED, then TOLD** (operator decision).
  `websearch_to_tsquery` knows words, `"a phrase"`, `or` and `-excluded`; every other character is
  punctuation, so `deploy\|fail` searched for BOTH words and `deploy.*fail` for the adjacent pair, and either
  read as an empty answer. `ParseLogQuery` therefore runs `TranslateGrepQuery` (`grepquery.go`) on every search:
  `a\|b`/`a|b` → `a OR b`; `.*` `^` `$` `\b` `\s` `\w` `\d` `[a-z]` `(...)` `{n,m}` → word boundaries; `\.` → `.`;
  `(?i)` dropped. It runs ONLY when the text OUTSIDE quotes matches the `regexSyntax` set — a plain query
  (`-term`, `or`, `ledger.md`, `[cairn-ui]`, `C:\Users`, `-v`) is searched byte for byte, and a quoted phrase is
  NEVER changed. An exclusion keeps its `-` on every word it yields (`-(a|b)` → `-a -b`); one it cannot state
  exactly (`-(a.*b)`) is a 400 naming `q`: `regex syntax is not supported; did you mean: …`. A translated answer
  carries `translated` (`translated_from`, `searched_as`, `hint`) — on a 400 the index returns for it too — and
  the CLI prints `(searched as: … — regex syntax is not supported; this is full-text search)`. A query naming no
  word once translated (`.*`), or longer than 256 bytes once translated, is a 400 naming `q`.
- **Bounded:** 50 hits / 200 sessions per answer, 300-byte snippets, 512-byte prompts, a 256-byte query (as sent AND as
  translated) parsed by `websearch_to_tsquery` (never spliced), a 4 s search budget; the `log` verb also cuts every printed
  record at 16 KiB.
- ⚠ **Size: about 1.5× the archive's gzipped bytes**, measured on a stratified random sample of a real archive
  (150 sessions, 0.40 GB gz) and extrapolated per size stratum: ~16 GB (90% interval 14–17 GB) for a 10.3 GB
  archive. The 16 KiB excerpt cap binds hard on real tool output. (A synthetic corpus read 15×; it was wrong.)

## The L2 SQL route (v1 Phase 2)

`claudedocs/plan-cairn-v1-event-log.md` §3.3, §6 Phase 2, §7 Q2. `cairn log query SQL [--limit N] [--json]` —
`logquery.go` here (the gate, the parameters, the answer), `internal/pgstore/logquery.go` (the role, the views,
the executor), `cmd/cairn-ui/logquery.go` (the operator mode and the self-healing gate).

- **Isolated on a standby** (operator decision on #328). `$CAIRN_UI_LOG_QUERY_DSN` points at a READ-ONLY
  PHYSICAL STANDBY of `cairn-ui`'s database. 🔴 **No layer bounds a single statement's memory** (measured:
  `SELECT repeat('x',9e8), repeat('y',9e8)` drove one backend to 6 GiB and ran 7.36 s past the 5 s timeout).
  **Isolation on a standby confines the blast radius to it**; the standby's memory limit is the operator's
  sizing decision. A query DSN on the main database's OWN server (the same `system_identifier` and recovery
  state) is refused unless `-log-query-allow-shared-primary`.
- **Provisioned by an operator mode, on the primary.** `cairn-ui -provision-log-query-role` (with `-db-dsn` a
  superuser connection to the PRIMARY, `-worker-owner`, and `$CAIRN_UI_LOG_QUERY_DSN` for the role's name and
  password) runs `pgstore.ProvisionLogQueryRole` in one transaction and exits:
  - it DROPS AND RECREATES the two views, with the owner as a LITERAL in their definitions (a run for another
    owner rewrites them);
  - it creates or repairs the role, its settings and its grants, and DROPS roles it created earlier under other
    names (they carry its `COMMENT ON ROLE` mark);
  - it revokes TEMP and the deny list from PUBLIC, and GRANTS them back to the main role — the role `cairn-ui`
    runs as, named by **`-log-query-main-role`, which is REQUIRED and must OWN `schema_migrations`** — the role
    that applied the schema; any other is refused, naming the owner (no default: the admin user is a superuser,
    and granting to it left a non-superuser `cairn-ui` without `set_config` and its migration lock) — so
    `cairn-ui` never needs to be a superuser;
  - it REFUSES a query-role name that already exists without its own mark for this database (it would
    otherwise rewrite that role cluster-wide), and a query role equal to the main role;
  - it does NOT migrate: the schema must already be at this build's version, applied by `cairn-ui` itself as
    its own role (start it once first), so no table is ever superuser-owned.

  Idempotent. It refuses a standby. The standby receives all of it by replication.
- **Any SQL-verb failure disables only the verb, never `cairn-ui`.** The surface only VERIFIES
  (`pgstore.VerifyLogQueryRole`, which writes nothing, so it runs on a hot standby) — when the route comes up,
  and again **every 60 s while it serves**, together with the isolation check, so a later GRANT or a failover
  that promotes the standby closes the route at the next check (⚠ not before it). These each leave the route
  answering **503 `{"error":"sql-unavailable","reason":…}`**: a standby that is down, a role not yet
  replicated, a role that does not verify (including views provisioned for another owner), and the
  isolation refusal. One loud line is logged per change of state, and the gate re-verifies on a backoff
  (30 s doubling to 5 min), so the verb comes up by itself. On a multi-user instance the route is
  ABSENT (404, Q2) and a line says so. Only a DSN that does not parse refuses to start. ⚠ There is no
  metrics surface; the state is in the log.
- **The guarantee, as implemented.** One statement, run as a role that:
  - holds SELECT on `log_sessions` and `log_units` and no other table, column, sequence or schema privilege;
  - is a member of no role and no superuser, and has no CREATE or TEMP;
  - cannot execute `set_config`, the advisory-lock family, `pg_notify`, `pg_terminate_backend` /
    `pg_cancel_backend`, the `*_to_xml*` family, `ts_stat` or `ts_rewrite`;
  - defaults to read-only transactions with a 5 s `statement_timeout` and a 256 MB `temp_file_limit`.

  The views are SECURITY BARRIERS whose definitions filter on the one owner as a literal. The executor:
  - wraps the statement as a subquery and sends it as one Parse, so a second statement or a utility
    statement is 42601 and a data-modifying CTE is 0A000;
  - runs it in `BEGIN READ ONLY` with `SET LOCAL statement_timeout`/`work_mem`, and always ROLLS BACK;
  - uses a connection per request;
  - caps answers at `--limit` rows (default 100, at most 1000) and 1 MiB of row JSON.

  The per-request owner check is a second guard; the views are the authority.
- **Why the views, not a re-check.** An aggregate names no session, so `Store.View` has nothing to re-check.
  On a single-user instance `View` admits every credential of the uploader for every session the archive
  still holds, so the views' owner filter IS its verdict, save a session whose deletion is in flight. On a
  multi-user instance it would not be:
  - a narrowed credential is refused owner-only sessions there;
  - the scope arm has no view expression;
  - catalog statistics describe every owner's rows.
- **Measured** (`internal/pgstore/logquery_pgtest_test.go`): 33 escapes, each REFUSED by the production executor
  over the role as the operator mode provisions it, REACHED by a weakened one, and refused by every layer its row
  names alone (67 single-layer refusals). A weakened role (14 ways) fails the startup check, and re-provisioning
  repairs it. A real streaming hot standby was measured by hand (the PR) — the tier has none, so its standby cases
  are the identity pair and a read-only session.
- ⚠ **What it does not claim.** Memory (above). The role reads the catalogs PUBLIC reads (names, definitions — the
  owner literal included — settings, `pg_class.reltuples`). It cannot read `pg_stats` or `pg_statistic` for the
  base tables, **but the EXPLAIN pre-flight hands those statistics back one bit per statement**: its
  refuse/admit decision is a function of `transcript_units`' whole-table planner statistics, because a
  leakproof comparison on a view column (`text = '…'`, `class = '…'`, a `text` range) is pushed below the
  barrier and estimated from them. Measured in #337's audit: a string only another owner's units hold is
  admitted, an absent one refused, both answering zero rows. This is accepted **only because every row the
  statistics describe is the caller's own, and that is enforced, not assumed**:
  - the route exists only on a single-user instance. **Two gates** hold that, and re-opening the decision
    means changing both: `logQuerySetup` in `cmd/cairn-ui/logquery.go` (no gate is built) and
    `clientapi.Handler.gated` → `Store.QueryEnabled` (`internal/clientapi/clientapi.go`; the route stays
    unregistered). Pinned by `TestAQueryRoleOnAMultiUserInstanceLeavesTheRouteAbsent`;
  - single-user is a flag, not the data — a `-worker-owner` change or a Backfill of an earlier owner's archive
    indexes another owner's sessions. So `logQueryCheck` (→ `pgstore.RefuseOtherTranscriptOwners`) keeps the
    route **DISABLED** (503, reason "transcript_sessions holds owner(s) other than the provisioned one") while
    any session's owner differs from the provisioned one, re-checked on every open and periodic re-check, so it
    comes back once they are gone. Pinned by `TestAnotherOwnersIndexedSessionDisablesTheSQLRoute`.

  If the route is ever enabled on a multi-user instance this decision must be re-opened (drop the pre-flight, or
  per-owner tables/partitions). It can
  call the volatile catalog functions not
  revoked (`pg_sleep`; the timeout bounds it). `LIKE`/`ILIKE`/`~` and `to_tsvector(text)` through a view scan (no
  index serves them). The deny list's SPI entries are
  the known ones, not a proven-complete set. The PUBLIC revokes reach every non-superuser role but the main one;
  the reversal recipe is on `pgstore.ProvisionLogQueryRole`. Migrations that touch the `transcript_*` columns
  must drop the views first (`pgstore/migrate.go`).

### The EXPLAIN pre-flight, and full-text on the GIN index

An eval of the verb measured 28 of 123 calls ending at the 5 s timeout, almost all `LIKE`/`ILIKE` over
`log_units.text` with no time or session bound. Tool text already named the remedies and was ignored, so the
refusal moved into the error path.

- **The pre-flight** (`pgstore.LogQuerier.Query`, `tooBroad`). Before running a statement, the executor runs
  `EXPLAIN (FORMAT JSON)` on the EXACT row statement it would run, in the same READ ONLY transaction, as the same
  role, under the same timeout. The statement is REFUSED, never run, when both of these hold:
  - some plan node is a `Seq Scan` of `transcript_units` whose own cost exceeds `pgstore.LogQueryScanCostLimit`
    (50,000), so the table is large and the plan reads all of it;
  - the plan's ROOT cost exceeds the limit too, so the planner does not expect the read to stop early.

  The refusal is a 400 whose `error` is `query-too-broad` (not `bad-request`), with a fixed `detail` that names
  the remedies. The client prints that detail verbatim and exits **12**. The constant's measurements are on its
  declaration.
- 🔴 **Why the root clause** (measured, the rule's first draft refused on the scan alone). The executor wraps
  every statement in `LIMIT <rows+1>`. Under that LIMIT, the planner chooses a sequential scan for a common
  word, because it expects to fill the limit early, and such a statement answers at the row cap in
  milliseconds. A scan-only rule refused it anyway.
- 🔴 **Full-text through the barrier does NOT use the GIN index, and `@@` must stay NOT LEAKPROOF.** Postgres
  ships `ts_match_vq`/`ts_match_qv` NOT leakproof, so a caller's `tsv_en @@ …` stays above the security barrier
  (`Subquery Scan on log_units / Filter: (tsv_en @@ …) / Hash Join / Seq Scan on transcript_units`, PostgreSQL
  18.6). #337's first revision marked both LEAKPROOF to reach the index; audit round 0 measured that as an
  ERROR ORACLE and it was removed. `TS_execute` short-circuits `&`, so `('<word> & zz' || repeat(' <-> zz',
  N))::tsquery` hits `check_stack_depth` (54001) only on rows holding `<word>` — pushed below the barrier, on
  ANOTHER owner's rows. Provisioning now sets both NOT LEAKPROOF on every run (`pgstore.logQueryNotLeakproofFunctions`),
  clearing a mark an earlier run left. `TestAFullTextProbeCannotTellWhetherAnotherOwnerHoldsAWord` pins the
  oracle closed, with an in-test control that re-applies the mark and watches it open.
- **Measured** on a 1,000,000-unit synthetic fixture (152,239 pages), through the production executor at the
  production limit:
  - REFUSED in 3–10 ms: unbounded `ILIKE` (a rare word, a common word, and with `ORDER BY … LIMIT`), `~`,
    `count(*)` over `ILIKE`, `to_tsvector(text) @@`, and `count(*)` over a `tsv_en @@` word in most units;
  - ANSWERED: rows of a common word (59 ms, a scan stopped early), a 7-day `at` range with `ILIKE` (480 ms), a
    session with `ILIKE` (75 ms), and every `log_sessions` shape.

  ⚠ Those timings were taken with `@@` marked LEAKPROOF (since removed). Without the mark an unbounded
  `tsv_en @@` on a rare word scans like `ILIKE` does, and the pre-flight refuses it; the tier pins that.

  The Postgres tier pins the split on a 99,000-unit table with the limit lowered
  (`TestThePreflightRefusesAnUnboundedScanAndAdmitsTheNarrowedShapes`).
- **Before → after**, the same fixture through the base executor (no pre-flight) and this one:
  - `count(*)` over `ILIKE` and over `to_tsvector(text) @@`: a 5 s timeout → refused in ~4 ms.
- ⚠ **What it refuses that used to answer — a measured cost, accepted by design.** Rows of an unbounded
  `ILIKE` whose matches fill the row cap early used to answer quickly: 43 ms for a word in 0.45% of units, 8 ms
  for one in ~2%. Both are now refused. The planner gives every `'%…%'` the same low estimate, so the plan cannot
  tell them from a rare match that reads the whole table, which is what timed out in the eval. The remedies
  still answer: an `at` or `session` bound, and `cairn log search` for a word across the whole archive.
- ⚠ **What it does not see.** It cannot catch a scan the planner wrongly expects to stop early. It also cannot
  catch an index scan repeated per session, which reads every unit with no `Seq Scan` node. Below the limit
  nothing is refused. The statement timeout still bounds what the pre-flight misses.

## Shapes deliberately NOT declared

- opencode `subtask` parts: counted twice in one database (R3), absent from the 120 most recent
  exports, so their keys are unmeasured. They classify `unknown`. The child-session link that WAS
  measured is the `task` tool's `state.metadata.sessionId` (45 of 45 child sessions over six
  roots) — classified `child-link`.
- opencode `compaction` parts carry only the part envelope here: R3 counted one, and its other
  keys were not measured.
- Claude Code `attachment` subtypes: the real set is wider (R1); every attachment is bookkeeping
  whatever its subtype — EXCEPT a `queued_command` with `commandMode: "prompt"` (not `isMeta`):
  a message a human typed mid-turn, which is human text (an agent's prompt in a sidechain) in every
  view, the skeleton's turn index and the browser surface, never cut. A queued task notification
  stays bookkeeping. So the declared list governs the fixture's coverage only.

## Measured while building S0 (one host, opencode 1.18.29)

- **`opencode export` TRUNCATES when its stdout is a pipe**: eight of eight sessions measured
  stopped somewhere between 8 and 96 KiB (8, 64, 96 here; 16 in a reviewer's run — the boundary varies) with exit 0 and an unterminated JSON document, while the same
  exports written to a regular file were complete and parsed (0.9–18 MB). A reader must send the
  export to a FILE and refuse a document that does not parse — never trust the exit code.
- **The export carries no `time_updated`** on any part (the database column exists, the export
  omits it), so a part's version cannot be `(id, time_updated)` from the export; S2 versions a part
  by `(id, digest of its bytes)`.
- **`opencode session list --format json` lists ROOT sessions of the CURRENT project only** (157
  listed against 614 root sessions in the database across 17 projects). Child sessions are found
  through the root's `task` parts, and a capture agent must be told which project directories to
  enumerate.
- **`OPENCODE_SESSION_ID` is not set by opencode itself**: the 1.18.29 bundle carries no such
  string (positive control: `OPENCODE_DISABLE_AUTOUPDATE` is found in the same bundle by the same
  search). On the measured host it is exported by the operator's own `shell.env` plugin, which sets
  it from the hook's `sessionID` argument — the session running the tool, so for a subagent that is
  the CHILD session's id by that code, not measured live (an `opencode run` probe was refused by
  this agent's sandbox). A host without that plugin has no such variable.
