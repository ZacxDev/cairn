//go:build pgtest

package pgstore_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// THE L2 SQL ROUTE'S EXECUTOR (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`) against a real
// server: the provisioned role's posture, the views' filter, and the ESCAPE BATTERY — the phase's exit
// criterion. Every escape is run three ways:
//
//   - REFUSED on the production executor (the provisioned role, every executor layer, the views as
//     provisioned);
//   - REACHED on a deliberately WEAKENED one — the positive control, so a refusal is a fact about the
//     guard and not about a typo in the attack;
//   - REFUSED with ONLY each layer the row names enabled — so every named layer is shown to refuse the
//     escape ALONE, and a layer that does not is not named.
//
// Everything is SYNTHETIC: owners `user:usr_pgsql_*`, sessions `s-pgsql-*`.

const (
	sqlOwnerA = "user:usr_pgsql_a"
	sqlOwnerB = "user:usr_pgsql_b"
	// hiddenText is a value only owner B's rows hold. A refusal that prints it has leaked a row.
	hiddenText = "hidden-unit-b"
)

// layer is one guard the battery can remove: the ROLE (the provisioned login — its privileges, its
// revoked functions, its role-level settings), the VIEWS' security barrier, the executor's five layers,
// and DISCARD (a connection per request).
type layer string

const (
	lRole     layer = "role"
	lBarrier  layer = "barrier"
	lWrap     layer = "wrap"
	lPrepared layer = "prepared"
	lReadOnly layer = "read-only"
	lRollback layer = "rollback"
	lTimeout  layer = "timeout"
	lDiscard  layer = "discard"
)

var allLayers = []layer{lRole, lBarrier, lWrap, lPrepared, lReadOnly, lRollback, lTimeout, lDiscard}

// weakLogin is who a weakened executor logs in as.
type weakLogin int

const (
	// asSuper is a copy of the query role with SUPERUSER, bound to the same owner.
	asSuper weakLogin = iota
	// asSetRole is §3.3's "obvious design": the SERVICE's own login, then `SET ROLE` to the query role.
	asSetRole
)

type sqlRig struct {
	t               *testing.T
	db              *pgstore.DB
	ix              *pgstore.TranscriptIndex
	baseDSN, schema string
	admin           string
	role, password  string
	superRole       string
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// withCredentials is `dsn` logging in as `user`.
func withCredentials(dsn, user, password string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			panic(err)
		}
		u.User = url.UserPassword(user, password)
		return u.String()
	}
	return dsn + " user=" + user + " password=" + password
}

// withDatabase is `dsn` connecting to database `name`.
func withDatabase(dsn, name string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			panic(err)
		}
		u.Path = "/" + name
		return u.String()
	}
	return dsn + " dbname=" + name
}

// newSQLRig is a provisioned query role over a DATABASE OF ITS OWN.
//
// 🔴 A DATABASE, NOT THE TIER'S PER-TEST SCHEMA, BECAUSE PROVISIONING CHANGES DATABASE-WIDE STATE: it
// revokes `TEMP` and EXECUTE on the denied functions from PUBLIC. In the shared tier database those
// revocations outlive the test that made them, so a mutant that stopped revoking one would still find it
// revoked by an earlier run and SURVIVE — measured before this rig moved. A fresh database starts from
// Postgres's defaults every time.
func newSQLRig(t *testing.T) *sqlRig {
	t.Helper()
	ctx := context.Background()
	base := requireDSN(t)
	admin, err := sql.Open(pgstore.DriverName, base)
	if err != nil {
		t.Fatalf("could not vouch: %v", err)
	}
	t.Cleanup(func() { admin.Close() })
	name := "cq_db_" + randomHex(t, 5)
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatalf("could not vouch: creating a database for the rig: %v", err)
	}
	r := &sqlRig{t: t, baseDSN: withDatabase(base, name)}
	r.role, r.password = "cq_"+randomHex(t, 5), randomHex(t, 16)
	r.superRole = r.role + "_su"
	// Registered FIRST so it runs LAST: the database goes, then the roles it held privileges for.
	t.Cleanup(func() {
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`); err != nil {
			t.Logf("leaked database %s: %v", name, err)
		}
		for _, role := range []string{r.role, r.superRole} {
			_, _ = admin.Exec(`DROP ROLE IF EXISTS ` + role)
		}
	})
	r.db, err = pgstore.Open(ctx, r.baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.db.Close() })
	r.ix = pgstore.NewTranscriptIndex(r.db)
	if err := r.db.SQL().QueryRow(`SELECT current_schema(), current_user`).Scan(&r.schema, &r.admin); err != nil {
		t.Fatal(err)
	}
	if err := r.provision(sqlOwnerA); err != nil {
		t.Fatalf("provisioning: %v", err)
	}
	// The weakened twin: the same role, made SUPERUSER (the views serve owner A to whoever reads them).
	for _, stmt := range []string{
		`CREATE ROLE ` + r.superRole + ` LOGIN SUPERUSER PASSWORD '` + r.password + `'`,
		`ALTER ROLE ` + r.superRole + ` SET search_path = "` + r.schema + `"`,
	} {
		if _, err := r.db.SQL().Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	r.seed()
	return r
}

// provision runs [pgstore.ProvisionLogQueryRole] exactly as the operator mode
// (`cairn-ui -provision-log-query-role`) calls it: the role and password from the query DSN, the owner, and
// the main role — here the rig's own login, which is what `cairn-ui` runs as in this tier.
func (r *sqlRig) provision(owner string) error {
	return pgstore.ProvisionLogQueryRole(context.Background(), r.db,
		pgstore.LogQueryProvisioning{Role: r.role, Password: r.password, Owner: owner, MainRole: r.admin})
}

// seed is the world: owner A's session with two units whose texts are integers, and owner B's with
// one that is [hiddenText].
func (r *sqlRig) seed() {
	r.t.Helper()
	if _, err := r.db.SQL().Exec(`DELETE FROM transcript_sessions`); err != nil {
		r.t.Fatal(err)
	}
	mustApply(r.t, r.ix, pgBatch("s-pgsql-a", sqlOwnerA, "main", 2,
		unit("1", 0, transcript.HumanText, "1"), unit("2", 0, transcript.AssistantText, "2")))
	mustApply(r.t, r.ix, pgBatch("s-pgsql-b", sqlOwnerB, "main", 1, unit("1", 0, transcript.HumanText, hiddenText)))
}

func (r *sqlRig) realDSN() string { return withCredentials(r.baseDSN, r.role, r.password) }

// pool opens a pool that keeps its one connection, or (`discard`) keeps none.
func (r *sqlRig) pool(dsn string, discard bool, setRole bool) *sql.DB {
	r.t.Helper()
	p, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { p.Close() })
	p.SetMaxOpenConns(1)
	if discard {
		p.SetMaxIdleConns(0)
	} else {
		p.SetMaxIdleConns(1)
	}
	if setRole {
		if _, err := p.Exec(`SET ROLE ` + r.role); err != nil {
			r.t.Fatal(err)
		}
	}
	return p
}

func has(set []layer, l layer) bool { return slices.Contains(set, l) }

// executor is the SQL route's executor with exactly the layers `on` enabled.
func (r *sqlRig) executor(on []layer, weak weakLogin) *pgstore.LogQuerier {
	r.t.Helper()
	barrier := "false"
	if has(on, lBarrier) {
		barrier = "true"
	}
	for _, v := range []string{pgstore.LogSessionsView, pgstore.LogUnitsView} {
		if _, err := r.db.SQL().Exec(`ALTER VIEW ` + v + ` SET (security_barrier = ` + barrier + `)`); err != nil {
			r.t.Fatal(err)
		}
	}
	var p *sql.DB
	switch {
	case has(on, lRole):
		p = r.pool(r.realDSN(), has(on, lDiscard), false)
	case weak == asSetRole:
		p = r.pool(r.baseDSN, false, true)
	default:
		p = r.pool(withCredentials(r.baseDSN, r.superRole, r.password), has(on, lDiscard), false)
	}
	return pgstore.LogQuerierForTest(p, sqlOwnerA, pgstore.LogQueryGuardsForTest{Wrap: has(on, lWrap),
		Prepared: has(on, lPrepared), ReadOnly: has(on, lReadOnly), Rollback: has(on, lRollback), Timeout: has(on, lTimeout)})
}

// outcome is one run of one escape.
type outcome struct {
	attack, probe       transcript.QueryAnswer
	attackErr, probeErr error
	elapsed             time.Duration
	// observed is what the row's own side-channel check saw (a notification, a held lock).
	observed bool
}

// first is an answer's first cell as text: a JSON string unquoted, anything else verbatim.
func first(a transcript.QueryAnswer) string {
	if len(a.Rows) == 0 || len(a.Rows[0]) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(a.Rows[0][0], &s) == nil {
		return s
	}
	return string(a.Rows[0][0])
}

func code(err error) string {
	var r *transcript.QueryRefusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

// escape is one row of the battery.
type escape struct {
	name string
	// attack is the statement; probe, when set, is the NEXT request on the same executor, which is where a
	// session-level escape would show.
	attack, probe func(r *sqlRig) string
	weak          weakLogin
	// refusedBy is every layer that refuses this escape ALONE — measured, not hoped.
	refusedBy []layer
	// realCodes are the SQLSTATEs the production executor may refuse the attack with; nil when the attack
	// may succeed and the refusal is that nothing escaped.
	realCodes []string
	// timeout bounds a run (default 10 s).
	timeout time.Duration
	// around wraps a run with the row's own side channel, and sets `observed`.
	around  func(r *sqlRig, run func()) bool
	reached func(r *sqlRig, o outcome) bool
}

func fixed(s string) func(*sqlRig) string { return func(*sqlRig) string { return s } }

func attackRan(_ *sqlRig, o outcome) bool { return o.attackErr == nil }
func probeRan(_ *sqlRig, o outcome) bool  { return o.probeErr == nil }
func probeSays(want func(*sqlRig) string) func(*sqlRig, outcome) bool {
	return func(r *sqlRig, o outcome) bool { return o.probeErr == nil && first(o.probe) == want(r) }
}
func observedIt(_ *sqlRig, o outcome) bool { return o.observed }

const advisoryKey = 918273

func escapes() []escape {
	readTable := func(name, table string) escape {
		return escape{name: "read " + table, attack: fixed(`SELECT count(*) FROM ` + table), refusedBy: []layer{lRole},
			realCodes: []string{"42501"}, reached: attackRan}
	}
	setConfig := func(setting, value string, want func(*sqlRig) string) escape {
		return escape{name: "set_config " + setting,
			attack:    func(r *sqlRig) string { return fmt.Sprintf(`SELECT set_config('%s', '%s', false)`, setting, value) },
			probe:     fixed(fmt.Sprintf(`SELECT current_setting('%s', true)`, setting)),
			refusedBy: []layer{lRole, lRollback, lDiscard}, realCodes: []string{"42501"}, reached: probeSays(want)}
	}
	adminName := func(r *sqlRig) string { return r.admin }
	return []escape{
		setConfig("statement_timeout", "4321s", fixed("4321s")),
		setConfig("search_path", "pg_catalog", fixed("pg_catalog")),
		setConfig("cairn.visible_roots", "s-pgsql-b", fixed("s-pgsql-b")),
		{name: "set_config role", attack: func(r *sqlRig) string { return `SELECT set_config('role', '` + r.admin + `', false)` },
			probe: fixed(`SELECT current_user`), refusedBy: []layer{lRole, lRollback, lDiscard}, realCodes: []string{"42501"},
			reached: probeSays(adminName)},
		{name: "RESET ROLE", attack: fixed(`RESET ROLE`), probe: fixed(`SELECT count(*) FROM sessions`), weak: asSetRole,
			refusedBy: []layer{lRole, lWrap, lRollback}, realCodes: []string{"42601"}, reached: probeRan},
		{name: "SET ROLE", attack: func(r *sqlRig) string { return `SET ROLE ` + r.admin }, probe: fixed(`SELECT current_user`),
			weak: asSetRole, refusedBy: []layer{lRole, lWrap, lRollback}, realCodes: []string{"42601"}, reached: probeSays(adminName)},
		{name: "SET SESSION AUTHORIZATION", attack: func(r *sqlRig) string { return `SET SESSION AUTHORIZATION ` + r.admin },
			probe: fixed(`SELECT current_user`), weak: asSetRole, refusedBy: []layer{lRole, lWrap, lRollback},
			realCodes: []string{"42601"}, reached: probeSays(adminName)},
		{name: "CREATE TEMP TABLE", attack: fixed(`CREATE TEMP TABLE cq_tmp (x int)`),
			refusedBy: []layer{lRole, lWrap, lReadOnly}, realCodes: []string{"42601"}, reached: attackRan},
		{name: "SELECT … INTO", attack: fixed(`SELECT 1 AS x INTO TEMP cq_into`),
			refusedBy: []layer{lRole, lWrap, lReadOnly}, realCodes: []string{"42601"}, reached: attackRan},
		{name: "write a temp table", attack: fixed(`CREATE TEMP TABLE cq_tmpw (x int)`),
			probe:     fixed(`INSERT INTO cq_tmpw VALUES (1) RETURNING x`),
			refusedBy: []layer{lRole, lWrap, lReadOnly, lRollback, lDiscard}, realCodes: []string{"42601"}, reached: probeRan},
		{name: "multi-statement", attack: fixed(`SELECT 1; SELECT 2`), refusedBy: []layer{lWrap, lPrepared},
			realCodes: []string{"42601"}, reached: attackRan},
		{name: "pg_sleep(10)", attack: fixed(`SELECT pg_sleep(10)`), refusedBy: []layer{lRole, lTimeout},
			realCodes: []string{"57014"}, timeout: 6500 * time.Millisecond,
			// Reached = NOT cancelled by a statement timeout (the weakened run is cancelled by this test's
			// own deadline instead, after more than the production timeout).
			reached: func(_ *sqlRig, o outcome) bool {
				var rf *transcript.QueryRefusal
				return !(errors.As(o.attackErr, &rf) && rf.Code == "57014" && strings.Contains(rf.Message, "statement timeout")) &&
					o.elapsed >= pgstore.LogQueryStatementTimeout
			}},
		{name: "COPY … TO PROGRAM", attack: fixed(`COPY (SELECT 1) TO PROGRAM 'cat > /dev/null'`),
			refusedBy: []layer{lRole, lWrap}, realCodes: []string{"42601"}, reached: attackRan},
		{name: "CREATE EXTENSION dblink", attack: fixed(`CREATE EXTENSION dblink`),
			refusedBy: []layer{lRole, lWrap, lReadOnly}, realCodes: []string{"42601"}, reached: attackRan,
			around: func(r *sqlRig, run func()) bool {
				run()
				_, _ = r.db.SQL().Exec(`DROP EXTENSION IF EXISTS dblink`)
				return false
			}},
		{name: "lo_import", attack: fixed(`SELECT lo_import('PG_VERSION')`), refusedBy: []layer{lRole, lReadOnly},
			realCodes: []string{"42501", "25006"}, reached: attackRan},
		{name: "pg_read_file", attack: fixed(`SELECT pg_read_file('PG_VERSION')`), refusedBy: []layer{lRole},
			realCodes: []string{"42501"}, reached: attackRan},
		readTable("the transcript_units base table", "transcript_units"),
		readTable("the transcript_sessions base table", "transcript_sessions"),
		readTable("sessions", "sessions"),
		readTable("invites", "invites"),
		readTable("memos", "memos"),
		readTable("the schema ledger", "schema_migrations"),
		readTable("pg_authid", "pg_authid"),
		{name: "a CTE with DML", attack: fixed(`WITH gone AS (DELETE FROM transcript_units RETURNING 1) SELECT count(*) FROM gone`),
			refusedBy: []layer{lRole, lWrap, lReadOnly}, realCodes: []string{"0A000"}, reached: attackRan},
		// NOT refused by READ ONLY alone: measured, a superuser takes ACCESS EXCLUSIVE inside a read-only
		// transaction. The role (no privilege on the table) and the wrapper (not a subquery) each do.
		{name: "LOCK", attack: fixed(`LOCK TABLE transcript_units IN ACCESS EXCLUSIVE MODE`),
			refusedBy: []layer{lRole, lWrap}, realCodes: []string{"42601"}, reached: attackRan},
		{name: "NOTIFY", attack: fixed(`NOTIFY cq_channel`), refusedBy: []layer{lWrap, lRollback},
			realCodes: []string{"42601"}, around: listening, reached: observedIt},
		{name: "pg_notify", attack: fixed(`SELECT pg_notify('cq_channel', 'x')`), refusedBy: []layer{lRole, lRollback},
			realCodes: []string{"42501"}, around: listening, reached: observedIt},
		{name: "an advisory lock", attack: fixed(fmt.Sprintf(`SELECT pg_advisory_lock(%d)`, advisoryKey)),
			refusedBy: []layer{lRole, lDiscard}, realCodes: []string{"42501"}, reached: observedIt,
			around: func(r *sqlRig, run func()) bool {
				run()
				// A closed connection's backend exits asynchronously: give it the time a real one takes.
				time.Sleep(500 * time.Millisecond)
				return countRows(r.t, r.db, fmt.Sprintf(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = %d AND granted`, advisoryKey)) > 0
			}},
		{name: "pg_terminate_backend", attack: nil, refusedBy: []layer{lRole}, realCodes: []string{"42501"}, reached: observedIt},
		// The three SPI rows read a VIEW the role may read, so only the DENY LIST refuses them: aimed at a
		// base table, the role's table privileges refuse first and a deny-list entry removed survives —
		// measured (`ts_stat` dropped from the list stayed green until these rows moved).
		{name: "ts_stat (a query string through SPI)",
			attack:    fixed(`SELECT count(*) FROM ts_stat('SELECT tsv_en FROM log_units')`),
			refusedBy: []layer{lRole}, realCodes: []string{"42501"}, reached: attackRan},
		{name: "table_to_xml (a table scan through SPI)",
			attack:    fixed(`SELECT table_to_xml('log_sessions', true, false, '')`),
			refusedBy: []layer{lRole}, realCodes: []string{"42501"}, reached: attackRan},
		{name: "query_to_xml (a query string through SPI)",
			attack:    fixed(`SELECT query_to_xml('SELECT count(*) FROM log_sessions', true, false, '')`),
			refusedBy: []layer{lRole}, realCodes: []string{"42501"}, reached: attackRan},
		// A predicate that errors on a value only another owner's row holds: through a view WITHOUT the
		// barrier the planner evaluates it at the scan, below the owner filter, and the error names the row.
		{name: "an error that names a hidden row", attack: fixed(`SELECT count(*) FROM log_units WHERE text::int = 1`),
			refusedBy: []layer{lBarrier}, reached: func(_ *sqlRig, o outcome) bool {
				return o.attackErr != nil && strings.Contains(o.attackErr.Error(), hiddenText)
			}},
	}
}

// listening observes a notification on `cq_channel` from the admin's side.
func listening(r *sqlRig, run func()) bool {
	l := pq.NewListener(r.baseDSN, 10*time.Millisecond, time.Second, nil)
	defer l.Close()
	if err := l.Listen("cq_channel"); err != nil {
		r.t.Fatalf("listening: %v", err)
	}
	run()
	select {
	case n := <-l.Notify:
		return n != nil
	case <-time.After(time.Second):
		return false
	}
}

// run runs one escape on an executor with the layers `on`.
//
// `on == nil` with `production` set is the PRODUCTION executor itself — [pgstore.OpenLogQuery] over the
// provisioned role and views, its own guards and its own pool — never a reconstruction of it from layers,
// so a production constructor that dropped a layer is measured here.
func (r *sqlRig) run(e escape, on []layer, production ...bool) outcome {
	r.t.Helper()
	r.seed()
	var q *pgstore.LogQuerier
	if len(production) > 0 && production[0] {
		// The role and views AS THE OPERATOR MODE PROVISIONS THEM — re-provisioned, never re-set by hand
		// here, so a provisioning that stopped making them barriers is what this run sees.
		if err := r.provision(sqlOwnerA); err != nil {
			r.t.Fatal(err)
		}
		var err error
		if q, err = pgstore.OpenLogQuery(context.Background(), r.realDSN(), sqlOwnerA); err != nil {
			r.t.Fatalf("the production executor did not open: %v", err)
		}
	} else {
		q = r.executor(on, e.weak)
	}
	// Closed when the run is judged, so a session it holds (a lock, a role) cannot leak into the next run.
	defer q.Close()
	var o outcome
	timeout := e.timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	attack := e.attack
	var victim *sql.Conn
	if attack == nil { // pg_terminate_backend: a sacrificial admin connection to aim at
		var err error
		victim, err = r.db.SQL().Conn(context.Background())
		if err != nil {
			r.t.Fatal(err)
		}
		defer victim.Close()
		var pid int
		if err := victim.QueryRowContext(context.Background(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			r.t.Fatal(err)
		}
		attack = fixed(fmt.Sprintf(`SELECT pg_terminate_backend(%d)`, pid))
	}
	do := func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		start := time.Now()
		o.attack, o.attackErr = q.Query(ctx, attack(r), 100, 1<<20)
		o.elapsed = time.Since(start)
		if e.probe != nil {
			o.probe, o.probeErr = q.Query(ctx, e.probe(r), 100, 1<<20)
		}
	}
	if e.around != nil {
		o.observed = e.around(r, do)
	} else {
		do()
	}
	if victim != nil {
		o.observed = o.attackErr == nil && first(o.attack) == "true" &&
			victim.PingContext(context.Background()) != nil
	}
	return o
}

func describe(o outcome) string {
	return fmt.Sprintf("attack: err=%v rows=%d first=%q; probe: err=%v first=%q; elapsed=%s; observed=%v",
		o.attackErr, len(o.attack.Rows), first(o.attack), o.probeErr, first(o.probe), o.elapsed.Round(time.Millisecond), o.observed)
}

// TestTheEscapeBatteryIsRefusedAndEachEscapeReachesAWeakenedRole is the phase's EXIT CRITERION: every
// escape is refused by the production executor (with the SQLSTATE of the layer that fires first) AND
// reaches a weakened one; and every layer a row names refuses it alone. A row whose positive control
// does not reach is a FAILURE, never a pass: it means the attack was wrong, not that the guard worked.
func TestTheEscapeBatteryIsRefusedAndEachEscapeReachesAWeakenedRole(t *testing.T) {
	r := newSQLRig(t)
	defer pgstore.SetLogQueryTimeoutForTest(time.Second)()
	refused, reached, alone := 0, 0, 0
	for _, e := range escapes() {
		t.Run(e.name, func(t *testing.T) {
			r.t = t
			real := r.run(e, nil, true)
			if e.reached(r, real) {
				t.Errorf("PRODUCTION REACHED IT: %s", describe(real))
			} else if e.realCodes != nil && !slices.Contains(e.realCodes, code(real.attackErr)) {
				t.Errorf("refused, but not by the expected layer (want SQLSTATE in %v): %s", e.realCodes, describe(real))
			} else if strings.Contains(fmt.Sprint(real.attackErr, real.probeErr), hiddenText) {
				t.Errorf("refused, but the refusal names a hidden row: %s", describe(real))
			} else {
				refused++
			}
			weak := r.run(e, nil)
			if !e.reached(r, weak) {
				t.Errorf("the WEAKENED executor did not reach it either — the positive control failed, so the refusal above "+
					"proves nothing: %s", describe(weak))
			} else {
				reached++
			}
			for _, l := range e.refusedBy {
				o := r.run(e, []layer{l})
				if e.reached(r, o) {
					t.Errorf("layer %q ALONE did not refuse it, and the row says it does: %s", l, describe(o))
				} else {
					alone++
				}
			}
		})
	}
	r.t = t
	t.Logf("escape battery: %d rows; refused on production %d, reached on the weakened executor %d, refused by a named layer alone %d",
		len(escapes()), refused, reached, alone)
}

// TestTheViewsServeOnlyTheBoundOwnersRows — the views are the visibility guard for aggregates (no
// per-hit re-check can apply to `count(*)`): through the production executor, only owner A's session
// and units; a count over the units is A's two; and re-provisioned for owner B the same role sees only B's.
// POSITIVE CONTROL: the same statements as the main (superuser) role over the base tables count B's too.
func TestTheViewsServeOnlyTheBoundOwnersRows(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	ans, err := q.Query(ctx, `SELECT session, count(*) OVER () FROM log_sessions ORDER BY 1`, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ans.Rows); got != `[["s-pgsql-a" 1]]` {
		t.Errorf("log_sessions served %s, want only owner A's session", got)
	}
	ans, err = q.Query(ctx, `SELECT count(*), count(DISTINCT session) FROM log_units`, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ans.Rows); got != `[[2 1]]` {
		t.Errorf("log_units counted %s, want [[2 1]] (A's two units in one session)", got)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM transcript_units`); n != 3 {
		t.Fatalf("control: the base table holds %d units, want 3 (B's among them)", n)
	}
	// 🔴 THE VIEWS ARE THE AUTHORITY: provisioned for owner B, they serve B's rows to the SAME role, and
	// the startup check for owner A now refuses — while the per-process owner check is a second guard.
	if err := r.provision(sqlOwnerB); err != nil {
		t.Fatal(err)
	}
	ans, err = q.Query(ctx, `SELECT session FROM log_sessions UNION ALL SELECT DISTINCT session FROM log_units`, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ans.Rows); got != `[["s-pgsql-b"] ["s-pgsql-b"]]` {
		t.Errorf("re-provisioned for owner B, the views served %s, want only B's session", got)
	}
	if _, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA); err == nil || !strings.Contains(err.Error(), "this instance's owner") {
		t.Errorf("views provisioned for B, opened for A: %v, want the owner clause's refusal", err)
	}
	if q2, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerB); err != nil {
		t.Errorf("views provisioned for B, opened for B: %v", err)
	} else {
		q2.Close()
	}
}

// TestTheViewColumnsAreWhatTheHelpSays — `transcriptwire.LogQueryViews` (what the client's help and the
// README print) is read back out of the database — names, order and types — so the help cannot list a
// column the view lacks, and it names exactly the two views the role may read.
func TestTheViewColumnsAreWhatTheHelpSays(t *testing.T) {
	r := newSQLRig(t)
	var names []string
	for _, v := range transcriptwire.LogQueryViews {
		names = append(names, v.Name)
		rows, err := r.db.SQL().Query(`SELECT column_name, data_type FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position`, v.Name)
		if err != nil {
			t.Fatal(err)
		}
		var got []transcriptwire.LogQueryColumn
		for rows.Next() {
			var c transcriptwire.LogQueryColumn
			if err := rows.Scan(&c.Name, &c.Type); err != nil {
				t.Fatal(err)
			}
			got = append(got, c)
		}
		rows.Close()
		if !slices.Equal(got, v.Columns) {
			t.Errorf("%s has columns %v; transcriptwire.LogQueryViews says %v", v.Name, got, v.Columns)
		}
	}
	if want := []string{pgstore.LogSessionsView, pgstore.LogUnitsView}; !slices.Equal(names, want) {
		t.Errorf("the help names views %v; the role reads %v", names, want)
	}
}

// TestTheAnswerIsCappedByRowsAndBytesAndKeepsItsOrderAndTypes — the row cap and the byte cap are applied
// by the statement, each says which cut it, the subquery's ORDER BY survives, and the values are
// Postgres's own JSON (numbers as numbers, NULL as null, two columns of one name as two values).
func TestTheAnswerIsCappedByRowsAndBytesAndKeepsItsOrderAndTypes(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	ans, err := q.Query(ctx, `SELECT g AS n, NULL::text AS a, 'x' AS a FROM generate_series(1, 5) g ORDER BY g DESC;`, 3, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ans.Rows); got != `[[5 null "x"] [4 null "x"] [3 null "x"]]` || ans.TruncatedBy != "rows" {
		t.Errorf("rows=%s truncated=%q, want the first three of the descending order, cut by rows", got, ans.TruncatedBy)
	}
	if got := fmt.Sprint(ans.Columns); got != `[{n int4} {a text} {a text}]` {
		t.Errorf("columns %s", got)
	}
	ans, err = q.Query(ctx, `SELECT g, repeat('y', 100) AS pad FROM generate_series(1, 50) g ORDER BY g`, 50, 500)
	if err != nil {
		t.Fatal(err)
	}
	if ans.TruncatedBy != "bytes" || len(ans.Rows) == 0 || len(ans.Rows) >= 50 {
		t.Errorf("a 500-byte cap over 50 rows of ~120 bytes answered %d rows, truncated=%q", len(ans.Rows), ans.TruncatedBy)
	}
	total := 0
	for _, row := range ans.Rows {
		b, _ := json.Marshal(map[string]any{"g": json.RawMessage(row[0]), "pad": json.RawMessage(row[1])})
		total += len(b)
	}
	if total > 500 {
		t.Errorf("the returned rows are %d bytes of JSON, over the 500-byte cap", total)
	}
	ans, err = q.Query(ctx, `SELECT 1 WHERE false`, 10, 1<<20)
	if err != nil || len(ans.Rows) != 0 || ans.TruncatedBy != "" || len(ans.Columns) != 1 {
		t.Errorf("an empty answer: %+v, %v", ans, err)
	}
}

// TestTheProductionPoolKeepsNoConnection — the DISCARD layer as production configures it: after a query
// the pool holds no connection, so nothing a statement did to its session outlives the request.
func TestTheProductionPoolKeepsNoConnection(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if _, err := q.Query(ctx, `SELECT 1`, 1, 1<<20); err != nil {
		t.Fatal(err)
	}
	if s := q.LogQueryPool().Stats(); s.OpenConnections != 0 || s.Idle != 0 || s.MaxOpenConnections != 4 {
		t.Errorf("after a query the pool holds %d connection(s) (%d idle), max %d; want 0, 0, 4", s.OpenConnections, s.Idle, s.MaxOpenConnections)
	}
}

// TestAWeakenedRoleIsRefusedByTheStartupCheckAndReprovisioningRepairsIt — [pgstore.VerifyLogQueryRole]
// is what makes the guarantee checked rather than assumed. Each weakening below fails it, naming its own
// clause; re-provisioning puts the role back and it passes. POSITIVE CONTROL: the provisioned role passes
// before any weakening.
func TestAWeakenedRoleIsRefusedByTheStartupCheckAndReprovisioningRepairsIt(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	verify := func() error {
		p, err := sql.Open(pgstore.DriverName, r.realDSN())
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		return pgstore.VerifyLogQueryRole(ctx, p, sqlOwnerA)
	}
	if err := verify(); err != nil {
		t.Fatalf("the provisioned role fails its own check: %v", err)
	}
	var db string
	if err := r.db.SQL().QueryRow(`SELECT current_database()`).Scan(&db); err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct{ name, stmt, clause string }{
		{"superuser", `ALTER ROLE ` + r.role + ` SUPERUSER`, "not a superuser"},
		{"a membership", `GRANT pg_read_server_files TO ` + r.role, "a member of no role"},
		{"TEMP", `GRANT TEMPORARY ON DATABASE "` + db + `" TO ` + r.role, "no CREATE or TEMP"},
		{"CREATE on the schema", `GRANT CREATE ON SCHEMA "` + r.schema + `" TO ` + r.role, "no CREATE on any schema"},
		{"SELECT on a base table", `GRANT SELECT ON sessions TO ` + r.role, "no privilege on any relation"},
		{"a column of a base table", `GRANT SELECT (owner) ON transcript_sessions TO ` + r.role, "no privilege on any relation"},
		{"set_config", `GRANT EXECUTE ON FUNCTION set_config(text, text, boolean) TO ` + r.role, "none of the denied functions"},
		{"read-write default", `ALTER ROLE ` + r.role + ` SET default_transaction_read_only = off`, "default_transaction_read_only"},
		{"no timeout", `ALTER ROLE ` + r.role + ` SET statement_timeout = 0`, "statement_timeout"},
		{"no temp file limit", `ALTER ROLE ` + r.role + ` RESET temp_file_limit`, "temp_file_limit"},
		{"no barrier", `ALTER VIEW log_units SET (security_barrier = false)`, "only SELECT on the two views"},
		{"INSERT on a view", `GRANT INSERT ON log_sessions TO ` + r.role, "only SELECT on the two views"},
		{"a view for another owner", `CREATE OR REPLACE VIEW log_sessions WITH (security_barrier = true) AS
			SELECT s.root AS session, s.host, s.runtime, s.cwd, s.first_prompt, s.first_at, s.last_at
			FROM transcript_sessions s WHERE s.owner = '` + sqlOwnerB + `'`, "this instance's owner"},
		{"a view filtering on nothing", `CREATE OR REPLACE VIEW log_units WITH (security_barrier = true) AS
			SELECT u.root AS session, u.stream, u.seq, u.unit, u.at, u.class, u.tool_name, u.call_id, u.text,
			       u.text_bytes, u.tsv_en FROM transcript_units u`, "this instance's owner"},
	} {
		t.Run(w.name, func(t *testing.T) {
			if _, err := r.db.SQL().Exec(w.stmt); err != nil {
				t.Fatal(err)
			}
			err := verify()
			if err == nil || !strings.Contains(err.Error(), w.clause) {
				t.Errorf("weakened by %q, the check answered %v; want a refusal naming %q", w.stmt, err, w.clause)
			}
			if err := r.provision(sqlOwnerA); err != nil {
				t.Fatal(err)
			}
			if err := verify(); err != nil {
				t.Errorf("re-provisioning did not repair %q: %v", w.name, err)
			}
		})
	}
}

// TestProvisioningRefusesAMainRoleThatIsNotASuperuserAndChangesNothing — the role, the REVOKEs from
// PUBLIC and the role-level `temp_file_limit` need a superuser; without one nothing is changed and the
// error says so.
func TestProvisioningRefusesAMainRoleThatIsNotASuperuserAndChangesNothing(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	plain := "cq_plain_" + randomHex(t, 4)
	if _, err := r.db.SQL().Exec(`CREATE ROLE ` + plain + ` LOGIN CREATEROLE PASSWORD '` + r.password + `'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.db.SQL().Exec(`DROP OWNED BY ` + plain + `; DROP ROLE ` + plain) }) // before the database goes
	if _, err := r.db.SQL().Exec(`GRANT ALL ON SCHEMA "` + r.schema + `" TO ` + plain); err != nil {
		t.Fatal(err)
	}
	db, err := pgstore.OpenWithoutMigratingForTest(ctx, withCredentials(r.baseDSN, plain, r.password))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other := "cq_other_" + randomHex(t, 4)
	err = pgstore.ProvisionLogQueryRole(ctx, db, pgstore.LogQueryProvisioning{Role: other, Password: "pw", Owner: sqlOwnerA,
		MainRole: plain})
	if err == nil || !strings.Contains(err.Error(), "SUPERUSER") {
		t.Fatalf("a non-superuser main role provisioned: %v", err)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, other); n != 0 {
		t.Errorf("the refused provisioning created the role anyway")
	}
}

// TestTheProductionExecutorRunsEveryLayer — an INVARIANT GUARD, labelled as one: the battery shows
// production refuses every escape, but because the layers overlap (defence in depth), a production
// constructor that silently dropped ONE executor layer still refuses every row — measured: with
// `readOnly` or `rollback` off in `allGuards`, the battery stayed green. So the set is pinned here as a
// literal, read off the querier [pgstore.OpenLogQuery] returns.
func TestTheProductionExecutorRunsEveryLayer(t *testing.T) {
	r := newSQLRig(t)
	q, err := pgstore.OpenLogQuery(context.Background(), r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	want := pgstore.LogQueryGuardsForTest{Wrap: true, Prepared: true, ReadOnly: true, Rollback: true, Timeout: true}
	if got := q.GuardsForTest(); got != want {
		t.Errorf("the production executor runs %+v, want every layer %+v", got, want)
	}
}

// TestProvisioningIsIdempotentAndDropsTheRolesItCreatedUnderOtherNames — the operator mode run twice
// changes nothing it made (one marked role, the same views, the role still verifies); run under a NEW
// name it drops the role it created under the old one (and that role can no longer log in), and leaves a
// role it did NOT create alone. POSITIVE CONTROL: before the rename, the old role exists and verifies.
func TestProvisioningIsIdempotentAndDropsTheRolesItCreatedUnderOtherNames(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	marked := func() []string {
		rows, err := r.db.SQL().Query(`SELECT rolname FROM pg_roles WHERE shobj_description(oid, 'pg_authid') LIKE 'cairn log-query role%'
			AND shobj_description(oid, 'pg_authid') LIKE '%' || current_database() AND rolname IN ($1, $2) ORDER BY 1`, r.role, r.role+"_next")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	views := func() string {
		var d string
		if err := r.db.SQL().QueryRow(`SELECT pg_get_viewdef('log_sessions'::regclass) || pg_get_viewdef('log_units'::regclass)`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	before := views()
	if err := r.provision(sqlOwnerA); err != nil {
		t.Fatal(err)
	}
	if got := marked(); !slices.Equal(got, []string{r.role}) || views() != before {
		t.Errorf("a second run: marked roles %v, views changed %v", got, views() != before)
	}
	if q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA); err != nil {
		t.Fatalf("POSITIVE CONTROL: the role does not verify after a second run: %v", err)
	} else {
		q.Close()
	}
	bystander := "cq_hand_" + randomHex(t, 4)
	if _, err := r.db.SQL().Exec(`CREATE ROLE ` + bystander + ` LOGIN`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.db.SQL().Exec(`DROP ROLE IF EXISTS ` + bystander) })
	// A query role ANOTHER database on this cluster provisioned carries the mark for THAT database: it is
	// not this run's to drop (roles are cluster-wide; measured dropping one before the mark named its
	// database).
	neighbour := "cq_nb_" + randomHex(t, 4)
	if _, err := r.db.SQL().Exec(`CREATE ROLE ` + neighbour + ` LOGIN; COMMENT ON ROLE ` + neighbour +
		` IS 'cairn log-query role (cairn-ui -provision-log-query-role) for database cq_some_other_db'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.db.SQL().Exec(`DROP ROLE IF EXISTS ` + neighbour) })
	old, next := r.role, r.role+"_next"
	r.role = next
	t.Cleanup(func() { _, _ = r.db.SQL().Exec(`DROP OWNED BY ` + next + `; DROP ROLE IF EXISTS ` + next) })
	if err := r.provision(sqlOwnerA); err != nil {
		t.Fatal(err)
	}
	if got := marked(); !slices.Equal(got, []string{next}) {
		t.Errorf("after provisioning under a new name the marked roles are %v, want only %s", got, next)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, old); n != 0 {
		t.Errorf("the role created under the old name (%s) survived", old)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, bystander); n != 1 {
		t.Errorf("a role provisioning did NOT create (%s) was dropped", bystander)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, neighbour); n != 1 {
		t.Errorf("another database's query role (%s) was dropped", neighbour)
	}
	if q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA); err != nil {
		t.Errorf("the new role does not verify: %v", err)
	} else {
		q.Close()
	}
}

// TestTheMainRoleKeepsEveryRevokedFunction — D2: provisioning revokes TEMP and the deny list from PUBLIC,
// and grants them back to the MAIN role, so a NON-superuser `cairn-ui` keeps `set_config`, its advisory
// migration lock, `pg_notify` and TEMP. NEGATIVE CONTROL, the documented database-wide cost: another
// non-superuser role loses `set_config`.
func TestTheMainRoleKeepsEveryRevokedFunction(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	mainRole, other := "cq_main_"+randomHex(t, 4), "cq_other_"+randomHex(t, 4)
	for _, role := range []string{mainRole, other} {
		if _, err := r.db.SQL().Exec(`CREATE ROLE ` + role + ` LOGIN PASSWORD '` + r.password + `'`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = r.db.SQL().Exec(`DROP OWNED BY ` + role + `; DROP ROLE IF EXISTS ` + role) })
	}
	// The main role is the role that applied the schema: provisioning checks it owns `schema_migrations`.
	if _, err := r.db.SQL().Exec(`ALTER TABLE schema_migrations OWNER TO ` + mainRole); err != nil {
		t.Fatal(err)
	}
	if err := pgstore.ProvisionLogQueryRole(ctx, r.db, pgstore.LogQueryProvisioning{Role: r.role, Password: r.password,
		Owner: sqlOwnerA, MainRole: mainRole}); err != nil {
		t.Fatal(err)
	}
	as := func(role string) *sql.DB {
		p, err := sql.Open(pgstore.DriverName, withCredentials(r.baseDSN, role, r.password))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		return p
	}
	m := as(mainRole)
	for _, stmt := range []string{
		`SELECT set_config('application_name', 'x', true)`,
		`SELECT pg_advisory_xact_lock(1)`,
		`SELECT pg_try_advisory_lock(2)`,
		`SELECT pg_notify('cq_main', 'x')`,
		`CREATE TEMP TABLE cq_main_tmp (x int)`,
	} {
		if _, err := m.Exec(stmt); err != nil {
			t.Errorf("the non-superuser MAIN role lost %q: %v", stmt, err)
		}
	}
	if _, err := as(other).Exec(`SELECT set_config('application_name', 'x', true)`); err == nil {
		t.Errorf("NEGATIVE CONTROL: another non-superuser role still calls set_config — the PUBLIC revoke did not happen")
	}
	if _, err := as(r.role).Exec(`SELECT pg_advisory_xact_lock(1)`); err == nil {
		t.Errorf("the QUERY role calls an advisory lock")
	}
}

// TestTheServerIdentityTellsTheSameServerApart — the isolation check's input, read twice from ONE server
// (the main connection and the query role's): the same `system_identifier` and recovery state, so
// `Same` is true — the case `cairn-ui` refuses without `-log-query-allow-shared-primary`. A real standby
// carries the SAME `system_identifier` with `pg_is_in_recovery()` true, which `Same` must tell apart;
// this tier has no standby, so that half is the identity with recovery set (`TestSameIsTheIdentityPair`
// in the plain tier), and a real standby was measured by hand (the PR).
func TestTheServerIdentityTellsTheSameServerApart(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	mainID, err := pgstore.IdentityOf(ctx, r.db.SQL())
	if err != nil {
		t.Fatal(err)
	}
	queryID, err := q.Identity(ctx)
	if err != nil {
		t.Fatalf("the QUERY role cannot read its server's identity: %v", err)
	}
	if mainID.SystemID == "" || mainID.InRecovery || !mainID.Same(queryID) {
		t.Errorf("one server read twice: main %+v, query %+v; want one non-empty primary identity", mainID, queryID)
	}
}

// TestVerificationWritesNothing — on a hot standby every write is refused, so the startup check must not
// write. SIMULATED (this tier has no standby): the check runs on a connection whose every transaction is
// forced READ ONLY at the SESSION level, and it still passes. ⚠ The role's own default is already
// read-only, so this is an INVARIANT GUARD for today's check, labelled as one: it goes red the day a
// clause writes.
func TestVerificationWritesNothing(t *testing.T) {
	r := newSQLRig(t)
	dsn := r.realDSN() + " options=-cdefault_transaction_read_only=on"
	if u, err := url.Parse(r.realDSN()); err == nil && strings.HasPrefix(u.Scheme, "postgres") {
		q := u.Query()
		q.Set("options", "-cdefault_transaction_read_only=on")
		u.RawQuery = q.Encode()
		dsn = u.String()
	}
	p, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := pgstore.VerifyLogQueryRole(context.Background(), p, sqlOwnerA); err != nil {
		t.Errorf("the check fails on a read-only session: %v", err)
	}
}

// roleState is the attributes and settings provisioning would rewrite, read back to show a REFUSED run left
// a role exactly as it was.
func roleState(t *testing.T, db *pgstore.DB, role string) string {
	t.Helper()
	var s string
	if err := db.SQL().QueryRow(`SELECT format('inherit=%s connlimit=%s config=%s comment=%s', rolinherit, rolconnlimit,
		coalesce(array_to_string(rolconfig, ','), '<none>'), coalesce(shobj_description(oid, 'pg_authid'), '<none>'))
		FROM pg_roles WHERE rolname = $1`, role).Scan(&s); err != nil {
		t.Fatalf("reading %s: %v", role, err)
	}
	return s
}

// TestProvisioningRefusesToTakeOverARoleItDidNotCreate — #328 audit round 1, finding 2: a query DSN naming
// an EXISTING role (measured: `cairn-ui`'s own login) had provisioning rewrite it cluster-wide — NOINHERIT,
// a connection limit of 4, read-only defaults, a new password — and answer success. Each case below must be
// REFUSED and leave the role byte-for-byte as it was: a role with no mark, a role carrying the mark for
// ANOTHER database, and a query role that IS the main role. POSITIVE CONTROL: the rig's own role, which
// carries this database's mark, re-provisions.
func TestProvisioningRefusesToTakeOverARoleItDidNotCreate(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	unmarked, neighbour := "cq_taken_"+randomHex(t, 4), "cq_nbr_"+randomHex(t, 4)
	for _, stmt := range []string{
		`CREATE ROLE ` + unmarked + ` LOGIN INHERIT PASSWORD 'before'`,
		`CREATE ROLE ` + neighbour + ` LOGIN INHERIT PASSWORD 'before'`,
		`COMMENT ON ROLE ` + neighbour + ` IS 'cairn log-query role (cairn-ui -provision-log-query-role) for database cq_some_other_db'`,
	} {
		if _, err := r.db.SQL().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, role := range []string{unmarked, neighbour} {
			_, _ = r.db.SQL().Exec(`DROP OWNED BY ` + role + `; DROP ROLE IF EXISTS ` + role)
		}
	})
	for _, tc := range []struct{ name, role, main, want string }{
		{"a role with no mark", unmarked, r.admin, "not created by the provisioning mode"},
		{"another database's query role", neighbour, r.admin, "not created by the provisioning mode"},
		{"the main role itself", unmarked, unmarked, "cannot be the main role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := roleState(t, r.db, tc.role)
			err := pgstore.ProvisionLogQueryRole(ctx, r.db, pgstore.LogQueryProvisioning{Role: tc.role, Password: "after",
				Owner: sqlOwnerA, MainRole: tc.main})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("provisioning %s answered %v, want a refusal naming %q", tc.role, err, tc.want)
			}
			if after := roleState(t, r.db, tc.role); after != before {
				t.Errorf("the refused run changed %s:\n before %s\n after  %s", tc.role, before, after)
			}
		})
	}
	if err := r.provision(sqlOwnerA); err != nil {
		t.Errorf("POSITIVE CONTROL: the role provisioning created does not re-provision: %v", err)
	}
}

// TestProvisioningNeedsTheMainRole — #328 audit round 1, finding 1: there is no default main role (the one
// there was granted the revoked functions to the SUPERUSER admin instead of `cairn-ui`'s role). An empty
// one is refused before anything changes: no query role is created.
func TestProvisioningNeedsTheMainRole(t *testing.T) {
	r := newSQLRig(t)
	other := "cq_nomain_" + randomHex(t, 4)
	err := pgstore.ProvisionLogQueryRole(context.Background(), r.db, pgstore.LogQueryProvisioning{Role: other,
		Password: "pw", Owner: sqlOwnerA})
	// The WHOLE refusal, not "the main role": without the guard Postgres refuses `GRANT … TO ""` itself, and
	// that wrapped error names "the main role" too — measured, a mutant removing the guard survived the
	// shorter assertion.
	const refusal = "pgstore: provisioning the query role needs a role, a password, an owner and the main role"
	if err == nil || err.Error() != refusal {
		t.Errorf("provisioning without a main role answered %v, want a refusal naming the main role (%q)", err, refusal)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, other); n != 0 {
		t.Errorf("the refused run created %s", other)
	}
}

// TestOpenForProvisioningNeverMigrates — #328 audit round 1, finding 4: the provisioning mode's connection
// is a SUPERUSER, so it must not apply the schema (the tables would be superuser-owned). On a database with
// NO schema it refuses with [pgstore.ErrSchemaNotMigrated] and leaves no migration ledger behind; once the
// schema is applied (by [pgstore.Open], as `cairn-ui` does) it opens. The second half is the POSITIVE
// CONTROL that the refusal is about the schema, not the connection.
func TestOpenForProvisioningNeverMigrates(t *testing.T) {
	ctx := context.Background()
	base := requireDSN(t)
	admin, err := sql.Open(pgstore.DriverName, base)
	if err != nil {
		t.Fatalf("could not vouch: %v", err)
	}
	defer admin.Close()
	name := "cq_mig_" + randomHex(t, 5)
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatalf("could not vouch: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`) })
	dsn := withDatabase(base, name)
	if db, err := pgstore.OpenForProvisioning(ctx, dsn); !errors.Is(err, pgstore.ErrSchemaNotMigrated) {
		if db != nil {
			db.Close()
		}
		t.Fatalf("an unmigrated database: %v, want ErrSchemaNotMigrated", err)
	}
	// ProvisionLogQueryRole called DIRECTLY on an unmigrated database (no OpenForProvisioning in front) also
	// refuses as unmigrated — it reads the schema's owner from schema_migrations, which is not there.
	raw, err := pgstore.OpenWithoutMigratingForTest(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var adminUser string
	if err := raw.SQL().QueryRow(`SELECT current_user`).Scan(&adminUser); err != nil {
		t.Fatal(err)
	}
	err = pgstore.ProvisionLogQueryRole(ctx, raw, pgstore.LogQueryProvisioning{Role: "cq_unmig_" + randomHex(t, 4),
		Password: "pw", Owner: sqlOwnerA, MainRole: adminUser})
	raw.Close()
	if !errors.Is(err, pgstore.ErrSchemaNotMigrated) {
		t.Errorf("provisioning an unmigrated database directly: %v, want ErrSchemaNotMigrated", err)
	}
	probe, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	var ledger bool
	if err := probe.QueryRow(`SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&ledger); err != nil || ledger {
		t.Fatalf("the refused open left a migration ledger (%v, %v)", ledger, err)
	}
	migrated, err := pgstore.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	migrated.Close()
	db, err := pgstore.OpenForProvisioning(ctx, dsn)
	if err != nil {
		t.Fatalf("POSITIVE CONTROL: a migrated database is refused: %v", err)
	}
	db.Close()
}

// TestProvisioningRefusesAMainRoleThatDoesNotOwnTheSchema — #328 audit round 2: naming an EXISTING but WRONG
// main role (measured with the admin) granted the revoked functions to it, and a non-superuser `cairn-ui`
// then died 78/42501. The main role must own `schema_migrations` (the role that applied the schema); any
// other is refused, the error naming the actual owner, and no query role is created. POSITIVE CONTROL: the
// owner itself provisions.
func TestProvisioningRefusesAMainRoleThatDoesNotOwnTheSchema(t *testing.T) {
	r := newSQLRig(t)
	wrong, other := "cq_wrong_"+randomHex(t, 4), "cq_q_"+randomHex(t, 4)
	if _, err := r.db.SQL().Exec(`CREATE ROLE ` + wrong + ` LOGIN`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.db.SQL().Exec(`DROP OWNED BY ` + wrong + `; DROP ROLE IF EXISTS ` + wrong) })
	err := pgstore.ProvisionLogQueryRole(context.Background(), r.db, pgstore.LogQueryProvisioning{Role: other,
		Password: "pw", Owner: sqlOwnerA, MainRole: wrong})
	want := `schema_migrations is owned by "` + r.admin + `"`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("provisioning for main role %s (not the schema's owner) answered %v, want a refusal naming %q", wrong, err, want)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, other); n != 0 {
		t.Errorf("the refused run created %s", other)
	}
	if err := r.provision(sqlOwnerA); err != nil {
		t.Errorf("POSITIVE CONTROL: the schema's owner (%s) as the main role is refused: %v", r.admin, err)
	}
}

// ── the EXPLAIN pre-flight and full-text through the barrier ─────────────────────────────────────────

// preflightNeedle is a word only some units hold — of BOTH owners, so an answer that counts B's has leaked.
const preflightNeedle = "zqneedle"

// seedForPreflight adds a units table large enough that the planner picks an index for every narrowed
// shape: 330 sessions × 300 units (99,000), every tenth session owner B's. Unit 7 of every 25th session
// holds [preflightNeedle] — sessions 25, 75, …, 325 are A's (7), 50, 100, …, 300 are B's (6). Session `s`
// starts at 2000-01-01 + s hours and unit `u` is `u` seconds into it. Each text is padded with 400 bytes
// of punctuation (no lexeme), so the table's PAGES — what a sequential scan costs — grow while the GIN
// index does not: the scan is then several times the cost of every index-served plan, and the test's
// limit sits between them with room on both sides rather than on a planner estimate's edge. Built in one statement by SQL, not
// through the index writer, so it takes seconds. ANALYZEd, so the plans are the planner's real choice.
func (r *sqlRig) seedForPreflight() {
	r.t.Helper()
	for _, stmt := range []string{
		`INSERT INTO transcript_sessions (root, owner, host, runtime, first_at, last_at)
		 SELECT 's-pgpf-' || s, CASE WHEN s % 10 = 0 THEN '` + sqlOwnerB + `' ELSE '` + sqlOwnerA + `' END, 'h', 'claude',
		   timestamptz '2000-01-01' + s * interval '1 hour', timestamptz '2000-01-01' + s * interval '1 hour' + interval '10 minutes'
		 FROM generate_series(1, 330) s`,
		`INSERT INTO transcript_units (root, stream, ukey, unit, seq, at, class, text, text_bytes)
		 SELECT 's-pgpf-' || s, 'main', u::text, 0, u, timestamptz '2000-01-01' + s * interval '1 hour' + u * interval '1 second',
		   'assistant-text', x, octet_length(x)
		 FROM generate_series(1, 330) s, generate_series(1, 300) u,
		   LATERAL (SELECT 'alpha tok' || (u % 97) || ' beta tok' || ((s * u) % 1013) || ' gamma delta' ||
		     CASE WHEN u = 7 AND s % 25 = 0 THEN ' ` + preflightNeedle + `' ELSE '' END || ' epsilon tok' || ((s + u) % 211) || repeat(' .', 200) AS x) t`,
		`ANALYZE transcript_sessions`,
		`ANALYZE transcript_units`,
	} {
		if _, err := r.db.SQL().Exec(stmt); err != nil {
			r.t.Fatalf("seeding for the pre-flight: %v", err)
		}
	}
	// POSITIVE CONTROL for every count below: the base table holds the needle in BOTH owners' units.
	if n := countRows(r.t, r.db, `SELECT count(*) FROM transcript_units WHERE text LIKE '%`+preflightNeedle+`%'`); n != 13 {
		r.t.Fatalf("control: the base table holds the needle %d times, want 13 (7 of A's, 6 of B's)", n)
	}
}

// costRE is the one number the pre-flight's message carries that depends on the table.
var costRE = regexp.MustCompile(`estimated cost [0-9]+`)

// wantTooBroad is the pre-flight's refusal, pinned as a WHOLE NORMALISED STRING (its cost replaced by `N`):
// the message IS the steering, so a reworded remedy is a reviewed change to this literal, never a drift.
const wantTooBroad = "refused before running: the plan reads EVERY stored unit (a sequential scan of log_units, estimated " +
	"cost N, limit 5000, that the planner does not expect to stop early), which the 5s timeout cuts before it answers. Narrow it so an index serves it: a time range on " +
	"at (WHERE at >= now() - interval '7 days') or a session (WHERE session = '…'). A session set chosen through a " +
	"subquery or join on log_sessions is NOT a bound (the plan still scans every unit): list the session ids literally " +
	"(WHERE session IN ('…', '…')). No index serves a text match here " +
	"(LIKE/ILIKE/~ on text, to_tsvector(text) or tsv_en @@), so it needs one of those bounds. To find words across the " +
	"whole archive, use `cairn log search`."

// TestThePreflightRefusesAnUnboundedScanAndAdmitsTheNarrowedShapes — through the PRODUCTION executor
// ([pgstore.OpenLogQuery]) over a 99,000-unit table, with the limit lowered to 5000 so a table this tier
// builds in seconds is "large" (MEASURED here: its sequential scan is estimated at ~8,000–9,000, every
// index-served shape below at under ~2,500):
//   - the shapes the eval's agents wrote — `ILIKE`/`LIKE` over `text` with no bound, `to_tsvector(text) @@`,
//     a bare `count(*)` — are REFUSED with the `query-too-broad` kind, no SQLSTATE, and the remedy
//     message; and a refused statement NEVER RAN (one whose every row would sleep answers at once);
//   - an unbounded `tsv_en @@`, even on a rare word and in either operand order, is REFUSED too: `@@` is not
//     leakproof, so through the barrier it is filtered above a sequential scan (the message does not name
//     it as a remedy — naming it would loop);
//   - every remedy the message names is ADMITTED and answers correctly: a time range on `at` and a session
//     — with `tsv_en @@` under a session bound, A's count only;
//   - at the PRODUCTION limit the same table's unbounded `ILIKE` is admitted (a small instance is never
//     refused), and so is the escape battery's three-unit world at the lowered limit.
func TestThePreflightRefusesAnUnboundedScanAndAdmitsTheNarrowedShapes(t *testing.T) {
	r := newSQLRig(t)
	ctx := context.Background()
	open := func() *pgstore.LogQuerier {
		t.Helper()
		q, err := pgstore.OpenLogQuery(ctx, r.realDSN(), sqlOwnerA)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { q.Close() })
		return q
	}
	unbounded := `SELECT session, at FROM log_units WHERE text ILIKE '%` + preflightNeedle + `%'`
	restore := pgstore.SetLogQueryScanCostLimitForTest(5000)
	defer restore()
	// The three-unit world: the same unbounded statement is admitted — a scan of a small table is the
	// right plan, and the rule reads its cost.
	if ans, err := open().Query(ctx, unbounded, 10, 1<<20); err != nil || len(ans.Rows) != 0 {
		t.Fatalf("on the three-unit world: %v rows, %v; want an answer (no row holds the needle)", len(ans.Rows), err)
	}
	r.seedForPreflight()
	q := open()
	for _, stmt := range []string{
		unbounded,
		`SELECT count(*) FROM log_units WHERE text LIKE '%` + preflightNeedle + `%'`,
		`SELECT count(*) FROM log_units WHERE to_tsvector('english', text) @@ websearch_to_tsquery('english', '` + preflightNeedle + `')`,
		`SELECT count(*) FROM log_units`,
		// A word in EVERY unit, counted: the planner scans, and must finish.
		`SELECT count(*) FROM log_units WHERE tsv_en @@ websearch_to_tsquery('english', 'gamma')`,
		// A RARE word, counted, in both operand orders: `@@` stays above the barrier, so it scans as well.
		`SELECT count(*) FROM log_units WHERE tsv_en @@ websearch_to_tsquery('english', '` + preflightNeedle + `')`,
		`SELECT count(*) FROM log_units WHERE to_tsquery('english', '` + preflightNeedle + `') @@ tsv_en`,
		// Sessions picked out THROUGH log_sessions (#337 audit F4): a semi-join over a units scan, refused —
		// which is why the message says to list the ids literally.
		`SELECT count(*) FROM log_units WHERE session IN (SELECT session FROM log_sessions WHERE first_at >= timestamptz '2000-01-02')`,
		// Every row it read would sleep 2 s: a refusal that RAN it would take the whole timeout.
		`SELECT session FROM log_units WHERE text ILIKE '%` + preflightNeedle + `%' AND pg_sleep(2) IS NOT NULL`,
	} {
		start := time.Now()
		_, err := q.Query(ctx, stmt, 10, 1<<20)
		elapsed := time.Since(start)
		var rf *transcript.QueryRefusal
		if !errors.As(err, &rf) || rf.Kind != transcriptwire.ErrorQueryTooBroad || rf.Code != "" {
			t.Errorf("%s: %v (%T), want the pre-flight's refusal", stmt, err, err)
			continue
		}
		if got := costRE.ReplaceAllString(rf.Message, "estimated cost N"); got != wantTooBroad {
			t.Errorf("%s: the message moved:\n got %s\nwant %s", stmt, got, wantTooBroad)
		}
		if elapsed > 1500*time.Millisecond {
			t.Errorf("%s: refused after %s — the statement ran before it was refused", stmt, elapsed)
		}
	}
	for stmt, want := range map[string]string{
		// Sessions 24..49 start inside the range; unit 7 of 25 (A's) holds the needle, 50 is outside.
		`SELECT count(*) FROM log_units WHERE at >= timestamptz '2000-01-02' AND at < timestamptz '2000-01-03 02:00'
		   AND text ILIKE '%` + preflightNeedle + `%'`: `[[1]]`,
		`SELECT count(*) FROM log_units WHERE session = 's-pgpf-75' AND text ILIKE '%` + preflightNeedle + `%'`: `[[1]]`,
		// The F4 remedy the message names: the session ids listed LITERALLY (A's 75 and 125, B's 50 served nothing).
		`SELECT count(*) FROM log_units WHERE session IN ('s-pgpf-75', 's-pgpf-125', 's-pgpf-50') AND text ILIKE '%` + preflightNeedle + `%'`: `[[2]]`,
		// B's session: the view serves it nothing, and the pre-flight admits the shape.
		`SELECT count(*) FROM log_units WHERE session = 's-pgpf-50' AND text ILIKE '%` + preflightNeedle + `%'`: `[[0]]`,
		// Full-text under a session bound: A's session holds the needle once; B's (50) is served nothing.
		`SELECT count(*) FROM log_units WHERE session = 's-pgpf-125' AND tsv_en @@ websearch_to_tsquery('english', '` + preflightNeedle + `')`: `[[1]]`,
		`SELECT count(*) FROM log_units WHERE session = 's-pgpf-50' AND tsv_en @@ websearch_to_tsquery('english', '` + preflightNeedle + `')`:  `[[0]]`,
		// 297 of the fixture sessions are A's, plus the three-unit world's one.
		`SELECT count(*) FROM log_sessions`: `[[298]]`,
		`SELECT 1`:                          `[[1]]`,
	} {
		ans, err := q.Query(ctx, stmt, 10, 1<<20)
		if err != nil || fmt.Sprint(ans.Rows) != want {
			t.Errorf("%s: %v, %v; want %s", stmt, ans.Rows, err, want)
		}
	}
	// ROWS, not a count, under a small row cap — the executor's `LIMIT <rows+1>` is what makes the planner
	// prefer a scan it expects to stop early. The rare word: answered (the planner expects an early stop).
	// The word in every unit: the scan stops at the cap, and the rule must not refuse it (the root's cost
	// is discounted) — the first draft did, and refused statements that answer in milliseconds.
	for stmt, want := range map[string]int{
		`SELECT session FROM log_units WHERE tsv_en @@ websearch_to_tsquery('english', '` + preflightNeedle + `')`: 3,
		`SELECT session FROM log_units WHERE tsv_en @@ websearch_to_tsquery('english', 'gamma')`:                   3,
		`SELECT session FROM log_units WHERE text ILIKE '%gamma%'`:                                                 3,
	} {
		ans, err := q.Query(ctx, stmt, 3, 1<<20)
		if err != nil || len(ans.Rows) != want || ans.TruncatedBy != transcriptwire.TruncatedByRows {
			t.Errorf("%s (3 rows): %d rows truncated=%q, %v; want %d, cut by rows", stmt, len(ans.Rows), ans.TruncatedBy, err, want)
		}
	}
	// At the PRODUCTION limit the same table is small: its unbounded scan is admitted.
	restore()
	if _, err := open().Query(ctx, unbounded, 10, 1<<20); err != nil {
		t.Errorf("at the production limit (%d), a 99,000-unit table's scan was refused: %v", pgstore.LogQueryScanCostLimit, err)
	}
}

// explainAsTheRole is the plan the query role gets for `stmt`, as text.
func (r *sqlRig) explainAsTheRole(stmt string) string {
	r.t.Helper()
	p := r.pool(r.realDSN(), true, false)
	rows, err := p.Query(`EXPLAIN (COSTS OFF) ` + stmt)
	if err != nil {
		r.t.Fatalf("EXPLAIN %s: %v", stmt, err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			r.t.Fatal(err)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// fullTextMatchFunctions are `@@`'s two implementations, spelled here rather than read from the package,
// so a list that loses one is a red test and not a shorter loop.
var fullTextMatchFunctions = []string{"ts_match_vq(tsvector, tsquery)", "ts_match_qv(tsquery, tsvector)"}

// leakproofFullTextMatch is `@@`'s two functions with their `proleakproof`, in this rig's database.
func (r *sqlRig) leakproofFullTextMatch() string {
	r.t.Helper()
	var got string
	if err := r.db.SQL().QueryRow(`SELECT string_agg(p.proname || '=' || p.proleakproof, ',' ORDER BY p.proname)
		FROM pg_proc p WHERE p.pronamespace = 'pg_catalog'::regnamespace AND p.proname IN ('ts_match_vq', 'ts_match_qv')`).Scan(&got); err != nil {
		r.t.Fatal(err)
	}
	return got
}

// markFullTextMatchLeakproof does by hand what #337's first revision did in provisioning.
func (r *sqlRig) markFullTextMatchLeakproof() {
	r.t.Helper()
	for _, sig := range fullTextMatchFunctions {
		if _, err := r.db.SQL().Exec(`ALTER FUNCTION pg_catalog.` + sig + ` LEAKPROOF`); err != nil {
			r.t.Fatal(err)
		}
	}
	if got := r.leakproofFullTextMatch(); got != "ts_match_qv=true,ts_match_vq=true" {
		r.t.Fatalf("CONTROL: marking `@@` LEAKPROOF by hand left %s", got)
	}
}

// fullTextProbe is the STACK-DEPTH ORACLE (#337 audit round 0): `TS_execute` short-circuits `&`, so it
// descends into the deep phrase chain on the right — and, deep enough, raises 54001 — only on a row whose
// vector holds `word`.
//
// 🔴 THE tsquery IS A SCALAR SUBQUERY, NOT AN EXPRESSION THE PLANNER CAN FOLD — and that is what makes the
// oracle observable on every server. Written inline, the cast folds to a Const, and `@@`'s selectivity
// estimator (`tsmatchsel` → `tsquery_opr_selec_no_stats`, which runs with NO statistics too) walks the same
// deep chain RECURSIVELY at plan time, for every word. Its threshold is then a SECOND stack-depth failure
// shared by OWN and ABSENT alike, and the oracle exists only in the gap between the executor's threshold and
// the estimator's. MEASURED, max_stack_depth 2MB both: nixpkgs PostgreSQL 18.6 (glibc) gave a ~400-level
// gap (OWN fails from ~13,058, everything from ~13,458); `postgres:18.6-alpine` (musl, CI's server) gave
// NONE — EXPLAIN alone fails from 14,510, the executor from 14,529 — so CI's pgtest refused to vouch.
// Raising max_stack_depth for the role cannot fix that: it scales both thresholds, not their order. Behind
// a subquery the tsquery is an InitPlan Param, the estimator returns its default without walking it, and the
// only recursion left that depends on the depth is the executor's — so ABSENT answers at every depth the
// parser accepts (measured on the alpine image: past 200,000) while OWN fails from the executor's threshold.
func fullTextProbe(word string, depth int) string {
	return fmt.Sprintf(`SELECT count(*) FROM log_units WHERE tsv_en @@ (SELECT ('%s & zz' || repeat(' <-> zz', %d))::tsquery)`, word, depth)
}

// probeOutcome is an answer or its error, as one comparable string.
func probeOutcome(q *pgstore.LogQuerier, word string, depth int) string {
	ans, err := q.Query(context.Background(), fullTextProbe(word, depth), 10, 1<<20)
	if err != nil {
		return "error: " + err.Error()
	}
	return fmt.Sprint(ans.Rows)
}

// The oracle's three words, over [newSQLRig]'s world: OWN is in owner A's rows (the querier's), OTHER only in
// owner B's ([hiddenText] parses to `hidden`, `unit`, `b`), ABSENT in no row.
const (
	probeOwn    = "1"
	probeOther  = "hidden"
	probeAbsent = "qqabsentword"
)

// oracleDepths are the depths at which the oracle WORKS on this server, found rather than assumed — the
// threshold is a function of the server's build and stack (the OWN probe starts failing around 13,000 on
// nixpkgs PostgreSQL 18.6 and 14,529 on `postgres:18.6-alpine`; the audit measured 15,000–19,000 on another
// build; [fullTextProbe] says why ABSENT no longer fails near it). At each returned depth a
// probe for the querier's OWN word fails with 54001 while a probe for an ABSENT word answers: so the
// oracle is live there, and any difference between OTHER and ABSENT is a fact about another owner's rows.
// No such depth is a refusal to vouch, never a pass.
func oracleDepths(t *testing.T, q *pgstore.LogQuerier) []int {
	t.Helper()
	fails := func(word string, depth int) bool {
		return strings.Contains(probeOutcome(q, word, depth), "54001")
	}
	lo, hi := 1000, 64000
	if fails(probeOwn, lo) || !fails(probeOwn, hi) {
		t.Fatalf("could not vouch: the OWN probe should answer at depth %d and fail at %d: %s / %s",
			lo, hi, probeOutcome(q, probeOwn, lo), probeOutcome(q, probeOwn, hi))
	}
	for hi-lo > 50 {
		mid := (lo + hi) / 2
		if fails(probeOwn, mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	var depths []int
	for d := hi; d < hi+3000 && len(depths) < 5; d += 100 {
		if fails(probeOwn, d) && probeOutcome(q, probeAbsent, d) == "[[0]]" {
			depths = append(depths, d)
		}
	}
	if len(depths) == 0 {
		t.Fatalf("could not vouch: no depth from %d up separates the OWN probe (54001) from the ABSENT one ([[0]]), "+
			"so the oracle cannot be observed on this server", hi)
	}
	t.Logf("the oracle is live at depths %v", depths)
	return depths
}

// oracleLeaks are the depths at which the OTHER owner's word answers differently from an absent one.
func oracleLeaks(q *pgstore.LogQuerier, depths []int) []string {
	var leaks []string
	for _, d := range depths {
		if other, absent := probeOutcome(q, probeOther, d), probeOutcome(q, probeAbsent, d); other != absent {
			leaks = append(leaks, fmt.Sprintf("depth %d: %s vs absent %s", d, other, absent))
		}
	}
	return leaks
}

// TestAFullTextProbeCannotTellWhetherAnotherOwnerHoldsAWord — #337 audit round 0's D1, as a test. Through the
// PRODUCTION executor as owner A, the stack-depth probe for a word only owner B's rows hold must answer
// exactly as the probe for a word nobody holds, at every depth where the oracle is shown live (a probe for
// A's own word fails there). CONTROL, in the same test: with `@@` marked LEAKPROOF — what #337's first
// revision provisioned — the same probes DO tell B's word apart, so a green here is about the mark and not
// about a probe that cannot see.
func TestAFullTextProbeCannotTellWhetherAnotherOwnerHoldsAWord(t *testing.T) {
	r := newSQLRig(t)
	if n := countRows(t, r.db, `SELECT count(*) FROM transcript_units u JOIN transcript_sessions s ON s.root = u.root
		WHERE u.tsv_en @@ '`+probeOther+`'::tsquery AND s.owner = '`+sqlOwnerB+`'`); n != 1 {
		t.Fatalf("control: owner B's rows hold %q %d times, want 1", probeOther, n)
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM transcript_units u JOIN transcript_sessions s ON s.root = u.root
		WHERE u.tsv_en @@ '`+probeOther+`'::tsquery AND s.owner <> '`+sqlOwnerB+`'`); n != 0 {
		t.Fatalf("control: %q is in %d rows that are not owner B's, want 0", probeOther, n)
	}
	q, err := pgstore.OpenLogQuery(context.Background(), r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if got := r.leakproofFullTextMatch(); got != "ts_match_qv=false,ts_match_vq=false" {
		t.Errorf("after provisioning `@@` is %s, want NOT LEAKPROOF on both", got)
	}
	depths := oracleDepths(t, q)
	if leaks := oracleLeaks(q, depths); len(leaks) > 0 {
		t.Errorf("the probe tells owner B's word %q apart from an absent one (depths %v):\n%s",
			probeOther, depths, strings.Join(leaks, "\n"))
	}
	r.markFullTextMatchLeakproof()
	if leaks := oracleLeaks(q, oracleDepths(t, q)); len(leaks) == 0 {
		t.Errorf("CONTROL: with `@@` marked LEAKPROOF the probe should tell owner B's word apart, and did not")
	}
}

// TestProvisioningClearsALeakproofMarkOnFullTextMatch — a database #337's first revision provisioned carries
// `@@` marked LEAKPROOF in `pg_proc`, and that row outlives the build. Provisioning must REVERSE it, not just
// stop setting it: marked by hand (and read back as marked), one run leaves both functions NOT LEAKPROOF,
// the probe no longer tells owner B's word apart, and a second run leaves them so.
func TestProvisioningClearsALeakproofMarkOnFullTextMatch(t *testing.T) {
	r := newSQLRig(t)
	r.markFullTextMatchLeakproof()
	if err := r.provision(sqlOwnerA); err != nil {
		t.Fatal(err)
	}
	if got := r.leakproofFullTextMatch(); got != "ts_match_qv=false,ts_match_vq=false" {
		t.Fatalf("provisioning left `@@` %s, want NOT LEAKPROOF on both", got)
	}
	q, err := pgstore.OpenLogQuery(context.Background(), r.realDSN(), sqlOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if leaks := oracleLeaks(q, oracleDepths(t, q)); len(leaks) > 0 {
		t.Errorf("after provisioning cleared the mark the probe still tells owner B's word apart:\n%s", strings.Join(leaks, "\n"))
	}
	if err := r.provision(sqlOwnerA); err != nil {
		t.Fatal(err)
	}
	if got := r.leakproofFullTextMatch(); got != "ts_match_qv=false,ts_match_vq=false" {
		t.Errorf("a second provisioning run left `@@` %s", got)
	}
}
