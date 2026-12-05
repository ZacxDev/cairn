package write

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ZacxDev/cairn/internal/store"
)

// =============================================================================
// THE PHASE 3a BULLET POLICY: a closed KIND vocabulary for new journal bullets, and
// a FREEZE on `OPEN:`/`RESOLVED` lifecycle markers.
// (`claudedocs/plan-cairn-v1-phase3-slim-curated.md` §5.1 and §5.3.)
// =============================================================================
//
// 🔴 PURE FUNCTIONS OVER BYTES, AND THAT IS WHY THEY LIVE IN THE WRITER'S PACKAGE. BOTH
// sides apply them: the CLIENT (`validate --file`, `append`, `put`, `create`) before the
// network, and the POD inside its three write primitives (`AppendBullet`, `ReplaceEntry`
// against the bytes its `If-Match` was checked on, `CreateEntry` against no base), so an
// older client, another host or a raw request is refused too. Same functions, same
// bytes, so the rule cannot exist twice. They are NOT in `internal/store`: that is
// the READER, and `tagvocab.go` records why a write-time vocabulary must never be
// reachable from the reader's parse (a refusal there makes existing entries
// unreadable AND unwritable).
//
// 🔴 THE TWO RULES DIFFER IN STRENGTH ON PURPOSE (operator decision, "warn now,
// enforce later"). A missing or unknown kind is ADVISORY while `KindEnforcement` is
// `KindAdvisory`; a newly ADDED marker is REFUSED now.

// KindMode is how a missing or unknown kind on a NEW bullet is treated.
type KindMode string

const (
	// KindAdvisory: reported (stderr, and the `kinds` block of `validate --json`),
	// never refused. Today's value.
	KindAdvisory KindMode = "advisory"
	// KindRefuse: the same finding refuses the write, at the marker freeze's exit code.
	KindRefuse KindMode = "refuse"
)

// KindEnforcement is THE switch. Flipping it to `KindRefuse` is the whole "enforce
// later" change. Every caller branches on `KindsRefused`, never on this constant, so
// nothing else has to move. `TestKindEnforcementIsAdvisoryToday` pins today's value,
// so the flip is a visible test edit rather than a silent one.
const KindEnforcement = KindAdvisory

// KindVocabulary is the CLOSED set of leading kinds a new journal bullet may carry,
// as `<kind>: ` right after the optional date. SORTED, because refusal and warning
// text join it with `|` and a reorder would move that text.
//
// It REPLACES nothing yet. `tagVocabulary` (`tags:` front matter, `infra|product|
// tooling`) is a different axis: one value per ENTRY, refused server-side, pinned by
// the conformance corpus's frozen golden, and written by every current writer's front
// matter. Removing it would refuse writes that succeed today, so it stays alongside.
var KindVocabulary = []string{"conclusion", "decision", "gotcha", "pointer"}

// leadingKindRe reads the first token of a bullet's text after the bullet marker and
// the optional ISO date: one word, then `:` and whitespace or end of line. The
// opener is the SAME shape `bulletOpenerRe` strips. A token that is not a single
// word (`see foo.go: line 3`) has no kind, which is the "missing" finding.
var leadingKindRe = regexp.MustCompile(
	`\A[-*][ \t]+(?:\d{4}-\d{2}-\d{2}:[ \t]+)?([A-Za-z][A-Za-z0-9_-]{0,31}):(?:[ \t]|\z)`)

// BulletKind is the leading kind token of one bullet's FIRST line, and whether it is
// in `KindVocabulary`. The match is EXACT: `Decision:` is an unknown kind, not a
// decision. A closed vocabulary that folded case would have a second spelling for
// every term. `token == ""` means no kind at all.
func BulletKind(firstLine string) (token string, known bool) {
	m := leadingKindRe.FindStringSubmatch(firstLine)
	if m == nil {
		return "", false
	}
	return m[1], slices.Contains(KindVocabulary, m[1])
}

// KindFinding is one NEW bullet whose kind is missing (`Token == ""`) or unknown.
type KindFinding struct {
	Line  string
	Token string
}

// MarkerCounts is how many journal bullets DECLARE each lifecycle marker. These are
// declarations only, as `store.BulletOpenness` reads them from a bullet's first line.
// A marker on a continuation line, a mis-spelled one (near-miss), or one mid-prose
// declares nothing to any reader, so it is not counted here either.
type MarkerCounts struct {
	Open     int `json:"open"`
	Resolved int `json:"resolved"`
}

// BulletPolicy is the judgement of one write against its base.
type BulletPolicy struct {
	// NewBullets is how many draft journal bullets are NOT in the base. Identity is
	// `BulletContent`, the dedupe key the write path already uses, so a re-dated,
	// re-wrapped or re-attributed bullet is not new. A bullet whose PROSE was edited
	// IS new, and is judged for its kind like any other new one.
	NewBullets int
	// Kinds are the new bullets with a missing or unknown kind. A bullet that
	// declares a lifecycle marker is not in here: the freeze governs it, and closing
	// a frozen `OPEN:` must never need a kind.
	Kinds []KindFinding
	// Base and Draft are the declared-marker counts on each side, in the nuance journal.
	Base, Draft MarkerCounts
	// BaseRequirements and DraftRequirements are the same counts under `## Requirements`,
	// read through `store.ParseRequirements` and `Requirement.IsOpen`/`IsMet`, the exact
	// predicates behind the readers' `RequirementsOpen` count and the UI's open-first
	// partition (round-1 audit G1). A SEPARATE pair, so moving an `OPEN:` from the journal
	// into the requirements grows the requirements population and is refused.
	BaseRequirements, DraftRequirements MarkerCounts
}

// MarkersAdded reports whether the write ADDS a lifecycle marker.
//
// 🔴 THE RULE IS COUNT-MONOTONE, NOT PER-BULLET, AND THAT IS WHAT LETS THE TEXT AROUND
// A FROZEN MARKER BE EDITED. A write adds a marker when the draft declares MORE `OPEN:`
// than the base, or more markers IN TOTAL. Consequences, each a test row:
//
//   - editing the prose of an `OPEN:` bullet, or of its neighbours: counts unchanged,
//     ALLOWED;
//   - flipping an `OPEN:` to `RESOLVED <sha>:` in place: open −1, total unchanged,
//     ALLOWED. It closes a frozen item and opens nothing (the recommended reading);
//   - a new `OPEN:` anywhere: open +1, REFUSED;
//   - a new `RESOLVED` bullet beside an `OPEN:` that stays: total +1, REFUSED;
//   - `RESOLVED` back to `OPEN:` (a reopen): open +1, REFUSED.
//
// ⚠ THE DECLARED EDGE: deleting one `OPEN:` bullet and writing a DIFFERENT `OPEN:` in
// the same write keeps both counts and is allowed. The population cannot GROW, which
// is what "frozen" is for. Pinning marker identity would need a stable bullet id,
// and the citation id moves with every prose edit.
//
// The same rule is applied to the `## Requirements` section's counts on their own: a
// write adds a marker when EITHER population grows.
func (p BulletPolicy) MarkersAdded() bool {
	return countsGrow(p.Base, p.Draft) || countsGrow(p.BaseRequirements, p.DraftRequirements)
}

func countsGrow(base, draft MarkerCounts) bool {
	return draft.Open > base.Open || draft.Open+draft.Resolved > base.Open+base.Resolved
}

// KindVocabularyText is `conclusion:|decision:|gotcha:|pointer:`, the spelling every
// refusal and warning uses.
func KindVocabularyText() string {
	parts := make([]string, 0, len(KindVocabulary))
	for _, k := range KindVocabulary {
		parts = append(parts, k+":")
	}
	return strings.Join(parts, "|")
}

// Refusal is the sentence that refuses this write, or "" when the policy lets it through.
// `against` names the base the judgement was made against, for the reader of the refusal.
//
// 🔴 ONE SENTENCE FOR BOTH SIDES OF THE WIRE. The client prints it before sending, and the
// pod (`ReplaceEntry`/`CreateEntry`/`AppendBullet`) answers it in a 422 for a write that
// reached it anyway: an older client, another host, a raw POST. Markers are checked first;
// the kind refusal can only fire once `KindEnforcement` is flipped.
func (p BulletPolicy) Refusal(against string) string {
	if p.MarkersAdded() {
		return fmt.Sprintf("refused: this write ADDS an `OPEN:`/`RESOLVED` lifecycle marker "+
			"(declared open %d → %d, all markers %d → %d; under %s open %d → %d, all %d → %d; "+
			"judged against %s). Those markers are FROZEN: existing ones stay and may be flipped "+
			"from `OPEN:` to `RESOLVED <sha>:` in place, but no write may add one. Track the work "+
			"in a handoff next-step or a task, and record the outcome as a `conclusion:` bullet",
			p.Base.Open, p.Draft.Open, p.Base.Open+p.Base.Resolved, p.Draft.Open+p.Draft.Resolved,
			store.RequirementsHeading,
			p.BaseRequirements.Open, p.DraftRequirements.Open,
			p.BaseRequirements.Open+p.BaseRequirements.Resolved,
			p.DraftRequirements.Open+p.DraftRequirements.Resolved,
			against)
	}
	if p.KindsRefused() {
		return "refused: every new bullet must open with " + KindVocabularyText()
	}
	return ""
}

// policyError is the pod's refusal of a write the bullet policy forbids: an
// `EntryShapeError`, so it answers 422 with `X-Store-Status: entry-shape`, the shape every
// other "fix the body and resend" refusal on the write routes already has. nil when the
// policy lets the write through.
func policyError(p BulletPolicy, against string) error {
	if refusal := p.Refusal(against); refusal != "" {
		return &EntryShapeError{message: refusal}
	}
	return nil
}

// KindsRefused is whether the kind findings refuse this write under `KindEnforcement`.
func (p BulletPolicy) KindsRefused() bool {
	return kindsRefusedUnder(KindEnforcement, p)
}

// kindsRefusedUnder is `KindsRefused` with the mode as an operand, so the refusing
// branch is testable today without flipping the shipped constant.
func kindsRefusedUnder(mode KindMode, p BulletPolicy) bool {
	return mode == KindRefuse && len(p.Kinds) > 0
}

// journalBullets is the nuance section's bullets. A body with no nuance heading has
// none, which is the reader's answer too.
func journalBullets(entry []byte) []store.JournalBullet {
	body := store.ExtractSections(string(entry), []string{store.NuanceHeading})[store.NuanceHeading]
	return store.ParseJournalBullets(body)
}

func countMarkers(bullets []store.JournalBullet) MarkerCounts {
	var c MarkerCounts
	for _, b := range bullets {
		switch b.Openness {
		case store.OpennessOpen:
			c.Open++
		case store.OpennessResolved:
			c.Resolved++
		}
	}
	return c
}

// requirementMarkers counts the `## Requirements` section's declared markers, by the
// readers' own predicates: `IsOpen` is what `RequirementsOpen` counts, `IsMet` (resolved,
// with or without a sha) is the rest. nil bytes (no base) count nothing.
func requirementMarkers(entry []byte) MarkerCounts {
	var c MarkerCounts
	if entry == nil {
		return c
	}
	body := store.ExtractSections(string(entry), []string{store.RequirementsHeading})[store.RequirementsHeading]
	for _, r := range store.ParseRequirements(body) {
		switch {
		case r.IsOpen():
			c.Open++
		case r.IsMet():
			c.Resolved++
		}
	}
	return c
}

// JudgeEntry judges a whole-entry draft (`put`, `create`, `validate --file`) against
// its base. `base == nil` means there is no base: a `create`, or a draft with no
// cached entry to compare with. Then every bullet is new and every marker is added.
func JudgeEntry(base, draft []byte) BulletPolicy {
	var baseBullets []store.JournalBullet
	if base != nil {
		baseBullets = journalBullets(base)
	}
	draftBullets := journalBullets(draft)
	// A MULTISET, so a draft that duplicates a base bullet has exactly one new copy.
	seen := make(map[string]int, len(baseBullets))
	for _, b := range baseBullets {
		seen[BulletContent(b.Lines)]++
	}
	p := BulletPolicy{
		Base: countMarkers(baseBullets), Draft: countMarkers(draftBullets),
		BaseRequirements: requirementMarkers(base), DraftRequirements: requirementMarkers(draft),
	}
	for _, b := range draftBullets {
		key := BulletContent(b.Lines)
		if seen[key] > 0 {
			seen[key]--
			continue
		}
		p.NewBullets++
		p.Kinds = appendKindFinding(p.Kinds, b)
	}
	return p
}

// JudgeAppend judges one `append --text`: always exactly one NEW bullet with an
// empty base. The text is judged in the position the server writes it, after
// `- <date>: `. A synthetic opener stands in for that prefix, and the date is
// optional to both parsers, so it is left out.
//
// 🔴 THE TEXT IS JUDGED AS STORED, THROUGH `StoredBulletText`, THE FUNCTION
// `RenderBullet` ITSELF CALLS. Judging the raw text let a leading U+00A0/U+2003/U+3000
// hide a marker from this judge that the stored line then declared (round-1 audit Y1).
// ⚠ ONE KNOWN FAIL-CLOSED DIFFERENCE REMAINS: a text that itself opens with
// `YYYY-MM-DD: OPEN:` is judged a marker, while the stored line `- <today>: YYYY-MM-DD:
// OPEN:` is not one to any reader. The refusal costs nothing a writer needs.
func JudgeAppend(text string) BulletPolicy {
	bullets := store.ParseJournalBullets("- " + StoredBulletText(text))
	if len(bullets) == 0 {
		return BulletPolicy{}
	}
	p := BulletPolicy{NewBullets: 1, Draft: countMarkers(bullets[:1])}
	p.Kinds = appendKindFinding(p.Kinds, bullets[0])
	return p
}

func appendKindFinding(findings []KindFinding, b store.JournalBullet) []KindFinding {
	if b.Openness != "" {
		return findings
	}
	token, known := BulletKind(b.FirstLine())
	if known {
		return findings
	}
	return append(findings, KindFinding{Line: b.FirstLine(), Token: token})
}
