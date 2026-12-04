# The HTTP conformance suite

This is the instrument that turned "we ported it carefully" into a measurement. It holds
the store API's contract as **HTTP-level golden fixtures** and replays the same declared
requests against the Go server (`cmd/cairn-server`, the deployed pod).

It speaks HTTP and nothing else. `cases.py` and `wire.py` import no part of any server
and no part of the client; `fixture.py` knows only how to build the fixture store and
mint the token file.

```bash
tests/conformance/run_go.sh                         # build cmd/cairn-server, boot it, replay (the gate)
tests/conformance/run_go.sh record <case-id>...     # record goldens for NEW rows — then REVIEW them
python3 tests/conformance/suite.py normalizations   # the declared licences to differ
python3 tests/conformance/suite.py build-store DIR  # materialise the world
```

`tests/test_conformance_suite.py` tests the instrument (the corpus guards, the frozen-corpus
check, the recorder's refusals) under pytest, in the tier with no Go toolchain; the `go` CI
job runs the replay itself, with a positive and a negative control.

## 🔴 The frozen corpus

**The goldens with no `recorded_from` field are a FIXED corpus, recorded from the retired
Python oracle (`server/server.py`) — the reference implementation the Go server was ported
from — and frozen as they stood at `ec1b756b15ea37469124c635d0d82f6e10d57899`, the last commit that had the oracle.** There are
128 of them (124 replayed, 4 kept as `oracle_only` records — see below). They are CONTRACT
WITNESSES: each says what the server must answer, and it was recorded from an implementation
other than the one it now tests.

🔴 **NONE OF THEM IS EVER RE-RECORDED.** The server that produced them is deleted, and
re-recording one from the Go server would certify Go against itself — a green that measures
nothing. `suite.check_frozen_corpus` pins the unstamped set by count (`FROZEN_ORACLE_GOLDENS`)
and by a digest over every file's bytes (`FROZEN_ORACLE_DIGEST`), and `run` fails before it
compares anything if a frozen golden was edited, deleted or added. If a frozen golden
disagrees with the Go server, that is a finding about the server (or a deliberate contract
change that must be argued in review and recorded here), never a reason to regenerate.

**`recorded_from: cmd/cairn-server`** marks a golden recorded from the Go server itself. It is
a **CHANGE DETECTOR, not a contract witness**: it can only say the served bytes did not MOVE,
never that they are right, because an expectation derived from the implementation it tests
proves nothing about that implementation. 48 goldens carry it today — the `sessions`, `arcs`,
`arc`, `PUT arc`, `sources` and `whoami` rows, routes added after the oracle stopped being
extended. Their contract witnesses are the Go tests with literal expected bodies (for
`sessions`: `internal/report/sessions_test.go`, `internal/api/sessions_test.go`; for the arc
registry: `internal/report/arcs_test.go`, `internal/api/arcs_test.go`,
`internal/arcs/arcs_test.go`; `internal/api/sources_test.go`; `internal/api/whoami_test.go`)
and the relations here, which every one of those read heads joins.

### Adding a golden from now on

A FUTURE row gets its golden in exactly one way:

```bash
tests/conformance/run_go.sh record <case-id>...
```

It boots the Go server exactly as a `run` does, issues the WHOLE corpus in order (so the
golden is recorded under the arithmetic it is replayed under), and writes ONLY the named rows,
stamped `recorded_from: cmd/cairn-server`. It refuses — writing nothing — if no id is named,
if a named row already has a golden (frozen or not), if a named row is `oracle_only`, if a
relation fails over the server's answers, if a declared normalization fires on nothing, or if
a body names this machine. To change a Go-recorded golden, delete it in a reviewed commit
first, so the diff shows the old bytes and the new.

🔴 **AND A RECORDED GOLDEN MUST BE HAND-REVIEWED BEFORE IT IS COMMITTED.** The recorder cannot
tell a right answer from a wrong one; a reviewer reads the status, every header and the body
against what the route is documented to do, and states in the commit which Go test pins the
same behaviour with a LITERAL expectation. A golden nobody read is a snapshot of whatever the
server happened to do.

(History: until the oracle was retired, every golden was written by `suite.py generate` from
the oracle, and routes the oracle did not serve carried a "Go-only" mark and were recorded
by `run_go.sh record-go-only`. That mark was FOLDED, not dropped, when the oracle went: the rows,
routes and goldens all stayed, and only the mark — which said "this surface has no Python
twin" — carries nothing with one implementation. The `recorded_from` stamp it introduced is
what still distinguishes the two kinds of golden.)

## The pieces

| path | what |
|---|---|
| `world.json` | the fixture store: files, **mtimes**, the seed stamp, a scope's `.git/HEAD`, the principals, and the seeded arc and code-sources journals |
| `requests.json` | the declared request list — one row per case, plus the three relations |
| `golden/<case-id>.json` | one recorded response per case — frozen, or stamped `recorded_from` |
| `cases.py` | loads and VALIDATES the list; holds the route ledger |
| `wire.py` | issues a case, normalizes the answer, records or reads a golden |
| `fixture.py` | builds the world, mints the tokens, declares the server configuration |
| `suite.py` | the runner, the recorder, the relational assertions, the frozen-corpus check, the leak guard |
| `run_go.sh` | builds `cmd/cairn-server` from this tree, boots it over the world, runs `suite.py` |

## Goldens are RECORDED, never hand-written

A hand-edited golden asserts what somebody believed. Three things enforce that:

1. **Every golden records `body.sha256`**, and `read_golden` refuses a file whose recorded
   lines do not hash to it. A partial hand edit is a loud error.
2. **The frozen set is pinned by digest** (above), so even a consistent hand edit of a frozen
   golden fails the run.
3. **A new golden comes only from `run_go.sh record`**, which refuses to overwrite anything.

Bodies are stored as **lines**, so a golden that moves moves one line in the diff rather than
rewriting a single escaped string.

### The store cannot be checked in

Git stores no mtime, and this contract depends on mtimes: `/api/v1/snapshot`
preserves them with sub-second precision because the reader orders its index
newest-first by entry mtime. So the store is **built from `world.json`** on every
run, and `alpha-notes/gadget-one.md` and `gadget-two.md` deliberately share a
whole second and differ only in the fraction — that is the one input shape a
normalized tar destroys.

### The tokens are minted per run

A real-looking 58-character credential committed to a public repository is a
finding whether or not it ever authenticated anything, and `tests/leakscan.py`
refuses one on sight. `world.json` declares **principals**; `fixture.py` mints a
fresh token per principal per run and writes the token file. The request list
names principals symbolically, and the runner maps a name back to whatever token
the server under test was configured with by reading the same token file the
server reads. No response in this contract contains a token.

## The server under test must be configured like this

The goldens do not apply to a server started any other way. This is
`fixture.SERVER_ENV`, and it is part of the freeze — the oracle was booted with exactly
this table when the frozen goldens were recorded:

| env | value | why |
|---|---|---|
| `CAIRN_TRUSTED_PROXIES` | `127.0.0.1/32` | the suite connects over loopback, so loopback is the trusted proxy and `CF-Connecting-IP` is honoured |
| `CAIRN_MAX_FAILURES` | a large number | **see below** |
| `CAIRN_HOST` | `conformance-oracle` | keeps the real hostname out of a report body. Defence in depth only — the normalization is what makes a golden host-independent. The label is frozen with the corpus; it does not claim which server is running |

🔴 **`MAX_FAILURES` is the one that would silently destroy a run.** The lockout
answers the *same uniform 401* a bad token does — that is the design — so once it
trips, a correctly authorized request also answers 401 and matches no golden
except by accident. This corpus issues fifteen deliberate refusals from one
client address, and the six carrying a wrong-or-absent credential are the ones
the limiter counts — over the production default of five per minute. (A non-API
path and a missing client IP are deliberately *not* counted.) The raised ceiling
is kept honest by the **canary**: `put-no-precondition` is
authenticated, touches no store state, and is re-issued as the last request of
every run. If it stops matching its golden, either a lockout tripped or the run
mutated state a read depends on, and nothing after that point can be trusted.

🔴 **The route ledger needs the server's own declaration.** `suite.py run` and `record`
REFUSE to start without `--server-binary`; the corpus is validated against what that binary
prints for `cairn-server -routes` (`api.DeclaredRoutes()`), failing when the server declares a
route no row addresses or a row addresses a route the server does not declare. `run_go.sh`
passes the binary it built. The same relation is checked in-process by `internal/api`'s
`TestTheRouteLedgerMatchesTheConformanceCorpus`.

## Four FROZEN rows are never compared (`oracle_only`)

🔴 **Some recorded behaviour was CPython or `http.server` ARTIFACT, not designed contract**,
and the corpus has to be able to say which. A row marked `oracle_only` holds a frozen golden
of the oracle's own shape; with the oracle retired it is **skipped on every run — by id, with
its reason, counted in the summary**. It is kept as the RECORD of what the reference server
said, not deleted. `cases.py` refuses a mark with no reason, and refuses a reason with no mark;
`record` refuses to record one. No new row may carry it: a new golden is recorded from the Go
server, so it cannot differ from it.

⚠ **IT WAS THE LAST RESORT AND NOT THE FIRST.** A response differing in ONE FIELD
belongs in `wire.NORMALIZATIONS`, which keeps every other byte pinned.

| row | the artifact | where the contract half is covered |
|---|---|---|
| `raw-malformed-request-line` | HTTP/0.9: `parse_request` never established a version, so `send_response_only` suppresses the status line and every header | nowhere else — the property is "it does not crash", and the Go server's framed 400 satisfies it |
| `raw-malformed-absolute-target` | the request line never reaches a handler in a server whose framework parses it first; Go's `net/http` answers its own 400 in `readRequest` | **nowhere** — the answer comes from the framework's parser before any server code runs, so there is nothing to test; the security property holds because a framed 400 names no scope |
| `post-bullets-not-json` | the body quotes CPython's `json` diagnostic (`Expecting property name enclosed in double quotes: line 1 column 2 (char 1)`) | `write.TestDecodeBulletBodyRefusesRatherThanCrashing` and `api.TestAMalformedBodyIsAnsweredAndNotDropped` pin the 400, the `X-Store-Status`, the message prefix, and that the connection survives |
| `post-bullets-deeply-nested-json` | the same, plus a defect (`RecursionError` out of `json.loads`) that a parser returning an error instead of unwinding the stack cannot reproduce | the same two Go tests |

Both raw rows were ALREADY excluded from the uniform-401 relation for the first row's
reason ("it reveals nothing about the store, so this is recorded rather than called a
defect"); the second carries the same reasoning. When a member of a relation is
skipped the runner says so on its own line and names how many members are left, and a
relation left with NO members is a **failure** rather than a pass.

## The journals: the arc and code-sources rows

🔴 **THE ARC ROWS NEED A SEEDED JOURNAL, AND `run_go.sh` PASSES ONE.** The routes answer
`registrations-unconfigured` unless the server is started with `-arc-journal`, so `build-store`
writes the world's `arc_journal.records` to a file BESIDE the token file — outside the store
tree, because the Go server refuses to start with a journal inside it — and prints
`arc-journal=<path>`; `run_go.sh` hands that to the server for both `run` and `record`.
The `sources-*` rows follow the same arrangement with one difference: `build-store` prints
`source-journal=<path>`, and `run_go.sh` hands it over as the ENVIRONMENT variable
`CAIRN_SOURCE_JOURNAL`, because the pod has no flag for it by decision. Each seeded record's
`revision` is computed by `write_source_journal` rather than written into `world.json` (a 64-hex
run is a credential-shaped literal there). ⚠ Two different checks, neither of which is the
other: `internal/codesrc`'s `TestTheRevisionIsALiteralDigest` pins Go's `Revision` against a
LITERAL digest; the cross-check that the Python spelling here equals Go's is the
`sources-authorized` golden, which would read `sources-undeclared` if the fold skipped a seeded
line for a wrong revision. The corpus boots ONE server with ONE journal, so the unconfigured 200
and the unreadable-journal 503 are NOT rows: their witnesses are the literal-body tests in
`internal/api/sources_test.go`. The `whoami-*` rows need no journal at all, and they can send
only NON-federated callers: the corpus boots on a token file with no OIDC verifier, so every row
answers `not-federated`. The three federated bodies (`mapped`, `groups-unmapped`, `no-groups`)
are NOT rows; their witnesses are the literal-body tests in `internal/api/whoami_test.go`.
The seed holds an EARLIER and a LATER registration of one arc, so the latest-wins fold is on the
wire, and an arc homed in `alpha-notes` that DECLARES `beta-notes`, so `arcs-hidden-home`
(narrow-reader, which cannot read alpha) pins the home-scope visibility rule beside
`arcs-declared-elsewhere` (wide-reader), its positive control. The `PUT arc` rows run in the
write phase; `put-arc-unchanged` pins that an identical retry appends nothing. The pair `put-arc`
is keyed on the HOME scope because `validate_corpus` requires a pair's scope in the TARGET; the
declared-scope refusal (`put-arc-refused-declared`) is a standalone row, and its byte-identity
with an absent declared scope is pinned in `internal/api/arcs_test.go` instead.

**The orphan check is a `?check=1` MODE of the `arcs` head, not a new head**, so no route ledger
moved; its four `arcs-check-*` rows have their own `arcs-check` refused-equals-absent pair. ⚠ The
seeded journal holds no orphan, so every row here answers `arcs-check-clean`: the corpus pins the
served SHAPE and the authorisation relation, and the findings (exit 9) are witnessed by
`internal/report/arcscheck_test.go` and `tests/arcs/e2e.sh`.

---

📄 **Everything below this line is the RECORD of the oracle era** — how the corpus was built,
what it found, the rounds that hardened it — kept because several guards exist only because a
plausible theory was measured wrong. Where it says `generate`, `the oracle`, `mutate.py` or
"both implementations", it describes the state before `ec1b756`'s successor retired the
oracle; the binding rules are the sections above.

## Three cases send literal request bytes

`raw_request` rows write the request line themselves over a socket and read the
response to EOF. Three reasons a row needs it, and each is a real case:

- a request line an HTTP client cannot express (`GET http://[ HTTP/1.1`, and
  `GET\r\n\r\n`);
- a response with **no status line and no headers** — the server really does
  answer HTTP/0.9 when `parse_request` never established a version, so the
  `unauthorized` body arrives with no framing at all. Recorded as its own shape;
  deliberately **not** a member of the uniform-401 set, because it is
  distinguishable from a bad token on the wire (it reveals nothing about the
  store, so this is recorded rather than called a defect);
- 🔴 **a body whose length was not dictated by `Content-Length`.**
  `raw-recall-read-to-eof` asks for `Connection: close` and reads to EOF, which
  is the only way this suite can observe a mis-framed report. Through
  `http.client` the header decides how many bytes are read, so comparing the two
  asks the client whether it agrees with itself — measured vacuous for 95 of 97
  cases before this row existed.

A raw line may need the run's own credential, which is minted per run:
`{{<name>}}` is substituted with that principal's token. The braces are not
cosmetic — `tests/leakscan.py` refused the first spelling of that placeholder
(`__PRINCIPAL_wide-reader__`: 25 characters of the credential charset after the
word `Bearer`), which is the gate working rather than a false positive.

## Reads before writes

A row's `phase` is `write` if the case **may change the store**, and `read`
otherwise. `cases.py` refuses a `read` row placed after the first `write` row,
because a successful write moves entry mtimes and every report body carries
`entry-files=N` and `newest=<mtime>`. Within the write phase the order is the
list's order, and each write case targets an entry no other write case changes.

## Every normalization is declared, per field, with its reason

Run `suite.py normalizations` for the authoritative table; there is deliberately
no "ignore headers" switch. Two properties keep the set honest:

- **A declared normalization that matches nothing is an error.** A row that keeps
  a normalization it no longer needs stops comparing that field, invisibly.
- **What is *not* normalized is written down too** (`wire.NOT_NORMALIZED`), so a
  reader can tell "measured deterministic" from "nobody looked".

The short version:

| field | treatment | why |
|---|---|---|
| `Date` | dropped, every case | required by HTTP/1.1, and it is the moment of the response |
| `Content-Length` on `/snapshot` | dropped | the length of a gzip stream is a property of the compressor build; a Go implementation must be free to differ |
| `Content-Length` on a **report** (`recall`/`search`, GET and HEAD) | dropped | 🔴 the value counts the bytes the server sent, and a report body names the machine and the store path — both variable in **length**, not merely in value. See the determinism note below: two runs on one host agree, so this was invisible until a second host label was measured. What replaces it: the body stays pinned line by line (no fact about the report's *content* is lost, only the redundant restatement of its length); `raw-recall-read-to-eof` measures a report's length independently of the header; and `head-matches-get` pins that a HEAD reports its GET's length. Kept verbatim on every other case |
| `ETag` on the append | masked after its SHAPE is checked | the revision hashes content that embeds the server's UTC date. Every other ETag hashes bytes the request sent or an untouched fixture file, and is pinned literally |
| `  store: <path>` | replaced | a temporary directory here, `/data` in the pod |
| `  host: <identity>` and the `scope-absent` sentence | replaced | the report names the machine on purpose; the value differs per host and embeds a prefix of `/etc/machine-id`, which must not be committed to a public repo |
| the appended bullet's leading `- YYYY-MM-DD: ` | replaced | stamped from the server's UTC clock. Only the leading date — the `[cairn: actor/session]` trailer stays pinned |

The snapshot is compared as its **extracted tree** — member paths, contents,
modes, and mtimes to sub-second precision, in archive order — plus `mtime_order`,
the member names sorted newest-first, which is the ordering the reader derives.
The raw archive bytes are not a golden: the gzip member header carries the
compression time.

## Three properties are RELATIONSHIPS between responses

A per-response golden cannot see any of them. Each case has its own file, and each
would keep passing if one of them grew a distinguishing header, because whoever
regenerated the goldens would have recorded the divergence.

- **A refused scope answers exactly what a never-existed scope answers**, for the
  same caller, in the same run — on `recall`, `search`, `snapshot`, `POST
  .../bullets` and `PUT`. The single licence is the scope NAME, which a report
  echoes; every other byte and every header must match.
- **The uniform 401**: a bad token, no token, a missing client IP, a duplicated
  one, a non-API path (even with a valid credential), an unhandled verb and an
  unparseable request target are byte-identical.
- **A HEAD reports the `Content-Length` its GET would have sent.** Neither value
  can live in a golden (see the table above), so the claim is made between the two
  answers in one run. The mutation it exists for is the naive one: no body, so
  report no length.

`generate` checks all three and **refuses to record** a corpus that violates any
of them — otherwise the first divergence would be baked in and the suite would
then defend it.

### 🔴 …AND A RELATION WITH NO NON-5xx MEMBER IS A FAILURE, NOT A PASS

A between-responses claim is satisfied by two answers that are identically WRONG. That
is not a defect in the claim — "these two are the same" really is what it asserts — but
it is how one gets BELIEVED: measured at P1a, `refused-equals-absent` and
`head-matches-get` both reported PASS for the two report routes while **all four members
answered `501 not-implemented`**, because a not-implemented answer is beautifully
uniform.

P1a's remedy was a caveat printed on the line. That annotates a PASS; it does not
withhold one, so a reader still had a green verdict arguing with a prose footnote.
`refused-equals-absent` and `head-matches-get` now **refuse to vouch** for a member set
in which nothing answered below 500 — `suite._any_real_answer` is the predicate, and both
relations consult it before comparing anything:

- **one** real answer is enough — the relation's job is comparing them, not grading them;
- the floor is **500 and not 400**, because a 4xx refusal IS an answer and the uniformity
  of those refusals is part of the contract. Only a 5xx says the server did not answer
  the question, and every 5xx here is uniform *by design* (it names no scope), which is
  exactly why two of them compare equal for free;
- the caveat stays, for the case it really covers: two members can fail their goldens
  while still being real 200s whose SAMENESS is a genuine measurement.

Watched to work rather than reasoned about, in both tiers:

| control | result |
|---|---|
| a Go build whose report routes answer 500, replayed through `run_go.sh` | `FAIL relation refused-equals-absent recall / search` and `FAIL relation head-matches-get recall / search` — while `snapshot`, `append` and `replace` still PASS, so the guard is not blanket-failing |
| `TestARelationCannotBeSatisfiedByTwoSERVERERRORS` | every pair fails at 500, 501 and 503; 200, 404 and 428 all pass; a MIXED 503/200 pair is still COMPARED and fails on the comparison, not on this guard |

The head-pair control feeds **matching** lengths on purpose: the old claim is satisfied
and the relation must refuse anyway. Mismatched lengths would go red for the other
reason and prove nothing about this guard.

## Determinism is proven, on the dimensions that move

(Oracle-era record: this measured the generator, which no longer exists. What survives is
the host-label finding, whose fix lives in the normalizations every replay still applies.)

`generate` was run twice against a freshly-built world and the 98 goldens were
byte-identical, to each other and to what is committed. That check is permanent
(`TestTheGoldensAreGenerated`) — but on its own it is **structurally blind to
anything that depends on the machine**, because both runs share one.

So the dimensions were measured at a second point as well:

| dimension | second point | result |
|---|---|---|
| wall clock | the two runs, seconds apart | identical; the date normalization is separately measured against two different dates in `TestNormalizations` |
| host identity | `CAIRN_HOST` set to a longer label | **found a real defect** — 21 goldens moved, because `Content-Length` counts the un-normalized body. Fixed, re-measured identical, and pinned by `test_a_different_host_label_produces_the_same_goldens` |
| store path | `TMPDIR` set to a much longer directory | identical (same mechanism as the host label, same fix) |

## What this suite CANNOT see

Named rather than omitted, because a green run is a claim about the cases it
encodes:

- **A route added after the fixtures were recorded.** This is the structural
  blind spot of anything that replays a recorded list. It is **closed** by the route
  ledger: `cases.declared_routes` reads `cairn-server -routes` out of the built binary
  and `validate_corpus` fails when the declared set grows *or* shrinks against what the
  list addresses; `api.DeclaredRoutes()` is also checked against `requests.json` in
  process, against the wiring at construction, and against its own spelling by
  `checks.go-server-declares-its-routes`. (Until the oracle was retired the suite read
  `server/server.py`'s dispatch tables by AST instead, and the Go side's ledger existed
  because that reader could not see a compiled program.) Still blind to a route
  dispatched from anywhere other than the two tables `DeclaredRoutes` is built from.
- **The CONTRACT of any row whose golden was recorded from the Go server.** A golden
  stamped `recorded_from: cmd/cairn-server` was never compared against a second
  implementation. The corpus can tell you the Go server still answers what was
  recorded; it cannot tell you that answer is right. That is the Go tests' job, with
  literal expectations — and the reviewer's, when the golden is recorded.
- **Three arc-registry states, by construction of this world.** The `registrations-unconfigured`
  off state (every Go run here HAS a journal), an `inferred` arc (the world's bullets carry no
  write trailer, and the write phase that appends one runs after every read), and a DAMAGED
  journal (a torn tail or an unreadable record). Each is pinned by Go tests with literal bodies
  instead: `internal/report/arcs_test.go`, `internal/api/arcs_test.go`, `internal/arcs/arcs_test.go`.
  Concurrency on the journal is likewise invisible to a one-request-at-a-time runner and is
  measured by `TestConcurrentRegistrationsOfOneArcLoseNothing`.
- 🔴 **MOST OF WHAT THE REPORT RENDERER DOES.** The corpus sends the bodies
  `requests.json` declares, and none of them carries an openness marker, a
  near-miss marker, a `tasks:` key, a duplicate heading, a fenced region, a scope
  over the 100-line index page, an ambiguous ref, a bare entry, a
  present-but-EMPTY section, an entry with no `## What it is`, an honoured
  `sensitivity:`, an EXACT mtime tie, a name-only search hit, a sub-threshold near
  miss, a fuzzy/prefix/substring match, a joined compound term, a `--max-hits`
  truncation, a malformed entry BESIDE readable ones, a `search-unreadable`
  scope, or an EMPTY allowlist. Every one is a branch, and **measured**: with only
  the corpus-driven tests, 13 of 40 mutations to the Go renderer SURVIVED.
  `internal/report/testdata/reader_fixtures.json` is where that is covered — the
  oracle's own rendered bytes over such cases, recorded before the oracle was retired
  and FROZEN with it, exactly like this corpus. It is a sibling instrument, not part of
  this corpus: it compares one function's output and knows nothing about HTTP.
- **Concurrency.** Every case is one request at a time, in a declared order. The
  commutativity and idempotency of two writers appending to one entry, the entry
  lock, the audit lock, and the listen backlog are all invisible here;
  `tests/test_subsystem_store_api.py` is where they are tested.
- **Cache staleness.** The client's local cache, `cairn sync`, and the reader's
  behaviour against an extracted snapshot are the client's contract, not the
  server's.
- **Anything requiring a real datastore.** The world is a filesystem store built
  from a declaration. The control plane's Postgres, its authz cache, its epochs
  and its grant log do not exist yet and are not modelled.
- **The rate limiter and the lockout.** They are configured OUT of the way (see
  above) precisely so the rest of the corpus is reachable. What the suite does
  assert is that the lockout did not trip *during* the run — that is the canary.
- **The audit log.** One line per `/api/*` request on the server's stdout. It is a
  real contract and it is not an HTTP surface, so a suite that speaks HTTP cannot
  reach it for a server it did not start.
- **Connection REUSE, and everything that depends on it.** Every case opens its
  own connection and closes it. The body-draining that stops an unread entity
  body being parsed as the next request, the `Connection: close`-on-every-non-200
  rule's *effect*, and request smuggling generally need a second request on one
  socket, which this corpus never sends. The `Connection` header itself is
  recorded and pinned; what it causes is not.
- **Chunked transfer encoding, and every other framing this server refuses.** The
  runner always sends `Content-Length`.
- **Header order.** Recorded sorted. `_respond` emits a fixed order, RFC 9110
  gives it no meaning, and pinning it would fail a correct implementation.
- **The raw snapshot bytes**, for the reason above.
- 🔴 **EVERY USTAR HEADER FIELD A PAX EXTENDED RECORD OVERRIDES.** The snapshot is
  compared as its **extracted tree**, and every POSIX reader prefers an extended
  record over the ustar field it shadows — so the comparison normalises the header
  away before it happens. Measured as four real divergences against CPython's own
  writer, all invisible here and to every reader: the ustar `mtime` field is
  `round(val)` there (half-to-**even**) and was `int64()` truncation in the Go
  writer, which differs at `.75` always and at `.5` on an odd second; the extended
  records are emitted in dict-insertion order (`path` before `mtime`) and were
  emitted `mtime`-first; a **non-ASCII member name** gets a `path` record at any
  length there (the ASCII test runs before the length test) and got one only above
  100 bytes; and the header **checksum** moves with the first of those. 193 bytes
  across 7 header blocks, behind a green extracted-tree comparison.
  **Byte-diff the two archives when you touch `internal/snapshot/paxtar.go`** —
  after the fix they are byte-identical over a member list carrying all four
  classes. `tests/dualrun/README.md` records why the byte-identity gate is scoped
  to the *uncompressed* tar (gzip identity is unattainable, measured) and names
  the member list that writer was proved byte-identical over.
- **A `seeded=` value that is not printable ASCII.** `world.json` declares an ASCII
  seed stamp, so no case reaches the three accidents a non-ASCII one produced on the
  oracle — one of which **truncated the response after the status line**. Fixed in
  the oracle and matched in Go; covered by
  `TestSnapshotStamp::test_a_stamp_that_cannot_GO_IN_A_HEADER_is_UNREADABLE` and by
  `snapshot.TestFreshnessNamesEveryFailureState` instead. Regenerating all 98
  goldens after that fix moved **none** of them, which is the same statement from the
  other side.
- **TLS, the gateway, and anything a proxy does.** The suite talks plain HTTP to a
  loopback socket.
- **SIGHUP token reload, startup refusals, and every exit-code path.** Those are
  process behaviour, not request/response behaviour.
- **A REQUEST BODY THAT IS NOT VALID UTF-8, AND AN ESCAPED NON-BMP CHARACTER.** Both
  measured as real divergences against a Go port while all four CI jobs were green, so
  this entry is evidence rather than caution. The runner builds every body from
  `requests.json`, and no row carries either shape:
  - a body with a byte that is not valid UTF-8 — the oracle refuses it with a 400
    (`body.decode("utf-8")` is strict and runs BEFORE `json.loads`), while a decoder
    that replaces the byte answers `200 appended` and writes a permanent U+FFFD into a
    curated entry;
  - a `\uD83D\uDE00`-style surrogate PAIR — which is what `cairn append` puts on the
    wire for any astral character, because `json.dumps` defaults to
    `ensure_ascii=True`. A guard that cannot tell a pair from a lone surrogate 400s
    every emoji the shipped client sends.
  Both now have Go-side regression coverage with a red-at-baseline matrix. 🔴 THE
  LESSON GENERALISES: the corpus pins the bytes it was told to send, so a decoding
  difference between two implementations is exactly the class it is blind to. A port's
  own tests own that half.
- **A hostname shorter than four characters**, for the leak guard: a
  three-character host name is a substring of ordinary English, so the short case
  is left uncovered rather than wrongly covered.
- 🔴 **AN ENVIRONMENT VARIABLE THAT IS PRESENT BUT EMPTY**, which is the AUTHORISED
  exception below. Two independent reasons, so closing one would not help: no key in
  `requests.json` carries an environment at all — the corpus describes REQUESTS and the
  rule decides STARTUP — and the three variables it is about never reach the server as
  variables anyway, because `oracle.py` passes `--store`, `--host` and `--port` as FLAGS,
  which override the defaults under test. `ORACLE_ENV`'s three entries are all non-empty.
  So a green corpus is not evidence about that rule and never will be unless somebody
  adds such a case. Its guards are named in the section below, one per implementation.

## 🔴 An AUTHORISED exception to "do not change the oracle" — a present-but-empty value is ABSENT

**Decision (operator, this session, on PR #69): `env_aliases.value` treats a variable
that is PRESENT BUT EMPTY as ABSENT, in the oracle as well as in the client.** The
standing P1 rule is that the oracle is the golden source and is never edited to make the
port agree; the standing exception is a defect a contract cannot contain, granted by the
operator, per site, in writing. The precedent is `seeded=UNREADABLE` on both servers —
authorised "because a contract cannot include 'sometimes truncate the response
mid-stream'"; `tests/parity/README.md` records the second, `cmd_validate`'s negative
count. **Here: a contract cannot include "the same blank value means two different
things in two implementations of one server".**

**It NARROWS the oracle toward what Go already did.** Every Go call site tested `!= ""`
before this PR existed (`envOr`, `envInt`, `netid.LimiterSettings`, `authz.LoadTokens`),
and so did the Python client's `load_config`. The oracle's `main()` was the outlier:

| a blank `CAIRN_PORT` / `CAIRN_STORE_ROOT` | oracle, before | Go, before and after | oracle, now |
|---|---|---|---|
| `--store` | `""` — serves a store root nothing named | falls through to the deprecated name, else `/data` | same as Go |
| `--port` | `ValueError: invalid literal for int() with base 10: ''` | falls through, else 8102 | same as Go |

So it removes a divergence rather than creating one, which is why "authorise and declare"
was chosen over reverting it on the oracle.

⚠ **THE EXCEPTION IS THAT RULE AND NOTHING ELSE.** It does not license editing the oracle
anywhere else, and both spellings of the resolver carry the same statement in a comment.

🔴 **"BLANK" MEANS WHITESPACE-ONLY TOO, AND THAT IS A WIDENING OF THIS EXCEPTION RATHER
THAN A RESTATEMENT OF IT — DECLARED HERE FOR THE SAME REASON THE ORIGINAL WAS.** The rule
first shipped with blankness spelled INLINE at each of two sites, and the two disagreed:
`deprecations` tested `.strip()`, the resolver returned the OLD name's value raw. So
`SUBSYSTEM_STORE_ROOT="  "` resolved to `"  "` — a pod would have taken a whitespace store
root — *and* warned about nothing, contradicting this file's own "a blank value changes no
resolution". Both implementations had the identical defect, so `tests/parity/` compared
them equal and could not see it. It is closed by one named predicate per language
(`blank` / `_blank`) read by both halves, and the half that MOVED is resolution:

| a whitespace-only `SUBSYSTEM_STORE_ROOT` | oracle at `f74657d` | oracle+Go, before | oracle+Go, now |
|---|---|---|---|
| `--store` | `"  "` | `"  "` | falls through to `/data` |
| a deprecation warning | n/a | none | none |

🔴 **THE TABLE IS ONE WORKED EXAMPLE, NOT THE SCOPE — SIZE THE BLAST RADIUS FROM THE
PREDICATE, NOT FROM THE ROW.** `blank`/`_blank` is read by `ValueFrom`/`value`, which is
the single path every alias lookup goes through, so the widening governs **all 11 pairs in
the ledger** — `CAIRN_CONFIG`, `CAIRN_FAILURE_WINDOW_S`, `CAIRN_LISTEN_HOST`,
`CAIRN_LOCKOUT_S`, `CAIRN_MAX_FAILURES`, `CAIRN_PORT`, `CAIRN_STORE_ROOT`, `CAIRN_TOKEN`,
`CAIRN_TOKEN_FILE`, `CAIRN_TRUSTED_PROXIES`, `CAIRN_URL` — across both clients and both
servers, in the environment and in a config file alike. `SUBSYSTEM_STORE_ROOT` → `--store`
is written out because it is the row with a store-relocating consequence; a reader who
took it for the boundary would under-count the change by ten variables.

🔴 **AND "ALL 11 PAIRS IN THE LEDGER" IS ITSELF AN UNDER-COUNT, WHICH IS THE SAME MISTAKE
ONE LEVEL UP — SIZE IT FROM THE PREDICATE AGAIN.** `blank`/`_blank` is read by
`ValueFrom`/`value` for **every name passed to them**, and a name with no alias is not a
special case there: it is the `news[newName] == ""` branch, which returns `""`. So the
widening governs every variable read through `envalias` **whether or not it is a renamed
pair**. Six such names exist in this tree, all on the Go side —
`CAIRN_ROUTES` (`internal/client/instances.go`) and `cmd/cairn-ui`'s `CAIRN_UI_HOST`,
`CAIRN_UI_PORT`, `CAIRN_UI_SESSION_FILE`, `CAIRN_UI_SESSION_TTL` and
`CAIRN_UI_CONTROL_JOURNAL`. The Python spelling has none: `cairn` and
`lib/cairn_instances.py` pass `env_aliases.value` only ledger names, and read
`CAIRN_ROUTES` off the map directly.

⚠ **THE OTHER FIVE WERE MEASURED RATHER THAN REASONED ABOUT, AND THEY DO NOT ALL MOVE THE
SAME WAY.** Same two binaries, same world, each name set to whitespace with no flag:

| name | `1659663` | `68cf955` | moved? |
|---|---|---|---|
| `CAIRN_UI_PORT` | serves on `0.0.0.0:8103` | serves on `0.0.0.0:8103` | no |
| `CAIRN_UI_SESSION_TTL` | serves | serves | no (`ParseDuration` refused it either way) |
| `CAIRN_ROUTES` | `.strip()`ed at its call site | same | no |
| `CAIRN_UI_HOST` | **exit 1**, `listen tcp: lookup    : no such host` | serves on `0.0.0.0` | loud → silent default |
| `CAIRN_UI_SESSION_FILE` | **serves**, having created a session table named `"  "` in the process's CWD | takes `/var/lib/cairn-ui/sessions` | silent → the documented default |

🔴 **`CAIRN_UI_SESSION_FILE` IS THE ROW THAT CONTRADICTS THE OBVIOUS SUMMARY, WHICH IS WHY
IT IS HERE.** A draft of this paragraph said both changed rows went from "a loud failure"
to "a silent default"; measured, that one went the other way — a live credential table
silently written to a two-space filename beside whatever directory the pod was started
from, now a named path a deployment must mount. The widening is an improvement there, a
regression at `CAIRN_UI_HOST`, and neither is the reason this paragraph exists.

🔴 **THE SIXTH IS WHY THIS PARAGRAPH EXISTS, AND IT SHIPPED AS A DEFECT.**
`CAIRN_UI_CONTROL_JOURNAL` decides **which authority** `cairn-ui` serves from. Read as
unset, the surface falls back to the token-file projection, which confers `admin` on
nobody — every scope page 404s and no share can be recorded, while `/healthz` answers 200.
Measured on two binaries, one world, `CAIRN_UI_CONTROL_JOURNAL='   '` and no flag:
`1659663` exited **78** naming the journal, `68cf955` **served**. It arrived in a MERGE —
the branch that routed `envOr` through `envalias` had no `-control-journal`, the branch
that added `-control-journal` had no `envalias` — so no test on either side could see it.
`cmd/cairn-ui`'s `controlJournalDefault` now reads that one name RAW and refuses a value
that reduces to nothing, which is the ruling `cmd/cairn-server`'s `controlJournalPath`
already made for the pod's own `CAIRN_CONTROL_JOURNAL`. ⚠ **The other five are left
resolving through `envalias`**: a whitespace listen address or session path is a louder,
smaller failure than a silently-swapped authority, and widening the refusal to all of them
is a decision this change did not make.

⚠ **AND THE CHANGE CLOSES A REAL CROSS-LANGUAGE DIVERGENCE, WHICH IS AN ARGUMENT FOR IT
THAT NOTHING ELSE HERE STATES.** With `SUBSYSTEM_STORE_URL="   "` exported and no
`CAIRN_*` set, measured on both clients built from `e878f4c`:

| | at `e878f4c` | at HEAD |
|---|---|---|
| Python client | uncaught `ValueError: unknown url type: '/api/v1/snapshot'`, traceback, **exit 1** | `config incomplete: CAIRN_URL not set …`, exit 3 |
| Go client | `store-unreachable, no cache —     unreachable: unsupported protocol scheme ""`, **exit 3** | byte-identical to the oracle, exit 3 |

Both took the whitespace URL — the shared defect — but the *failure* differed in stdout,
stderr AND the exit code, which is exactly what `tests/parity/` compares. It did not see
it because no case exports a whitespace-only deprecated name; the blind set in
`tests/parity/README.md` is where that belongs.

⚠ **ONE THING THIS IS NOT.** A round-2 note described the divergence as the Go client
`TrimSpace`ing config-FILE values where the oracle returned them raw. Measured, that is
false: `internal/client/transport.go` and `cairn` both `strip`/`TrimSpace` a file value at
parse time, and both base clients answer a whitespace-only file key byte-identically. The
file path never diverged; the environment path did.

The alternative — warn on any non-empty old value, whitespace included — was rejected
because it keeps a resolved value no operator can have meant. **The cost is the same one
the section below already records, one step wider:** a manifest that sets a store root to
whitespace now relocates writes quietly rather than serving a nonsense path.

🔴 **WATCHED RED, AND HERE IS THE METHOD RATHER THAN A BARE SHA, BECAUSE THE SHA THIS
SENTENCE USED TO NAME DOES NOT EXIST.** It read "watched RED at `78679b9`", which was a
local WIP commit made to preserve work across a session limit and discarded by a later
soft reset — `git for-each-ref --contains 78679b9` returns nothing, so it is unreachable
in this clone and will never exist in any other. Every matrix anchored to it was
uncheckable.

The base is **`e878f4c`** — *"Declare the present-but-empty rule as an AUTHORISED P1
exception, and pin it on both sides"* — the last commit before the one predicate landed.
The pre-change resolvers are its `lib/env_aliases.py` and `internal/envalias/envalias.go`.
Re-measured rather than re-spelled, by replaying **today's** test files against that tree
(`git archive e878f4c` into a scratch dir, copy in `tests/test_env_aliases.py` and
`internal/envalias/envalias_test.go`, run both):

| | at `e878f4c` | at HEAD |
|---|---|---|
| `tests/test_env_aliases.py` | **2 failed**, 35 passed — `test_a_blank_old_name_resolves_as_ABSENT[  ]` and `[\t]` | 37 passed |
| `go test ./internal/envalias/ -run TestABlankOldName` | **FAIL** — `Value` returned `"  "` / `"\t"`, and `OSValueOr` returned them instead of the fallback | ok |

The `""` row is green at both ends throughout, as the control that the predicate was not
simply inverted. ⚠ What is being replayed is the CURRENT test against the OLD resolver;
the test files at `e878f4c` do not carry the whitespace rows, so "run the suite at
`e878f4c`" would be a different and weaker claim. Same shape as
`internal/client/envalias_test.go`'s baseline note, and for the same reason.

🔴 **THE COST, WHICH IS REAL AND WAS TAKEN DELIBERATELY.** A blank store root now resolves
to a default instead of failing, so a manifest bug that BLANKS it relocates writes quietly
rather than loudly. That is the trade: the old oracle's `""` and `ValueError` were at
least loud on the pod's own startup line. Measured while proving the guards below can go
red — with the rule removed on the Go side the server came up and printed `store=` with an
empty value rather than refusing, so an empty store root is not loud on either
implementation today. Nothing in either program treats "blank" as an operator error.

⚠ **AND ONE INTERACTION THAT USED TO BE HERE IS GONE, WHICH IS WORTH MORE THAN THE
INTERACTION WAS.** This paragraph read: both pod images bake the deprecated spelling on
purpose, so in a container `CAIRN_STORE_ROOT=""` falls through not to the code default but
to the image's `SUBSYSTEM_STORE_ROOT=/data`. **Neither image sets any store variable any
more** (`README.md`, § *The environment variables are now `CAIRN_*`*; `flake.nix`'s
`serverEnv`; `server/Dockerfile`'s `ENV`), so a blank resolves to the code default in a
container exactly as it does anywhere else — and the values are the same `/data` and `8102`
the image used to state, pinned against both implementations by
`tests/test_flake_image_matches_dockerfile.py`. One fewer place where the rule means
something different depending on where the process runs.

🔴 **THE CORPUS IS BLIND TO THIS, AND THAT IS MEASURED RATHER THAN ASSUMED** — see the
last bullet of *What this suite CANNOT see*: no `requests.json` key carries an
environment, and `oracle.py` passes `--store`/`--host`/`--port` as flags, which override
the very defaults the rule decides. **A green corpus is not evidence about this rule.**

🔴 **WHAT COVERS IT, ON BOTH SIDES, BECAUSE THE CORPUS CANNOT.** Both servers print
`listening on <host>:<port> store=<root> …`, so both guards read the RESOLVED values out
of a running process rather than out of the resolver — a unit test on `value_or` stays
green while `main()` stops calling it, which is the seam nobody owns. Each boots its
server with the three current names present-but-EMPTY and the deprecated spellings
carrying the real values, and passes no `--store`/`--host`/`--port` flag, since a flag
would override the thing under test.

| arm | guard | label | watched RED at |
|---|---|---|---|
| oracle | `tests/test_env_aliases.py::TestABlankOLDNameOnTheORACLE` | **regression coverage** — the only arm here that attributes | the real pre-change tree, `git show f74657d:server/server.py`, one half at a time and with the base-era `SUBSYSTEM_STORE_TRUSTED_PROXIES` supplied so nothing dies for a neighbour's reason: blank `SUBSYSTEM_STORE_ROOT` → base prints `store=` empty against the expected `store=/data`; blank `SUBSYSTEM_STORE_PORT` → `ValueError: invalid literal for int() with base 10: ''` while the parser is being BUILT, which a `--port` flag does not rescue |
| oracle | `tests/test_env_aliases.py::TestABlankValueIsTreatedAsAbsentByTheORACLE` | **INVARIANT GUARD** — relabelled; see below | — |
| Go | `cmd/cairn-server::TestABlankEnvironmentValueIsTreatedAsABSENT` | **INVARIANT GUARD** — Go never had the other behaviour, so it is not evidence that anything was fixed | `envOr` made to prefer a present-empty value → `listening on :<port> store=` ; `envInt` likewise → `CAIRN_PORT must be a number, got ""`. Two separate mutants, each killed by this guard's own message |

🔴 **THE SECOND ROW WAS CLAIMED AS REGRESSION COVERAGE AND WAS NOT, AND THE CORRECTION IS
WORTH MORE THAN THE ROW.** It blanks the CURRENT names and supplies the deprecated ones —
but at `f74657d` the oracle has no `CAIRN_*` handling at all, so blanking `CAIRN_STORE_ROOT`
there exercises nothing. Measured against the real base tree with the base-era trusted-proxy
spelling supplied, it prints **exactly the string it asserts** — green. Its red appeared only
because the fixture named `CAIRN_TRUSTED_PROXIES`, which base does not know, so the base
oracle refused with `no trusted proxies` **before `main()` ever evaluated a store root or a
port** — a mutant dying for the wrong reason, under a message that said "a present-but-empty
value was NOT treated as absent". The earlier "RED ON THE PRE-CHANGE ORACLE" claim was
measured against MUTANTS of HEAD, not against `f74657d`, and the two are not the same claim.
The row stays, relabelled, because it still pins the deprecation window's own behaviour and
because it is the control that stops a `/data`-hardcoding mutant surviving the first row.

Every fixture value is one no constant under test can equal — a temporary directory
against `/data`, a kernel-assigned port asserted unequal to 8102, `127.0.0.1` against a
`0.0.0.0` default — and each arm runs a SECOND world and asserts the printed values MOVE.
A fixture whose only possible output is the default's own value cannot see a mutant that
hardcodes the default, and would survive a fully green suite.

## Validating the instrument

A reassuring zero is indistinguishable from a harness wired to nothing.

**Now:** the `go` CI job runs `run_go.sh` twice — over the committed goldens, where the PASS
floor is the positive control, and over a copy with ONE Go-recorded golden's status changed,
where exactly that case must FAIL (the negative control: the comparator can go red against the
real server). `tests/test_conformance_suite.py` proves the frozen-corpus check refuses an
edited, deleted and added golden, and that `record` refuses to overwrite one.

**Until the oracle was retired** (the record below), the controls were these:

- **Negative control** — `mutate.py` copies `server/server.py`, applies one
  realistic mutation, and the suite must go red. Covered in
  `TestTheSuiteGoesRedOnARealMutation`: a status code moved, a header dropped,
  the snapshot's mtimes truncated to whole seconds, its members reordered, a bad
  query parameter silently defaulting. `TestTheRelationsCannotBeRegeneratedAway`
  covers the three mutations a fresh set of goldens would otherwise absorb: a
  refused scope that leaks the scope revision, a 401 that says why, and a HEAD
  that reports a length of zero.
- **Positive control** — `mutate.unmutated_server` performs the same copy with no
  edit and must pass, so a red is the mutation and not the harness. And a
  mutation pattern that matches nothing is an **error**, not a survived mutant.
- **The counts are reported, never inferred.** The runner's summary line names
  `requests=`, `assertions=` and `failures=`, and every case gets its own
  `PASS`/`FAIL` line to be counted. `0 failures` over 0 requests is the failure
  mode being guarded against.

## The mutation battery over P1 — 56 mutants, 52 killed, 4 labelled equivalent

Moved out of `AGENTS.md`, which every session pays for before it has been told
anything: this is a record of rounds, not decision input before acting, and a
survivor's authority is the label beside the code it labels. The four survivors are
labelled EQUIVALENT at the code, with the reasoning, because three of them corrected
a comment that was wrong.

🔴 **THE MUTATION BATTERY: 56 mutants over two targets, 52 KILLED, 4 SURVIVED — and every
survivor is LABELLED EQUIVALENT AT THE CODE, with the reasoning, because three of them
corrected a comment that was wrong.**

**46 over the RENDERER**, in three rounds: round 1 killed 24 of 40 and its 13 survivors are
what built the fixture above; round 2 killed 40 of 46; round 3 killed 43 of 46 and is clean.
The three correct survivors: `sort.SliceStable` → `sort.Slice` (the comparator is a total
order); `1e-9*nsec` → `nsec/1e9` (**measured bit-identical at every realistic mtime
magnitude** — the ULP of the sum dwarfs the difference, and the old comment claimed the
hazard was reachable); and disabling `difflib`'s extension loops (**with an empty junk set
the DP has already found the longest contiguous run, so neither loop can advance** — the old
comment said two of the four "can run", which is two more than can).

**10 over `store.ScopeRevision` AND THE WARNING SINK**, the two surfaces P1b added with one
branch of coverage each: 9 killed by the guard's own test, 1 labelled equivalent. That round
also found a defect in the new code — `readGitText` stripped the WHOLE file where the oracle
reads `packed-refs` unstripped, which removed the last line's trailing whitespace and made
the per-field strip unreachable from a fixture whose matching row came last.

## Also relocated from `AGENTS.md`: the rest of P1's measured record

Same reason as the battery above. `CLAUDE.md` imports `AGENTS.md`, so every session in this
repository pays for both before it has been told what the work is, and
`tests/test_agent_instructions_weight.py`'s eviction playbook names this file as P1's
destination. What stayed in `AGENTS.md` is what binds the next edit — the byte-identity
gate's scope, "a green corpus is not a green port", the relation-with-no-real-answer rule,
the route ledger, the pinned Go toolchain, stdlib-only, the two divergences a reader has to
know about, and the open one's closing condition. What is below is the evidence for those,
which is read on demand. Relocated at `752415d`.

### The corpus split, measured at P1a and again at P1b

Measured on the tree at `752415d`: the Go server answers **116 PASS, 0 failing cases, 0
failing relations, 4 rows skipped** as oracle-specific (the four in "Four rows are asserted
against the ORACLE ONLY" above); the oracle answers **0 failures, 0 skipped**. At P1a the
split was **94 PASS and 22 failing cases** — every one of them a `/api/v1/recall/{scope}` or
`/api/v1/search/{scope}` **rendering** case, which is what P1b closed.

The later number is only meaningful beside the earlier one: 94 was a port with no renderer
in it, and 116 is the same corpus against one that has it.

### The renderer's differential fixture — 50 cases over a 122-entry world

`internal/report/testdata/reader_fixtures.json` holds the **oracle's own rendered bytes** for
**50 cases over a 122-entry synthetic world**, generated by `tests/reader_fixtures.py` and
replayed by `internal/report`'s tests.

```bash
python3 tests/reader_fixtures.py generate     # re-record from the oracle's reader
python3 tests/reader_fixtures.py print <case> # read one case's expected bytes
```

It exists because no row of this corpus carries any of the branches enumerated under "MOST
OF WHAT THE REPORT RENDERER DOES" above — and that is measured, not asserted: with only the
corpus-driven tests, **13 of 40** mutations to the Go renderer survived.

Three properties keep it honest, each the same shape as this corpus':

- `tests/test_reader_fixtures.py` **regenerates and diffs**, so a stale fixture is a failure
  rather than a weaker comparison;
- `TestTheFixtureCoversTheSHAPESTheCorpusCannotSend` is a **ledger over the rendered
  output**, keyed on strings only each branch can produce, so the covered set cannot shrink;
- two tables measure the functions no rendered case can reach properly —
  `difflib.SequenceMatcher.ratio()` over **20 pairs** including the autojunk boundary, and
  CPython's `round(x, 3)` over **19 values** including the `.xx5` boundaries.

⚠ The fixture is in `flake.nix`'s `onlyGo` filter for the same reason `requests.json` is —
leave it out and the sandbox tier's `go test` goes red naming it, which is the good
direction and still worth saying.

### Why the two deliberate reader divergences were accepted

`AGENTS.md` names both, because a reader comparing two audit streams has to know they are
there. The reasoning is here.

| where | the difference | why |
|---|---|---|
| `store.ScopeRevision` on a `.git/HEAD` that is not valid UTF-8 | ONE `400` audit line in Go, **two** (`200` then `400`) on the oracle | there the strict decode raises while the response's arguments are being evaluated, after the 200 line is already written. Reproducing a mid-response raise to duplicate a log line is a worse trade than naming it |
| `store.ScopeRevision` resolving a `ref:` | `filepath.Join` CLEANS, so a `ref:` naming `../…` cannot climb out of the git dir; the oracle's `git / ref` can | a NARROWING, in the safe direction. A HEAD pointing outside its own repo is not a revision worth reporting |

### …and a third row of that table, CLOSED by its own stated condition

`report.ErrFocusSelectorUnported` refused a non-empty focus window, on the stated grounds
that "the store API never sends one" — **true of the pod and FALSE of the CLI**, which is
what P2 is. `cairn recall` with no `--scope` and the default `--mode` builds a window out of
the repo's newest handoff doc and passes it straight through, so the refusal was reachable
from the commonest invocation of the commonest verb and a Go client could not answer
`recall` at all.

The condition recorded for deleting it was "`associate_paths` ported with a red-at-baseline
differential test". `store.AssociatePaths` is that port; seven `digest-focus-*` rows in
`reader_fixtures.json` carry the ORACLE's own rendered basis for it (a filename-tier hit, an
alias-tier hit, a miss, an ambiguous ref, the mtime tie-break, the `…` truncation and the
sourceless arm), and two more — `digest-focus-count-beats-mtime` and
`digest-focus-ref-is-the-last-resort` — exist because a mutation sweep found the ranking's
PRIMARY key and its LAST resort unreachable from the other seven. The error and its guard
were deleted together, as promised, rather than left as a branch no caller can reach.

### The one OPEN divergence, worked: an integer query parameter wider than `int64`

`AGENTS.md` carries the divergence and its closing condition, because an open item somebody
has to satisfy is decision input before acting. This is the evidence under it.

`_int_param` is `int(v)`, which is arbitrary precision; `intParam` is `strconv.Atoi`, which
is not. **Measured live on both servers over one world**, not derived from reading:

```
GET /api/v1/recall/alpha-notes?page=999999999999999999999
  oracle 200: INDEX (from index) — no entries: page 999999999999999999999 is past the end …
  go     400: bad request: page must be an integer, got '999999999999999999999'
GET /api/v1/recall/alpha-notes?limit=999999999999999999999
  oracle 200: INDEX (from index) — ALL 2 entries in `alpha-notes/`, none omitted …
  go     400: bad request: limit must be an integer, got '999999999999999999999'
```

It is a P1a-era parsing difference that only became OBSERVABLE at P1b, because before the
renderer existed both answers were refusals — which is the general shape worth keeping: **a
difference between two validation ladders is invisible for as long as everything past the
ladder is a refusal.** This corpus cannot see it either; the runner builds its targets from
`requests.json` and no row carries a 21-digit parameter.

⚠ It was recorded and NOT fixed in the same change as the renderer, deliberately: widening
`intParam`'s range is a change to the validation ladder, and P1b's whole claim was that the
ladder did not move.


## The conditional snapshot — five rows, and why one of them carries a hand-spelled digest

`GET /api/v1/snapshot` answers a matching `If-None-Match` with `304`, and the corpus is
where that contract is pinned for both implementations. The rows:

| row | what it pins |
|---|---|
| `snapshot-conditional-not-modified` | a validator that MATCHES → `304`, no body, no `Content-Type`, no `Content-Length`, no `X-Store-Entries` |
| `snapshot-conditional-stale-etag` | a validator that does NOT match → the whole archive, carrying the CURRENT tag |
| `snapshot-conditional-star` | RFC 9110 §13.1.2's `*` → `304`, and it is the one conditional whose answer does not depend on the world's bytes |
| `snapshot-conditional-other-principals-etag` | the WIDE principal's tag presented by the NARROW one → `200` with the narrow principal's own tag |
| `snapshot-conditional-bad-scope` | `*` plus a `?scope=a.b` → still the `400`. A conditional is not a way past a refusal |

Every pre-existing snapshot golden also gained an `ETag` header, and reading those seven
side by side is the cross-tenant evidence the suite gets for free:

```
snapshot-authorized       "sha256:13db39a8…"   the wide principal, whole store
snapshot-legacy-token     "sha256:13db39a8…"   a legacy row is unrestricted — same archive, same tag
snapshot-narrow-principal "sha256:c0081c8c…"   a different visible set is a different tag
snapshot-scope-filter     "sha256:5e0a70c8…"   a ?scope= filter is a different tag again
snapshot-scope-refused    "sha256:86bd9826…"   ┐ a REFUSED scope and an ABSENT one produce the
snapshot-scope-absent     "sha256:86bd9826…"   ┘ SAME tag, because they produce the same archive
```

🔴 **THE LAST PAIR IS THE ONE WORTH READING TWICE.** The `refused_equals_absent` relation
says a refusal and an absence must be the same answer; a validator derived from anything
store-wide — a revision counter, an epoch, a scope list — would have differed between them
and made the tag a fifth enumeration channel. It does not, and that is a property of
digesting the archive rather than a rule anyone had to remember.

### The hand-spelled digest, and why it is allowed to be one

`snapshot-conditional-not-modified` and `snapshot-conditional-other-principals-etag` carry
the wide principal's tag as a LITERAL in `requests.json`, the same way the `If-Match`
literals already do. That is a deliberate trade with a loud failure mode: if `world.json`
changes, the literal stops matching and the first row answers `200` instead of `304` — in
the diff, on both implementations, rather than silently.

It is only tenable because the tag is REPRODUCIBLE, and that was measured rather than
assumed. Every member's bytes and every mtime — including the seed stamp's — are declared
by `world.json` to sub-second precision, which is the same fact that lets the extracted
manifest be a golden. Two independent `suite.py build-store` invocations produced
`"sha256:13db39a8…"` both times, and two consecutive `suite.py generate` runs wrote
byte-identical goldens. ⚠ The GZIP envelope is still nondeterministic (its member header
carries the compression time) and is still not asserted — the tag is over the tar INSIDE
it, which is the whole reason the validator can be pinned at all.

### What these rows still cannot see

The corpus issues one request at a time against a freshly built world, so it cannot see the
thing the feature is actually for: a client that syncs, stores the tag, and syncs again. The
round trip is measured in `tests/dualrun/` (a `derive_if_none_match` target, asked of each
server in turn) and in `tests/parity/` (`sync-again`, over two real clients and one cache).


## The `?tag=` rows, and the fixture change one of them forced

`tagged-set` is a NEW SCOPE rather than `tags:` added to an existing entry, which is `linked-set`'s
own trick and for the same reason: the only pre-existing goldens that move are the ones that
ENUMERATE scopes, plus the `entry-files=` count three new files change. No `recall-*`/`search-*`
body golden moved.

Eleven rows. Eight of them are ordinary coverage; three exist because nothing else in the corpus
can see what they see.

⚠ **THERE WERE TWELVE, AND THE TWELFTH WAS `recall-tag-two-and-semantics`.** It sent `?tag=` twice
and was the only row that could see whether the route read EVERY value or the LAST one. `?tag=` is
now SCALAR on an operator decision — the request was a tag filter, and neither the repetition nor
the choice between AND and OR had an author of record — so the parameter is last-wins like every
other one on these routes, which `recall-repeated-parameter` already pins for a scalar. The row and
its golden are deleted rather than regenerated: a row sending a scalar parameter twice would measure
the shared last-wins arm, not anything about tags. ⚠ Nothing in the corpus now sends `?tag=` twice,
and that is the honest shape of the gap: the CONTRACT for a repeated `?tag=` is "the rule every
other parameter follows", and the rule itself is pinned elsewhere.

- **`recall-tag-empty-operand`** is `recall-tag-malformed`'s refusal through the other door, and it
  is the row that stops the filter being silently DROPPED. An implementation that discarded empty
  operands before validating answers 200 over the WHOLE scope for a query that named no category —
  the widening direction — and every other row here stays green.
- **`recall-tag-refused-scope`** is the authorisation-order criterion over the wire. `tagged-set`
  EXISTS and holds entries carrying the tag, and `narrow-reader` may not see it, so the answer must
  be the one an absent scope gives. A filter over a store-wide load answers `recalled` here.
- **`recall-tag-composes-with-ref-to`** is the CROSS-FILTER row, and it forced a fixture change to
  become reachable at all. With the ref on ONE entry, `?ref-to=` keeps exactly one, the tag filter
  keeps or drops that one, and the `ref-to:` line reads `1 of 1` — so the reach clause's THIRD state
  ("a FURTHER filter below narrows those N again") is unreachable over the wire. `tagged-one.md`
  therefore carries the SAME ref `tagged-both.md` does: two entries reference it, one carries
  `internal`, and the regenerated golden carries the third state. Verified by reading the golden.

⚠ **`tagged-both.md` writes `tags: [Marketing, internal]` UNFOLDED and `tagged-one.md` writes
`marketing` folded**, on purpose. `recall-tag-folds` asks with the capitalised spelling and must
find both; two identical spellings in the world would make the fold assumed rather than measured.
The `internal` tag is still load-bearing after the scalar narrowing: `recall-tag-composes-with-ref-to`
narrows by it alone.

⚠ **AND NO GOLDEN MOVED WHEN THE OPERAND BECAME SCALAR** — regenerated against the oracle, the ten
surviving tag goldens are byte-identical. Every one of them sends exactly one tag, and the rendered
sentences for one tag were already `` `tag: `x` … carry it` `` and `none of them carries it`; the
plural forms the deleted helpers built (`` `a`, `b` ``, "carry all of them") were reachable only from
the row that is gone. Measured, not assumed: `suite.py generate` followed by `git diff --stat
tests/conformance/golden/` shows the deleted file and nothing else.

### The hand-spelled `If-None-Match` literals moved again, exactly as predicted

`snapshot-conditional-not-modified`'s own `why` says "if world.json changes it stops matching and
this case answers 200, loudly, in the diff". It did, in the first regeneration. Both occurrences —
that row and the narrow principal's row which deliberately presents the wide principal's tag — were
updated to the wide principal's new ETag, and both are what they were again. This is the second
change in a row to trip that prediction; the prediction is the reason it costs one grep instead of a
debugging session.

⚠ **AND A THIRD TIME, WHEN `--tag` BECAME SCALAR** — over an edit that touched no tag GOLDEN at all.
Two sentences inside `tagged-set`'s fixture bodies claimed a second `?tag=` would remove an entry
("the AND semantics observable over the wire"), which the scalar operand made FALSE; correcting a
fixture's own prose is an entry-BYTES change, so the archive digest moved and only the snapshot rows
saw it. `FAIL snapshot-conditional-not-modified` on the first `run` after regeneration, both
literals re-spelled from `snapshot-authorized.json`'s `ETag`, 0 failures after. The lesson is the
one the prediction already carries, one level out: **a comment inside a fixture is part of the
fixture.**

## The CLOSED `tags:` vocabulary — four rows, and why the refusal is on the WRITE path

The vocabulary is CLOSED on the write path and OPEN to every reader: `infra`, `product`,
`tooling`. `internal/write`'s `tagVocabulary` and `lib/entry_shape.py`'s `TAG_VOCABULARY` are
the two declarations; `tests/test_tag_vocabulary.py` reds when one moves alone.

⚠ **IT SHIPPED AS FOUR TERMS AND NARROWED TO THREE BEFORE RELEASE, AND THE THREE REFUSAL
GOLDENS HERE MOVED WITH IT** — the refusal joins the vocabulary with `|`, so dropping
`client-work` changed the served bytes of every refusal row and of nothing else. Regenerated
against the oracle, `git status` showed exactly
`put-replace-tag-outside-the-vocabulary{,-UNFOLDED}` and
`put-create-tag-outside-the-vocabulary` modified; the 201 control row's golden did **not**
move, because its body is `created` plus an ETag over bytes the narrowing did not touch. That
asymmetry is the cheapest available confirmation that the corpus is measuring the refusal
sentence rather than the request.

🔴 **WHY NOT IN THE READER, WHICH IS THE ONE DESIGN QUESTION HERE.** A vocabulary refusal raised
by `SubsystemEntry.from_mapping` / `store.EntryFromMapping` makes the entry MALFORMED, and this
README's own `?tag=` section is downstream of what that means: out of the index, so `--ref` and
`--search` lose it, AND **unwritable**, because every write route resolves its target through that
index and answers 404 `ref-unknown`. Closing the vocabulary in the reader would therefore take
every entry that already carries an off-vocabulary tag and make it unreadable and unrepairable in
one stroke — a store-wide outage caused by the guard rather than by the data. The check sits in
`internal/write` specifically because `internal/store` cannot import it: a back-import is an
import CYCLE, so the reader *cannot* consult the list. That is compiler-enforced, not a comment.

**The four rows, and what each sees that nothing else does:**

- **`put-replace-tag-outside-the-vocabulary`** — a CORRECT `If-Match` (so the 412 arm cannot
  answer first and shadow the 422) and a body the index loader would **accept**. That last part is
  the point: `marketing` folds fine and an entry carrying it READS, so the refusal is the write
  path's own and must NOT wear the loader's `the index loader would reject these bytes` sentence.
  It targets `spare-six`, the one fixture entry no other write case changes, so its revision is
  the same literal both `spare-six` rows already use — and a refused write changes nothing, so the
  row is state-neutral.
- **`put-replace-tag-outside-the-vocabulary-UNFOLDED`** — `tags: [Not_Infra]`, and both servers
  must name the FOLDED tag (`not-infra`). Two implementations that folded at different moments
  would answer two different sentences with the same status, which is exactly the class the
  corpus exists to catch and which `tests/test_tag_vocabulary.py` cannot: it reads both sources
  as TEXT and is blind to an argument-order mistake that still renders well-formed English.
- **`put-create-tag-outside-the-vocabulary`** — the create half, on a fresh name. The name stays
  FREE, which is the create-side property the gate exists for: a caller that fixes the tag retries
  into the same ref rather than meeting a 412 `already-exists`.
- **`put-create-tag-INSIDE-the-vocabulary-declines-to-refuse`** — 🔴 the POSITIVE CONTROL. Without
  it the three rows above are all satisfied by a server that refuses every tagged body. 201, two
  DECLARED tags, one of them written unfolded. It is **last in the corpus** on purpose: it is the
  only vocabulary row that changes the world, so no earlier row's golden can move under it.

⚠ **ONLY ONE PRE-EXISTING GOLDEN MOVED, AND IT IS A PROSE ONE.** `recall-tag-absent` carried the
sentence *"the tag vocabulary is OPEN and nothing declares it"*, which the closure made false.
Both renderers now say that the QUERY's operand is checked against no vocabulary and that a file
written before the closure can carry any tag — the two typo routes that genuinely survive. Reworded
in `internal/report/text.go` and `lib/subsystem_recall.py` together, because `tests/parity/`'s
`recall-tag-absent` row diffs the two clients' stdout byte for byte. `suite.py generate` followed
by `git status` shows that golden plus the four new files and nothing else.

⚠ **AND THE WORLD'S TAGS WERE DELIBERATELY LEFT OFF-VOCABULARY.** `tagged-set` still writes
`marketing` and `internal`, neither of which a write may now land. That is not an oversight — it
is the corpus carrying the population the design exists to protect: every read row over
`tagged-set` is a live demonstration that an entry whose tags predate the closure still loads,
still resolves by ref, still narrows under `?tag=` and still accepts an append.

## What a GREEN corpus does not tell you

Moved out of `AGENTS.md` during a headroom eviction (the ceiling lives in
`tests/test_agent_instructions_weight.py`). The rules stay in `AGENTS.md`; what follows is
the record of the rounds that produced them.

🔴 **A GREEN CORPUS IS NOT A GREEN PORT, AND THAT IS MEASURED RATHER THAN CAUTIONARY** — two
defects shipped in the first Go commit with all four CI jobs green, both DECODING
differences, both found by reading the port against `server.py` function by function rather
than by the suite. **When the corpus is green, the question left is "what does it not
send", and DECODING differences are the answer.**

A printed caveat was tried first and **measured insufficient** — it annotates a PASS rather than withholding one.

Per-implementation result, for the record: the corpus is GREEN for both implementations the Go server with four rows skipped as oracle-specific, the oracle with none skipped and no failures.
