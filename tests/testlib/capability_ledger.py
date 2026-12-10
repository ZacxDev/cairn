"""THE CAPABILITY LEDGER: one place that says what `cairn` can do, and on which
surfaces.

🔴 WHY A LEDGER AT ALL. `claudedocs/plan-cairn-control-plane.md` §I commits to a
UI with the requirement that the CLI cover every feature. "Somebody will remember
to add the verb" is not a mechanism: it is a promise, and a promise cannot go red.
So the capability set is DECLARED here, once, and asserted against the CLI verb
table (`cairn -verbs`) and the HTTP route table (`cairn-server -routes`) — both
read out of the RUNNING Go binaries — in BOTH directions: a surface that GROWS
without a row fails, and a surface that SHRINKS while its row stays fails. An
asserted ledger that only catches growth is half a ledger: it cannot tell you the
feature you were promised parity on was deleted.

🔴 RE-POINTED, NOT DELETED, WHEN THE PYTHON CLIENT WAS RETIRED. Until then this
ledger was asserted against the Python client's argparse parser and the Python
server's dispatch tables, with the Go binaries checked only for the rows marked
Go-only. With one implementation left, the binaries' own printed tables are the
discovered operand for EVERY row, and the Go-only mark was folded away: it said
"this surface has no Python twin", which carries nothing now.

🔴 WHAT A ROW CLAIMS, AND WHAT IT DOES NOT. A row says this capability is
REACHABLE on that surface. It does NOT say the CLI verb is a client of the route,
and for two rows it demonstrably is not: `cairn recall` and `cairn search` render
the LOCAL cache that `sync` populated and never request `/api/v1/recall/<scope>`
or `/api/v1/search/<scope>` — measured, the client has exactly one read request
builder and its target is `/api/v1/snapshot`. Those two capabilities therefore
have TWO implementations of one answer, which is the "two renderers drift" risk
the plan names, and the row is where that is written down rather than discovered
later by a diff. Pairing them is still the honest shape: the parity question is
"can a CLI user get a scope's digest", and the answer is yes.

🔴 THE ROW SHAPE HAS TO EXPRESS AN ASYMMETRY, NOT FORCE A MAPPING. The two
surfaces are deliberately not 1:1, so every absence is declared WITH ITS REASON
and `Capability` refuses a row that leaves one unexplained:

  * three verbs answer from the local cache and have no route at all
    (`validate`, `ls-entries`, `doctor`);
  * `/healthz` has no verb — it is the kubelet's probe, and `doctor` is the
    operator-facing reachability answer;
  * ONE route carries TWO capabilities: `PUT …/entry/<scope>/<ref>` replaces
    behind `If-Match` and CREATES behind `If-None-Match: *`. It is one route on
    purpose (two rows would mean two URLs for one noun), so the ledger mirrors it
    — and any route named by more than one row must say what discriminates them;
  * the `memo-*` and `transcript` verbs are clients of `cairn-ui`'s CLIENT
    LISTENER, not of the pod, so they name no route in the pod's ledger.

⚠ WHAT THE ROUTE COMPARISON CANNOT SEE: `cairn-server -routes` prints
`<METHOD> <head>` only, so a ledger path's later components (`{scope}/{ref}`,
a `/bullets` tail) are documentation, not checked. (The retired Python server's
tables carried an arity, which let an earlier version of this module derive and
compare the whole path; the binary does not print one.) The conformance corpus
requests each route at its real arity, which is where a wrong arity goes red.

⚠ THE UI COLUMN DOES NOT EXIST YET, deliberately. §I names three surfaces; the
third has no code (plan P5), and a field with nothing to assert against is a
column that drifts unchecked. It arrives with the UI, in the same commit as the
guard that reads it.

⚠ AND THIS IS A PYTHON TABLE, WHICH BOUNDS WHO CAN READ IT. It is asserted by
the Python suite (against the binaries, in the `go` job) and by `flake.nix`'s two
`*-declares-its-*` checks (against the same binaries, in the nix sandbox). If the
Go side must read it, it becomes a data file — and that is a one-file change
precisely because nothing outside this module knows the shape.
"""

from __future__ import annotations

import re
from dataclasses import dataclass
from pathlib import Path

#: The two values of the read/write axis. It is about THE SERVED STORE, not about
#: local disk: `sync` WRITES the local cache and is still a `READS` capability,
#: because nothing it does changes what another reader sees. Getting this axis
#: backwards for a write verb is not cosmetic — the client's verb table marks
#: write verbs so an unreachable store exits 7 ("the record was NOT made")
#: rather than 3 ("nothing was shown"), and `cairn -verbs` prints that flag, which
#: the ledger tests assert this column against.
READS = "reads"
WRITES = "writes"

REPO = Path(__file__).resolve().parents[2]


@dataclass(frozen=True)
class Capability:
    """One thing cairn can do, and the surfaces it is reachable on.

    `name` is a stable id and deliberately NOT a verb spelling: renaming a
    subcommand should move one field, not the identity of the capability.
    `route` is `(METHOD, path)` where the path's `{placeholders}` are named for a
    reader — the guard normalises them away, so the names are documentation and
    the COUNT of them is what is checked.
    """

    name: str
    effect: str
    cli: str | None
    route: tuple[str, str] | None
    #: Required exactly when the matching surface is absent. A bare `None` would
    #: record that a surface is missing; these record WHY, which is the part a
    #: reader needs in order to tell a deliberate asymmetry from a parity gap.
    no_cli_because: str = ""
    no_route_because: str = ""
    #: What distinguishes this row from another row sharing its route. Mandatory
    #: in that case, unused otherwise.
    note: str = ""
    def __post_init__(self) -> None:
        if self.effect not in (READS, WRITES):
            raise ValueError(f"{self.name}: effect {self.effect!r} is not reads/writes")
        if (self.cli is None) != bool(self.no_cli_because):
            raise ValueError(
                f"{self.name}: a row with no CLI verb must say why, and a row "
                f"WITH one must not (cli={self.cli!r}, "
                f"no_cli_because={self.no_cli_because!r})"
            )
        if (self.route is None) != bool(self.no_route_because):
            raise ValueError(
                f"{self.name}: a row with no route must say why, and a row WITH "
                f"one must not (route={self.route!r}, "
                f"no_route_because={self.no_route_because!r})"
            )
        if self.cli is None and self.route is None:
            raise ValueError(
                f"{self.name}: a capability reachable on NO surface is not a "
                f"capability — nothing can be asserted about it in either "
                f"direction, so the row would only ever be prose"
            )


# 🔴 THE LEDGER. Adding a verb or a route means adding or amending a row HERE, in
# the same commit, or `tests/test_capability_ledger.py` goes red. Deleting one
# means deleting the row — and if a row looks stale, that is the question the
# gate exists to force somebody to answer out loud.
LEDGER: tuple[Capability, ...] = (
    Capability(
        name="snapshot-sync",
        effect=READS,
        cli="sync",
        route=("GET", "/api/v1/snapshot"),
        note="the one route the client actually requests on a read path",
    ),
    Capability(
        name="scope-digest",
        effect=READS,
        cli="recall",
        route=("GET", "/api/v1/recall/{scope}"),
        note="two implementations of one answer: the verb renders the synced "
             "cache, the route renders server-side. Plan P2 deletes one.",
    ),
    Capability(
        name="scope-search",
        effect=READS,
        cli="search",
        route=("GET", "/api/v1/search/{scope}"),
        note="as `scope-digest`: the verb searches the cache, not the route",
    ),
    Capability(
        name="scope-sessions",
        effect=READS,
        cli="sessions",
        route=("GET", "/api/v1/sessions/{scope}"),
        note="like `scope-digest`, the verb renders the synced cache and never "
             "requests the route — but both call ONE Go renderer "
             "(`report.Sessions`), so the two answers share every report byte "
             "rather than being two implementations of it",
    ),
    Capability(
        name="scope-arcs",
        effect=READS,
        cli="arcs",
        route=("GET", "/api/v1/arcs/{scope}"),
        note="the verb IS a client of the route: registrations live only in the "
             "pod's journal, never in the cache, so `cairn arcs` prints the pod's "
             "body verbatim and there is one renderer (`report.Arcs`)",
    ),
    Capability(
        name="arc-show",
        effect=READS,
        cli="arc-show",
        route=("GET", "/api/v1/arc/{home}/{slug}"),
        note="a client of the route, like `scope-arcs`: the pod's body verbatim",
    ),
    Capability(
        name="arc-memberships",
        effect=READS,
        cli="arc-memberships",
        route=("GET", "/api/v1/memberships"),
        note="a client of the route, like `arc-show`: which registered arcs list ONE session as a "
             "member, the session id in `?session=` (a session id may contain `.`, which no path "
             "component may). The pod serves JSON (`report.MembershipsReport`); the verb prints it "
             "with `--json` or renders it through the same report's `RenderText`",
    ),
    Capability(
        name="arc-register",
        effect=WRITES,
        cli="arc-register",
        route=("PUT", "/api/v1/arc/{home}/{slug}"),
        note="appends one record to the pod's arc journal, which lives OUTSIDE the "
             "store tree; it changes what a reader of the declared scopes sees",
    ),
    # Scope mail's four verbs (S3 of `claudedocs/plan-cairn-scope-mail.md`, decision 8). Each
    # is a client of `cairn-ui`'s CLIENT LISTENER (`internal/clientapi`, `-client-api-addr`),
    # NOT of the pod, so no row names a route: the pod's ledger does not move (closing-condition
    # part 3), and the listener's own route ledger is `clientapi.ClientRoutes()`, pinned by
    # `TestTheClientRouteLedgerMatchesTheDispatchTable`.
    Capability(
        name="memo-check",
        effect=READS,
        cli="memo-check",
        route=None,
        no_route_because="reads `GET /client/v1/memos` on `cairn-ui`'s client listener, never "
                         "the pod; that listener's routes are `clientapi.ClientRoutes()`",
        note="the delivery hook's verb: one fenced preview block of the memos this session has "
             "not seen, with a `memo-status=` token as its first stderr line",
    ),
    Capability(
        name="memo-read",
        effect=READS,
        cli="memo-read",
        route=None,
        no_route_because="reads `GET /client/v1/memo` and `/client/v1/memos` on `cairn-ui`'s "
                         "client listener, never the pod",
        note="full bodies through the same fenced renderer as the preview",
    ),
    Capability(
        name="memo-send",
        effect=WRITES,
        cli="memo-send",
        route=None,
        no_route_because="writes `POST /client/v1/memos` on `cairn-ui`'s client listener; a "
                         "memo lives in `cairn-ui`'s database, never in the store tree",
        note="WRITES a memo row and its `sent` event, which other sessions then read",
    ),
    Capability(
        name="memo-retract",
        effect=WRITES,
        cli="memo-retract",
        route=None,
        no_route_because="writes `POST /client/v1/memo/retract` on `cairn-ui`'s client listener",
        note="NULLs the memo's text and appends a `retracted` event",
    ),
    Capability(
        name="scope-sources",
        effect=READS,
        cli="sources",
        route=("GET", "/api/v1/sources/{scope}"),
        note="the verb IS a client of the route (S3 of the scope-refs plan): declarations live "
             "in the sources journal outside the store tree, never in the cache, so `cairn "
             "sources` prints the pod's body verbatim and there is one renderer "
             "(`report.Sources`). Read-only: the browser surface is the journal's ONLY writer",
    ),
    Capability(
        name="whoami",
        effect=READS,
        cli=None,
        route=("GET", "/api/v1/whoami"),
        no_cli_because="its consumer is an issuing service that already holds the caller's token "
                       "and reads the JSON body directly; no client verb is proposed. A verb would "
                       "be a separate change and would move this row",
        note="the caller's OWN authority as JSON: its principal, the federation status and the "
             "split of the groups ITS token claimed, and the scope names it may read. A self-view, "
             "never an enumeration of the group map or of other principals",
    ),
    Capability(
        name="audit-refs",
        effect=READS,
        cli="audit-refs",
        route=None,
        no_route_because="reads `GET /api/v1/sources/{scope}` (the `scope-sources` row's route) and the "
                         "synced cache, then fetches the DECLARED REMOTES itself on the auditing host; "
                         "the pod never fetches, so there is no route of its own",
        note="S5 of the scope-refs plan: checks entries' paths, symbols, RESOLVED shas and PR refs "
             "against the scope's code sources, exiting on doctor's 0/9/10. Writes only its own "
             "mirror cache",
    ),
    # The transcripts plan's agent read API client (S8, decision 17; Q15 adopted under O13). Like
    # the memo verbs it is a client of `cairn-ui`'s CLIENT LISTENER (`CAIRN_UI_URL`), never of the
    # pod, so no row names a route here: the pod's ledger does not move, and the listener's routes
    # are `clientapi.ClientRoutes()` (the browser surface serves the same three answers under
    # `/transcript/…`, in `ui.DeclaredRoutes()`).
    Capability(
        name="transcript",
        effect=READS,
        cli="transcript",
        route=None,
        no_route_because="reads `GET /client/v1/transcript/{skeleton,records,tool}` on `cairn-ui`'s "
                         "client listener, never the pod; a stored transcript lives in `cairn-ui`'s "
                         "transcript archive, outside the store tree",
        note="one verb, three actions (`skeleton`, `records`, `tool`) as its positional; prints the "
             "listener's JSON verbatim and records `*` in the read ledger",
    ),
    # L2 SEARCH over the stored transcripts (Phase 1 of the v1 event-log plan). Like `transcript` it is a
    # client of `cairn-ui`'s CLIENT LISTENER, never of the pod: its routes are `clientapi.ClientRoutes()`
    # (`/client/v1/log/{list,search}`, GATED to single-user instances), and `log read` is the
    # `transcript` row's records route.
    Capability(
        name="log",
        effect=READS,
        cli="log",
        route=None,
        no_route_because="reads `GET /client/v1/log/{list,search}` and `GET /client/v1/transcript/records` on "
                         "`cairn-ui`'s client listener, never the pod; the index lives in `cairn-ui`'s database",
        note="one verb, three actions (`list`, `search QUERY`, `read SESSION`) as its positional; renders "
             "the listener's answers as bounded lines and records `*` in the read ledger",
    ),
    # PATH -> ENTRY association over the local cache (Phase 5 of the v1 event-log plan): which entries
    # of a scope a list of repo-relative paths names, through `store.AssociatePaths` — the matcher
    # `recall`'s focus window already runs. It reads the cache only, so it has no route.
    Capability(
        name="associate",
        effect=READS,
        cli="associate",
        route=None,
        no_route_because="matches paths against the entries already cached on this host; it never "
                         "asks the pod anything the cache does not already hold",
        note="`--paths-from FILE|-`, `--min-paths N`, `--json` (the versioned `associate` document); "
             "records the resolved scope in the read ledger",
    ),
    # Phase 5: the reader's own answers to "which refs collide" and "what does the reader see in
    # this entry", so no consumer re-implements the resolver or the grammar.
    Capability(
        name="refs",
        effect=READS,
        cli="refs",
        route=None,
        no_route_because="walks the entries already cached on this host through the reader's own "
                         "resolver; asks the pod nothing",
        note="`--scope`/`--all-scopes`, `--json` (the versioned `refs` document); collisions are "
             "exactly the refs `ResolveRefTiered` calls ambiguous",
    ),
    Capability(
        name="parse",
        effect=READS,
        cli="parse",
        route=None,
        no_route_because="parses one local file or stdin, offline; touches no store",
        note="`--file PATH|-`, `--bullets`, `--json` (required): front matter, headings, sections and "
             "journal bullets as the reader sees them",
    ),
    # Phase 5: the reader's ref fold for strings that are not an entry's (a typed service name, a
    # repo basename, a path no entry matched), so no consumer keeps a copy of `NormalizeRef`.
    Capability(
        name="fold",
        effect=READS,
        cli="fold",
        route=None,
        no_route_because="folds the strings it is given, offline; touches no store",
        note="`--file PATH|-` (a JSON array of strings), `--json` (required): each string's "
             "`NormalizeRef` and `PathRefs`",
    ),
    # Phase 5: `internal/hostid`'s "which machine am I" — the label, what decided it, the machine id
    # and their join — so no consumer keeps a copy of the CAIRN_HOST/ASIB_HOST/ACTIVITY_HOST rule.
    Capability(
        name="hostid",
        effect=READS,
        cli="hostid",
        route=None,
        no_route_because="its subject is THIS machine's environment and machine id; the pod "
                         "cannot observe either",
        note="`--json` (the versioned `hostid` document: host, label, label_source, label_env, "
             "machine_id)",
    ),
    Capability(
        name="cache-validate",
        effect=READS,
        cli="validate",
        route=None,
        no_route_because="parse-checks the bytes already on this host; there is "
                         "nothing for the pod to answer",
    ),
    Capability(
        name="cache-list-entries",
        effect=READS,
        cli="ls-entries",
        route=None,
        no_route_because="lists the cached files as paths a local tool can open; "
                         "the remote equivalent is the snapshot's own listing",
    ),
    Capability(
        name="host-diagnosis",
        effect=READS,
        cli="doctor",
        route=None,
        no_route_because="its subject is THIS host and THIS credential — cache "
                         "siting, stamp age, which store the reader resolves. A "
                         "route could not observe any of it",
    ),
    Capability(
        name="instance-routing",
        effect=READS,
        cli="routes",
        route=None,
        no_route_because="its subject is THIS host's configuration — which "
                         "instances are configured here and which scope the "
                         "operator's own table sends where. No instance can "
                         "answer it: a pod knows nothing about its siblings, and "
                         "the table is deliberately not something this software "
                         "stores",
    ),
    Capability(
        name="append-bullet",
        effect=WRITES,
        cli="append",
        route=("POST", "/api/v1/entry/{scope}/{ref}/bullets"),
    ),
    Capability(
        name="replace-entry",
        effect=WRITES,
        cli="put",
        route=("PUT", "/api/v1/entry/{scope}/{ref}"),
        note="`If-Match: <revision>` — replaces bytes the caller has seen",
    ),
    Capability(
        name="create-entry",
        effect=WRITES,
        cli="create",
        route=("PUT", "/api/v1/entry/{scope}/{ref}"),
        note="`If-None-Match: *` — the same route, refusing to overwrite",
    ),
    Capability(
        name="liveness",
        effect=READS,
        cli=None,
        no_cli_because="the kubelet's unauthenticated probe, which says nothing "
                       "but `ok`. `doctor` is the operator-facing reachability "
                       "answer and reports more than a probe may reveal",
        route=("GET", "/healthz"),
    ),
)


def normalise_path(path: str) -> str:
    """`/api/v1/recall/{scope}` -> `/api/v1/recall/{}`.

    ⚠ SO THE PLACEHOLDER NAMES ARE NOT CHECKED BY ANYTHING — only how many
    components there are and where they sit. `{scope}` naming a ref would read
    wrong to a human and pass here.
    """
    return re.sub(r"\{[^{}]*\}", "{}", path)


#: The prefix every route `cairn-server -routes` names lives under. A ledger route
#: outside it (`/healthz`) is not in that vocabulary.
API_PREFIX = "/api/v1/"


# ---------------------------------------------------------------------------
# The ledger, projected into the vocabulary the Go binaries print.
# ---------------------------------------------------------------------------
#
# 🔴 PURE FUNCTIONS OF PLAIN VALUES, so each comparison can be fed a SYNTHETIC
# surface and watched to go red and green without a compiler
# (`tests/test_capability_ledger.py`); the real operands are read out of the RUNNING
# binaries by `tests/test_go_client_ledgers.py`, in the `go` job, which has one.


def ledger_verbs(ledger: tuple[Capability, ...] = LEDGER) -> dict[str, bool]:
    """Every CLI verb a row names -> whether it WRITES the store.

    Two rows naming one verb is refused at the test layer
    (`test_no_cli_verb_is_claimed_by_two_rows`); here the last row would win.
    """
    return {row.cli: row.effect == WRITES for row in ledger if row.cli is not None}


def ledger_route_names(ledger: tuple[Capability, ...] = LEDGER) -> frozenset[str]:
    """Every `<METHOD> <head>` the ledger's `/api/v1/` routes are dispatched as.

    That is the vocabulary `cairn-server -routes` and `requests.json` speak, so the
    path is reduced to its head — and a GET route is ALSO a HEAD route, because the Go
    server expands every read head over both safe methods (`safeReadMethods`).
    `/healthz` is outside that vocabulary and is not projected.
    """
    out: set[str] = set()
    for row in ledger:
        if row.route is None:
            continue
        method, path = row.route
        if not path.startswith(API_PREFIX):
            continue
        head = path[len(API_PREFIX):].split("/", 1)[0]
        out.add(f"{method} {head}")
        if method == "GET":
            out.add(f"HEAD {head}")
    return frozenset(out)


def parse_verbs_table(lines: list[str]) -> dict[str, bool]:
    """`cairn -verbs` output (`<verb> reads|writes` per line) -> verb -> writes.

    Refuses an unparseable row rather than skipping it: a skipped row is a verb the
    comparison silently never sees.
    """
    out: dict[str, bool] = {}
    for row in lines:
        name, _, effect = row.strip().partition(" ")
        if effect not in (READS, WRITES) or not name:
            raise AssertionError(f"unparseable `cairn -verbs` row {row!r}")
        out[name] = effect == WRITES
    return out


def verb_problems(declared: dict[str, bool], go_verbs: dict[str, bool]) -> list[str]:
    """`cairn -verbs` against the ledger, BOTH directions, plus the write flag.

    Each way it can fail has its own sentence:

      * a verb the client has and no row names — an UNDECLARED capability;
      * a row naming a verb the client does not have — a STALE row (a capability the
        ledger still promises was deleted);
      * a verb whose read/write flag disagrees with its row — the flag decides whether
        an unreachable store exits 7 or 3.
    """
    problems: list[str] = []
    undeclared = sorted(set(go_verbs) - set(declared))
    if undeclared:
        problems.append(
            f"UNDECLARED verb(s) {undeclared}: the Go client has them and no row in "
            f"`testlib/capability_ledger.LEDGER` names them. Add a row in the same change."
        )
    stale = sorted(set(declared) - set(go_verbs))
    if stale:
        problems.append(
            f"STALE row(s) for verb(s) {stale}: the ledger names them and the Go client "
            f"does not have them, so a promised capability was deleted."
        )
    flipped = sorted(v for v in set(declared) & set(go_verbs) if declared[v] != go_verbs[v])
    if flipped:
        problems.append(
            f"verb(s) {flipped} disagree with their row about whether they WRITE. That flag "
            f"decides whether an unreachable store exits 7 (the record was NOT made) or 3."
        )
    return problems


def route_problems(declared: frozenset[str], go_routes: set[str]) -> list[str]:
    """`cairn-server -routes` against the ledger's routes, BOTH directions."""
    problems: list[str] = []
    undeclared = sorted(go_routes - declared)
    if undeclared:
        problems.append(
            f"UNDECLARED route(s) {undeclared}: the Go server dispatches them and no row "
            f"names them. Adding a dispatch-table row is adding a public endpoint."
        )
    stale = sorted(declared - go_routes)
    if stale:
        problems.append(
            f"STALE route(s) {stale}: a row names them and the Go server — the DEPLOYED "
            f"pod — does not dispatch them."
        )
    return problems
