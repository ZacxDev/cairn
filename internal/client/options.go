package client

import (
	"strings"

	"github.com/ZacxDev/cairn/internal/report"
)

// Options is one parsed invocation. Every verb reads the same struct so a flag cannot mean two
// things depending on which subcommand consumed it.
type Options struct {
	Cache string
	// CacheExplicit records that `--cache` was GIVEN, not merely defaulted.
	//
	// 🔴 THE DEFAULT AND AN EXPLICIT VALUE EQUAL TO IT ARE DIFFERENT FACTS, and comparing the
	// value against the default cannot tell them apart. With more than one instance the
	// default must be resolved PER INSTANCE while an explicit `--cache` pins one directory,
	// so the difference decides whether a fan-out is allowed at all.
	CacheExplicit bool
	Timeout       int

	Scope  string
	Repo   string
	NoSync bool

	Mode string
	// Ref / HasRef separate "no `--ref` was given" from "`--ref` with an empty value", which
	// still narrows and finds nothing. The reader's own `RecallOptions` carries the same pair
	// for the same reason.
	Ref    string
	HasRef bool
	// RefTo / HasRefTo is the REVERSE lookup — `--ref-to <system>:<id>`, "only entries whose
	// `refs:` carries this". Same two-state discriminator, same reason. `--ref` names an
	// ENTRY and this names something an entry POINTS AT, so they compose rather than conflict.
	RefTo    string
	HasRefTo bool
	// Tag / HasTag is the CATEGORY narrowing — `--tag <name>`, SCALAR and last-wins like every
	// other value-bearing flag on this struct.
	//
	// 🔴 IT WAS REPEATABLE WITH AND SEMANTICS AND IS NOT ANY MORE, ON AN OPERATOR DECISION
	// RATHER THAN A GATE. Nobody had asked for the repetition, and the choice between AND and OR
	// had no author of record; a scalar flag needs neither, and the parser's ordinary assignment
	// arm is then the correct one rather than the silent hazard an append existed to avoid.
	//
	// ⚠ IT CARRIES A `Has…` FOR THE REASON `Ref` AND `RefTo` DO: `--tag ''` is a present operand
	// that names no category and must be REFUSED at exit 2, not read as "no filter was sent",
	// and one string cannot hold both states. `report.RecallOptions.Tag` carries the same note.
	//
	// ⚠ OPERAND AS WRITTEN, NOT FOLDED. `report.canonicalTag` is the one place it is folded, so
	// this client and the pod cannot disagree about what a query named.
	Tag    string
	HasTag bool
	List   bool
	// Limit / Page are pointers because `nil` is a DIFFERENT REQUEST from any integer: it is
	// `--limit` that selects full-body mode, and defaulting it at the call site would make
	// "the caller asked for a cap" indistinguishable from "the caller asked for nothing",
	// which is the distinction `mode` is derived from.
	Limit *int
	Page  *int

	Query     string
	AllScopes bool

	JSON bool

	// PathsFrom and MinPaths are `associate`'s: where the path list is read from (`-` is stdin)
	// and how many paths must name an entry for it to count as matched (nil = the default).
	PathsFrom string
	// Bullets is `parse --bullets`: the input is one journal body, not an entry.
	Bullets  bool
	MinPaths *int
	// Check is `routes --check`: grade the table rather than only printing it.
	Check bool

	Text    string
	Session string
	File    string
	IfMatch string
	// Base is `validate --file`'s `--base PATH`: the entry bytes the draft is judged against
	// for "is this bullet new" (kinds) and "does this add a lifecycle marker" (the freeze).
	Base string

	// Slug and From are the arc-registry verbs' operands: `--slug` names the arc under its home
	// scope, and `--from` is the registration payload's JSON file (`-` for stdin).
	Slug string
	From string

	// The arc read views (`arc-show`): `--outline`, or a page of one section (`--section`, from
	// `--from`, bounded by `--limit` and `--max-bytes`, checked against `--at`). On `arc-show`,
	// `--from` is the page's start index — the same field `arc-register` reads as its payload path,
	// sent to the pod as the text given. Each `Has…` records that the flag was GIVEN, so a flag given
	// an empty value is still sent (and refused by the pod) rather than dropped as if absent.
	Outline    bool
	Section    string
	HasSection bool
	HasFrom    bool
	At         string
	HasAt      bool
	MaxBytes   *int

	// The memo verbs' operands (scope-mail decision 8). `--id` is kept as the TEXT given, with a
	// `Has…`, so the verb can refuse a malformed id at exit 2 with the value named; `--body` carries
	// a `Has…` because an EMPTY body given on purpose and no body at all are different requests
	// (`--body-file` is then the other one).
	Statuses bool
	ID       string
	HasID    bool
	Subject  string
	Body     string
	HasBody  bool
	BodyFile string
	TTL      string

	// The `transcript` verb's operands (transcripts S8): the action positional, and every read flag
	// as the query parameter it becomes, with the flags given — so the verb can refuse one its action
	// does not take rather than send it.
	Action               string
	TranscriptParams     map[string][]string
	TranscriptFlagsGiven []string

	// The `log` verb's operands (Phase 1 of the v1 event-log plan): the action is [Options.Action],
	// a search's query or a read's session is the second positional ([Options.Query]), and every
	// `log`-only flag is kept by name, with every flag given — so the verb can refuse one its action
	// does not take.
	LogParams     map[string]string
	LogFlagsGiven []string
	// AllRepos is `log list|search --all-repos`: widen past the current repo's records (log.go).
	AllRepos bool
}

// Selection is recall's FLAGS mapped onto the reader's arguments.
type Selection struct {
	Mode  string
	Limit int
	Page  int
}

// RecallSelectionFor is the ONE place that mapping happens.
//
// 🔴 `--limit` IS WHAT SELECTS THE PRE-DIGEST FULL-BODY MODE, AND NOTHING ELSE DOES. Defaulting
// `limit` to the entry limit at the call site would make "the caller asked for a cap"
// indistinguishable from "the caller asked for nothing".
func RecallSelectionFor(list bool, limit, page *int) Selection {
	mode := report.DefaultMode
	switch {
	case list:
		mode = "list"
	case limit != nil:
		mode = "full"
	}
	sel := Selection{Mode: mode, Limit: report.DefaultEntryLimit, Page: 1}
	if limit != nil {
		sel.Limit = *limit
	}
	if page != nil {
		sel.Page = *page
	}
	return sel
}

// selectors is the three flags that select DIFFERENT THINGS, with what each selects.
//
// ⚠ `--search` IS ABSENT FROM THIS PORT'S TABLE, AND ITS ABSENCE IS NOT AN OMISSION. The oracle
// shares this predicate between its reader's own CLI (which has a `--search` flag) and the
// client's `recall` subcommand (which does not — `search` is a separate verb). The client can
// never supply `--search`, so a row for it here would be a branch no input reaches, and the
// message it would produce is unreachable. What IS preserved is the ORDER and the WORDING of the
// three refusals the client can actually produce.
var selectors = [][2]string{
	{"--ref", "one entry's body"},
	{"--list", "the whole index"},
}

// RejectRecallFlags is the flag combinations recall REFUSES, as a message — or "" if coherent.
//
// 🔴 REJECTED, NOT SILENTLY RECONCILED. Every combination below has an obvious "sensible" reading
// and they are DIFFERENT readings, so honouring one would give the caller output they did not ask
// for and no sign of it.
//
// 🔴 THE ORDER IS THE CONTRACT. A call carrying two incoherent pairs gets ONE message, and which
// one it gets is what a test over a single pair cannot see.
// ⚠ `hasRef` IS A FLAG, NOT `ref != ""`. The oracle tests `ref is not None`, so `--ref ”`
// COUNTS as a selector and refuses alongside `--list` — an empty ref still narrows and finds
// nothing, which is a different request from not passing one.
func RejectRecallFlags(hasRef bool, list bool, limit, page *int) string {
	var chosen []string
	what := map[string]string{}
	for _, row := range selectors {
		what[row[0]] = row[1]
		if (row[0] == "--ref" && hasRef) || (row[0] == "--list" && list) {
			chosen = append(chosen, row[0])
		}
	}
	if len(chosen) > 1 {
		descriptions := make([]string, 0, len(chosen))
		for _, flag := range chosen {
			descriptions = append(descriptions, what[flag])
		}
		return strings.Join(chosen, " and ") + " select different things (" +
			strings.Join(descriptions, " vs ") + "). Pass one."
	}
	if list && limit != nil {
		return "--limit is a cap on entry BODIES and --list prints none; " +
			"the index is never truncated. Drop one."
	}
	if page != nil && (hasRef || limit != nil) {
		return "--page pages the INDEX, and --ref/--limit print no index at all. Drop one."
	}
	return ""
}
