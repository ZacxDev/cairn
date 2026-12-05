package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/write"
)

// THE PHASE 3a MARKER FREEZE, ENFORCED BY THE POD (round-1 audit Y2 on #338). Until this, only
// the Go client refused a write that ADDS an `OPEN:`/`RESOLVED` marker, so an older client,
// another host or a direct request still added them. Every request below is a RAW HTTP request
// to the server: no client code runs, so a refusal here can only be the pod's.
//
// RED at 5477a18: each refused row there answers 200/201 and the marker lands on disk.

// freezeEntry is a well-formed alpha-notes entry with the given requirements and journal.
func freezeEntry(service, requirements string, journal ...string) string {
	req := ""
	if requirements != "" {
		req = "## Requirements\n" + requirements + "\n\n"
	}
	return "---\nservice: " + service + "\nscope: alpha-notes\n---\n\n## What it is\nsynthetic.\n\n" +
		req + "## Nuance / work-history\n" + strings.Join(journal, "\n") + "\n"
}

// theFreezePrefix is the start of the 422 body, spelled out rather than built from
// `write.BulletPolicy.Refusal`, so a mutant of that sentence cannot move both sides.
const theFreezePrefix = "unprocessable: refused: this write ADDS an `OPEN:`/`RESOLVED` lifecycle marker ("

func assertFrozen(t *testing.T, got reply, path string, before []byte) {
	t.Helper()
	if got.status != 422 || got.headers.Get("X-Store-Status") != "entry-shape" {
		t.Fatalf("status=%d X-Store-Status=%q, want 422 entry-shape\nbody: %s",
			got.status, got.headers.Get("X-Store-Status"), got.body)
	}
	if !strings.HasPrefix(got.body, theFreezePrefix) {
		t.Fatalf("the 422 is not the freeze's sentence:\n%s", got.body)
	}
	after, err := os.ReadFile(path)
	if before == nil {
		if !os.IsNotExist(err) {
			t.Fatalf("a refused create left something at %s (err %v)", path, err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("a refused write changed the entry on disk:\n%s", after)
	}
}

func TestThePodRefusesAnAppendThatAddsAMarker(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(h.root, "alpha-notes", "gadget-one.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		"OPEN: a chore sent around the client",
		"RESOLVED abc1234: a closure sent around the client",
		" OPEN: behind an NBSP",
		"　RESOLVED abc1234: behind an ideographic space",
	} {
		body := `{"text":` + jsonString(text) + `,"session":"ses-r5j1"}`
		got := h.do(t, "POST", "/api/v1/entry/alpha-notes/gadget-one/bullets", wideToken,
			map[string]string{"Content-Type": "application/json"}, body)
		assertFrozen(t, got, path, before)
	}
	// Positive control: an append with no marker lands, so the 422s above are the freeze and
	// not a route that refuses everything.
	got := h.do(t, "POST", "/api/v1/entry/alpha-notes/gadget-one/bullets", wideToken,
		map[string]string{"Content-Type": "application/json"},
		`{"text":"conclusion: the reaper wins the race","session":"ses-r5j1"}`)
	if got.status != 200 || got.headers.Get("X-Store-Status") != "appended" {
		t.Fatalf("the control append: %d %q\n%s", got.status, got.headers.Get("X-Store-Status"), got.body)
	}
}

func TestThePodRefusesAReplaceThatAddsAMarkerAndAllowsAFlip(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(h.root, "alpha-notes", "gadget-one.md")
	// The stored base: 1 OPEN in the journal, 1 OPEN under Requirements (counts chosen apart
	// from the drafts' so a mutant reading the wrong side's count cannot pass).
	base := freezeEntry("gadget-one", "- OPEN: (operator) the gadget names its owner.",
		"- 2000-01-03: OPEN: the drain hook races the reaper.",
		"- 2000-01-02: pointer: runbooks/gadget.md")
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	put := func(body string) reply {
		current, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return h.do(t, "PUT", "/api/v1/entry/alpha-notes/gadget-one", wideToken,
			map[string]string{"If-Match": `"` + write.EntryRevision(current) + `"`}, body)
	}

	for name, draft := range map[string]string{
		"a new journal OPEN": freezeEntry("gadget-one", "- OPEN: (operator) the gadget names its owner.",
			"- 2000-02-01: OPEN: a new chore.",
			"- 2000-01-03: OPEN: the drain hook races the reaper.",
			"- 2000-01-02: pointer: runbooks/gadget.md"),
		"a new RESOLVED beside the OPEN": freezeEntry("gadget-one", "- OPEN: (operator) the gadget names its owner.",
			"- 2000-02-01: RESOLVED 7654321: another closure.",
			"- 2000-01-03: OPEN: the drain hook races the reaper.",
			"- 2000-01-02: pointer: runbooks/gadget.md"),
		// G1: the requirements population is frozen too, judged on its own.
		"a new Requirements OPEN": freezeEntry("gadget-one",
			"- OPEN: (operator) the gadget names its owner.\n- OPEN: (operator) a brand new requirement.",
			"- 2000-01-03: OPEN: the drain hook races the reaper.",
			"- 2000-01-02: pointer: runbooks/gadget.md"),
		"a journal OPEN moved under Requirements": freezeEntry("gadget-one",
			"- OPEN: (operator) the gadget names its owner.\n- OPEN: the drain hook races the reaper.",
			"- 2000-01-02: pointer: runbooks/gadget.md"),
	} {
		t.Run(name, func(t *testing.T) {
			assertFrozen(t, put(draft), path, []byte(base))
		})
	}

	// Positive controls, in order: an unchanged re-send carrying the existing markers, then a
	// flip in place. Both must land, or the refusals above prove nothing.
	if got := put(base); got.status != 200 {
		t.Fatalf("re-sending the stored entry unchanged: %d\n%s", got.status, got.body)
	}
	flipped := freezeEntry("gadget-one", "- RESOLVED 9a8b7c6: (operator) the gadget names its owner.",
		"- 2000-01-03: RESOLVED 9a8b7c6: the drain hook races the reaper.",
		"- 2000-01-02: pointer: runbooks/gadget.md")
	if got := put(flipped); got.status != 200 {
		t.Fatalf("flipping both OPENs to RESOLVED in place: %d\n%s", got.status, got.body)
	}
	if after, _ := os.ReadFile(path); string(after) != flipped {
		t.Fatalf("the flip answered 200 and did not land:\n%s", after)
	}
}

func TestThePodRefusesACreateThatCarriesAMarker(t *testing.T) {
	h := newHarness(t)
	target := filepath.Join(h.root, "alpha-notes", "fresh-gadget.md")
	got := h.do(t, "PUT", "/api/v1/entry/alpha-notes/fresh-gadget", wideToken,
		map[string]string{"If-None-Match": "*"},
		freezeEntry("fresh-gadget", "", "- 2000-01-01: OPEN: a chore created around the client."))
	assertFrozen(t, got, target, nil)
	// Control: the same create without the marker lands at 201.
	got = h.do(t, "PUT", "/api/v1/entry/alpha-notes/fresh-gadget", wideToken,
		map[string]string{"If-None-Match": "*"},
		freezeEntry("fresh-gadget", "", "- 2000-01-01: decision: a chore tracked elsewhere."))
	if got.status != 201 {
		t.Fatalf("the control create: %d\n%s", got.status, got.body)
	}
}

// jsonString is `s` as a JSON string literal; the bodies above carry non-ASCII spaces.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
