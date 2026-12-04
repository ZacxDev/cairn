// Package envalias is THE one definition of every environment-variable RENAME this
// project has made, and of the deprecation window both spellings live in. There are two
// renames: `SUBSYSTEM_STORE_*` → `CAIRN_*`, and `CAIRN_SUPABASE_*` → `CAIRN_OIDC_*` for
// the JWT verifier's settings (see the section on it below).
//
// 🔴 THIS IS THE ONLY SPELLING OF THE LEDGER NOW. Until the Python client was retired it
// had a twin, `lib/env_aliases.py` (that client could not import `internal/`), pinned
// against this file by `tests/test_env_aliases.py`. The twin went with the client; that
// test now pins THIS file's pair set, anchor and warning texts against literals.
//
// # What the window is anchored to
//
// 🔴 THE FIRST ANCHOR IS MET, AND THE OLD NAMES STILL WORK — DELIBERATELY. The window was
// "until the Python client (`packages.cairn`) is retired", the arc's P8 milestone, and the
// change that retired that client did NOT also remove the aliases: removing them is a
// BREAKING change for every deployment still exporting a `SUBSYSTEM_STORE_*` or
// `CAIRN_SUPABASE_*` name, and it gets its own change, announced in `CHANGELOG.md`, so an
// operator can read it before it lands. So the anchor moved to that announcement — still a
// thing a reader can CHECK (the entry exists or it does not), never a date: there is no
// semver here to hang one on (`flake.nix`: `version = self.shortRev`), and
// `tests/leakscan.py` refuses a dated stamp in this tree anyway. The next step is that
// change: delete every `Pair` here, the `Deprecations`/`WarnOnce` call sites, and this
// package's warning texts, together, with the CHANGELOG row.
//
// # 🔴 TWO PAIRS ARE NOT THE MECHANICAL PREFIX SWAP, AND ONE OF THEM WAS A LIVE COLLISION
//
// The obvious rule — strip `SUBSYSTEM_STORE_`, prepend `CAIRN_` — is WRONG twice, and it
// is written down here because it is exactly the kind of assumption that gets re-derived:
//
//   - `SUBSYSTEM_STORE_HOST` is the POD'S LISTEN ADDRESS (`--host`, default `0.0.0.0`).
//     `CAIRN_HOST` ALREADY EXISTS AND MEANS SOMETHING ELSE: it is the human-readable
//     machine LABEL, the first entry of `host_identity.HOST_LABEL_ENV`, read by
//     `host_label()` and rendered into client output. The mechanical swap would make a
//     pod try to bind to an operator's machine label, AND let a listen address hijack the
//     label that lands in rendered output. Hence `CAIRN_LISTEN_HOST`.
//   - `CAIRN_ROOT` would read as a sibling of the client-side `*_ROOT` names when it is
//     the POD's store root and belongs to none of them. Hence `CAIRN_STORE_ROOT`.
//     ⚠ THE LIVE ONE IS `CAIRN_MIRROR_ROOT` ALONE — checked rather than listed from
//     memory. An earlier draft of this paragraph, and the collision guard in
//     `tests/test_env_aliases.py`, both named `CAIRN_CACHE_ROOT` as live; NOTHING in
//     either language reads it (`internal/client/readstore.go` says the env override was
//     deliberately not added, and `cli.go`'s cache-root refusal names it anyway — a
//     pre-existing message defect, not this package's). The naming decision does not
//     depend on the count, but the claim does.
//
// # 🔴 THE SECOND RENAME IS NOT A PREFIX SWAP AT ALL, WHICH IS WHY `Pair` IS ARBITRARY
//
// `Pair` was always a `New` and an `Old` rather than a prefix rule, and the second rename is
// what makes that load-bearing instead of incidental: `CAIRN_SUPABASE_*` → `CAIRN_OIDC_*`,
// over the SEVEN settings of `internal/identity`'s JWT verifier. That verifier is a generic
// RFC 7519 one — it requires a non-empty issuer and audience, accepts a CLOSED asymmetric
// algorithm set, and takes its keys from a JWKS URL; nothing in it is specific to one
// vendor, whose URLs appear only as examples in doc comments. A name that implies a provider
// the code never required is a claim an operator reads as a dependency, and the point of the
// rename is to stop making it.
//
// ⚠ ONE `CAIRN_SUPABASE_*` NAME IS DELIBERATELY NOT IN HERE, AND THE OMISSION IS THE
// DECISION RATHER THAN A MISS. `CAIRN_SUPABASE_REDIRECT_URL` configures the GoTrue PKCE
// sign-in flow, which talks to GoTrue's own `/authorize` and `/token`; it is honestly named
// for what it reaches, so renaming it would make the namespace LESS informative, not more.
// (Two siblings a reader may go looking for — `_AUTH_URL` and `_ANON_KEY` — do not exist at
// all; `internal/ui/README.md` records why each was declined.) And
// `CAIRN_SUPABASE_JWT_SECRET`/`_JWT_SECRET_FILE` are RETIRED rather than renamed:
// `identity.retiredEnv` refuses a deployment that still sets one, and a pair here would turn
// that refusal into a working alias.
//
// 🔴 ONE `RemovalAnchor` FOR THE WHOLE LEDGER, WHICH IS A WIDER PROMISE THAN THE OIDC PAIRS
// NEED. The anchor is a single constant, so those pairs inherit the same one. Per-pair
// anchors were the honest alternative and were DECLINED (when the anchor was still the
// Python client's retirement, a milestone unrelated to a pod-side verifier): they would
// change `Pair`, both warning formats and their pinning test, in order to SHORTEN a
// deprecation window nobody has asked to shorten.
// The cost is a warning that names a milestone some readers will find unrelated; what it buys
// is one window, one sentence, and no mechanism change.
//
// 🔴 AND `internal/identity` RESOLVES ITS PAIRS THROUGH `OldName` RATHER THAN `Value`, WHICH
// IS A DECLARED SEAM AND NOT AN OVERSIGHT. `blank` here is `TrimSpace(v) == ""`, so `Value`
// reads a whitespace-only NEW name as absent and falls through to the old one. That package's
// whole history is the opposite rule: a setting that is PRESENT and reduces to nothing is a
// misconfiguration it refuses BY NAME, over a predicate (`identity.ValueReducesToNothing`)
// that is wider than whitespace — 32 zero-width runes are not whitespace and were once a
// live bypass. So it asks this package WHICH SPELLING an operator wrote and applies its own
// blank policy to the value, which is the same ruling `cmd/cairn-ui`'s raw readers took and
// `TestTheRawReadVariablesAreNotInTheAliasLedger` records. The measured consequence:
// `CAIRN_OIDC_ISSUER="  "` beside a real `CAIRN_SUPABASE_ISSUER` is REFUSED at startup there,
// where `Value` would have resolved the old name — the louder direction. The warning line
// stays true for it because it states PRECEDENCE, never this run's outcome.
//
// # The resolution rules, which are the same in both spellings
//
//  1. The NEW name wins WITHIN ONE SOURCE — one environment, or one config file.
//     The old name is read only when the new one is absent or blank THERE. This rule
//     says nothing about which SOURCE supplies the value: that composes the other way
//     round (environment before file, for the default instance only), which is why the
//     two warning texts below are scoped to one source and `README.md` owns the
//     composition.
//  2. An old name that is PRESENT AND NON-BLANK warns once per process — including when
//     it is shadowed by the new one, because "I set the new name" and "the old one is no
//     longer reachable by anything" are different claims and an operator wants both.
//     A blank value is how a caller UNSETS an alias; it changes no resolution, so it is
//     not a deprecation and does not warn. 🔴 "BLANK" IS ONE PREDICATE — `blank`, below —
//     AND IT IS READ BY BOTH HALVES. Spelled inline on each side, the two disagreed:
//     a whitespace-only OLD value resolved AND did not warn, which is the one combination
//     the sentence above rules out.
//  3. Warnings are emitted sorted by NEW name. The retired `tests/parity/harness.py` compared
//     the two clients' stderr BYTE-FOR-BYTE, so "whatever order the lookups happened in" was
//     not an option: the order has to be a property of the ledger, not of the call sequence.
//     It still is, and `TestDeprecationsAreSortedByNewNameRegardlessOfInsertionOrder` pins it.
//
// 🔴 ONE CONSEQUENCE OF RULE 1 THAT IS NOT OBVIOUS, AND IS WHY NEITHER POD IMAGE SETS A
// STORE VARIABLE AT ALL. An image's `ENV` and a Deployment's `env:` are not two sources:
// the runtime merges them into the ONE process environment the pod starts with, so rule 1
// decides between them — and the image half is a DEFAULT that is present whether or not the
// manifest mentions it. An image setting `CAIRN_STORE_ROOT` would therefore outrank a
// Deployment that explicitly sets `SUBSYSTEM_STORE_ROOT`, and for those variables the old
// name would stop working the day the image shipped rather than at the announced removal.
//
// The images used to answer that by staying on `SUBSYSTEM_STORE_*`. They now answer it by
// setting NEITHER spelling: the three values they baked were byte-identical to the code
// defaults, so they configured nothing, while their mere presence emitted three deprecation
// lines per pod start that no manifest could clear — rule 2 sweeps the whole environment and
// does not care who put a variable there. With no image default there is nothing to
// outrank a manifest in either direction, which closes this consequence at the root rather
// than deferring it. `flake.nix`'s `serverEnv` and `tests/test_server_deployment_defaults.py`
// carry the measurement; this note exists so
// a reader who arrives at rule 1 first does not "restore" an image default here.
//
// 🔴 ONE BEHAVIOUR CHANGE, AND IT IS AN AUTHORISED EXCEPTION TO "DO NOT CHANGE THE
// ORACLE" RATHER THAN AN UNATTRIBUTED ONE. `Value` treats a PRESENT BUT EMPTY value as
// absent. Every Go call site already did (`envOr`, `envInt`, `netid.LimiterSettings`,
// `authz.LoadTokens` all test `!= ""`), and so did the Python client's `load_config`.
// The oracle's `main()` did NOT: `os.environ.get("SUBSYSTEM_STORE_ROOT", DEFAULT_STORE)`
// RETURNS `""` for an exported-empty variable, and `int(os.environ.get(
// "SUBSYSTEM_STORE_PORT", …))` raised `ValueError` on one. Routing both through this rule
// NARROWS the oracle toward what Go already did — it removes a divergence rather than
// creating one.
//
// **Decision: the operator, on PR #69**, per the standing "per site, in writing" rule.
// 🔴 AND NO CONFORMANCE ROW SENDS AN EMPTY VALUE, NOR CAN ONE — the corpus describes
// REQUESTS and this rule decides STARTUP — so a green corpus is not evidence about it.
// The declaration, the cost the operator accepted (a blank store root now takes a default
// instead of failing, so a manifest bug that blanks it is quiet rather than loud), and
// the two guards that stand in the corpus's place are in `tests/conformance/README.md`,
// § *An AUTHORISED exception to "do not change the oracle" — a present-but-empty value
// is ABSENT*. Do not widen or narrow this rule without moving that section with it.
package envalias

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

// Pair is one rename: the name to use, and the name that still works.
type Pair struct {
	New string
	Old string
}

// Ledger is every renamed variable, SORTED BY NEW NAME.
//
// 🔴 THE ORDER IS LOAD-BEARING, NOT COSMETIC — see rule 3 in the package doc.
// `TestTheLedgerIsSortedByNewName` pins it, so a pair appended in the wrong place is a
// red test rather than a stderr diff discovered by the parity harness.
var Ledger = []Pair{
	{New: "CAIRN_CONFIG", Old: "SUBSYSTEM_STORE_CONFIG"},
	{New: "CAIRN_FAILURE_WINDOW_S", Old: "SUBSYSTEM_STORE_FAILURE_WINDOW_S"},
	{New: "CAIRN_LISTEN_HOST", Old: "SUBSYSTEM_STORE_HOST"},
	{New: "CAIRN_LOCKOUT_S", Old: "SUBSYSTEM_STORE_LOCKOUT_S"},
	{New: "CAIRN_MAX_FAILURES", Old: "SUBSYSTEM_STORE_MAX_FAILURES"},
	// The JWT verifier's settings. 🔴 THEY SORT INTO THE MIDDLE OF THIS LIST, SO THIS IS
	// NOT AN APPEND — see rule 3 above for why the position is load-bearing.
	{New: "CAIRN_OIDC_AUDIENCE", Old: "CAIRN_SUPABASE_AUDIENCE"},
	{New: "CAIRN_OIDC_ISSUER", Old: "CAIRN_SUPABASE_ISSUER"},
	{New: "CAIRN_OIDC_JWKS_URL", Old: "CAIRN_SUPABASE_JWKS_URL"},
	{New: "CAIRN_OIDC_LEEWAY", Old: "CAIRN_SUPABASE_LEEWAY"},
	{New: "CAIRN_OIDC_MAX_AGE", Old: "CAIRN_SUPABASE_MAX_AGE"},
	{New: "CAIRN_OIDC_PROVIDER", Old: "CAIRN_SUPABASE_PROVIDER"},
	{New: "CAIRN_OIDC_REQUIRE_ROLE", Old: "CAIRN_SUPABASE_REQUIRE_ROLE"},
	{New: "CAIRN_PORT", Old: "SUBSYSTEM_STORE_PORT"},
	{New: "CAIRN_STORE_ROOT", Old: "SUBSYSTEM_STORE_ROOT"},
	{New: "CAIRN_TOKEN", Old: "SUBSYSTEM_STORE_TOKEN"},
	{New: "CAIRN_TOKEN_FILE", Old: "SUBSYSTEM_STORE_TOKEN_FILE"},
	{New: "CAIRN_TRUSTED_PROXIES", Old: "SUBSYSTEM_STORE_TRUSTED_PROXIES"},
	{New: "CAIRN_URL", Old: "SUBSYSTEM_STORE_URL"},
}

// RemovalAnchor is WHEN the old names stop being read, in the only terms this repo can
// state it: a milestone a reader can check, never a date. (It read "the Python client
// (packages.cairn) is retired" until that happened; see the package doc.)
const RemovalAnchor = "a release whose CHANGELOG.md entry announces their removal"

// envWarningFormat and fileWarningFormat are the two pinned warning texts.
//
// 🔴 EACH LINE SPEAKS ONLY ABOUT ITS OWN SOURCE, AND THE EARLIER WORDING DID NOT —
// MEASURED FALSE ON BOTH REAL CLIENTS RATHER THAN ARGUED. They used to end "…is read
// only when $NEW is unset" / "…absent from that file", which reads as a claim about the
// whole configuration. It is not one, because precedence COMPOSES: the environment is
// consulted before the config file for the default instance, so
//
//	config file: CAIRN_URL=…:19001          (what README.md's quickstart tells you to write)
//	environment: SUBSYSTEM_STORE_URL=…:19002
//	=> both clients reach 19002, while the line said the old name is read
//	   "only when $CAIRN_URL is unset" and $CAIRN_URL was set.
//
// The mirror case misleads the same way: the OLD key in the file plus the NEW name
// exported reached the EXPORTED value while the file line said the file's old key is read
// "only when CAIRN_URL is absent from that file", which it was. An operator who had just
// migrated their file would read either line as "my migration is live" and be wrong.
//
// 🔴 SO THE LINES STATE THE WITHIN-SOURCE RULE, WHICH IS THE ONLY RULE A WARNING CAN
// KNOW. No cross-source sentence can be written truthfully here: the environment beats
// the file for the DEFAULT instance and is not consulted at all for a non-default one
// (`cairn`'s `load_config`, whose own `where` text says so). The composition, with that
// caveat, belongs in `README.md` where it has room — and is there.
//
// 🔴 STILL ONE TEXT PER DESTINATION, USED WHETHER OR NOT THE NEW NAME SHADOWS THE OLD
// ONE, and now for a reason that holds: the sentence states the RULE rather than this
// run's outcome, so it is true in both cases. A second "…and it is being ignored because
// you also set X" wording would double the strings the cross-language gate has to pin and
// double the ways the two spellings can drift.
//
// 🔴 `tests/test_env_aliases.py` EXTRACTS THESE TWO CONSTANTS FROM THIS FILE BY TEXT and
// compares the rendered result against WHOLE LITERAL SENTENCES. Editing one is a red test,
// which is the point: they are printed to operators. (Until the Python client was retired
// the comparison was against `lib/env_aliases.py`'s rendering instead.)
const (
	envWarningFormat = "$%s is a deprecated alias for $%s. Where both are set in the " +
		"environment, $%s is the one that is read. Both are accepted until " + RemovalAnchor + "."
	fileWarningFormat = "%s in %s is a deprecated alias for %s. Where both appear in that " +
		"file, %s is the one that is read. Both are accepted until " + RemovalAnchor + "."
)

// olds maps an old name to its replacement, for the reverse lookup `Deprecations` needs.
var olds = func() map[string]string {
	m := make(map[string]string, len(Ledger))
	for _, p := range Ledger {
		m[p.Old] = p.New
	}
	return m
}()

// news maps a new name to the old name it replaced.
var news = func() map[string]string {
	m := make(map[string]string, len(Ledger))
	for _, p := range Ledger {
		m[p.New] = p.Old
	}
	return m
}()

// OldName is the deprecated spelling of `newName`, or "" if there is not one.
//
// It returns "" rather than panicking so that a caller passing a name that was never
// renamed — `CAIRN_ROUTES`, `CAIRN_UI_PORT` — gets plain single-name behaviour from
// `Value` instead of a crash.
//
// 🔴 IT WAS UNEXPORTED, AND THE COMMENT SAYING SO IS REPLACED RATHER THAN SOFTENED,
// BECAUSE THE CLAIM IT RESTED ON DIED. It read "UNEXPORTED BECAUSE NOTHING OUTSIDE THIS
// PACKAGE ASKS THE REVERSE QUESTION … every caller names the CURRENT spelling and lets
// `ValueFrom` find the alias". `internal/identity` now asks it, and it cannot use
// `ValueFrom`: it must know WHICH SPELLING the operator actually wrote, because its own
// blank policy quotes the offending line back at them, and a refusal naming
// `CAIRN_OIDC_ISSUER` to an operator whose manifest says `CAIRN_SUPABASE_ISSUER` sends them
// looking in the wrong place — the same mis-blame `FileWarning` exists against one level
// down. See the seam paragraph in the package doc for why that package keeps its own
// predicate rather than taking this one's.
//
// (The retired Python twin's `old_name` was public too; the gate that pinned the two
// spellings compared the LEDGER, the anchor and the warning text, not the function set.)
func OldName(newName string) string { return news[newName] }

// Value is the resolved value of `newName` over `env`: the new name if it is present and
// non-blank, else the old name, else "".
//
// Rule 1 of the package doc, and the ONLY place it is written. Every call site goes
// through this — none open-codes a fallback — because a predicate duplicated across call
// sites regenerates the same bug at every site.
func Value(env map[string]string, newName string) string {
	return ValueFrom(func(k string) string { return env[k] }, newName)
}

// ValueFrom is `Value` over an arbitrary getter, and is where the precedence rule actually
// lives — `Value`, `OSValue` and every wrapper below delegate to it.
//
// 🔴 IT EXISTS BECAUSE A SECOND SPELLING OF THE RULE ALREADY ESCAPED ONCE. `internal/client`
// resolves its config path through an injectable `func(string) string`, not a map, and the
// first cut of this package offered only the map form — so that call site kept a plain
// single-name lookup, the routing layer stopped seeing `SUBSYSTEM_STORE_CONFIG`, and a
// two-instance world silently collapsed to one. `tests/parity/harness.py` (retired with the
// Python oracle) is what caught it, by diffing the two clients' bytes; nothing in the Go tree
// noticed. The remedy is the one
// the rules name: not a second patch, but one predicate every shape delegates to.
func ValueFrom(get func(string) string, newName string) string {
	if v := get(newName); !blank(v) {
		return v
	}
	if old := news[newName]; old != "" {
		if v := get(old); !blank(v) {
			return v
		}
	}
	return ""
}

// blank is the ONE definition of "this variable is not set", and it applies to BOTH
// spellings.
//
// 🔴 IT IS A NAMED FUNCTION BECAUSE THE TWO HALVES OF THE RULE DISAGREED WHILE BOTH WERE
// SPELLED INLINE, AND THE DISAGREEMENT WAS INVISIBLE TO THE (since retired) PARITY GATE
// BECAUSE THE PYTHON TWIN HAD THE SAME ONE. `Deprecations` tested `TrimSpace(env[old]) != ""`;
// `ValueFrom` returned the old name's value raw. So `SUBSYSTEM_STORE_ROOT="  "` resolved to
// `"  "` — a pod would have taken a whitespace store root — and warned about nothing, while
// the package doc said a blank value "changes no resolution, so it is not a deprecation".
// Two clients failing identically compare equal, so only reading the two halves against
// each other found it.
//
// ⚠ WHICH HALF WAS WRONG IS A DECISION, AND THIS IS IT: the RESOLUTION half. The
// alternative — warn whenever an old name holds any non-empty string, whitespace included —
// keeps a resolved value no operator can have meant. Treating it as absent instead makes
// the old name behave exactly like the new one (which has been `TrimSpace`-tested since the
// package was written) and lets `OSValueOr`'s fallback, i.e. the code default, run.
//
// ⚠ IT TESTS BLANKNESS AND DOES NOT TRIM. A non-blank value is returned RAW, because
// trimming a real value is the caller's business and doing it here would silently rewrite
// a store root that legitimately ends in a space.
func blank(v string) bool { return strings.TrimSpace(v) == "" }

// Resolving wraps a getter so every lookup through it resolves aliases.
//
// For a call site that holds a `func(string) string` and passes it around — rather than
// calling `ValueFrom` at each read — so the alias rule cannot be lost at one of the reads.
func Resolving(get func(string) string) func(string) string {
	return func(newName string) string { return ValueFrom(get, newName) }
}

// Environ is `os.Environ()` as a map, so the process environment can be fed to the same
// pure functions a test feeds a literal map to.
//
// 🔴 EXPORTED BECAUSE IT IS THE ONLY COPY. `cmd/cairn-server` and `cmd/cairn-ui` each
// carried their own `environ()` before this package existed; both now call this one, so
// the `KEY=VALUE` split is written once. A `map` form is what `runCreateUser` and the
// UI's config load want — they take an env map — and `OSDeprecations` needs the same
// thing, which is why this is not folded into a getter.
func Environ() map[string]string {
	out := map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, found := strings.Cut(entry, "="); found {
			out[key] = value
		}
	}
	return out
}

// OSValue is `Value` over the process environment.
func OSValue(newName string) string { return ValueFrom(os.Getenv, newName) }

// OSValueOr is `OSValue` with a fallback for a blank result. There is no bare `ValueOr`:
// a caller holding an env map calls `Value` and supplies its own fallback, and only the
// `os.Getenv` shape is common enough to be worth a name.
func OSValueOr(newName, fallback string) string {
	if v := OSValue(newName); v != "" {
		return v
	}
	return fallback
}

// OSDeprecations is `Deprecations` over the process environment.
func OSDeprecations() []string { return Deprecations(Environ()) }

// Deprecations is one warning line per OLD name that is present and non-blank in `env`,
// sorted by new name.
//
// It is a pure function of `env`: no process state, no emission. `WarnOnce` is what adds
// the once-per-process rule, and separating them is what lets a test assert the ORDER
// (rule 3) without reaching into package state.
func Deprecations(env map[string]string) []string {
	var present []Pair
	for old, newName := range olds {
		// The SAME `blank` the resolver uses. Spelled inline on both sides once, the two
		// disagreed; see `blank`'s own comment.
		if !blank(env[old]) {
			present = append(present, Pair{New: newName, Old: old})
		}
	}
	sort.Slice(present, func(i, j int) bool { return present[i].New < present[j].New })
	lines := make([]string, 0, len(present))
	for _, p := range present {
		lines = append(lines, EnvWarning(p))
	}
	return lines
}

// EnvWarning is the pinned text for an environment variable.
func EnvWarning(p Pair) string {
	return fmt.Sprintf(envWarningFormat, p.Old, p.New, p.New)
}

// FileWarning is the pinned text for a config-FILE key.
//
// 🔴 IT NAMES THE FILE, NOT `$VAR`. `SUBSYSTEM_STORE_URL=` inside
// `~/.config/subsystem-store/env` is not an exported variable, and telling an operator to
// "unset $SUBSYSTEM_STORE_URL" when the string lives in a file they have to EDIT sends
// them looking in the wrong place.
func FileWarning(p Pair, path string) string {
	return fmt.Sprintf(fileWarningFormat, p.Old, path, p.New, p.New)
}

// FileDeprecations is `Deprecations` for the keys of one config file.
func FileDeprecations(fromFile map[string]string, path string) []string {
	var present []Pair
	for old, newName := range olds {
		if !blank(fromFile[old]) {
			present = append(present, Pair{New: newName, Old: old})
		}
	}
	sort.Slice(present, func(i, j int) bool { return present[i].New < present[j].New })
	lines := make([]string, 0, len(present))
	for _, p := range present {
		lines = append(lines, FileWarning(p, path))
	}
	return lines
}

// warned is the once-per-process-per-OLD-NAME set behind `WarnOnce`.
//
// Keyed on the WHOLE LINE rather than on the old name, so that the same variable
// deprecated in the environment AND named as a key in a config file produces both
// warnings — they say different things and send the operator to different places — while
// two lookups of the same variable produce one.
var (
	warnMu sync.Mutex
	warned = map[string]bool{}
)

// WarnOnce emits each line in `lines` through `emit`, at most once per process.
//
// The caller supplies `emit` because the destination differs and the format differs with
// it: the CLIs write bare lines to stderr, the pods write `subsystem-store-api: <line>`
// through their reload-safe sanitiser. A package that wrote to `os.Stderr` itself would
// have to grow a knob for the prefix, and then the prefix would be a second thing to keep
// in step across two languages.
func WarnOnce(lines []string, emit func(string)) {
	for _, line := range lines {
		warnMu.Lock()
		seen := warned[line]
		warned[line] = true
		warnMu.Unlock()
		if !seen {
			emit(line)
		}
	}
}

// ResetWarnedForTest clears the once-per-process set.
//
// Exported because `WarnOnce`'s whole contract is process-global state, and a test that
// could not clear it would be order-dependent: the second test to assert an emission
// would see nothing and pass for the wrong reason.
func ResetWarnedForTest() {
	warnMu.Lock()
	warned = map[string]bool{}
	warnMu.Unlock()
}
