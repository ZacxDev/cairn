The host-side capture agent behind `cmd/cairn-capture` (S2 and S3b of
`claudedocs/plan-cairn-plugins.md`, decisions 5, 15 and 16). It reads, redacts and routes every
session (S2), and uploads it over the capture/v1 contract `internal/worker` serves (S3b,
`HTTPSink`). The binary's modes: `--run` (one pass, for a user timer), `--dry-run` and
`--self-test`. stdlib-only, under `internal/depspolicy`'s import ban.

🔴 **The upload does not arm capture, and capture is UNARMED on every instance (plan O16).** O15's
held-back measurement (closing-condition part 5, `internal/redact`'s `redact-heldback`) FAILS —
157/190 leaks caught, under the 90% floor — and operator decision O17 WAIVED it as an arming
precondition: it is a recorded measurement, not a gate. A green `--self-test` is closing-condition
part 3, over a corpus the redactor's authors wrote; it measures neither, and arming stays the
operator's act.

## What one run does, per ROOT session

1. **Reads what is new.** Claude Code: every stream's complete lines after its byte offset (the
   main JSONL, each `subagents/agent-<id>.jsonl` as `subagent:<id>`), and every other file under
   the session directory as a blob — stat first, read only when size or mtime moved. opencode:
   `opencode session export <id>` for each root `opencode session list --format json -n <SessionListCap>`
   names in each `-opencode-project` directory — and, under `-opencode-discover`, in every project
   the v2 API (`opencode api --standalone GET /api/project`) names — and each child its `task` parts
   name, recursively; the v1 `opencode export <id>` and `opencode debug scrap` commands are tried
   when their v2 counterparts fail; a unit (session
   info, message info, part) is new when the digest of its bytes changed. Each root is processed
   once per pass, however many directories list it (`session list` answers a PROJECT). A root whose
   listed `updated` is unchanged since a pass that exported and shipped it completely, an export
   that began at least `OpencodeSettle` (60 min) after that `updated` and less than
   `OpencodeMaxExportAge` (24 h) ago, is NOT exported (`Agent.exportSettled`): its ledgers are
   still folded, it is still routed, and its ledger still ships. The run line counts these as
   `export-skipped=`. ⚠ `deferred=` (step 3's F1 deferral) is INSERTED after `export-skipped=`, inside the `cairn-capture: run …` line, so the four fields `--run` prints after the summary — `omitted=`, `recheck-omitted=`, `requests=`, `held-backlog=` — each shift one position right: a parser keyed on field NAMES is unaffected, a POSITIONAL one must update.
2. **Derives `V`'s read half** with `internal/transcript/scopeuse` over the new records, the
   persisted evidence of earlier runs, and the client read ledgers of the root and every child —
   a UNION with the stored `V`, so a deleted ledger cannot shrink it.
3. **Routes** (`DecideRun`, decision 16) over `V` *including* the records about to ship, plus this
   run's F1. `*` in `V` is a VISIBILITY statement, not a scope: on a host with more than one instance
   it forces the DEFAULT instance and the session is shipped OWNER-ONLY (`OwnerOnly`). `Agent.route`
   writes that `*` into `Declared` — so the pod stores it owner-only — for every cause EXCEPT F1
   alone (`OwnerOnlyUnledgered`, #309): F1's `*` is a fact about one run, and the pod decides F1
   itself from the ledger it holds and the session's `names_program`, which EVERY upload of the
   session carries when its evidence says a tool input names the program (#312 — so the pod has it
   even when the stream holding that tool input failed to upload). A session whose scopes name TWO instances is placed
   on the default instance OWNER-ONLY for the same reason — the trade the operator accepted on
   and the reason a cross-instance session is no longer held. 🔴 **A scope the routing table does
   NOT NAME at all is placed exactly like `*`** (operator decision 2026-12-03, `OwnerOnlyUnnamedScope`):
   on a host with more than one instance the session goes to the DEFAULT instance, OWNER-ONLY, with
   `*` declared — it is not held. A session already bound to the DEFAULT instance is not withdrawn
   for it; one bound to ANOTHER instance moves exactly as a `*` session does — withdrawn from that
   instance, rebound to the default and re-shipped whole from offset 0, owner-only. It used to
   HOLD the session, and `scopeuse` takes header-shaped text anywhere in a transcript (test output,
   a source read, assistant prose) as a read, so a fixture name froze and withdrew whole sessions.
   (With one instance an unnamed scope routes to the sole instance, as before.) A scope the routing
   table EXPLICITLY sends to an unconfigured alias is still HELD at any instance count — the ONLY
   routing hold left, reason `scope X is routed by the table to instance Y, which this host does not
   configure`: the table says it lives on an instance this host does not run, and shipping its
   records to the one it does is the cross-instance leak decision 16 exists to stop. A session
   whose `V` is **empty** is placed by the repository it ran in — § *A session that recorded no
   scope* below.

   🔴 **F1 places a NEW session; a BOUND one is DEFERRED while F1 is live — for at most
   `F1DeferWindow` (1 h) — then routed by the base rule** (operator decisions, #317; `DecideRun`,
   `f1move_test.go`). On a host with more than one instance, a session already bound to an instance
   whose F1 holds this pass gets `deferred` — whatever either answer would be, a hold included:
   nothing of it is shipped, nothing is withdrawn, it is counted **`deferred=`** on the run line (not
   `refused=`; exit status unchanged), and it is logged ONCE when its window starts (`defer <root>:
   …`). The window runs from the first pass that saw F1 live while the session was bound — saved as
   `f1_since` (unix seconds) in the state, restamped to now if it lies in the future (a clock that ran ahead) — and is CLEARED on any pass where F1 is false, so a later
   episode gets a fresh one. If it expires with F1 still live, the session is routed exactly as
   before #317 — F1's `*` forces the default instance, through the usual probe and withdrawal —
   logged once (`… window expired …`). **Why defer:** F1 reverts when the ledger line lands and a
   move does not — the instance a session is withdrawn from keeps that as a final deletion — so a
   pass that ran between a `cairn` call's tool input reaching the transcript and its ledger line
   reaching the disk MOVED a repo-placed session to the default, and the next pass's move back
   answered 410 and HELD it there for good. That race clears within one pass. **Why bounded:** F1's
   evidence is sticky (any tool input naming the program, restored every pass), so a bound session
   that never makes a ledgered call has F1 live for good, and an unbounded deferral stopped its
   capture for good. **What it guarantees:** inside the window, no ship and no withdrawal, so an F1
   that clears within the window cannot flip a bound session into a 410 hold. **Its cost:** up to
   one hour of capture lag for such a session (an opencode root is re-exported on each deferred
   pass, since nothing of it completed). A one-instance host is exempt (F1 changes no answer there).
   ⚠ **TWO NAMED RESIDUALS:** (1) **the flip survives past the window** — a session whose F1 stays
   live longer than the window is moved by the base rule, and a ledger line that later routes it back
   to the instance it left is refused 410 and held, exactly as before
   (`TestF1PastTheWindowFallsBackToTheBaseRule` pins it); (2) **T3**, pre-existing — the new-session
   path has it on the base too: the pod's view-time F1 hides a session only while its ledger is
   EMPTY (`archive.Meta.LedgerScopes`). Once any ledger record lands, output that reached the
   transcript with no ledger record of its own — a call whose ledger write was swallowed, or one run
   with no session id in its environment (`sudo`, `env -i`, `ssh`), including the headerless verbs
   (`transcript`, `routes`, `arcs`, `doctor`) whose served call would otherwise record `*` — ships
   under the scope that later record names, deferred or not
   (`TestTheUnledgeredOutputResidualShipsUnderTheLaterScope` pins it as a residual).
4. **Acts**: ship to the routed instance — the client read ledger FIRST (S11, decision 3a): the
   root's `<session>.jsonl` and every opencode child's, new complete lines only, as the root's
   `ledger` stream through the opencode path's saved-plan resume, a line that is not JSON (or a
   ledger that exists and cannot be read) shipped as a record naming `*` with its bytes dropped. The
   pod folds it into `V` itself (`internal/transcript/archive`'s `foldLedger`), and it goes before the
   transcript because the pod's F1 asks "is the ledger empty"; on a move, withdraw from the old one and re-ship the
   whole session from offset 0 (only up to what was derived); on a hold, withdraw any shipped
   prefix and stop for good.
5. **Redacts** every record and blob (`internal/redact`) and hands the exact bytes to the Sink; a
   watermark advances only after its write succeeds. One session's failure is refused and logged;
   the run continues; whether the pass then exits 3 is the exit-status section below.

## A session that recorded no scope: placed by its repository

Most sessions read and write no scope at all, so `V` is empty — and an empty `V` used to go to the
DEFAULT instance unconditionally. On a host with a second instance, every session run inside a repo
belonging to the second instance's organisation was shipped to the wrong tenant. Now an empty-`V`
session is placed by its repo, first match wins (`decideByRepo`):

1. **The repo's scope, when the routing table NAMES it** → the alias `Routing.AliasFor` gives. The
   scope is derived exactly as the client derives it (`client.ScopeForRepo`: a worktree answers its
   base clone). An explicitly-named scope always wins, so a repo pinned to the default stays there.
   ⚠ A table entry whose alias this host does not configure sends the session to 3, never to 2 —
   the owner rule does not override a table that named the repo (the `V` arm HOLDS a scope routed
   to an unconfigured alias; a hold is final and withdraws, and a stale table line would otherwise
   freeze every session ever run in that repo).
   ⚠ An alias that IS configured but that this run has no `-worker` for (rule 1 or rule 2) receives
   no NEW session: a session bound nowhere yet goes to 3 — binding it there had it refused on every
   run, or left in `withdrawal-pending` for good, at exit 0
   (`TestATableRoutedRepoWithNoWorkerShipsToTheDefault`). 🔴 A session ALREADY BOUND is never
   re-placed on such a run: one the arm moved to that alias was withdrawn from the default, which
   keeps a withdrawal as a deletion, so a move back answered 410 and HELD it for good
   (`TestAMovedSessionIsNotReplacedWhenALaterRunLacksItsWorker`). What happens instead depends on
   where it is bound: bound to that alias itself, it stays bound and its uploads are refused and
   retried there; bound to the default, it keeps shipping to the default, where a new session in
   the same repo goes too; 🔴 bound to some OTHER instance, nothing of it is sent this run — counted
   `refused=`, exit 0, asked again next run — because keeping the binding shipped its new records to
   an instance the table no longer routes its repo to (only reachable with three or more instances;
   `TestABoundSessionRoutedToAThirdInstanceWithNoWorkerShipsNothing`).
2. **`-route-origin-owner OWNER=ALIAS`** (repeatable, `--run` and `--dry-run`) → ALIAS, when the
   repo's `origin` URL's owner segment is OWNER — `git@host:owner/repo`, `https://host/owner/repo`,
   `ssh://[user@]host[:port]/owner/repo`, `.git` optional; compared case-insensitively, no host
   compared. ALIAS must be a configured instance, and under `--run` one with a `-worker`, or the
   binary exits 2. `--dry-run` validates no endpoint: it treats the aliases its own `-worker` flags
   name as the uploadable set, and reads where `--run` BOUND each session — and the repo it kept —
   from `--run`'s state file (`-state`), READ-ONLY: no lock, no save. So given `--run`'s flags and
   state it prints `--run`'s decision (`TestADryRunReadsWhereRunBoundTheSession`): over the stored
   `V` union what it read, by the repo `--run` KEPT (through the same resolver, so a worktree removed
   since still answers as in `--run`), `deferred` for a session `--run` would send nothing of this
   run (a repo routed to an instance with no `-worker`, or a bound session under F1 inside the
   window `--run` saved as `f1_since`, read against this run's clock — after it, the base rule's
   answer), and `held` / `deleted` for one the state marks so, which `--run` skips before routing
   (`cmd/cairn-capture/dryparity_test.go`). With no state file it says so on stderr and
   treats every session as bound nowhere yet; with no `-worker` at all it treats every configured
   instance as uploadable.
3. **The default instance**, as before — also for a session with no recorded directory, a directory
   that is gone or is not a git repo, or a repo with no `origin`.

**A session found under a `-foreign-claude-root [OWNER=]DIR`** (repeatable, `--run` and `--dry-run`;
DIR absolute) records NO directory. An empty-`V` one is placed by OWNER as if OWNER were its repo's
`origin` owner — rule 2, through `-route-origin-owner` (`TestAForeignRootsOwnerPlacesItsSessionsByOriginOwner`)
— and with no OWNER, or one no rule names, reaches rule 3. OWNER is re-read from the flag on every run until anything of
the session is acknowledged, and kept after: a corrected flag re-routes what has not shipped
(`TestACorrectedOwnerReroutesASessionNothingOfWhichShipped`) and never moves what has
(`TestAnOwnerChangeNeverMovesAShippedSession`). Such a root holds sessions that ran on ANOTHER
filesystem — a container's volume read from the host — and the `cwd` they recorded is a path THERE:
asked of this host it is either absent or, by coincidence, a different repository whose `origin`
owner would route the session (`TestAForeignSessionsCwdIsNeverResolvedOnThisHost`). A session that
recorded a scope is placed by its scopes, as everywhere. An unreadable foreign root refuses only
itself (`refused=`, logged by path) where an unreadable `-claude-root` fails the run
(`TestAnUnreadableForeignRootRefusesOnlyItself`), and a session id already found under an earlier
root is skipped and logged rather than interleaved into one stream
(`TestASessionIdIsCapturedFromTheFirstRootOnly`).

🔴 **A projects root may be written by someone else, and the host reads it.** What is guaranteed,
exactly as implemented:

1. **A foreign root is resolved by the kernel from an operator-owned base, with no symlink followed
   in ANY component below it.** `-foreign-root-base BASE` (absolute; required with any
   `-foreign-claude-root`, and every DIR must lie strictly beneath it — else exit 2) is opened as
   configured; DIR's path below it is resolved from BASE's fd by `openat2(RESOLVE_NO_SYMLINKS |
   RESOLVE_NO_MAGICLINKS | RESOLVE_BENEATH)`, or — only where the kernel answers ENOSYS — by an
   `openat(O_NOFOLLOW|O_DIRECTORY)` walk, one component at a time, each relative to the fd of the one
   before. Linux only; elsewhere a foreign root is refused. A link at any component — static, or
   exchanged in a loop with a real directory (`renameat2 RENAME_EXCHANGE`) — refuses the root or is
   never reached (`TestAnIntermediateComponentRaceNeverYieldsAHostRoot`, `…OnTheWalk`,
   `TestAStaticIntermediateLinkIsRefused`, `TestTheWalkHoldsEachComponentItOpened`), including a
   link to a SIBLING volume inside BASE (`TestAnIntermediateLinkToASiblingVolumeIsRefused`).
2. **The run's handle is made from that fd, never from the path again**: `os.OpenRoot` on
   `/proc/self/fd/<n>` (the stdlib has no fd-to-Root constructor), required to be the same inode as
   the fd — a Root that is not is refused (`TestRootFromDirIsThePinnedInode`,
   `TestRootFromDirRefusesARootThatIsNotTheFdsInode`). Each root is opened ONCE per run, and every listing
   and every read goes through that handle (`TestEachProjectsRootIsOpenedOncePerRun`,
   `TestNoCodeOpensAProjectsRootByPathButTheOneOpener`); a root swapped for a link after it was
   resolved reaches nothing (`TestARootSwappedForAHostLinkAfterItsCheckShipsNoHostStream`, `…NoHostBlob`,
   `TestARootSwappedAfterItsResolutionReadsThePinnedDirectory`).
3. **Beneath the handle**, the scope is the root ITSELF — the volume's projects directory, not BASE.
   `os.Root` follows a link that stays inside the root and refuses one that leads out of it (`..`,
   absolute, or a relative link escaping — measured: "path escapes from parent"), so nothing under one
   volume's root can reach a sibling volume or the host. On top of that, under ANY root (the host one
   included) no session file is read through a symlink: discovery rejects (logs, counts `refused=`) a
   `<id>.jsonl` or project directory that is a link, and every read lstat's the file beneath the
   handle, requires a regular file, opens it, and requires the descriptor to be that same file
   (`TestASymlinkedSessionFileUnderAForeignRootIsRefusedNotFollowed`,
   `TestOpenInRefusesLinksAndNonRegularFiles`, `TestOpenInRefusesAFileSwappedForALinkAfterItsLstat`).
4. The HOST root (`-claude-root`) is opened as configured — its path is the operator's — and gets
   point 3. An absent foreign root is logged, not refused; an absent or non-directory BASE is one log
   line and every root beneath it counted `refused=` (`TestAMissingForeignRootBaseIsRefusedNotReportedAsAbsentRoots`).
   On MIPS (where 437 is not openat2) and on kernels without openat2 (ENOSYS) the walk is used.

⚠ Not covered: a HARDLINK. A container can only link files visible in its own mount namespace, which
holds no host file; and BASE itself is trusted — a host whose BASE is writable by a container has no
guarantee here.

A session that recorded ANY scope is placed by its scopes alone; the repo is not consulted
(`TestARecordedScopeIsNeverOverruledByTheRepo`).

**Where the directory comes from**: a Claude Code session's FIRST record carrying a `cwd` (within
the main stream's first 1 MiB), an opencode root's `session list` `directory`. **Git is asked the
way the client asks it** — bare `git` by name (`packages.cairn-capture` now carries `gitMinimal` on
its wrapper's `PATH`, as `packages.cairn-go` does), `rev-parse` twice and `remote get-url origin`.
The state keeps the directory and the answer (`dir`, `repo`: a scope and an owner — **never the
remote URL**, which can carry a credential). The answer is derived ONCE and kept: a worktree removed
after its work merged must not turn "gone" into "no repo" and withdraw the session back to the
default (`TestARemovedWorktreeDoesNotMoveTheSessionBack`). A git that could not be RUN is not an
answer and is asked again next run. ⚠ The cost: an `origin` changed after a session's first routed
pass keeps the owner it had then.

🔴 **What the FIRST run with this arm does to sessions an earlier version already shipped.** An
empty-`V` session bound to the default instance whose repo now routes elsewhere — by the table, or
by `-route-origin-owner` once the flag is added, and in either case ONLY to an instance this run
has a `-worker` for — gets a different routing answer, and a changed
answer for a bound session is a MOVE through § *The withdrawal* below, unchanged: the destination
is probed first, the default instance is asked to withdraw the prefix, and the WHOLE session is
re-shipped from offset 0 to the routed instance (`TestAShippedEmptyVSessionMovesThroughTheWithdrawal`).
It is neither stranded on the default nor duplicated on both; a destination that cannot be asked
leaves it where it is, `withdrawal-pending`, until it can. ⚠ **Two things delay it**: a session
bound to an instance that is not taking uploads THIS run with nothing shipped is skipped unread
(`skipUnread`, unchanged), so it is re-routed only on a run that reaches it; and an opencode root
whose export is settled moves with nothing exported that run and is re-exported whole on the next.

⚠ **Rolling back is a move too.** A `cairn-capture` older than this arm ignores `dir` and `repo`
and answers the default for every empty-`V` session, so its first run withdraws each one this arm
placed elsewhere from that instance and re-ships it whole to the default.

## Measured facts it is built on (one host, opencode 1.18.29)

- 🔴 **`export` moved UNDER `session` in v2**: the top-level `opencode export <id>` prints HELP and
  exits non-zero rather than saying "unknown command", so `Export` asks for
  `opencode session export <id>` first and falls back to the v1 form. On the old form every
  opencode capture was refused — `capture: opencode [export ses_…]: exit status 1`, none reaching
  the store — while the v2 form answered the session JSON with exit 0. The same migration `List`
  and `Projects` already carry.
- 🔴 **v2 CHANGED THE DOCUMENT AS WELL AS THE VERB, and the two failures look identical from the
  log.** `session export` returns `messages[]` FLAT — each element is the message itself (`id`,
  `type`, `agent`, `model`, `cost`, `tokens`) with its parts under `content`, and no `{info, parts}`
  wrapper; parts name a tool `name` where v1 named it `tool`, and keep a completed call's result in
  `state.content` where v1 used `state.output`. Against that document the capture refused every
  session as *"N bytes that are not one complete JSON document"* — with a 0 exit code and valid
  JSON, so the command-level fix alone did not restore capture. `parseExport` now accepts both
  shapes and normalizes v2 to the same units (a message unit carries `role`, a part unit
  `messageID`), which is what the store and the transcript reader consume. v2 leaves `text` and
  `reasoning` parts with NO `id`, so those key on `<message-id>-<index>`.
- `opencode export` **truncates at exit 0 when stdout is a pipe** (somewhere in 8–96 KiB; the
  boundary varies), so stdout is a regular temp file and a document that does not parse ships
  nothing.
- The export carries **no part `time_updated`**, so a part's version is a digest of its bytes.
- `session list` names the **current project's root sessions only**, and each row carries the
  `directory` the session ran in (162 of 162 rows, over two projects).
- `session list` answers **at most 100 rows unless `-n` is given**, exit 0, nothing on stderr: 100
  of a project's 202 roots with no `-n`, 50 at `-n 50`, all 202 at `-n 100000`. So every list is
  asked with `-n SessionListCap` (1000000), and a list that comes back with that many rows is
  REFUSED (`ErrSessionListAtCap`, the project's `refused opencode project` line) — at the cap,
  complete and cut short look the same.
- `session list` for a project with **no sessions writes nothing at all** — zero bytes, exit 0,
  with `--format json` or without — not `[]`. An all-whitespace answer is therefore zero roots;
  before this was read, one such project was a recurring refusal on `--run` and stopped
  `--dry-run` outright.
- The v2 project API prints every project opencode knows as rows with absolute `canonical` paths
  and `sandboxes`; discovery accepts legacy v1 `worktree` rows too. The `global` project's path is `/`, and `session list` run there lists the global project's
  sessions. `session list` runs IN a directory but filters by PROJECT, not directory: a base
  checkout and a worktree of it answered identical id sets, and a project whose canonical path was gone
  answered all 10 of its sessions from either of its 2 existing `sandboxes`. So
  `-opencode-discover` lists a project whose canonical path is gone from its first existing sandbox, and
  skips only a project with neither; it says both counts on stderr every pass
  (`opencode discovery: projects=N via-sandbox=S skipped-missing-worktree=M enumerated=K`).
- One `opencode export` costs **~0.65 s whatever its size**, so exporting every root and child on
  every 60-second pass costs minutes of CPU per pass on a host with hundreds of sessions — the
  reason for the skip above. A root's listed `updated` does NOT move for every change its export
  carries; two shapes were measured: **a child updated after its root** (2 of 459 children, by at
  most 39.8 s), and **a root's own final assistant message whose `time.completed` lands after the
  root's listed `updated`** (13 of 120 recent roots, by at most 135.4 s — a message completing does
  not bump `updated`). The skip therefore needs an export that began `OpencodeSettle` (60 min)
  after `updated`, not merely an unchanged `updated`.
  ⚠ A change later than that window with `updated` unmoved is beyond what was measured and not
  ruled out; the **24 h backstop** (`OpencodeMaxExportAge`) re-exports every root at least daily,
  so such a change is DELAYED by at most a day, never lost.

## Deviations from the plan, and why

- **One state per host, not one per instance.** A session's watermarks travel with it when it moves
  (they are reset on a move anyway), and "which instance holds the prefix" is per session.
  On disk it is a snapshot (`state.json`) plus an append-only delta journal (`state.json.journal`)
  beside it: crash-critical checkpoints append only the changed sessions' state, [LoadState]
  replays it, and a save compacts into a new snapshot generation once the journal exceeds 16 MiB.
  Keep both files together when copying or backing up the state — the snapshot alone can lag the
  journal.
- **The opencode watermark is `(unit key, digest)`**, not `(part id, time_updated)`: measured above.
- **Session info and message info are shipped as records too**, beside the parts.
- **A Claude Code stream resumes only when its 4 KiB head fingerprint matches AND the byte before
  the watermark is still a newline** — the second check sees a rewrite past the head.

## The upload (S3b): `HTTPSink`, and what each answer does

A watermark advances **only on a 200**. Per instance: `-worker [ALIAS=]URL` (https, or http to
loopback only) and `-capture-token-file [ALIAS=]FILE` (mode 0600; never argv, never the
environment, never printed); `-host` is the label the token was minted for.

| answer | what the agent does |
|---|---|
| 200 / 202 | stored / a staged non-final continuation frame |
| 409 `{"stored_to":…}` | **resume**: the position is the end of a record this write carries (a lost acknowledgement) → continue after it, every record once; any other position → `UnresumableError`, nothing guessed. An opencode stream — whose units opencode mutates in place, so the stored position may be one the current export cannot reproduce — keeps the PLAN of its one unacknowledged write (`pending`, saved before the request leaves); while it is pending no new write is sent: the instance is first ASKED where the stream is (a probe that stores nothing) and the plan is settled against the answer |
| 409 uniform | `ErrNotOwner`: another (owner, host) holds the root; logged every run |
| 413 | the record or blob is replaced by a **placeholder** naming its size and the bound, under the SAME `src` and cursor; the stream moves on and is never wedged. A record over `MaxRecordBytes` (= `archive.MaxAssembledBytes`) is replaced BEFORE it is sent. Counted as `omitted=` |
| 422 naming a record or the blob | EXACTLY that record or blob is replaced by a `refused-by-recheck` **placeholder** and the stream moves on. Nothing the pod refused is stored, and its bytes are sent once: the refusal is saved in the state (`rechecked`) BEFORE the placeholder leaves, so a later run — after a lost acknowledgement, or a full pod — sends the placeholder at once. Residual: a process killed between the 422 and that save sends them one more time. Counted as `recheck-omitted=`. ⚠ An agent decision under O17: a hold was built first, and the pod's re-check was measured refusing clean data, which would freeze a stream for good |
| 422 naming a request field | a name or cursor matched: that stream (or blob version) is **held for good** (`refused` in state) and never resent; the session's other streams continue |
| 3xx | an error — a redirect is NEVER followed (it would carry the token and the body) |
| 503 / 507 | `HeldError`: nothing advances, nothing is lost, the instance gets no further request this run, sessions bound for it are skipped UNREAD (`skipped=`), the next run retries |
| 401 / 403 | `FatalError`: no further request to that instance this run (each would count toward the worker's lockout), exit 1 |

**Cursors** carry no content: a Claude Code stream's is its byte offset; an opencode stream's is a hash
chain over unit keys and the digests of their REDACTED bytes; a blob's is a digest of its redacted bytes.

**Deviations, stated:** S2 named blobs by their path under the session directory, and the pod
refuses a `/` in a blob name — every blob answered 400. `WireBlobName` maps `tool-results/<base>`
to `<base>` and any other path to its `/`-as-`.` spelling (or a digest when that still does not fit).
A record that is not JSON ships as `{"cairn_capture":"not-json","parts":[…]}` — its UTF-8 runs as
strings, other bytes as hex — because the pod stores only JSON values; base64 of the whole line was
built first and MEASURED refused by the pod's entropy rule (422) on a line with nothing secret in it.

A user timer (decision 5's cadence; the unit is the operator's, not shipped here):

```ini
# ~/.config/systemd/user/cairn-capture.service
[Service]
Type=oneshot
ExecStart=%h/.nix-profile/bin/cairn-capture --run -host host-a -worker https://worker.example.invalid -capture-token-file %h/.config/cairn/capture-token
# ~/.config/systemd/user/cairn-capture.timer
[Timer]
OnStartupSec=60s
OnUnitActiveSec=60s
AccuracySec=1s
```

### `--run`'s exit status

🔴 **This is the ONE statement of cairn-capture's exit codes**; `main.go`, `Recurs`'s doc and the
CHANGELOG point here. It is cairn-capture's own table, not the client's (`cairn -exit-codes`, where 3
means something else).

| exit | means |
|---|---|
| 0 | the pass completed with no refusal that RECURS — whatever `refused=` says. A network error, a 5xx, a 400, an unanswered withdrawal, an unlistable opencode project, an incomplete export and a 503/507 are counted in `refused=` and retried next run, as is a session DEFERRED because its repo now routes to an instance with no `-worker` (§ *A session that recorded no scope*); a bound session deferred under F1 (step 3) is counted `deferred=`, not `refused=`, and never fails a pass; a 422 hold and a rewritten stream are marked once (below); a 410 is `deleted=`, a routing hold `held=` — and each of those holds is made by ONE pass, so the level is `held-backlog=` (§ *`held=` is not the backlog*) |
| 3 | the pass **completed** — every other session processed, the state saved — but refused at least one session for a reason that recurs on every run with nothing changed on either side (`capture.Recurs`): an **unresumable position** or **another uploader** (table below) — or **`-opencode-discover` was refused**: project discovery failed (a missing binary, non-zero exits from both the v2 API and v1 CLI fallback, or an answer that is not a list of projects with absolute canonical paths/worktrees and sandboxes — never read as "no projects"). That refuses only the DISCOVERED projects: Claude Code and every explicit `-opencode-project` directory are still captured, and a `refused opencode discovery` line says so at the start. One last stderr line per cause names the count and that cause's remedy |
| 1 | the state cannot be read or saved, a session tree cannot be listed, or an instance refused the capture token (401/403); wins over 3 |
| 2 | usage, and `--self-test`'s "could not vouch" |

`--dry-run` talks to no instance and writes nothing — it READS the state (snapshot plus delta
journal), when there is one, for where each session is bound; one that cannot be read or is
malformed exits 1, as for `--run`. No
session refusal here can arise in it; a refused `-opencode-discover` is the one 3 it shares — reported the same way, after everything else
it could read was printed.

| cause | the line to look for | exit | remedy |
|---|---|---|---|
| a stored position the state cannot resume from (`UnresumableError`) | `refused <session>: the instance holds this stream at "<pos>", which is not the start or the end of any record this run carries; …` | 3, every run | **On a host routed to ONE instance:** once the cause is understood (say, the instance's store was restored behind this host), with no run in progress, remove that session's entry (keyed by its id, under `sessions`) from the state file; the next run reads it again from the start. The entry also remembers which records the pod's re-check refused, so their bytes may be sent once more (the pod refuses them again). **On a host routed to SEVERAL instances: do not remove the whole entry** — it also records which instance holds the session's earlier upload (`instance`, the withdrawal obligation of decision 16) and any final hold (`held`), and removing it can strand or duplicate that upload. No narrower remedy has been measured; resolve it with the instance's operator |
| another (owner, host) holds the root (`ErrNotOwner`) | `refused <session>: the instance answered that this session is held by another uploader (409); …` — or, on a move, a `refused <session>: its routing answer now names instance …` line ending in that text | 3, every run | resolved **on the instance** (the other uploader's copy of that root — a token reissued under another host label, say). Clearing this host's state does **not** resolve it. **On a host routed to SEVERAL instances, do not remove the whole entry** either: when the refusal came from a move's destination probe, clearing empties `instance`, the next run ships straight to the destination and is refused again, and the copy on the instance the session left is never withdrawn — stranded |
| `-opencode-discover`'s project API/fallback failed or answered something unreadable | `refused opencode discovery: …` first, and `opencode discovery was refused …` last | 3, every run until it answers | make `-opencode-bin` run and its v2 project API or v1 `debug scrap` fallback print a JSON list with absolute project paths (an opencode upgrade that changed its shape needs a cairn-capture that reads it); nothing in the state is involved |
| a 422 naming a request field (the pod's redaction re-check matched a name or cursor) | `HOLD <session>/<stream>: … — held on this host for good and never resent` (no `refused` line) | 0 | **never clear the entry**: that forgets the hold and re-sends bytes the re-check refused. Marked once, so it would fail only one run anyway |
| a rewritten Claude Code stream | `refused <session>/<stream>: …` | 0 | marked once and skipped after; clearing would re-ship the rewritten file from its start |

⚠ A session reports only its FIRST failure, so its `refused` line may name a transient error while
another of its streams is wedged; the exit still counts the wedge (the classification sees every
failed write); once the transient cause is gone, a later run's line can name it.

A run takes `<state>.lock` (`flock`); an overlapping run exits 0 having done nothing. The state is
saved only when it CHANGED: at once where a crash must not lose a decision (an opencode write's
plan, a re-check refusal, and — since S6 — WHERE a session is bound: its instance, or its hold,
saved before the first upload leaves), after a changed session at most every two seconds, and when
the run ends with unsaved changes — an idle run writes nothing. A write that fails part-way commits the
prefix that was acknowledged. The token file may be a symlink (a secret manager's); the 0600 check is on its target.

## Plain `http` to a named host — `-allow-plaintext-host` (an operator opt-in)

A worker URL must be `https`, or `http` to a loopback address: the capture token rides in a header
and the bodies are transcripts. Some deployments reach `cairn-ui`'s host-side listeners over a
PRIVATE ENCRYPTED MESH, addressed as plain `http` — there the mesh IS the transport protection, and
there is no certificate for TLS to check — so the real worker URL was refused (exit 2).

`cairn-capture --run … -allow-plaintext-host [ALIAS=]HOST` (repeatable) accepts plain `http` for
that instance's `-worker` when its URL's host is EXACTLY `HOST`.

- **Exact, never a pattern**: no suffix, prefix, wildcard, case fold or port
  (`TestPlainHTTPToANamedHostIsAnExplicitExactOptIn`; mutant
  `capture-plaintext-host-matched-by-suffix`). Per instance: an opt-in for one alias does not admit
  another's URL.
- **A flag only** — no default and no environment spelling, so a copied environment cannot switch
  it on.
- **An opt-in that admits nothing is a WARNING line, not a refusal**: an alias with no `-worker`,
  or a worker that is `https` or loopback by now. Refusing it (built first) would stop capture on
  the day a worker moves to `https` with the flag still in the unit file; the plugins' client
  (`plugins/internal/endpoint`) ignores an unused entry too. A value that is not a bare host is a
  usage error (exit 2), and a host that is simply not the worker's leaves the URL refused as before.
- **Said on every run**, per instance, on stderr: `⚠ instance <alias>: the capture token and every
  upload go to <url> over PLAIN HTTP (-allow-plaintext-host); the network between is the only
  transport protection`.
- **Unchanged by it**: a redirect is never followed (`TestTheSinkNeverFollowsARedirect` — the sink
  knows nothing of the opt-in, so the token still goes nowhere but the named host), and the
  REDACTION-OFF test build still sends to a loopback address only.
- **No proxy from the environment, ever.** Go's default transport reads `HTTP_PROXY`, and for a
  plain-`http` URL the whole request — token and transcript — goes to that proxy in clear. The
  sink's client has no proxy, for `https` too (`TestNoEnvironmentProxyEverCarriesTheCaptureToken`,
  measured in a child process because Go reads those variables once; mutant
  `capture-sink-uses-the-environment-proxy`).

⚠ **What nothing here can check:** that the path to the named host really is protected. The flag is
the operator's assertion about a network; on an unprotected one the token and every transcript byte
cross it in clear.

## The withdrawal (S6, decision 16, clause m)

When a run's routing answer is no longer the instance holding a session's prefix — its scopes now
route to another instance, which includes a cross-instance session moving to the default one — the
agent FIRST asks the holding instance to forget it:
`POST /capture/v1/sessions/{root}/withdraw` with that instance's capture token (`HTTPSink.Withdraw`;
`internal/worker`'s `WithdrawPattern`). Nothing of the session is shipped anywhere until that
instance has answered.

| the instance answers | the agent |
|---|---|
| `{"deleted": true}` — it held the root for this host's (owner, host) and deleted it (transcript, plugin outputs, ticket edges), or already had | resets the session's watermarks, binds it nowhere, then acts on the new answer: re-ships it WHOLE from offset 0 to the other instance, or holds it |
| `{"deleted": false}`, and this agent has an ACKNOWLEDGED upload of the session on record | holds the session FOR GOOD, loudly (`HOLD … PREFIX NOT WITHDRAWN: not held by this owner and host`): the token was reissued under another host label, say. It is never shipped anywhere else — the prefix's presence elsewhere is surfaced, not duplicated — and what the instance holds must be removed there by hand |
| `{"deleted": false}`, and no upload of it was ever acknowledged | treats the prefix as never having landed (the instance was not taking uploads) and acts on the new answer |
| no answer (a network error, a 5xx, a 404 from an instance older than the route) | leaves the session bound where it was, ships nothing of it, counts it `withdrawal-pending` on the run's summary line, and asks again next run |
| 401 / 403 | the same, and the run fails loudly (the token is refused) |

🔴 **WHERE A SESSION IS BOUND IS SAVED BEFORE ITS FIRST UPLOAD LEAVES.** It used to be saved with the
session's other changes, up to two seconds later: a run killed in that window had shipped a prefix
under a state that still said "nowhere", so a later routing change found no instance to withdraw
from (S3b's audit). ⚠ The cost is one state save per session the FIRST time it is bound — a first run
over a large backlog saves once per session (`TestAnIdleRunSavesNothing` pins the count; an idle run
still saves nothing).

🔴 **A WITHDRAWAL IS SENT TO AN INSTANCE THAT IS NOT TAKING UPLOADS.** A 503 (disarmed) or a 507
(quota full) stops an instance for UPLOADS for the rest of the run, and a session bound for it used
to be skipped before it was read — so a read that changed its routing answer was never derived and
its prefix never withdrawn, for as long as the instance stayed stopped. Now a session WITH a shipped
prefix is still derived and routed (its new bytes only), and the withdrawal — which stores nothing
and is not behind the arming gate — goes out; a session with nothing shipped is still skipped
unread. A refused token (401/403) still ends every request to that instance. 🔴 A move asks the
DESTINATION first, so a stopped destination defers the move (`withdrawal-pending`, retried); only the
HOLDER has to be reachable for the withdrawal itself.

## `held=` is not the backlog: `--list-held` and `--clear-held`

🔴 **`held=` COUNTS THE HOLDS ONE PASS MADE. A HELD SESSION IS THEN NEVER COUNTED AGAIN.** `held` is
FINAL in the state, and `runOpencode`/`runClaude` return at the top for it — before routing, before
every counter but `sessions=`. So the pass that holds a session says `held=<n>` once, logs one
`held <root>: <reason>` line, and EVERY LATER PASS SAYS `held=0` ABOUT THE SAME SESSION, forever. A
zero there means "this pass held nothing", never "nothing is held" (measured on a two-instance host:
30 sessions held in one pass, `held=0` on every pass afterwards, 883 held in the state).

The level is on the run line as **`held-backlog=<n>`** (read from the state after the pass), and the
sessions themselves are two modes:

| mode | what it does |
|---|---|
| `--list-held` | prints one line per held session, tab-separated `<root> <runtime> <clearable\|permanent> <instance\|-> <reason> <kept-because\|->`, then `held=<n> clearable=<n>` on stderr. Reads only |
| `--clear-held` | clears every CLEARABLE hold and saves the state, under the same run lock a pass takes. Writes; prints `cleared <root> <runtime> <reason>` per session and names every KEPT one on stderr as `kept <root> (…): not clearable — <why>` |

**Clearable means PROVABLY never left this host — never "`instance` is empty".** 🔴 An empty
`instance` used to be read as "nothing of this session ever left this host", and that is false after a
WITHDRAWAL: holding a bound session withdrew it first and emptied `instance`. Clearing such a hold made
the next pass re-send the session to the instance it was withdrawn from — with no position probe,
because the probe ran only for a BOUND session — that instance answered 410 (a withdrawal is a final
deletion for its uploader), and the session was marked `deleted`, for good. Measured on a
two-instance host: 49 sessions lost this way, every one a `withdrawn` line in the server's deletion
journal.

So the state now keeps a **shipping history** per session, and a hold is clearable only when it says
so ([`HeldEntry.Kept`](state.go)):

| state field | meaning | a hold with it is |
|---|---|---|
| `instance` non-empty, or `deleted` | a prefix is bound there / an instance answered 410 | kept |
| `withdrawn_from` | instances this agent ASKED to withdraw the session — recorded and saved BEFORE the request leaves, so a lost answer or a kill cannot hide one; each may hold a FINAL deletion of the root | kept |
| `bound_ever` | every instance the session was ever bound to (saved before its first upload there) — the "ever shipped" fact | kept |
| `history_kept` false | the session was first recorded by an agent that kept no history (a LEGACY state) | kept |
| none of the above, `history_kept` true | never bound, never withdrawn | **clearable** |

⚠ **The legacy default is KEPT, deliberately.** A legacy state cannot tell "never shipped" from
"withdrawn": a withdrawal resets every watermark, and the state has no counter of what ever shipped,
so nothing in it proves a legacy empty-`instance` hold safe. The cost is that a legacy hold which
genuinely never shipped is no longer clearable through `--clear-held`; the alternative is the data
loss above. A hold recorded by this agent onwards is classified exactly.

**Defence in depth.** EVERY first binding — a new session, a withdrawn one, a legacy one, and every
root of a lost or wiped state file — is sent the same position probe as a move BEFORE it is bound (one
request per new binding): 410 HOLDS it (`HOLD <root>: … which refuses this session (410: withdrawn or
deleted there)…`, counted `held`), no answer defers it to the next run, and an instance not taking
uploads this run skips it unbound. And a 410 on an upload to an instance in `withdrawn_from` — the
agent's own withdrawal answering back — HOLDS the session with the same reason; it is never marked
`deleted`, which is reserved for a 410 on an upload no withdrawal explains.

⚠ **The hold reason is deliberately neutral** (`410: withdrawn or deleted there`): a 410 may be this
agent's withdrawal, the owner's delete or retention. 🔴 **A restore goes by the SERVER journal's
`reason` for the root, never by the local hold reason.**

**Operator note — which holds `--clear-held` now refuses:**

```sh
cairn-capture --list-held | awk -F'\t' '$3 == "permanent"'       # $6 is why each is kept
cairn-capture --list-held | awk -F'\t' '$6 ~ /withdrawn from|predates the shipping history/'
#   ^ the ones a clear could lose: recorded withdrawals, AND legacy holds (whose withdrawal, if any,
#     was never recorded) — check each legacy root against the server journal
```

A routing-only hold this agent recorded (never bound, never withdrawn) is cleared as before, and the
next pass reads the session and routes it under whatever the rules now say. 🔴 **A RULE CHANGE ALONE RECOVERS NOTHING**: `held` is final, so fixing a routing rule that
held sessions leaves every one of them held until an operator clears it (`--clear-held`).

## `--reevaluate-held`: recovering the holds the old unnamed-scope rule made

Before 2026-12-03 a scope the routing table does not name HELD the session on a multi-instance host,
with the reason `scope X routes to no configured instance` (the same text then also covered a scope
the table routes to an unconfigured alias). The rule change recovers none of them — `held` is final —
and `--clear-held` cannot either: such holds are LEGACY (`history_kept` false), and a legacy hold may
have been WITHDRAWN without a record. `--reevaluate-held` is the one-off path:

```sh
cairn-capture --reevaluate-held                                   # read-only: no lock, no write, no probe
cairn-capture --reevaluate-held -host H -worker URL -capture-token-file F [-worker client=URL …]   # + probes (store nothing)
cairn-capture --reevaluate-held -host H -worker … -capture-token-file … -apply                     # clears the `ship` ones, under the run lock
```

One tab-separated line per held session: `<outcome> <root> <runtime> <history-kept|legacy>
<target|-> <owner-only|-> <bytes|-> <held reason> <detail>`, then the counts on stderr. It selects
holds with the OLD text, re-decides each over its `V` under the CURRENT rule, and — given workers —
sends the destination the same position probe every first binding gets:

| outcome | meaning | `-apply` |
|---|---|---|
| `ship` | the current rule places it, the destination answered with a position | clears `held`/`held_reason` (re-checked at the write); the next pass binds (probing again) and ships it owner-only |
| `unprobed` | placeable, no `-worker` given | — (`-apply` refuses to run without workers) |
| `needs-server-restore` | the destination answered **410**: it holds a final deletion of this root | **left held, untouched** — cleared, the next pass would probe, get 410 and re-hold it as `410: withdrawn or deleted there`. Restore by the section below, going by the SERVER journal's `reason` |
| `probe-failed` | no usable answer | left; ask again |
| `still-held` | a scope in `V` the table routes to an unconfigured alias | left |
| `excluded` | any other hold — 🔴 including, explicitly, the operator-frozen `routed back to <x>, which deleted this session's transcript` holds | never touched |

`bytes` is the size of a Claude Code session's files under `-claude-root` (`-` for opencode, whose
transcript lives in opencode's database). `history-kept|legacy` is `history_kept`; for a legacy hold
an empty `withdrawn_from` proves nothing — which is why the probe, not the state, decides.

## Restoring sessions a capture bug deleted

When the server's deletion journal shows a root deleted with `reason: withdrawn` by THIS host's
uploader, and the local state marks it `deleted` (the bug above), the transcript is still on the
host and can be re-shipped. Per root, in this ORDER — each step assumes the one before it:

1. **Server:** remove the root's `withdrawn` lines from the instance's deletion journal (only those —
   never an owner-delete or retention line; the journal's `reason` is the authority, not the local
   hold reason), then **restart the server** so it re-reads the journal.
   🔴 **Keep the journal's backup copy OUTSIDE the transcript directory.** `cairn-ui` refuses to start
   when that directory holds any entry the transcript store does not own (`the transcript directory
   holds an entry the transcript store does not own`, `archive.ErrForeignEntry`), so a
   `journal.bak` left beside the journal turns the restart this step asks for into an outage —
   measured, not inferred.
   ⚠ **An off-site backup of the transcript directory will refuse the edited journal** if, like the
   reference deployment's, it only ever uploads a journal that EXTENDS the copy it already holds —
   removing lines makes it stop extending, so every run refuses until you run ONE deliberate
   rebase. See your deployment's backup docs (the reference deployment's restore runbook,
   "After editing the store's journal": one backup run with
   `TX_JOURNAL_REBASE_SHA256=<sha256 of the edited journal>`).
2. **Host:** stop the capture timer (`systemctl --user stop cairn-capture.timer`) and confirm no pass
   holds the run lock (`<state>.lock`; `--clear-held` answers "another run holds the lock" while one
   does).
3. **State edit**, for each root under `sessions`: remove `deleted` and `instance`; set
   `"withdrawn_from": ["<instance>"]`; leave `held` and `history_kept` ABSENT. Example:

   ```json
   "<root>": { "runtime": "claude", "withdrawn_from": ["<instance>"], "evidence": {}, ... }
   ```

   The next pass probes the instance before binding (every first binding is probed), and
   `withdrawn_from` makes any later 410 a hold — so a journal line you missed holds the session
   instead of deleting it again.
4. **One pass** (`cairn-capture --run …`, or start the service once), then verify the run line says
   `deleted=0`, the roots are bound and shipping, and `--list-held` names none of them. Then restart
   the timer.

## A session deleted on its instance (410)

An upload answered **410 `{"refused":"deleted"}`** means the session's transcript was deleted on that
instance — by its owner, by this agent's withdrawal, or by retention — and that is FINAL there. The
agent marks the session (`deleted` in the state, saved at once), logs `DELETED <root>` ONCE, counts it
`deleted` on that run's summary line, and never reads or sends it again. Without that mark the
session was refused every run, and a stream or blob sent from its start was accepted, re-creating
on the instance the session its owner had deleted.

🔴 **The destination is asked BEFORE the current holder is told to forget** (#273's audit F1, closed
in S10). A routing-TABLE edit can send a session back to an instance it was once withdrawn from, where
its deletion is final. Withdrawing first removed the prefix from the instance that held it, and the
first upload to the other then answered 410 and marked the session `deleted` — captured nowhere, over
an edit to a table. So on a move the agent first sends the destination a position probe (the CAS's own
409, which stores nothing), and ONLY a definite "not deleted here" lets the withdrawal go ahead:

| the destination answers | the agent |
|---|---|
| a position (the 409) | withdraws from the holder and moves the session, as before |
| 410 | HOLDS the session where it is, for good: no withdrawal, nothing more of it shipped, `HOLD <root>: its routing answer now names instance <x>, where this session's transcript was DELETED…` logged once, counted `held` |
| nothing — unreachable, a 5xx, disarmed, a refused token | DEFERS: nothing is withdrawn and nothing of the session is sent this run; counted `withdrawal-pending`; asked again next run |

The third row is #274's audit: the first version withdrew on no answer, so a destination that was
merely down when the table was edited — and would have said 410 — still ended the capture everywhere.

⚠ **The trade, an AGENT decision open to operator review.** While the destination cannot be asked —
and for good once it answers 410 — the prefix stays on an instance the CURRENT table no longer routes
its scopes to, and nothing new of the session is captured. The alternative (withdraw at once, as
decision 16 reads) keeps the routing rule strict and loses the session's capture whenever the
destination turns out to have deleted it. Removing a held prefix is the operator's act: the owner's
delete, on that instance.

⚠ **NOTHING SUPPORTED PUTS A SESSION HELD THIS WAY BACK ON THE INSTANCE ITS SCOPES NAME.** Its hold
names an instance, so `--list-held` prints it `permanent` and `--clear-held` keeps it; the
destination's deletion is final for the root (the archive's deletion journal, read at start, has no
route or verb that removes an entry — and deliberately so); and editing the state file is the
"do not remove the entry" case above. What exists is the prefix where it is, owner-deletable there.
That is why the move that CAUSED such a hold must not happen on a one-run answer: a bound session
under F1 is deferred for up to an hour rather than moved (step 3 above). ⚠ That stops the flip whose
F1 clears inside the window; a session whose F1 outlives the window is moved by the base rule and
can still flip into this hold (step 3's residual 1). And it does NOT rescue a session an older build
already moved on F1 — that one is bound to the default now, is deferred while its window runs, and
when its ledger line lands its move back is refused 410 and held, exactly as before. Deferring
guarantees only "no ship and no withdrawal inside the window"; it is not T3 coverage (residual 2).

⚠ **What it cannot do.** The withdrawal table's third row reads "never landed" off this agent's own
watermarks, which a kill can leave unsaved — but then the instance DOES hold the prefix and answers
`true`, so the case cannot be confused in the direction that matters. And `deleted` is per session,
not per instance: a session marked deleted is not sent to ANY instance afterwards.
