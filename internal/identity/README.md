# `internal/identity` — P4: who a request is, behind one interface

This is **P4** of `claudedocs/plan-cairn-control-plane.md` §E: identity as an interface
with three backends, all resolving to one `control.Principal`, with nothing downstream
branching on which produced it.

🔴 **IT DECIDES *WHO*, NEVER *WHAT*.** Nothing in this package narrows anything. A backend
answers "who is this", and the `control.Authorization` it carries is `control.Resolve`'s
answer, computed from the same model read and carried rather than recomputed. Adding a
scope check here would be the second implementation of visibility that
`internal/control/README.md` exists to forbid.

## The interface, and the two places it deliberately differs from the plan's sketch

The plan sketches:

```go
type Authenticator interface { Authenticate(*http.Request) (Principal, error) }
```

What shipped:

```go
type Identity struct {
    Principal   control.Principal
    Auth        control.Authorization
    Fingerprint string
}
type Authenticator interface { Authenticate(r *http.Request) (Identity, error) }
```

**Difference 1 — it returns the authority as well as the principal, in ONE value.**
`control.Principal`'s own comment forbids the sketch's shape: *"authentication and
authorization must come out of the SAME match, so no route can be authenticated against
one credential and authorised against another. `Authenticate` is the only constructor that
a server path may use, and it returns the Principal and the Authorization together."* An
interface returning the principal alone makes the server call `Resolve` afterwards — a
second read of the materialized model, which a refresh may have replaced between the two
calls. Returning one value closes that structurally rather than by discipline.

⚠ The authority field is `Auth`, not `Authorization`, and the reason is recorded beside
it: `tests/leakscan.py`'s credential rule matches `authorization` followed by twenty-plus
identifier characters, which a declaration of the shape `<the word> control.<the word>`
is. (Spelled with a placeholder here for the reason `claudedocs/handoff-cairn-control-plane.md`
records for the `dated-incident` rule: a note that instantiates the pattern it warns about
refuses its own file.) It
is a false positive, and it is fixed on this side because a credential gate's false
positives are the safe direction — the name it lands on is the one `api.request.auth`
already uses.

`Fingerprint` is the third field for a reason the sketch could not anticipate: once the
server no longer sees the bearer token, it can no longer derive the audit line's `token=`
value, so the backend that DID see it has to carry it.

**Difference 2 — the interface cannot live in `internal/control`, which the sketch's
placement implies.** That package's doc says it "deliberately stops at the library
boundary — nothing here imports `net/http`, opens a socket or knows a server exists".
`Authenticate(*http.Request)` is an `http.Request`. The interface lives here, one level
out, and `control` stays a library the CLI and the UI can link without a server.

## The three backends

| backend | credential | resolves by | fingerprint |
|---|---|---|---|
| `MachineToken` | a bearer token this pod minted | hashed lookup in `control.Cache` | `authz.TokenID`, 12 hex |
| `SupabaseJWT` | a Supabase session JWT | local signature check, then provider+subject → `control.User` | none (`-` in the audit line) |
| `TrustedHeader` | an upstream auth proxy's assertion | source check, then provider+subject → `control.User` | none |

`MachineToken` is a **move, not a rewrite**: every line was `internal/api`'s
`request.authenticate` before P4. P4's claim about the existing deployment is that it
behaves byte-identically, and rewriting the one path every deployed credential takes would
have made that claim about new code.

🔴 **A VERIFIED TOKEN FOR AN UNKNOWN USER IS A REFUSAL, NOT A SIGNUP.** The IdP vouches for
who somebody is; it says nothing about whether this instance has an account for them.
Just-in-time provisioning would make every read route a user-creation endpoint for anybody
with an account at the provider — which is self-serve signup, which is P6, and which brings
quotas, rate limits, abuse handling and deletion/export with it.
`TestAVerifiedTokenForAnUnknownUserIsRefusedRatherThanProvisioned` counts the users before
and after.

⚠ **ONE OPT-IN EXCEPTION, AND IT PROVISIONS NOTHING EITHER: group federation.** With
`CAIRN_OIDC_GROUPS_CLAIM` set, a verified token is never looked up as a user at all — it resolves
to a *federated principal* computed per request from its groups claim and the operator's group
map, and **nothing is written**. So the rule above still holds in the sense that matters (no read
route creates an account); what changes is that "unknown subject" stops being the question.
§ *Group federation* below; `TestAFederatedTokenReachesExactlyItsMappedGroupsAndWritesNothing`
counts the journal's bytes and epoch across a battery of authentications.

## 🔴 The trusted-header backend is a foot-gun built to refuse to fire

State the failure plainly, because everything else is shaped by it: **if the pod is
reachable directly, anyone who can open a socket to it can set the identity header and
become any user in this control plane.** Not "read one scope" — BE that user, at that
user's full authority, on every route, with the writes attributed to them. There is no
narrowing downstream that limits the blast radius, because downstream cannot tell this
principal from one that presented a credential. That is the design, and here it is the
hazard.

Four things stand against it:

1. **It is never the default.** `api.New` installs `MachineToken` and nothing else.
2. **It refuses to exist without an explicit proxy-fronted declaration** — a boolean whose
   only purpose is to be a sentence an operator had to write, deliberately NOT inferred
   from "a header name was configured".
3. **It refuses to exist without a source check**: a shared secret, or a verified TLS
   client certificate. A peer allowlist alone does **not** satisfy it.
4. **Every check runs on every request**, source before identity, and every failure is the
   same `control.ErrNoCredential` a wrong token gets.

### The construction ladder, and why the order is load-bearing

`TestEveryTrustedHeaderConstructionRefusalIsReachable` walks all six with a configuration
every rung above accepts, and asserts the **specific sentinel** rather than "an error
happened" — because a guard that dies because an earlier check rejected the input first is
a guard that has never run.

| rung | refusal | reached by |
|---|---|---|
| 0 | `ErrNoAuthority` | no control plane to resolve against |
| 1 | `ErrTrustedHeaderNotDeclared` | everything else perfect, `ProxyFronted` false |
| 2 | `ErrTrustedHeaderNoSubjectHeader` | declared, no header named |
| 3 | `ErrTrustedHeaderNoProvider` | declared, header named, no provider namespace |
| 4 | `ErrTrustedHeaderNoSourceCheck` | no secret and no client certificate — **and a peer allowlist does not count** |
| 5 | `ErrTrustedHeaderWeakSecret` | a secret below `MinProxySecretBytes` (32) |
| 6 | `ErrTrustedHeaderPeer` | a peer entry `netid.TrustedNetwork` refuses |

Rung 4 and rung 5 are two questions, not one: rung 4 asks whether the operator configured
any source check, rung 5 asks whether the one they configured is strong enough. That is
what makes rung 5 reachable at all.

🔴 **A PEER ALLOWLIST IS A SECOND LAYER, NOT A SOURCE CHECK.** The plan names "shared
secret or mTLS" for a reason: an address proves only that something occupying it sent the
request, and what can occupy an address in a cluster is a NetworkPolicy question, not an
authentication one. Accepting it alone would be exactly the "harmless because of where it
happens to be deployed" reasoning `internal/api`'s path-component guard refuses. The
battery carries `a-peer-allowlist-counts-as-a-source-check` because that is the realistic
wrong belief, not a textbook mutation.

### What an attacker reaching the pod directly gets

`TestAnAttackerReachingThePodDirectlyGetsNothing` runs a correctly-configured backend and
probes it, with a positive control first (a genuine proxied request resolves to the real
user, with real authority) so that no refusal below can pass vacuously. Nine request-time
rungs, each watched firing with its own message:

- the identity header and nothing else → the source check refuses **before the claimed
  identity is read at all**;
- a guessed secret → constant-time compare refuses;
- an appended secret (two values) → refused as duplicated, not matched on whichever copy
  is right;
- the right secret from the wrong peer → the allowlist refuses;
- an unparseable peer → refused;
- an appended subject → refused as duplicated;
- an unknown subject → refused, and no user is created;
- an empty or over-long subject → refused.

🔴 **AND THE ORDER IS PINNED AS A RELATIONSHIP.**
`TestTheSourceCheckRunsBeforeAnythingTheCallerClaimsAboutWho` sends a KNOWN subject and an
UNKNOWN one, both without the secret, and requires the two refusals to be **identical
strings**. Reading the subject first and checking the secret afterwards accepts the same
set of requests and is wrong about everything else: it would be an enumeration API for this
control plane's user list.

### The honest limit

🔴 **A SHARED SECRET IN A HEADER PROVES THE SENDER KNOWS THE SECRET, NOT THAT THEY ARE THE
PROXY.** Anything that can read the proxy's configuration, or capture one plaintext
request, can replay it. `netid`'s package doc makes the same point one layer down about the
client-IP header. `RequireClientCert` is the stronger rung and is the one to prefer where
mTLS is available.

## The JWT verifier, stdlib-only

**RS256 and ES256 — asymmetric only.** `crypto/rsa`, `crypto/ecdsa`, `crypto/ecdh` for
point validation, `encoding/json` + `math/big` for JWK parsing, `net/http` for the JWKS
fetch. No dependency was needed; `go.mod` still has no `require` block.

🔴 **HS256 SUPPORT WAS DELETED AND THE HS256 *REFUSAL* WAS STRENGTHENED, WHICH ARE TWO
CHANGES AND NOT ONE.** The first draft of this package also verified Supabase's LEGACY
symmetric option, from a secret an operator configured. That path is gone: no `AlgHS256`,
no `keyOct`, no `staticSecret`, no `resolverPair`, no `SupabaseConfig.Secret`, no
`CAIRN_SUPABASE_JWT_SECRET`. **Deleting the check along with the support would have been
the wrong simplification** — it is the whole of the algorithm-confusion attack — so
`symmetricAlg` refuses any `HS*` algorithm in `Verify`, ahead of the deployment's
allowlist, with its own sentinel `ErrTokenAlgSymmetric`.

🔴 **THE TOKEN'S HEADER SELECTS FROM THE CONFIGURED SET AND CAN NEVER WIDEN IT.** The
classic forgery is `alg: none`; the second classic one is `alg: HS256` against a deployment
that verifies with an RSA public key, where the public key — which the attacker has,
because it is public — becomes the HMAC secret. Both die on one rule, and the HMAC half is
now **unconditional rather than deployment-dependent**: one rule, one arm.

🔴 **BE HONEST ABOUT WHAT THE NEW GUARD BUYS, BECAUSE THE OVER-CLAIM IS THE TEMPTING
ONE.** It is the FIRST refusal an `HS*` token meets, not the only one. Measured by
deleting its call site and reading what answers instead — two refusals, both `ErrTokenAlg`,
both fail-closed:

| the deployment | what refuses with the guard gone |
|---|---|
| ordinary (JWKS only) | `accepts` — nothing puts `HS256` in `Algs` |
| one that explicitly accepts `HS256` | `KeySet.key`'s `algKeyType` lookup, two-valued, no entry |

`hashFor`'s lookup in `verifySignature` is a third backstop of the same shape that neither
configuration reaches, because the resolver refuses first. So what the guard buys is a
refusal with its **own name** — which a test can assert, and which makes a one-line
re-addition of a symmetric algorithm to `algKeyType` insufficient to reopen the hole.
`tests/control_mutants.py` carries `the-symmetric-algorithm-refusal-is-removed` for
exactly that: without the sentinel it would be an EQUIVALENT mutant, and reading it as one
is the mistake the row's `why` exists to prevent.

🔴 **AND THE TEST NO LONGER NEEDS TWO DEPLOYMENTS, WHICH IS THE OTHER THING THE DELETION
BOUGHT.** The old `TestTheAlgorithmConfusionForgeryIsREFUSED` had a JWKS-only arm that
**passed for the wrong reason** — `accepts` refused HS256 before any key resolved, so the
key/algorithm rule never executed, proven at the time by opening the hole on purpose and
watching that arm stay green. It needed a second, **mixed** arm (a JWKS *and* a legacy
symmetric secret) to reach the guard at all, and that configuration can no longer be
built. Today every arm reaches the guard, because the guard runs before the allowlist.
Six arms, each forging with the deployment's **own published key** as the HMAC secret,
each asserting `ErrTokenAlgSymmetric`: the RSA modulus, the EC public point, a deployment
that explicitly accepts `HS256`, `HS384`, `HS512`, and a lower-case re-spelling. Watched
to fail: with the `if symmetricAlg(alg)` block deleted, all six go red naming the
sentinel. The last three are there because the rule is a **prefix** rule, not a spelling —
a guard written `alg == "HS256"` passes the first three and fails those.

`TestNoConfiguredAlgorithmIsSymmetric` is the structural half and a different claim: no
entry in `algKeyType`, none in `hashFor`, and nothing `NewSupabaseJWT` configures, is a
shared-secret algorithm. It is what makes re-adding one LOUD rather than merely
ineffective.

Other rules worth naming:

- **`exp` is REQUIRED**, not merely checked-if-present. A token with no `exp` never expires.
- **`crit` is refused**, per RFC 7515 §4.1.11 — a verifier implementing no extensions must
  reject a token that names one.
- **NumericDate is parsed as an integer**, so `1e400` cannot become `+Inf` and compare as
  never-expiring.
- **`aud` decodes as a string OR an array**, and the configured audience must MATCH rather
  than the check being skipped when the claim is absent.
- **Leeway is bounded by `MaxLeeway` (2m) and refused rather than clamped** — a generous
  skew allowance is how a revoked session outlives its revocation.
- **An `oct` key in a published JWKS is dropped**, never parsed: a symmetric key in a
  public document is a secret everybody has. Belt to `symmetricAlg`'s braces now, rather
  than the only thing standing there.
- **A maximum token age is bounded but optional**, and a NEGATIVE one is refused at
  construction rather than read as zero — `checkClaims` tests `MaxAge > 0`, so zero means
  OFF and a negative value would silently disable a bound the operator configured.
- **A duplicate `kid` refuses the whole document**, because last-wins would make "which key
  verifies this token" depend on Go's randomised map order.
- **A token with no `kid` is refused when more than one key could verify it.** Trying every
  key until one works turns a rotation into permanent acceptance of the retired key.
- **RSA moduli below 2048 bits are dropped**; EC points are validated on the curve through
  `crypto/ecdh` before becoming a key.

## Wiring any OIDC provider — the operator contract

🔴 **THE VERIFIER IS PROVIDER-NEUTRAL, AND THE VARIABLES NOW SAY SO.** `SupabaseJWT` wears a
vendor's name and is an RFC 7519 verifier over a JWKS document: it requires a non-empty
issuer and audience, accepts a **closed** asymmetric algorithm set, and takes every
verification key out of a JWKS document you give it — a URL it fetches, or a local file it
reads (`CAIRN_OIDC_JWKS_FILE`, below). Nothing in `jws.go` or `supabase.go` branches on
who the issuer is; the Supabase URLs in this package appear only as examples in doc
comments. So the seven settings are **`CAIRN_OIDC_*`**, and a tenant points cairn at the IdP
they already run — Keycloak, Authentik, Dex, Zitadel, Okta, Auth0, or Supabase/GoTrue.

⚠ **THE GO IDENTIFIERS STILL READ `Supabase` (`SupabaseJWT`, `EnvSupabaseIssuer`,
`supabase.go`, `DefaultSupabaseProvider`), AND THAT IS A DEFERRED RENAME RATHER THAN A
DISAGREEMENT.** The variables an operator types are the contract; the Go names are internal
and move in their own change, because renaming a type, its file, its tests and its mutation
rows in the same commit as an operator-facing rename makes neither reviewable. Read the
constants' values, never their identifiers, when you want to know what to set.

### The three-way split, which is the part that is easy to misread

Twelve `CAIRN_SUPABASE_*` names existed. They are now three different things:

| group | names | what happened |
|---|---|---|
| the generic verifier | `JWKS_URL`, `ISSUER`, `AUDIENCE`, `PROVIDER`, `REQUIRE_ROLE`, `LEEWAY`, `MAX_AGE` | **renamed to `CAIRN_OIDC_*`.** Both spellings resolve; the new one wins; a deprecated one that is set warns once per process naming its replacement |
| the GoTrue sign-in flow | `CAIRN_SUPABASE_REDIRECT_URL` | **not renamed.** It configures the PKCE flow against GoTrue's own `/authorize` and `/token`, so it is honestly named for what it talks to. Read by `cmd/cairn-ui`, outside every ledger here |
| retired | `CAIRN_SUPABASE_JWT_SECRET`, `_JWT_SECRET_FILE` | **neither renamed nor ignored.** They named the legacy symmetric secret this build no longer verifies with; setting one is a startup **refusal** (`retiredEnv`) |

⚠ **THAT IS TEN NAMES, NOT TWELVE, AND THE CORRECTION IS WORTH MORE THAN A TIDY TABLE.**
Two names a reader may go looking for in the second group — `CAIRN_SUPABASE_AUTH_URL` and
`CAIRN_SUPABASE_ANON_KEY`/`_FILE` — **do not exist in this tree**. The first was declined
because `/authorize` and `/token` hang off the verifier's own issuer, and two places to name
one provider is a deployment that verifies tokens from one and starts sign-ins at another;
the second was drafted and deleted because it serves a hosted-project shape nobody here
runs. `internal/ui/README.md` carries both rulings. Anyone who counts twelve is counting a
name that was never implemented.

🔴 **THE RENAME GOES THROUGH `internal/envalias` AND NOWHERE ELSE**, so there is exactly one
definition of "which spelling is read" — `written` in `config.go`. The deprecation window
closes at the ledger's single `RemovalAnchor`. That anchor was `packages.cairn`'s retirement
(P8) — a wider promise than these pairs needed, and never a claim that the Python client read
them; P8 has happened, the aliases were deliberately kept, and the anchor is now a release
whose `CHANGELOG.md` entry announces their removal (`internal/envalias`'s package doc). The one place this package's resolver and `envalias.Value` deliberately part is
a **whitespace-only** current name, which is refused here rather than falling through to the
deprecated spelling — see `written`'s comment, and `oidcrename_test.go`.

### The contract, setting by setting

| variable | required | what it must be |
|---|---|---|
| `CAIRN_OIDC_JWKS_URL` | **one of these two** | the provider's JWKS endpoint, fetched on startup and on the refresh timer. With `CAIRN_OIDC_JWKS_FILE`, one of the only two sources of a verification key. Neither set is `ErrSupabaseNoKeys`; both set is `ErrJWKSTwoSources` |
| `CAIRN_OIDC_JWKS_FILE` | **one of these two** | an ABSOLUTE path to a JWKS document on local disk, read instead of fetched — see *A key set from a file* below. A relative path is `ErrJWKSFile`; a value that reduces to nothing is a refusal (`refuseBlank`), because read as unset beside a URL it would silently put the issuer back on the startup path |
| `CAIRN_OIDC_ISSUER` | **yes** | matched against `iss` **exactly**, as a string. Unset is `ErrSupabaseNoIssuer` |
| `CAIRN_OIDC_AUDIENCE` | no | matched against `aud`, which may be a string **or** an array; it must be present in it. Defaults to `authenticated` |
| `CAIRN_OIDC_PROVIDER` | no | **cairn's own namespace**, not the provider's — see below. Defaults to `supabase` |
| `CAIRN_OIDC_REQUIRE_ROLE` | no | refuses a token whose top-level `role` claim is not this string. Unset means **no role is required** |
| `CAIRN_OIDC_LEEWAY` | no | a Go duration, clock-skew allowance, in `[0, 2m]`. Unset is **zero** |
| `CAIRN_OIDC_MAX_AGE` | no | a Go duration; additionally refuses a token whose `iat` is older than it, regardless of `exp`. Unset or `0` means `exp` alone bounds the session |
| `CAIRN_OIDC_GROUPS_CLAIM` | no | the name of ONE top-level claim holding the caller's groups; turns **group federation** on (§ *Group federation*). Unset is off — today's behaviour. A blank value is refused; a nested path (`a.b`) is refused. A NEW name, with no `CAIRN_SUPABASE_*` spelling. 🔴 **`cmd/cairn-ui` refuses to start with it set** (`ErrGroupFederationOnBrowserSurface`): a federated principal is no journal user, and every browser flow is keyed on one |

🔴 **EVERY ONE OF THOSE IS PART OF A LEDGER, AND TOUCHING ANY ONE OF THEM ARMS THE BACKEND.**
A half-configured verifier does not come up quietly — it is `os.Exit(78)` in a crash loop
where an operator sees it. See *Configuration: a partial configuration REFUSES to start*
above, which is the rule, and the blank-policy section under it, which is what a value that
reduces to nothing means per setting.

🔴 **AN EMPTY ISSUER OR AUDIENCE IS REFUSED, AND THE REASON IS THE WHOLE POINT OF REQUIRING
THEM.** A verifier with no issuer accepts a token from **any** issuer whose signing key
happens to be in the key set — so the moment a key set is shared, aggregated, or served by a
gateway that fronts more than one realm, anybody with an account anywhere behind it is a
principal here. A verifier with no audience accepts a token minted for a **different
application at the same issuer**, which is the ordinary case: an IdP issues one signing key
and many clients. Both sentinels say so in their own text
(`ErrSupabaseNoIssuer`, `ErrSupabaseNoAudience`), and `checkClaims` refuses an empty
requirement a second time rather than comparing against it — because an empty requirement
compared against a claim **passes**.

### The accepted algorithm set is CLOSED: `RS256` and `ES256`

Those two, unconditionally, for every deployment. Not configurable, and the token's header
only **selects** from the set — it can never widen it.

- **`none` is refused** as "not in the configured set", which is the classic forgery.
- **every `HS*` algorithm is refused unconditionally**, ahead of the set check, by a PREFIX
  rule rather than a spelling — the second classic forgery mints a token under
  `alg: HS256` using the verifier's own **public** key as the HMAC secret.
- **nothing else is accepted**, including `RS384`, `RS512`, `PS256` and `EdDSA`. A provider
  signing with one of those does not work here and the refusal names the algorithm.

**So check your provider's signing algorithm before anything else.** If it is RS256 or
ES256 you are fine; if it is configurable, set it to one of those; if it is neither and not
configurable, this verifier cannot be used as it stands and widening `algKeyType` +
`hashFor` is the change to make (both tables, together, and
`TestNoConfiguredAlgorithmIsSymmetric` is what keeps that honest).

Other claim rules an operator can trip over, all of them refusals on a token that otherwise
verifies: **`exp` is required** (a token without one never expires); **`crit` is refused**
per RFC 7515 §4.1.11; **`sub` must be non-empty**; **a token with no `kid` is refused when
more than one key could verify it**; **a duplicate `kid` refuses the whole JWKS document**;
**RSA moduli under 2048 bits are dropped**, as are `oct` entries.

### 🔴 `CAIRN_OIDC_PROVIDER` IS CAIRN'S NAMESPACE, NOT THE PROVIDER'S — and it is a DATA key

It is the `provider` half of the `(provider, subject)` pair `Model.UserByProviderSubject`
resolves a verified `sub` with, so its value must **equal the string the matching
`control.User` rows were created under**. `cairn-server -create-user -provider <x>` writes
that string; this variable is what the verifier looks it up by. They are two halves of one
key and nothing in either program can check that they agree — a mismatch is a pod that
refuses one person's sign-in, with no error saying why.

Consequences, stated because each one bites:

- **the default is `supabase`**, and it stays that way deliberately: it is matched against
  rows operators have already provisioned, so changing the default would orphan every
  existing user. Set the variable if you want a different namespace; do not expect the
  default to follow the rename.
- **it is not the upstream social provider.** Somebody who signed in with GitHub and
  somebody who signed in with Google both arrive with a token from **your** IdP, whose `sub`
  is your IdP's user id. Keying on the upstream login would give one person two rows the day
  they link a second one.
- **one namespace per deployment.** There is one verifier and one value, so two IdPs at once
  is not a configuration this supports.

### `CAIRN_OIDC_REQUIRE_ROLE` reads a TOP-LEVEL `role` STRING, and most providers do not emit one

This is the setting most likely to be configured and silently unsatisfiable, so it is spelled
out rather than left to a decoded-claims surprise. `Claims.Role` is `json:"role"` — a
top-level **string**. It is not a nested lookup and not an array membership test, so:

- a provider that emits `realm_access.roles: ["…"]` (nested, and a list) does **not** satisfy
  it, and every token is refused with `role claim is not <x>`;
- a provider that emits `roles: […]` or `groups: […]` does not satisfy it either;
- a provider that can be configured to add a **top-level, scalar** `role` claim does, and
  that is the change to make at the provider rather than here;
- **GoTrue emits one natively** (`authenticated` / `anon` / `service_role`), which is the
  shape the field was written against — so the variable is provider-neutral and the *claim*
  it reads is not universally available. `internal/identity/jws.go`'s `Claims.Role` comment
  is the code-side half of this sentence.

**Leaving it unset is a real configuration, not a gap** — the ledger says so in its own
`unset` sentence — because the authorization question is answered by `control.Resolve`
regardless (see the limit below). The setting exists for the deployments whose IdP marks
anonymous sessions with a distinguishable `role`, which is the case it was written for.

### Two worked examples, neither of them Supabase

🔴 **THE VALUES BELOW ARE SHAPES, NOT A SUPPORTED MATRIX.** Nothing in this repository has
been run against any of these products — see *What this package structurally CANNOT see*,
whose first bullet says every key here is generated at test time. What makes them useful is
that every field is derivable from your own provider's discovery document, and the last step
is the same in both: **decode one real token** and read `iss`, `aud` and `alg` out of it,
because those three are what the verifier compares and no vendor documentation substitutes
for the bytes your IdP actually emits.

**Keycloak**, realm `engineering`, client `cairn`:

```sh
# from https://sso.example.test/realms/engineering/.well-known/openid-configuration
CAIRN_OIDC_ISSUER=https://sso.example.test/realms/engineering
CAIRN_OIDC_JWKS_URL=https://sso.example.test/realms/engineering/protocol/openid-connect/certs
CAIRN_OIDC_AUDIENCE=cairn          # ⚠ see the note below — this is the field to CHECK
CAIRN_OIDC_PROVIDER=keycloak       # and `-create-user -provider keycloak` to match
CAIRN_OIDC_LEEWAY=30s
CAIRN_CONTROL_JOURNAL=/var/lib/cairn/control.jsonl
```

⚠ **The audience is the field to check first on Keycloak.** An access token's `aud` is
whatever that realm's mappers put there, and a client's own id is **not** automatically among
them; if `aud` does not contain the value you set, every token is refused with
`identity: JWT claims refused: aud`. Decode a token; add an audience mapper if it is not
there. `CAIRN_OIDC_REQUIRE_ROLE` is best left unset here, for the reason in the section
above: Keycloak's roles are nested under `realm_access`/`resource_access`, not a top-level
string.

**Authentik**, an OAuth2/OIDC provider with application slug `cairn`:

```sh
CAIRN_OIDC_ISSUER=https://auth.example.test/application/o/cairn/
CAIRN_OIDC_JWKS_URL=https://auth.example.test/application/o/cairn/jwks/
CAIRN_OIDC_AUDIENCE=<the provider's Client ID>
CAIRN_OIDC_PROVIDER=authentik
CAIRN_OIDC_MAX_AGE=12h
CAIRN_CONTROL_JOURNAL=/var/lib/cairn/control.jsonl
```

⚠ **The trailing slash is part of the issuer string.** `iss` is compared with `==`, so
`…/o/cairn` and `…/o/cairn/` are two different issuers and one of them refuses every token.
Copy the `issuer` field out of the discovery document verbatim rather than retyping it.

**Dex, Zitadel, Okta and Auth0** take the same four fields from the same discovery document
(`issuer`, `jwks_uri`, the client id as the audience, a namespace you choose). Nothing about
them is special here, which is the point of the rename.

### 🔴 THE LIMIT, WHICH IS THE HONEST HALF: OIDC BUYS AUTHENTICATION ONLY

**Authorization stays `control.Resolve`'s answer, and nothing in this package narrows
anything.** Wiring your IdP does not make cairn multi-tenant-by-SSO. Specifically:

- **a verified token for a subject this control plane holds no user for is REFUSED, never
  provisioned** (with group federation off — with it on, no user is looked up and nothing is
  provisioned either; § *Group federation*). Your IdP vouches for who somebody is; it says nothing about whether this
  cairn instance has an account for them. Just-in-time provisioning would make every read
  route a user-creation endpoint for anybody with an account at your IdP.
- **a federated user with no grants is authenticated and sees nothing.** The token verifies,
  `Identity.Valid()` is true, the audit line names them — and the `control.Authorization` is
  empty, so every scope answers exactly as if it did not exist — **`refused equals absent`**
  is a relation the conformance corpus pins, and the caller cannot tell the two apart.
  Concretely: every read route answers `X-Store-Status: scope-absent`, every write route
  answers the not-found body, and on the browse surface it renders as **`No scope is visible
  to this credential`** (`internal/ui`'s wording, pinned by its own tests). That is not a
  misconfiguration; it is the default state of a newly provisioned user.
- **SSO group or role membership is NOT a scope grant — unless the operator opts in, and even
  then the claim only SELECTS.** By default nothing reads a `groups` claim, maps a role onto a
  project, or derives membership from a token. Project membership and scope shares live in the
  control journal and are written by `cairn-server`'s operator modes (the top-level `README.md`
  § *Operator modes* lists them), or through `cairn-ui`'s share flow and team links. The one
  exception is **group federation** (`CAIRN_OIDC_GROUPS_CLAIM`, § *Group federation*), a
  deliberate, opt-in reversal of this bullet whose trust statement is: **the issuer is trusted to
  assert group membership; the claim only selects among groups the operator mapped.** A token
  still cannot name a scope, a project or a verb, and a group nobody mapped reaches nothing.
- **so you still manage grants**, per user, after they exist. The IdP decides who may ask;
  cairn decides what the answer is.
- **and a configured journal is not optional once a verifier is armed.** An armed verifier
  with no `$CAIRN_CONTROL_JOURNAL` is a startup refusal
  (`ErrSessionBackendWithoutAuthority`), because the only other authority available is the
  token-file projection, whose one synthetic user no IdP can name — a pod that authenticates
  and then reads nothing. The two directions and their measurements are in the section after
  next.

⚠ **AND REVOCATION IS THE PROVIDER'S PROBLEM UNTIL `exp`.** This package holds no denylist:
a token stays valid until its own `exp` whatever your IdP does to the session behind it.
`CAIRN_OIDC_MAX_AGE` is the blunt instrument for that — it refuses a token whose `iat` is
older than the bound regardless of `exp` — and the authority side (what the principal may
do) is bounded instead by `control.Cache`'s refresh. Narrowing the token side properly is
P5/P6's, with a session store.

## Group federation — an opt-in mode in which the issuer asserts groups

🔴 **IT IS AN EXPLICIT REVERSAL OF "NOTHING READS A GROUPS CLAIM", OFF UNLESS CONFIGURED, AND ITS
TRUST STATEMENT IS ONE SENTENCE: the issuer is trusted to assert group membership; the claim only
selects among groups the operator mapped.** Set `CAIRN_OIDC_GROUPS_CLAIM` to the claim's name and
every token this verifier accepts is resolved by `control.ResolveFederated`:

- **who** — a *federated principal*, kind `federated`, id derived from `(provider, sub)` (stable
  across requests, naming no journal row), displayed `<provider>:<sub>` in the audit line;
- **what** — the union, over the token's claimed groups, of each live mapping's object at its
  verbs **capped at `read`** (`control.FederatedVerbCeiling()`; see the read ceiling below). The map is the control journal's `group-mapped` / `group-unmapped` records, written by
  `cairn-server -map-group` / `-unmap-group` and by nothing else. A mapping names a scope, or a
  **project** — which covers every scope the project gains later, so a reserved admin group mapped
  to a project reaches everything present and future without the map being edited;
- **how it went** — a `control.Federation` report on the authority (`Authorization.Federation()`):
  status `no-groups` (an empty claim), `groups-unmapped` (groups claimed, none mapped) or
  `mapped`, plus the claimed groups split into mapped and unmapped. It is data about the caller's
  OWN claim, so serving it to them is a self-view, not an enumeration of the map.

What bounds it, each structural rather than documented:

1. **The claim selects; it never names a scope, project or verb.** A token can claim a group,
   and an unmapped group contributes nothing. ⚠ **But two things in a token are the issuer's
   text, not one: the groups AND `sub`.** In this mode `sub` names the principal — it is the
   `identity=<provider>:<sub>` of every audit line — and nothing in this control plane vouches
   for it. So an issuer that lies can claim a group the caller is not in (reaching that group's
   mapped objects and no others) AND can put any subject's name on those reads in the audit
   trail. Both are bounded by the read ceiling: it reaches only what its claimed groups map to,
   and can write nothing under anybody's name.
2. **Nothing is written on a read.** No user, no membership, no grant: the principal exists for
   one request. That is why this is not the self-serve signup § *A verified token for an unknown
   user is a refusal* forbids.
3. **A malformed claim refuses the token WHOLE, never partially.** Absent, `null`, not an array, a
   non-string member, a name outside `[a-z0-9-]{1,40}`, or more than 64 distinct names: each is a
   refusal (the uniform 401 on the wire). An empty array is how an issuer says "no groups"; it
   authenticates and reaches nothing. Duplicates are folded, not refused.
4. **One function decides.** `ResolveFederated` expands objects with the same `addObject` `Resolve`
   uses for a grant, and the matrix test pins federated rows beside the user rows over one model.

🔴 **THE READ CEILING: A FEDERATED PRINCIPAL READS, AND NEVER WRITES.** `-map-group` records
whatever verbs the operator writes — `write` and `admin` included — and `ResolveFederated`
caps every mapping at `read` as it folds it in (`control.FederatedVerbCeiling()`). The cap lives
there, not in `Narrow`, because `Narrow` is a credential's narrowing and every principal passes
through it. A federated `POST`/`PUT` is therefore answered exactly as any principal holding the
write verb nowhere is — `403` with `X-Store-Status: legacy-cannot-write`, nothing written — and
that is an authorization answer after a successful authentication: never a 401, never counted
toward the lockout. **Why:** every written bullet carries an attribution trailer whose actor
class (`internal/write`'s `attributionActorClass`, `[a-z0-9][a-z0-9-]{0,31}`) cannot spell a
federated display `<provider>:<sub>`; measured without the cap, a federated write landed with a
trailer the grammar reports as malformed, and a re-post of the same text from a second session
appended a duplicate instead of answering `duplicate`. **CLOSING CONDITION for federated
writes:** an actor class (and the matching strip, pinned against the oracle) that can express a
federated principal, plus a write test showing a federated bullet with a PARSEABLE trailer and
an idempotent re-post — then, and only then, the ceiling may be raised.

🔴 **THE ISSUER MUST EMIT GROUP NAMES IN `[a-z0-9-]{1,40}`, AT MOST 64 OF THEM.** An
off-the-shelf groups claim — mixed case (`Engineering`), a path (`/team/x`), an email address
— is not in that alphabet, and one such name refuses the WHOLE token, which is a 401 COUNTED
toward the client lockout: every caller behind the issuer's egress address shares that bucket.
Configure a mapper or transform at the issuer so the claim carries names in the alphabet.

🔴 **THE ISSUER MUST ALWAYS SEND THE CLAIM.** A missing groups claim refuses the token; an
empty array is the only way to say "this caller has no groups". The two are kept apart on
purpose: a misnamed `CAIRN_OIDC_GROUPS_CLAIM`, or an issuer that stopped emitting it, would
otherwise authenticate every caller and show them nothing — a pod that looks healthy and
answers nothing — where a refusal is loud.

### What a 401 means in federation mode, and what the lockout counts

**Every verified token resolves to a principal**, so no 401 is an authorization answer. The
only 401s left are:

- a token-verification failure — signature, key, algorithm, a malformed token, or a
  claim-time check (`exp`, `nbf`, `iat`/max age, `iss`, `aud`, an empty `sub`);
- a `role` mismatch, where `CAIRN_OIDC_REQUIRE_ROLE` is set;
- a **malformed or missing groups claim** — **counted** toward the client lockout: an issuer
  that signs for self-registered users hands out genuine tokens with any claim shape for
  free, so it is guessing surface the limiter exists for;
- the client lockout itself;
- the transport refusals that come before authentication (no client address from a trusted
  peer, a path outside `/api/v1/`, an unhandled method, an unparseable request).

🔴 **AN EMPTY AUTHORITY IS NEVER A 401.** A `no-groups` or `groups-unmapped` caller
authenticates and gets the visibility answers — `X-Store-Status: scope-absent` on a read,
the not-found body on a write — exactly as a scope that does not exist.

**The lockout an issuing service must stay under** is `internal/netid`'s, keyed on the client
IP after trusted-proxy resolution, so every caller behind one egress address shares it:
`netid.DefaultMaxFailures` (5) failures inside `netid.DefaultFailureWindow` (60 s) lock the
address out for `netid.DefaultLockout` (900 s); each is overridable (`CAIRN_MAX_FAILURES`,
`CAIRN_FAILURE_WINDOW_S`, `CAIRN_LOCKOUT_S`). A service minting tokens for many members from
one address should stop after fewer consecutive 401s than `DefaultMaxFailures` and back off
for at least the window, so a fault on its side cannot lock everyone behind it out.

### The audit line of a federated request

A federated request's line carries, appended after `status=` and in this order, ` sub=`
and ` jti=` (the verified token's own, `-` when absent) and ` groups=` — the NORMALISED
claimed groups (validated, deduplicated, sorted) comma-joined, `-` when the caller claimed
none. `groups=` is written only when the authority came from `ResolveFederated`, so every
non-federated line — machine token, unauthenticated, a refused token — keeps its shape. The
values pass through `auditField`, and a group name cannot carry a space, a comma or a newline
in the first place, so it cannot forge a field or a line
(`TestAGroupNameCannotForgeAnAuditField`).

🔴 **THE MODE IS ONE PATH FOR EVERY TOKEN FROM THE VERIFIER, NOT A FALLBACK.** With it on, a token
whose `(provider, sub)` matches a journal user still resolves FEDERATED — the user's memberships
and grants are not consulted through this verifier. "A known user first, else federate" was
rejected: one subject would have two authorities that switch the day an operator runs
`-create-user`, with nothing on the wire saying which answered. `cmd/cairn-server` announces the
mode at startup and WARNS with the count of journal users under the same provider namespace
(a warning, not a refusal: a refusal would make the pod's availability depend on a journal row,
and could only ever be a claim about the journal at startup). Pinned by
`TestFederatedModeIsOnePathAndDoesNotConsultAJournalUser`, whose mode-off arm is the positive
control.

⚠ **WHAT IT DOES NOT DO, YET.** No federated writes (the read ceiling above, with its closing
condition). The `Federation` report is served to its OWN caller by `GET /api/v1/whoami`
(`internal/api/whoami.go`): the status, the mapped/unmapped split of the caller's claimed
groups, and the scope names it reads — nothing about the map or any other principal. A
federated write is a separate change. And `-group-provider` must equal `CAIRN_OIDC_PROVIDER`, which nothing can check —
the same two-halves-of-one-key caveat as `-create-user -provider`.
## 🔴 What a 401 means, and what the client lockout counts

**A 401 from the API pod means only that the request did not authenticate, or that the
client is locked out.** It is never an authorization answer: once a principal has
authenticated, an empty or narrow authority is answered with the visibility answers —
`X-Store-Status: scope-absent` on a read, the not-found body on a write, refused equals
absent — and never with a 401. (The one non-404 authorization answer is the `403
legacy-cannot-write` a bare legacy token gets on a write route.) Every 401 is the same
code, body and header set; which reason it was is in the audit line's `status=` only
(`server/README.md` lists the vocabulary). Besides a refused credential and the lockout,
the 401 set also covers transport refusals that come before authentication: no client
address from a trusted peer (`no-client-ip`), a path outside `/api/v1/`, an unhandled
method, and an unparseable request.

**In user mode** (no group federation armed), a verified token for a subject this control
plane holds no user for, and one whose `role` is not `CAIRN_OIDC_REQUIRE_ROLE`, are **401
and COUNTED**. They are authentication refusals — no principal exists for them — not
policy. **In group-federation mode** (a separate, opt-in change), every verified token
resolves to a principal, so the only 401s left are token-verification failures (including
the claim-time checks below), a `role` mismatch where `CAIRN_OIDC_REQUIRE_ROLE` is set, a
malformed groups claim (**counted**), the lockout, and the transport refusals above.

### The lockout, read from `internal/netid/limiter.go`

| parameter | value | constant / setting |
|---|---|---|
| failures that start a lockout | **5** | `netid.DefaultMaxFailures`, overridden by `CAIRN_MAX_FAILURES` (`netid.EnvMaxFailures`) |
| window they must fall in (sliding) | **60 s** | `netid.DefaultFailureWindow`, `CAIRN_FAILURE_WINDOW_S` (`netid.EnvFailureWindow`) |
| lockout duration | **900 s** (15 min) | `netid.DefaultLockout`, `CAIRN_LOCKOUT_S` (`netid.EnvLockout`) |
| the key | the **client IP** after trusted-proxy resolution (`netid.ResolveClient`): the client-IP header from an allowlisted peer, else the TCP peer | — |

- The failure that reaches the count is itself answered `lockout-triggered`; every request
  from that key during the lockout is answered `locked-out` **before its credential is
  read**, so even a valid credential is refused. Both are the same indistinguishable 401.
- **A success does not forgive a streak** (`RateLimiter.RecordSuccess` is a no-op): only
  the window ageing a failure out reduces the count. A `locked-out` answer is not itself
  counted, and the count starts empty when a lockout ends.
- **For a service calling on many users' behalf from one address:** every caller behind
  that address shares the bucket. Stop calling after a small number of consecutive 401s —
  fewer than `DefaultMaxFailures`, e.g. two — and back off for at least the window, so that
  a fault on your side (a bad signing key, a wrong `aud`) cannot spend the bucket and lock
  everybody behind the address out for `DefaultLockout`.

### The one refusal that is NOT counted: a claim-time check on a verified token

A signed token whose **signature verified** under a key in the configured set, and which a
**claim-time** check inside `verifyToken` then refused, is **not counted**. It is answered
with the same uniform 401 and audited `status=claims-refused`.

| refusal | counted toward the lockout |
|---|---|
| signature verified, then `exp` (past or absent), `nbf`, `iat` (future, or older than `CAIRN_OIDC_MAX_AGE`), `iss`, `aud`, an empty `sub`, or a payload that is not a JSON claim set | **no** — `claims-refused` |
| signature verified, `role` is not `CAIRN_OIDC_REQUIRE_ROLE` | **yes** |
| signature verified, subject unknown to this control plane | **yes** |
| signature verified, malformed groups claim (group federation, a separate change) | **yes** |
| a signature that does not verify (including a rotated key under a reused `kid`) | yes |
| a `kid` the verifier holds no key for | yes |
| a refused algorithm (`none`, any `HS*`, anything not RS256/ES256) | yes |
| a malformed token, a `crit` header, a non-JWT `typ` | yes |
| a wrong machine token, an unknown credential of any other kind | yes |
| a claim-time refusal sent **beside** a proxy identity or secret header | yes — see below |

**What this covers, and what it does not.** It covers faults that make every genuine token
fail at once: a **clock skew** between this pod and the issuer, and an **issuer or audience
misconfiguration** (an `iss` or `aud` mismatch). Counting those locked every caller behind
one egress address out for `DefaultLockout`, stretching the fault past its fix. ⚠ **It does
NOT cover a key rotation**: a token signed by a key the verifier does not hold fails the
signature, never reaches the claim checks, and is counted. ⚠ **It deliberately does NOT
cover a role mismatch, an unknown subject or a malformed groups claim**: those are decided
after `verifyToken`, and against an issuer that signs for self-registered users anybody can
obtain a genuine token naming a subject, role or group set this pod does not accept — so
those refusals are the guessing surface the limiter exists for.

**Why the uncounted arm searches for nothing.** Reaching it requires a genuine token over a
trusted key; what it varies is time or the issuer's own `iss`/`aud`, which are not secrets.

🔴 **THE DECISION IS MADE FROM A FLAG, NEVER FROM AN ERROR'S TEXT.** `verifyToken` sets
`verified` in exactly one place — beside `verifySignature`'s success — and
`VerifiedClaimsRefusal` has one constructor, called only from
`SupabaseJWT.AuthenticateToken` when `verifyToken` returned verified AND an error.
`internal/api` asks `errors.As` for that type. Its `Error()` is the wrapped refusal's
sentence unchanged, and `Unwrap` keeps `errors.Is(err, control.ErrNoCredential{})` true.

🔴 **AND THE CHAIN LETS IT STAND ONLY WHEN NOTHING ELSE WAS PRESENTED.** Without that, one
genuine expired token sent as the bearer would carry an uncounted stream of guesses at a
proxy secret or identity header on the same request. So `Chain` returns a
`VerifiedClaimsRefusal` only when every other backend either reads the same bearer
(`MachineToken`, `SupabaseJWT`) or marked its refusal **absent**. Only the trusted-header
backend marks itself absent (neither its identity header nor its secret header was sent),
and that mark is the load-bearing half: without it a pod with a proxy backend armed would
count every claim-time refusal. Its rung order and sentences are untouched. The cookie
backend does **not** mark itself — no chain whose refusal `internal/api` reads carries one
— so a chain with a cookie backend never lets the verified refusal stand (fail-closed,
pinned by a test).

**Mixed streams:** a `claims-refused` request records no failure, so four bad signatures, any
number of claim-time refusals, then one bad signature is a lockout on that fifth bad
signature. Tests: `internal/api/lockout_claims_test.go` (the seam, with bad signatures,
role mismatches and unknown subjects as counted arms in the same harness) and
`internal/identity/verifiedrefusal_test.go` (which refusals carry the mark, and the chain).

⚠ **`cmd/cairn-ui` is not changed and does not need to be.** Its browser surface counts
failures only on the credential sign-in form (a machine token, never a JWT) and its OAuth
callback deliberately does not count; its listeners (`internal/clientapi`,
`internal/worker`, `internal/presence`) accept machine tokens only.

### The audit line's `sub=` and `jti=`

A request whose bearer token's signature verified — authenticated, or `claims-refused` —
gets two fields **appended after `status=`**: `sub=` and `jti=` from the signed token (`-`
when absent; a non-string `jti` reads as absent rather than refusing the token, since it was
ignored before). Every other line is byte-identical to before, which is what kept the
retired `tests/dualrun/`'s line-for-line comparison with the oracle unmoved. Values pass through
`auditField` (a space becomes `_`, a control character `?`), so a value cannot forge a field
or a line.

## The IdP outage, measured by killing the dependency

`TestAnIdentityProviderOutageDoesNotStopAnAlreadyIssuedSession` is four claims:

1. **the positive control** — a fetch happened at all, so every zero below is a fact about
   the hot path rather than about a counter wired to nothing;
2. **zero network on the hot path** — 25 verifications, 0 further requests, reported as the
   pair;
3. **the promise** — the listener is CLOSED (not slowed), and an already-issued session
   still verifies;
4. **the outage is visible** — a refresh now fails, the serving key set is unchanged,
   `FetchedAt` does not move, and `Status()` says `failing=true`.

`TestAnAuthorityOutageDoesNotStopAnAlreadyIssuedSession` is the same claim about the
**other** dependency — the control plane behind `control.Cache` — because they fail in
different places and measuring one says nothing about the other.

⚠ **AND THE HONEST COST, INHERITED FROM `control.Cache` AND STATED IN THE SAME WORDS: A
ROTATED-OUT KEY KEEPS VERIFYING UNTIL THE NEXT REFRESH.** No arrangement makes that false
— a cache that asked the provider whether it was stale would be making exactly the call the
outage is supposed to survive. The lag is **bounded** by `DefaultJWKSInterval` (10m) and
**reportable** by `Status`.

🔴 **A FAILING KEY SET IS NOT ASKED AGAIN ONLY EVERY INTERVAL, AND EVERY FAILURE IS LOGGED.**
While the last attempt failed — or no fetch has ever succeeded — `KeySet.Run` retries on a
backoff from `jwksRetryMin` (5s, doubling, capped at the interval; reset by the first success),
and writes one line per failed attempt plus one when a success ends the failing run, through the
`logf` its caller passes. Before this, the loop ticked every interval and discarded the error, so
a key set whose first fetch failed was silent and unarmed for one to two intervals after its
provider came back. Why every failure rather than only the transition: `KeySet.Run`'s comment.
Pinned by `jwksrun_test.go`, which records the waits `Run` asks for rather than sleeping them.

⚠ **"REPORTABLE" IS THE WORD IT EARNS, NOT "REPORTED".** No deployed program prints
`KeySetStatus`, for the same reason nothing prints `control.Staleness`: the one place to
put it is `cmd/cairn-server`'s startup banner, which the retired `tests/dualrun/harness.py`
compared between the two servers, so a Go-only field there would have moved a gate. That gate
went with the Python oracle; the render is simply unbuilt. **CLOSING CONDITION:** the same
one `internal/control/README.md` states — a render (a `doctor` section, a status route, or a
banner field) an operator can read.

### A key set from a file: the issuer leaves the startup path

🔴 **WITH A URL, THE OUTAGE THE SECTION ABOVE MEASURES IS SURVIVED ONLY AFTER THE FIRST FETCH.**
`cmd/cairn-server` refuses to start (exit 78) when the startup fetch fails, deliberately — a key
set that never materialized verifies nobody. So a pod that RESTARTS while its issuer is down, or
while a DNS answer is wrong, cannot come back, however good the copy of the public keys it held a
minute ago. `CAIRN_OIDC_JWKS_FILE` closes that: the operator ships the issuer's public JWKS beside
the pod (a mounted configuration object, a baked path) and the key set is READ, never fetched.
Nothing on this source opens a socket — `TestAKeySetReadFromAFileNeverTouchesTheNetwork` reports
the pair, one request on a URL-sourced control and zero on the file — and
`TestTheBinaryStartsOnAJWKSFileWithTheIssuerUnreachable` brings the real `main` up with the
issuer under `example.invalid`.

What stays the same, because it is one code path rather than a second one:

- **the parser.** The file goes through the same `parseJWKS` a fetched body does, under the same
  256 KiB cap, so every rule in *The JWT verifier* holds for it: a duplicate `kid` refuses the whole
  document, `oct` and sub-2048-bit RSA keys are dropped, an unkeyed token is refused when more than
  one key could verify it. Those rules are measured once, through the shared parser, in
  `jwks_test.go`; `TestAJWKSFileIsParsedByTheSharedJWKSParser` is an invariant guard that the
  file source really reaches it.
- **the startup refusal.** A file that is missing, not JSON, oversized or yields no usable key is
  exit 78 naming the path — and here the refusal means more than it does for a URL: nothing will
  fix a bad file by waiting.
- **last-known-good.** A later re-read that fails — a file caught mid-write, a mount that went
  away, a rotation that duplicated a `kid` — keeps serving the previous keys, reports
  `failing=true`, and does not move `FetchedAt`.

What is new:

- **a re-read on SIGHUP**, beside the token-file reload the same signal already triggers, with its
  own verdict line (`JWKS file re-read on SIGHUP: serving N key(s) (was M)`, or `… refused (…);
  still serving the last-known-good N key(s)`). Only for a file source: a URL is the issuer's, and a
  signal would only add a network call to every token reload. The refresh timer re-reads the file
  too, so a signal applies an edit NOW and is never the only way it is applied.
- **refreshes commit in START order, not finish order.** The timer and a SIGHUP can overlap, and
  the read that began first can finish last. `Refresh` numbers each attempt and discards any result
  — success or failure — older than the newest attempt that SUCCEEDED, so a read taken before a
  `kid` was removed cannot put it back. Only a success advances that number: a newer read that
  FAILED saw no keys, so it cannot make an older read's view of an edit stale. A discarded call
  returns the outcome that is actually committed, never a bare success, so the SIGHUP verdict and
  `Run`'s "succeeded" line describe the real state. Pinned by `jwksorder_test.go`; the guard is in
  the shared `Refresh`, so it holds for a URL source too.
- **one source, not two.** A URL and a file together is `ErrJWKSTwoSources`, the ruling
  `secretFrom` makes for the proxy secret: a precedence rule makes a rotation of the losing source
  look applied.

⚠ **ROTATION IS NOW THE OPERATOR'S STEP.** A URL source picks up a key the issuer adds within one
refresh; a file source picks up only what somebody writes into the file. Publish the new key into
the file BEFORE the issuer starts signing with it, and remove the old one only after its last token
has expired — the same overlap any JWKS rotation needs, done by hand.

🔴 **REVOCATION BY REMOVING A `kid` IS BOUNDED BY THE RE-READ, NOT BY THE EDIT.** Tokens signed
by a key you delete from the file keep verifying until this process re-reads it: on SIGHUP, or
at the next refresh (`DefaultJWKSInterval`, 10m). When the file is a mounted configuration
object, add the orchestrator's own propagation delay before the new bytes are even on disk — on
Kubernetes, the kubelet's ConfigMap sync period. So the bound is **SIGHUP, or the refresh interval
plus that sync delay**, and a SIGHUP sent before the sync lands re-reads the OLD file.
⚠ **Mount the DIRECTORY, never the file through `subPath`.** A `subPath` mount is a bind of the
file as it was at container start and is never updated, so every re-read — timer or signal — sees
the original keys forever, and a removed `kid` is never revoked until the pod restarts.

⚠ **`cmd/cairn-ui` READS THE SAME VARIABLE THROUGH THE SAME LEDGER**, so a file source works there
too, with that surface's own startup policy unchanged: a failed first read is a WARNING that
withholds the provider button rather than an exit, exactly as a failed first fetch is. It has no
SIGHUP re-read; its refresh timer is what picks up an edit.

## Configuration: a partial configuration REFUSES to start

🔴 **THE TRIGGER IS "DID ANYBODY TOUCH ANY OF THESE", NOT "ARE THE REQUIRED FIELDS
PRESENT".** The second reads sensibly and is the dangerous one: an operator who set the
subject header and forgot the shared secret gets a pod that comes up, passes its health
check, and quietly authenticates nobody through a backend they believe is live. So
`supabaseEnv` and `proxyEnv` are ledgers, `TestTheEnvironmentLedgersNameEveryVariableEachBackendReads`
pins them against the exported constants **and** proves every one of them, set alone,
reaches a refusal.

⚠ **ONE SETTING THIS PACKAGE'S BACKENDS DEPEND ON IS NOT IN EITHER LEDGER, AND IT IS NOT AN
OVERSIGHT.** `CAIRN_CONTROL_JOURNAL` is read by `cmd/cairn-server`, which supplies the
`ModelSource` the session backends resolve against. It configures no backend, so the
ledgers' `armed` question ("is this BACKEND half-configured") has no answer for it, and the
gate over that machinery requires a ledger to carry at least two settings — putting it
there would mean inventing a second setting to satisfy a test. It still declares a blank
policy, and it is the `refuseBlank` one, for the reason every `refuseBlank` setting here
has: an operator who wrote the line meant this pod to read a journal, and a blank read as
"not set" discards it. The predicate is `identity.ValueReducesToNothing` — this file's own,
exported, so there is no second spelling of "reduces to nothing" — and the gate is
`TestABlankControlJournalIsRefusedRatherThanReadAsUnset` in `cmd/cairn-server`.

⚠ **AND THE CONSEQUENCE OF A BLANK IS A CRASH LOOP, NOT A SILENT ONE, WHICH IS A CHANGE
FROM WHAT THIS PARAGRAPH USED TO SAY.** It read "read as unset it silently resolves
sessions against an authority that holds no provider-named user" — true when the blank
policy was written, and no longer: a session backend with no session authority is
`ErrSessionBackendWithoutAuthority` and the pod refuses to start. The blank policy is kept
anyway, and is now a better error rather than the only one: the operator is told their
journal line reduces to nothing, instead of being told to set a variable they can see they
already set.

### 🔴 EVERY SETTING DECLARES ITS BLANK POLICY, AS DATA

**Round after round found one more setting whose blank or degenerate value silently
disabled the check it configures — each time in a place the previous round's prose said was
covered.** Seven measured instances over six settings by the time this pass ran; the last
two, `CAIRN_TRUSTED_HEADER_PEERS=","` and a 32-space inline secret, were live at `70636bd`
beside a comment saying the class was closed. The diagnosis was structural rather than a run
of bad luck:
*"is this setting set?"* had **six different answers in one file**, and which one a setting
got was decided by which reader it happened to be plumbed through. The organising principle
the comments claimed — "does this setting's zero turn a check off" — existed **nowhere in
the data**: the ledgers were `[]string`, so nothing linked a name to a policy.

So each ledger entry is a `setting` that carries its own policy, and **one** resolver
(`setting.resolve`) consults it:

| policy | a value that reduces to nothing means |
|---|---|
| `refuseBlank` | a MISCONFIGURATION — refuse, naming the variable and what unset would have meant |
| `defaultsTo` | genuinely "not set", and unset is a documented default that leaves the same check armed |
| `refusedByConstructor` | "not set", and a named construction rung already refuses that — `setting.refusedBy` names which |
| `policyUndeclared` | the ZERO VALUE, and never a decision — a refusal at runtime and a RED test |

⚠ **WHICH SETTING HAS WHICH POLICY IS NOT WRITTEN DOWN HERE, AND THAT IS THE POINT RATHER
THAN AN OMISSION.** A membership list in prose is precisely the hand-maintained ~50-line
enumeration this pass deleted, and it went wrong in every round that touched it. Read it off
the ledgers in `config.go`, where each entry states its own policy beside its own name and a
test asserts the reader obeys it. Nothing here restates a count either.

`TestEverySettingDeclaresItsBlankPolicyAndTheReaderObeysIt` is the gate, and it pins a
relationship rather than one side: every entry carries a policy, an `unset` sentence and —
for `refusedByConstructor` — the rung it lands on; **and** a real `FromEnvironment` obeys
each of those, over spellings derived from the setting's own declaration. Adding a setting
without deciding its policy is red there, not a silent default.

🔴 **"REDUCES TO NOTHING" IS ONE PREDICATE AND IT IS WIDER THAN WHITESPACE.** That is the
whole bug class: a guard can be SPELLED rather than STRUCTURAL. `treu` was refused while
`"  "` was accepted; then `"  "` was refused while `","` was accepted; then `","` was
refused while a run of **zero-width** runes was accepted. So `setting.reducesToNothing`
runs a CONTENT test for every setting — is there a rune in here that is graphic and is not
a space — *and*, where the setting declares a split, asks whether the value yields any
fields at all. Measured at `70636bd` beside a complete armed trusted-header backend:
`CAIRN_TRUSTED_HEADER_PEERS` set to `","`, `",,"`, `", ,"`, `" , "` or `"\t,\n"` **built
with zero peers**, so `Authenticate`'s `if len(t.peers) > 0` never ran and any address
could present the identity header — while `"  "` was refused.

🔴 **AND THE CONTENT TEST IS NOT A COMPLETENESS CLAIM — ONE SPELLING IS OPEN AND NAMED
RATHER THAN IMPLIED CLOSED.** `strings.TrimSpace` reads `unicode.IsSpace`, whose set holds
U+00A0 and every `Zs` separator and none of the `Cf` zero-width runes, which is why the
whitespace spelling of this hazard was closed a round before the invisible one. The content
test closes both. What it does **not** close is a rune that is graphic by CATEGORY and
still renders blank — U+2800 BRAILLE PATTERN BLANK, U+3164 HANGUL FILLER, a lone combining
mark: measured on this tree, `CAIRN_TRUSTED_HEADER_SECRET` set to 32 × U+2800 is still
accepted as a live 96-byte secret. Closing that needs a rendered-width judgement this
package has no source for; `setting.reducesToNothing` carries the note beside the code.

🔴 **AND THE INLINE SECRET IS THE MIRROR CASE: NOT TRIMMED, BUT NOT ALLOWED TO BE
NOTHING.** Interior and edge whitespace may legitimately be part of a secret, so
`CAIRN_TRUSTED_HEADER_SECRET` declares `keepWhitespace` and its resolved value is the raw
string. What stood behind that was `NewTrustedHeader`'s `len(cfg.Secret) < MinProxySecretBytes`
— a **LENGTH** test, not a content one. Measured at `70636bd` with the backend armed by
`REQUIRE_CLIENT_CERT`: 2 spaces refused, 31 spaces refused, **32 spaces BUILT** and accepted
as a live shared secret, 40 spaces built. A caller sending the same run of spaces plus a
subject header authenticated as any user here. The fix is the `refuseBlank` policy beside
`keepWhitespace`, **not** a trim — a trim would silently corrupt a padded secret.

🔴 **AND THE SAME SECRET, ONE SPELLING OVER, WAS LIVE FOR ANOTHER ROUND.** Measured at
`02fad01` with the backend armed by the **secret alone** — no client-certificate
requirement, so the shared secret was the only source check — `CAIRN_TRUSTED_HEADER_SECRET`
set to 32 × U+200B, 32 × U+2060 or 32 × U+FEFF each **BUILT** and held a 96-byte live
shared secret, and a caller presenting the same run of zero-width runes plus a subject
header authenticated as the user that subject resolves to. 32 × U+00A0 and 32 × U+0020 were
refused, which is what made it a spelling rather than a missing guard.
`TestAZeroWidthSecretCannotBecomeASourceCheckAStrangerCanClear` is the behavioural evidence,
and it asserts that a **stranger** cannot clear the rung rather than that the rung is on —
a probe that presents the fixture's own secret reports "enforced" for a backend anybody can
walk into. A value that mixes content with invisible runes stays a legitimate secret and
arrives **byte for byte**, which is the regression the widening risked.

Other rules:

- **an unrecognised boolean is an ERROR, never `false`** —
  `CAIRN_TRUSTED_HEADER_PROXY_FRONTED=treu` must not silently mean "not proxy-fronted";
- ⚠ **an ABSENT name and a name holding the EMPTY string are outside all of it.** The first
  is how a deployment says "not using this"; the second is the manifest shape that emits
  every variable with an empty default. `touched` draws that line once, for the retired
  ledger and the live ones alike;
- 🔴 **a blank in a ledger NOTHING ELSE ARMED is refused whatever its policy**, because
  there the backend really would be silently off and that sentence is true for every
  setting. Where something else armed the ledger the sentence is false — a version that
  refused unconditionally crash-looped a complete trusted-header deployment with
  `os.Exit(78)` — and the setting's own policy answers instead;
- 🔴 **every offending line is named in ONE refusal.** Three blank settings used to cost
  three crash-loop/redeploy cycles, because the reader-level refusal returned on the first
  one while the ledger-level one beside it batched;
- **a secret has exactly one source** — inline or a file, never both, because a precedence
  rule nobody reads makes a rotation that updated the wrong one appear to work;
- **prefer the `_FILE` form**: an environment variable is readable from
  `/proc/<pid>/environ`, inherited by every child, and printed by any `env` that reaches a
  log. The pod already mounts its bearer token as a file;
- 🔴 **a RETIRED setting is a refusal, not an ignored line.** `CAIRN_SUPABASE_JWT_SECRET`
  and `CAIRN_SUPABASE_JWT_SECRET_FILE` named the legacy symmetric secret and this build no
  longer reads them. Dropping a name from a ledger inverts the rule above: the arming scan
  only counts names that are *in* a ledger, so a dropped one is invisible to it by
  construction, and an operator whose manifest still carries it would get a pod that comes
  up healthy having silently discarded the line they wrote. `retiredEnv` refuses instead,
  naming the variable and what to use — and it is deliberately **not** in `supabaseEnv`,
  because a name there would also *arm* the backend it was dropped from. A ledger test
  pins that the two sets do not overlap and that each retired name actually reaches the
  refusal.

## 🔴 BOTH NEW BACKENDS WERE INERT UNTIL P5's FIRST SLICE, AND THAT STATE IS NOW A REFUSAL TO START

**This section is kept rather than deleted**, because it is the measurement that says what
the fix is for. What has changed is its *scope*: the inert state is no longer something an
operator can configure. A session backend armed with no control journal does not come up
inert — it does not come up at all.

### What changed

`cmd/cairn-server` reads `$CAIRN_CONTROL_JOURNAL`, opens a `control.FileStore` at that
path, materializes it into a `control.Cache` over that store, and passes it to
`identity.FromEnvironment` as the **session authority** — the third parameter, which the
Supabase and trusted-header backends resolve against. `cairn-server -create-user` writes a
user, a project, the owner membership and the scopes into that journal, in one batch. The
machine-token backend is untouched and still resolves against the token-file projection.

**The two directions are BOTH refusals, and the second one is the whole point.**

- **Set, with no session backend configured, is a REFUSAL to start**
  (`ErrSessionAuthorityUnread`): a journal nobody reads is the "came up healthy and answers
  nothing" shape one level up from the partial-configuration ledgers.
- 🔴 **A session backend with no session authority is also a REFUSAL to start**
  (`ErrSessionBackendWithoutAuthority`), and this is the direction the defect was actually
  measured in. The first version of this parameter refused only the direction above and
  fell back to the token-file projection for this one — so the failure the whole slice
  exists to close stayed configurable in production while a test asserted it was gone. It
  is the strictly worse of the two: the sign-in **succeeds**, `Valid()` is true, an audit
  line names a principal, and the authorization is empty. Measured at `e11c3a7`: an armed
  backend with a nil session authority returned a nil error and a two-backend chain. The
  sentinel names `$CAIRN_CONTROL_JOURNAL` because that is its one remedy; the gate is
  `TestASessionBackendWithNoSessionAuthorityRefusesToStart`, red at that commit on both
  backends.
- **Nothing set is exactly today's wiring**, and that is what the refusal above asks the
  ARMED flags rather than the parameter alone: no session backend and no session authority
  is a machine-token-only chain, unchanged. Pinned by
  `TestNoControlJournalMeansNoSessionAuthorityAtAll` and by that same test's last arm.
- **The gate** is `TestAnOperatorProvisionedSupabaseSessionAuthenticatesWithRealAuthority`
  and its trusted-header twin: a user created through `control.ProvisionUser`, a real
  journal file, a session verified through `FromEnvironment`'s own chain, and an assertion
  on the **content** of the `Authorization` — every verb on the provisioned scope, the name
  present in the projection the reader narrows by, and a scope outside it unreachable.

🔴 **THE PRECEDENCE HAS A COST, IT IS WIDER THAN THE FIRST DRAFT OF `config.go` SAID, AND
IT SILENTLY EMPTIED A PRE-EXISTING GATE IN THIS PACKAGE.** `ErrSessionBackendWithoutAuthority`
runs **before** the constructors, so it shadows every backend-specific refusal for a
deployment with no journal. The draft called that cost narrow — only a ledger
half-configured "past the blank sweep" — on the grounds that the blank sweep catches the
half-configuration that actually occurs. It does not: the sweep refuses a value written
**blank**, not one left **absent**, and an absent companion (`CAIRN_OIDC_JWKS_URL` set,
`CAIRN_OIDC_ISSUER` never written) is the ordinary shape. **Measured on this tree:**
with a nil session authority, **15 of 15** ledger variables set alone are refused by this
sentinel and **0** reach their own backend; with an authority supplied, **0** and **15**.
`TestTheEnvironmentLedgersNameEveryVariableEachBackendReads`'s "the ledger is load-bearing
rather than decorative" loop passed `nil` and therefore observed only the sentinel —
proven by breaking both constructors out of the call path, which left the old loop
**green** on all 15 and turns the repaired one **red** on all 15. It now supplies a
session authority *and* asserts the refusal is neither blanket sentinel, because supplying
one makes `ErrSessionAuthorityUnread` the replacement shadow. **Any test in this package
that ARMS a ledger must pass `newTestSessionAuthority(t)`**, and one that asserts a
specific refusal must say the refusal is the backend's own.

### The state that produced this section, which no `cmd/cairn-server` configuration now reaches

Read from the code, three facts that compose:

1. **`tokenfile.Source` was the only authority any binary wired.** Nothing constructed a
   `control.FileStore` outside its own tests — measured at `229c142` by enumerating every
   non-test `.go` file under `cmd/` and `internal/` for `OpenFileStore`, which yielded only
   its own definition, with the same sweep hitting in `filestore_test.go` and `cache_test.go`
   as the positive control. `cmd/cairn-server` now constructs one when
   `$CAIRN_CONTROL_JOURNAL` is set, and only then.
2. **It synthesizes exactly one user**, with `Provider = "cairn-token-file"` and
   `Subject = "operator"`. `SupabaseJWT` resolves against provider `"supabase"` by default,
   so `Model.UserByProviderSubject` **can never match** and every verified session gets the
   uniform 401 that `TestAVerifiedTokenForAnUnknownUserIsRefusedRatherThanProvisioned`
   pins.
3. **Even naming that user does not help.** `tokenfile` emits no `EventMemberSet` at all
   and every one of its grant sites uses `SubjectKind: control.KindProject`, so the
   `operator` user is the subject of no grant and no membership. A `TrustedHeader` pointed
   at provider `cairn-token-file` asserting subject `operator` therefore authenticates
   somebody who resolves to an **empty `Authorization`** — a 200 that permits nothing.

The concrete trap: an operator follows this README, sets `CAIRN_OIDC_JWKS_URL` and
`CAIRN_OIDC_ISSUER`, gets a pod that fetches the JWKS, starts clean, satisfies the
partial-configuration ledger and passes its health check — and every sign-in **succeeds
and reads nothing**. That is precisely the failure `config.go`'s ledger exists to prevent,
arriving by a route the ledger structurally cannot see: it asks *"did you configure it"*,
never *"can it ever resolve anybody"*.

🔴 **THAT EXACT COMMAND LINE IS NOW A STARTUP REFUSAL.** Those two variables with no
`$CAIRN_CONTROL_JOURNAL` is `ErrSessionBackendWithoutAuthority`, above. Reaching the state
described here takes a caller that hands `FromEnvironment` the token-file projection AS the
session authority, deliberately — which nothing in `cmd/cairn-server` does, and which
`TestTheSameConfigurationOverTheTokenFileProjectionAuthenticatesNobody` now has to spell
out in order to measure it at all.

⚠ **MEASURED AT `229c142` RATHER THAN ARGUED, AND FACT 3 IS THE ONE WORTH READING TWICE.**
A trusted-header backend configured with `CAIRN_TRUSTED_HEADER_PROVIDER=cairn-token-file`
and a request asserting subject `operator` authenticated: `Identity.Valid()` returned
**true**, the principal rendered as `user:usr_… (cairn-token-file:operator)`, and
`Auth.ScopeIDs(read)` was **empty**. A guard that asked only "did authentication succeed"
was green for it.

🔴 **DO NOT CLOSE THIS BY HAVING A BACKEND CREATE USERS ON THE FLY.** That is self-serve
signup, it is P6, and doing it in an `Authenticator` would be an authorization decision
taken silently — the rule `SupabaseJWT`'s own doc comment states. The path that closed it
is the opposite one: `control.ProvisionUser`, reached only by an operator running
`cairn-server -create-user`, which is not an HTTP route and does not appear in
`api.DeclaredRoutes()`.

**WHAT REMAINS THE PRECONDITION:** a real `control.User` row with the provider and subject
an IdP actually asserts. Configuring `CAIRN_CONTROL_JOURNAL` and provisioning is how that
row comes to exist. A deployment that sets nothing still reaches nobody through these
backends — but it no longer reaches them *while looking configured*: arming one without the
journal is refused at startup, so "correct and unreachable" is now a property of a
deployment that never armed them rather than of one that did.

⚠ **The HS256 deletion did not change any of this**, checked rather than assumed: it moves
only what `Verify` will accept as a signature. `SupabaseJWT.Authenticate` reaches
`model.UserByProviderSubject` *after* verification, and neither that call nor
`DefaultSupabaseProvider` nor anything in `internal/control/tokenfile` was touched. A
deployment that could resolve nobody before can resolve nobody now, for the same reason.

## What this package structurally CANNOT see

- **A real identity provider.** Every key here is generated at test time and every JWKS is
  served by a loopback `httptest` server. Supabase's actual token shape, its actual claim
  set and its actual rotation cadence are unmeasured — the corpus of this package is what
  RFC 7515/7517/7519 say, not what one vendor emits.
- **A real auth proxy.** No oauth2-proxy, no forward-auth ingress, no mTLS handshake. The
  client-certificate rung reads `r.TLS.VerifiedChains`, which a test sets directly; that
  the field is populated only by a correctly-configured `tls.Config` is a property of
  `crypto/tls`, relied on rather than measured here.
- **A deployed instance of either backend.** `packages.server-image` does not carry P4 or
  P5 configuration and nothing has run it; everything below `api.New`'s default is
  exercised in-process, including the journal wiring — `TestTheBinaryActuallyDispatchesCreateUser`
  runs the real binary, and no test starts a server with a control journal AND a session
  backend AND a live request. ⚠ This line used to say something wider ("no deployment that
  can exist today resolves anybody through them") and that is now false for a deployment
  that sets `CAIRN_CONTROL_JOURNAL` — see the section above, which states both halves.
- **Concurrency.** `KeySet` takes an `RWMutex`, and CI's `go` job runs `go test -race ./...`,
  so an unsynchronised access on an interleaving one of these tests happens to produce would
  be reported. 🔴 **That is the whole of what `-race` establishes here, and it is narrower
  than it reads.** The detector sees a DATA race on an interleaving a test actually creates,
  and **no test in this package creates deliberate refresh-vs-verify contention** — so the
  interleaving that would matter is one it never observes. It is also structurally blind to
  a LOGICAL race: `internal/control/cache_test.go` records one that is green under `-race`
  and wrong anyway, two refreshes perfectly synchronised and committing in the wrong order.
  ⚠ This line used to claim the package "is exercised under `-race`" while **no gate in this
  repository ran it**: enumerated tree-wide at `7ac810e`, the literal `-race` appeared in four
  files, of which one — `tests/test_subsystem_store_api.py` — is the substring inside
  "port-race retry" rather than the flag at all, so **three** carried it and all three were
  prose; `.github/workflows/ci.yml` and both `flake.nix` check phases ran `go test ./...`
  plain. ⚠ Re-enumerated at `372601d`, the commit that added the gate, it is **five** files
  and one of them RUNS it — so both counts are pinned to a REF rather than to "the PR head",
  which is a moving target and is how this number went stale inside its own pull request.
  `flake.nix` still holds no `-race` at all. It had been run BY HAND at least once and it
  earned its keep doing so
  (`cmd/cairn-server/main_test.go` records a genuine data race it caught, twice in one
  `-count=2` run), which is the argument for gating it rather than deleting the sentence.
  The sentence is now true because the CI job changed, not because it was softened; the
  lock's correctness is still reasoned about rather than measured, the same honest limit
  `internal/control/README.md` records for `control.Cache`.
- **Whether the chain's ORDER matters under a real mixed deployment.** The order is pinned
  structurally (`TestBackendsOrdersTheChainMachineTokenFirstAndTrustedHeaderLast`) and no
  test presents a request carrying a machine token AND a valid session AND a proxy header
  at once against a live pod.
- **Session cookies, sign-in, sign-out, refresh-token rotation.** An `Authenticator` reads
  a request; establishing the session is the PWA's (P5) and signup's (P6).
- **Revocation latency for a session.** `control.Cache`'s bound governs the principal's
  AUTHORITY; a JWT remains valid until its own `exp` regardless, and this package has no
  denylist. That is a real gap and it is P5/P6's to close, with a session store.
