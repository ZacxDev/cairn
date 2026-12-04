package report

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ZacxDev/cairn/internal/store"
)

// LISTING_PAGE_SIZE — 🔴 THE INDEX IS CAPPED, AND THE CAP IS LOUD. Every line is ~60
// bytes, so an index that grows with the store forever is a per-session cost with no
// ceiling; 100 lines is ~6 KB, still smaller than the ONE featured body it sits above on
// a large entry. Past the cap the remainder is COUNTED and `?page=N` reaches it — nothing
// is dropped and nothing is silent.
//
// ⚠ IT IS A LISTING CAP AND NOT A SELECTION RULE: the scope total still counts every
// entry, and the truncation notice names both the count and the parameter.
const ListingPageSize = 100

// FocusMinPaths is `subsystem_recall.FOCUS_MIN_PATHS`: ONE quoted path is enough to
// feature an entry.
//
// ⚠ IT IS A READER'S FLOOR AND NOT THE WRITER'S. The writer answers "what did I
// touch?" and wants corroboration; this answers "what is being worked on", where a
// single handoff doc naming one entry is the whole signal there is.
const FocusMinPaths = 1

// ⚠ `ErrFocusSelectorUnported` IS GONE, AND ITS CLOSING CONDITION IS WHY. P1b refused a
// non-empty focus window by name on the stated grounds that the store API never sends
// one — true of the pod, false of the CLI, which builds a window out of the repo's
// newest handoff doc on the commonest invocation of `recall`. The condition AGENTS.md
// recorded for deleting the error was "`associate_paths` ported with a red-at-baseline
// differential test"; `store.AssociatePaths` is that port and
// `store.TestAssociatePathsMatchesTheOracle` is that test, so the error and its guard
// are deleted together as promised rather than left as a branch no caller can reach.

// RecallReport is one deterministic answer to "what does the index already record here?".
type RecallReport struct {
	Status    string
	Scope     string
	StoreRoot string

	// Entries are the bodies this report PRINTS — one in digest mode, one for a `?ref=`,
	// up to Limit in full mode, none in list mode.
	Entries []RecalledEntry

	// TotalInScope is entries the scope holds, BEFORE any cap. The truncation
	// discriminator.
	TotalInScope int

	Limit int

	// Ref/HasRef is the `?ref=` narrowing. HasRef separates "no ref was sent" from
	// "`?ref=` with an empty value", which still narrows and finds nothing.
	Ref    string
	HasRef bool

	// RefTo/HasRefTo is the `?ref-to=` REVERSE-LOOKUP narrowing, in its CANONICAL spelling
	// (system half folded, id half byte-identical) so the rendered line and a query written
	// `?ref-to=GitHub:…` agree. HasRefTo separates the same two states HasRef does.
	//
	// ⚠ IT IS SET ON EVERY STATUS THE NARROWING REACHED, and NOT on `scope-absent` or
	// `scope-unreadable` — both of those return before the filter runs, because neither is
	// an answer the filter could change and printing "narrowed to X" above "this scope does
	// not exist" would suggest the narrowing is why nothing came back.
	RefTo    string
	HasRefTo bool

	// RefToScopeTotal is how many entries the scope held BEFORE the ref-to filter ran.
	//
	// 🔴 IT EXISTS SO THE FILTER CANNOT HIDE WHAT IT REMOVED. `TotalInScope` is the set the
	// report is ABOUT, which after a narrowing is the matching entries; without this second
	// number a reader could not tell "2 entries reference this" from "the scope holds 2
	// entries". The rendered ref-to line prints both.
	RefToScopeTotal int

	// RefToMatched is how many entries in the scope CARRY the ref-to: the numerator of the
	// rendered ref-to line, and the number `RefToScopeTotal` is the denominator of.
	//
	// 🔴 IT IS A STORED COUNT RATHER THAN A DERIVATION, AND THE PENDULUM SWUNG TWICE BEFORE
	// IT BECAME ONE. Both mistakes printed a false sentence about the store, both in BOTH
	// implementations at once, so no assertion comparing the two could see either:
	//
	//   1. Reading `TotalInScope` — the scope's own total on the `ref-to-absent` branch, so
	//      the report can say how much WAS read — printed "3 of 3 entries in `<scope>/`
	//      reference it" for a ref NONE of them carried.
	//   2. Fixing that by short-circuiting the numerator to 0 whenever the status is
	//      `ref-to-absent` printed "0 of 3 … reference it", and "NO ENTRY REFERENCES <X>",
	//      on a `--ref A --ref-to B` run where A does not carry B and other entries DO.
	//      `ref-to-absent` is reached TWO ways — nothing in the scope matched, and the named
	//      entry is not among the ones that did — and a status cannot tell them apart.
	//
	// Both were caught by reading a regenerated golden. The field is set once, from the
	// filter's own result, on the only branch that runs the filter.
	RefToMatched int

	// Tag is the `?tag=` CATEGORY narrowing, FOLDED. `""` means no filter was sent — and unlike
	// `RecallOptions.Tag` this needs no `Has…` companion, because `validateTag` has already
	// refused an operand that folds away, so a report can never hold a present-but-empty tag.
	//
	// ⚠ SET ON EVERY STATUS THE NARROWING REACHED, and NOT on `scope-absent` or
	// `scope-unreadable`, for the reason `RefTo`'s own note gives: both return before the
	// filter runs, and announcing a narrowing above "this scope does not exist" would suggest
	// the narrowing is why nothing came back.
	Tag string

	// TagScopeTotal is how many entries were in play BEFORE the tag filter ran — which is the
	// scope's own total, or the `ref-to`-narrowed count when both filters are present, because
	// the tag filter runs second.
	//
	// 🔴 IT EXISTS SO THE FILTER CANNOT HIDE WHAT IT REMOVED, exactly as `RefToScopeTotal`
	// does: without a second number a reader cannot tell "2 entries carry this tag" from "the
	// scope holds 2 entries". The rendered tag line prints both.
	TagScopeTotal int

	// TagMatched is how many of those entries carry the tag: the numerator of the rendered tag
	// line.
	//
	// 🔴 A STORED COUNT TAKEN FROM THE FILTER'S OWN RESULT, NEVER DERIVED FROM A STATUS. That
	// is not a preference — it is `RefToMatched`'s measured lesson applied before it can be
	// re-learned here, and the mechanism is identical: `tag-absent` is reached TWO ways (nothing
	// in the set carried it, and the `--ref` operand is not among the ones that did), and a status
	// cannot tell them apart. Deriving the numerator from the status printed "0 of N" over a
	// scope where other entries DID match, in both implementations at once, so no assertion
	// comparing the two could see it. Read this field; do not re-derive it.
	TagMatched int

	// Candidates are the filenames an ambiguous ref named. The resolver never picks; nor
	// does this.
	Candidates []string

	// KnownScopes is every scope the (already narrowed) index holds — printed on
	// `scope-absent` so a typo'd or unexpectedly-normalized scope is visible instead of
	// reading as "nothing recorded yet".
	KnownScopes []string

	// Malformed are entry files in THIS scope that could not be indexed. Rendered on
	// every status, before anything else. These are NOT in Entries, Listing or
	// TotalInScope: they never became entries, and counting them as if they had would be
	// the silent short index the collecting loader exists to avoid.
	Malformed []store.MalformedEntry

	// MalformedElsewhere is the same, in every OTHER scope of the store.
	MalformedElsewhere []store.MalformedEntry

	Mode string

	// Listing is ONE PAGE of the index, newest-first by file mtime. It is a PAGE and not
	// a filter: ListingTotal counts every entry in the scope and the renderer prints the
	// remainder with the `?page=` that reaches it.
	Listing      []RecalledEntry
	ListingTotal int
	ListingPage  int
	ListingPages int

	// FeaturedBasis is which selector chose Entries[0], in words. Set in digest mode
	// only, and never empty there: a featured entry with no stated basis is the implicit
	// pick this package refuses to make.
	FeaturedBasis string
}

// PageIsPastTheEnd is 🔴 THE ONE PLACE THIS QUESTION IS ASKED. Three renderer branches
// need it — the index header, the page notice and list mode's completeness line — and the
// oracle's first shipped version answered it separately in each, which is how a header
// printed `entries 801–800 of 150 (page 9 of 2)` while the notice directly under it was
// correct.
func (r RecallReport) PageIsPastTheEnd() bool { return r.ListingPage > r.ListingPages }

// RendersNarrowedSet answers the one question the ref-to header's second clause makes a
// claim about: does anything BELOW that line report on the entries the filter kept?
//
// 🔴 IT IS THE RENDER DECISION AND NEVER A STATUS NAME — THE SAME MISTAKE AS `RefToMatched`'s,
// ONE LEVEL OUT, AND MEASURED WRONG THE SAME WAY. The clause was first derived as
// `Status != StatusRefToAbsent`, whose comment asserted that was false on `ref-to-absent` and
// on nothing else. Three other shapes count matched entries and then render none of them, so
// each printed "everything below is about those N" over a body that is about no entry at all:
// `ref-absent` (`--ref <no such entry> --ref-to <carried by others>`), `ref-ambiguous` (whose
// own sentence says "nothing was surfaced"), and a `list`-mode `--page` past the end (whose
// notice says "Nothing was listed here").
//
// ⚠ AND `PageIsPastTheEnd()` IS NOT THE MISSING TERM EITHER — the SAME page past the end in
// `digest` mode still prints the featured body, so it does report on a matched entry. That
// case is the control separating this predicate from any spelling built out of statuses and
// page arithmetic.
//
// `Entries` and `Listing` are the only two sets below the header that can hold an entry THE
// FILTER KEPT, and after the filter both hold matched entries exclusively — so their emptiness
// IS the question, and it stays the question if a status is added or a branch moves.
//
// ⚠ NOT "the only two sets the renderer prints below the header", which is what this said and
// is false: `Candidates`, `Malformed`, `MalformedElsewhere` and `KnownScopes` all print below
// it. None of them can carry a matched entry — candidates are filenames offered by an
// AMBIGUOUS ref, the two malformed sets are rejects the filter never saw because they never
// reached the index, and `KnownScopes` is a list of scope names — so the predicate is
// unaffected. The sentence was wrong; the claim under it was not.
func (r RecallReport) RendersNarrowedSet() bool {
	return len(r.Entries) != 0 || len(r.Listing) != 0
}

// ListingBeforePage is index rows on EARLIER pages. 0 on a page past the end: nothing was
// listed there, so "before" describes no position.
func (r RecallReport) ListingBeforePage() int {
	if r.PageIsPastTheEnd() {
		return 0
	}
	return (r.ListingPage - 1) * ListingPageSize
}

// ListingAfterPage is index rows on LATER pages — what a truncation notice is about.
//
// 🔴 THE BUG THIS EXISTS FOR. The notice originally fired on "this page does not hold the
// whole index", which is TRUE ON THE LAST PAGE TOO. On page 2 of 2 it therefore announced
// page 1's 100 entries as still unseen and routed the reader to a `page=3` that does not
// exist: a false truncation notice contradicting the correct header on the line above it.
func (r RecallReport) ListingAfterPage() int {
	if r.PageIsPastTheEnd() {
		return 0
	}
	if n := r.ListingTotal - r.ListingBeforePage() - len(r.Listing); n > 0 {
		return n
	}
	return 0
}

// Omitted is entries in the scope whose BODY was not printed.
//
// A `?ref=` run reports 0: one of four is a NARROWING, not a truncation, and calling it
// an omission trains the reader to ignore the real one.
func (r RecallReport) Omitted() int {
	if r.HasRef {
		return 0
	}
	if n := r.TotalInScope - len(r.Entries); n > 0 {
		return n
	}
	return 0
}

// Caveat is what this window can and cannot see — CaveatText, and nothing local.
//
// 🔴 `Listing`, NOT `Entries`. Badges are rendered by the index row, which iterates
// Listing; Entries holds only the FEATURED bodies and is a different, usually smaller
// set. Reading Entries here looked right and was silently wrong on the oracle — the
// explanation vanished on an index whose visible `🔴 2 NEAR-MISS` row simply was not among
// the featured entries. Caught by running it, not by reading it.
func (r RecallReport) Caveat() string {
	return CaveatText(r.Scope+"/", badgesPresent(r.Listing))
}

// Recall surfaces an entry's `## What it is` + `## Pointers` +
// `## Nuance / work-history`. READ-ONLY: no clock, no network, no git, no prompt.
//
// Guard order — each reachable by an input no earlier guard rejects: the option ladder
// (ValidateRecall, which the caller has already run and which is NOT re-run here, so the
// rule has one site), then the store root, then the store's readability, then the scope,
// then whether anything in it could be read.
//
// 🔴 AN ABSENT SCOPE IS A STATUS, NOT AN ERROR, and that is the single most load-bearing
// decision here. A store holds few scopes while work spans many repos, so "this repo has
// nothing recorded yet" is the ORDINARY outcome. Returning an error would make the common
// case the exceptional one, every caller would wrap the call, and a wrapped call is how
// the genuine errors above get swallowed too.
//
// 🔴 `visible` IS PASSED, NEVER RE-DERIVED. A scope the caller may not see must be absent
// from the INDEX, not filtered out of each answer — see store.LoadStore. Once it is
// absent, `scope-absent` (and its KnownScopes list) is what a refused scope produces,
// which is byte-for-byte what a scope that never existed produces.
func Recall(storeRoot string, opts RecallOptions, visible store.ScopeSet) (RecallReport, error) {
	index, err := store.LoadStore(storeRoot, "recalled", visible)
	if err != nil {
		return RecallReport{}, err
	}
	// Computed ONCE, before any status branch, and handed to every one of them — the
	// MALFORMED block renders on all of them, so deriving it per branch would be the same
	// predicate at six sites, wrong at five.
	bad := index.MalformedIn(opts.Scope)
	badElsewhere := index.MalformedOutside([]string{opts.Scope})

	base := RecallReport{
		Scope:              store.NormalizeRef(opts.Scope),
		StoreRoot:          storeRoot,
		Limit:              opts.Limit,
		Mode:               opts.Mode,
		KnownScopes:        index.Scopes(),
		Malformed:          bad,
		MalformedElsewhere: badElsewhere,
		ListingPage:        1,
		ListingPages:       1,
	}

	entries, scopeErr := index.Entries(opts.Scope)
	if scopeErr != nil {
		var unknown *store.UnknownScopeError
		if !errors.As(scopeErr, &unknown) {
			return RecallReport{}, scopeErr
		}
		out := base
		out.Status = StatusScopeAbsent
		// ⚠ THE RAW REF, UNNORMALIZED, ON THIS BRANCH ONLY — the oracle's own asymmetry.
		// Nothing renders it here (the `scope-absent` branch prints no ref), so
		// normalizing would be a change with no observable effect and one more place for
		// the two to disagree.
		out.Ref, out.HasRef = opts.Ref, opts.HasRef
		return out, nil
	}

	// 🔴 BEFORE `?ref=`, AND BEFORE `scope-empty`. A scope whose every file was rejected
	// reaches both of those branches looking identical to a scope that holds nothing —
	// `ref-absent` would say "nothing recorded under that name yet" and `scope-empty`
	// would say "NOTHING RECORDED YET", and both would be false about a directory full of
	// content. This is the discriminator, and it is the ONLY thing standing between a
	// broken store and a status a consumer reports as an ordinary non-finding.
	if len(entries) == 0 && len(bad) > 0 {
		out := base
		out.Status = StatusScopeUnreadable
		if opts.HasRef {
			out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
		}
		return out, nil
	}

	// 🔴 THE REVERSE-LOOKUP NARROWING GOES HERE: AFTER `index.Entries(opts.Scope)`, WHICH IS
	// AFTER SCOPE AUTHORISATION, AND NEVER BEFORE IT.
	//
	// The index `LoadStore` returned is already narrowed to the scopes this caller may read —
	// that is the ONE narrowing, and `internal/control/README.md` refuses a second. So this
	// filter can only ever remove entries from a set the caller was already entitled to, and
	// it is structurally incapable of surfacing one they were not.
	//
	// 🔴 THE WRONG ORDER IS A REAL AND CHEAP MISTAKE, WHICH IS WHY THE ORDER IS STATED RATHER
	// THAN LEFT TO THE CALL SEQUENCE. "Which entries reference this?" reads like a
	// store-wide question, and the obvious implementation of a store-wide question is a
	// store-wide load — `LoadIndex(storeRoot, Collect, ScopeSet{Unrestricted: true})`, or a
	// `visible` argument quietly dropped — followed by a ref filter. That answers correctly
	// and leaks: the hit set names entries, scopes and refs from directories the caller
	// cannot read. `TestTheRefToFilterNarrowsAfterScopeAuthorisation` is the two-principal
	// guard, and it was watched RED against exactly that ordering.
	//
	// ⚠ `TotalInScope` BECOMES THE NARROWED COUNT, AND THE SCOPE'S OWN TOTAL MOVES TO
	// `RefToScopeTotal`. Every `recalled` branch below already sets `TotalInScope` from the
	// set it is about, and the prose that reads it ("page 1 of 1 of the index for `<scope>/`,
	// which holds N in all") is a statement about the index the reader is looking at. Keeping
	// the scope total there instead would make that sentence claim a page showed 2 of 7 when
	// the narrowed index held exactly 2. The scope total is not dropped — the ref-to line
	// prints both numbers, so what the filter removed stays visible.
	//
	// ⚠ THAT RULE BINDS THE `ref-to-absent` BRANCHES TOO, AND THE ORACLE DISAGREED AT ONE OF
	// THEM. `lib/subsystem_recall.py` passed the SCOPE total on the membership-test branch
	// below while this side passed the narrowed count. The oracle came to match this side,
	// which is the one the rule names, before it was retired.
	//
	// ⚠ AND NO CONSUMER COULD HAVE OBSERVED IT — FIXED BEFORE IT HAD ONE, WHICH IS A NARROWER
	// CLAIM THAN THE DRAFT MADE. That draft called it a LIVE divergence on the grounds that
	// `report_json` serialises the field, and that does not follow: there is no Go JSON
	// payload for a recall report at all, and the oracle's `report_json` had no caller outside
	// `tests/` — `lib/subsystem_recall.py`'s own `--json` entrypoint passed no `ref_to`, so it
	// could not reach this branch, and `cairn` rendered text. Nothing renders `TotalInScope` here
	// either, so no byte-diff gate could see it. Worth keeping the two sides agreed on a
	// field's MEANING; not worth reading as a shipped defect.
	scopeTotal := len(entries)
	if opts.HasRefTo {
		want, parseErr := store.ParseTaskRef(opts.RefTo)
		if parseErr != nil {
			// Unreachable from either real caller — `ValidateRecall` refuses a malformed
			// operand before this function runs. Returned rather than ignored so a future
			// caller that skips validation cannot silently narrow to everything.
			return RecallReport{}, parseErr
		}
		// The canonical spelling, so the rendered line and a `?ref-to=GitHub:…` agree.
		base.RefTo, base.HasRefTo = want.String(), true
		base.RefToScopeTotal = scopeTotal
		matching := make([]store.Entry, 0, len(entries))
		for _, e := range entries {
			if store.EntryReferences(e, want) {
				matching = append(matching, e)
			}
		}
		// 🔴 ON `base`, FROM THE FILTER'S OWN RESULT, BEFORE ANY STATUS BRANCH. It is the one
		// number the rendered ref-to line's numerator may be read from — see the field's own
		// header for the two false sentences that came out of deriving it instead.
		base.RefToMatched = len(matching)
		if len(matching) == 0 {
			out := base
			out.Status = StatusRefToAbsent
			out.TotalInScope = len(entries)
			if opts.HasRef {
				out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
			}
			return out, nil
		}
		entries = matching
	}

	// 🔴 THE SET THE `ref-to` MEMBERSHIP TEST BELOW IS ABOUT, CAPTURED BEFORE THE TAG FILTER
	// NARROWS `entries` AGAIN — AND KEEPING IT IS WHAT MAKES THE TWO NON-FINDINGS
	// ATTRIBUTABLE. Without it, `--ref X --ref-to Y --tag Z` where X carries Y but not Z would
	// take the `ref-to` branch and print "`X` DOES NOT REFERENCE `Y`", which is FALSE: X
	// references Y, and the thing it lacks is the tag. Each filter's own non-finding has to be
	// tested against that filter's own result, and after a second narrowing `entries` is the
	// intersection and can answer for neither.
	//
	// ⚠ IT IS AN ALIAS, NOT A COPY, AND THAT IS SAFE HERE FOR A STATED REASON: the tag filter
	// below appends into a FRESH slice and rebinds `entries`, so nothing ever writes through
	// this alias. A filter that sorted or truncated in place would need a copy.
	refToNarrowed := entries

	// 🔴 THE CATEGORY NARROWING GOES HERE: AFTER `index.Entries(opts.Scope)`, WHICH IS AFTER
	// SCOPE AUTHORISATION, AND NEVER BEFORE IT.
	//
	// The index `LoadStore` returned is already narrowed to the scopes this caller may read —
	// that is the ONE narrowing, and `internal/control/README.md` refuses a second. So this
	// filter can only ever remove entries from a set the caller was already entitled to, and it
	// is structurally incapable of surfacing one they were not.
	//
	// 🔴 THE WRONG ORDER IS THE SAME REAL, CHEAP MISTAKE THE `ref-to` FILTER NAMES ONE
	// PARAGRAPH UP, AND IT IS EASIER TO MAKE HERE. "Every marketing entry, across scopes" reads
	// even more like a store-wide question than a reverse lookup does, and the obvious
	// implementation of a store-wide question is a store-wide load —
	// `store.LoadStore(storeRoot, verb, store.Unrestricted())`, or a `visible` argument quietly
	// dropped — followed by a tag filter. That answers correctly and leaks: the hit set names
	// entries, scopes and tags from directories the caller cannot read, and a TAG is exactly the
	// kind of operand somebody reaches for across a whole store.
	// `TestTheTagFilterNarrowsAfterScopeAuthorisation` is the two-principal guard, and it was
	// watched RED against exactly that ordering.
	//
	// ⚠ `TotalInScope` BECOMES THE NARROWED COUNT AND THE PRE-FILTER TOTAL MOVES TO
	// `TagScopeTotal`, for the reason spelled out above `RefToScopeTotal`: every `recalled`
	// branch sets `TotalInScope` from the set the report is ABOUT, and the prose that reads it
	// is a statement about the index the reader is looking at.
	if opts.HasTag {
		wantTag, tagErr := canonicalTag(opts.Tag)
		if tagErr != nil {
			return RecallReport{}, tagErr
		}
		// The canonical spelling, so the rendered line and a `?tag=Marketing` agree.
		base.Tag = wantTag
		base.TagScopeTotal = len(entries)
		matching := make([]store.Entry, 0, len(entries))
		for _, e := range entries {
			if store.HasTag(e.Tags, wantTag) {
				matching = append(matching, e)
			}
		}
		// 🔴 ON `base`, FROM THE FILTER'S OWN RESULT, BEFORE ANY STATUS BRANCH — see the
		// field's own header for why a derivation from the status name is measured wrong.
		base.TagMatched = len(matching)
		if len(matching) == 0 {
			out := base
			out.Status = StatusTagAbsent
			out.TotalInScope = len(entries)
			if opts.HasRef {
				out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
			}
			return out, nil
		}
		entries = matching
	}

	if opts.HasRef {
		entry, _, refErr := store.ResolveRefTiered(opts.Ref, index, opts.Scope)
		if refErr != nil {
			var ambiguous *store.AmbiguousRefError
			if !errors.As(refErr, &ambiguous) {
				return RecallReport{}, refErr
			}
			out := base
			out.Status = StatusRefAmbiguous
			out.TotalInScope = len(entries)
			out.Ref, out.HasRef = ambiguous.Ref, true
			out.Candidates = ambiguous.Candidates
			return out, nil
		}
		if entry == nil {
			out := base
			out.Status = StatusRefAbsent
			out.TotalInScope = len(entries)
			out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
			return out, nil
		}
		// 🔴 THE TWO NARROWINGS COMPOSE, AND THE RESOLVER DOES NOT KNOW ABOUT THE FIRST ONE.
		// `ResolveRefTiered` resolves against the whole (authorised) INDEX — it has to, since
		// the alias and cross-scope tiers are properties of the index and not of a slice —
		// so an entry it finds is not necessarily in the ref-to set. Without this membership
		// test, `--ref X --ref-to Y` would print X in full whether or not X references Y,
		// which is the report answering a question nobody asked.
		//
		// ⚠ AGAINST `refToNarrowed` AND NOT `entries`, BECAUSE A SECOND FILTER NOW SITS
		// BETWEEN THEM. `entries` is the intersection of both narrowings, so an entry missing
		// only the TAG would be reported here as not referencing the ref — a sentence that is
		// false about the store. See `refToNarrowed`.
		if opts.HasRefTo && !containsEntry(refToNarrowed, *entry) {
			out := base
			out.Status = StatusRefToAbsent
			out.TotalInScope = len(refToNarrowed)
			out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
			return out, nil
		}
		// The same membership test for the TAG narrowing, against the tag filter's own result.
		// `ref-to` is checked FIRST so the precedence between the two is stated rather than
		// incidental: it is the order the filters ran in.
		if opts.HasTag && !containsEntry(entries, *entry) {
			out := base
			out.Status = StatusTagAbsent
			out.TotalInScope = len(entries)
			out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
			return out, nil
		}
		// A `?ref=` run is a NARROWING and prints its one entry in full whatever the mode
		// says — no index, no featured basis.
		recalled, readErr := ReadEntry(storeRoot, *entry)
		if readErr != nil {
			return RecallReport{}, readErr
		}
		out := base
		out.Status = StatusRecalled
		out.Entries = []RecalledEntry{recalled}
		out.TotalInScope = len(entries)
		out.Ref, out.HasRef = store.NormalizeRef(opts.Ref), true
		return out, nil
	}

	if len(entries) == 0 {
		out := base
		out.Status = StatusScopeEmpty
		return out, nil
	}

	// THE ONE ordering site for bodies: canonical ref ascending, so two runs over an
	// unchanged store produce identical bytes and a diff of them shows only real movement.
	ordered := make([]store.Entry, len(entries))
	copy(ordered, entries)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Ref() < ordered[j].Ref() })

	if opts.Mode == "full" {
		capped := ordered
		if opts.Limit < len(capped) {
			capped = capped[:opts.Limit]
		}
		read, readErr := readAll(storeRoot, capped)
		if readErr != nil {
			return RecallReport{}, readErr
		}
		out := base
		out.Status = StatusRecalled
		out.Entries = read
		out.TotalInScope = len(ordered)
		return out, nil
	}

	// `digest` and `list` both read EVERY entry — the index line carries a bullet count,
	// which only the file can answer, and the featured pick needs every entry's mtime.
	// The PAGE cap is applied to the rendered listing only, never to the read.
	read, readErr := readAll(storeRoot, ordered)
	if readErr != nil {
		return RecallReport{}, readErr
	}
	pageSlice, pages := ListingPageOf(read, opts.Page)

	out := base
	out.Status = StatusRecalled
	out.TotalInScope = len(ordered)
	out.Listing = pageSlice
	out.ListingTotal = len(read)
	out.ListingPage = opts.Page
	out.ListingPages = pages

	if opts.Mode == "list" {
		return out, nil
	}

	featuredRef, basis, featErr := selectFeatured(read, index, opts.Scope, opts.FocusPaths, opts.FocusSource)
	if featErr != nil {
		return RecallReport{}, featErr
	}
	for _, e := range read {
		if e.Ref == featuredRef {
			out.Entries = append(out.Entries, e)
		}
	}
	out.FeaturedBasis = basis
	return out, nil
}

// containsEntry answers "is this entry in this set", by SCOPE + FILENAME.
//
// ⚠ NOT BY `Ref()`, AND THAT IS THE DIFFERENCE THAT MATTERS. Two entries in two scopes can
// share a canonical ref — `Ref()` is `<slug>[.<kind>]` and carries no scope — so a ref-only
// comparison would accept a cross-scope resolution as a member of this scope's narrowed set.
// The pair used here is what the loader itself locates a file by.
func containsEntry(entries []store.Entry, want store.Entry) bool {
	for _, e := range entries {
		if e.Scope == want.Scope && e.Filename == want.Filename {
			return true
		}
	}
	return false
}

func readAll(storeRoot string, entries []store.Entry) ([]RecalledEntry, error) {
	out := make([]RecalledEntry, 0, len(entries))
	for _, e := range entries {
		recalled, err := ReadEntry(storeRoot, e)
		if err != nil {
			return nil, err
		}
		out = append(out, recalled)
	}
	return out, nil
}

// ListingOrder is the index's OWN order: newest-first by file mtime, tie-broken by ref.
//
// 🔴 A SECOND ORDERING SITE, ON PURPOSE, and the only one that is not ref-ascending. It
// exists because the index is CAPPED and a cap makes the order load-bearing: cutting an
// alphabetical list at 100 hides entries by an accident of their names, while cutting a
// recency list hides the stale ones — the only cut that means anything to a session
// re-entering work.
//
// 🔴 AND THE TIE-BREAK IS NOT DECORATION. Two entries written in the same whole second
// tie on a truncated mtime and fall through to the ref; the conformance fixture carries
// exactly such a pair, differing only in the fraction, because getting this wrong
// produces a different order with no error and no missing entry — which reads as a stale
// cache.
// ⚠ `SliceStable` IS BELT-AND-BRACES AND NOT A GUARD — LABELLED SO A SWEEP DOES NOT
// RE-DERIVE IT. The comparator is a TOTAL order (refs are unique within a scope, so no two
// entries compare equal), which makes stability unobservable: a mutant swapping it for
// `sort.Slice` SURVIVED the whole battery, correctly. It stays because "equal elements keep
// their order" is the property a reader assumes of an ordering function, and the day a
// future field makes the comparator partial is the day it starts mattering.
func ListingOrder(entries []RecalledEntry) []RecalledEntry {
	out := make([]RecalledEntry, len(entries))
	copy(out, entries)
	sort.SliceStable(out, func(i, j int) bool {
		return NewerFirst(out[i].MTime, out[i].Ref, out[j].MTime, out[j].Ref)
	})
	return out
}

// NewerFirst is the ONE recency comparator: newer mtime first, and on an EXACT tie of the
// double, the lexically smaller key first. [ListingOrder] orders the index by it, and
// `internal/ui` orders its scope cards and entry rows by it.
//
// 🔴 ONE COMPARATOR, BECAUSE TWO SURFACES THAT LIST ONE STORE MUST AGREE ABOUT WHICH ENTRY IS
// NEWEST. A second spelling in the browser — a `time.Time` compare, or a tie broken by title
// instead of ref — would agree on every store where nothing ties and disagree on the one where
// two entries were written inside one second, which is exactly the shape the conformance fixture
// carries on purpose. The key is a parameter rather than a field so a SCOPE can be ordered by it
// too (its key is its name, since scope names are unique where refs are only unique per scope).
func NewerFirst(aMTime float64, aKey string, bMTime float64, bKey string) bool {
	if aMTime != bMTime {
		return aMTime > bMTime
	}
	return aKey < bKey
}

// ListingPageOf is one page of the ordered index, and how many pages there are in total.
//
// A page PAST the end returns an EMPTY slice rather than clamping to the last one:
// clamping would answer a question the caller did not ask and print a full page under a
// heading saying `page=9`. The renderer says the page is past the end and names the valid
// range.
func ListingPageOf(entries []RecalledEntry, page int) ([]RecalledEntry, int) {
	ordered := ListingOrder(entries)
	pages := (len(ordered) + ListingPageSize - 1) / ListingPageSize
	if pages < 1 {
		pages = 1
	}
	start := (page - 1) * ListingPageSize
	if start >= len(ordered) {
		return nil, pages
	}
	end := start + ListingPageSize
	if end > len(ordered) {
		end = len(ordered)
	}
	return ordered[start:end], pages
}

// selectFeatured picks the ONE entry to print in full, and says why.
//
// 🔴 THE BASIS IS RETURNED, NOT LOGGED, so no caller can render a pick without also
// rendering how it was made. An entry featured without saying which selector chose it is
// indistinguishable from an entry the tool thinks is IMPORTANT, and that is a claim the
// store cannot support.
//
// 🔴 WHY MTIME AND NOT GIT RECENCY, which would otherwise be the obvious choice: mtime is
// trustworthy for THIS store specifically because the store has no remote and is never
// cloned, checked out or rebased — the only thing that ever touches those files is a
// session editing them in place, so mtime IS the edit time. Git recency is not usable as
// the primary signal: the store's history is mostly bulk autocommits, so several entries
// share one commit timestamp and the intra-commit order is unrecoverable. The ordinary
// git-recency argument (a checkout rewrites mtime and git does not) is exactly backwards
// for a repo nobody ever checks out.
//
// ⚠ `scope` IS THE CALLER'S RAW SPELLING AND NOT THE NORMALIZED ONE, because that is what
// the oracle interpolates into the printed basis. Every other sentence in the report uses
// the normalized scope; this one does not, and the difference is observable the moment a
// caller asks for `Alpha_Notes`.
//
// 🔴 TWO SELECTORS, IN THIS ORDER, AND THE SECOND SENTENCE DIFFERS BY WHICH ONE FIRED.
// A resolved pick names the doc and the count; the fallback names WHY it fell back, and
// "no handoff doc to read a path window from" is a DIFFERENT sentence from "nothing
// quoted in <doc> resolved to an entry". Collapsing them is how a window that was read
// and matched nothing renders as a window that was never read.
//
// ⚠ THE TIE-BREAK ON A RESOLVED PICK IS THE FALLBACK'S OWN SIGNAL, NOT A THIRD RULE:
// path count descending, then mtime descending, then ref ascending. Only `Matched` is
// consulted, and only for entries this report actually read — an entry the visible-scope
// narrowing removed must not be featurable through the matcher.
func selectFeatured(
	entries []RecalledEntry, index *store.Index, scope string,
	focusPaths []string, focusSource string,
) (ref, basis string, err error) {
	if len(entries) == 0 {
		// Callers guard on `scope-empty` first; this is the oracle's own refusal, kept
		// so a future caller that forgets cannot get a pick out of nothing.
		return "", "", errors.New("select_featured called with no entries")
	}

	if len(focusPaths) > 0 {
		byRef := make(map[string]RecalledEntry, len(entries))
		for _, e := range entries {
			byRef[e.Ref] = e
		}
		assoc, assocErr := store.AssociatePaths(focusPaths, index, scope, FocusMinPaths)
		if assocErr != nil {
			return "", "", assocErr
		}
		// ⚠ THE `byRef` FILTER IS EQUIVALENT TODAY, AND IT IS LABELLED SO A SWEEP DOES NOT
		// RE-DERIVE IT. A mutant deleting it SURVIVED the whole battery, correctly: `Matched`
		// can only hold entries of `opts.Scope` (the matcher resolves against this same index)
		// and `entries` in digest mode is EVERY entry of that scope, read or failed — a failed
		// read aborts the report rather than producing a partial `read`. So the filter can
		// never remove anything. It stays because it is the oracle's line and because the day
		// a caller passes a NARROWED entry set is the day it starts mattering; `byRef` is also
		// the mtime lookup below, so deleting it is not the simplification it looks like.
		var matched []store.SubsystemMatch
		for _, m := range assoc.Matched {
			if _, read := byRef[m.Entry.Ref()]; read {
				matched = append(matched, m)
			}
		}
		if len(matched) > 0 {
			// ⚠ `SliceStable` IS BELT-AND-BRACES, NOT A GUARD — the same label
			// `ListingOrder` carries, and for the same measured reason: the comparator is a
			// TOTAL order (refs are unique within a scope, so no two matches compare equal),
			// which makes stability unobservable. A mutant swapping it for `sort.Slice`
			// SURVIVED. It stays because "equal elements keep their order" is the property a
			// reader assumes of an ordering function.
			sort.SliceStable(matched, func(i, j int) bool {
				a, b := matched[i], matched[j]
				if a.PathCount() != b.PathCount() {
					return a.PathCount() > b.PathCount()
				}
				am, bm := byRef[a.Entry.Ref()].MTime, byRef[b.Entry.Ref()].MTime
				if am != bm {
					return am > bm
				}
				return a.Entry.Ref() < b.Entry.Ref()
			})
			best := matched[0]
			shown := strings.Join(best.Paths[:min(3, len(best.Paths))], ", ")
			if best.PathCount() > 3 {
				shown += " …"
			}
			source := focusSource
			if source == "" {
				source = "the supplied path window"
			}
			return best.Entry.Ref(), fmt.Sprintf(
				"resolved via %s — %d of %d quoted path(s) name it: %s",
				source, best.PathCount(), len(focusPaths), shown), nil
		}
	}

	why := "no handoff doc to read a path window from"
	if len(focusPaths) > 0 {
		why = "nothing quoted in " + focusSource + " resolved to an entry"
	}
	best := entries[0]
	for _, e := range entries[1:] {
		if e.MTime > best.MTime || (e.MTime == best.MTime && e.Ref > best.Ref) {
			best = e
		}
	}
	return best.Ref, "most-recent fallback — newest entry file in `" + scope +
		"/` (" + why + ")", nil
}
