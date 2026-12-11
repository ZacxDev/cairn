package report

import (
	"testing"

	"github.com/ZacxDev/cairn/internal/arcs"
)

// The JSON arc listing's own guards. Every name and date is synthetic.
//
// Five arcs touch `north-notes` for a caller reading north and south: three homed there, one homed in
// south declaring north, and one homed in the HIDDEN east declaring north — never listed. The dates are
// chosen so three orders disagree: home/slug order (the text listing's), string order of the stamps,
// and instant order (the JSON listing's). `south-notes/mid-arc` carries a `+02:00` offset that sorts
// AFTER `old-arc` as a string and BEFORE it as an instant.
func arcsListSnapshot() *arcs.Snapshot {
	reg := func(home, slug, at string, declares ...string) arcs.Registration {
		return arcs.Registration{Schema: arcs.Schema, Home: home, Slug: slug, Status: arcs.StatusOpen,
			ClosingKind: arcs.ClosingCheck, DeclaredScopes: append([]string{home}, declares...),
			RegisteredBy: "fixture-registrar", RegisteredAt: at}
	}
	newest := reg("north-notes", "new-arc", "2000-01-05T00:00:00Z")
	newest.Summary = &arcs.Summary{Source: arcs.Source{CommittedAt: "2000-01-04T10:11:12Z"}}
	newest.Status = arcs.StatusUnknown
	snap := arcs.Snapshot{Latest: map[arcs.Key]arcs.Registration{}}
	for _, r := range []arcs.Registration{
		newest,
		reg("north-notes", "old-arc", "2000-01-02T00:00:00Z"),
		reg("north-notes", "a-tie", "2000-01-02T00:00:00Z"),
		reg("south-notes", "mid-arc", "2000-01-02T01:00:00+02:00", "north-notes"),
		reg("east-notes", "hidden-arc", "2000-01-09T00:00:00Z", "north-notes"),
	} {
		snap.Latest[r.Key()] = r
	}
	return &snap
}

// TestTheJSONArcListingIsNewestFirstAndHidesWhatTheTextHides pins the whole document as a literal:
// newest `registered_at` first, ties by home then slug, the offset stamp ordered as an INSTANT, the
// hidden-home arc absent, `summary` null except where the arc has one. RED with the sort removed
// (home/slug order), with a string comparison of the stamps (mid-arc before old-arc), and with
// `VisibleTo` dropped from `Arcs` (hidden-arc first).
func TestTheJSONArcListingIsNewestFirstAndHidesWhatTheTextHides(t *testing.T) {
	rep, err := Arcs(sessionAcrossStore(t), "north-notes", northSouth, arcsListSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	body, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "schema": 1,
  "status": "arcs-listed",
  "scope": "north-notes",
  "damaged": false,
  "arcs": [
    {
      "home": "north-notes",
      "slug": "new-arc",
      "status": "unknown",
      "registered_at": "2000-01-05T00:00:00Z",
      "summary": {
        "committed_at": "2000-01-04T10:11:12Z"
      }
    },
    {
      "home": "north-notes",
      "slug": "a-tie",
      "status": "open",
      "registered_at": "2000-01-02T00:00:00Z",
      "summary": null
    },
    {
      "home": "north-notes",
      "slug": "old-arc",
      "status": "open",
      "registered_at": "2000-01-02T00:00:00Z",
      "summary": null
    },
    {
      "home": "south-notes",
      "slug": "mid-arc",
      "status": "open",
      "registered_at": "2000-01-02T01:00:00+02:00",
      "summary": null
    }
  ]
}
`
	if string(body) != want {
		t.Fatalf("listing:\n%s\n--- want\n%s", body, want)
	}
	// The text listing is the SAME derivation and keeps its own (home, slug) order.
	var textOrder []string
	for _, a := range rep.Arcs {
		textOrder = append(textOrder, a.Slug)
	}
	if got := len(textOrder); got != 4 || textOrder[0] != "a-tie" || textOrder[3] != "mid-arc" {
		t.Fatalf("the text listing's order moved: %v", textOrder)
	}
}

// TestTheJSONArcListingOfNothingIsAnEmptyArrayWithItsStatus: every non-listing status carries
// `"arcs": []`, never null, and keeps its own status token.
func TestTheJSONArcListingOfNothingIsAnEmptyArrayWithItsStatus(t *testing.T) {
	root := sessionAcrossStore(t)
	for _, tc := range []struct {
		scope  string
		snap   *arcs.Snapshot
		status string
	}{
		{"east-notes", arcsListSnapshot(), StatusScopeAbsent},
		{"south-notes", &arcs.Snapshot{Latest: map[arcs.Key]arcs.Registration{}}, StatusNoArcRegistered},
		{"north-notes", nil, StatusRegistrationsUnconfigured},
	} {
		rep, err := Arcs(root, tc.scope, northSouth, tc.snap)
		if err != nil {
			t.Fatal(err)
		}
		doc := rep.List()
		if doc.Status != tc.status || doc.Arcs == nil || len(doc.Arcs) != 0 || doc.Schema != 1 {
			t.Fatalf("%s: %+v", tc.scope, doc)
		}
	}
}
