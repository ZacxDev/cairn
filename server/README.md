# The pod — `cmd/cairn-server` — and how to operate it

The store API: a pod serving scoped, per-token-authorised entries over HTTP, seeded from a
local store. This file is the OPERATIONS half — endpoints, seeding, the token set and its
rotation, the control journal, rate limits — for the pod that is deployed, `cmd/cairn-server`
(published as the `cairn-store-go` image). `AGENTS.md` carries what binds an edit; this file is
read on demand.

🔴 **THE PYTHON POD THIS FILE WAS FIRST WRITTEN FOR IS RETIRED.** `server/server.py`, its
`Dockerfile`, `build-push.sh` and `verify-byte-identity.sh` were deleted with the Python oracle
(`claudedocs/plan-cairn-v1-event-log.md` §6.3). The Go pod was a port of everything below, and
the HTTP contract that transferred is what `tests/conformance/` replays against it (the corpus
is FROZEN at the retired server's answers). ⚠ Where a section below still names a Python
function (`_handle`, `_count_failure`, `DEFAULT_PORT`, …) or the parity/dual-run gates, it is
describing how a rule was MEASURED, and the Go equivalent is in `internal/api`,
`internal/netid` or `cmd/cairn-server`; anything touching the FILESYSTEM, PROCESS MODEL or IMAGE
was a claim about the Python image and has to be re-checked against the Go one rather than
assumed.

⚠ **Every repo, cluster and scope name in this document is SYNTHETIC** — this repository is
public and was extracted from a private one. The shapes are real and are what an operator
needs: manifests live at `<gitops-repo>/clusters/<cluster>/apps/subsystem-store/`, the local
mirror at `~/.claude/<mirror-root>/`, the mounted credential at
`/run/secrets/subsystem-store/token`. Substitute your own names.

🔴 **No git remote is involved, anywhere.** Replication happens over this API.

## Files

| file | what |
|---|---|
| `seed.sh` | `rsync` the local store into a stage, optionally `tar`-push it into the pod. Never writes to the source. Tested as a script by `tests/test_seed.py` |
| `README.md` | this file |

The server itself is `cmd/cairn-server` (`internal/api` holds the handler); its image is
`flake.nix`'s `packages.server-image-go`.

## Endpoints

```
GET  /healthz                              unauthenticated; body is exactly "ok\n"
GET  /api/v1/recall/{scope}[?mode=&ref=&limit=&page=]
GET  /api/v1/search/{scope}?q=…[&threshold=&max_hits=&context=&all_scopes=]
GET  /api/v1/snapshot[?scope=]             gzipped tar of the entry files
GET  /api/v1/sessions/{scope}              which sessions wrote attributed bullets, with
                                           coverage
GET  /api/v1/arcs/{scope}[?check=1&all_scopes=1]
                                           registered arcs that touched the scope,
                                           declared or inferred; `check=1` is the arc
                                           orphan check (exit on doctor's 0/9/10)
GET  /api/v1/arc/{home}/{slug}             one registered arc
PUT  /api/v1/arc/{home}/{slug}             register/update an arc; needs `-arc-journal`
                                           (a file OUTSIDE the store root, or the pod
                                           refuses to start)
GET  /api/v1/sources/{scope}               the scope's declared code sources, read from
                                           $CAIRN_SOURCE_JOURNAL (env only, OUTSIDE the
                                           store root, never written by the pod)
GET  /api/v1/whoami                        the caller's OWN authority, as JSON: principal,
                                           federation status, the split of ITS claimed
                                           groups, the scope names it reads
POST /api/v1/entry/{scope}/{ref}/bullets   append ONE attributed bullet
PUT  /api/v1/entry/{scope}/{ref}           whole-file replace, `If-Match` REQUIRED
                                           …or CREATE, with `If-None-Match: *`
```

### The write path (phase 3, criteria 4-7)

```
POST /api/v1/entry/{scope}/{ref}/bullets
Content-Type: application/json
{"text": "one line, no leading `- `", "session": "<agent session id>"}
```

🔴 **On this POST route the ACTOR is derived from the token, never from the
body.** An `actor` key is accepted and DISCARDED — a client-supplied actor would
let any token-holder attribute a bullet to somebody else. The `session` IS
caller-supplied, because it is correlation data rather than an identity claim,
and it is validated against `[A-Za-z0-9][A-Za-z0-9_.-]{0,63}`. **The claim is
scoped to POST on purpose — PUT does not enforce it; see below.**

`text` must be ONE line and must carry no control or formatting characters. The
line check is `len(text.splitlines()) > 1` (plus a leading/trailing break test)
rather than a search for `\n`/`\r`, because `str.splitlines()` splits on TEN
characters: a literal `U+2028` was measured landing at `200 appended` and
becoming TWO stored bullets — the first with **no attribution trailer at all**,
the second an `OPEN:` bullet whose leading `[cairn: …]` reads as a different
person's. Characters in Unicode categories `Cc`, `Cf`, `Cs` and `Co` are refused
for the same reason a denylist is not: `\x00` makes the entry read as binary to
`git`/`grep`, `\x1b[…` rewrites the terminal of whoever renders a digest,
`U+202E` reorders the rendered line, and `U+200B` is invisible while still
defeating idempotency. (`\t` is `Cc` and is therefore refused too — a bullet is
one line of prose.)

The bullet lands at the TOP of `## Nuance / work-history` (the store's
newest-first convention) as:

```
- YYYY-MM-DD: <text> [cairn: <identity>/<session>]
```

The attribution is a SUFFIX because the store's bullet grammar is a PREFIX
grammar: `- [YYYY-MM-DD: ]OPEN:` / `RESOLVED <sha>:` is anchored at position 0,
so writing the actor between the date and the text makes an appended `OPEN:`
parse as no marker at all — a silently vanishing badge.

| answer | meaning |
|---|---|
| `200` + `X-Store-Status: appended` | the bullet was written |
| `200` + `X-Store-Status: duplicate` | this CONTENT is already there; **not one byte** was written |
| `400` | the request body is not a valid append |
| `403` + `X-Store-Status: legacy-cannot-write` | a BARE (unmapped) token — it has no identity, so no actor can be derived. Give the holder a `<token> <identity> <scopes>` row |
| `404` + `X-Store-Status: not-found` | the scope is outside your allowlist, OR it does not exist, OR the ref resolves to nothing, OR the entry is malformed — **one answer for all four**, because a refusal distinguishable from an absence is an enumeration API |
| `422` | the entry has no `## Nuance / work-history` heading |
| `500` + `X-Store-Status: internal-error` | a handler raised something nobody anticipated. The body is a **constant** — no exception text reaches the wire — the traceback goes to the pod log, and **the audit line is still written**. A metered request must never vanish from the audit trail; two defects in one audit round dropped the connection with no response and no record at all |

🔴 **THE `500` BACKSTOP NEVER SENDS A *SECOND* RESPONSE.** A handler that raises
*after* it has already answered — `_append_bullet` used to respond `200` and
*then* audit — used to produce a complete `200` followed by a complete `500` on
one connection. The `200` had advertised the socket as reusable, so a pooling
proxy (Traefik does this by default) hands the trailing `500` to the **next**
client on it: the response desync the request-body drain exists to prevent,
arriving from the other direction. `_respond` now records that it has answered,
and the backstop logs, audits and **closes** instead of answering twice. That
case is audited as `status=internal-error-after-response`, distinct from the
ordinary `internal-error` so the two are not conflated in Loki.

🔴 **THE AUDIT LINE IS WRITTEN *BEFORE* THE RESPONSE, AND THE SINK IS LOCKED.**
Log the decision, then act on it. Two things follow, and both are properties an
operator reads the stream for:

* **A sequential client's records are in request order.** They were not: the
  response used to be written first, so request `N+1` could be accepted on a new
  handler thread and reach the sink before request `N` did. Observed once in CI
  as two audit lines emitted in the wrong order, then green on re-run — rare,
  and real. Ordering is now structural: holding response `N` means line `N` is
  already in the stream.
* **Two concurrent requests cannot interleave their writes.** The default sink is
  `print(line, flush=True)` — the record and the terminator are two writes on one
  stream — so overlapping handlers could emit one line carrying two requests'
  fields and one carrying none. A single process-wide lock is held across the
  whole sink call.

⚠ The price, because it is a real behaviour change: an audit sink that **raises**
now does so before any byte is on the wire, so the request is answered `500`
rather than served with no record. On a write that means a landed mutation can
be reported as a `500`. Fail-closed is the right direction for a service whose
reason to exist is a complete audit trail, but it is a direction, not a free
win.

The same backstop covers the **READ** dispatch. It used to cover writes only —
an exception in `/recall`, `/search` or `/snapshot` dropped the connection with
no response and **zero** audit lines, on a request that had already been metered
and authorised. "A metered request must never vanish from the audit trail" does
not distinguish reads from writes, and reads are the busier path.

Appends are **commutative and idempotent**: two writers appending different
bullets to one entry both survive (the read-modify-write is under an exclusive
lock on a side file, `.<entry>.md.lock`, invisible to every walker), and
re-POSTing the same content writes nothing.

🔴 **An append is byte-preserving over ANY existing entry, including one that is
not valid UTF-8.** The corpus holds files nobody re-encoded — a latin-1 `0xe9`
in a bullet is a real shape — and the append reads and writes them through a
single `surrogateescape` codec, so every byte outside the inserted line comes
back identical and the entry stays appendable. Two earlier answers to those
bytes were both wrong and are both pinned against: a `replace` decode DESTROYED
the byte at `200 appended`, and re-encoding plain UTF-8 after a
`surrogateescape` decode raised, so one legacy byte in one bullet made that
entry answer `500` to every append forever. The idempotency hash is taken over
the ORIGINAL bytes, so the correctly-encoded spelling of a legacy bullet is a
genuinely new bullet rather than a swallowed duplicate.

⚠ **PUT is the deliberate exception: it decodes the body `strict` and answers
`422` on bytes that are not valid UTF-8.** That is a validation decision about
untrusted input, not a round trip of the store's own bytes — a PUT can destroy
content, so it will not write a file the reader cannot parse. The two write
primitives are meant to disagree exactly here.

```
PUT /api/v1/entry/{scope}/{ref}
If-Match: <entry revision>
<the whole entry file>
```

🔴 **`If-Match` is REQUIRED (`428` without it) and `*` is refused (`400`).** A
stale revision is `412` and **the file is unchanged on disk**; the 412 carries
the current revision as an `ETag` so a client can retry. Bytes the index loader
would reject are refused `422` rather than written — a PUT is the only
primitive here that destroys content rather than adding to it.

`If-Match` is read as the **list** RFC 9110 §13.1.1 says it is: `If-Match:
"stale", "<correct>"` succeeds on the second tag, and hex case is folded, so
`"3F2A…"` and `"3f2a…"` name the same revision. Reading it as one opaque string
made both a permanent `412` — fail-closed, and still a precondition a
conformant client could never satisfy.

⚠ **PUT DOES NOT ENFORCE ATTRIBUTION, AND THE POST GUARANTEE ABOVE DOES NOT
EXTEND TO IT.** The body is written verbatim: a PUT whose content includes
`- 2026-08-27: OPEN: … [cairn: someone-else/sess-…]` is stored exactly as sent,
forged trailer included. This is a **decided limit**, not an oversight — PUT
exists for the whole-file rewrites the store needs (editing `## Pointers`,
turning an `OPEN:` bullet into `RESOLVED <sha>:`), and enforcing per-bullet
attribution would mean diffing the old bullet set against the new one to tell a
legitimate rewrite from a forged trailer, refusing real edits whenever that diff
was wrong. A holder of a PUT-capable token is already trusted with the whole
file. `TestPUTDoesNotEnforceAttribution` pins the limit so it cannot drift into
being assumed.

### Creating an entry — the same PUT, with `If-None-Match: *`

```
PUT /api/v1/entry/{scope}/{ref}
If-None-Match: *
<the whole new entry file>
```

🔴 **This is the store's ONLY create verb, and for a while there was
none.** `POST .../bullets` and `PUT` with `If-Match` both resolve an *existing*
ref, so a brand-new entry could only be made by `seed.sh` or by writing into a
host's local tree — and once reads moved to the pod cache, a locally-created
entry was dark to every reader on every host. Measured: five whole
entries and 24 dated bullets existed on one machine only.

* **`201 created`**, `X-Store-Status: created`, with the new revision as `ETag`.
* **`412`** with `X-Store-Status: **already-exists**` if the target already has a
  representation — **nothing is written and nothing is overwritten**. 🔴 That
  token is a DIFFERENT one from the `precondition-failed` an `If-Match` miss
  gets, deliberately: the two share a status code and have opposite remedies
  ("re-sync and re-apply" vs "it is there — use `put` or `append`"), and a client
  that collapses them retries forever. `cairn` exits **9** on this one and **8**
  on the other.
* It resolves the ref exactly as a read does, so a ref answered by an **alias**
  of another entry is `already-exists` too — creating `<ref>.md` beside it would
  make that ref permanently ambiguous.
* **`428`** for a PUT with NEITHER precondition, unchanged. **`400`** for both
  headers at once (a contradiction, refused rather than resolved), for
  `If-Match: *`, and for an `If-None-Match` naming entity-tags rather than `*`
  — that form means "overwrite unless it is one of these", which is a blind
  overwrite of every other revision.
* The body runs the **same** `entry_mapping` + `SubsystemEntry.from_mapping`
  validation a PUT-replace runs (`422` otherwise), and it runs BEFORE the name is
  claimed, so a refused body leaves the ref free to retry into. `service:` must
  normalize to the same slug as `{ref}`, because the filename is derived from the
  ref and never from the body.
* The scope **directory is created** when the scope is in the caller's allowlist
  but has none yet — a scope's first entry. A scope outside the allowlist is the
  same `404` everything else gets.
* 🔴 **Exclusivity is the FILESYSTEM'S, not a `path.exists()` check.** The bytes
  are written to a temp file in the same directory, fsynced, and published with
  `os.link`, which fails `EEXIST` in the kernel. So two concurrent creates cannot
  both win, a writer that never took the per-entry `flock` (`seed.sh`, an
  operator's editor) cannot be clobbered, and a reader never sees a
  half-written `*.md`. A file already at that name that the loader classifies as
  MALFORMED — invisible to ref resolution — is refused here too.
* ⚠ Only a bare `<slug>.md` can be created. `SAFE_PATH_COMPONENT` excludes `.`,
  so a kind-qualified ref (`<slug>.<kind>`) reaches no write route at all; that
  is a pre-existing limit of the write path, not a create-specific gap.

⚠ **THE REVISION IS THE ENTRY'S CONTENT HASH — `sha256(entry file)[:16]` — NOT
the scope's git head.** No scope in the served copy is a git repository, so
`X-Store-Revision` answers `unknown` for all of them; a precondition keyed on
it would be satisfied by every caller sending the literal string `unknown`,
forever. A client can compute the revision itself from the copy `/snapshot`
gave it.

Every `/api/*` response carries `X-Store-Status`. The **READ** routes
(`/recall`, `/search`, `/snapshot`) additionally carry `X-Store-Exit` (the CLI's
own exit code, from the CLI's own `_exit_for`), `X-Store-Revision` (the scope's
git HEAD, or `unknown` — never a fabricated sha) and `X-Store-Snapshot`.

⚠ **The WRITE routes carry NEITHER `X-Store-Revision` NOR `X-Store-Snapshot`,
and `X-Store-Exit` only on a `503`.** They carry an `ETag` (the entry revision)
instead, which is the fact a writer needs and the read headers do not give. This
paragraph used to claim all four on every `/api/*` response; that was false for
the write path from the moment it landed. A README sentence is a claim like any
other.

🔴 **This server does NOT serve the authoritative store — it serves a COPY, and
nothing syncs that copy.** `seed.sh` pushes it by hand; there is no CronJob and
no timer. Yet every report opens with `ALL N entries in <scope>/, none omitted`
— a completeness claim that is *true of this disk* and says nothing about the
source. MEASURED, four days after cutover: the public endpoint
answered `200` with `ALL 5 entries in alpha-toolkit/` while the source held **9**, and
one served entry was a 40-day-old version of a file edited that morning.
Reachability, auth, the client-IP chain and the firewall all verified green
throughout, because none of them compares served bytes to the source.

So every report now **dates itself**, in the body (first, before the claim it
qualifies) and in `X-Store-Snapshot`:

```
seeded=<when seed.sh took the stage> newest=<newest entry mtime> entry-files=<N>
```

Two independent facts, because each covers the other's blind spot — a quiet week
makes `newest` old while the copy is current; a forgotten re-seed makes `seeded`
old while `newest` merely lags. **Each failure is its own name, never an
omission**: `seeded=UNSTAMPED` (no stamp), `seeded=UNREADABLE` (present but
empty/unreadable), `newest=UNREADABLE` (the walk hit an error) — all distinct
from a genuinely empty store, which reads `newest=NONE entry-files=0`. The walk
uses `os.walk(onerror=…)` rather than `Path.rglob` precisely because `rglob`
swallows a permission error and would report an unreadable store as an empty one.

🔴 **`seeded=` IS PRINTABLE ASCII OR IT IS `UNREADABLE`, and that rule was added
after three measured accidents** — none of them designed, all from a stamp file
that nothing validated. `X-Store-Snapshot` is a header, and `http.server` encodes
a header value as **latin-1**: a stamp containing `café` went on the wire as ONE
byte where any UTF-8 writer sends TWO (a silent byte divergence in a header the
conformance goldens pin); a stamp containing an emoji made `send_header` raise
**after the status line had already been sent**, truncating the response mid-stream
(`curl` exit 8); and a stamp carrying a byte that is not valid UTF-8 raised a
`UnicodeDecodeError` — which is a `ValueError`, so the `except OSError` arm never
caught it — and 503'd a store that was perfectly readable apart from that one
metadata file. A contract cannot include "sometimes truncate the response", so the
value is now constrained to `\x20`–`\x7e` and anything else is the `UNREADABLE`
state above. **No stamp `seed.sh` writes is affected**: it writes an ISO-8601
timestamp. The value is never mangled or percent-encoded into something that is not
the date in the file — every other failure here is a named state, and so is this one.

🔴 **`scope-empty` and `store-unreachable` do not render alike.** Reached the
store and found nothing → `200` + `X-Store-Status: scope-empty`. Read nothing at
all → `503` + `X-Store-Status: store-unreachable`, carrying the reader's own
"this is NOT 'nothing recorded yet'" sentence. A `200` is a claim the store was
read, and only the first of those can make it.

🔴 **An entry whose NAME is not valid UTF-8 is a `503`, not a `400`.** One legacy
byte in a filename — `café.md` written under a non-UTF-8 locale — rides a
surrogate into the rendered digest, and the encode raises `UnicodeEncodeError`,
which is a `ValueError`. It therefore used to fall through the caller-error
clause and answer `400 bad request: 'utf-8' codec can't encode character
'\udce9' in position …`: the caller blamed for a store-side problem it cannot
fix, and the codec's own message — which names the offending code point and its
position in a file the caller may not be allowed to know exists — echoed onto the
wire. It is now `503` + `X-Store-Status: store-unreachable` with a **constant**
sentence. Measured on `/recall`; `/snapshot` was **not** affected, because
`tarfile` encodes member names with `surrogateescape`.

🔴 **One hostile FILE no longer costs the whole store.** The index loader
classifies each `*.md` candidate BEFORE opening it, and REFUSES these kinds —
the list is `subsystem_resolver._LOADER_ENTRY_ACTIONS`, and a test asserts this
table against it in both directions, so neither can drift ahead of the other:

| kind | on disk | why it is refused |
|---|---|---|
| `broken-link` | a dangling symlink — e.g. an Emacs lock file `.#entry.md`, which `is_entry_filename` really does accept (⚠ this cell said `glob("*.md")`; #119 replaced that walk with `iterdir()` + `is_entry_filename`, so the property survived while the named mechanism did not) | opening it raised, and an `OSError` fails closed, so `/recall` and `/search` answered **503** for EVERY caller and named the file and its scope in the body |
| `other` | a fifo / socket / device named `*.md` | `read_text` on a fifo blocks until somebody writes; on `replicas: 1` the request thread never returned |
| `link-to-other` | a symlink pointing *at* a fifo / socket / device | the same hang in a different shape — `open()` does not care which path shape reached the fifo. Measured wedging an unrestricted `/recall` for **25s** while `/healthz` stayed 200 |
| `directory` | a directory named `*.md` — one stray `mkdir <scope>/<slug>.md`, an rsync or a restore artefact | `read_text` raises `IsADirectoryError`, and that `OSError` fails closed: **503** on `/recall` and `/search` for every caller. Measured, with a dangling-lock-file control returning 200 on the same shape |
| `link-to-dir` | a symlink pointing at a directory | identical, through a link |

A refused entry becomes an ordinary **malformed** row — counted, named, and
rendered like every other unusable entry — so the scope's good entries still
serve. It is refused, never silently skipped: a dropped entry is
indistinguishable from one nobody ever wrote.

⚠ **THE RESIDUAL LEDGER — what still 503s, deliberately.** This is exactly the
set of kinds the loader still `TAKE`s, and the same test pins it, because this
paragraph has twice gone stale while the table moved underneath it:

| kind | the shape | why it is still read |
|---|---|---|
| `regular-file` | an unreadable entry (`chmod 000`) | "the store was not fully READ" is a different fact from "this entry is malformed", and only the second has an honest degraded form |
| `link-to-file` | a symlink whose TARGET is unreadable | the same shape through a link — measured, and listed on its own so the ledger does not read shorter than it is |
| `indeterminate` | the `lstat` itself failed (EACCES on the parent, ESTALE, EIO) | "I could not look" is a different premise from "this kind can never be an entry", which is the criterion every REFUSE row above rests on |
| `absent` | the candidate vanished between `glob()` and the classify | a TOCTOU race. Reasoned from the table, not reproduced |

Everything else this loader has ever successfully read — regular files and
symlinks to regular files — is still read, so no legitimate caller changed
behaviour. **END OF RESIDUAL LEDGER.**

⚠ `subsystem_touch.census()` is a THIRD `glob("*.md")` + `read_text` site and has
**no** kind check, so it still hangs on a fifo. Unguarded by ruling, not by
oversight: it is CLI-only and nothing in `server.py` imports `subsystem_touch`.

## Where the image comes from

`.github/workflows/publish-image.yml` builds `packages.server-image-go` with `nix build` on every
push to `main` and on every tag, pushes it to `ghcr.io/<owner>/cairn-store-go` under
`sha-<40-hex commit sha>` (plus a bare semver on a tag push), and proves the pushed tag pullable
with NO credentials before the run is green. The cluster pulls that package. (The retired Python
pod was published to `cairn-store`; that leg was deleted with it, and its existing tags were left
in ghcr untouched.)

The image's runtime contract — env, uid, port, exposed port — is DERIVED from
`flake.nix`'s `serverEnv`/`serverUid`/`serverPort`, and `tests/test_flake_go_image_runtime_contract.py`
keeps it derived; the code defaults a Deployment relies on are pinned by
`tests/test_server_deployment_defaults.py`. 🔴 **Both read SOURCE and are blind to layer
contents — before swapping the deployed image, diff it for what they cannot read.**

### The image's tool surface — measured

The pod is operated through `kubectl exec`: `seed.sh` pushes the store with `… -- tar -xf -` and
runs its containment guard through `sh -c`, and credential revocation is
`kubectl exec … -- sh -c 'kill -HUP 1'` (the server installs a `SIGHUP` handler). So the image
carries busybox (`serverTools`) at `/bin` with `PATH=/bin`, plus `pkgs.cacert` — needed because
`internal/identity/jwks.go` fetches a JWKS over https.

🔴 **THE BUSYBOX APPLET SET INCLUDES NETWORK SERVERS AND CLIENTS — notably `ssl_client` — in a pod
that mounts a credential.** This paragraph deliberately gives NO COUNT: four successive drafts
gave one and all four undercounted. **Enumerate: `busybox --list` on the built image, and count
for the question you are actually asking.** Against that: the pod runs as uid 65532, no applet is
setuid, and the image it replaced (Debian-slim, with CPython and Perl) carried setuid binaries and
two interpreters, against zero of either here — a narrowing on both axes, measured and recorded in
`claudedocs/handoff-cairn-control-plane-archive.md`, and DECIDED there; do not re-run its probes.
Trimming busybox would mean rebuilding it from source with no cache hit, and the applets are not
reachable without execution an attacker would already need.

🔴 **`/etc/ssl/certs` — NOT THE `SSL_CERT_FILE` THE IMAGE ALSO DECLARES — IS WHAT MAKES THE CA
ROOTS REACHABLE.** Measured on the built image at uid 65532 with an `x509.SystemCertPool()`
probe: **121 roots** with the variable as shipped, **121** with it unset, **121** with it pointing
at a nonexistent path — against **0** for the same binary in an image carrying no CA roots. The
variable is kept as a route that does not depend on Go's directory list; `flake.nix` says so
beside `goServerCaBundle`.

⚠ **x86_64 only.** The workflow publishes `packages.x86_64-linux.server-image-go`; the flake also
builds `aarch64-linux`, but cross-building it on the runner would need emulation.

### Pulling it from a second cluster

```bash
# the published reference — the tag is the commit, so it cannot move
skopeo inspect --no-creds docker://ghcr.io/<owner>/cairn-store-go:sha-<40-hex sha>
```

🔴 **A PACKAGE THAT IS NOT ANONYMOUSLY PULLABLE FAILS THE PUBLISH RUN LOUDLY.** Measured: an
Actions-created package in this public repo came out public. The guard stays because it is cheap
and it is the only thing that would catch the case where that inheritance does not happen. If it
ever fires, the fix is a one-time manual step per package:
`https://github.com/users/<owner>/packages/container/cairn-store-go/settings` → Change visibility
→ Public.

🔴 **There is no `latest` and there will not be one** — a mutable tag gets clobbered by a
concurrent build and a pod silently restarts on somebody else's code.

## Operating it

```bash
# seed the pod from the local store (source is read-only)
server/seed.sh \
    --store ~/.claude/<mirror-root> \
    --stage /tmp/store-stage \
    --push subsystem-store/subsystem-store-api

# reach it — no ingress by default
kubectl -n subsystem-store port-forward svc/subsystem-store-api 18102:8102
```

⚠ The phase-1 acceptance comparator (`verify-byte-identity.sh`, the pod against this host's local
reader, scope by scope) was deleted with the Python client whose reader it drove. To spot-check a
seeded pod, compare `cairn recall <scope>` (the client reads a synced cache) with
`curl -H "Authorization: Bearer …" http://127.0.0.1:18102/api/v1/recall/<scope>` — both render
through `internal/report`, so they should agree apart from the `store:` and host lines.

## The token is a SET, and rotation is by overlap

The token file holds **one ROW per line, current first**. Blank lines are
ignored. Up to `MAX_TOKENS` (4) **distinct tokens** — every distinct token is a
live credential, so an uncapped set is an accumulation nobody has retired, and
the server refuses to start rather than serve one. The cap counts CREDENTIALS,
not lines: a row written twice is one credential (see the collapse below), and
counting it twice would have refused a four-credential file.

Every guard that names a position names the **physical line number**, so it is
countable in an editor — `token on line 6 of 6`, `duplicate token on lines 2
and 6` — including across a collapse and across blank lines.

🔴 **Two rows holding the same token collapse only if they grant the SAME
THING** — same identity and the same folded scope SET. Case, `_` vs `-`, a
repeated scope and the ORDER of the list are all spellings of one grant, so
`zach alpha,beta` and `zach beta,alpha` collapse. If they genuinely disagree the
server refuses to start with `duplicate token on lines N and M`, naming both
authorities. This is not pedantry: dropping the second row before parsing it
made `<tok>` followed by `<tok> zach kelp-forest` — "scope a credential its
holder already has", the migration's own first step — load as ONE unrestricted
`legacy` row, with no error and a banner that said `1 of 1 token rows are bare`
over a two-line file. **To scope an existing token, EDIT its bare row**; adding
a second row below it is refused.

A row is one of two shapes:

```
<token>                                    # LEGACY: identity `legacy`, ALL scopes
<token>   <identity>   <scope>,<scope>     # MAPPED: named holder, scoped
```

🔴 **Whitespace now separates the three FIELDS of one row, not two tokens.**
Before phase 3 the file was split on any whitespace, so `<tokenA> <tokenB>` on
one line was two credentials. It is now a row with a token in the identity
field — refused at startup with `malformed token row on line N of M`, never
reinterpreted. Put one row per line.

Generate a token:

```bash
python3 -c 'import secrets; print(secrets.token_urlsafe(43))'   # 58 chars
```

### Identities and scope allowlists (phase 3, criteria 1-3)

A **mapped** row names who holds the token and which scopes it may read. The
identity is lowercase `[a-z0-9-]`, at most 32 characters — deliberately BELOW
the 43-character token floor, so a token can never be misread as an identity.
Scopes are comma-separated, each matching `[A-Za-z0-9_-]+` and **at most 42
characters**, folded by the reader's own `normalize_ref` so `Kelp_Forest` and
`kelp-forest` are one scope.

🔴 **42 is `43 − 1`, and it is the same argument as the identity cap rather than
a tidy round number.** The scope charset `[A-Za-z0-9_-]` is *exactly* the
alphabet `secrets.token_urlsafe` draws from, so without a cap a real token
pasted into field 3 is a perfectly legal scope name — it does not fail the
pattern, and it does not fold away. The cap is what makes "a token cannot be
misread as a scope" true, and it is derived from the token floor in code
(`MAX_SCOPE_CHARS = MIN_TOKEN_CHARS - 1`) so the two cannot drift apart.

⚠ **The cap is absolute: a scope of 43 characters or more can never be
allowlisted in a mapped row at all.** Nothing else in the store bounds a scope
name, so such a scope remains reachable only to a legacy unrestricted row —
there is no spelling of a mapped row that grants it. Rename the scope if you
need one; see the preflight in *Rotating* below before deploying this version
against an existing token file.

A scope outside the allowlist answers **exactly what a scope that never existed
answers** — `200`, `X-Store-Status: scope-absent`, and a body byte-identical to
the genuinely-absent one. There is no "forbidden" response, because a response
that discriminates is an enumeration API. What the caller sees narrows with it:
`known_scopes`, the cross-scope malformed block, `?all_scopes=1` search results,
the `/snapshot` tar members and `X-Store-Revision` are all the caller's own.

⚠ **`X-Store-Snapshot` (and the freshness prose) stays STORE-WIDE.** It carries
a total `entry-files=` count across scopes the caller cannot name. That is
deliberate — it is the staleness guarantee the snapshot design rests on, and
scoping it would make "how old is this copy" a function of your allowlist — but
it is a residual count leak, recorded here rather than left to be discovered.

`identity=<name>` is an **additional** audit field; `token=<fingerprint>` is
unchanged and is still the only thing that can tell one holder's current
credential from its previous one.

🔴 **A bare legacy row is still valid, and any file containing one makes the
process shout on stderr at startup**, naming the count and the legacy
fingerprints. That is the migration (mapped rows land beside the old shared
token) and the rollback (put the one line back — no code change). Rotating a
MAPPED credential uses a second identity (`zach-prev`), not a second row naming
the same one: two rows claiming one identity with disagreeing allowlists have no
defined precedence, so they are refused.

### Rotating, and how you know it is safe to finish

🔴 **The audit line names the fingerprint of the token that MATCHED**, not the
one the server was configured with. That is the whole safety of overlap
rotation — without it, "nobody uses the old token any more" is a guess:

```
store-api audit ts=… ip=203.0.113.7 peer=trusted method=GET path=/api/v1/recall/x \
  token=dbb22a50030d auth=ok result=200 status=recalled
```

0. **Preflight, ONCE, before the first deploy of the version that added
   `MAX_SCOPE_CHARS`** — confirm no scope in the current token file is 43
   characters or longer.

   🔴 **RUN IT AGAINST THE DECRYPTED TOKEN FILE THE POD ACTUALLY LOADS — the
   live `subsystem-store-token` Secret — NOT against
   `clusters/gamma/apps/subsystem-store/secrets.enc.yaml`, which step 1 below
   names and which is sops CIPHERTEXT, not a token file.** Pointed at the
   encrypted file the command reads it happily and its verdict is meaningless
   in *both* directions: it can print nothing, which the "Expect no output"
   below then reads as a PASS over a file it never inspected — and it can
   FIRE. Measured against a representative sops-encrypted Secret: `- recipient:
   age1…` is three whitespace-separated fields whose third is 66 characters, so
   the command reported `line 11: scope 1 is 66 chars` for a file containing no
   scopes at all. Both answers are about the ciphertext's line shapes. The
   pipeline is written out in full here rather than cross-referenced (the
   plaintext recipe otherwise appears only in *Operating it*, ~290 lines up, in
   an unrelated context), and it never puts the plaintext on disk:

   ```bash
   kubectl -n subsystem-store get secret subsystem-store-token \
     -o jsonpath='{.data.token}' | base64 -d |
   awk 'NF>=3 {n=split($3,s,","); for (i=1;i<=n;i++) if (length(s[i])>=43) \
     print "line "NR": scope "i" is "length(s[i])" chars"}'
   ```

   ⚠ **The `awk` prints line numbers and lengths only, never a field**, so its
   output is safe on a shared terminal even though its input is credentials.
   ⚠ **POSITIVE CONTROL, because the expected result is silence** — pipe a row
   you know is too long through the same `awk` and watch it print, before
   trusting the empty answer:

   ```bash
   printf 'tok zach %s\n' "$(python3 -c 'print("x"*43)')" |
   awk 'NF>=3 {n=split($3,s,","); for (i=1;i<=n;i++) if (length(s[i])>=43) \
     print "line "NR": scope "i" is "length(s[i])" chars"}'   # must print
   ```

   Expect no output from the FIRST pipeline (the control above must print, or
   you have not established that this `awk` can say anything at all).
   🔴 **The failure mode is a STARTUP REFUSAL, not a reload
   refusal**, and the two are not interchangeable: a file that loaded before now
   lands on guard 10 (`invalid scope in token row on line L of T`), `main`
   prints it to stderr and returns `EXIT_CONFIG` **78**. On this deployment —
   `replicas: 1`, `Recreate` — that is a crashloop and a total read outage until
   a human edits the file, with no "REFUSED, still serving the old table" line
   to fall back on, because there is no old table at startup.

   Measured when the cap landed: the longest real scope on the live token file
   and in the served store is **33 characters**, against a cap of 42 — nine
   characters of headroom. The cap is not negotiable for that headroom (a
   charset check can never support "this cannot be a credential"), so the
   preflight is the whole mitigation.

1. `sops clusters/gamma/apps/subsystem-store/secrets.enc.yaml` — put the NEW
   token on the first line, keep the old one below it. Commit; Flux applies.
2. `kubectl -n subsystem-store exec deploy/subsystem-store-api -- sh -c 'kill -HUP 1'`,
   then **read the log for the verdict line it must have produced**:

   ```bash
   kubectl -n subsystem-store logs --since=5m deploy/subsystem-store-api | grep 'token reload:'
   ```

   🔴 **`--since`, NOT `--tail=N`, AND THAT IS NOT A STYLE PREFERENCE.** The
   audit stream and the reload verdict share **stdout**. On a pod answering
   requests, 20 lines can be under a second of traffic — so a `--tail=20` that
   ran a moment too late returns NOTHING for a reload that succeeded, and the
   paragraph directly below says an empty result means it did not happen. A
   time window costs nothing and cannot be outrun by the audit log.

   `token reload: LOADED 2 identities [<new>:legacy,<old>:legacy] (was 1 [<old>:legacy])`
   — every fingerprint in file order, each with its identity, and what it
   replaced.

   🔴 **THE EXIT CODE OF STEP 2 IS NOT THE RESULT. If no `token reload:` line
   appeared, the reload DID NOT HAPPEN — stop here and do not go on to step 3
   or 4.** `kill` reports whether the signal was *sent*, never what the target
   did with it, and the way this fails is silent rather than loud: the server
   is PID 1, and the kernel **discards** a default-action signal sent to a
   namespace's init from inside that namespace. So against an image that
   predates this feature — one with no handler installed — step 2 exits **0**,
   prints nothing, and reloads nothing. (Measured under `unshare --fork --pid`:
   PID 1 with no handler survived a SIGHUP from a child; the same program at
   any other pid was killed by it. An ordinary process would at least die
   loudly; PID 1 does not.) `token reload: REFUSED` is a different outcome and
   also a stop: the file did not parse, the previous table is still serving,
   and the line says which guard refused it.

   Replacing the pod still works and prints the same fingerprints as
   `token-ids=` on its startup line — it is no longer the only way, and it is
   the fallback when no verdict line appears.
3. Roll clients onto the new token. Watch the audit stream until the OLD
   fingerprint stops appearing:
   `kubectl -n subsystem-store logs deploy/subsystem-store-api | grep 'token=<old>'`
4. Only then delete the old line, commit, and SIGHUP again — **and confirm the
   retired fingerprint is GONE from the new `LOADED` list**:
   `token reload: LOADED 1 identities [<new>:legacy] (was 2 [<new>:legacy,<old>:legacy])`.

   🔴 **That list is the revocation receipt, and nothing else is.** A `LOADED`
   line still naming `<old>` means the process re-read a file that still
   contains it, and the credential you believe you retired is live. A request
   presenting it is only an ordinary 401 once it is absent here.

   ⚠ **A SIGHUP sent promptly after the secret changes can read the OLD file.**
   The token arrives on a projected secret volume, and the kubelet refreshes
   those on its own sync period — so `kill -HUP` immediately after Flux applies
   can re-read the previous contents and report a perfectly truthful `LOADED`
   for a file that has not been updated yet. Step 4's fingerprint check is what
   catches it; if `<old>` is still listed, wait and signal again. A pod replace
   never had this failure mode, because it always mounted the volume fresh.

Step 3 is the step that does not exist without step 2's fingerprint, and step 4
is the one people skip — a rotation that leaves the old credential live is not a
rotation. The whole sequence is exercised in-band by
`TestTokenSetAndOverlapRotation::test_a_ROTATION_end_to_end_old_still_works_then_stops`
and against the real process by `TestTheDeployedEntrypoint`.

### Reloading the token file — `SIGHUP`, and what it will refuse

The startup banner advertises it (`reload=SIGHUP`). `kill -HUP <pid>` re-reads
the token file **through the same `load_tokens` ladder** that ran at startup —
not a second parser — and swaps the result in only if every guard passes.

⚠ **The `sh -c` wrapper in step 2 is derived from the Dockerfile, not measured
against a running pod.** `CMD` is exec-form, so the server is PID 1; the image
installs no packages, so there is no `/usr/bin/kill` from `procps` and the shell
builtin is what actually sends the signal. The reload itself is exercised
against a real process by `TestSighupReloadsTheTokenTable`, which spawns
`server.py` and sends the real signal — the `kubectl` spelling above is the only
part of this that has not been run.

🔴 **Being PID 1 is also why step 2 must be verified by its LOG LINE.** A
default-action signal sent to a namespace's init from inside that namespace is
discarded by the kernel, so an image with no handler answers `kill -HUP 1` with
exit 0 and silence. Measured under `unshare --fork --pid`: PID 1 with no
handler survived; the same program at any other pid was killed by the same
signal. There is no exit code that distinguishes "reloaded" from "ignored" —
only the verdict line does.

🔴 **A parse failure on RELOAD does not take the server down.** The previously
loaded table keeps serving and the log says why:

```
token reload: REFUSED — the token source did not parse (ValueError: duplicate
identity 'alpha': …). NOTHING CHANGED: still serving the 2 previously loaded
identities [dbb22a50030d:legacy,07c358b5e95b:legacy]. Fix the file and send
SIGHUP again
```

🔴 **AND A REFUSAL NEVER QUOTES AN *UNVALIDATED* FIELD.** The two guards handed
one — the identity (field 2) and each scope (field 3) — describe it instead of
echoing it: `field 2 is not an identity (58 chars, fp=07c358b5e95b)`. That
matters because the field an operator gets wrong while installing a credential
*is* the credential, and this message goes to **stdout**, from a healthy
process, on every signal. The length and the fingerprint are enough to recognise
a mis-pasted token, and the fingerprint is the same `token_id` the audit log
prints, so the refused row can be tied to the `token=` id it will authorise
under once fixed. The row's line number is what locates it in the file.

**Both directions of the slip are covered, and they are covered by two different
mechanisms — a length CAP, not the charset:**

| the slip | field | why it cannot be misread |
|---|---|---|
| `<current> <new> alpha` — one field LEFT | identity | a token is `>= 43` chars, an identity `<= 32`, so it always lands on the identity guard |
| `<current> zach <new>` — one field RIGHT | scope | a scope is capped at `42` chars, deliberately below the same token floor |

🔴 **The second row is a fix, and the sentence above it was previously false.** A
token from the generator this file prescribes (`secrets.token_urlsafe(43)`) is 58
characters of `[A-Za-z0-9_-]` — which is exactly the scope charset. With no
length cap it passed validation and became a **scope name**: `<current> zach
<new>` loaded CLEAN, silently granting a credential nothing, and on the
duplicate-row shape the duplicate-token guard printed that scope — case-folded —
to stdout. Case-folding is not redaction. **A charset check can never support
"this cannot be a credential"; only a cap below the token floor can**, which is
why both rows above cite a number rather than a pattern.

Values that have **already passed** those caps *are* quoted — the identity and
the scope list both appear in the duplicate-token refusal. What makes that safe
is the CAP alone: both are bounded below the token floor, so neither can be a
credential this server would accept. `server.py`'s guard-11 docstring states the
same argument against the two constants that carry it.

🔴 **Do not extend "and it appears in every audit line" to the scope list — that
is true of identities only.** An audit line carries `identity=`, and it carries
the *requested* scope inside `path=`; a token's scope ALLOWLIST appears in no
audit line, and a scope the token was refused for appears nowhere at all. The
justification for printing it is the cap, not prior publication.

🔴 **At STARTUP the same file still exits 78, and the asymmetry is the design.**
On reload there is a working table to fall back to; at startup there is not, and
a process that came up serving no valid token would look healthy while answering
401 to everything. Do not "improve" the startup path to match this one.

What a reload is and is not:

| | |
|---|---|
| revocation | **yes** — a row removed from the file stops being accepted |
| addition, and scope changes | yes, in both directions |
| atomicity | the table is an immutable tuple, rebound in one assignment; a request in flight sees the whole old table or the whole new one |
| the env fallback (`$CAIRN_TOKEN`) | reloads to the same value — a process's own environment does not change under it. The file is the thing SIGHUP exists to re-read |
| `--store`, the proxy allowlist, the rate-limit knobs | **not** reloaded. Only the token table |

⚠ **The double dash is `server.py`'s and is not a typo for the single-dash spelling the
control-journal section below uses** — that section is the **Go** server's, and this one is
the oracle's. Measured: `server.py -store /tmp --port 0` exits **2** with
`error: unrecognized arguments: -store /tmp`, because `argparse` declares `--store`. A
consistency edit across the two sections is correct for one server and wrong for the other;
one was made and is retracted.

Why it matters here specifically: the deployment is single-replica (see the
`other`-row note above), so "restart the pod to change a credential" is a hard
read outage rather than a rolling one — and before this existed, a typo in the
secret turned that outage into an indefinite one, because the replacement
exited 78 and stayed down.

## The control journal — `$CAIRN_CONTROL_JOURNAL`

Only the **Go** server reads this, and only when the variable is set. It names an
append-only JSONL file holding the users, projects, memberships and scopes the
**session** backends (Supabase JWT, trusted header) resolve against; the machine-token
path above is untouched by it and keeps resolving against the token file.

| | |
|---|---|
| set, with a session backend configured | the journal is materialized before the listener accepts, and re-read on a 30 s timer |
| set, with **no** session backend configured | **refuses to start** — a journal nobody reads answers nothing while looking healthy |
| a session backend configured with this **unset** | **refuses to start** — the backends would otherwise resolve against the token-file projection, which holds no user any identity provider can name, so a verified sign-in authenticates and then reads nothing |
| unset, no session backend | exactly today's deployment, unchanged |
| written by | the `cairn-server` operator modes (table below), never by a pod route — nothing on a read path creates a user. `cairn-ui` appends to the same file when its `-control-journal` names it (shares, invitations, team links) |
| re-read by | the timer only. **Not** `SIGHUP`: that signal is the token file's, and it says so when it fires |

🔴 **IT MUST SIT ON A PERSISTENT VOLUME.** The file IS the user database. An `emptyDir`
— or a path under the image's own filesystem — loses every provisioned user on restart,
and the pod then comes up, warns that the journal holds no users, and refuses every
browser sign-in. `cairn-server -create-user` **creates the file if it is absent**, so a
typo'd path does not fail: it silently starts a second, empty journal that the running
pod is not reading.

### The operator modes

Every writing mode appends to the file `$CAIRN_CONTROL_JOURNAL` names and exits; none serves.
The ONE list of them, with where each is documented, is the top-level
[`README.md` § *Operator modes*](../README.md#operator-modes); `cairn-server -h` is the authority
on their flags. Two modes on one command line are refused (exit 78), never ranked.

### Running an operator mode against a deployed journal

A mode must run where `$CAIRN_CONTROL_JOURNAL` names the SAME file the running surfaces read.
Which pod that is depends on which pods mount the journal:

- **The store pod mounts it** (it was given a session backend and `CAIRN_CONTROL_JOURNAL`, the
  first row of the table above): `kubectl exec` into the store pod works — the store image
  carries `cairn-server`, and the variable is already set there.
- 🔴 **Only `cairn-ui` mounts it** (`-control-journal` on the volume the browser surface keeps
  its state on — the measured deployment): **`kubectl exec` into a running pod reaches no
  journal.** The store pod sets no `CAIRN_CONTROL_JOURNAL`, so every writing mode there refuses
  for want of it (exit 78 — measured for all seven modes by running the binary without the
  variable) — or, handed a path, `-create-user` creates a
  NEW journal at it and exits 0 while nothing ever reads it — and the UI image does not contain
  `cairn-server` (`flake.nix`'s `mkGoUIImage`: `contents = [ goUI ] ++ goServerTools`).

For the second case, what works is a **one-off pod on the STORE image that mounts the UI's journal
volume**:

```yaml
# operator-pod.yaml — every <…> is yours; nothing here names a real deployment
apiVersion: v1
kind: Pod
metadata:
  name: cairn-operator
  namespace: <ns>
spec:
  restartPolicy: Never
  # nodeName: <the UI pod's node>   # see "ReadWriteOnce" below
  containers:
    - name: op
      image: ghcr.io/<owner>/cairn-store-go:sha-<40-hex commit>   # the STORE image: it has cairn-server
      command: ["sleep", "900"]                                    # busybox; you exec the modes into it
      env:
        - name: CAIRN_CONTROL_JOURNAL
          value: /state/<journal file>       # EXACTLY the path cairn-ui's -control-journal reads
      volumeMounts:
        - { name: state, mountPath: /state }
        - { name: out, mountPath: /out }
  volumes:
    - name: state
      persistentVolumeClaim: { claimName: <the UI's state claim> }
    - name: out
      emptyDir: { medium: Memory }           # a token written here never touches a disk
```

```sh
kubectl apply -f operator-pod.yaml
kubectl -n <ns> wait --for=condition=Ready pod/cairn-operator
kubectl -n <ns> exec cairn-operator -- cairn-server -create-user …          # or any mode in the table
kubectl -n <ns> exec cairn-operator -- cairn-server -issue-credential \
  -principal usr_… -token-out /out/token                                     # never to stdout
kubectl -n <ns> exec cairn-operator -- cat /out/token | <your secret store's stdin>
kubectl -n <ns> delete pod cairn-operator                                    # the in-memory token dies with it
```

What each line of that is load-bearing for:

- **The STORE image, not the UI's.** Both run as the same uid (`serverUid` in `flake.nix`), so the
  journal's ownership is unchanged by the write.
- 🔴 **The path must be the one `cairn-ui` reads.** `-create-user` creates the file when it is absent,
  so a wrong path is not an error: it is a second journal nobody reads, and every command "works".
  Check the target first — `kubectl -n <ns> exec cairn-operator -- sh -c 'tail -c 400
  "$CAIRN_CONTROL_JOURNAL"'` should print the records you expect.
- **ReadWriteOnce means one NODE, not one pod.** The pod can mount the claim only where it is already
  attached, i.e. on the UI pod's node; if your scheduler does not put it there, set `nodeName`. Both
  processes may append at once: every append is one `write(2)` under an exclusive `flock`
  (`internal/control/filestore.go`), so `cairn-ui` keeps running.
- **`-token-out` to the in-memory `emptyDir`, never stdout.** The token exists once — the journal holds
  only its digest — and a token printed to a terminal is a token in every transcript of that terminal.
  `-token-out` creates the file at mode 0600 and refuses if it exists.
- ⚠ **`-create-user` and `-create-scope` warn when a scope name already exists as a directory under
  `-store`** — a check this pod cannot make, because it does not mount the store volume (a second
  ReadWriteOnce claim, usually on another node). Check the store root by hand before naming a scope.
- 🔴 **A new credential is honoured only after the listener's next authority refresh** — 30 s
  (`refreshInterval` in `cmd/cairn-ui/main.go`; `api.AuthorityRefreshInterval` on the pod), and every
  writing mode prints *"picks this up within 30s"*. **A request made before then is a 401, and a 401
  counts toward the per-client lockout** (default 5 failures → 900 s, `internal/netid/limiter.go`),
  so an agent that retries a fresh token in a loop can lock its own host out before the token is
  valid. Wait out the interval, then try once.

The procedures below show only the `cairn-server …` part; run each in whichever pod the list above
names for your deployment.

```sh
# create a user, their project, the owner membership and their scopes, in one batch
cairn-server -create-user \
  -provider supabase -subject <the IdP's own id> -email <display only> \
  -project <project name> -scopes <name>,<name>
```

Exit **0** = written (the ids go to stdout); exit **78** = nothing was written, and the
reason is on stderr.

**A user's display name** — what the audit line's `identity=`, every written bullet's ACTOR and
the browser's "signed in as" render — is the journal's answer: an operator-written
`display_name` if one exists, else the email, else `<provider>:<subject>`. Set it at creation
with `-display-name`, or later with one `user-renamed` record:

```sh
cairn-server -rename-user \
  -rename-user-id usr_… -rename-display-name <name>
```

The name is `[A-Za-z0-9]` then `[A-Za-z0-9._-]`, at most 32, and unique among users
case-insensitively — against every other user's current display AND every display another user
has released by a rename, since bullets and audit lines already written under it still read as
that person. No identity-provider claim ever reaches it. Why each rule exists (each one closes an
attribution-spoofing shape) is in `internal/control/user_display.go`.

⚠ **ROLL EVERY BINARY THAT READS THE JOURNAL — `cairn-server` AND `cairn-ui` — BEFORE WRITING
EITHER FIELD, AND THE TWO FIELDS FAIL DIFFERENTLY ON AN OLDER BUILD.**
- A `user-renamed` record is **refused whole** by an older build, as every unknown event kind
  is. An older `cairn-ui` on the same journal then keeps serving its last good model (stale),
  fails every share-flow or invite write (each re-replays the journal under the lock), and
  exits 78 on its next restart.
- A `-display-name` on `-create-user` is **silently ignored** by an older build: that field
  already decodes on other event kinds, so the older build replays the record and renders the
  email (or `<provider>:<subject>`). No refusal, two answers to "who is this" — the newer pod's audit line says the name,
  the older UI's header says the email. A rollback does the same.

⚠ **A scope's display name is the DIRECTORY name under the store root**, and creating the
record does **not** create the directory. Two scope records whose names fold alike —
`Quarry_Notes` and `quarry-notes` are one directory — are refused across the whole
journal, and refused within ONE `-scopes` list as well. A name that already exists as a
directory under `-store` is **warned about, not
refused**: nothing on disk says whether it is the directory you seeded for this person or
another tenant's, and the journal is append-only, so there is no undo. Read that warning
before you re-run the command.

**Adding a scope to a project that already exists** is `-create-scope`: ONE `scope-created`
record, nothing else. `-create-user` cannot do it — it creates a new user and a new project
every time it runs.

```sh
cairn-server -create-scope \
  -scope-project prj_… -scope-name <name>
# stdout, exit 0:  cairn-control: scope-created scope=scp_… name=<name> project=prj_… epoch=<n>
```

- `-scope-project` is the project's **id**, as `-create-user` printed it — not its name
  (project names are not unique). A value the journal does not hold is refused, and the refusal
  lists the ids it does hold beside their names.
- `-scope-name` is ONE name per run, stored as typed: `[A-Za-z0-9_-]` only, not folding to
  nothing (`___`), and free across the whole journal once folded — the same fold rule as
  above. ⚠ The character class is stricter than `-create-user -scopes`, which applies none.
- Exit **78** = nothing was written, the reason is on stderr.

🔴 **WHAT IT DOES NOT DO.** It creates **no directory** under `-store` — the record is
authority, not storage; an existing directory of that name is warned about as above, but
AFTER the record is written, so a refused re-run prints no such warning.
It issues **no credential**: every member of the project reaches the new scope at their role,
AND every holder of a live grant on the PROJECT — a share, a team link — reaches it at that
grant's verbs, through any credential that is not scope-narrowed. A project grant covers the
project's scopes as they are when it is read, so creating a scope widens every such grant. A
credential narrowed to other scopes does not, so narrowing one to it is a new
`-issue-credential -narrow-scopes scp_… -narrow-verbs …`. And it does not rename or remove a scope — nothing does.

`scope-created` is an event kind every build already replays, so only the binary that RUNS the
command has to carry `-create-scope`; an older `cairn-server` or `cairn-ui` reading the same
journal picks the record up on its next refresh.

**Taking one user out of one project** is `-remove-member`: ONE `member-removed` record. It reads
`-set-member`'s two id flags and takes no role (`-member-role` beside it is refused).

```sh
cairn-server -remove-member \
  -member-project prj_… -member-user usr_…
# stdout, exit 0:  cairn-control: member-removed project=prj_… user=usr_… role=<was> epoch=<n>
```

- Exit **78** = nothing was written: an id the journal does not hold, a user who is not a member
  of that project (also what a retry of a removal that already landed reads as), or the project's
  ONLY owner — promote somebody else to owner first.
- 🔴 **WHAT IT DOES NOT DO, AND PRINTS INSTEAD.** It revokes **no grant** and **no credential**.
  stderr lists every live grant that still reaches that project's scopes for the user — named
  directly, or through another project they are still in — one `NOT REVOKED grant=grt_… …` line
  each, and every live credential that still authenticates as them, one `STILL AUTHENTICATES
  credential=crd_…` line each (`-revoke-credential -credential crd_…` revokes one). No
  `cairn-server` command revokes a grant; the browser share flow's unshare does. When nothing
  remains, it says so in words rather than printing nothing.
- `member-removed` is an event kind every build already replays; running surfaces pick it up on
  their next journal refresh.

**Mapping a group for group federation** is `-map-group`: ONE `group-mapped` record, read only
by a pod with `$CAIRN_OIDC_GROUPS_CLAIM` set ([`internal/identity/README.md`](../internal/identity/README.md)
§ *Group federation*). `-unmap-group` writes ONE `group-unmapped` record naming the same key.

```sh
cairn-server -map-group \
  -group readers -group-provider <the pod's $CAIRN_OIDC_PROVIDER> \
  -group-object scp_… -group-verbs read
# stdout, exit 0:  cairn-control: group-mapped provider=… group=readers object=scope:scp_… verbs=read effective=read epoch=<n>
cairn-server -unmap-group -group readers -group-provider … -group-object scp_…
# stdout, exit 0:  cairn-control: group-unmapped provider=… group=readers object=scope:scp_… verbs=read effective=read epoch=<n>
```

- `-group-object` takes a scope id (`scp_…`) or a project id (`prj_…`); the kind is read from the
  prefix. 🔴 **A project object covers every scope the project gains LATER** — that is how a
  reserved admin group is made to reach everything without editing the map, and it is the thing to
  check before mapping one.
- 🔴 **Verbs above `read` are RECORDED but CAPPED.** `-group-verbs read,write` writes both into
  the journal, and a federated principal resolves to `read` only (`control.FederatedVerbCeiling()`):
  a federated write is answered `403 legacy-cannot-write` and writes nothing. The record is kept
  so a later build that can attribute a federated write needs no map rewrite. The success line
  prints both — `verbs=read,write effective=read` — and stderr names the verbs that have no
  effect. A set WITHOUT `read` (`-group-verbs write`) reaches nothing and is refused (78),
  nothing written.
- A federated request's audit line carries ` sub=… jti=… groups=…` after `status=` (the
  normalised claimed groups, `-` when none); no other line changes. A caller whose groups reach
  nothing is answered `scope-absent`, never 401.
- `-group-provider` must equal the API pod's `$CAIRN_OIDC_PROVIDER` (or its default); nothing can
  check that the two agree, and a mismatch is a mapping no token ever matches.
- Exit **78** = nothing was written: a missing flag, an object the journal does not hold, a group
  name outside `[a-z0-9-]{1,40}`, a verb that is not one, a second live mapping of the same key
  (unmap it first to change its verbs), an unmap of a key with no live mapping, or `-group-verbs`
  on an unmap.
- ⚠ **`group-mapped` and `group-unmapped` are NEW event kinds, and an older build refuses an
  unknown kind whole** — it would serve its last-known-good authority, or none on a cold start.
  **Roll every binary that reads the journal first** (`cairn-server`, `cairn-ui`, and any verifier
  that replays it), then write the first mapping.

### When the journal will not parse

Fail-closed, in both directions, and the two directions look nothing alike:

- **`-create-user`** exits 78 and passes the journal's own message through. A JSON parse
  error names the LINE (`journal line 3: …`); a line that parses but will not replay names
  the EVENT and the field instead. Nothing is written either way.
- **A restarting pod refuses to start** and stays down. The refusal is deliberate: an
  authority that silently drops the rows it cannot parse is one that revokes people at
  random.
- **A pod that is already up keeps serving**, on the last model it read successfully. The
  refresh failure is reported on stderr — **once** when it starts failing and **once**
  when it recovers, naming the journal and the parse error — so the state is visible
  before the next restart turns it into a crash loop. (Per transition, not per refresh: at
  the 30 s interval a line per failure is ~2,880 a day, which is how an operator learns to
  filter the stream this arrives on.)

The repair is by hand, and the journal is plain JSONL — one event per line:

```sh
# in the pod that mounts the journal (see *Running an operator mode against a deployed journal*)
sh -c 'tail -c 2000 "$CAIRN_CONTROL_JOURNAL"'
# a TORN last line is the expected damage: the volume filled mid-append, so the bytes
# before the newline landed and the rest did not. Truncate the partial line; every
# complete line before it replays.
```

Take a copy before editing. A line deleted from the middle is a user, a membership or a
scope deleted with it, and replay is the only thing that decides what the pod believes.

## Rate limit, lockout and the client address

| knob | default | env |
|---|---|---|
| failed auths before a lockout | 5 | `CAIRN_MAX_FAILURES` |
| window they must fall inside | 60 s | `CAIRN_FAILURE_WINDOW_S` |
| lockout duration | 900 s | `CAIRN_LOCKOUT_S` |

The `SUBSYSTEM_STORE_*` spellings of all three still work and warn once at startup; the
ledger and the removal anchor are `internal/envalias`, and the table a reader migrating
from them wants is in [`README.md`](../README.md).

A malformed value **exits 78** at startup rather than defaulting silently.

🔴 **The client is keyed on `CF-Connecting-IP`, and nothing else.** Cloudflare
overwrites it on every proxied request, which is the only reason it can be
trusted — and it stops being trustworthy the moment Cloudflare is not the sole
public ingress. `X-Forwarded-For` is never read: it is caller-supplied, so an
attacker keyed on it gets a fresh bucket per request *and* can lock out a third
party by forging theirs. Behind Cloudflare + Traefik the TCP peer address is the
gateway's for everybody, so keying on that is the mirror failure — one abuser
locks out the world.

### 🔴 …and the header is only read from a TRUSTED PEER

| knob | default | env |
|---|---|---|
| peers whose `CF-Connecting-IP` is read | **none — required** | `CAIRN_TRUSTED_PROXIES` |

`CF-Connecting-IP` is caller-supplied bytes. "Cloudflare overwrites it" is true
of a request that *arrived from Cloudflare* and says nothing about one that did
not — so before this setting existed, anything able to address the pod on 8102
(a pod in the cluster, a `kubectl port-forward`, a second IngressRoute) could
name a **third party** in the header, send five bad tokens, and lock that third
party out for fifteen minutes. The victim saw a 401 indistinguishable from a
wrong credential.

The rule is the standard reverse-proxy one:

```
client = CF-Connecting-IP   if the TCP peer is in the allowlist
       = the TCP peer       otherwise (and the header is not read at all)
```

That is enough. The property that matters is **a forged header must never name a
third party**, and bucketing the forger under its own address satisfies it
completely — such a caller can only ever lock out itself.

### 🔴 The value is NOT the address you would guess

In one real deployment it turned out to be the node's **`cilium_host` router
address** — and none of the three obvious candidates were right:

| candidate | what it actually is | right? |
|---|---|---|
| the gateway's **mesh/VPN** IP | what the gateway's proxy *listens* on — not what it connects FROM | ✗ |
| the node's Kubernetes **InternalIP** | the node's address on the LAN, not the address seen inside the pod | ✗ |
| the node's **`cilium_host` router address** | what the gateway's traffic is SNAT'd to on the way into the pod | ✓ |

**Derive it, do not guess it** — from inside the caller, which is the only
perspective that can be wrong in a way you would notice:

```bash
kubectl -n nebula exec ds/nebula-gateway -c nginx-proxy -- \
  ip route get "$(kubectl -n subsystem-store get pod -l app=subsystem-store-api \
                    -o jsonpath='{.items[0].status.podIP}')"
# 10.244.0.13 dev cilium_host  src 10.244.0.123
#                                  ^^^^^^^^^^^^ this is the value
```

🔴 **It is Cilium-allocated per node and nothing reconciles it.** A node rebuild
can hand out a different router address, and no controller will update this env
var. ⚠ **And the failure is SILENT** — requests are still served, just all
bucketed under one address, so `/healthz` keeps answering and the pod stays
Ready (see below). An earlier revision of this line said "loud and fail-safe",
which was true of the refuse-outright design this replaced and contradicted its
own cross-reference two sections down. A degradation that keeps the health probe
green is the anti-pattern this module names elsewhere; the only tell is
`peer=untrusted` in the log, and it is a manual step on a list nobody keeps.

### Rules on the value

* **There is no default and the process exits 78 without one.** A default would
  be a guess about somebody's network, and the only guess that keeps every
  deployment working is the permissive one — which is the defect itself.
* `0.0.0.0/0` (and `::/0`) is **refused**: the pre-fix behaviour spelled as
  configuration.
* **A prefix wider than `/24` (IPv4) or `/64` (IPv6) is refused too**, because
  refusing only `/0` inspects one entry in isolation: the two halves of the
  address space, each written as a `/1`, parse clean and together trust
  everything, and — the realistic mistake — a pod CIDR like `10.244.0.0/16`
  would hand the client identity to every pod in the cluster, which is exactly
  the attacker this setting exists to stop. List several narrower entries if you
  genuinely need a wide range.
* **Entries must be written in the same address family the peer arrives as.**
  `peer_address` unwraps an IPv4-mapped peer (`::ffff:10.0.0.1` → `10.0.0.1`)
  but the allowlist parser does not, so an entry spelled `::ffff:10.0.0.1` will
  **never match**. Fail-closed, so it is a config error rather than a hole —
  write `10.0.0.1`.
* A request from any other peer is **served normally, bucketed under the peer's
  own address**, and annotated `peer=untrusted` in the audit log. It is *not*
  refused: refusing was tried, and it broke the phase-1 acceptance procedure
  outright (`verify-byte-identity.sh` runs through `kubectl port-forward`, whose
  peer is `127.0.0.1`, not the allowlisted address) while turning one wrong
  address into a total outage that `/healthz` hid.
* `/healthz` is answered **before** any of this, so the kubelet probe (which
  comes from the node and sends no `CF-Connecting-IP`) is untouched.
* The startup line prints the allowlist, so "which peers may set the client
  identity" is readable out of a running pod.

**If the value is wrong**, every API request is served but keyed on the gateway's
address — so one client's failures can lock out the others, and every line says
`peer=untrusted`. That is the symptom to grep for; the pod stays Ready either
way, so the probe will not tell you.

⚠ **What it cannot do.** The pod sees whatever last hop connected to it — in
the gamma deployment the in-cluster gateway, never Cloudflare's own address.
So this proves *the request came through the gateway*, not *the request came
through Cloudflare*.

Narrowing who can occupy that hop is a NetworkPolicy's job — 🔴 **and that
NetworkPolicy is NOT DEPLOYED YET.** `gamma-infra`
`clusters/gamma/apps/subsystem-store/networkpolicy.yaml` exists only on the
unmerged branch of **gamma-infra #330**; on `trunk` that kustomization still
lists four resources (`namespace`, `pvc`, `secrets.enc`, `deployment`) and no
policy. Until #330 merges, **any pod in the cluster can address this pod on
8102** and the app-layer gate above is the only layer there is. Do not read this
paragraph as a compensating control that is already in place — and see that
file's header for why, even once it lands, the two layers overlap far more than
they compose.

An absent, unparseable or **duplicated** header **fails closed** for a TRUSTED
peer: a uniform 401, and nothing counted, because there is no bucket to count
into. (For an untrusted peer the header is never consulted, so its absence is
not an error.)

Every rejection is the same 401 on the wire — body, code and header set — and is
told apart only in the audit log's `status=` field. The full vocabulary, which is
what the Loki rules select on:

| `status=` | meaning |
|---|---|
| `unauthorized` | no/!wrong token, or a path outside `/api/v1/` |
| `no-client-ip` | absent, unparseable or duplicated `CF-Connecting-IP` — fails closed |
| `locked-out` | this client is serving a lockout |
| `lockout-triggered` | this request is the one that started it |
| `malformed-target` | a request target `urlsplit` could not parse |
| `malformed-request` | the request LINE itself was unparseable — no headers exist |
| `method-not-allowed` | a write verb from an authenticated caller (405, not 401) |
| `claims-refused` | **Go pod only, with a JWT verifier armed.** A signed token whose signature verified and which a claim-time check refused (`exp`, `nbf`, `iat`/max age, `iss`, `aud`, empty `sub`, not a claim set). **Not counted** toward the lockout. A role mismatch or an unknown subject is `unauthorized` and counted. `internal/identity/README.md` § *What a 401 means, and what the client lockout counts* |

On the Go pod, a line whose bearer token's signature verified also carries ` sub=… jti=…`
**after** `status=`; every other line is unchanged.

An error that discriminates is an enumeration API; a log that does not is a
post-mortem with no evidence.

🔴 **`peer=` is a SEPARATE field from `status=`, on purpose.**

| `peer=` | meaning |
|---|---|
| `trusted` | the peer was in the allowlist, so `ip=` came from `CF-Connecting-IP` |
| `untrusted` | **something addressed the pod directly** — `ip=` is the TCP peer and the header was never read |
| `-` | the request line was too malformed to establish either |

An earlier version of this feature spelled it `status=untrusted-peer` with
`auth=fail`. That put every `kubectl port-forward` — including the documented
byte-identity run — into the Loki auth-fail alert, which is how an alert gets
ignored. Reaching the pod directly is worth **detecting**; it is not an
authentication failure and must not be written as one. Grep it with
`{namespace="subsystem-store"} |= "peer=untrusted"`.

⚠ **A wrong PATH is not a failed AUTH and is not counted.** Only a request that
reaches the token check and fails it moves the lockout. Counting path probes
measured as a client holding the *right* token locking itself out with five
ordinary 404-ish requests. Volumetric probing is the Traefik and Cloudflare
layers' job; this layer is the only one that can see a wrong credential.

## Deferred, and why (not oversights)

- **Separate read/write tokens** — still deferred, and now for a different
  reason than "there is no verb". Authorization is per SCOPE, and a mapped
  row's allowlist governs both reads and writes; splitting the two would mean a
  second field on every row and a second thing to get wrong. What DOES gate
  writes today is identity: a BARE (legacy) token cannot write at all.
- **A CLI verb for writing** — LANDED, no longer deferred. The client (`cairn`,
  repo root) ships `append`, `put` and `create` as the write verbs' mirror
  image, with exit codes 6–9 disjoint from every read code; the API remains the
  contract, and the wrapper's own docstring is the client-side authority.
- **Backup CronJob, daily-commit CronJob** — the workbench copy is
  authoritative until criteria 8-10 land, so the PVC is a second copy, not the
  only one.
- **A `rotate-token` script** — still unbuilt, but its premise changed: the
  phase-2 wrapper whose existence was the reason to wait now exists, so the
  one-command rotation has a thing to live in. The procedure above remains four
  steps across a SOPS file and a `kubectl` signal. Stated here rather than
  claimed as done.

## History: why the (retired) dual-run gate's byte-identity was scoped to the UNCOMPRESSED tar

Moved out of `AGENTS.md` during a headroom eviction (the ceiling lives in
`tests/test_agent_instructions_weight.py`), because it is WHY a rule is what it is rather
than decision input for the next edit. The rule itself stays in `AGENTS.md`: do not add a
gate on the gzip bytes, and byte-diff the two archives when `internal/snapshot/paxtar.go`
changes.

🔴 **AND THE BYTE-IDENTITY GATE IS SCOPED TO THE *UNCOMPRESSED* TAR, BECAUSE GZIP IDENTITY
IS UNATTAINABLE — MEASURED, NOT ASSUMED.** Two independent reasons, so closing one does
not help. **Do not add a gate on the gzip bytes, and do not read this row as "nobody
looked"** — `wire.py` drops `Content-Length` on `/snapshot` and compares the extracted
tree for the same reason. ⚠ **But an extracted-tree comparison is ALSO what HID four PAX
header divergences**, because every POSIX reader prefers an extended record over the
ustar field it shadows. **Byte-diff the two archives when you change
`internal/snapshot/paxtar.go`** — the tree comparison structurally cannot see it.
