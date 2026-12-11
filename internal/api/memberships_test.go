package api

import (
	"os"
	"strings"
	"testing"
)

// 🔴 THE `memberships` ROUTE, MEASURED OVER THE SERVED ANSWER: the body, refused == absent, the id's
// validation order, the journal's states and the uniform 401. All names and ids are synthetic.

// seedMemberships registers two arcs through the real write route: alpha-notes/gadget-rollout lists
// s-0042 (readable to wide only), beta-notes/widget-fix lists s.dotted-07 (readable to both) — an id
// with a `.`, which no path component may carry.
func seedMemberships(t *testing.T, h *harness) {
	t.Helper()
	withJournal(t, h)
	if got := h.do(t, "PUT", "/api/v1/arc/alpha-notes/gadget-rollout", wideToken, nil, arcPayload); got.status != 200 {
		t.Fatalf("seed alpha: %d %q", got.status, got.body)
	}
	if got := h.do(t, "PUT", "/api/v1/arc/beta-notes/widget-fix", narrowToken, nil,
		`{"schema":1,"status":"closed","closing_kind":"check","members":[{"session":"s.dotted-07","role":"wrote","first_seen":""}]}`); got.status != 200 {
		t.Fatalf("seed beta: %d %q", got.status, got.body)
	}
}

// TestTheMembershipsRouteServesTheArcsListingASession pins the whole served answer — status, the
// three headers a client reads, and the literal JSON body. RED at the base: the head does not exist,
// so the request answers the no-route 404.
func TestTheMembershipsRouteServesTheArcsListingASession(t *testing.T) {
	h := newHarness(t)
	seedMemberships(t, h)
	got := h.do(t, "GET", "/api/v1/memberships?session=s-0042", wideToken, nil, "")
	want := `{
  "schema": 1,
  "status": "member-of",
  "session": "s-0042",
  "damaged": false,
  "arcs": [
    {
      "home": "alpha-notes",
      "slug": "gadget-rollout",
      "status": "open",
      "role": "originated",
      "summary": null
    }
  ]
}
`
	if got.status != 200 || got.body != want || got.headers.Get("X-Store-Status") != "member-of" ||
		got.headers.Get("X-Store-Exit") != "0" || got.headers.Get("Content-Type") != "application/json" {
		t.Fatalf("memberships: %d %s exit=%s %s\n%s", got.status, got.headers.Get("X-Store-Status"),
			got.headers.Get("X-Store-Exit"), got.headers.Get("Content-Type"), got.body)
	}
	if got.headers.Get("X-Store-Revision") != "" {
		t.Fatalf("the answer reads no scope, so it carries no scope revision: %q", got.headers.Get("X-Store-Revision"))
	}
	head := h.do(t, "HEAD", "/api/v1/memberships?session=s-0042", wideToken, nil, "")
	if head.status != 200 || head.body != "" || head.headers.Get("X-Store-Status") != "member-of" ||
		head.headers.Get("Content-Length") != got.headers.Get("Content-Length") {
		t.Fatalf("HEAD: %d %q %s len=%s", head.status, head.body, head.headers.Get("X-Store-Status"), head.headers.Get("Content-Length"))
	}
}

// TestADottedSessionIdIsAskedInTheQuery: the reason the id is a query parameter. The same id as a
// path component is never dispatched (arity 1), and the query form finds the membership.
func TestADottedSessionIdIsAskedInTheQuery(t *testing.T) {
	h := newHarness(t)
	seedMemberships(t, h)
	got := h.do(t, "GET", "/api/v1/memberships?session=s.dotted-07", narrowToken, nil, "")
	if got.status != 200 || got.headers.Get("X-Store-Status") != "member-of" ||
		!strings.Contains(got.body, `"slug": "widget-fix"`) || !strings.Contains(got.body, `"role": "wrote"`) {
		t.Fatalf("a dotted id: %d %s\n%s", got.status, got.headers.Get("X-Store-Status"), got.body)
	}
	if path := h.do(t, "GET", "/api/v1/memberships/s.dotted-07", narrowToken, nil, ""); path.status == 200 {
		t.Fatalf("the path form must not dispatch: %d %q", path.status, path.body)
	}
}

// TestAMembershipInAHiddenArcAnswersExactlyLikeNone is refused == absent, over every header a client
// reads and the body with the echoed id swapped. s-0042 is listed only by an arc homed in alpha-notes,
// which narrow cannot read. POSITIVE CONTROL: the wide caller is told it is a member.
func TestAMembershipInAHiddenArcAnswersExactlyLikeNone(t *testing.T) {
	h := newHarness(t)
	seedMemberships(t, h)
	refused := h.do(t, "GET", "/api/v1/memberships?session=s-0042", narrowToken, nil, "")
	absent := h.do(t, "GET", "/api/v1/memberships?session=s-0999", narrowToken, nil, "")
	if refused.status != 200 || refused.headers.Get("X-Store-Status") != "no-membership" ||
		strings.Contains(refused.body, "alpha-notes") || strings.Contains(refused.body, "gadget-rollout") {
		t.Fatalf("a hidden membership leaked: %d %s\n%s", refused.status, refused.headers.Get("X-Store-Status"), refused.body)
	}
	if strings.ReplaceAll(refused.body, "s-0042", "s-0999") != absent.body {
		t.Fatalf("refused differs from absent:\n%s\n---\n%s", refused.body, absent.body)
	}
	for _, name := range []string{"X-Store-Status", "X-Store-Exit", "X-Store-Revision", "Content-Type", "Content-Length"} {
		if refused.headers.Get(name) != absent.headers.Get(name) {
			t.Fatalf("%s differs: refused %q, absent %q", name, refused.headers.Get(name), absent.headers.Get(name))
		}
	}
	if wide := h.do(t, "GET", "/api/v1/memberships?session=s-0042", wideToken, nil, ""); wide.headers.Get("X-Store-Status") != "member-of" {
		t.Fatalf("CONTROL: the wide caller is a reader of alpha-notes: %s", wide.headers.Get("X-Store-Status"))
	}
}

// TestTheSessionIsValidatedBeforeTheJournalIsRead: with an UNREADABLE journal (a directory), a missing,
// empty or malformed id is still the 400 — a refusal is a function of the parameter alone — and a
// well-formed id is the 503 "could not look", never `no-membership`.
func TestTheSessionIsValidatedBeforeTheJournalIsRead(t *testing.T) {
	h := newHarness(t)
	h.srv.ArcJournal = t.TempDir()
	for _, target := range []string{
		"/api/v1/memberships",
		"/api/v1/memberships?session=",
		"/api/v1/memberships?session=-leading-dash",
		"/api/v1/memberships?session=has%20space",
		"/api/v1/memberships?session=s-0042&session=bad%5D",
	} {
		got := h.do(t, "GET", target, wideToken, nil, "")
		if got.status != 400 || got.headers.Get("X-Store-Status") != "bad-request" || !strings.Contains(got.body, "session") {
			t.Fatalf("%s: want the 400, got %d %s %q", target, got.status, got.headers.Get("X-Store-Status"), got.body)
		}
	}
	got := h.do(t, "GET", "/api/v1/memberships?session=s-0042", wideToken, nil, "")
	if got.status != 503 || got.headers.Get("X-Store-Status") != "store-unreachable" {
		t.Fatalf("an unreadable journal is could-not-look: %d %s %q", got.status, got.headers.Get("X-Store-Status"), got.body)
	}
}

// TestMembershipsWithNoJournalIsTheOffState: 200 `registrations-unconfigured`, exit 0 — never `none`.
func TestMembershipsWithNoJournalIsTheOffState(t *testing.T) {
	h := newHarness(t)
	got := h.do(t, "GET", "/api/v1/memberships?session=s-0042", wideToken, nil, "")
	if got.status != 200 || got.headers.Get("X-Store-Status") != "registrations-unconfigured" ||
		!strings.Contains(got.body, `"status": "registrations-unconfigured"`) {
		t.Fatalf("no journal: %d %s %q", got.status, got.headers.Get("X-Store-Status"), got.body)
	}
}

// TestMembershipsIsBehindTheUniform401: no credential gets the same bytes `arcs` gives one.
func TestMembershipsIsBehindTheUniform401(t *testing.T) {
	h := newHarness(t)
	seedMemberships(t, h)
	got := h.do(t, "GET", "/api/v1/memberships?session=s-0042", "", nil, "")
	ref := h.do(t, "GET", "/api/v1/arcs/alpha-notes", "", nil, "")
	if got.status != 401 || got.body != ref.body || got.headers.Get("Content-Type") != ref.headers.Get("Content-Type") {
		t.Fatalf("unauthenticated: %d %q (arcs answers %d %q)", got.status, got.body, ref.status, ref.body)
	}
}

// TestTheArcReadsShareOneCachedJournalAndWarnOncePerVersion: every arc read route goes through the
// cached journal, a registration is visible on the very next read (the append moves the cache key),
// and the damaged-journal line reaches the operator log once per journal VERSION rather than once per
// request. RED with `fresh &&` dropped from `arcSnapshot` (three warnings for one version).
func TestTheArcReadsShareOneCachedJournalAndWarnOncePerVersion(t *testing.T) {
	h := newHarness(t)
	var warned []string
	h.srv.Warn = func(line string) { warned = append(warned, line) }
	seedMemberships(t, h)
	// A torn tail: a partial record with no newline, as a crash mid-write leaves it.
	f, err := os.OpenFile(h.srv.ArcJournal, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"schema":1,"home":"alpha`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, target := range []string{"/api/v1/memberships?session=s-0042", "/api/v1/arcs/alpha-notes",
		"/api/v1/arc/alpha-notes/gadget-rollout"} {
		if got := h.do(t, "GET", target, wideToken, nil, ""); got.status != 200 {
			t.Fatalf("%s: %d %q", target, got.status, got.body)
		}
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "torn tail: true") {
		t.Fatalf("one damaged version must warn once, got %d: %q", len(warned), warned)
	}
	// A new registration (the PUT seals the torn tail and appends): visible at once, and a new version.
	if got := h.do(t, "PUT", "/api/v1/arc/alpha-notes/second-arc", wideToken, nil, arcPayload); got.status != 200 {
		t.Fatalf("register: %d %q", got.status, got.body)
	}
	got := h.do(t, "GET", "/api/v1/memberships?session=s-0042", wideToken, nil, "")
	if !strings.Contains(got.body, `"slug": "second-arc"`) || !strings.Contains(got.body, `"slug": "gadget-rollout"`) {
		t.Fatalf("a registration must be visible on the next read:\n%s", got.body)
	}
}
