package client

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ZacxDev/cairn/internal/doctor"
	"github.com/ZacxDev/cairn/internal/envalias"
	"github.com/ZacxDev/cairn/internal/report"
)

// Verb is one subcommand: what it is called, whether it WRITES the store, and the flags it takes.
//
// 🔴 `Writes` IS NOT DECORATION. A `*StoreUnreachable` escaping a READ maps to exit 3
// ("store-unreachable, no cache"), which reads as "nothing was shown". For a WRITE the honest
// code is 7 — the record was NOT made — and the two must not share a number, because the whole
// point of write-through is that a caller can tell a failed write from a stale read.
type Verb struct {
	Name   string
	Writes bool
	Help   string
	// Notes, when set, is printed by `<verb> --help` after Help and before the options: what a
	// caller must know before running the verb that the one-line Help cannot carry. Never read by
	// `-verbs`, so it is free to change without moving that ledger.
	Notes string
	// Flags is the flag set this verb accepts, used by the parser AND by `DeclaredVerbs`.
	Flags []string
	// Ledger is what a SERVED call of this verb records in the client read ledger (decision 3a):
	// see [LedgerClass]. 🔴 EVERY VERB CARRIES ONE, AND WHAT IT RECORDS IS PINNED TO IT VERB BY VERB
	// (`TestEveryVerbRecordsWhatItsLedgerClassSays`), so a new verb — S8's `transcript` verbs among
	// them — fails that test until it is classed and its class is true of it.
	Ledger LedgerClass
	Run    func(Env, Options) (int, error)
}

// commonReadFlags is `common(sp)` on the Python side: the three every read verb takes.
var commonReadFlags = []string{"--scope", "--repo", "--no-sync"}

// Verbs is the dispatch table, and 🔴 IT IS THE TABLE THE PARSER DISPATCHES FROM — not a
// description of one. A verb with no row here is unreachable, and a row with no verb is a verb the
// parser rejects, so the two cannot disagree.
//
// 🔴 IT IS ALSO THE GO SIDE'S ANSWER TO THE CAPABILITY LEDGER'S BLIND SPOT. `tests/testlib/
// capability_ledger.py` discovers the CLI's verbs by asking the PYTHON parser what subcommands it
// has; there is no equivalent for a compiled binary, so an undeclared Go-only verb (or a Go
// client that silently LOST one) would leave that gate green. `cairn -verbs` prints this table
// and `tests/test_go_client_ledgers.py` reads it out of the RUNNING binary — the same shape, and
// for the same reason, as `cairn-server -routes`. A verb added here needs a row in
// `tests/testlib/capability_ledger.LEDGER` and a line in `flake.nix`'s `want-all-verbs.txt`, or
// both gates go red. (Until the Python client was retired, a verb it lacked was legal only behind
// a Go-only mark on that row; the mark was folded away with the oracle.)
func Verbs() []Verb {
	return []Verb{
		{Name: "sync", Ledger: LedgerNone, Help: "refresh the local cache from the pod",
			// ⚠ `sync` TAKES `--scope` AND IGNORES IT, WHICH IS THE ORACLE'S OWN SHAPE. The
			// flag is declared on the subparser and `cmd_sync` passes `scope=None`
			// regardless — see `Sync` for the measured reason the cache may never be
			// narrowed. Removing the flag here would make `cairn sync --scope x` a usage
			// error on one client and a no-op on the other, which is a parity difference
			// introduced by tidying.
			Flags: []string{"--scope"}, Run: Sync},
		{Name: "recall", Ledger: LedgerResolved, Help: "the scope's digest",
			Flags: append(append([]string{}, commonReadFlags...),
				// 🔴 `--ref-to`, AND THE SPELLING IS THE POINT. `--ref` names an ENTRY;
				// this names something an entry POINTS AT, and the two compose. The pod's
				// parameter is `?ref-to=` — the same spelling — because `?ref=` already
				// means `--ref` there and redefining it would break a pinned contract.
				// While the Python client lived, BOTH clients had to declare it or
				// `tests/parity/` went red on an unrecognised argument.
				// `--tag` is the scalar CATEGORY narrowing, and it composes with everything
				// here — it is a filter over the entry set, not a selector of one entry, so
				// `RejectRecallFlags` deliberately does not name it.
				"--mode", "--ref", "--ref-to", "--tag", "--list", "--limit", "--page", "--json"),
			Run: func(e Env, o Options) (int, error) { return Report(e, o, false) }},
		{Name: "search", Ledger: LedgerResolved, Help: "search the scope for hunks; --json: one JSON document of the hunks", Notes: searchNotes,
			// The same `--ref-to` `recall` carries, for the same reason. Searching within
			// the entries that reference one task is the narrowing a reverse lookup is
			// usually wanted for.
			// The same `--tag` `recall` carries. Searching within one category is the
			// narrowing the key exists for.
			Flags: append(append([]string{}, commonReadFlags...), "--all-scopes", "--ref-to", "--tag", "--json"),
			Run:   func(e Env, o Options) (int, error) { return Report(e, o, true) }},
		// 🔴 GO-ONLY, DECLARED: the Python client has no `sessions` (decision 3 of the
		// arcs/sessions plan), and the `scope-sessions` row of `capability_ledger.LEDGER` plus
		// `flake.nix`'s `want-all-verbs.txt` are what make that legal. It renders through the
		// SAME `report.Sessions` the pod's `sessions/<scope>` route does.
		{Name: "sessions", Ledger: LedgerResolved, Help: "which sessions wrote attributed bullets in the scope, with coverage",
			Flags: commonReadFlags, Run: Sessions},
		// 🔴 GO-ONLY, DECLARED: the arc registry (the arcs/sessions S3 slice). Three FLAT verbs,
		// not one `arc` verb with sub-actions, because this parser and every ledger that reads it
		// are flat: `Verb.Writes` is ONE bit per verb and decides whether an unreachable store
		// exits 7 or 3, and `-verbs` prints one `<name> <writes|reads>` per verb — an `arc` verb
		// that both wrote and read would need a second axis in all three. `ls-entries` is the
		// precedent for a hyphenated verb. All three ask the POD (registrations are not in the
		// cache) and print its body verbatim, so `internal/report`'s arc renderer is the only
		// rendering of these answers anywhere.
		// `--check` is the arc ORPHAN CHECK (S5), a FLAG on this verb rather than a verb of its own:
		// no verb ledger moves, and it asks the same pod the same head (`arcs/<scope>?check=1`). It
		// exits on doctor's 0/9/10 (operator decision Q5); `--all-scopes` widens it from arcs homed
		// in the scope to every arc visible on that scope's instance. See `ArcsList`.
		// `--json` is the same listing as a schema-versioned document, newest `registered_at` first
		// (`report.ArcsList`): a FLAG on this verb for `--check`'s reason. See `ArcsList`.
		{Name: "arcs", Ledger: LedgerAll, Help: "which registered arcs touched the scope, declared or inferred; --check: the orphan check; --json: the listing as JSON, newest first (asks the pod)",
			Flags: []string{"--scope", "--repo", "--check", "--all-scopes", "--json"}, Run: ArcsList},
		// The read views are FLAGS on this verb for `--check`'s reason: the same pod, the same head
		// (`arc/<home>/<slug>?view=…`), no ledger moves. See `ArcShow`.
		{Name: "arc-show", Ledger: LedgerAll, Help: "one registered arc: status, coverage, members; --outline / --section page it (--max-bytes counts item lines only) (asks the pod)",
			Flags: []string{"--scope", "--repo", "--slug", "--outline", "--section", "--from", "--limit", "--max-bytes", "--at"},
			Run:   ArcShow},
		// Which arcs list ONE SESSION as a member: the pod's `memberships?session=<id>` (the id rides the
		// query because a session id may contain `.`). The scope only picks the instance; the answer
		// is every arc visible to the credential there, so the class is `*`. See `ArcMemberships`.
		{Name: "arc-memberships", Ledger: LedgerAll, Help: "which registered arcs list one session as a member, with each arc's status and summary head (asks the pod)",
			Notes: arcMembershipsNotes, Flags: []string{"--scope", "--repo", "--session", "--json"}, Run: ArcMemberships},
		{Name: "arc-register", Ledger: LedgerResolved, Writes: true,
			Help:  "register or update an arc from a JSON payload (writes to the pod)",
			Flags: []string{"--scope", "--repo", "--slug", "--from"}, Run: ArcRegister},
		// 🔴 GO-ONLY, DECLARED: the scope's declared code sources (S3 of the scope-refs plan) — the
		// `scope-sources` row of `capability_ledger.LEDGER` and `flake.nix`'s
		// `want-all-verbs.txt` make that legal. Read-only: the browser surface is the ONLY
		// writer (decision 5), so there is no `sources-set` verb and there must not be one. Asks the
		// pod and prints its body verbatim, the arc verbs' shape — see `SourcesShow`.
		{Name: "sources", Ledger: LedgerResolved, Help: "which code (repositories and branch) the scope declares it describes (asks the pod)",
			Flags: []string{"--scope", "--repo"}, Run: SourcesShow},
		// 🔴 GO-ONLY, DECLARED: the reference auditor (S5 of the scope-refs plan) — the `audit-refs`
		// row of `capability_ledger.LEDGER` and `flake.nix`'s `want-all-verbs.txt`. It exits on
		// DOCTOR'S 0/9/10 at its own call site (decision 8), like `arcs --check`. Read-only: it writes
		// only its own mirror cache, never the store and never the pod.
		{Name: "audit-refs", Ledger: LedgerResolved, Help: "check the scope's entries' paths, symbols, commits and PRs against its declared code sources (fetches them)",
			Flags: []string{"--scope", "--repo", "--json", "--no-sync"}, Run: AuditRefs},
		// `--base`/`--json` go with `--file` only (Phase 3a): the draft is judged against a base for
		// the kind vocabulary (advisory) and the lifecycle-marker freeze (refused). See `validateFile`.
		{Name: "validate", Ledger: LedgerResolved, Help: "the post-write check: parse, dropped lines, marker reachability; --file PATH [--ref REF] [--base PATH] [--json]: the same check on one draft, offline, plus the bullet kinds and the OPEN:/RESOLVED freeze against its base; with --ref, judged under the filename create would use",
			Flags: append(append([]string{}, commonReadFlags...), "--file", "--ref", "--base", "--json"), Run: Validate},
		{Name: "ls-entries", Ledger: LedgerListed, Help: "one `<scope>/<entry>.md` per line",
			Flags: commonReadFlags, Run: LsEntries},
		// 🔴 `doctor` TAKES NO `--scope`/`--repo`. It asks about THIS HOST and THIS
		// CREDENTIAL, not about a scope, and a `--scope` here would invite the
		// filtered-cache mistake `Sync` documents. `--no-sync` it does take: "diagnose
		// without touching the network" is a real mode, and it turns every pod-dependent
		// check UNMEASURED with that as the stated reason rather than reporting a zero.
		{Name: "doctor", Ledger: LedgerAll, Help: "one call: pod reachability, credential, cache stamp, counts, " +
			"scope visibility, and which store this host's reader resolves",
			Flags: []string{"--json", "--no-sync"}, Run: Doctor},
		// 🔴 NEITHER WRITE VERB TAKES `--no-sync`. It would be meaningless on `append` and
		// actively harmful on `put` (see `Put` on deriving a precondition from bytes we did
		// not confirm), so it is absent rather than refused.
		{Name: "append", Ledger: LedgerResolved, Writes: true,
			Help:  "append ONE dated, attributed bullet to an entry (writes to the pod)",
			Flags: []string{"--scope", "--repo", "--ref", "--text", "--session"}, Run: Append},
		{Name: "put", Ledger: LedgerResolved, Writes: true,
			Help:  "replace a whole entry behind an If-Match precondition",
			Flags: []string{"--scope", "--repo", "--ref", "--file", "--if-match"}, Run: Put},
		{Name: "create", Ledger: LedgerResolved, Writes: true,
			Help:  "create a NEW entry that does not exist yet (refuses to overwrite)",
			Flags: []string{"--scope", "--repo", "--ref", "--file"}, Run: Create},
		// 🔴 `routes` TAKES NO `--scope`. It is a statement about the TABLE and every
		// instance in it, not about one scope, and a `--scope` here would invite the reading
		// that it grades a single row.
		{Name: "routes", Ledger: LedgerAll, Help: "print the scope->instance table, and grade it against reality",
			Flags: []string{"--check", "--no-sync", "--json"}, Run: Routes},
		// `associate` (Phase 5 of the v1 event-log plan): which entries of a scope a list of
		// repo-relative paths names, through `store.AssociatePaths` — the matcher `recall`'s
		// focus window already uses. Go-only, like every verb added after the default flip.
		// `refs` and `parse` (Phase 5): the reader's own answers to "which refs collide" and
		// "what does the reader see in this entry", so no consumer re-implements either.
		{Name: "refs", Ledger: LedgerResolved, Help: "every ref the scope's cached entries make addressable, and every AMBIGUOUS one (--all-scopes: each scope once, in its routed instance)",
			Flags: []string{"--scope", "--repo", "--all-scopes", "--no-sync", "--json"}, Run: Refs},
		{Name: "parse", Ledger: LedgerNone, Help: "the reader's parse of one entry file (front matter, headings, sections, journal bullets) or, with --bullets, of a bare journal body; offline, --json only",
			Flags: []string{"--file", "--bullets", "--json"}, Run: ParseEntry},
		// `fold` (Phase 5): the reader's ref fold (`NormalizeRef`, `PathRefs`) for strings that are
		// not an entry's, so no consumer keeps a copy of the fold.
		{Name: "fold", Ledger: LedgerNone, Help: "the reader's ref fold of each string in a JSON array (--file FILE, or - for stdin): its ref and its path components' refs; offline, --json only",
			Flags: []string{"--file", "--json"}, Run: Fold},
		// `hostid` (Phase 5): `internal/hostid`'s answer to "which machine am I" — the label, what
		// decided it, the machine id and their join — so no consumer keeps a copy of the precedence.
		{Name: "hostid", Ledger: LedgerNone, Help: "which machine this is: the host identity every `host:` line prints, its label and the source that decided it (env var or hostname); --json adds the full machine id",
			Flags: []string{"--json"}, Run: HostID},
		{Name: "associate", Ledger: LedgerResolved, Help: "which entries of the scope a list of repo-relative paths names (--paths-from FILE, or - for stdin)",
			Flags: []string{"--scope", "--repo", "--no-sync", "--paths-from", "--min-paths", "--json"}, Run: Associate},
		// 🔴 GO-ONLY, DECLARED: scope mail's four verbs (S3 of the scope-mail plan, decision 8) —
		// the `memo-*` rows of `capability_ledger.LEDGER` and `flake.nix`'s `want-all-verbs.txt`
		// make that legal. FLAT and hyphenated for the arc verbs' reason: ONE `Writes` bit each. They
		// talk to `cairn-ui`'s client listener (`CAIRN_UI_URL`), never the pod — see `memo.go`.
		{Name: "memo-check", Ledger: LedgerResolved, Help: "print memos this session has not seen, as one fenced UNTRUSTED block (asks the memo listener)",
			Flags: []string{"--scope", "--repo", "--session", "--timeout", "--statuses"}, Run: MemoCheck},
		{Name: "memo-read", Ledger: LedgerResolved, Help: "one memo, or every live memo of the scope, with full bodies (asks the memo listener)",
			Flags: []string{"--scope", "--repo", "--id"}, Run: MemoRead},
		{Name: "memo-send", Ledger: LedgerResolved, Writes: true, Help: "send a short memo to the scope (writes to the memo listener)",
			Notes: memoSendScanNotes,
			Flags: []string{"--scope", "--repo", "--subject", "--body", "--body-file", "--ttl"}, Run: MemoSend},
		{Name: "memo-retract", Ledger: LedgerResolved, Writes: true, Help: "retract a memo you sent, or moderate one as a scope admin (writes to the memo listener)",
			Flags: []string{"--scope", "--repo", "--id"}, Run: MemoRetract},
		// 🔴 GO-ONLY, DECLARED: the agent read API's client (S8 of the transcripts plan, decision 17; Q15
		// adopted under O13) — the `transcript` row of `capability_ledger.LEDGER` and `flake.nix`'s
		// `want-all-verbs.txt`. ONE verb whose positional is the action (`skeleton`, `records`,
		// `tool`): all three read, so the one `Writes` bit the flat-verb ruling protects is the same for
		// each. It asks `cairn-ui`'s client listener (`CAIRN_UI_URL`) — see `transcript.go`. Class `*`:
		// it prints ANOTHER session's transcript, whose visibility set may hold any scope (decision 3a).
		{Name: "transcript", Ledger: LedgerAll, Help: "read a stored session transcript: skeleton | records | tool (asks cairn-ui's client listener)",
			Notes: transcriptNotes, Flags: transcriptVerbFlags(), Run: Transcript},
		// 🔴 GO-ONLY, DECLARED: L2 search over the stored transcripts (Phase 1 of the v1 event-log
		// plan) — the `log` row of `capability_ledger.LEDGER` and `flake.nix`'s `want-all-verbs.txt`.
		// ONE verb with the action as its positional, `transcript`'s shape and for its reason: all three
		// actions READ. Class `*`, `transcript`'s: it prints other sessions' content. See `log.go`.
		{Name: "log", Ledger: LedgerAll, Help: "search the stored session transcripts: list | search QUERY | read SESSION | query SQL — QUERY is full-text (words, \"phrases\", OR, -exclude), not regex",
			Notes: logNotes, Flags: logVerbFlags(), Run: Log},
	}
}

// requiredOneOf is which verbs refuse to run without AT LEAST ONE of a flag group. 🔴 THE ID VERBS
// REQUIRE A SCOPE, AND `--repo`'s DEFAULT OF "." DOES NOT COUNT AS ONE: an id is unique only within
// one instance's database (scope-mail round 1 🔴3), so the scope that routes the request must be
// one the caller NAMED, never the directory they happened to be standing in.
var requiredOneOf = map[string][]string{
	"memo-read":    {"--scope", "--repo"},
	"memo-retract": {"--scope", "--repo"},
}

// requiredFlags is which flags a verb refuses to run without. Kept beside the table rather than
// inside it because it is a property of THREE verbs and spelling it per row would put an empty
// slice on six of them.
var requiredFlags = map[string][]string{
	// 🔴 `--session` IS REQUIRED WITH NO DEFAULT AND NO ENV FALLBACK. The server refuses a
	// request without it, and every appended bullet must record the actor AND the session. A
	// default would be a value nobody chose attached to a durable record; an env fallback would
	// silently attribute one agent's bullet to whatever the shell last exported.
	"append": {"--ref", "--text", "--session"},
	"put":    {"--ref", "--file"},
	"create": {"--ref", "--file"},
	// The arc key is `(home scope, slug)`; the home comes from `--scope`/`--repo` like every other
	// scope, so only the slug (and, to register, the payload) is required.
	"arc-show": {"--slug"},
	// The session is the question; there is no default and no environment fallback, for
	// `append --session`'s reason — a default would answer about a session nobody named.
	"arc-memberships": {"--session"},
	"arc-register":    {"--slug", "--from"},
	// The memo verbs (scope-mail decision 8). `memo-check`'s `--session` is checked by the verb,
	// because `--statuses` alone needs none; `memo-send`'s body is one of TWO flags, also the verb's.
	"memo-send":    {"--subject"},
	"memo-retract": {"--id"},
	// The session a transcript read is about; there is no default and no environment fallback, for
	// `append --session`'s reason.
	"transcript": {"--session"},
}

// DeclaredVerbs is `<name> <writes|reads>` per line, sorted, for a ledger to read out of the
// running binary.
func DeclaredVerbs() []string {
	var out []string
	for _, v := range Verbs() {
		effect := "reads"
		if v.Writes {
			effect = "writes"
		}
		out = append(out, v.Name+" "+effect)
	}
	sort.Strings(out)
	return out
}

// ErrHelpRequested is `--help` / `-h`, which is NOT a usage error.
//
// 🔴 A MEASURED DIVERGENCE, AND ON THE MOST COMMON INVOCATION THERE IS. Before this existed
// `cairn --help` exited **2 with nothing on stdout** where the oracle exits **0 with 1,333 bytes**,
// and `cairn recall --help`, `cairn doctor --help` and `cairn -h` did the same. Every parity row
// asserts something a caller asked the tool to DO; `--help` is how a human finds out what it can
// do, and the harness had no row for it — so the gap was found by asking what the gate does not
// send rather than by any test. There is a row for each of those four now.
var ErrHelpRequested = errors.New("help requested")

// Usage is this client's own help text.
//
// ⚠ IT IS NOT ARGPARSE'S, AND THAT WAS DECLARED DIFFERENCE 1 IN `tests/parity/README.md` (deleted
// with the oracle; read it at `ec1b756`). Reproducing argparse's `usage:` block, its column layout and its
// wording in Go would have been a second implementation of a library nobody reads twice. What the
// retired parity gate compared on these rows was the EXIT CODE and that stdout is NON-EMPTY — the second half matters, because a client that
// printed nothing and exited 0 would pass an exit-only comparison while telling the reader nothing.
func Usage(verb string) string {
	var b strings.Builder
	if verb == "" {
		b.WriteString("usage: cairn [--cache PATH] [--timeout SECONDS] <subcommand> [options]\n\n")
		b.WriteString("Read-through client for the hosted subsystem store. Syncs a local cache and\n")
		b.WriteString("runs the reader against it, so a recall never depends on the network and never\n")
		b.WriteString("reports an unreachable store as an empty one.\n\n")
		b.WriteString("subcommands:\n")
		for _, v := range Verbs() {
			effect := ""
			if v.Writes {
				effect = "  [writes]"
			}
			fmt.Fprintf(&b, "  %-11s %s%s\n", v.Name, v.Help, effect)
		}
		b.WriteString("\nglobal options:\n")
		b.WriteString("  --cache PATH       the local cache root (default: ~/.cache/subsystem-store)\n")
		fmt.Fprintf(&b, "  --timeout SECONDS  bound on every store call (default: %d)\n", DefaultTimeout)
		b.WriteString("\n")
		b.WriteString(exitLegendText())
		return b.String()
	}
	for _, v := range Verbs() {
		if v.Name != verb {
			continue
		}
		fmt.Fprintf(&b, "usage: cairn %s [options]\n\n%s\n\n", v.Name, v.Help)
		if v.Notes != "" {
			b.WriteString(v.Notes + "\n\n")
		}
		b.WriteString("options:\n")
		for _, flag := range v.Flags {
			required := ""
			for _, need := range requiredFlags[v.Name] {
				if need == flag {
					required = "  (required)"
				}
			}
			fmt.Fprintf(&b, "  %-14s%s\n", flag, required)
		}
		if v.Name == "search" {
			b.WriteString("  <query>         (required, positional)\n")
		}
		if v.Name == "transcript" {
			b.WriteString("  <action>        (required, positional: " + strings.Join(transcriptActions, ", ") + ")\n")
		}
		if v.Name == "log" {
			b.WriteString("  <action>        (required, positional: " + strings.Join(logActions, ", ") + ")\n")
			b.WriteString("  <operand>       (search: the QUERY; read: the SESSION; query: the SQL)\n")
		}
		b.WriteString("\n")
		b.WriteString(exitLegendText())
		return b.String()
	}
	return Usage("")
}

// exitLegendText renders the exit-code contract. 🔴 READ FROM `doctor.ExitLegend` FOR DOCTOR'S
// HALF, NEVER RESTATED — a second copy of the legend is a second thing to keep true, and the
// numbers are the part a caller branches on.
func exitLegendText() string {
	var b strings.Builder
	b.WriteString("exit codes:\n")
	b.WriteString("   0  content was served (live, cached, or a genuinely empty scope)\n")
	b.WriteString("   2  usage: the command line must change\n")
	b.WriteString("   3  store unreachable and NO cache — nothing was read at all\n")
	b.WriteString("   4  `sync` only: not refreshed, though a usable cache survived\n")
	b.WriteString("   5  the store's archive was REFUSED (link, traversal, duplicate, miscount)\n")
	b.WriteString("   6  the store refused the write; change the request\n")
	b.WriteString("   7  the write did NOT happen and a retry is the right response\n")
	b.WriteString("   8  the precondition failed: re-sync, re-derive, re-apply\n")
	b.WriteString("   9  `create` only: the entry ALREADY EXISTS; nothing was written\n")
	b.WriteString("  11  no instance could be decided for this scope; add a line to the table\n")
	b.WriteString("\n`doctor` has its own set, which it prints on every run (`arcs --check` reuses it):\n")
	for _, row := range doctor.ExitLegend {
		fmt.Fprintf(&b, "  %2d  %s\n", row.Code, row.Why)
	}
	return b.String()
}

// negativeNumber is argparse's own `_negative_number_matcher`, transcribed.
//
// 🔴 IT IS WHY `--limit -1` IS A VALUE AND `--limit -h` IS AN ERROR, and both halves were
// measured against the oracle rather than guessed. argparse treats a token beginning with `-` as
// an OPTION unless it looks like a negative number and the parser declares no `-<digit>` options
// — this parser declares none, so the matcher alone decides.
var negativeNumber = regexp.MustCompile(`^-\d+$|^-\d*\.\d+$`)

// looksLikeOption is "argparse would refuse to consume this as a value".
//
// 🔴 FOUR DIVERGENCES LIVED HERE, ALL IN THE DANGEROUS DIRECTION — the Go client SUCCEEDED where
// the oracle refuses. Measured: `append --text -h` exited 0 printing help where the oracle exits
// 2; so did `recall --limit -h`; `recall --scope -weird` exited 3 having taken `-weird` as a
// scope where the oracle exits 2. A caller scripting `cairn append --text "$MSG"` whose message
// happened to start with `-` would have read exit 0 as "the bullet landed".
//
// ⚠ `-` ALONE IS NOT AN OPTION. argparse treats a bare `-` as a positional, and so does this.
func looksLikeOption(token string) bool {
	return strings.HasPrefix(token, "-") && token != "-" && !negativeNumber.MatchString(token)
}

func isHelpFlag(token string) bool { return token == "--help" || token == "-h" }

// usageError is a command line this client refuses. 🔴 IT IS EXIT 2, WHICH IS THE ONE PART OF THE
// USAGE CONTRACT BOTH CLIENTS SHARED. The MESSAGE was not: the Python client's usage text was
// argparse's, and reproducing argparse's wording, its `usage:` line and its `--help` layout in Go
// would have been a large second implementation of a library nobody reads twice. That difference
// was declared in `tests/parity/README.md` (deleted with the oracle; read it at `ec1b756`) and the parity
// harness compared the CODE on these rows.
type usageError struct{ message string }

func (e *usageError) Error() string { return e.message }

func usagef(format string, args ...any) error {
	return &usageError{message: fmt.Sprintf(format, args...)}
}

// Parse turns argv into a verb and its options.
//
// ⚠ IT IS NOT ARGPARSE AND DOES NOT PRETEND TO BE. Three behaviours are deliberately absent, each
// one a place the two clients differ on a malformed command line and agree on a well-formed one:
// argparse's PREFIX ABBREVIATION (`--sc` for `--scope`), its `--help`/`usage:` rendering, and its
// exact refusal wording. What IS reproduced is the accepted SURFACE — which flags exist on which
// verb, `--flag value` and `--flag=value`, global flags before the verb — and the exit code.
func Parse(argv []string) (Verb, Options, error) {
	opts := Options{
		Cache:   DefaultCacheRoot(),
		Timeout: DefaultTimeout,
		Repo:    ".",
		Mode:    report.DefaultMode,
	}
	// 🔴 `--help` AND `-h` ARE RECOGNISED IN A *FLAG POSITION* AND NOWHERE ELSE, and the first
	// version of this scanned the WHOLE argument list — which made `cairn append --text -h` print
	// help and exit 0 where the oracle exits 2, and made `cairn search --scope s -- -h` print help
	// where the oracle passes `-h` through as the QUERY. Both spellings and both positions are
	// honoured (`cairn -h` looked like an unknown SUBCOMMAND to an earlier draft, `cairn recall
	// --help` like a flag `recall` does not take), but a token being CONSUMED AS A VALUE, or
	// sitting after a `--` terminator, is not a flag.
	i := 0
	// `deferred` holds a refusal that must not pre-empt a `--help` appearing later. See the
	// `default` arm below for the measurement.
	var deferred error
	// Global flags, BEFORE the verb — which is also argparse's rule for a parser with
	// subparsers, so this is a shared constraint rather than a simplification.
	for i < len(argv) && strings.HasPrefix(argv[i], "--") {
		if isHelpFlag(argv[i]) {
			return Verb{}, opts, ErrHelpRequested
		}
		if argv[i] == "--" {
			i++
			break
		}
		name, value, hasValue := strings.Cut(argv[i], "=")
		take := func() (string, error) {
			if hasValue {
				return value, nil
			}
			// 🔴 A VALUE THAT LOOKS LIKE AN OPTION IS AN ERROR, NOT A VALUE. See
			// `looksLikeOption` for the four measured divergences this closes.
			if i+1 >= len(argv) || looksLikeOption(argv[i+1]) {
				return "", usagef("cairn: %s expects a value", name)
			}
			i++
			return argv[i], nil
		}
		switch name {
		case "--cache":
			v, err := take()
			if err != nil {
				return Verb{}, opts, err
			}
			opts.Cache = expandUser(v)
			opts.CacheExplicit = true
		case "--timeout":
			v, err := take()
			if err != nil {
				return Verb{}, opts, err
			}
			n, convErr := strconv.Atoi(v)
			if convErr != nil {
				return Verb{}, opts, usagef("cairn: --timeout expects an integer, got %q", v)
			}
			// 🔴 THE SENTINEL IS RESOLVED HERE AND NOWHERE ELSE. On the Python side
			// `--timeout` defaults to `None` so `who` can tell "not given" from an explicit
			// value, which gave every store call site a chance to forget the resolution —
			// and mutating all four to pass the raw `None` through kept the whole suite
			// green, because `None` reaches the socket as NO timeout. Here the default is
			// resolved at parse time, so there is no sentinel to forget; a non-positive
			// value still reaches `UnboundedTimeoutReason`, which refuses it outright.
			opts.Timeout = n
		default:
			// 🔴 DEFERRED, NOT RETURNED, BECAUSE `--help` WINS OVER AN UNKNOWN FLAG ON THE
			// ORACLE — measured in both orders and at both levels: `--bogus-global --help`,
			// `recall --bogus-flag --help` and `recall --help --bogus-flag` all exit 0 with the
			// help text there. argparse collects unrecognised arguments and reports them AFTER
			// parsing, while `-h` fires the moment it is consumed. Returning here made the
			// first of those exit 2.
			if deferred == nil {
				deferred = usagef("cairn: unrecognised global option %q", name)
			}
		}
		i++
	}
	if deferred != nil {
		return Verb{}, opts, deferred
	}
	if i >= len(argv) {
		return Verb{}, opts, usagef("cairn: a subcommand is required (one of: %s)",
			strings.Join(verbNames(), ", "))
	}
	if isHelpFlag(argv[i]) {
		// `cairn -h`: a short flag in the VERB position, which an earlier draft reported as an
		// unknown subcommand.
		return Verb{}, opts, ErrHelpRequested
	}
	verbName := argv[i]
	i++
	var verb Verb
	for _, v := range Verbs() {
		if v.Name == verbName {
			verb = v
			break
		}
	}
	if verb.Name == "" {
		return Verb{}, opts, usagef("cairn: unknown subcommand %q (one of: %s)",
			verbName, strings.Join(verbNames(), ", "))
	}

	accepted := map[string]struct{}{}
	for _, f := range verb.Flags {
		accepted[f] = struct{}{}
	}
	seen := map[string]struct{}{}
	positionalsWanted := 0
	if verb.Name == "search" || verb.Name == "transcript" {
		positionalsWanted = 1
	}
	// `log` takes its action and, for `search` and `read`, ONE operand after it; the verb checks
	// which action needs which (`log.go`).
	if verb.Name == "log" {
		positionalsWanted = -1
	}
	var positionals []string
	// 🔴 `--` ENDS THE FLAGS, AND THE ORACLE HONOURS IT. Measured: `search --scope s -- -h` passes
	// `-h` through as the QUERY there, where a port that kept scanning for help printed help
	// instead — so a caller searching for a literal `-h` got documentation.
	afterTerminator := false
	for i < len(argv) {
		arg := argv[i]
		if afterTerminator {
			positionals = append(positionals, arg)
			i++
			continue
		}
		if arg == "--" {
			afterTerminator = true
			i++
			continue
		}
		if isHelpFlag(arg) {
			return verb, opts, ErrHelpRequested
		}
		if !strings.HasPrefix(arg, "--") {
			if looksLikeOption(arg) {
				if deferred == nil {
					deferred = usagef("cairn: %s does not accept %q (accepts: %s)",
						verb.Name, arg, strings.Join(verb.Flags, ", "))
				}
				i++
				continue
			}
			positionals = append(positionals, arg)
			i++
			continue
		}
		name, value, hasValue := strings.Cut(arg, "=")
		if _, ok := accepted[name]; !ok {
			// Deferred for the same reason as the global arm above: `--help` wins.
			if deferred == nil {
				deferred = usagef("cairn: %s does not accept %q (accepts: %s)",
					verb.Name, name, strings.Join(verb.Flags, ", "))
			}
			// 🔴 THE UNKNOWN FLAG IS SKIPPED WITHOUT CONSUMING A FOLLOWING VALUE, which is
			// argparse's shape too — it collects `--bogus X` as TWO unrecognised arguments.
			// Consuming one would swallow a later `--help` that happened to follow.
			i++
			continue
		}
		seen[name] = struct{}{}
		// 🔴 THE BOOLEAN SET IS SPELLED ONCE, HERE AND IN THE SWITCH BELOW, AND A FLAG ADDED
		// TO ONLY ONE OF THEM IS SILENT: missing from this list, `--check` consumes the next
		// token as its value; missing from the switch, it parses and sets nothing. Both leave
		// a well-formed command line doing the wrong thing at exit 0.
		needsValue := name != "--no-sync" && name != "--list" && name != "--all-scopes" &&
			name != "--json" && name != "--check" && name != "--statuses" && name != "--outline" &&
			name != "--all-repos" && name != "--bullets"
		if !needsValue {
			if hasValue {
				return verb, opts, usagef("cairn: %s takes no value", name)
			}
			if verb.Name == "log" {
				opts.LogFlagsGiven = append(opts.LogFlagsGiven, name)
			}
			switch name {
			case "--all-repos":
				opts.AllRepos = true
			case "--no-sync":
				opts.NoSync = true
			case "--list":
				opts.List = true
			case "--all-scopes":
				opts.AllScopes = true
			case "--json":
				opts.JSON = true
			case "--check":
				opts.Check = true
			case "--statuses":
				opts.Statuses = true
			case "--outline":
				opts.Outline = true
			case "--bullets":
				opts.Bullets = true
			}
			i++
			continue
		}
		if !hasValue {
			// The same rule as the global loop's: a value that looks like an option is an
			// error. `--text=-h` is how a caller passes such a value, on BOTH clients.
			if i+1 >= len(argv) || looksLikeOption(argv[i+1]) {
				return verb, opts, usagef("cairn: %s expects a value", name)
			}
			i++
			value = argv[i]
		}
		// The `log` verb's own flags, kept by name (`log.go`).
		if verb.Name == "log" {
			opts.LogFlagsGiven = append(opts.LogFlagsGiven, name)
			if logOnlyFlags[name] {
				if opts.LogParams == nil {
					opts.LogParams = map[string]string{}
				}
				opts.LogParams[name] = value
				i++
				continue
			}
		}
		// The `transcript` verb's read parameters, collected as the query they become (`transcript.go`).
		if param, ok := transcriptFlags[name]; ok {
			if opts.TranscriptParams == nil {
				opts.TranscriptParams = map[string][]string{}
			}
			opts.TranscriptParams[param] = []string{value}
			opts.TranscriptFlagsGiven = append(opts.TranscriptFlagsGiven, name)
			i++
			continue
		}
		switch name {
		case "--scope":
			opts.Scope = value
		case "--repo":
			opts.Repo = value
		case "--mode":
			opts.Mode = value
		case "--ref":
			opts.Ref, opts.HasRef = value, true
		case "--ref-to":
			opts.RefTo, opts.HasRefTo = value, true
		// ASSIGNMENT, like every other value-bearing arm in this switch: `--tag` is scalar and
		// last-wins, so `--tag a --tag b` means `b`. It appended once, for an AND filter the
		// operator has since dropped; the pair is what keeps `--tag ''` refusable.
		case "--tag":
			opts.Tag, opts.HasTag = value, true
		case "--limit":
			n, err := strconv.Atoi(value)
			if err != nil {
				return verb, opts, usagef("cairn: --limit expects an integer, got %q", value)
			}
			opts.Limit = &n
		case "--page":
			n, err := strconv.Atoi(value)
			if err != nil {
				return verb, opts, usagef("cairn: --page expects an integer, got %q", value)
			}
			opts.Page = &n
		case "--text":
			opts.Text = value
		case "--session":
			opts.Session = value
		case "--file":
			opts.File = value
		case "--if-match":
			opts.IfMatch = value
		case "--base":
			opts.Base = value
		case "--slug":
			opts.Slug = value
		case "--from":
			opts.From, opts.HasFrom = value, true
		case "--section":
			opts.Section, opts.HasSection = value, true
		case "--at":
			opts.At, opts.HasAt = value, true
		case "--max-bytes":
			n, err := strconv.Atoi(value)
			if err != nil {
				return verb, opts, usagef("cairn: --max-bytes expects an integer, got %q", value)
			}
			opts.MaxBytes = &n
		// `--timeout` AFTER the verb is `memo-check`'s (the hook passes `--timeout 1` there, decision
		// 7) and `transcript`'s; it sets the same bound the global flag does, refused the same way.
		case "--timeout":
			n, err := strconv.Atoi(value)
			if err != nil {
				return verb, opts, usagef("cairn: --timeout expects an integer, got %q", value)
			}
			opts.Timeout = n
		case "--id":
			opts.ID, opts.HasID = value, true
		case "--subject":
			opts.Subject = value
		case "--body":
			opts.Body, opts.HasBody = value, true
		case "--body-file":
			opts.BodyFile = value
		case "--ttl":
			opts.TTL = value
		case "--paths-from":
			opts.PathsFrom = value
		case "--min-paths":
			n, err := strconv.Atoi(value)
			if err != nil {
				return verb, opts, usagef("cairn: --min-paths expects an integer, got %q", value)
			}
			opts.MinPaths = &n
		}
		i++
	}
	// 🔴 A DEFERRED REFUSAL OUTRANKS THE REQUIRED-FLAG AND POSITIONAL CHECKS, because it is the
	// one argparse reports: an unrecognised argument is named before "the following arguments are
	// required", and reporting the second would send the caller to fix the wrong thing.
	if deferred != nil {
		return verb, opts, deferred
	}
	for _, need := range requiredFlags[verb.Name] {
		if _, ok := seen[need]; !ok {
			return verb, opts, usagef("cairn: %s requires %s", verb.Name, need)
		}
	}
	if group := requiredOneOf[verb.Name]; len(group) > 0 {
		found := false
		for _, need := range group {
			if _, ok := seen[need]; ok {
				found = true
			}
		}
		if !found {
			return verb, opts, usagef("cairn: %s requires %s", verb.Name, strings.Join(group, " or "))
		}
	}
	if positionalsWanted == -1 {
		if len(positionals) < 1 || len(positionals) > 2 {
			return verb, opts, usagef("cairn: %s takes an action and at most one operand, got %d positional argument(s)",
				verb.Name, len(positionals))
		}
		opts.Action = positionals[0]
		if len(positionals) == 2 {
			opts.Query = positionals[1]
		}
		return verb, opts, nil
	}
	if len(positionals) != positionalsWanted {
		return verb, opts, usagef("cairn: %s takes %d positional argument(s), got %d",
			verb.Name, positionalsWanted, len(positionals))
	}
	if positionalsWanted == 1 {
		if verb.Name == "transcript" {
			opts.Action = positionals[0]
		} else {
			opts.Query = positionals[0]
		}
	}
	return verb, opts, nil
}

// firstVerb is the first bare word of an argument list that names a verb, or "" — which is how
// `cairn recall --help` is told from `cairn --help` without re-running the parser that just
// returned ErrHelpRequested.
func firstVerb(argv []string) string {
	for _, arg := range argv {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		for _, v := range Verbs() {
			if v.Name == arg {
				return arg
			}
		}
	}
	return ""
}

func verbNames() []string {
	var out []string
	for _, v := range Verbs() {
		out = append(out, v.Name)
	}
	return out
}

// Run is the whole client: parse, dispatch, and map every escaping error to its own exit code.
func Run(env Env, argv []string) int {
	// 🔴 BEFORE `Parse`, SO `--help` WARNS TOO, AND BECAUSE THE POSITION WAS COMPARED.
	// The retired `tests/parity/harness.py` diffed the two clients' stderr byte-for-byte, so
	// WHERE in the program the deprecation sweep runs was part of the contract rather than a
	// detail: the Python client emitted the same sweep at the top of its `main()`. Emitting it
	// after `Parse` would have ordered it differently against a usage error on the two sides.
	//
	// The FILE-key half of the sweep cannot happen here — the config path is not known until
	// an alias has been resolved — so `LoadConfigFor` emits that half through the same sink.
	SetDeprecationSink(func(line string) { fmt.Fprintln(env.Stderr, "cairn: "+line) })
	// ⚠ EXCEPT FOR `memo-check`, whose FIRST stderr line must be its `memo-status=` token
	// (scope-mail decision 7): its warnings are held and written right after the token. It is
	// Go-only, so no parity row compares its stderr; every other verb keeps the order above.
	if firstVerb(argv) == "memo-check" {
		deferMemoWarnings(env)
		defer flushMemoWarnings(env)
	}
	WarnDeprecations(envalias.OSDeprecations())

	verb, opts, err := Parse(argv)
	if errors.Is(err, ErrHelpRequested) {
		// 🔴 STDOUT AND EXIT 0. Help is an ANSWER, not a refusal — argparse does the same, and a
		// `--help` on stderr at exit 2 is what a shell pipeline reads as a failure. The verb is
		// taken from the first bare word so `cairn recall --help` documents `recall`.
		fmt.Fprint(env.Stdout, Usage(firstVerb(argv)))
		return ExitOK
	}
	if err != nil {
		flushMemoWarnings(env)
		fmt.Fprintln(env.Stderr, err)
		return ExitUsage
	}
	if opts.Cache == "" {
		// 🔴 A HOME THAT CANNOT BE RESOLVED IS NAMED, NOT GUESSED. The oracle's
		// `Path.home()` raises; a client that fell back to a relative path would write a
		// cache into whatever directory it happened to start in and then report it as the
		// host's store.
		// 🔴 IT NAMES `--cache`, NOT AN ENVIRONMENT VARIABLE, AND THAT IS A CORRECTION.
		// This line used to read "neither $HOME nor CAIRN_CACHE_ROOT is set" — but there
		// is no `CAIRN_CACHE_ROOT`: `readstore.go`'s `DefaultCacheRoot` records that the
		// override was written, caught by the parity gate as a capability the oracle does
		// not have, and DELETED. So the message sent an operator to set a variable
		// nothing reads, which is worse than naming nothing. `--cache` exists on every
		// verb and is the remedy that works.
		fmt.Fprintln(env.Stderr, "cairn: cannot resolve a cache root — $HOME is not set "+
			"and no --cache was given, so there is nowhere to read or write the store cache.")
		return ExitUsage
	}
	// 🔴 THE READ LEDGER IS OPENED HERE, AFTER EVERY USAGE REFUSAL ABOVE, SO A REFUSED CALL CANNOT
	// RECORD. Each verb records at the point its content is in hand (`readledger.go`).
	env.ledger = openReadLedger(verb.Name)
	code, runErr := verb.Run(env, opts)
	flushMemoWarnings(env)
	if runErr == nil {
		return code
	}

	var unrouted *UnroutedScope
	if errors.As(runErr, &unrouted) {
		// 🔴 NEITHER A READ CODE NOR A WRITE CODE. No store was chosen, so a caller told 3
		// would read "the store was unreachable" and a caller told 7 would read "the write
		// failed" — both statements about a store this run never picked.
		fmt.Fprintf(env.Stderr, "🔴 cairn: REFUSING — %s\n", unrouted.Detail)
		return ExitUnrouted
	}
	var badConfig *RoutingConfigError
	if errors.As(runErr, &badConfig) {
		// 🔴 THE SAME CODE AS AN UNROUTED SCOPE, DELIBERATELY. Both mean "this client could
		// not decide which instance to use and did nothing"; the remedy for both is a file
		// the operator owns. A second code would ask every consumer to learn a distinction
		// neither of them can act on differently.
		fmt.Fprintf(env.Stderr, "🔴 cairn: REFUSING — %s\n", badConfig.Detail)
		return ExitUnrouted
	}
	var refused *WriteRefused
	if errors.As(runErr, &refused) {
		// 🔴 THE STORE ANSWERED, AND THE ANSWER IS NO. Printed with the server's own
		// `X-Store-Status`, because that token is what distinguishes the four 404s from each
		// other (`scope-unknown` vs `ref-unknown`) and a 405 (`read-only`) — which means
		// "the write path is not deployed on the running image", i.e. an operator problem
		// and not a caller problem, and which reads exactly like a wrong URL.
		fmt.Fprintf(env.Stderr, "🔴 cairn: the store REFUSED the write [%s] — %s\n",
			refused.Status, refused.Detail)
		return refused.ExitCode
	}
	var corruptErr *StoreCorrupt
	if errors.As(runErr, &corruptErr) {
		// 🔴 LOUD, and never absorbed into "served from cache".
		fmt.Fprintf(env.Stderr, "🔴 cairn: REFUSED the archive — %s\n", corruptErr.Reason)
		return ExitCorrupt
	}
	var unreachableErr *StoreUnreachable
	if errors.As(runErr, &unreachableErr) {
		// 🔴 A WRITE AND A READ DO NOT SHARE A CODE HERE. Exit 3 is "store-unreachable, no
		// cache" — a statement about what was DISPLAYED. On a write nothing was displayed
		// and, more importantly, nothing was RECORDED; a caller that read 3 as "the read
		// came back empty" would carry on believing the bullet landed.
		if verb.Writes {
			fmt.Fprintf(env.Stderr, "🔴 cairn: the write did NOT happen — %s\n"+
				"          Nothing was queued and nothing was written locally. "+
				"Re-run when the store is reachable.\n", unreachableErr.Reason)
			return ExitWriteUnreachable
		}
		// Reached only by a config failure outside `ResolveState`; still named.
		fmt.Fprintf(env.Stderr, "🔴 cairn: %s — %s\n", StateNoCache, unreachableErr.Reason)
		return ExitUnreachableNoCache
	}
	// ⚠ EVERYTHING ELSE IS A READER ERROR — a missing store root, an unreadable entry, an
	// unreadable scope directory — and it exits 3, which is what the reader's own contract says
	// those mean.
	//
	// ✅ AT THOSE TWO DEPTHS THE ORACLE NOW REACHES THE SAME NUMBER BY THE SAME ROUTE, AND THE
	// THREE CLAIMS THAT STOOD HERE ARE DELETED BECAUSE ALL THREE WERE FALSE. This comment said
	// the oracle "prints a traceback at exit 1", that this was "a genuine divergence and it is
	// in the good direction", and that it was "declared in `tests/parity/README.md` rather than
	// reproduced". #111 grew the oracle's `main()` the reader-error rung this function always
	// had, and `entry_files_in` stopped swallowing `EACCES` on the scope directory. MEASURED on
	// both clients at both depths: byte-identical stderr and exit 3 on all four (verb × depth),
	// gated by four rows in `tests/parity/harness.py` until it was deleted with the oracle.
	//
	// ⚠ WHAT REMAINS IS ONE DEPTH UP — THE CACHE ROOT — AND IT IS STILL OPEN IN BOTH ITS MODES,
	// declared in `tests/parity/README.md` residual 4 rather than closed (that table is deleted
	// with the oracle — read it at `ec1b756`; `claudedocs/plan-cairn-v1-event-log.md` §6.3 records the
	// disposition and the coverage gap it left). Without `x` the root
	// never reaches a verb at all: the oracle's `resolve_state` raises at exit 1 while
	// `ResolveState` here answers `store-unreachable, no cache` at 3, which is the branch above
	// and not this one. WITH `x` and without `r` (mode 0111) the stamp read succeeds and
	// `Validate`'s and `Routes`' own root listings are reached — those hand this arm a raw
	// `*os.PathError`, so the number is 3 but the TEXT is not the reader's sentence, and the
	// oracle died with a traceback at 1. That row, not this paragraph, held the closing condition.
	fmt.Fprintf(env.Stderr, "🔴 cairn: %s\n", runErr)
	return ExitUnreachableNoCache
}

// Doctor is the one call for every fact a reader otherwise assembles by hand.
//
// 🔴 EVERY CONFIGURED INSTANCE, CHECKED SEPARATELY, SO A HEALTHY ONE CANNOT MASK A BROKEN ONE.
// The checks are per-instance rows rather than a merged verdict, and the exit code is the
// WORST of them: one reachable store must never make a second one that is down look measured.
// On a host with one instance the rows are exactly what they always were — no prefix, no extra
// section — because there is nothing to disambiguate.
func Doctor(env Env, opts Options) (int, error) {
	routing, err := Discover(nil)
	if err != nil {
		return 0, err
	}
	if refusal := refuseSharedCache(env, routing, opts, "doctor"); refusal != 0 {
		return refusal, nil
	}
	// `*`: per-scope visibility and counts name every scope (decision 3a).
	env.recordRead("", LedgerAllScopes)
	var checks []doctor.Check
	for _, instance := range routing.Instances {
		rows, rowErr := doctorInstance(opts, routing, instance)
		if rowErr != nil {
			return 0, rowErr
		}
		checks = append(checks, rows...)
	}
	if opts.JSON {
		fmt.Fprintln(env.Stdout, doctor.JSON(checks))
	} else {
		fmt.Fprintln(env.Stdout, doctor.Render(checks))
	}
	return doctor.ExitCode(checks), nil
}

// doctorInstance is the checks for ONE instance, named after it when this host is routing.
//
// 🔴 THE NAME CARRIES THE ALIAS, NOT THE DETAIL TEXT. `doctor --json` is consumed by machine
// and `Render` aligns on the name column, so an alias buried in prose would be unreadable to
// both. `<alias>/<check>` keeps every row addressable and sorts together.
func doctorInstance(opts Options, routing Routing, instance Instance) ([]doctor.Check, error) {
	// 🔴 THE READER'S RESOLUTION IS NOT `--cache`, AND THE TWO ARE DIFFERENT QUESTIONS. This
	// row answers "which directory does this host's READER resolve", which is the default root
	// for the default instance and the per-alias sibling for any other — an override invented
	// here would make `doctor` report a root the reader would not actually use.
	readRoot := ""
	if !instance.IsDefault() {
		var err error
		readRoot, err = CacheRootFor(instance.Alias)
		if err != nil {
			return nil, err
		}
	}
	resolved := ResolveReadStore(readRoot)

	// 🔴 THE CONFIG LOAD HAPPENS EVEN UNDER `--no-sync`, AND THAT IS A FIX. It is a local file
	// read, so "is a credential configured on this host" is answerable with the network
	// switched off — and the first version skipped it, which made `doctor --no-sync` report
	// `token PROBLEM: no token is configured` on a host whose token was sitting in its config
	// file unread. A check that says PROBLEM about something it never looked at is the same
	// defect as one that says OK about it.
	cfg, cfgErr := LoadConfigFor(instance.Alias)
	tokenReason := ""
	if cfgErr != nil {
		tokenReason = cfgErr.Error()
	}

	var pod doctor.PodFacts
	switch {
	case opts.NoSync:
		pod = doctor.PodFacts{Reason: "--no-sync was given, so the store was never contacted"}
	case cfgErr != nil:
		pod = doctor.PodFacts{Reason: cfgErr.Error()}
	default:
		pod = ProbeStore(cfg, opts.Timeout)
	}
	if err := pod.Validate(); err != nil {
		return nil, err
	}

	cache, err := instanceCache(opts, instance.Alias)
	if err != nil {
		return nil, err
	}
	// 🔴 THE FROZEN MIRROR BELONGS TO THE DEFAULT INSTANCE ALONE. It is the pre-cutover local
	// store this host migrated FROM, so there is exactly one of it however many instances are
	// configured; reporting it under each would state one fact N times and make N-1 of the
	// rows a claim about a directory that instance has nothing to do with.
	mirror := ""
	if instance.IsDefault() {
		mirror = MirrorRoot()
	}

	checks := doctor.Collect(doctor.Inputs{
		ResolvedRoot:   resolved.Root,
		StampLines:     resolved.Stamp,
		StampReason:    resolved.Reason,
		CacheRoot:      cache,
		MirrorRoot:     mirror,
		Pod:            pod,
		Token:          cfg.Token,
		HasToken:       cfgErr == nil,
		TokenReason:    tokenReason,
		IdentityRemedy: IdentityRemedy,
	})
	// 🔴 `instanceLabel`, NOT A SECOND `MultiInstance()` CALL — AND THE SECOND SPELLING HAD NO
	// REASON TO EXIST. `instanceLabel`'s own comment says "ONE spelling, because every read
	// verb needs it and a second copy is a second place for the count-versus-table confusion
	// to come back"; this function open-coded the predicate in the same change that wrote that
	// sentence. Nothing here needs a different question — `doctor` labels exactly when the
	// banners do — so the comment was false rather than the copy justified. One consequence is
	// mechanical: a mutant over `instanceLabel` now reaches `doctor`'s row names too, where
	// before it could not.
	prefix := instanceLabel(routing, instance.Alias)
	if prefix == "" {
		return checks, nil
	}
	named := make([]doctor.Check, 0, len(checks))
	for _, check := range checks {
		named = append(named, doctor.Check{
			Name:   prefix + "/" + check.Name,
			State:  check.State,
			Detail: check.Detail,
		})
	}
	return named, nil
}

// MirrorRoot is the frozen pre-cutover store, if this deployment has one.
//
// 🔴 UNSET IS THE DEFAULT, and `doctor` reports NOT-OBSERVABLE rather than OK for it. A
// deployment that migrated from a local store points this at the old root so `doctor` can confirm
// its entry files are read-only; one that never had a local store has nothing to name, and
// claiming "it does not exist" about a path nobody configured would be a statement about the
// operator's disk that this code cannot support.
func MirrorRoot() string {
	raw := strings.TrimSpace(getenv(MirrorRootEnv))
	if raw == "" {
		return ""
	}
	return expandUser(raw)
}

// IdentityRemedy is how an operator reads the identity and the DECLARED allowlist behind a token.
//
// 🔴 IT IS A REMEDY, NOT A STEP THIS COMMAND TAKES: `doctor` never reads a secret and never
// shells `kubectl`.
const IdentityRemedy = "`kubectl -n subsystem-store exec deploy/subsystem-store-api -- " +
	"cut -d' ' -f2,3 /run/secrets/subsystem-store/token` " +
	"(fields 2 and 3 are the identity and the allowlist; field 1 is the secret)"
