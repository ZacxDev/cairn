package transcript

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// 🔴 THE L2 SQL ROUTE — `cairn log query` (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`, §3.3):
// ONE read-only SELECT over two views, `log_sessions` and `log_units`, run by `internal/pgstore` on a
// SEPARATE connection that logs in as a dedicated SELECT-only role. This file is the gate, the
// parameters and the answer's shape; the guarantees about what the statement can reach are the role's
// and the views', and they are stated (and measured, by the escape battery) in `internal/pgstore`.
//
// 🔴 WHY THE VIEWS, NOT A PER-HIT RE-CHECK, ARE THE VISIBILITY GUARD HERE. `log search` and `log list`
// re-check every session a hit names through [Store.View] — but an SQL answer need not name a session
// at all (`SELECT count(*) …`, `GROUP BY tool_name`), so there is nothing to re-check, and §3.3 rule 3
// ("aggregates only over re-checked sessions") cannot be kept by filtering output. The views therefore
// filter INPUT: they admit only rows of sessions whose uploader is the ONE owner the query role is bound
// to, and that binding is keyed on the database's `current_user`, which the role cannot change (it is
// a member of no role, `set_config` is revoked from it, and `SET ROLE`/`SET SESSION AUTHORIZATION`
// need a membership or a superuser session it does not have). The request is admitted only when the
// caller IS that owner ([Store.AnswerQuery]'s owner check).
//
// 🔴 WHY THAT IS SEARCH'S GUARANTEE ON A SINGLE-USER INSTANCE — and only there. Search returns a unit
// iff its session's uploader is the caller's `(Kind, ID)` (the prefilter) AND [Store.View] admits the
// session. Under [Policy.SingleUser], View admits ANY credential of the uploader ([Policy.readsOwn]),
// narrowed or verb-narrowed alike, for every session the archive still holds; so for the bound owner
// the prefilter and the verdict coincide, and the view's owner filter IS the verdict — with ONE
// difference, stated: View also asks the ARCHIVE whether the session still exists, and the view asks
// only the index. The index rows of a session are deleted inside the archive's one deletion cascade
// (§3.1), before its directory is removed, and a failed index delete fails the deletion; so the gap is
// a session whose deletion is in flight, not one that is gone.
//
// 🔴 WHAT WOULD BREAK ON A MULTI-USER INSTANCE, which is why the route is gated to single-user:
//   - the owner arm there is the UN-narrowed uploader only ([Viewer.owns]); a narrowed agent
//     credential of the owner would get every owner-only session (an empty `V`, or one holding `*`)
//     from an owner-filtered view — exactly what its narrowing withheld;
//   - the SCOPE arm (another principal reading a session whose every written/read scope it can read)
//     has no expression over these views, and its stored half lags the live trailer walk
//     ([Store.View]'s `WrittenScopes`), which can only make a session visible to FEWER readers — a
//     view cannot run that walk, and there is no per-hit re-check to run it after;
//   - one database role is bound to one owner, so serving several principals needs either a role per
//     principal or a per-request setting — and a per-request setting is what `set_config` widens;
//   - catalog statistics (`pg_class.reltuples`, sizes) are readable by every role and describe the
//     WHOLE table: harmless when one owner holds every row, an aggregate side channel when not.

// The query route's bounds.
const (
	// DefaultQueryRows and MaxQueryRows bound an answer's rows (`limit`).
	DefaultQueryRows = transcriptwire.LogQueryDefaultRows
	MaxQueryRows     = transcriptwire.LogQueryMaxRows
	// MaxQueryAnswerBytes bounds an answer's rows, as Postgres renders them in JSON. The cap is applied by the
	// statement itself, so the listener never receives more than it.
	MaxQueryAnswerBytes = 1 << 20
	// MaxSQLBytes bounds the statement text.
	MaxSQLBytes = 8 << 10
	// queryTimeout bounds one answer's work in this process; the statement's own timeout is
	// `internal/pgstore`'s, and shorter.
	queryTimeout = 15 * time.Second
)

// Querier runs ONE statement as the dedicated query role (`pgstore.LogQuerier`).
type Querier interface {
	// Owner is the uploader key (`<kind>:<id>`) the role's views are bound to.
	Owner() string
	// Query runs `sql` and answers at most `maxRows` rows and `maxBytes` bytes of row JSON. A
	// statement the database or the executor refused is a [*QueryRefusal]; a querier that cannot run
	// anything right now answers [*QueryUnavailable].
	Query(ctx context.Context, sql string, maxRows, maxBytes int) (QueryAnswer, error)
}

// QueryAnswer is one statement's answer.
type QueryAnswer struct {
	Columns []transcriptwire.LogQueryColumn
	Rows    [][]transcriptwire.RawJSON
	// TruncatedBy is [transcriptwire.TruncatedByRows] or [transcriptwire.TruncatedByBytes] when the
	// statement produced more than was returned, else "".
	TruncatedBy string
}

// QueryRefusal is a statement the database or the executor refused: a 400 carrying the SQLSTATE and
// the message, never a 500. The message is about the CALLER'S statement over rows it may read (the
// views are security barriers, so no expression of the caller's is evaluated on a row it cannot see).
//
// Kind, when set, is the 400 body's `error` in place of `bad-request` — [transcriptwire.ErrorQueryTooBroad]
// for the EXPLAIN pre-flight's refusal, which never ran the statement and carries no SQLSTATE.
type QueryRefusal struct {
	Code    string
	Message string
	Kind    string
}

func (e *QueryRefusal) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// QueryUnavailable is a querier that cannot run statements RIGHT NOW — its database is unreachable, its
// role does not verify, or its server is not isolated — answered as a 503 carrying the reason, never as a
// 500 and never as the route's absence: the route exists, the database behind it is down.
type QueryUnavailable struct {
	Reason string
}

func (e *QueryUnavailable) Error() string { return "the SQL route is unavailable: " + e.Reason }

// ErrorSQLUnavailable is the 503 body's `error`.
const ErrorSQLUnavailable = "sql-unavailable"

// WithQuerier is a copy of `s` that answers the SQL route through `q`. Nil stays nil.
func (s *Store) WithQuerier(q Querier) *Store {
	if s == nil {
		return nil
	}
	c := *s
	c.querier = q
	return &c
}

// QueryEnabled is THE GATE for the SQL route: [Store.LogEnabled] — an archive, an index and the
// SINGLE-USER policy — AND a query role. `internal/clientapi` asks it before dispatching, and
// [Store.AnswerQuery] asks it again.
//
// ⚠ ONE OF TWO: `cmd/cairn-ui`'s `logQuerySetup` builds no query role off a single-user instance either,
// and its `logQueryCheck` disables the route while the index holds another owner's session. Re-opening
// the single-user decision (operator decision Q2) means changing BOTH gates.
func (s *Store) QueryEnabled() bool {
	return s.LogEnabled() && s.querier != nil
}

// ParseQueryRequest reads the SQL route's parameters: the statement and the row cap.
func ParseQueryRequest(q url.Values) (string, int, error) {
	stmt := strings.TrimSpace(q.Get(transcriptwire.ParamSQL))
	if stmt == "" {
		return "", 0, &QueryError{transcriptwire.ParamSQL, "is required"}
	}
	if len(stmt) > MaxSQLBytes {
		return "", 0, &QueryError{transcriptwire.ParamSQL, fmt.Sprintf("is longer than %d bytes", MaxSQLBytes)}
	}
	rows := DefaultQueryRows
	if v := q.Get(transcriptwire.ParamLimit); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxQueryRows {
			return "", 0, &QueryError{transcriptwire.ParamLimit, fmt.Sprintf("must be an integer from 1 to %d", MaxQueryRows)}
		}
		rows = n
	}
	return stmt, rows, nil
}

// AnswerQuery serves the SQL route for `viewer`: the HTTP status and the body, and, for a 500, the error
// a listener logs.
//
// The order is [Store.AnswerLog]'s: the gate, the parameters (400 naming one), then the owner — and a
// caller who is not the owner the role is bound to gets [UnseenBody], the one miss, byte for byte.
func (s *Store) AnswerQuery(ctx context.Context, viewer Viewer, q url.Values) (int, []byte, error) {
	if !s.QueryEnabled() {
		return http.StatusNotFound, []byte(UnseenBody), nil
	}
	stmt, rows, err := ParseQueryRequest(q)
	if err != nil {
		return badRequest(err)
	}
	// 🔴 THE OWNER CHECK, the `(Kind, ID)` spelling the search prefilter selects by ([Viewer.uploaderKey]).
	// Under the single-user policy this is exactly the content owner arm ([Policy.readsOwn]).
	if viewer.uploaderKey() != s.querier.Owner() {
		return http.StatusNotFound, []byte(UnseenBody), nil
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	ans, err := s.querier.Query(ctx, stmt, rows, MaxQueryAnswerBytes)
	var refused *QueryRefusal
	var unavailable *QueryUnavailable
	switch {
	case errors.As(err, &unavailable):
		return http.StatusServiceUnavailable, append(marshal(map[string]string{"error": ErrorSQLUnavailable,
			"reason": unavailable.Reason}), '\n'), nil
	case errors.As(err, &refused):
		kind := "bad-request"
		if refused.Kind != "" {
			kind = refused.Kind
		}
		return http.StatusBadRequest, append(marshal(map[string]string{"error": kind,
			"detail": transcriptwire.ParamSQL + ": " + refused.Error()}), '\n'), nil
	case err != nil:
		return http.StatusInternalServerError, []byte(`{"error":"internal"}` + "\n"), err
	}
	body := transcriptwire.LogQueryBody{Schema: transcriptwire.LogQuerySchema, Columns: ans.Columns, Rows: ans.Rows}
	if body.Columns == nil {
		body.Columns = []transcriptwire.LogQueryColumn{}
	}
	if body.Rows == nil {
		body.Rows = [][]transcriptwire.RawJSON{}
	}
	if ans.TruncatedBy != "" {
		body.Truncated = &transcriptwire.LogQueryTruncation{By: ans.TruncatedBy, RowCap: rows, ByteCap: MaxQueryAnswerBytes,
			Returned: len(body.Rows)}
	}
	return http.StatusOK, append(marshal(body), '\n'), nil
}
