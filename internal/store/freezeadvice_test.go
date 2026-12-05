package store

import (
	"strings"
	"testing"
)

// TestNoAdvisoryTellsTheWriterToAddAMarker pins every advisory remedy that touches a lifecycle
// marker, WHOLE, now that Phase 3a FREEZES `OPEN:`/`RESOLVED` (cairn #338). The old
// remedies — "Fix the line: the marker follows …", "PROMOTING the line to a top-level bullet",
// restoring a dropped `OPEN:` line as it was — each turn a non-declaring line into a DECLARED
// marker, which the client and the pod now refuse. So the remedy for still-open work is a handoff
// next-step or an HQ task, and the flip `OPEN:` → `RESOLVED <sha>:` in place stays.
//
// The lines are pinned as whole strings, not by keyword: a guard on words is walkable by
// rewording. RED at 5477a18: the near-miss, guessed, dropped-marker and reachability lines there
// carry the add-a-marker remedies.
func TestNoAdvisoryTellsTheWriterToAddAMarker(t *testing.T) {
	actions := []OpenAction{
		{Filename: "a.md", Declared: true, FirstLine: "- 2000-01-04: OPEN: declared."},
		{Filename: "b.md", NearMiss: true, FirstLine: "- 2000-01-04: Open: near."},
		{Filename: "b.md", NearMiss: true, FirstLine: "- 2000-01-04: OPEN near."},
		{Filename: "c.md", FirstLine: "- 2000-01-04: TODO wire the probe."},
	}
	dropped := []DroppedLineFinding{{Filename: "d.md", Offset: 2, Line: "OPEN: lost head", CarriesMarker: true}}
	unreachable := []UnreachableMarkerFinding{{Filename: "e.md", Offset: 2,
		BulletFirstLine: "- 2000-01-04: a wrapped bullet", Line: "  OPEN: on line two", Openness: OpennessOpen}}
	lines := ValidationAdvisoryLines(9, nil, dropped, actions, unreachable)
	has := func(want string) {
		t.Helper()
		for _, ln := range lines {
			if ln == want {
				return
			}
		}
		t.Errorf("no advisory line is exactly\n  %q\nlines:\n%s", want, strings.Join(lines, "\n"))
	}
	// Kept: the flip in place is the one marker edit the freeze allows.
	has("  🔴 1 declared `OPEN:` — exact, the writer said so. Re-check against the repo; if it " +
		"landed, rewrite as `RESOLVED <sha>:` in place.")
	has("  🔴 2 bullet(s) look like an ATTEMPTED marker that did not parse — they declare nothing " +
		"and show no badge. Do NOT repair the marker: `OPEN:`/`RESOLVED` markers are FROZEN, so a " +
		"repaired one is an ADDED marker and the write is refused. Track work that is still open " +
		"as a handoff next-step or an HQ task, and reword the bullet without a marker (a " +
		"`conclusion:` once it is done).")
	has("  ⚠ 1 unmarked bullet(s) that READ like an open action. AT LEAST this many — two " +
		"measured phrasings, unknown recall. Do NOT mark them `OPEN:` (an added marker is " +
		"refused): track work that is still open as a handoff next-step or an HQ task.")
	has("  🔴 1 of them looks like a `OPEN:`/`RESOLVED:` DECLARATION. That is an open action the " +
		"store is actively failing to report — it raises no badge and is counted in no openness " +
		"total, because the bullet that would carry it no longer exists. Restoring it WITH its " +
		"marker adds one, which the `OPEN:`/`RESOLVED` freeze refuses: restore the text without " +
		"the marker, and track work that is still open as a handoff next-step or an HQ task.")
	found := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "🔴 1 MARKER(S) OUT OF REACH") {
			found = true
			if want := "do NOT promote it to a bullet of its own: that ADDS a declared marker, " +
				"which the `OPEN:`/`RESOLVED` freeze refuses. Track work that is still open as a " +
				"handoff next-step or an HQ task, and reword the line without the marker."; !strings.HasSuffix(ln, want) {
				t.Errorf("the reachability line does not end on the freeze remedy:\n%s", ln)
			}
		}
	}
	if !found {
		t.Errorf("no reachability header line, so its remedy was not checked:\n%s", strings.Join(lines, "\n"))
	}
}
