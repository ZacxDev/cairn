package api

import (
	"net/url"
	"strconv"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/write"
)

// memberships is the `GET`/`HEAD memberships?session=<id>`: which registered arcs list one session as
// a member, as JSON (`report.MembershipsReport`) — the arc half of the browser's session page, served.
//
// 🔴 THE ID IS A QUERY PARAMETER, NOT A PATH COMPONENT. A session id may contain `.`
// (`write.SessionComponent`), which `checkPathComponents` refuses in a path, so `memberships/<id>`
// would answer a 400 for a real session. The route's arity is 1, so `memberships/<anything>` does not
// dispatch at all (the no-route 404).
//
// 🔴 THE ID IS VALIDATED BEFORE THE JOURNAL IS READ — absent, empty or not a `SessionComponent` is the
// same 400 whatever the journal holds, so a refusal says nothing about any arc. Repeated, the LAST
// value wins (`lastValue`, every route's rule). Any other parameter is ignored (`recall`'s rule).
//
// 🔴 AUTHORISED BY `rq.visible` AND NOTHING ELSE, through `report.Memberships` → `VisibleTo`: a session
// listed only by arcs this caller cannot see answers byte-for-byte what an id no arc lists answers
// (`no-membership`), which the conformance pair `memberships` in `refused_equals_absent` pins on the
// wire.
//
// The journal states are the arc routes': unset → `registrations-unconfigured` (200); configured but
// unreadable → `*arcs.JournalUnreadableError`, which `finish` answers as `store-unreachable` (503) —
// "could not look", never "no membership".
//
// ⚠ NO `X-Store-Revision` AND NO SNAPSHOT STAMP: both are facts about a SCOPE's store files, and this
// answer reads no scope — only the journal, which lives outside the store tree.
func (s *Server) memberships(rq *request, _ []string, params url.Values) error {
	session, given := lastValue(params, "session")
	if !given || session == "" {
		return badRequest("session is required and must be non-empty")
	}
	if !write.SessionComponent.MatchString(session) {
		return badRequest("session is not a session id (%s)", write.SessionComponent.String())
	}
	snap, err := s.arcSnapshot()
	if err != nil {
		return err
	}
	rep := report.Memberships(session, rq.visible, snap)
	body, err := rep.JSON()
	if err != nil {
		return err
	}
	rq.audit(200, rep.Status)
	rq.respond(200, body, "application/json", map[string]string{
		"X-Store-Status": rep.Status,
		"X-Store-Exit":   strconv.Itoa(rep.Exit()),
	})
	return nil
}
