package report

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ZacxDev/cairn/internal/arcs"
	"github.com/ZacxDev/cairn/internal/store"
)

// 🔴 "WHICH ARCS IS SESSION S A MEMBER OF" — THE POD'S `memberships?session=<id>` ANSWER, AND THE
// CLIENT'S `arc-memberships`. Until this existed the question had one answer surface, the browser's
// session page (`SessionAcross`), which also walks the store; this one reads ONLY the arc journal, so
// it is cheap enough to ask once per live session.
//
// 🔴 IT IS THE ARC HALF OF `walkReadable`, NOT A SECOND WALK. Both call [visibleMemberships], so the
// browser page listing an arc for a session and this answer omitting it (or the reverse) is not
// constructible from here.
//
// 🔴 VISIBILITY IS `arcs.Registration.VisibleTo` AND NOTHING ELSE. A session whose arcs are all
// homed in scopes the caller cannot read (and did not opt in through a scope it can) produces the
// SAME `no-membership` answer as an id no arc ever listed — the hidden arc is not named, not counted
// and not hinted at. The id is echoed because the caller sent it; nothing in the body depends on
// anything the caller cannot see.
//
// 🔴 THE SESSION ID IS A QUERY PARAMETER, NOT A PATH COMPONENT, because a session id may contain a
// `.` (`write.SessionComponent`) and a path component may not (`authz.SafePathComponent`). The route
// validates the id against `write.SessionComponent` before the journal is read, so a malformed id is
// the same 400 whatever the journal holds.

// The memberships status tokens. Each is a distinct mechanism:
//
//   - `registrations-unconfigured`: the pod has no journal; nothing was looked at. Never "none".
//   - `no-membership`: the journal was read and no arc VISIBLE TO THE CALLER lists the session —
//     never listed, or listed only by arcs the caller cannot see, indistinguishably.
//   - `member-of`: at least one visible arc lists it; each is listed.
//
// "Could not look" — a configured journal the pod could not read — is never a report: it is the
// route's 503 `store-unreachable`, the same answer every arc route gives.
const (
	StatusNoMembership = "no-membership"
	StatusMemberOf     = "member-of"
)

// MembershipsSchema is the `schema` field of the JSON document. Adding a field is compatible and
// does not move it; removing, renaming or re-typing one does.
const MembershipsSchema = 1

// MembershipSummaryItems is how many `state_now` and `next_steps` items each listed arc carries —
// the HEAD of each list, in the tool's own order. The full counts ride beside them, so a reader can
// tell a short list from a cut one; the whole summary is `arc/<home>/<slug>`.
const MembershipSummaryItems = 3

// MembershipsVisibilityLine is pinned as a WHOLE string by `memberships_test.go`.
const MembershipsVisibilityLine = "visibility: an arc is listed only when it is visible to you (its HOME scope is readable, or it opted in through a declared scope you can read) — a session whose arcs are all hidden answers exactly like one no arc lists"

// MembershipsReport is the answer to `memberships?session=<id>`, and it IS the JSON body.
type MembershipsReport struct {
	Schema  int    `json:"schema"`
	Status  string `json:"status"`
	Session string `json:"session"`
	// Damaged is the journal's own `Damaged()`: a record could not be read, so an arc registered only
	// by such a record is not listed. The FACT only — the counts are over every caller's arcs and go
	// to the operator log.
	Damaged bool `json:"damaged"`
	// Arcs is every visible arc listing the session, in `arcs.Snapshot.Sorted` order (home, then
	// slug). Never null.
	Arcs []Membership `json:"arcs"`
}

// Membership is one arc the session is a member of: the arc's key and status essentials, the
// member's own role, and the head of the arc's summary.
type Membership struct {
	Home        string `json:"home"`
	Slug        string `json:"slug"`
	Status      string `json:"status"`
	ClosingKind string `json:"closing_kind"`
	// Role and FirstSeen are THIS MEMBER's, as the registering tool recorded them.
	Role      string `json:"role"`
	FirstSeen string `json:"first_seen"`
	// ReportedAt is the tool's own "measured at" ("" when it stated none); RegisteredAt is the pod's
	// clock when the latest registration was appended.
	ReportedAt   string `json:"reported_at"`
	RegisteredAt string `json:"registered_at"`
	// Summary is nil for an arc registered without one (schema 1).
	Summary *MembershipSummary `json:"summary"`
}

// MembershipSummary is the head of an arc's summary: whose word it is and as of which commit, and the
// first [MembershipSummaryItems] of each list with the list's full length.
type MembershipSummary struct {
	CommittedAt    string   `json:"committed_at"`
	Commit         string   `json:"commit"`
	RepoPath       string   `json:"repo_path"`
	StateNow       []string `json:"state_now"`
	StateNowCount  int      `json:"state_now_count"`
	NextSteps      []string `json:"next_steps"`
	NextStepsCount int      `json:"next_steps_count"`
}

// Memberships derives the answer. `snap` is nil when no journal is configured.
//
// ⚠ THE ID IS MATCHED BYTE-EXACT AND NEVER VALIDATED HERE — `SessionAcross`'s rule: whether it is a
// possible session id is the route's bound (`write.SessionComponent`), checked before this is called.
func Memberships(session string, visible store.ScopeSet, snap *arcs.Snapshot) MembershipsReport {
	rep := MembershipsReport{Schema: MembershipsSchema, Session: session, Arcs: []Membership{}}
	if snap == nil {
		rep.Status = StatusRegistrationsUnconfigured
		return rep
	}
	rep.Damaged = snap.Damaged()
	visibleMemberships(snap, visible, func(id string) bool { return id == session },
		func(reg arcs.Registration, m arcs.Member) {
			rep.Arcs = append(rep.Arcs, membershipOf(reg, m))
		})
	if len(rep.Arcs) == 0 {
		rep.Status = StatusNoMembership
	} else {
		rep.Status = StatusMemberOf
	}
	return rep
}

func membershipOf(reg arcs.Registration, m arcs.Member) Membership {
	out := Membership{Home: reg.Home, Slug: reg.Slug, Status: reg.Status, ClosingKind: reg.ClosingKind,
		Role: m.Role, FirstSeen: m.FirstSeen, ReportedAt: reg.ReportedAt, RegisteredAt: reg.RegisteredAt}
	if s := reg.Summary; s != nil {
		out.Summary = &MembershipSummary{
			CommittedAt: s.Source.CommittedAt, Commit: s.Source.Commit, RepoPath: s.Source.RepoPath,
			StateNow: summaryHead(s.StateNow), StateNowCount: len(s.StateNow),
			NextSteps: summaryHead(s.NextSteps), NextStepsCount: len(s.NextSteps),
		}
	}
	return out
}

// summaryHead is the first [MembershipSummaryItems] items, copied, never nil.
func summaryHead(items []string) []string {
	n := min(len(items), MembershipSummaryItems)
	return append([]string{}, items[:n]...)
}

// Exit is 0 for every memberships answer — the arc reads' rule (Q5): each is a statement made after
// looking, or the designed off state. "Could not look" is the route's 503, never a report.
func (MembershipsReport) Exit() int { return 0 }

// JSON is the pod's body: the report, indented, with a trailing newline. `<`, `>` and `&` are not
// escaped — nothing here is embedded in HTML, and summary text should reach a consumer as written.
func (r MembershipsReport) JSON() ([]byte, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

// RenderText is the human form the client prints (the pod serves [MembershipsReport.JSON]).
//
// 🔴 EVERY ARC'S SUMMARY LINE SAYS WHOSE WORD IT IS AND AS OF WHEN, BEFORE ANY CLAIM — the arc
// page's rule (`ArcReport.SummaryLines`): a reader citing it cites that commit's date.
func (r MembershipsReport) RenderText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "cairn-memberships: status=%s session=%s\n", r.Status, r.Session)
	b.WriteString("  " + MembershipsVisibilityLine + "\n")
	b.WriteString("  " + ArcsRegistrationLine + "\n")
	if r.Damaged {
		b.WriteString("  " + ArcsDamagedLine + "\n")
	}
	b.WriteString("\n")
	switch r.Status {
	case StatusRegistrationsUnconfigured:
		b.WriteString(RegistrationsUnconfiguredBody + "\n")
		return b.String()
	case StatusNoMembership:
		b.WriteString("NO ARC VISIBLE TO YOU LISTS THIS SESSION AS A MEMBER. A session no arc lists and one listed only by arcs homed in scopes you cannot read answer identically, by design; membership is pushed at handoff, so a session that has not handed off yet is in no arc.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "arcs: %d, ordered by home scope then slug\n", len(r.Arcs))
	for _, a := range r.Arcs {
		reported := a.ReportedAt
		if reported == "" {
			reported = "an unstated time"
		}
		fmt.Fprintf(&b, "- %s/%s · status %s · closing %s · role %s · reported at %s\n",
			a.Home, a.Slug, StatusWord(a.Status), a.ClosingKind, a.Role, reported)
		if a.Summary == nil {
			b.WriteString("  summary: none registered\n")
			continue
		}
		s := a.Summary
		fmt.Fprintf(&b, "  summary: the registering tool's own word, commit %s (committed %s)\n", s.Commit, s.CommittedAt)
		writeSummaryHead(&b, "state now", s.StateNow, s.StateNowCount)
		writeSummaryHead(&b, "next steps (ranked)", s.NextSteps, s.NextStepsCount)
	}
	return b.String()
}

func writeSummaryHead(b *strings.Builder, label string, items []string, total int) {
	fmt.Fprintf(b, "  %s: %d of %d\n", label, len(items), total)
	for _, item := range items {
		b.WriteString("    " + item + "\n")
	}
}
