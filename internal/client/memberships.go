package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/store"
	"github.com/ZacxDev/cairn/internal/write"
)

// ArcMemberships is `cairn arc-memberships --session <id> [--scope S | --repo P] [--json]`: the pod's
// `GET memberships?session=<id>` — which registered arcs list one session as a member.
//
// 🔴 THE SCOPE PICKS THE INSTANCE, NOT THE ARCS. A session id is global but each instance keeps its
// own arc journal, so `--scope`/`--repo` (or the working directory's repo) routes the request exactly
// as every other verb routes it (`podFor`), and the answer covers every arc visible to this
// credential ON THAT INSTANCE — not only arcs homed in that scope. A multi-instance host is not fanned
// out; ask once per instance. An unrouted scope refuses before the network (11).
//
// 🔴 THE EXIT CODES ARE THE ARC READS' (operator decision Q5), AND NONE IS NEW:
//
//	0   the pod answered: `member-of`, `no-membership` or `registrations-unconfigured` — the status
//	    (first line of text, `status` in JSON) says which. `no-membership` is "looked, and no arc
//	    visible to you lists it", never "could not look".
//	2   usage: no `--session`, an id that is not a session id, or the pod refused the request (400)
//	3   the pod did not answer one: unreachable, a 401/403, a 503 (journal unreadable), or a pod that
//	    predates the route (its no-route 404) — "nothing was read at all", never "none"
//	5   the pod answered 200 with something that is not a memberships answer to THIS question: not
//	    JSON, an unknown schema or status, a status the header contradicts, another session's id, or
//	    a status its own arc list contradicts (`member-of` with none, any other status with some)
//	11  the scope that picks the instance is unrouted
//
// The pod serves JSON; `--json` prints it (with `instance` added on a multi-instance host) and the
// default prints `report.MembershipsReport.RenderText` of the same document — one renderer.
func ArcMemberships(env Env, opts Options) (int, error) {
	if !write.SessionComponent.MatchString(opts.Session) {
		fmt.Fprintf(env.Stderr, "cairn: arc-memberships: --session %s is not a session id (%s). Nothing was sent.\n",
			store.PyRepr(opts.Session), write.SessionComponent.String())
		return ExitUsage, nil
	}
	scope := ResolveScope(opts.Scope, opts.Repo, env.Stderr)
	if scope == "" {
		return ExitUsage, nil
	}
	alias, label, cfg, err := podFor(scope)
	if err != nil {
		return 0, err
	}
	headers, body, err := FetchReport(cfg, "/api/v1/memberships?session="+url.QueryEscape(opts.Session), opts.Timeout)
	var refused *StoreUnreachable
	if errors.As(err, &refused) && refused.HTTPStatus == http.StatusBadRequest {
		fmt.Fprintf(env.Stderr, "cairn: arc-memberships: the pod refused the request — %s\n", refused.Reason)
		return ExitUsage, nil
	}
	if err != nil {
		return 0, err
	}
	var rep report.MembershipsReport
	known := map[string]bool{report.StatusMemberOf: true, report.StatusNoMembership: true,
		report.StatusRegistrationsUnconfigured: true}
	// 🔴 A 200 IS READ AS AN ANSWER ONLY IF IT IS AN ANSWER TO THIS QUESTION, AND SELF-CONSISTENT: the
	// session it names is the one asked about, and its status agrees with its own arc list. Anything
	// else (a cache or proxy serving another request's body, a pod bug) is 5, never a membership.
	jsonErr := json.Unmarshal(body, &rep)
	consistent := (rep.Status == report.StatusMemberOf) == (len(rep.Arcs) > 0) &&
		(rep.Status != report.StatusRegistrationsUnconfigured || len(rep.Arcs) == 0)
	if jsonErr != nil || !known[rep.Status] || rep.Status != headers.Get("X-Store-Status") ||
		rep.Schema != report.MembershipsSchema || rep.Session != opts.Session || !consistent {
		fmt.Fprintf(env.Stderr, "🔴 cairn: arc-memberships: %s answered 200 with something that is not a memberships "+
			"answer (X-Store-Status %s) — nothing was read\n", cfg.URL, store.PyRepr(headers.Get("X-Store-Status")))
		return ExitCorrupt, nil
	}
	if rep.Arcs == nil {
		rep.Arcs = []report.Membership{}
	}
	// `*`: the answer names arcs homed in any scope this credential can read on the instance.
	env.recordRead(alias, LedgerAllScopes)
	if opts.JSON {
		doc := struct {
			report.MembershipsReport
			Instance string `json:"instance,omitempty"`
		}{rep, label}
		if err := writeJSON(env.Stdout, doc); err != nil {
			return 0, err
		}
		return rep.Exit(), nil
	}
	if label != "" {
		fmt.Fprintf(env.Stdout, "cairn: instance=%s\n", label)
	}
	fmt.Fprint(env.Stdout, rep.RenderText())
	return rep.Exit(), nil
}

// arcMembershipsNotes is `arc-memberships --help`'s note: what the scope means here, and what each
// exit code says about the answer. It restates `ArcMemberships`' doc for the caller who reads only
// `--help`.
const arcMembershipsNotes = "--scope/--repo (default: the working directory's repo) picks the INSTANCE only; the answer lists every arc\n" +
	"visible to your credential on that instance whose members include --session. Exit: 0 the pod answered\n" +
	"(status member-of, no-membership, or registrations-unconfigured — read the status, not the code);\n" +
	"2 usage or the pod refused the request; 3 nothing was read (unreachable, 401/403, journal unreadable,\n" +
	"or a pod without the route) — never 'no membership'; 5 a 200 that is not a memberships answer;\n" +
	"11 the scope is unrouted."
