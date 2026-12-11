package api

import (
	"strings"
	"testing"
	"time"
)

// 🔴 `arcs/<scope>?format=json`, MEASURED OVER THE SERVED ANSWER. All names, ids and dates are
// synthetic.

// seedArcsAt registers alpha-notes/gadget-rollout (declaring beta-notes) at T1 and
// beta-notes/widget-fix at the LATER T2, so newest-first and home/slug order disagree on beta-notes.
func seedArcsAt(t *testing.T, h *harness) {
	t.Helper()
	withJournal(t, h)
	at := func(day int) { h.srv.Now = func() time.Time { return time.Date(2000, 1, day, 0, 0, 0, 0, time.UTC) } }
	at(3)
	if got := h.do(t, "PUT", "/api/v1/arc/alpha-notes/gadget-rollout", wideToken, nil, arcPayload); got.status != 200 {
		t.Fatalf("seed alpha: %d %q", got.status, got.body)
	}
	at(4)
	if got := h.do(t, "PUT", "/api/v1/arc/beta-notes/widget-fix", narrowToken, nil, `{"schema":1,"status":"closed"}`); got.status != 200 {
		t.Fatalf("seed beta: %d %q", got.status, got.body)
	}
}

// TestTheArcsRouteServesTheListingAsJSONNewestFirst pins the whole served answer. RED at the base: the
// pod ignores `format` and answers the text listing.
func TestTheArcsRouteServesTheListingAsJSONNewestFirst(t *testing.T) {
	h := newHarness(t)
	seedArcsAt(t, h)
	got := h.do(t, "GET", "/api/v1/arcs/beta-notes?format=json", wideToken, nil, "")
	want := `{
  "schema": 1,
  "status": "arcs-listed",
  "scope": "beta-notes",
  "damaged": false,
  "arcs": [
    {
      "home": "beta-notes",
      "slug": "widget-fix",
      "status": "closed",
      "registered_at": "2000-01-04T00:00:00Z",
      "summary": null
    },
    {
      "home": "alpha-notes",
      "slug": "gadget-rollout",
      "status": "open",
      "registered_at": "2000-01-03T00:00:00Z",
      "summary": null
    }
  ]
}
`
	if got.status != 200 || got.body != want || got.headers.Get("Content-Type") != "application/json" ||
		got.headers.Get("X-Store-Status") != "arcs-listed" || got.headers.Get("X-Store-Exit") != "0" {
		t.Fatalf("json listing: %d %s %s\n%s", got.status, got.headers.Get("Content-Type"), got.headers.Get("X-Store-Status"), got.body)
	}
	// The text listing is unchanged by the parameter's existence, and `format=text` IS it.
	text := h.do(t, "GET", "/api/v1/arcs/beta-notes", wideToken, nil, "")
	if explicit := h.do(t, "GET", "/api/v1/arcs/beta-notes?format=text", wideToken, nil, ""); explicit.body != text.body ||
		!strings.HasPrefix(strings.SplitN(text.body, "\n\n", 2)[1], "cairn-arcs: status=arcs-listed scope=beta-notes\n") {
		t.Fatalf("format=text must be the text listing:\n%s\n---\n%s", explicit.body, text.body)
	}
	// The same VisibleTo rule as the text listing: narrow cannot read alpha-notes, so gadget-rollout
	// (homed there) is not listed even though it declares beta-notes.
	narrow := h.do(t, "GET", "/api/v1/arcs/beta-notes?format=json", narrowToken, nil, "")
	if !strings.Contains(narrow.body, `"slug": "widget-fix"`) || strings.Contains(narrow.body, "gadget-rollout") ||
		strings.Contains(narrow.body, "alpha-notes") {
		t.Fatalf("a hidden-home arc leaked into the JSON listing:\n%s", narrow.body)
	}
}

// TestTheJSONListingRefusesExactlyLikeAbsence: a scope the caller cannot read answers what a scope
// that never existed answers, body (scope name swapped) and every header, `X-Store-Revision` included
// — alpha-notes carries a `.git/HEAD`, so it is the header that COULD tell them apart. POSITIVE
// CONTROL: the wide reader gets the real revision.
func TestTheJSONListingRefusesExactlyLikeAbsence(t *testing.T) {
	h := newHarness(t)
	seedArcsAt(t, h)
	refused := h.do(t, "GET", "/api/v1/arcs/alpha-notes?format=json", narrowToken, nil, "")
	absent := h.do(t, "GET", "/api/v1/arcs/ghost-void?format=json", narrowToken, nil, "")
	allowed := h.do(t, "GET", "/api/v1/arcs/alpha-notes?format=json", wideToken, nil, "")
	if refused.headers.Get("X-Store-Status") != "scope-absent" || strings.Contains(refused.body, "gadget-rollout") {
		t.Fatalf("refused: %s\n%s", refused.headers.Get("X-Store-Status"), refused.body)
	}
	if strings.ReplaceAll(refused.body, "alpha-notes", "ghost-void") != absent.body {
		t.Fatalf("refused differs from absent:\n%s\n---\n%s", refused.body, absent.body)
	}
	for _, name := range []string{"X-Store-Status", "X-Store-Exit", "X-Store-Revision", "X-Store-Snapshot", "Content-Type"} {
		if refused.headers.Get(name) != absent.headers.Get(name) {
			t.Fatalf("%s differs: refused %q, absent %q", name, refused.headers.Get(name), absent.headers.Get(name))
		}
	}
	if allowed.headers.Get("X-Store-Revision") == refused.headers.Get("X-Store-Revision") {
		t.Fatal("CONTROL: the allowed read must expose the real revision")
	}
}

// TestTheJSONListingRefusesABadFormatBeforeTheJournalIsRead: with an UNREADABLE journal, an unknown
// format and `format=json` beside `check=1` are still the 400; a valid request is the 503, never an
// empty list.
func TestTheJSONListingRefusesABadFormatBeforeTheJournalIsRead(t *testing.T) {
	h := newHarness(t)
	h.srv.ArcJournal = t.TempDir()
	for _, target := range []string{
		"/api/v1/arcs/alpha-notes?format=yaml",
		"/api/v1/arcs/alpha-notes?format=",
		"/api/v1/arcs/alpha-notes?format=json&check=1",
	} {
		if got := h.do(t, "GET", target, wideToken, nil, ""); got.status != 400 || got.headers.Get("X-Store-Status") != "bad-request" {
			t.Fatalf("%s: want the 400, got %d %s %q", target, got.status, got.headers.Get("X-Store-Status"), got.body)
		}
	}
	if got := h.do(t, "GET", "/api/v1/arcs/alpha-notes?format=json", wideToken, nil, ""); got.status != 503 ||
		got.headers.Get("X-Store-Status") != "store-unreachable" {
		t.Fatalf("an unreadable journal is could-not-look: %d %s %q", got.status, got.headers.Get("X-Store-Status"), got.body)
	}
}
