package report

import (
	"slices"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/arcs"
	"github.com/ZacxDev/cairn/internal/store"
)

// The memberships answer's own guards. Every name, session id, commit and date is synthetic.
//
// The journal: four arcs, read by a caller who can see `north-notes` and `south-notes` only.
//   - north-notes/kettle-arc (open) lists s-roam-01 TWICE (wrote, then resumed) — listed once, first role;
//   - south-notes/ladle-arc (closed) lists s-roam-01 and carries a summary longer than the head;
//   - east-notes/spoon-arc (hidden home, no opt-in) lists s-roam-01 and s-hide-02 — never listed;
//   - east-notes/fork-arc (hidden home, OPTED IN, declares north-notes) lists s-opt-04 — listed, the
//     positive control that the predicate is `VisibleTo`, not a bare home-scope check.
func membershipsSnapshot() *arcs.Snapshot {
	reg := func(home, slug, status string, members ...arcs.Member) arcs.Registration {
		return arcs.Registration{Schema: arcs.Schema, Home: home, Slug: slug, Status: status,
			ClosingKind: arcs.ClosingCheck, DeclaredScopes: []string{home}, Members: members,
			RegisteredBy: "fixture-registrar", RegisteredAt: "2000-01-06T07:08:09Z"}
	}
	ladle := reg("south-notes", "ladle-arc", arcs.StatusClosed, arcs.Member{Session: "s-roam-01", Role: "originated", FirstSeen: "2000-01-02T00:00:00Z"})
	ladle.ReportedAt = "2000-01-05T00:00:00Z"
	ladle.Summary = &arcs.Summary{
		StateNow:  []string{"one", "two", "three", "four"},
		NextSteps: []string{"drain the pot"},
		Source:    arcs.Source{RepoPath: "docs/handoff.md", Commit: strings.Repeat("ab", 20), CommittedAt: "2000-01-04T10:11:12Z"},
	}
	fork := reg("east-notes", "fork-arc", arcs.StatusOpen, arcs.Member{Session: "s-opt-04", Role: "wrote"})
	fork.DeclaredScopes = []string{"east-notes", "north-notes"}
	fork.VisibleToDeclared = true
	regs := []arcs.Registration{
		reg("north-notes", "kettle-arc", arcs.StatusOpen,
			arcs.Member{Session: "s-roam-01", Role: "wrote"}, arcs.Member{Session: "s-roam-01", Role: "resumed"}),
		ladle,
		reg("east-notes", "spoon-arc", arcs.StatusClosed,
			arcs.Member{Session: "s-roam-01", Role: "originated"}, arcs.Member{Session: "s-hide-02", Role: "originated"}),
		fork,
	}
	snap := arcs.Snapshot{Latest: map[arcs.Key]arcs.Registration{}}
	for _, r := range regs {
		snap.Latest[r.Key()] = r
	}
	return &snap
}

// TestMembershipsListsEveryVisibleArcOnceWithItsSummaryHead pins the JSON body as a WHOLE literal:
// the hidden arc is absent, the duplicate member is listed once with its FIRST role, the summary is
// cut to its head with the full counts beside it, and a schema-1 arc carries `"summary": null`.
// RED with `visible` replaced by `store.Unrestricted()` (spoon-arc appears) and with the `seen` guard
// dropped from `visibleMemberships` (kettle-arc appears twice).
func TestMembershipsListsEveryVisibleArcOnceWithItsSummaryHead(t *testing.T) {
	rep := Memberships("s-roam-01", northSouth, membershipsSnapshot())
	body, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "schema": 1,
  "status": "member-of",
  "session": "s-roam-01",
  "damaged": false,
  "arcs": [
    {
      "home": "north-notes",
      "slug": "kettle-arc",
      "status": "open",
      "closing_kind": "check",
      "role": "wrote",
      "first_seen": "",
      "reported_at": "",
      "registered_at": "2000-01-06T07:08:09Z",
      "summary": null
    },
    {
      "home": "south-notes",
      "slug": "ladle-arc",
      "status": "closed",
      "closing_kind": "check",
      "role": "originated",
      "first_seen": "2000-01-02T00:00:00Z",
      "reported_at": "2000-01-05T00:00:00Z",
      "registered_at": "2000-01-06T07:08:09Z",
      "summary": {
        "committed_at": "2000-01-04T10:11:12Z",
        "commit": "` + strings.Repeat("ab", 20) + `",
        "repo_path": "docs/handoff.md",
        "state_now": [
          "one",
          "two",
          "three"
        ],
        "state_now_count": 4,
        "next_steps": [
          "drain the pot"
        ],
        "next_steps_count": 1
      }
    }
  ]
}
`
	if string(body) != want {
		t.Fatalf("memberships body:\n%s\n--- want\n%s", body, want)
	}
	if rep.Exit() != 0 {
		t.Fatalf("exit %d", rep.Exit())
	}
}

// TestAnOptedInArcIsListedToADeclaredScopeReader is the positive control for the visibility
// predicate: fork-arc is homed in the hidden east-notes but opted in and declares north-notes, so
// `VisibleTo` admits it. RED if the walk tested `visible.Allows(reg.Home)` instead.
func TestAnOptedInArcIsListedToADeclaredScopeReader(t *testing.T) {
	rep := Memberships("s-opt-04", northSouth, membershipsSnapshot())
	if rep.Status != StatusMemberOf || len(rep.Arcs) != 1 || rep.Arcs[0].Home != "east-notes" || rep.Arcs[0].Slug != "fork-arc" {
		t.Fatalf("an opted-in arc must be listed to a declared-scope reader: %+v", rep)
	}
}

// TestASessionListedOnlyByHiddenArcsAnswersLikeOneNoArcLists is refused == absent: s-hide-02 is a
// member only of spoon-arc (hidden home, no opt-in); s-never-03 is in no arc. With the echoed id
// swapped, the two bodies are byte-identical. The positive control is the unrestricted caller, for
// whom s-hide-02 IS a member — without it a walk that listed nothing would pass.
func TestASessionListedOnlyByHiddenArcsAnswersLikeOneNoArcLists(t *testing.T) {
	snap := membershipsSnapshot()
	hidden, err := Memberships("s-hide-02", northSouth, snap).JSON()
	if err != nil {
		t.Fatal(err)
	}
	never, err := Memberships("s-never-03", northSouth, snap).JSON()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(string(hidden), "s-hide-02", "s-never-03"); got != string(never) {
		t.Fatalf("a hidden membership is distinguishable from none:\n%s\n--- never\n%s", hidden, never)
	}
	if !strings.Contains(string(never), `"status": "no-membership"`) {
		t.Fatalf("status:\n%s", never)
	}
	if wide := Memberships("s-hide-02", store.Unrestricted(), snap); wide.Status != StatusMemberOf || len(wide.Arcs) != 1 {
		t.Fatalf("CONTROL: an unrestricted caller sees spoon-arc: %+v", wide)
	}
}

// TestMembershipsWithNoJournalIsTheOffStateNeverNone: a nil snapshot is `registrations-unconfigured`.
func TestMembershipsWithNoJournalIsTheOffStateNeverNone(t *testing.T) {
	rep := Memberships("s-roam-01", northSouth, nil)
	if rep.Status != StatusRegistrationsUnconfigured || rep.Arcs == nil || len(rep.Arcs) != 0 {
		t.Fatalf("no journal: %+v", rep)
	}
}

// TestMembershipsAndTheSessionPageAgreeOnEveryArc is the SEAM guard: the pod's answer and the
// browser's session page must list the same arcs for every session, because both call
// `visibleMemberships`. Pinned as a relationship over every session the fixture names (and one it
// does not), for two callers.
func TestMembershipsAndTheSessionPageAgreeOnEveryArc(t *testing.T) {
	root := sessionAcrossStore(t)
	snap := membershipsSnapshot()
	for _, visible := range []store.ScopeSet{northSouth, store.Unrestricted()} {
		for _, id := range []string{"s-roam-01", "s-hide-02", "s-opt-04", "s-never-03"} {
			page, err := SessionAcross(root, id, visible, snap)
			if err != nil {
				t.Fatal(err)
			}
			var fromPage, fromRoute []string
			for _, a := range page.Arcs {
				fromPage = append(fromPage, a.Home+"/"+a.Slug+"/"+a.Role)
			}
			for _, a := range Memberships(id, visible, snap).Arcs {
				fromRoute = append(fromRoute, a.Home+"/"+a.Slug+"/"+a.Role)
			}
			if !slices.Equal(fromPage, fromRoute) {
				t.Fatalf("%s: the session page lists %v, memberships lists %v", id, fromPage, fromRoute)
			}
		}
	}
}

// TestMembershipsRenderText pins the client's text form as WHOLE strings, for a listing and for none.
func TestMembershipsRenderText(t *testing.T) {
	got := Memberships("s-roam-01", northSouth, membershipsSnapshot()).RenderText()
	want := "cairn-memberships: status=member-of session=s-roam-01\n" +
		"  " + MembershipsVisibilityLine + "\n" +
		"  " + ArcsRegistrationLine + "\n" +
		"\n" +
		"arcs: 2, ordered by home scope then slug\n" +
		"- north-notes/kettle-arc · status open · closing check · role wrote · reported at an unstated time\n" +
		"  summary: none registered\n" +
		"- south-notes/ladle-arc · status closed · closing check · role originated · reported at 2000-01-05T00:00:00Z\n" +
		"  summary: the registering tool's own word, commit " + strings.Repeat("ab", 20) + " (committed 2000-01-04T10:11:12Z)\n" +
		"  state now: 3 of 4\n" +
		"    one\n    two\n    three\n" +
		"  next steps (ranked): 1 of 1\n" +
		"    drain the pot\n"
	if got != want {
		t.Fatalf("text:\n%s\n--- want\n%s", got, want)
	}
	none := Memberships("s-never-03", northSouth, membershipsSnapshot()).RenderText()
	wantNone := "cairn-memberships: status=no-membership session=s-never-03\n" +
		"  " + MembershipsVisibilityLine + "\n" +
		"  " + ArcsRegistrationLine + "\n" +
		"\n" +
		"NO ARC VISIBLE TO YOU LISTS THIS SESSION AS A MEMBER. A session no arc lists and one listed only by arcs homed in scopes you cannot read answer identically, by design; membership is pushed at handoff, so a session that has not handed off yet is in no arc.\n"
	if none != wantNone {
		t.Fatalf("none:\n%s\n--- want\n%s", none, wantNone)
	}
	if MembershipsVisibilityLine != "visibility: an arc is listed only when it is visible to you (its HOME scope is readable, or it opted in through a declared scope you can read) — a session whose arcs are all hidden answers exactly like one no arc lists" {
		t.Fatal("the visibility line moved")
	}
}
