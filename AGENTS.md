# cairn — repository rules

<!-- The canonical agent-instruction file. `CLAUDE.md` is a one-line stub that
     imports this one (Claude Code does not read AGENTS.md natively); edit HERE,
     never there. -->

`cairn` is a small hosted store for per-subsystem engineering notes: a pod that serves
scoped, per-token-authorised entries, and a client that syncs a local cache and reads it.

## 🔴 THIS REPOSITORY IS PUBLIC, AND IT WAS EXTRACTED FROM A PRIVATE ONE

Every file here came out of a private monorepo whose comments narrated real incidents on
named hosts, and whose tests used real internal project names as fixture data. That content
was removed by hand. **The single most important property of this repo is that it stays
removed.**

**Never commit:**
- a hostname, host name, cluster name, or network name from any private deployment;
- a private IP (RFC1918 or CGNAT), or a real public IP belonging to someone's infrastructure;
- a real project, client, customer, repository or scope name — **fixtures must be synthetic**;
- a dated incident reference (`<a real date>: …`). Keep the mechanism, drop the particulars.
  Fixtures that genuinely need a date use an obviously-synthetic **year 2000** one, which is
  what `leakscan.py` allows and what makes its remedy unambiguous;
- captured text of any kind — anyone's messages, prompts, transcripts, or a model's summaries
  of them — however it arrives. A test needs the SHAPE; regenerate it synthetic.

🔴 **`tests/leakscan.py` runs in CI on every commit AND IT DOES NOT COVER ALL FIVE — know
which.** Credentials, private IPs, dated incidents AND hosts under the deployment's registrable
domains (`reachable-hostname`, UNBOUNDED) are gated in GENERAL. Only a CLOSED SET of digests
covers the REST of the project/scope/host class (`denied-identifier`): a name a scrub removed
cannot return, a NEW one is invisible until you add it. Captured text is gated by NOTHING; that
bullet is yours. Run it before you push:

```bash
python3 tests/leakscan.py            # scan the tree
python3 tests/leakscan.py --self-test # prove the gate is an instrument
```

🔴 **A clean run is not evidence until both its controls have been watched to work.** The
scanner therefore runs its own controls on *every* invocation and exits **2** — not 0 — if a
control misbehaves. Exit 2 means "could not vouch", never "passed". If you add a rule, add a
**realistic** negative control for it: a scanner that only recognises its own textbook
examples passes a real leak.

## Comments: keep the mechanism, drop the particulars

The comments here are unusually dense, and that is deliberate. Several guards exist because a
previous, plausible theory was measured **wrong**, and the retracted theory is written down so
nobody re-derives it. That is the most valuable thing in the codebase — keep writing them.

What survives extraction, and what does not:

- ✅ *"Printing a secret to stdout re-stages it in any transcript that captures the run."*
- ❌ *"…which forced a rotation on <date>."*
- ✅ *"`-e` follows the link and is false for a dangling symlink; without `-L` the write follows it."*
- ❌ any hostname, host name, client name, or cluster address.

State the **claim and its scope**, not the anecdote.

🔴 **AND THIS FILE HAS A BYTE BUDGET, ENFORCED RATHER THAN REQUESTED.** `CLAUDE.md` imports it, so
every session pays both before doing anything, and the prose rule above did not stop it quadrupling
in one session (the measured curve is in the test).
`tests/test_agent_instructions_weight.py` owns the ceiling and the working margin and prints WHAT to
evict and WHERE on failure. Never satisfy it by deleting a claim or narrowing a rule: history goes
to `tests/conformance/README.md` or a package README, which are read on demand and therefore free.

## Evidence rules

These are the house style, and they are why the guards here are worth trusting:

- **A test you have not watched FAIL proves nothing.** A regression test must be shown red on
  pre-change code; report the matrix. A guard pinning an invariant the bug never violated is an
  *invariant guard* — label it as one, do not count it as regression coverage.
- **Validate the instrument before reading its verdict.** A reassuring zero is
  indistinguishable from a harness wired to nothing. Feed it a case that MUST produce a
  non-zero count, watch the number move, and report the pair.
- **Read the content, not the exit code.** Count the runner's own result lines.
- **A comment is a claim too.** When you close a hazard, update the comment describing it as
  open.
- **One measurement is not a general claim.** If behaviour depends on a dimension, measure at
  ≥2 points and name them.

## Layout

| path | what |
|---|---|
| `cmd/cairn`, `internal/client`, `internal/doctor` | the CLIENT — every verb `cairn -verbs` prints; do not hand-list them here, a hand-list here silently omitted one for a whole phase |
| `cmd/cairn-server`, `internal/api` | the POD — stdlib-only, **DEPLOYED** (`cairn-store-go`) |
| `internal/report`, `internal/store` | the ONE renderer and the store loader, shared by pod and CLI |
| `server/` | the pod's OPERATIONS: `seed.sh` and `README.md` |
| `cmd/cairn-ui`, `internal/ui` | the BROWSER surface — BROWSE+SEARCH, gomponents, COOKIE SESSIONS, the SHARE FLOW, GitHub sign-in; **DEPLOYED**; 📄 its own README |
| `internal/depspolicy` | the ALLOWLIST and import BAN that replaced `vendorHash = null` |
| `internal/control` | P3: the ONE authz predicate the pod now authorises from, and `tokenfile/` (the token file, projected); 📄 its own README |
| `internal/identity` | P4: the ONE `Authenticator` (🔴 one backend BYPASSES auth on a DIRECTLY-reached pod; never default, refuses to start); 📄 its own README |
| `cmd/cairn-capture`, `internal/{capture,transcript,worker,plugins}`, `plugins/` | TRANSCRIPTS + PLUGINS: host capture, worker listener, the plugin API; `plugins/` is a NESTED stdlib-only module; 📄 their READMEs |
| `tests/` | the Python-run suites, `leakscan.py`, `conformance/` (the HTTP contract gate) |
| `flake.nix` | the client (`default`), the pod image, the UI, and the checks |

## 🔴 THE PYTHON IMPLEMENTATION IS RETIRED, AND WHAT IT LEFT BEHIND IS FROZEN

A Python client and a Python pod (the `cairn` script, `lib/`, `server.py`) were the ORACLE the
Go port was measured against, through the parity and dual-run gates. All of it is deleted
(Phase 5 of `claudedocs/plan-cairn-v1-event-log.md`; §6.3 there is the per-item disposition).
🔴 **What it RECORDED is kept as FROZEN CONTRACTS, recorded at `ec1b756`, pinned by digest, and
NEVER re-recorded from Go — that would make a test agree with itself:** the conformance goldens
with no `recorded_from` (`tests/conformance/README.md`), `internal/report/testdata/
reader_fixtures.json`, `internal/store/testdata/citation_ids.json` and `marker_oracle_sweep.json`.
A Go change that disagrees with one is a CONTRACT change, argued in review. Comments that say
"the oracle does X" describe history; `internal/pytext`'s fixture is NOT frozen (it records the
interpreter, which is still here).

```bash
go vet ./... && go test ./...            # the Go packages' own guards
tests/conformance/run_go.sh              # the HTTP contract gate: the corpus against the Go server
```

⚠ **A GREEN `run_go.sh` AND A GREEN `go test` ARE DIFFERENT CLAIMS, AND NEITHER IMPLIES THE
OTHER.** The corpus measures the SERVED HTTP contract over the bodies `requests.json` declares;
`go test` measures the renderer against the frozen reader fixture over shapes the corpus never
sends, and the decoding cases the corpus is structurally blind to. Read both.

🔴 **A RELATION WITH NO NON-5xx MEMBER IS A FAILURE** — two responses that both fail their own
golden still satisfy a relation BETWEEN them, so the bar is **one** real answer and the floor is
**500, not 400** (a 4xx refusal IS an answer). Why a printed caveat was rejected:
`tests/conformance/README.md`.

🔴 **A NEW GOLDEN IS RECORDED FROM GO AND HAND-REVIEWED** — `run_go.sh record <id>` stamps
`recorded_from: cmd/cairn-server` and refuses to overwrite any golden; a stamped golden is a
CHANGE DETECTOR, and its contract witness is a Go test with a literal expectation.

🔴 **THE RENDERER IS A LIBRARY, NOT A HANDLER.** `internal/report` holds `Recall`, `Search`,
`RecallReport.RenderText`, `SearchReport.RenderText` and `ExitFor` — plain values in, plain
values out, no `net/http` type in any signature, every error classifiable with
`errors.As`/`errors.Is`. `report.Reader` is the thin `Renderer` the pod hands to
`internal/api`; `internal/client` calls the functions directly. Pod and CLI run ONE renderer,
which is what makes byte-identity between them a property rather than a discipline.

🔴 **THE ROUTE SET IS A PUBLIC SURFACE AND IT HAS ONE DECLARATION: `api.DeclaredRoutes()`.** It
is checked against `tests/conformance/requests.json` in process
(`TestTheRouteLedgerMatchesTheConformanceCorpus`) and out of the built binary (`suite.py`
refuses to run without `--server-binary`), against the wiring at construction, against the
capability ledger by `tests/test_go_client_ledgers.py`, and against its own spelling by
`checks.go-server-declares-its-routes`. Adding a row to a dispatch table is adding an
internet-reachable endpoint; all of those move together.

🔴 **THE GO TOOLCHAIN IS PINNED, NOT INHERITED.** `go.mod` says 1.26, `flake.nix` uses
`buildGo126Module` (nixpkgs' default `go` is **1.27** against the pinned lock), and CI pins
`go-version: "1.26"`. (Moved 1.25 → 1.26 in 2026-12: nixpkgs removed `go_1_25`.) Move all three together or not at all. ⚠ `buildGoModule` with the
compiler in `nativeBuildInputs` is a NO-OP for the pin: it uses the `go` from its own scope.

🔴 **THE SERVING PATH IS STILL STDLIB-ONLY — the import BAN measures it, not
`vendorHash = null`, which is gone. See the dependency section below.**

## 🔴 THE CLIENT'S LEDGERS ARE READ OUT OF THE RUNNING BINARY

`cairn -verbs`, `cairn -exit-codes` and `cairn-server -routes` print the tables the
dispatchers are built from — PUBLIC surface, documented in `README.md`. They are read in
**two tiers**: `tests/test_go_client_ledgers.py` (the `go` CI job, which REFUSES on a skip —
the `tests` job has no toolchain, and a skip nobody counts is a pass), against
`testlib/capability_ledger.LEDGER`; and `checks.go-*-declares-its-*` (the `nix` job), against
hand lists `tests/test_capability_ledger.py` pins to the same ledger.

🔴 **THE EXIT-CODE MODEL IS A PRINTED CONTRACT AND THE `{0, 9}` OVERLAP IS DELIBERATE.** Read
outcomes `0`/`3`/`4`/`5`, writes `6`/`7`/`8`/`9`, usage `2` — a third bucket, not a read — and
`doctor`'s own `0`/`9`/`10`. Do not renumber the 9 to make it unique: it is unambiguous at every
call site (`doctor` never creates an entry, `create` never runs diagnostics), and renumbering
changes a contract the command PRINTS to remove a collision that was never a defect.

## 🔴 A THIRD-PARTY DEPENDENCY EXISTS NOW, AND `vendorHash = null` IS GONE

The refusal is `internal/depspolicy`: an allowlist failing on GROW *or* SHRINK, plus an
import ban over `cmd/cairn`/`cmd/cairn-server`'s graph. 🔴 **THE BAN KEEPS IT OUT OF THE
POD; THE ALLOWLIST CANNOT** — one entry is satisfied by a tree where `internal/api` imports
it on every route. A new module moves BOTH; only `internal/{ui,pgstore}` import one.
🔴 **STILL A BUILD FAILURE THROUGH NIX** (every Go package builds on
`mkGoModuleTests`) **— but a build refusal cannot be deleted and this one can**; only the `go`
job's `ok` floor notices, and only per PACKAGE. 🔴 **gomponents does NOT neutralise a URL
scheme**: hrefs go through `safeHref`, `Raw`/`Rawf` are AST-banned.
📄 `internal/depspolicy`'s package doc (the claim, ONCE); `internal/ui/README.md`.

## 🔴 THE BROWSER SURFACE: THE CLAIMS THAT BIND A NEXT EDIT

🔴 **THE COOKIE BACKEND IS THIRD OF FOUR IN `identity.Backends`: every HEADER-borne
credential is tried before the AMBIENT one**, so a bearer token beats a stale cookie.

🔴 **TWO CROSS-SITE GATES, BOTH DERIVED FROM THE METHOD (`stateChanging`) AND NEVER FROM A
ROUTE CLASS**: same-origin **before** auth, so it covers the PUBLIC sign-in row; then a
per-session CSRF token **after** auth, so the token gate is reachable rather than shadowed.
A class can only make a route LESS protected, so no gate may be derived from one.

🔴 **ENTRY STRUCTURE COMES FROM `internal/store`'s PARSERS — NEVER `internal/report`, NEVER
A NEW MARKDOWN READER.** README.

🔴 **THE SHARE FLOW ANSWERS "WHO HAS ACCESS TO THIS" FROM `control.Resolve`, NEVER FROM
`Model.Grants`** — authority arrives two ways, so a grant-row listing under-reports every
project MEMBER. 🔴 **`ReplicaHonesty` is pinned as a WHOLE NORMALISED STRING.** Both bind the
next edit; everything else about the flow — `Revocable`, `-control-journal`, why the
token-file deployment can show nothing — is in the README below, which is free to read.

📄 Everything else is free to read where it lives: `internal/ui/README.md` (phases A–G: every
decision, its RED proof, what each still cannot see) and `internal/identity/session.go` (the
session store's mechanics, and the two operator requirements that chose it).

## 🔴 SEVERAL INSTANCES: AN UNROUTED SCOPE REFUSES

Binding rules: **`internal/client/ROUTING.md`**. Read it before editing any routing path.

## Installing and building with nix

```bash
nix run   github:ZacxDev/cairn -- doctor       # the client, uninstalled
nix build github:ZacxDev/cairn#cairn-go        # the client by name — same store path as default
nix build github:ZacxDev/cairn#server-image-go # the pod image — published, and DEPLOYED
```

Consumers pin this flake as an input; **the version is the git revision** and is never written
down by hand. ⚠ There is no `#cairn` attribute any more — it was the retired Python client.

🔴 `packages.cairn-go` carries `gitMinimal` on its wrapper's `PATH`:
`internal/client/reposcope.go` invokes `git` by BARE NAME to derive a repo's scope, so a package
that did not carry its own answer would make `cairn recall` with no `--scope` fail differently on
two machines.

⚠ **A NIX SANDBOX PINS DIMENSIONS — ASK WHAT YOURS CANNOT HAVE BEFORE READING ITS GREEN AS
COVERAGE.** Every `*-declares-its-*` check has no store, token, network or cache-root HOME, so
each exercises a LEDGER and nothing about behaviour.

🔴 **THE POD IMAGE STATES NO CONTRACT OF ITS OWN.** `packages.server-image-go` DERIVES uid, port,
exposed port and env from `serverUid`/`serverPort`/`serverEnv`; a COPY is the hazard.
`tests/test_flake_go_image_runtime_contract.py` pins that it stays derived, that it carries
busybox and a `PATH` (`kubectl exec … tar` seeding and `kill -HUP 1` revocation need them), and
that its CA bundle is NAMED; `tests/test_server_deployment_defaults.py` pins the server's code
defaults against what a Deployment assumes, and the image env's absence of every name the rename
resolver reads. 🔴 **BOTH ARE STRUCTURAL CHECKS ON SOURCE AND BLIND TO LAYER CONTENTS** — that
blindness once shipped an image that started, passed health checks and served while every
documented operation against it failed. **Before swapping the deployed image, diff it for what
the tests cannot read.** The measured layer table and busybox applet surface are in
`server/README.md`; 🔴 **NO COUNT OF THE APPLET SET IS GIVEN HERE — four drafts gave one and all
four undercounted. Read it off `busybox --list` on the built image.**

🔴 **THE INTERPRETER IS PINNED, NOT INHERITED.** `flake.nix` uses `pkgs.python312` (the devShell
and the Python-driven checks) and CI pins `python-version: "3.12"`. Move both together.

## Naming

The project is **cairn**. 🔴 **THE ENVIRONMENT VARIABLES ARE RENAMED AND BOTH SPELLINGS
WORK.** `CAIRN_*` is the name; every `SUBSYSTEM_STORE_*` still resolves, the new name WINS,
and an old name that is present warns **once per process naming its replacement**. The ledger,
the resolver and the warning text are `internal/envalias` — ONE spelling since the Python
client's twin was deleted — pinned against literals by `tests/test_env_aliases.py`. **Never
open-code a fallback at a call site.** 🔴 **THE OLD ANCHOR IS MET AND THE ALIASES STILL WORK, BY
DECISION:** they were to stop being read when `packages.cairn` was retired; that happened, and
removing them is a BREAKING change for every deployment still exporting an old name, so it is
its own change, announced in `CHANGELOG.md`. The warning now names that announcement as the
window; `internal/envalias`'s package doc states the next step.

🔴 **THE LEDGER IS ARBITRARY `(new, old)` PAIRS, NOT A PREFIX RULE, AND IT CARRIES TWO
RENAMES.** The second is `CAIRN_SUPABASE_*` → `CAIRN_OIDC_*` over the JWT verifier's seven
settings — not a prefix swap at all, taken because that verifier never required a provider;
and two of the `SUBSYSTEM_STORE_*` pairs are not the mechanical swap either. **READ THE
LEDGER, NEVER INFER A PAIR FROM A RULE** — the per-pair reasoning and the spellings
deliberately NOT paired (a GoTrue redirect URL; two RETIRED secrets, where a pair would turn
a startup refusal into a working alias) are in `internal/envalias/envalias.go`'s package doc.

Other identifiers still read `subsystem_store` — `~/.config/subsystem-store/`,
`/run/secrets/subsystem-store/`, the report banner's `subsystem-recall:` prefix. Those are **accepted aliases**, kept so existing deployments do not need a coordinated
cutover; do not mass-rename them away without a migration path for people already running this.

## 🔴 CI runs on CI, not on this workstation

`.github/workflows/ci.yml` (leakscan, changes, tests, go, mutants, nix, uiaudit, pgtest)
is where a change is validated. Do **not** run the whole local
mirror to "reproduce CI" — the box is shared by every agent and the operator's
desktop, and a whole-suite run spins the disks and slows both. Whole-suite invocations are refused by the local agent tooling.

**A change-scoped subset is the local loop** — `python3 tests/leakscan.py --self-test`,
one harness directly (`tests/control_mutants.py`, `tests/conformance/run_go.sh`), or one
test module. The full suite is CI's.
