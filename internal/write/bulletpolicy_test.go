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

// TestJudgeAppendJudgesTheTextAsTheServerStoresIt is round-1 audit Y1 on #338. The server
// stores `- <date>: ` + `StoredBulletText(text)`, which strips Unicode whitespace from both
// ends, so a marker behind a leading NBSP, em space or ideographic space is a DECLARED marker
// on disk. RED at 5477a18: `JudgeAppend` parsed the raw text, saw no marker, and every
// leading-space row reported MarkersAdded() == false.
//
// Each row is also checked against what a READER makes of the rendered line, so the
// expectation is the reader's verdict on the stored bytes, not a restatement of the judge.
func TestJudgeAppendJudgesTheTextAsTheServerStoresIt(t *testing.T) {
	spaces := map[string]string{"NBSP": " ", "em space": " ", "ideographic space": "　"}
	markers := map[string]string{"OPEN": "OPEN: a smuggled chore", "RESOLVED": "RESOLVED abc1234: a smuggled closure"}
	for sname, sp := range spaces {
		for mname, m := range markers {
			text := sp + m
			stored := RenderBullet(text, "ops-bot", "ses-q8t2", "2000-06-07")
			bullets := journalBullets(entryWithJournal(stored))
			if len(bullets) != 1 || bullets[0].Openness == "" {
				t.Fatalf("%s+%s: the fixture must store a DECLARED marker, got %q", sname, mname, stored)
			}
			if !JudgeAppend(text).MarkersAdded() {
				t.Errorf("%s+%s: JudgeAppend(%q) did not count the marker the server stores as %q",
					sname, mname, text, stored)
			}
		}
	}
	// Control: a trailing NBSP on prose is stripped too, and adds nothing.
	if JudgeAppend("conclusion: no marker here ").MarkersAdded() {
		t.Error("a marker-free append counted as adding a marker")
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

// withRequirements is `entryWithJournal` with a `## Requirements` section holding `reqs`.
func withRequirements(reqs string, journal ...string) []byte {
	return []byte("---\nservice: sprocket-feed\nscope: delta-notes\n---\n\n" +
		"## What it is\n\nA synthetic entry.\n\n## Requirements\n\n" + reqs + "\n\n" +
		"## Nuance / work-history\n\n" + strings.Join(journal, "\n") + "\n")
}

// TestRequirementsMarkersAreFrozenOnTheirOwn is round-1 audit G1. The readers count `OPEN:`
// under `## Requirements` (`RequirementsOpen`), so a write adding one adds a marker. The section
// is judged as its OWN population, so moving a journal `OPEN:` into it is refused even though the
// journal's counts shrink. RED at 5477a18: the section was not read, so every refusal row there
// reported MarkersAdded() == false.
func TestRequirementsMarkersAreFrozenOnTheirOwn(t *testing.T) {
	journal := []string{"- 2000-01-03: OPEN: the drain hook races the reaper.", "- 2000-01-02: pointer: runbooks/x.md"}
	base := withRequirements("- OPEN: (operator) the feed names its owner.\n- RESOLVED abc1234: (operator) it pages.", journal...)
	rows := []struct {
		name  string
		draft []byte
		added bool
	}{
		{"unchanged", base, false},
		{"a requirement flipped in place", withRequirements(
			"- RESOLVED 9a8b7c6: (operator) the feed names its owner.\n- RESOLVED abc1234: (operator) it pages.", journal...), false},
		{"a new requirement OPEN", withRequirements(
			"- OPEN: (operator) the feed names its owner.\n- RESOLVED abc1234: (operator) it pages.\n"+
				"- OPEN: (operator) a brand new tracked chore.", journal...), true},
		{"a new requirement RESOLVED", withRequirements(
			"- OPEN: (operator) the feed names its owner.\n- RESOLVED abc1234: (operator) it pages.\n"+
				"- RESOLVED 1112131: (operator) another.", journal...), true},
		{"a journal OPEN moved under Requirements", withRequirements(
			"- OPEN: (operator) the feed names its owner.\n- RESOLVED abc1234: (operator) it pages.\n"+
				"- OPEN: the drain hook races the reaper.", "- 2000-01-02: pointer: runbooks/x.md"), true},
	}
	for _, r := range rows {
		p := JudgeEntry(base, r.draft)
		if p.BaseRequirements != (MarkerCounts{Open: 1, Resolved: 1}) {
			t.Fatalf("%s: base requirements %+v, want 1 open / 1 resolved", r.name, p.BaseRequirements)
		}
		if p.MarkersAdded() != r.added {
			t.Errorf("%s: MarkersAdded() = %v, want %v (requirements %+v → %+v)", r.name,
				p.MarkersAdded(), r.added, p.BaseRequirements, p.DraftRequirements)
		}
	}
}

// TestTheRefusalSentenceIsPinnedWhole pins `Refusal`, the sentence the client prints and the pod
// answers in its 422, as one literal: the counts in it are distinct (1→2, 3→4, 0→1, 2→3) so a
// sentence reading the wrong pair cannot match.
func TestTheRefusalSentenceIsPinnedWhole(t *testing.T) {
	p := BulletPolicy{
		Base: MarkerCounts{Open: 1, Resolved: 2}, Draft: MarkerCounts{Open: 2, Resolved: 2},
		BaseRequirements: MarkerCounts{Open: 0, Resolved: 2}, DraftRequirements: MarkerCounts{Open: 1, Resolved: 2},
	}
	want := "refused: this write ADDS an `OPEN:`/`RESOLVED` lifecycle marker (declared open 1 → 2, " +
		"all markers 3 → 4; under ## Requirements open 0 → 1, all 2 → 3; judged against the probe base). " +
		"Those markers are FROZEN: existing ones stay and may be flipped from `OPEN:` to " +
		"`RESOLVED <sha>:` in place, but no write may add one. Track the work in a handoff next-step " +
		"or a task, and record the outcome as a `conclusion:` bullet"
	if got := p.Refusal("the probe base"); got != want {
		t.Fatalf("\n got: %q\nwant: %q", got, want)
	}
	if got := (BulletPolicy{Base: p.Draft, Draft: p.Draft}).Refusal("x"); got != "" {
		t.Fatalf("an unchanged write was refused: %q", got)
	}
}
