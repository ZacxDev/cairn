package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/ZacxDev/cairn/internal/identity"
	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/worker"
)

// THE L2 SQL ROUTE'S WIRING (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`): `cairn log query`.
//
// 🔴 ISOLATION (operator decision on #328): `$CAIRN_UI_LOG_QUERY_DSN` (or `-log-query-dsn`; prefer the
// environment — a flag value is in argv) is a connection string for the DEDICATED query role on a
// READ-ONLY PHYSICAL STANDBY of the main database. A statement's memory is bounded by nothing in this
// code, so the standby is what an out-of-memory kill takes down — never the database sign-in rests on.
// Two consequences, both enforced here:
//   - this surface NEVER PROVISIONS at startup (a standby refuses every write). Provisioning is a ONE-SHOT
//     OPERATOR MODE, `-provision-log-query-role`, run against the PRIMARY with `-db-dsn` as an admin
//     (superuser) connection; the role, views and grants then reach the standby by replication. The
//     surface only VERIFIES the role (`pgstore.VerifyLogQueryRole`, which writes nothing) — when the gate
//     opens and every [logQueryRecheckEvery] while it serves;
//   - a query connection that reaches the SAME server as `-db-dsn` (`pgstore.ServerIdentity`: the same
//     `system_identifier` AND recovery state) leaves the verb unavailable, unless
//     `-log-query-allow-shared-primary` says the operator accepts the shared blast radius — checked on the
//     same schedule as the role, so a failover that promotes the standby closes the gate at the next check.
//     So "isolated" is checked, not a convention.
//
// 🔴 SINGLE-USER ONLY, AS A REFUSAL TO START, NOT A SILENT OFF: the DSN set on an instance whose search
// routes are not on (no `-transcript-single-user`, no database, no transcript store) refuses. Operator
// decision Q2: shared instances never get SQL in v1. The owner is `-worker-owner`, the instance's SOLE
// capture owner; the views were provisioned for one owner, and a mismatch refuses (the views are the
// authority — the per-request owner check is the second guard).
//
// 🔴 TWO GATES KEEP THE ROUTE ABSENT OFF A SINGLE-USER INSTANCE, AND RE-OPENING Q2 MEANS CHANGING BOTH:
// `logQuerySetup` below (`db == nil || !reads.LogEnabled()` → no gate is built) and
// `clientapi.Handler.gated` → `transcript.Store.QueryEnabled` (`internal/clientapi/clientapi.go`), which
// keeps the route unregistered. Either alone keeps it absent today, since both go through `SingleUser`.
// And single-user is a FLAG: the precondition the EXPLAIN pre-flight rests on — every indexed session is
// the provisioned owner's — is ENFORCED on the data by [logQueryCheck], not assumed.

const (
	flagLogQueryDSN = "log-query-dsn"
	// flagProvisionLogQuery is the one-shot operator mode; flagLogQueryMainRole, REQUIRED with it, names the
	// role `cairn-ui` runs as (no default — `pgstore.LogQueryProvisioning.MainRole` says why).
	flagProvisionLogQuery = "provision-log-query-role"
	flagLogQueryMainRole  = "log-query-main-role"
	// flagLogQueryAllowShared accepts a query connection that reaches the main database's own server.
	flagLogQueryAllowShared = "log-query-allow-shared-primary"
	// EnvUILogQueryDSN is the query role's connection string. Read RAW (`rawEnvNames`) for the blank
	// policy `CAIRN_UI_DB_DSN` has, and for its reason.
	EnvUILogQueryDSN = "CAIRN_UI_LOG_QUERY_DSN"
)

// logQueryDSNDefault is `-log-query-dsn`'s default: the variable, or a refusal when it is set to a value
// that reduces to nothing (read as unset, the route would silently not exist).
func logQueryDSNDefault(get func(string) string) (string, error) {
	raw := get(EnvUILogQueryDSN)
	if raw == "" {
		return "", nil
	}
	if identity.ValueReducesToNothing(raw) {
		return "", fmt.Errorf("%s is set to a value that reduces to nothing, so this surface would read it as "+
			"UNSET and serve no SQL route while the line you wrote said otherwise. Refusing to start; give it the "+
			"query role's connection string or delete the line", EnvUILogQueryDSN)
	}
	return raw, nil
}

// provisionLogQuery is the operator mode: provision the role named by `queryDSN` (its credentials only —
// that connection is never opened here, it may be the standby) through `adminDSN`, on the PRIMARY, for
// `owner`, and say what was done. The connection strings are never echoed.
func provisionLogQuery(ctx context.Context, out io.Writer, adminDSN, queryDSN, ownerFlag, mainRole string) error {
	switch {
	case adminDSN == "":
		return fmt.Errorf("-%s needs -db-dsn ($%s): an admin (superuser) connection to the PRIMARY", flagProvisionLogQuery, EnvUIDatabase)
	case queryDSN == "":
		return fmt.Errorf("-%s needs $%s (or -%s): the query role's connection string, whose user and password the "+
			"role is created with", flagProvisionLogQuery, EnvUILogQueryDSN, flagLogQueryDSN)
	case ownerFlag == "":
		return fmt.Errorf("-%s needs -%s: the one owner whose sessions the views serve", flagProvisionLogQuery, flagWorkerOwner)
	case mainRole == "":
		// 🔴 REQUIRED, NOT DEFAULTED: see `pgstore.LogQueryProvisioning.MainRole` for the measured outage
		// the default (the admin's own user) caused.
		return fmt.Errorf("-%s needs -%s: the role cairn-ui RUNS AS (the user in its own -db-dsn), which is granted "+
			"back every function this mode revokes from PUBLIC. It has no default: the admin connection's user is a "+
			"superuser that never needed them, and a non-superuser cairn-ui left without them cannot take its "+
			"migration lock and refuses to start", flagProvisionLogQuery, flagLogQueryMainRole)
	}
	owner, err := worker.ParseOwner(ownerFlag)
	if err != nil {
		return fmt.Errorf("-%s: %v", flagWorkerOwner, err)
	}
	role, password, err := pgstore.LogQueryDSNCredentials(queryDSN)
	if err != nil {
		if errors.Is(err, pgstore.ErrLogQueryCredentials) {
			return fmt.Errorf("$%s names no user or no password; the role is created with both", EnvUILogQueryDSN)
		}
		return fmt.Errorf("$%s: %v", EnvUILogQueryDSN, err)
	}
	// NOT `pgstore.Open`, which migrates — as the superuser. See `pgstore.OpenForProvisioning`.
	db, err := pgstore.OpenForProvisioning(ctx, adminDSN)
	if err != nil {
		return fmt.Errorf("the admin connection (-db-dsn): %v", err)
	}
	defer db.Close()
	if err := pgstore.ProvisionLogQueryRole(ctx, db, pgstore.LogQueryProvisioning{Role: role, Password: password,
		Owner: owner.String(), MainRole: mainRole}); err != nil {
		return err
	}
	fmt.Fprintf(out, "cairn-ui: provisioned the query role %q and its two views for owner %s on the primary; a physical "+
		"standby receives them by replication. Start cairn-ui with $%s pointing at the standby\n", role, owner, EnvUILogQueryDSN)
	return nil
}

// isolationRefusal is the isolation check: a query connection on the SAME server as the main one refuses,
// unless the operator accepted that with `-log-query-allow-shared-primary`.
func isolationRefusal(main, query pgstore.ServerIdentity, allowShared bool) error {
	if !main.Same(query) || allowShared {
		return nil
	}
	return fmt.Errorf("$%s reaches the SAME server as -db-dsn (system_identifier %s, in recovery %v): a statement's memory "+
		"is bounded by nothing, so the SQL route must run on an ISOLATED server — a read-only physical standby. Point it at "+
		"the standby, or pass -%s to accept sharing the main database's blast radius", EnvUILogQueryDSN, query.SystemID,
		query.InRecovery, flagLogQueryAllowShared)
}

// The re-verification backoff: the first retry after [logQueryRetryInitial], doubling to [logQueryRetryCap].
// Variables so the re-exec'd test child can shorten them (`main_test.go`'s TestMain).
var (
	logQueryRetryInitial = 30 * time.Second
	logQueryRetryCap     = 5 * time.Minute
)

// logQueryRecheckEvery is how often a SERVING gate re-runs the role check and the isolation check.
//
// 🔴 WHY WHILE SERVING, NOT ONLY WHEN THE GATE OPENS (#328 audit round 1): a GRANT made after the route
// came up, or a failover that promotes the standby (the query connection then reaches a primary — the
// main database's own server, behind a moved address), was otherwise not noticed until a connection
// failed. Every minute bounds how long either lasts. It is CHEAP: one connection for the role's clauses
// (`pgstore.LogQuerier.Verify`), one for its server identity, and the main pool's identity read. A
// variable so the re-exec'd test child can shorten it.
var logQueryRecheckEvery = 60 * time.Second

// logQueryLabelTimeout bounds the AVAILABLE line's server read (`queryWhere`), like every other read the
// loop makes: without it a connect that hangs between open and the label stalled the loop until TCP gave
// up (#328 audit round 2). A variable so the plain tier can shorten it.
var logQueryLabelTimeout = dbConnectTimeout

// logQueryConn is what the gate serves through: a verified `*pgstore.LogQuerier` in production, a fake in
// the plain tier (so the gate's loop is tested without a server).
type logQueryConn interface {
	Query(ctx context.Context, stmt string, maxRows, maxBytes int) (transcript.QueryAnswer, error)
	Identity(ctx context.Context) (pgstore.ServerIdentity, error)
	Close() error
}

// logQueryGate is the SQL route's querier as `main` wires it: the route EXISTS whenever the instance is
// single-user with a DSN, and whether it can SERVE is this gate's state, decided in the background.
//
// 🔴 ANY SQL-VERB FAILURE DISABLES ONLY THE SQL VERB, NEVER `cairn-ui` (operator decision on #328). A
// standby that is down, a role that has not replicated yet, a role that does not verify, and a query
// connection on the main database's own server each leave the gate UNAVAILABLE: the route answers 503
// `{"error":"sql-unavailable","reason":…}`, one loud line is logged at each change of state, and the gate
// re-verifies on a backoff (30 s doubling to 5 min) so the verb comes up by itself. While it SERVES it
// re-runs both checks every [logQueryRecheckEvery] and closes on the first failure. Only a DSN that can
// never become valid (it does not parse) refuses to start. ⚠ No metrics surface exists in `cairn-ui`, so
// the state is in the log only.
type logQueryGate struct {
	owner string
	// open connects, verifies the role and checks isolation, answering a querier or why not.
	open func(context.Context) (logQueryConn, error)
	// check re-runs the role check and the isolation check on a serving querier.
	check func(context.Context, logQueryConn) error
	// after is `time.After`; the plain tier injects a clock it controls.
	after func(time.Duration) <-chan time.Time
	log   func(string)

	mu     sync.Mutex
	q      logQueryConn
	reason string
	// failed wakes the loop when a serving querier's connection fails.
	failed chan struct{}
}

var _ transcript.Querier = (*logQueryGate)(nil)

func newLogQueryGate(owner string, open func(context.Context) (logQueryConn, error),
	check func(context.Context, logQueryConn) error, log func(string)) *logQueryGate {
	return &logQueryGate{owner: owner, open: open, check: check, after: time.After, log: log,
		reason: "the query role has not been verified yet", failed: make(chan struct{}, 1)}
}

// Owner is the instance's owner — known from configuration whether or not the gate is serving, so a
// caller who is not the owner gets the one miss and never learns the route's state.
func (g *logQueryGate) Owner() string { return g.owner }

// Query runs through the verified querier, or answers [transcript.QueryUnavailable]. A failure that is
// not the statement's own refusal (the connection, the server) makes the gate unavailable and wakes the
// loop to re-verify.
func (g *logQueryGate) Query(ctx context.Context, stmt string, maxRows, maxBytes int) (transcript.QueryAnswer, error) {
	g.mu.Lock()
	q, reason := g.q, g.reason
	g.mu.Unlock()
	if q == nil {
		return transcript.QueryAnswer{}, &transcript.QueryUnavailable{Reason: reason}
	}
	ans, err := q.Query(ctx, stmt, maxRows, maxBytes)
	var refused *transcript.QueryRefusal
	if err != nil && !errors.As(err, &refused) && ctx.Err() == nil {
		// 🔴 ONLY IF `q` IS STILL THE SERVING QUERIER: a periodic re-check may have closed it while this
		// statement ran, and its failure ("sql: database is closed") must neither overwrite the re-check's
		// reason nor leave a stale wake that makes the next querier reconnect for nothing.
		if g.fail(q, "the query connection failed: "+err.Error()) {
			select {
			case g.failed <- struct{}{}:
			default:
			}
		}
		return transcript.QueryAnswer{}, &transcript.QueryUnavailable{Reason: g.state()}
	}
	return ans, err
}

func (g *logQueryGate) state() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reason
}

// set moves the gate to serving `q` (non-nil) or to unavailable for `reason`, logging the change once.
func (g *logQueryGate) set(q logQueryConn, reason string) {
	g.mu.Lock()
	old, oldReason := g.q, g.reason
	g.q, g.reason = q, reason
	g.mu.Unlock()
	g.changed(old, oldReason, q, reason)
}

// fail makes the gate unavailable for `reason` ONLY while `expect` is still the serving querier — a
// compare-and-set, so a query that outlived its querier cannot speak for its successor (or for the
// re-check that closed it). It answers whether it changed anything.
func (g *logQueryGate) fail(expect logQueryConn, reason string) bool {
	g.mu.Lock()
	if g.q != expect {
		g.mu.Unlock()
		return false
	}
	old, oldReason := g.q, g.reason
	g.q, g.reason = nil, reason
	g.mu.Unlock()
	g.changed(old, oldReason, nil, reason)
	return true
}

// changed closes a replaced querier and logs the transition, once.
func (g *logQueryGate) changed(old logQueryConn, oldReason string, q logQueryConn, reason string) {
	if old != nil && old != q {
		old.Close()
	}
	switch {
	case q != nil && old == nil:
		g.log("transcript SQL route AVAILABLE: the query role verified (" + reason + ")")
	case q == nil && (old != nil || reason != oldReason):
		g.log("🔴 transcript SQL route UNAVAILABLE — `log query` answers 503 until it verifies; cairn-ui is otherwise " +
			"unaffected. Reason: " + reason)
	}
}

// run verifies until it succeeds, then serves — re-checking every [logQueryRecheckEvery] — until a check
// or the connection fails, for the life of `ctx`.
func (g *logQueryGate) run(ctx context.Context) {
	wait := logQueryRetryInitial
	for {
		attempt, cancel := context.WithTimeout(ctx, dbConnectTimeout)
		q, err := g.open(attempt)
		cancel()
		if ctx.Err() != nil {
			if q != nil {
				q.Close()
			}
			return
		}
		if err == nil {
			label, cancel := context.WithTimeout(ctx, logQueryLabelTimeout)
			where := queryWhere(q, label)
			cancel()
			g.set(q, "served "+where)
			wait = logQueryRetryInitial
			if err = g.serve(ctx, q); ctx.Err() != nil {
				return
			}
			if err == nil {
				continue // the connection failed: `Query` already closed the gate; re-open at once
			}
		}
		g.set(nil, err.Error())
		select {
		case <-ctx.Done():
			return
		case <-g.after(wait):
		}
		wait = min(2*wait, logQueryRetryCap)
	}
}

// serve waits while `q` serves: nil when a query's connection failed (or `ctx` ended), or the error of
// the first periodic re-check that failed.
func (g *logQueryGate) serve(ctx context.Context, q logQueryConn) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-g.failed:
			return nil
		case <-g.after(logQueryRecheckEvery):
			attempt, cancel := context.WithTimeout(ctx, dbConnectTimeout)
			err := g.check(attempt, q)
			cancel()
			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("re-verification while serving failed: %w", err)
			}
		}
	}
}

// queryWhere is a short description of where a verified querier runs, for the AVAILABLE line.
func queryWhere(q logQueryConn, ctx context.Context) string {
	id, err := q.Identity(ctx)
	switch {
	case err != nil:
		return "on an unidentified server"
	case id.InRecovery:
		return "on a standby"
	}
	return "on a primary"
}

// logQueryCheck is the gate's `check`, and the second half of its `open`: the role verifies on the query
// connection for its owner (writing nothing — it may be a standby), that connection's server is not the
// main database's own unless `allowShared`, and the transcript index holds no other owner's session.
//
// 🔴 THE LAST CLAUSE IS THE SINGLE-OWNER PRECONDITION ENFORCED ON THE DATA (#337 audit round 2, finding
// A). The EXPLAIN pre-flight's refuse/admit decision reads whole-table statistics, so it leaks a bit per
// statement about every row in `transcript_units`. `-transcript-single-user` is a FLAG: after a
// `-worker-owner` change, or a Backfill of an earlier owner's archive, the table holds another owner's
// sessions while the instance is still single-user. So while it does, the route is DISABLED — the gate
// stays unavailable (503 naming [pgstore.ErrOtherOwnersIndexed]) — and since this runs on every open and
// every periodic re-check, the route comes back by itself once those sessions are gone.
func logQueryCheck(db *pgstore.DB, allowShared bool) func(context.Context, logQueryConn) error {
	return func(ctx context.Context, c logQueryConn) error {
		q, ok := c.(*pgstore.LogQuerier)
		if !ok {
			return fmt.Errorf("the query connection is a %T, not a verified querier", c)
		}
		if err := q.Verify(ctx); err != nil {
			return provisionHint(err)
		}
		mainID, err := pgstore.IdentityOf(ctx, db.SQL())
		if err != nil {
			return err
		}
		queryID, err := q.Identity(ctx)
		if err != nil {
			return err
		}
		if err := isolationRefusal(mainID, queryID, allowShared); err != nil {
			return err
		}
		if err := pgstore.RefuseOtherTranscriptOwners(ctx, db.SQL(), q.Owner()); err != nil {
			if errors.Is(err, pgstore.ErrOtherOwnersIndexed) {
				return fmt.Errorf("DISABLED: %w (provisioned for %s); the EXPLAIN pre-flight would expose their "+
					"table statistics, so the route serves again only once those sessions are gone", err, q.Owner())
			}
			return err
		}
		return nil
	}
}

// provisionHint is a role-check failure with the mode that repairs it.
func provisionHint(err error) error {
	return fmt.Errorf("%v (provision it on the primary with -%s)", err, flagProvisionLogQuery)
}

// logQueryOpener is the gate's `open`: connect and verify the role on `dsn` for `owner`, then the
// isolation check — through `check`, so opening and re-checking are ONE predicate.
func logQueryOpener(dsn string, owner worker.Owner, check func(context.Context, logQueryConn) error) func(context.Context) (logQueryConn, error) {
	return func(ctx context.Context) (logQueryConn, error) {
		q, err := pgstore.OpenLogQuery(ctx, dsn, owner.String())
		if err != nil {
			return nil, provisionHint(err)
		}
		if err := check(ctx, q); err != nil {
			q.Close()
			return nil, err
		}
		return q, nil
	}
}

// logQuerySetup decides what a configured DSN becomes: a refusal to start ONLY for a DSN that can never
// be valid (it does not parse); nothing (the route absent, logged) on an instance without search — Q2's
// multi-user case among them; otherwise a gate the caller runs. (nil, "", nil) without a DSN.
func logQuerySetup(dsn string, db *pgstore.DB, reads *transcript.Store, owner worker.Owner, allowShared bool,
	log func(string)) (*logQueryGate, string, error) {
	if dsn == "" {
		return nil, "", nil
	}
	if _, _, err := pgstore.LogQueryDSNCredentials(dsn); err != nil && !errors.Is(err, pgstore.ErrLogQueryCredentials) {
		return nil, "", fmt.Errorf("$%s does not parse (%v), and no retry can make it valid", EnvUILogQueryDSN, err)
	}
	if db == nil || !reads.LogEnabled() {
		log("🔴 transcript SQL route DISABLED: $" + EnvUILogQueryDSN + " is set but this instance does not serve " +
			"transcript search (it needs -" + flagSingleUser + " with a worker listener and a database). Shared " +
			"(multi-user) instances never get the SQL route (operator decision Q2); the route is absent")
		return nil, ", transcript SQL route ABSENT (not a single-user search instance)", nil
	}
	check := logQueryCheck(db, allowShared)
	gate := newLogQueryGate(owner.String(), logQueryOpener(dsn, owner, check), check, log)
	return gate, ", transcript SQL route configured (verifying the query role in the background; 503 until it does)", nil
}
