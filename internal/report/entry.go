package report

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/ZacxDev/cairn/internal/pytext"
	"github.com/ZacxDev/cairn/internal/store"
)

// RecalledEntry is one entry's surfaced sections, plus what was NOT there.
type RecalledEntry struct {
	Ref      string
	Filename string

	// Sensitivity is the EFFECTIVE marker after the fail-safe fold.
	Sensitivity string

	// DeclaredSensitivity is a `sensitivity:` the file wrote that the schema does not
	// know, which the fold overrode. "" when the marker was absent or was honoured.
	// Printed beside the effective value so an override is never silent.
	DeclaredSensitivity string

	// SensitivityDeclared is whether the file WROTE a non-blank `sensitivity:` at all. False
	// is the ordinary case where nobody said anything and Sensitivity is the fail-safe default;
	// true covers both a known marker that was honoured and an unknown one the fold overrode
	// (DeclaredSensitivity then names it). Not rendered by any text surface — it exists for
	// the machine-readable documents, which cannot tell "defaulted" from "declared" otherwise.
	SensitivityDeclared bool

	// Sections is the surfaced headings the entry HAS. A heading present with nothing
	// under it is a key with an empty value; an ABSENT heading is no key at all, which
	// is the distinction MissingSections is derived from.
	Sections map[string]string

	// BulletCount is top-level `## Nuance / work-history` bullets. The index line's
	// SIZE SIGNAL: it is what a reader wants in order to decide whether an entry is
	// worth a `--ref`, and it is the unit the store's prune-on-resolve discipline is
	// denominated in. A byte count would have been cheaper and would have measured
	// markdown, not history.
	BulletCount int

	// OpenCount is bullets DECLARING `OPEN:` — unfinished business the writer marked.
	//
	// 🔴 A ZERO HERE IS NOT "NOTHING IS OPEN". The marker is opt-in and every bullet
	// written before it existed carries none, so zero means "nothing was declared". The
	// caveat says so; this comment exists so a future caller cannot quietly promote the
	// field to a completeness claim.
	OpenCount int

	// NearMissCount is bullets that TRIED to write an openness marker and missed the
	// grammar — 🔴 THE POPULATION MOST LIKELY TO HOLD A STALE OPEN ACTION, and until it
	// was counted it was byte-identical to "no marker" on the read surface: the badge
	// simply did not render, and a vanishing badge LOOKS like success.
	NearMissCount int

	// UnverifiableCount is `RESOLVED:` bullets naming no sha — closed, but the closure
	// is unprovable. Advisory, not a defect: closing an action is the point, and a
	// sha-less `RESOLVED` is a real closure that simply cannot be checked.
	UnverifiableCount int

	// MTime is the entry file's mtime. Used ONLY for the listing order and the
	// featured-entry fallback, and deliberately NOT rendered — the text must be
	// identical bytes for an unchanged store, and a printed timestamp would make a diff
	// of two runs show movement that is not there.
	//
	// 🔴 IT IS A `float64` OF SECONDS AND NOT A `time.Time`, BECAUSE THE PRECISION IS
	// WHAT DECIDES WHETHER THE TIE-BREAK RUNS. CPython's `st_mtime` is a double, so two
	// files whose NANOSECOND stamps differ can land on ONE float and fall through to the
	// ref tie-break. Comparing `time.Time` would order them by nanosecond instead and
	// produce a different index order with no error and no missing entry — which reads as
	// a stale cache. See pyMtime.
	MTime float64

	// MissingSections is requested COUNTED headings this entry does not carry —
	// REPORTED, never silent.
	//
	// 🔴 IT REACHES THE INDEX ROW, not only a printed body. On the oracle it was
	// computed and rendered ONLY under an entry the digest printed in full — and the
	// digest prints exactly ONE body out of N, so for every other entry the field
	// existed and was discarded. Measured differential control there (two entries
	// differing in NOTHING but the nuance heading): the renamed one reported `0 nuance`
	// and lost its `🔴 1 OPEN` badge entirely, rendering byte-identical to a well-formed
	// entry with an empty work-history.
	MissingSections []string

	// Tasks are the entry's refs as written (`<system>:<id>`), in file order.
	// Carried from the loader's validated refs rather than re-parsed here: a second
	// parse at the read surface is the duplicated predicate that lets a reader show refs
	// the validator rejected.
	//
	// ⚠ THE FIELD NAME READS `Tasks` WHILE THE FRONT-MATTER KEY IS `refs:`, AND THAT IS
	// DEFERRED RATHER THAN OVERLOOKED. `tasks:`/`task:` are still accepted spellings on
	// the way in — permanently, by operator decision — so the name is not stale about the
	// schema, only narrower than it: the key carries repos, PRs, docs and dashboards, not
	// only work-tracker items. Renaming is mechanical but would have to move
	// `store.Entry.Tasks`, this field and the oracle's `RecalledEntry.tasks` together.
	//
	// 🔴 THE RENDERED SIDE HAS FULLY MOVED, SO THIS FIELD IS A NAME AND NOTHING ELSE. The
	// INDEX BADGE reads `🔗 N ref(s)` (see [listingLine]) and the BODY LABEL reads
	// `refs: ` (see [RecallReport.RenderText]); both re-based the goldens, the reader
	// fixture and the parity byte diffs, the second on an operator ruling. So what is
	// deferred here needs no ruling and risks no rendered byte — it is a three-file
	// mechanical edit (`store.Entry.Tasks` and this field), worth doing when something
	// else is already touching both. (The retired Python oracle's JSON payload key
	// `"tasks"` went with it; the Go client's `--json` document spells the field `refs`.)
	Tasks []string

	// RequirementsOpen and RequirementsMet are the `## Requirements` bullets that DECLARE
	// open, and those that declare met, in the journal's own two-state vocabulary.
	//
	// 🔴 THEY DO NOT SUM TO THE SECTION'S BULLET COUNT, AND NOTHING SHOULD ASSUME THEY DO.
	// A requirement bullet carrying no marker is neither — it is a sentence somebody wrote
	// under the heading without declaring a state — so `open + met < len(bullets)` is an
	// ordinary reading. Deriving either from the other, or either from the total, is how a
	// badge starts claiming work nobody declared.
	//
	// ⚠ MET INCLUDES A SHA-LESS `RESOLVED:`. The writer closed it; only the CHECK is
	// missing, which is what `UnverifiableCount` reports separately for the nuance section.
	// Counting it as not-met would reopen an action somebody finished.
	RequirementsOpen int
	RequirementsMet  int

	// Tags are the entry's `tags:`, already folded, deduped and sorted by the loader.
	//
	// ⚠ NO PROJECTION LOOP, WHERE `Tasks` HAS ONE, AND THE DIFFERENCE IS THE TYPE RATHER THAN
	// A SHORTCUT. `store.Entry.Tasks` is `[]TaskRef` and has to be flattened to its printed
	// spelling; `store.Entry.Tags` is already `[]string` in exactly the form every surface
	// renders, because a tag's canonical form IS its folded form and there is no raw spelling to
	// choose between. The slice is shared with the loader's, which is safe for the same reason
	// the rest of this struct's reads are: nothing here writes through it.
	Tags []string
}

// IsBare is true when neither COUNTED section had any content.
//
// 🔴 DELIBERATELY NOT "no section has content". Sections also carries `## What it is`,
// which the writer's own template pre-fills with a placeholder — so reading every value
// would make a freshly created stub report as filled-in and delete the "exists but has
// not been filled in" notice in exactly the case it was written for.
func (e RecalledEntry) IsBare() bool {
	for _, h := range CountedHeadings {
		if e.Sections[h] != "" {
			return false
		}
	}
	return true
}

// ReadEntry reads ONE entry's surfaced sections. READ-ONLY.
//
// The file is located from the loader's own scope + filename, never from a path
// reconstructed out of the ref — `<slug>.<kind>.md` and `<slug>.md` are different files
// and only the loader knows which one this entry came from.
func ReadEntry(storeRoot string, entry store.Entry) (RecalledEntry, error) {
	path := filepath.Join(storeRoot, entry.Scope, entry.Filename)
	data, err := os.ReadFile(path)
	if err != nil {
		return RecalledEntry{}, store.EntryUnreadable(path, err)
	}
	text := store.DecodeReplace(data)
	sections := store.ExtractSections(text, SurfacedHeadings)
	fm := store.ParseFrontMatter(text)
	// ⚠ THE STAT IS SEPARATE FROM THE READ AND ITS FAILURE IS AN ORDINARY 0.0, which is
	// the oracle's own shape: the read above already succeeded, so a stat that then fails
	// is a store mutating underneath the reader, and the answer that keeps the report
	// coming is a zero mtime — an entry sorted last, never an aborted report.
	mtime := FileMTime(path)
	rawSensitivity, hasSensitivity := fm.String("sensitivity")

	bullets := store.ParseJournalBullets(sections[store.NuanceHeading])
	// 🔴 ONE PASS, ONE PREDICATE. Every count on the index row is read off
	// OpennessPopulation — the single source of the precedence order — rather than off
	// the three fields separately. A delta audit on the oracle caught two surfaces
	// disagreeing about ONE bullet because each decided membership for itself.
	populations := map[string]int{}
	for _, b := range bullets {
		populations[b.OpennessPopulation()]++
	}

	var missing []string
	for _, h := range CountedHeadings {
		if _, present := sections[h]; !present {
			missing = append(missing, h)
		}
	}
	tasks := make([]string, 0, len(entry.Tasks))
	for _, t := range entry.Tasks {
		tasks = append(tasks, t.String())
	}

	// 🔴 FROM THE SECTION BODY, WHICH IS THE WHOLE BOUNDARY GUARD. `sections` is keyed by
	// heading, so a bullet under `## Nuance / work-history` cannot reach this lookup — the
	// two populations are told apart by which section they sit in and by nothing else. An
	// absent heading is no key, so this is an empty body and yields no requirements, which
	// is the same answer as a present-but-empty section and is correct for both: neither
	// states a requirement.
	requirements := store.ParseRequirements(sections[store.RequirementsHeading])
	requirementsOpen, requirementsMet := 0, 0
	for _, r := range requirements {
		// Counted off the SAME predicates the renderer and the browser surface branch on,
		// rather than off `Openness` directly — one source for the precedence order, for
		// the reason the nuance populations above share one.
		if r.IsOpen() {
			requirementsOpen++
		}
		if r.IsMet() {
			requirementsMet++
		}
	}

	return RecalledEntry{
		Ref:                 entry.Ref(),
		Filename:            entry.Filename,
		Sensitivity:         FoldSensitivity(rawSensitivity, hasSensitivity),
		DeclaredSensitivity: DiscardedSensitivity(rawSensitivity, hasSensitivity),
		SensitivityDeclared: hasSensitivity && pytext.StripWhitespace(rawSensitivity) != "",
		Sections:            sections,
		BulletCount:         len(bullets),
		OpenCount:           populations[store.PopulationOpen],
		NearMissCount:       populations[store.PopulationNearMiss],
		UnverifiableCount:   populations[store.PopulationUnverifiable],
		RequirementsOpen:    requirementsOpen,
		RequirementsMet:     requirementsMet,
		MTime:               mtime,
		MissingSections:     missing,
		Tasks:               tasks,
		Tags:                entry.Tags,
	}, nil
}

// FileMTime is an entry file's mtime as every reader in this tree ORDERS by it: CPython's
// `st_mtime` double (see pyMtime), or 0.0 when the stat fails.
//
// 🔴 IT IS EXPORTED SO THE BROWSER SURFACE ORDERS BY THE SAME NUMBER RECALL DOES, AND NOT BY A
// SECOND MTIME READER. `internal/ui` sorts its scope and entry lists newest-first; a
// `info.ModTime()` there would order two entries written inside one float's precision by
// nanosecond while recall ties them and falls through to the ref, so the two surfaces would
// list one store in two orders with no error anywhere. One reader, one double.
//
// ⚠ A FAILED STAT IS AN ORDINARY 0.0, which is the oracle's own shape: the caller's read has
// already succeeded, so a stat that then fails is a store mutating underneath the reader, and
// the answer that keeps the report coming is an entry sorted last, never an aborted report.
func FileMTime(path string) float64 {
	if info, err := os.Stat(path); err == nil {
		return pyMtime(info)
	}
	return 0.0
}

// pyMtime is CPython's `os.stat_result.st_mtime`: `sec + 1e-9*nsec`, evaluated as a
// double in that order. The expression is transcribed rather than reasoned about, because
// the index order is decided by comparing these numbers and `TestTheMTimeIsCPythonsST
// MTIMEBitForBit` compares them against the doubles CPython actually produced.
//
// ⚠ AND THE OBVIOUS HAZARD IS **NOT REACHABLE HERE — MEASURED, AND AN EARLIER VERSION OF
// THIS COMMENT CLAIMED OTHERWISE.** That version said `float64(nsec)/1e9` and
// `1e-9*float64(nsec)` "differ in the last bit on some inputs" and that the difference is
// reachable, which was a plausible theory stated as a fact. It is half true and the wrong
// half. Measured over sampled nanosecond values at eight magnitudes of `sec`:
//
//	sec = 0        8,535 of 20,008 sampled nsec DIFFER
//	sec = 1        2,697 of 20,008 DIFFER
//	sec = 1000     3 of 20,008 DIFFER
//	sec >= 1e6     0 of 20,008 — and 0 at 946684800, 2^31 and 2^40
//
// The reason is that the ULP of the SUM at store magnitudes (~1.2e-7 s near 2^30) dwarfs
// the ~1e-25 s by which the two spellings of the fraction can differ, so both round to the
// same double. So a mutant swapping the two is a KNOWN EQUIVALENT MUTANT at any realistic
// mtime, labelled here so a sweep does not re-derive it — it SURVIVED, and that is correct
// rather than a gap.
//
// 🔴 WHAT IS REACHABLE, AND WHAT THAT TEST ACTUALLY KILLS, is losing the fraction at all:
// `info.ModTime().Unix()` truncates to the whole second, and a truncated mtime collapses
// every entry written inside one second onto one value — which is precisely the input shape
// the corpus fixture carries on purpose. That mutant dies immediately.
func pyMtime(info os.FileInfo) float64 {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		// ⚠ NO `Stat_t` MEANS NO NANOSECONDS TO ADD, not a different formula. Reachable
		// only on a platform this server is not built for; the whole-second value is the
		// honest degradation and it keeps the comparison well-defined.
		return float64(info.ModTime().Unix())
	}
	sec, nsec := st.Mtim.Unix()
	return float64(sec) + 1e-9*float64(nsec)
}
