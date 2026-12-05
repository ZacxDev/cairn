package clientapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/clientapi"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcript/transcripttest"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// The L2 SQL route (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`) on the client listener: its GATE
// and its wire. What the statement can reach is the Postgres tier's (`internal/pgstore`'s escape
// battery); here a stub stands in for the query role.

// stubQuerier answers a fixed two-column row, or refuses, and records what it was asked.
type stubQuerier struct {
	owner           string
	refuse          *transcript.QueryRefusal
	unavailable     *transcript.QueryUnavailable
	gotSQL          string
	gotRows, gotCap int
	truncated       string
}

func (q *stubQuerier) Owner() string { return q.owner }
func (q *stubQuerier) Query(_ context.Context, stmt string, maxRows, maxBytes int) (transcript.QueryAnswer, error) {
	q.gotSQL, q.gotRows, q.gotCap = stmt, maxRows, maxBytes
	if q.refuse != nil {
		return transcript.QueryAnswer{}, q.refuse
	}
	if q.unavailable != nil {
		return transcript.QueryAnswer{}, q.unavailable
	}
	return transcript.QueryAnswer{
		Columns:     []transcriptwire.LogQueryColumn{{Name: "tool_name", Type: "text"}, {Name: "n", Type: "int8"}},
		Rows:        [][]transcriptwire.RawJSON{{transcriptwire.RawJSON(`"Bash"`), transcriptwire.RawJSON(`3`)}},
		TruncatedBy: q.truncated,
	}, nil
}

const queryPath = transcriptwire.LogPathPrefix + transcriptwire.RouteLogQuery

// TestTheQueryRouteIsAbsentUnlessTheStoreHasAQueryRole — THE GATE (operator decision Q2: shared
// instances never get SQL in v1). With no transcript store, a MULTI-USER store that has an index AND a
// query role, a single-user store with an index and NO query role, and a single-user store with a query
// role and NO index, the route answers exactly what a path that is no route answers — for GET and POST,
// with and without a credential. Only a single-user store with an index and a query role serves it.
//
// Mutants, each RED here (measured): the route's own gate removed from `Handler.gated` (the single-user
// store with no query role then answers the store's JSON miss, not the no-route 404); and
// `Store.QueryEnabled` without the single-user clause (the MULTI-USER row then serves the route).
func TestTheQueryRouteIsAbsentUnlessTheStoreHasAQueryRole(t *testing.T) {
	a := transcripttest.Open(t)
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-capi-sql", Owner: "user:" + string(uWriter)}, "main",
		[]string{`{"type":"user","message":{"role":"user","content":"a synthetic line"}}`})
	ix := stubIndex{root: "s-capi-sql"}
	q := &stubQuerier{owner: "user:" + string(uWriter)}
	base := transcript.NewStore(a, t.TempDir())
	single := transcript.Policy{SingleUser: true}
	noRoute := newRig(t, nil).do(http.MethodGet, "/client/v1/no-such-route", "", peerA, nil)
	if noRoute.status != http.StatusNotFound {
		t.Fatalf("INSTRUMENT CONTROL: a path that is no route answered %+v", noRoute)
	}
	for name, st := range map[string]*transcript.Store{
		"no transcript store":            nil,
		"multi-user, index and querier":  base.WithIndex(ix).WithQuerier(q),
		"single-user, index, no querier": base.WithPolicy(single).WithIndex(ix),
		"single-user, querier, no index": base.WithPolicy(single).WithQuerier(q),
	} {
		r := newRigWith(t, nil, st)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, hdr := range []map[string]string{nil, bearer(tokA)} {
				if got := r.do(method, queryPath+"?sql=SELECT+1", "", peerA, hdr); got != noRoute {
					t.Errorf("%s: %s (credential %v) answered %+v, want the no-route %+v", name, method, hdr != nil, got, noRoute)
				}
			}
		}
		for _, row := range r.h.ServedRoutes() {
			if strings.HasSuffix(row, " "+queryPath) {
				t.Errorf("%s: ServedRoutes announces %q", name, row)
			}
		}
	}
	if q.gotSQL != "" {
		t.Errorf("a gated route reached the querier with %q", q.gotSQL)
	}
	r := newRigWith(t, nil, base.WithPolicy(single).WithIndex(ix).WithQuerier(q))
	if n := len(r.h.ServedRoutes()); n != len(clientapi.ClientRoutes()) {
		t.Errorf("with every gate open ServedRoutes counts %d of %d", n, len(clientapi.ClientRoutes()))
	}
	if got := r.do(http.MethodGet, queryPath+"?sql=SELECT+1", "", peerA, nil); got.status != http.StatusUnauthorized || got.body != clientapi.UnauthorizedBody {
		t.Errorf("without a credential: %+v", got)
	}
	if got := r.do(http.MethodPost, queryPath+"?sql=SELECT+1", "", peerA, bearer(tokA)); got.status != http.StatusMethodNotAllowed {
		t.Errorf("POST: %+v, want 405", got)
	}
	got := r.do(http.MethodGet, queryPath+"?sql=SELECT+tool_name%2C+count(*)+FROM+log_units+GROUP+BY+1&limit=7", "", peerA, bearer(tokA))
	if want := `{"schema":1,"columns":[{"name":"tool_name","type":"text"},{"name":"n","type":"int8"}],"rows":[["Bash",3]]}` + "\n"; got.status != http.StatusOK || got.body != want {
		t.Errorf("POSITIVE CONTROL: the owner's narrowed credential answered %d %q, want 200 %q", got.status, got.body, want)
	}
	if q.gotSQL != "SELECT tool_name, count(*) FROM log_units GROUP BY 1" || q.gotRows != 7 || q.gotCap != transcript.MaxQueryAnswerBytes {
		t.Errorf("the querier was asked %q rows=%d bytes=%d", q.gotSQL, q.gotRows, q.gotCap)
	}
}

// TestTheQueryRouteRefusesNamesItsCapsAndHasOneMiss — the route's own answers: a missing statement, a
// row cap out of range and an over-long statement are 400s naming the parameter; a statement the
// database refused is a 400 carrying its SQLSTATE; a truncated answer says by which cap; and a caller
// that is not the owner the role is bound to gets the ONE miss, byte for byte, before the querier runs.
func TestTheQueryRouteRefusesNamesItsCapsAndHasOneMiss(t *testing.T) {
	a := transcripttest.Open(t)
	ix := stubIndex{root: "s-capi-sql"}
	single := transcript.Policy{SingleUser: true}
	q := &stubQuerier{owner: "user:" + string(uWriter)}
	r := newRigWith(t, nil, transcript.NewStore(a, t.TempDir()).WithPolicy(single).WithIndex(ix).WithQuerier(q))
	for target, want := range map[string]string{
		queryPath:                              `"detail":"sql: is required"`,
		queryPath + "?sql=+++":                 `"detail":"sql: is required"`,
		queryPath + "?sql=SELECT+1&limit=0":    `"detail":"limit: must be an integer from 1 to 1000"`,
		queryPath + "?sql=SELECT+1&limit=1001": `"detail":"limit: must be an integer from 1 to 1000"`,
		queryPath + "?sql=" + strings.Repeat("x", transcript.MaxSQLBytes+1): `"detail":"sql: is longer than 8192 bytes"`,
	} {
		if got := r.do(http.MethodGet, target, "", peerA, bearer(tokA)); got.status != http.StatusBadRequest || !strings.Contains(got.body, want) {
			t.Errorf("%.60s: %+v, want a 400 with %s", target, got, want)
		}
	}
	q.refuse = &transcript.QueryRefusal{Code: "42501", Message: "permission denied for table sessions"}
	if got := r.do(http.MethodGet, queryPath+"?sql=SELECT+1", "", peerA, bearer(tokA)); got.status != http.StatusBadRequest ||
		got.body != `{"detail":"sql: 42501: permission denied for table sessions","error":"bad-request"}`+"\n" {
		t.Errorf("a refused statement: %+v", got)
	}
	// The EXPLAIN pre-flight's refusal: the same 400, its KIND as the body's `error`, no SQLSTATE.
	q.refuse = &transcript.QueryRefusal{Message: "a synthetic remedy", Kind: transcriptwire.ErrorQueryTooBroad}
	if got := r.do(http.MethodGet, queryPath+"?sql=SELECT+1", "", peerA, bearer(tokA)); got.status != http.StatusBadRequest ||
		got.body != `{"detail":"sql: a synthetic remedy","error":"query-too-broad"}`+"\n" {
		t.Errorf("a statement refused before it ran: %+v", got)
	}
	q.refuse, q.truncated = nil, transcriptwire.TruncatedByBytes
	if got := r.do(http.MethodGet, queryPath+"?sql=SELECT+1", "", peerA, bearer(tokA)); got.status != http.StatusOK ||
		!strings.Contains(got.body, `"truncated":{"by":"bytes","row_cap":100,"byte_cap":1048576,"returned":1}`) {
		t.Errorf("a truncated answer: %+v", got)
	}
	q.truncated, q.refuse = "", nil
	q.unavailable = &transcript.QueryUnavailable{Reason: "the standby is down"}
	if got := r.do(http.MethodGet, queryPath+"?sql=SELECT+1", "", peerA, bearer(tokA)); got.status != http.StatusServiceUnavailable ||
		got.body != `{"error":"sql-unavailable","reason":"the standby is down"}`+"\n" {
		t.Errorf("an unavailable querier: %+v, want the 503 with its reason", got)
	}
	q.unavailable = nil
	q.owner, q.gotSQL = "user:usr_capi_somebody_else", ""
	miss := answer{http.StatusNotFound, clientapi.NotFoundBody, "application/json"}
	if got := r.do(http.MethodGet, queryPath+"?sql=SELECT+1", "", peerA, bearer(tokA)); got != miss || q.gotSQL != "" {
		t.Errorf("a caller who is not the bound owner: %+v (querier asked %q), want %+v before the querier runs", got, q.gotSQL, miss)
	}
}
