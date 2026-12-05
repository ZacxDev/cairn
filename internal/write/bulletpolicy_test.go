package write

import (
	"slices"
	"strings"
	"testing"
)

// entryWithJournal is a well-formed entry whose nuance section is exactly `journal`.
func entryWithJournal(journal ...string) []byte {
	return []byte("---\nservice: sprocket-feed\nscope: delta-notes\n---\n\n" +
		"## What it is\n\nA synthetic entry.\n\n" +
		"## Nuance / work-history\n\n" + strings.Join(journal, "\n") + "\n")
}

// TestKindEnforcementIsAdvisoryToday pins the operator's "warn now, enforce later" decision.
//
// ⚠ AN INVARIANT GUARD, NOT REGRESSION COVERAGE: no defect ever set this wrong. It exists so
// the flip to `KindRefuse` is a visible edit to THIS test rather than a silent one-word change.
// Mutation: `KindEnforcement = KindRefuse` turns it red. The literal is spelled here, never
// read back from the constant.
func TestKindEnforcementIsAdvisoryToday(t *testing.T) {
	if string(KindEnforcement) != "advisory" {
		t.Fatalf("KindEnforcement = %q; the shipped mode is \"advisory\" until the operator "+
			"flips it, and the flip edits this line", KindEnforcement)
	}
	// The shipped mode refuses nothing, even with findings present.
	p := JudgeAppend("a bullet with no kind at all")
	if len(p.Kinds) != 1 {
		t.Fatalf("the fixture must carry exactly one kind finding, got %+v", p.Kinds)
	}
	if p.KindsRefused() {
		t.Fatal("an advisory kind finding refused the write")
	}
}

// TestTheRefuseModeIsOneSwitchAway proves the later flip needs nothing but the constant: the
// SAME judgement refuses under `KindRefuse`, and a clean one does not.
func TestTheRefuseModeIsOneSwitchAway(t *testing.T) {
	bad := JudgeAppend("an untyped observation")
	if !kindsRefusedUnder(KindRefuse, bad) {
		t.Fatal("refuse mode accepted a new bullet with no kind")
	}
	good := JudgeAppend("gotcha: the probe lies for 40s")
	if kindsRefusedUnder(KindRefuse, good) {
		t.Fatalf("refuse mode refused a kinded bullet: %+v", good.Kinds)
	}
}

// TestKindVocabularyIsTheFourKinds pins the CLOSED vocabulary as a whole literal set, sorted.
func TestKindVocabularyIsTheFourKinds(t *testing.T) {
	want := []string{"conclusion", "decision", "gotcha", "pointer"}
	if !slices.Equal(KindVocabulary, want) {
		t.Fatalf("KindVocabulary = %v, want %v", KindVocabulary, want)
	}
}

func TestBulletKindReadsTheLeadingKindAfterTheOptionalDate(t *testing.T) {
	rows := []struct {
		line, token string
		known       bool
	}{
		{"- 2000-01-02: pointer: dashboards live under ops/", "pointer", true},
		{"- decision: keep the cron, drop the daemon", "decision", true},
		{"* 2000-03-04: gotcha: the probe lies", "gotcha", true},
		{"- 2000-05-06: conclusion:", "conclusion", true},
		// Unknown: a single word and a colon, not in the vocabulary.
		{"- 2000-07-08: note: something", "note", false},
		// Exact match: a capitalised kind is a different, unknown token.
		{"- Decision: capitalised", "Decision", false},
		// Missing: no leading word-and-colon.
		{"- 2000-09-10: plain prose, no kind", "", false},
		{"- see wire.go: line 3", "", false},
		// A colon glued to the next word is not a kind separator (a URL scheme).
		{"- https://example.invalid/x", "", false},
	}
	for _, r := range rows {
		token, known := BulletKind(r.line)
		if token != r.token || known != r.known {
			t.Errorf("BulletKind(%q) = (%q, %v), want (%q, %v)", r.line, token, known, r.token, r.known)
		}
	}
}

// TestMarkersAddedIsCountMonotone is the freeze's decision table. Every row is a real
// writer's move; the fixture marker counts are pairwise distinct on purpose (2 OPEN, 3
// RESOLVED in the base) so a mutant comparing the wrong pair of counts cannot pass by
// coincidence.
func TestMarkersAddedIsCountMonotone(t *testing.T) {
	base := entryWithJournal(
		"- 2000-01-05: OPEN: the drain hook races the reaper.",
		"- 2000-01-04: OPEN: rotate the sprocket key.",
		"- 2000-01-03: RESOLVED abc1234: the pager loop.",
		"- 2000-01-02: RESOLVED def5678: the stale lease.",
		"- 2000-01-01: RESOLVED: closed by hand.",
		"- 2000-01-01: pointer: runbooks/sprocket.md",
	)
	rows := []struct {
		name    string
		draft   []byte
		added   bool
		openTo  int
		totalTo int
	}{
		{"unchanged", base, false, 2, 5},
		{"prose around an OPEN edited", entryWithJournal(
			"- 2000-01-05: OPEN: the drain hook races the reaper on shutdown, measured twice.",
			"- 2000-01-04: OPEN: rotate the sprocket key.",
			"- 2000-01-03: RESOLVED abc1234: the pager loop.",
			"- 2000-01-02: RESOLVED def5678: the stale lease.",
			"- 2000-01-01: RESOLVED: closed by hand.",
			"- 2000-01-01: pointer: runbooks/sprocket.md, and its alerts",
		), false, 2, 5},
		{"OPEN flipped to RESOLVED in place", entryWithJournal(
			"- 2000-01-05: RESOLVED 9a8b7c6: the drain hook races the reaper.",
			"- 2000-01-04: OPEN: rotate the sprocket key.",
			"- 2000-01-03: RESOLVED abc1234: the pager loop.",
			"- 2000-01-02: RESOLVED def5678: the stale lease.",
			"- 2000-01-01: RESOLVED: closed by hand.",
			"- 2000-01-01: pointer: runbooks/sprocket.md",
		), false, 1, 5},
		{"a new OPEN", append(append([]byte{}, base...), "- 2000-02-01: OPEN: a new chore.\n"...), true, 3, 6},
		{"a new RESOLVED beside the OPENs", append(append([]byte{}, base...),
			"- 2000-02-01: RESOLVED 1112131: closed something.\n"...), true, 2, 6},
		{"RESOLVED reopened as OPEN", entryWithJournal(
			"- 2000-01-05: OPEN: the drain hook races the reaper.",
			"- 2000-01-04: OPEN: rotate the sprocket key.",
			"- 2000-01-03: OPEN: the pager loop.",
			"- 2000-01-02: RESOLVED def5678: the stale lease.",
			"- 2000-01-01: RESOLVED: closed by hand.",
			"- 2000-01-01: pointer: runbooks/sprocket.md",
		), true, 3, 5},
		// The declared edge: one OPEN removed and a different OPEN written. Counts are kept.
		{"one OPEN swapped for another (declared edge)", entryWithJournal(
			"- 2000-02-01: OPEN: a different chore.",
			"- 2000-01-04: OPEN: rotate the sprocket key.",
			"- 2000-01-03: RESOLVED abc1234: the pager loop.",
			"- 2000-01-02: RESOLVED def5678: the stale lease.",
			"- 2000-01-01: RESOLVED: closed by hand.",
		), false, 2, 5},
	}
	for _, r := range rows {
		p := JudgeEntry(base, r.draft)
		if p.Base.Open != 2 || p.Base.Resolved != 3 {
			t.Fatalf("%s: base counts %+v, want 2 open / 3 resolved", r.name, p.Base)
		}
		if p.Draft.Open != r.openTo || p.Draft.Open+p.Draft.Resolved != r.totalTo {
			t.Errorf("%s: draft counts %+v, want open %d total %d", r.name, p.Draft, r.openTo, r.totalTo)
		}
		if p.MarkersAdded() != r.added {
			t.Errorf("%s: MarkersAdded() = %v, want %v", r.name, p.MarkersAdded(), r.added)
		}
	}
}

// TestNoBaseMeansEveryMarkerIsAdded: a create (or a draft with no base) adds every marker it
// declares, and a draft declaring none adds nothing.
func TestNoBaseMeansEveryMarkerIsAdded(t *testing.T) {
	if !JudgeEntry(nil, entryWithJournal("- 2000-01-01: OPEN: x.")).MarkersAdded() {
		t.Error("a draft with no base declaring OPEN did not count as adding a marker")
	}
	if JudgeEntry(nil, entryWithJournal("- 2000-01-01: decision: y.")).MarkersAdded() {
		t.Error("a marker-free draft with no base counted as adding a marker")
	}
	if !JudgeAppend("OPEN: a chore").MarkersAdded() || !JudgeAppend("RESOLVED 1234567: done").MarkersAdded() {
		t.Error("an append declaring a marker did not count as adding one")
	}
	// Mid-prose and continuation-line markers declare nothing, here as in every reader.
	if JudgeAppend("conclusion: the OPEN: label is mid-line").MarkersAdded() {
		t.Error("a mid-line `OPEN:` counted as a declared marker")
	}
}

// TestKindFindingsCoverNEWBulletsOnly: existing text is grandfathered. The base carries two
// unkinded bullets; the draft keeps them (one re-dated and re-attributed, which is still the
// same bullet by `BulletContent`) and adds four: two kinded, one with no kind, one unknown.
// Exactly the two new offenders are reported, and NewBullets is 4.
func TestKindFindingsCoverNEWBulletsOnly(t *testing.T) {
	base := entryWithJournal(
		"- 2000-01-02: legacy prose without a kind.",
		"- 2000-01-01: more legacy prose.",
	)
	draft := entryWithJournal(
		"- 2000-03-01: decision: shard by tenant.",
		"- 2000-03-01: an untyped new line.",
		"- 2000-03-01: musing: unknown kind here.",
		"- 2000-03-01: pointer: see infra/sprocket/.",
		"- 2000-01-09: legacy prose without a kind. [cairn: ops-bot/ses-old1]",
		"- 2000-01-01: more legacy prose.",
	)
	p := JudgeEntry(base, draft)
	if p.NewBullets != 4 {
		t.Fatalf("NewBullets = %d, want 4", p.NewBullets)
	}
	var got []string
	for _, f := range p.Kinds {
		got = append(got, f.Token+"|"+f.Line)
	}
	want := []string{
		"|- 2000-03-01: an untyped new line.",
		"musing|- 2000-03-01: musing: unknown kind here.",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("kind findings %q, want %q", got, want)
	}
	// Control: with NO base the same draft reports all four unkinded bullets, so the
	// grandfathering above is the base doing work and not a fixture that cannot fire.
	if n := len(JudgeEntry(nil, draft).Kinds); n != 4 {
		t.Fatalf("with no base, %d kind findings, want 4", n)
	}
}

// TestAMarkerBulletIsNotJudgedForAKind: closing a frozen OPEN must never need a kind.
func TestAMarkerBulletIsNotJudgedForAKind(t *testing.T) {
	base := entryWithJournal("- 2000-01-05: OPEN: the drain hook races the reaper.")
	draft := entryWithJournal("- 2000-01-05: RESOLVED 9a8b7c6: the drain hook races the reaper.")
	p := JudgeEntry(base, draft)
	if p.NewBullets != 1 || len(p.Kinds) != 0 {
		t.Fatalf("a flipped marker bullet: new=%d kinds=%+v, want new=1 and no kind finding", p.NewBullets, p.Kinds)
	}
}
