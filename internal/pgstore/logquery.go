package pgstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// 🔴 THE L2 SQL ROUTE'S EXECUTOR (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`): `cairn log query`
// runs ONE caller-written SELECT on a connection that logs in as a DEDICATED role, never on this
// package's own pool. What the statement can reach is decided by that role and by two views, not by
// anything this file parses; the executor's own layers (below) are defence in depth, and the escape
// battery in `logquery_pgtest_test.go` measures which layer refuses which escape.
//
// 🔴 ISOLATION (operator decision on #328): the query connection is meant to reach a READ-ONLY PHYSICAL
// STANDBY of the main database, not the primary. The role, its views and its grants are created ON THE
// PRIMARY by an operator mode ([ProvisionLogQueryRole], `cairn-ui -provision-log-query-role`) and arrive
// on the standby by replication; `cairn-ui` only VERIFIES the role ([VerifyLogQueryRole], which writes
// nothing) and refuses a query connection that reaches the SAME server as its main one ([ServerIdentity])
// unless told otherwise — when the route comes up AND AGAIN EVERY MINUTE while it serves
// (`cmd/cairn-ui`'s `logQueryRecheckEvery`).
//
// 🔴 THE GUARANTEE, AS IMPLEMENTED. A statement run here:
//   - reads rows of the two views [LogSessionsView] and [LogUnitsView] and nothing else outside the
//     system catalogs — the role holds SELECT on those two views, USAGE on their schema, and no other
//     table, sequence, column or schema privilege ([VerifyLogQueryRole] refuses to enable the route
//     otherwise, and is re-run while serving, so a later stray GRANT — or a failover that puts the query
//     connection on the main server — disables the verb at the next check. ⚠ BETWEEN two checks (up to
//     a minute) such a GRANT is live: the check bounds how long a widening lasts, it does not prevent it);
//   - sees only rows of sessions uploaded by the ONE owner the views were provisioned for: the owner is a
//     LITERAL in each view's definition, and each view is a SECURITY BARRIER, so no expression of the
//     caller's that is not leakproof is evaluated on a row the filter rejects;
//   - cannot change who it is or what it may do: the role is a member of no role, is not a superuser,
//     cannot create anything (no CREATE on the database or any schema, no TEMP), and cannot execute the
//     functions on [logQueryDeniedFunctions] (`set_config`, the advisory-lock family, `pg_notify`, the
//     two backend-signalling functions, and the XML, `ts_stat` and `ts_rewrite` functions that run a
//     query string or a table scan through SPI — the ones known, not a proven-complete set);
//   - runs in a READ ONLY transaction that is always ROLLED BACK, under `statement_timeout`
//     ([LogQueryStatementTimeout]), `work_mem` and a role-level `temp_file_limit`, on a connection
//     opened for this request and closed after it — so no setting, lock, `LISTEN` or temp object
//     survives the request;
//   - is a subquery of the executor's own SELECT, sent through the extended protocol (one Parse): a
//     second statement and a utility statement are syntax errors (42601), and a data-modifying CTE is
//     refused by the parser as not allowed below the top level (0A000);
//   - answers at most `maxRows` rows and `maxBytes` bytes of row JSON, both cut by the statement itself.
//
// 🔴 MEMORY IS NOT BOUNDED. No layer here bounds a single statement's MEMORY: `work_mem` bounds a sort or
// a hash, not a value — `SELECT repeat('x', 9e8), repeat('y', 9e8)` was measured driving one backend to
// 6 GiB and running 7.36 s past the 5 s timeout. ISOLATION ON A STANDBY CONFINES THE BLAST RADIUS TO THE
// STANDBY: an OOM there restarts the replica, never the main database. The standby's memory limit is the
// operator's sizing decision, not a property of this code.
//
// ⚠ WHAT IT DOES NOT CLAIM. The role can read the system catalogs PUBLIC can read: table and column
// NAMES, function definitions (the owner literal in the views among them), settings, and per-table
// statistics such as `pg_class.reltuples` — on a single-user instance those describe the owner's own
// data. It cannot READ the base tables' column statistics directly: `pg_stats` is filtered to tables the
// role can SELECT (none of the base tables), and `pg_statistic`/`pg_authid` are refused. It can call the
// volatile catalog functions not on the deny list (`pg_sleep` among them — the timeout is what bounds it).
//
// 🔴 BUT THE EXPLAIN PRE-FLIGHT HANDS THOSE STATISTICS BACK, ONE BIT PER STATEMENT — ACCEPTED ONLY BECAUSE
// THE ROUTE IS SINGLE-USER. The pre-flight's refuse/admit decision ([tooBroad]) is a function of the
// planner's WHOLE-TABLE statistics: a caller's comparison on a view column with a leakproof built-in
// (`texteq`, `text_lt`…, `starts_with`, the `timestamptz`/`int` comparisons) is pushed BELOW the barrier
// and estimated from `transcript_units`' `pg_statistic` — MCV list and histogram over EVERY row of the
// table, whoever owns it — and that estimate decides whether the root cost is discounted under the
// executor's LIMIT, so whether the statement is refused. Measured (#337 audit round 1, PostgreSQL 18.6):
// `WHERE text = '<a string only another owner's units hold>'` is ADMITTED and the same statement with an
// absent string is REFUSED, while both answer the caller zero rows. So the decision reveals whether a
// guessed value is common in the table, the frequency of `class`/`tool_name`/`stream` values, and
// histogram bounds by bisection. No narrowing of the rule closes it: any rule that reads the plan of a
// table shared across owners reads those statistics.
//
// It is acceptable ONLY because every row the statistics describe is the caller's own, and that is
// ENFORCED, in two layers:
//   - the route exists only on a `-transcript-single-user` instance. TWO gates hold that, and both must
//     change if the decision is re-opened: `logQuerySetup` in `cmd/cairn-ui/logquery.go`
//     (`db == nil || !reads.LogEnabled()` → no gate is built) and `clientapi.Handler.gated` →
//     `transcript.Store.QueryEnabled` (`internal/clientapi/clientapi.go`, which leaves the route
//     unregistered). `TestAQueryRoleOnAMultiUserInstanceLeavesTheRouteAbsent` pins the absence end to end;
//   - single-user is a FLAG, not the data: a `-worker-owner` change, or a Backfill of an earlier owner's
//     archive, indexes another owner's sessions on a single-user instance. So the gate's check
//     (`logQueryCheck` → [RefuseOtherTranscriptOwners]) DISABLES the route — 503, logged with the reason
//     "transcript_sessions holds owner(s) other than the provisioned one" — while ANY session's owner is
//     not the provisioned one, re-evaluated on every open and periodic re-check, so it comes back once
//     those sessions are gone. Pinned by `TestAnotherOwnersIndexedSessionDisablesTheSQLRoute`.
// 🔴 IF THE ROUTE IS EVER ENABLED ON A MULTI-USER INSTANCE, THIS DECISION MUST BE RE-OPENED: the options are
// dropping the pre-flight (relying on the timeout) or per-owner tables/partitions so the statistics are
// per-owner.
//
// 🔴 FULL-TEXT THROUGH THE BARRIER DOES NOT USE THE GIN INDEX, AND MUST NOT BE MADE TO. A security-barrier
// view is planned as a subquery, and the planner pushes a caller's predicate INTO it — where an index can
// serve it — only when every function the predicate applies to a column is leakproof. Postgres ships
// `ts_match_vq`/`ts_match_qv` (`@@`) NOT leakproof, so `WHERE tsv_en @@ q` is evaluated ABOVE the view,
// over the units the owner filter passed: a sequential scan of the units table (PostgreSQL 18.6: `Subquery
// Scan on log_units / Filter: (tsv_en @@ …) / Hash Join / Seq Scan on transcript_units`). Marking them
// LEAKPROOF was tried (#337) and REMOVED: `@@` is an ERROR ORACLE. `TS_execute` short-circuits `&`, so a
// query `'<word> & zz' || repeat(' <-> zz', N)` recurses into its deep right side — and raises 54001 "stack
// depth limit exceeded" — only on a row whose vector holds `<word>`; pushed below the barrier, that error
// fires on ANOTHER owner's rows and tells the caller whether they hold the word. Provisioning now actively
// clears any such mark ([logQueryNotLeakproofFunctions]), and the Postgres tier pins the oracle closed.
// `@@`, `LIKE`/`ILIKE`/`~` and `to_tsvector(text) @@ …` all stay above the barrier and scan, and the EXPLAIN
// pre-flight ([LogQueryScanCostLimit]) refuses such a scan of a large table BEFORE it runs, naming the
// remedies: a time or session bound, or `cairn log search`.

// The two views the query role may read.
//
// 🔴 THEY DEPEND ON `transcript_sessions`/`transcript_units` COLUMNS (migration 4): a migration that drops
// or retypes one of those columns fails while the views exist. Drop them first
// (`DROP VIEW IF EXISTS log_units, log_sessions`) and re-run the provisioning mode after, which drops and
// recreates them every time.
const (
	LogSessionsView = "log_sessions"
	LogUnitsView    = "log_units"
)

// logQueryRoleComment marks a role [ProvisionLogQueryRole] created, so a later run under another name can
// find and drop it. It is followed by the DATABASE's name: roles and their comments are CLUSTER-wide, so a
// mark without it let a run for one database drop the query role of another database on the same cluster
// — measured, when two databases provisioned at once in the Postgres tier (2BP01 on the drop).
const logQueryRoleComment = "cairn log-query role (cairn-ui -provision-log-query-role) for database "

// The query route's bounds inside the database.
const (
	// LogQueryStatementTimeout bounds one statement (§3.3 proposes 5 s). Set per transaction AND as
	// the role's default, so the role layer alone still bounds a statement's TIME — never its memory.
	LogQueryStatementTimeout = 5 * time.Second
	logQueryWorkMem          = "32MB"
	// logQueryTempFileLimit is the role's `temp_file_limit`. A superuser-only setting, so it is set ON
	// THE ROLE at provisioning — the role cannot change it, where `SET LOCAL` from this connection
	// could not set it at all.
	logQueryTempFileLimit   = "256MB"
	logQueryTempFileLimitKB = 256 << 10
	logQueryLockTimeout     = "1s"
	logQueryIdleTimeout     = "10s"
	// logQueryConnections bounds the role's concurrent connections, in the database and in the pool.
	logQueryConnections = 4
)

// logQueryTimeout is the per-transaction statement timeout; the Postgres tier shortens it so the
// battery's `pg_sleep` row is quick. The role's default stays [LogQueryStatementTimeout].
var logQueryTimeout = LogQueryStatementTimeout

// logQueryDeniedFunctions is every `pg_catalog` function provisioning revokes EXECUTE on from PUBLIC (in
// this database only), because each has an effect the READ ONLY transaction does not stop:
//   - `set_config` changes a setting — including `role` and `search_path`, and any custom setting a
//     future view might filter on (§3.3's first hole);
//   - the advisory-lock family takes SESSION locks a rollback does not release — this package's own
//     migration lock among them;
//   - `pg_notify` queues a notification;
//   - `pg_terminate_backend` and `pg_cancel_backend` signal other backends of the same role;
//   - `query_to_xml`, `cursor_to_xml`, `ts_stat`, `ts_rewrite` and the `table_/schema_/database_to_xml`
//     families run a query STRING, or a scan of a named relation, through SPI — a second statement the
//     subquery wrapper never parsed. ⚠ The list is the #328 audit's plus the rest of the `*_to_xml*`
//     family; it was NOT derived from Postgres's C source, so "every SPI-running function" is not
//     claimed — the role's privileges, not this list, are what stop such a query reading a base table.
//
// 🔴 WHY FROM PUBLIC AND NOT FROM THE ROLE: a role-level REVOKE does nothing while PUBLIC holds the grant,
// and there is no per-role "deny". So the revocation is database-wide, and [ProvisionLogQueryRole] GRANTS
// every one of these back to the MAIN role explicitly — `cairn-ui` never depends on being a superuser to
// call them. Another non-superuser role in the database does lose them; the reversal recipe is on
// [ProvisionLogQueryRole].
//
// 🔴 A CLOSED LIST, AND [VerifyLogQueryRole] FAILS WHEN ANY NAME HERE RESOLVES TO NO FUNCTION, so a typo
// cannot read as "not executable".
var logQueryDeniedFunctions = []string{
	"set_config",
	"pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_unlock", "pg_advisory_unlock_shared",
	"pg_advisory_unlock_all", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared",
	"pg_try_advisory_lock", "pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock",
	"pg_try_advisory_xact_lock_shared",
	"pg_notify",
	"pg_terminate_backend", "pg_cancel_backend",
	"query_to_xml", "query_to_xml_and_xmlschema", "query_to_xmlschema", "cursor_to_xml", "cursor_to_xmlschema",
	"table_to_xml", "table_to_xml_and_xmlschema", "table_to_xmlschema",
	"schema_to_xml", "schema_to_xml_and_xmlschema", "schema_to_xmlschema",
	"database_to_xml", "database_to_xml_and_xmlschema", "database_to_xmlschema",
	"ts_stat", "ts_rewrite",
	"pg_logical_emit_message",
}

// logQueryNotLeakproofFunctions are the `pg_catalog` functions provisioning sets NOT LEAKPROOF on every
// run — Postgres's own default for both, so on a database nobody touched the statements change nothing.
//
// 🔴 THEY ARE AN ERROR ORACLE, MEASURED (#337 audit round 0). LEAKPROOF is the planner's licence to
// evaluate a function on rows the owner filter will REJECT, before it rejects them. `ts_match_vq`
// (`tsvector @@ tsquery`) and its commutator `ts_match_qv` do not qualify: `TS_execute_recurse`
// short-circuits `&`, so whether it descends into the query's other operand — and reaches
// `check_stack_depth` on a deep enough one — depends on whether the VECTOR holds the first operand's
// lexeme. With the mark, `tsv_en @@ ('<word> & zz' || repeat(' <-> zz', N))::tsquery` raised 54001 when
// only ANOTHER owner's rows held `<word>`, and answered when none did: one bit per probe about rows the
// views never serve. #337's first revision marked both LEAKPROOF; the mark is a database-wide `pg_proc`
// row that outlives any build that set it, so provisioning REVERSES it rather than merely no longer
// setting it. [VerifyLogQueryRole] does not check it: a later `ALTER … LEAKPROOF` by hand is
// cleared at the next provisioning run, not refused at startup.
var logQueryNotLeakproofFunctions = []string{"ts_match_vq(tsvector, tsquery)", "ts_match_qv(tsquery, tsvector)"}

// LogQueryScanCostLimit is the EXPLAIN pre-flight's limit, in the planner's cost units: a statement whose
// plan sequentially scans the units table at an estimated cost above it, under a root that costs above it
// too, is refused before it runs ([tooBroad]).
//
// 🔴 IT IS A TABLE SIZE, AND THE NUMBER IS MEASURED. A sequential scan costs, on the default planner
// settings, the table's pages plus 1% of its rows (plus its filter): ~50,000 is a units table of ~50,000
// pages, ~390 MiB — at the density a real archive's index measured (~7.5 units per page), ~375,000 units.
// Measured on PostgreSQL 18.6 (synthetic fixtures, one worker, the shared workstation): a full
// `ILIKE '%…%'` scan ran at 11.9–17.4 µs per cost unit WARM at three sizes (cost 3,285 / 4,431 / 164,739:
// 55 ms / 53 ms / 2.87 s) and ~80 µs per unit on a first, cold read. So at the limit a scan takes ~0.6–0.9 s
// warm and up to ~4 s cold — inside the 5 s timeout — and past it the timeout starts to win; a real
// archive of ~640,000 cost units (4.6 GB) timed out on a bare `count(*)` through the view. Below the limit
// no statement is refused at all, so a small instance keeps every shape it has today.
const LogQueryScanCostLimit = 50000

// logQueryScanCostLimit is the limit [OpenLogQuery] gives a querier; the Postgres tier lowers it so a
// fixture it can build in seconds is "large". Production never changes it.
var logQueryScanCostLimit float64 = LogQueryScanCostLimit

// logQuerySensitiveCatalogs are catalogs the role must NOT read; [VerifyLogQueryRole] asserts each.
var logQuerySensitiveCatalogs = []string{"pg_authid", "pg_statistic", "pg_statistic_ext_data", "pg_user_mapping",
	"pg_largeobject"}

// logQueryViewFormats are the two views, as `format()` strings taking the owner as `%1$L` — a LITERAL in
// the definition, so the views are the authority on whose rows they serve, and re-provisioning for
// another owner rewrites them.
//
// 🔴 `security_barrier`: without it the planner may push a caller's predicate below the owner filter
// and evaluate it — and raise its error, carrying a value — on another owner's row. The battery
// carries the leak, and shows it on a view with the option removed.
var logQueryViewFormats = []string{
	`CREATE VIEW ` + LogSessionsView + ` WITH (security_barrier = true) AS
		SELECT s.root AS session, s.host, s.runtime, s.cwd, s.first_prompt, s.first_at, s.last_at
		FROM transcript_sessions s
		WHERE s.owner = %1$L`,
	`CREATE VIEW ` + LogUnitsView + ` WITH (security_barrier = true) AS
		SELECT u.root AS session, u.stream, u.seq, u.unit, u.at, u.class, u.tool_name, u.call_id, u.text,
		       u.text_bytes, u.tsv_en
		FROM transcript_units u
		WHERE u.root IN (SELECT s.root FROM transcript_sessions s WHERE s.owner = %1$L)`,
}

// ErrLogQueryCredentials is a query DSN with no user or no password.
var ErrLogQueryCredentials = errors.New("pgstore: the query-role connection string names no user or no password")

// LogQueryDSNCredentials reads the user and password out of a libpq connection string — a
// `postgres://` URL or `key=value` pairs. Provisioning sets the role's password from it, so the ONE
// secret is the DSN and the two cannot drift.
func LogQueryDSNCredentials(dsn string) (user, password string, err error) {
	dsn = strings.TrimSpace(dsn)
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, perr := url.Parse(dsn)
		if perr != nil {
			return "", "", fmt.Errorf("pgstore: the query-role connection string is not a URL (not echoed — it carries a password)")
		}
		user = u.User.Username()
		password, _ = u.User.Password()
		q := u.Query()
		if v := q.Get("user"); v != "" {
			user = v
		}
		if v := q.Get("password"); v != "" {
			password = v
		}
	} else {
		kv, perr := parseKeyValueDSN(dsn)
		if perr != nil {
			return "", "", perr
		}
		user, password = kv["user"], kv["password"]
	}
	if user == "" || password == "" {
		return "", "", ErrLogQueryCredentials
	}
	return user, password, nil
}

// parseKeyValueDSN reads libpq's `key=value` form: values may be single-quoted, with `\'` and `\\`.
func parseKeyValueDSN(s string) (map[string]string, error) {
	out := map[string]string{}
	bad := errors.New("pgstore: the query-role connection string is malformed (not echoed — it carries a password)")
	i := 0
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') {
			i++
		}
		if i >= len(s) {
			return out, nil
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 {
			return nil, bad
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < len(s) && s[i] == ' ' {
			i++
		}
		var val strings.Builder
		if i < len(s) && s[i] == '\'' {
			i++
			for {
				if i >= len(s) {
					return nil, bad
				}
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					val.WriteByte(s[i+1])
					i += 2
					continue
				}
				i++
				if c == '\'' {
					break
				}
				val.WriteByte(c)
			}
		} else {
			for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\n' {
				if s[i] == '\\' && i+1 < len(s) {
					val.WriteByte(s[i+1])
					i += 2
					continue
				}
				val.WriteByte(s[i])
				i++
			}
		}
		out[key] = val.String()
	}
}

// LogQueryProvisioning is what [ProvisionLogQueryRole] makes.
type LogQueryProvisioning struct {
	// Role and Password are the query role's login (from the query DSN).
	Role, Password string
	// Owner is the ONE uploader key (`<kind>:<id>`) the views serve — `-worker-owner`.
	Owner string
	// MainRole is the role `cairn-ui` runs as, granted back every function revoked from PUBLIC. REQUIRED,
	// and it must be the OWNER of `schema_migrations` (the role that applied the schema), or provisioning
	// refuses, naming the owner.
	//
	// 🔴 THERE IS NO DEFAULT, AND THE ONE THERE WAS IS WHY (#328 audit round 1, measured on 18.6). It
	// defaulted to the provisioning connection's `session_user` — which this mode requires to be a
	// SUPERUSER, so the grant-back went to a role that never needed it, while a non-superuser `cairn-ui`
	// lost `set_config` (memo sends failed) and, on its next start, `pg_advisory_lock` (its migration
	// lock: `42501`, exit 78). The admin and the main role are different roles in exactly the deployment
	// this mode exists for, so no default can be right; the operator names it.
	MainRole string
}

// ErrLogQueryRoleTaken is a query role name that already exists and does NOT carry provisioning's own
// mark for this database: provisioning would rewrite it cluster-wide, so it refuses.
var ErrLogQueryRoleTaken = errors.New("pgstore: the query role already exists and was not created by the provisioning mode")

// ProvisionLogQueryRole is the OPERATOR MODE's work (`cairn-ui -provision-log-query-role`), run against
// the PRIMARY with an admin connection, in ONE transaction: it drops and recreates the two views for
// `p.Owner`, creates the role or repairs one IT created ([ErrLogQueryRoleTaken] for any other existing
// role), sets its role-level settings and grants, revokes TEMP and
// [logQueryDeniedFunctions] from PUBLIC and grants those functions back to the main role, and drops every
// role an earlier run created under ANOTHER name. Idempotent: every statement converges the database to
// the same state, so a weakened role is put back. A physical standby receives all of it by replication.
//
// 🔴 IT NEEDS A SUPERUSER, AND THAT IS CHECKED RATHER THAN ASSUMED: `CREATE ROLE`, `REVOKE … FROM PUBLIC`
// on `pg_catalog` functions (owned by the bootstrap superuser) and a role-level `temp_file_limit` all
// require one. Run by a role without it, nothing is changed. `cairn-ui` itself does NOT need to be one:
// at runtime it only verifies, and the revoked functions are granted back to its role.
//
// ⚠ THREE OF ITS STATEMENTS CHANGE THE DATABASE FOR EVERY ROLE: `TEMP` on the database, and EXECUTE on the
// deny list, are revoked from PUBLIC (PUBLIC's grant would otherwise reach the query role whatever is
// revoked from it directly), and `@@` is set NOT LEAKPROOF ([logQueryNotLeakproofFunctions] — Postgres's
// default, so that one only ever undoes a mark). Any non-superuser role other than the main one loses the
// first two. REVERSAL, on the primary, as a superuser:
//
//	DROP VIEW IF EXISTS log_units, log_sessions;
//	DROP OWNED BY <role>; DROP ROLE <role>;
//	GRANT TEMPORARY ON DATABASE <db> TO PUBLIC;
//	GRANT EXECUTE ON FUNCTION <each of logQueryDeniedFunctions, every overload> TO PUBLIC;
//
// (`SELECT format('GRANT EXECUTE ON FUNCTION %s TO PUBLIC', oid::regprocedure) FROM pg_proc WHERE
// pronamespace = 'pg_catalog'::regnamespace AND proname = ANY(<the list>)` prints the last line's
// statements.)
func ProvisionLogQueryRole(ctx context.Context, db *DB, p LogQueryProvisioning) error {
	if p.Role == "" || p.Password == "" || p.Owner == "" || p.MainRole == "" {
		return errors.New("pgstore: provisioning the query role needs a role, a password, an owner and the main role")
	}
	if p.MainRole == p.Role {
		return errors.New("pgstore: provisioning the query role: the query role cannot be the main role")
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	defer tx.Rollback()
	exec := func(what, query string, args ...any) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("pgstore: provisioning the query role: %s: %w", what, err)
		}
		return nil
	}
	// A statement assembled BY THE SERVER with `format(%I/%L)`, so no name or value is spliced here.
	execFormatted := func(what, format string, args ...any) error {
		var stmt string
		if err := tx.QueryRowContext(ctx, `SELECT format(`+format+`)`, args...).Scan(&stmt); err != nil {
			return fmt.Errorf("pgstore: provisioning the query role: %s: %w", what, err)
		}
		return exec(what, stmt)
	}
	column := func(query string, args ...any) ([]string, error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}
	var super, recovery bool
	if err := tx.QueryRowContext(ctx, `SELECT rolsuper, pg_is_in_recovery() FROM pg_roles WHERE rolname = current_user`).Scan(&super, &recovery); err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	if recovery {
		return errors.New("pgstore: provisioning the query role: this server is a STANDBY (pg_is_in_recovery); run the " +
			"provisioning mode against the PRIMARY — the standby receives the role by replication")
	}
	if !super {
		return errors.New("pgstore: provisioning the query role needs a SUPERUSER connection (CREATE ROLE, a role-level " +
			"temp_file_limit, and REVOKE on pg_catalog functions); this one is not, so nothing was changed")
	}
	// After the superuser check: provisioning revokes this very function from PUBLIC.
	if err := exec("the lock", `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey); err != nil {
		return err
	}
	mainRole := p.MainRole
	// 🔴 THE MAIN ROLE MUST BE THE ROLE `cairn-ui` RUNS AS, AND THAT IS CHECKED, NOT TRUSTED (#328 audit round
	// 2): naming an existing WRONG role (the admin) granted the revoked functions to it, and a non-superuser
	// `cairn-ui` then died 78/42501 on its migration lock. `cairn-ui` applies the schema as itself, so the
	// role that OWNS `schema_migrations` is the role it runs as; anything else is refused, naming the owner.
	var ledgerOwner sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT pg_get_userbyid(c.relowner) FROM pg_class c
		WHERE c.oid = to_regclass('schema_migrations')`).Scan(&ledgerOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("pgstore: provisioning the query role: reading the schema's owner: %w", err)
	}
	if !ledgerOwner.Valid {
		return fmt.Errorf("%w: there is no schema_migrations table; start cairn-ui against this database first, as "+
			"the role it runs as", ErrSchemaNotMigrated)
	}
	if ledgerOwner.String != mainRole {
		return fmt.Errorf("pgstore: provisioning the query role: the main role %q is not the role cairn-ui runs as — "+
			"schema_migrations is owned by %q, the role that applied the schema. Name that role as the main role. "+
			"Nothing was changed", mainRole, ledgerOwner.String)
	}
	// 🔴 NEVER TAKE OVER A ROLE THIS MODE DID NOT CREATE. Roles are CLUSTER-wide and the statements below
	// rewrite one (NOINHERIT, a connection limit, read-only defaults, a new password): a query DSN naming
	// `cairn-ui`'s own login, or any other role, was measured being rewritten and the run answering 0
	// (#328 audit round 1). An existing role is repaired only when it carries this mode's mark FOR THIS
	// DATABASE; anything else — unmarked, or another database's query role — is refused before any change.
	var exists, ours bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) > 0, coalesce(bool_or(shobj_description(oid, 'pg_authid') = $2 || current_database()), false)
		FROM pg_roles WHERE rolname = $1`, p.Role, logQueryRoleComment).Scan(&exists, &ours); err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	if exists && !ours {
		return fmt.Errorf("%w: %q has no `%s<this database>` comment, so it belongs to something else and rewriting it "+
			"would change it cluster-wide. Nothing was changed; name a NEW role in the query DSN", ErrLogQueryRoleTaken,
			p.Role, logQueryRoleComment)
	}
	// The views: DROPPED AND RECREATED every run, so a run for another owner rewrites them and a run after
	// a migration that had to drop them puts them back. The binding table an earlier build of this route
	// used is gone with them.
	if err := exec("drop the views", `DROP VIEW IF EXISTS `+LogUnitsView+`, `+LogSessionsView); err != nil {
		return err
	}
	if err := exec("drop the old binding table", `DROP TABLE IF EXISTS transcript_query_roles`); err != nil {
		return err
	}
	for i, f := range logQueryViewFormats {
		if err := execFormatted(fmt.Sprintf("view %d", i+1), quoteFormat(f)+`, $1::text`, p.Owner); err != nil {
			return err
		}
	}
	for _, sig := range logQueryNotLeakproofFunctions {
		// `sig` is a constant of this file, never input. Idempotent: NOT LEAKPROOF on an unmarked function
		// is a no-op, and on a marked one it removes the error oracle.
		if err := exec("clear "+sig+" leakproof", `ALTER FUNCTION pg_catalog.`+sig+` NOT LEAKPROOF`); err != nil {
			return err
		}
	}
	// Roles an earlier run created under another name: dropped, privileges first.
	stale, err := column(`SELECT rolname FROM pg_roles WHERE rolname <> $1
		AND shobj_description(oid, 'pg_authid') = $2 || current_database() ORDER BY 1`, p.Role, logQueryRoleComment)
	if err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: the stale roles: %w", err)
	}
	for _, old := range stale {
		if err := execFormatted("drop what "+old+" owns", `'DROP OWNED BY %I', $1::text`, old); err != nil {
			return err
		}
		if err := execFormatted("drop the role "+old, `'DROP ROLE %I', $1::text`, old); err != nil {
			return err
		}
	}
	if !exists {
		if err := execFormatted("create the role", `'CREATE ROLE %I', $1::text`, p.Role); err != nil {
			return err
		}
	}
	if err := execFormatted("the role's attributes",
		`'ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS CONNECTION LIMIT %s PASSWORD %L', $1::text, $2::int, $3::text`,
		p.Role, logQueryConnections, p.Password); err != nil {
		return err
	}
	if err := execFormatted("mark the role", `'COMMENT ON ROLE %I IS %L', $1::text, $2::text || current_database()`, p.Role, logQueryRoleComment); err != nil {
		return err
	}
	// Every membership the role holds is dropped: a member of `pg_read_server_files`, or of the main
	// role, could read files or `SET ROLE` its way out.
	revokes, err := column(`SELECT format('REVOKE %I FROM %I', g.rolname, $1::text)
		FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles r ON r.oid = m.member
		WHERE r.rolname = $1`, p.Role)
	if err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: its memberships: %w", err)
	}
	for _, s := range revokes {
		if err := exec("a membership", s); err != nil {
			return err
		}
	}
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	if err := execFormatted("reset the role's settings", `'ALTER ROLE %I RESET ALL', $1::text`, p.Role); err != nil {
		return err
	}
	for _, s := range []struct{ name, value string }{
		{"search_path", schema}, // the views' schema, and nothing else
		{"default_transaction_read_only", "on"},
		{"statement_timeout", fmt.Sprintf("%dms", LogQueryStatementTimeout.Milliseconds())},
		{"temp_file_limit", logQueryTempFileLimit},
		{"work_mem", logQueryWorkMem},
		{"lock_timeout", logQueryLockTimeout},
		{"idle_in_transaction_session_timeout", logQueryIdleTimeout},
	} {
		f := `'ALTER ROLE %I SET %s = %L', $1::text, $2::text, $3::text`
		if s.name == "search_path" {
			f = `'ALTER ROLE %I SET %s = %I', $1::text, $2::text, $3::text`
		}
		if err := execFormatted("the role's "+s.name, f, p.Role, s.name, s.value); err != nil {
			return err
		}
	}
	for _, step := range []struct{ what, format string }{
		{"TEMP on the database, from PUBLIC", `'REVOKE TEMPORARY ON DATABASE %I FROM PUBLIC', current_database()`},
		{"TEMP on the database, to the main role", `'GRANT TEMPORARY ON DATABASE %I TO %I', current_database(), $2::text`},
		{"everything on the database", `'REVOKE ALL ON DATABASE %I FROM %I', current_database(), $1::text`},
		{"CONNECT on the database", `'GRANT CONNECT ON DATABASE %I TO %I', current_database(), $1::text`},
		{"CREATE on the views' schema, from PUBLIC", `'REVOKE CREATE ON SCHEMA %I FROM PUBLIC', current_schema()`},
		{"everything on the views' schema", `'REVOKE ALL ON SCHEMA %I FROM %I', current_schema(), $1::text`},
		{"USAGE on the views' schema", `'GRANT USAGE ON SCHEMA %I TO %I', current_schema(), $1::text`},
		{"every table in the schema", `'REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM %I', current_schema(), $1::text`},
		{"every sequence in the schema", `'REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM %I', current_schema(), $1::text`},
		{"every function in the schema", `'REVOKE ALL ON ALL FUNCTIONS IN SCHEMA %I FROM %I', current_schema(), $1::text`},
		{"SELECT on the two views", `'GRANT SELECT ON %I, %I TO %I', '` + LogSessionsView + `', '` + LogUnitsView + `', $1::text`},
	} {
		if err := execFormatted(step.what, step.format+placeholderArgs(step.format), p.Role, mainRole); err != nil {
			return err
		}
	}
	sigs, err := column(`SELECT p.oid::regprocedure::text FROM pg_proc p
		WHERE p.pronamespace = 'pg_catalog'::regnamespace AND p.proname = ANY($1) ORDER BY 1`, pq.Array(logQueryDeniedFunctions))
	if err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: the denied functions: %w", err)
	}
	for _, sig := range sigs {
		// `sig` is `regprocedure`'s own rendering, read from the catalog; the role names go through `%I`.
		if err := execFormatted("EXECUTE on "+sig, `'REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC, %I', $1::text, $2::text`, sig, p.Role); err != nil {
			return err
		}
		if err := execFormatted("EXECUTE on "+sig+" for the main role", `'GRANT EXECUTE ON FUNCTION %s TO %I', $1::text, $2::text`, sig, mainRole); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// quoteFormat is `f` as a SQL string literal, for `format()`.
func quoteFormat(f string) string { return "'" + strings.ReplaceAll(f, "'", "''") + "'" }

// placeholderArgs is the tail every provisioning step's `format()` call ends with: both roles bound as
// ($1 = the query role, $2 = the main role), so each step names the one it needs and `format()` ignores
// the rest.
func placeholderArgs(string) string { return `, $1::text, $2::text` }

// VerifyLogQueryRole checks, ON THE QUERY ROLE'S OWN CONNECTION, that the role and its views are what
// provisioning made them, for `owner` — and answers an error naming every clause that does not hold.
// [OpenLogQuery] refuses to serve when it fails, so the guarantee in this file's header is CHECKED at
// startup rather than assumed of an operator: a role somebody later widened disables the verb.
//
// 🔴 IT WRITES NOTHING, so it runs unchanged on a hot standby — where `pg_is_in_recovery()` is true and
// every write is refused. Every clause is a catalog read or a privilege function.
func VerifyLogQueryRole(ctx context.Context, conn rowQuerier, owner string) error {
	var bad []string
	check := func(clause, query string, args ...any) {
		var ok bool
		if err := conn.QueryRowContext(ctx, query, args...).Scan(&ok); err != nil {
			bad = append(bad, clause+" (could not be checked: "+err.Error()+")")
			return
		}
		if !ok {
			bad = append(bad, clause)
		}
	}
	check("not a superuser and no CREATEROLE, CREATEDB, REPLICATION or BYPASSRLS",
		`SELECT NOT (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls) FROM pg_roles WHERE rolname = current_user`)
	check("logged in as itself (session_user = current_user)", `SELECT session_user = current_user`)
	check("a member of no role",
		`SELECT NOT EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.member WHERE r.rolname = current_user)`)
	check("no CREATE or TEMP on the database",
		`SELECT NOT has_database_privilege(current_database(), 'CREATE') AND NOT has_database_privilege(current_database(), 'TEMP')`)
	check("no CREATE on any schema", `SELECT NOT EXISTS (SELECT 1 FROM pg_namespace WHERE has_schema_privilege(oid, 'CREATE'))`)
	check("no privilege on any relation but SELECT on the two views",
		`SELECT coalesce(array_agg(c.relname::text ORDER BY c.relname) = ARRAY[$1, $2]::text[], false)
		 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
		   AND n.nspname NOT LIKE 'pg\_temp%' AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
		   AND (CASE WHEN c.relkind = 'S' THEN has_sequence_privilege(c.oid, 'USAGE, SELECT, UPDATE')
		             ELSE has_table_privilege(c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
		                  OR has_any_column_privilege(c.oid, 'SELECT, INSERT, UPDATE, REFERENCES') END)`,
		LogSessionsView, LogUnitsView)
	check("only SELECT on the two views, in the role's own schema, as security barriers",
		`SELECT count(*) = 2 FROM pg_class c
		 WHERE c.oid IN (to_regclass($1), to_regclass($2)) AND c.relkind = 'v'
		   AND c.relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema())
		   AND has_table_privilege(c.oid, 'SELECT')
		   AND NOT has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
		   AND coalesce((SELECT bool_and(o.option_value = 'true') FROM pg_options_to_table(c.reloptions) o
		                 WHERE o.option_name = 'security_barrier'), false)`,
		LogSessionsView, LogUnitsView)
	// 🔴 THE VIEWS ARE THE AUTHORITY on whose rows they serve, so the owner they were provisioned for is
	// read out of their DEFINITIONS and compared with the one this process serves: a provisioning for
	// another owner, or a view edited to filter on something else, disables the route.
	check("both views filter on this instance's owner, as a literal",
		`SELECT bool_and(strpos(pg_get_viewdef(to_regclass(v), false), 'owner = ' || quote_literal($1) || '::text') > 0)
		 FROM unnest(ARRAY[$2, $3]::text[]) v`, owner, LogSessionsView, LogUnitsView)
	check("none of the sensitive catalogs readable",
		`SELECT NOT EXISTS (SELECT 1 FROM unnest($1::text[]) t WHERE has_table_privilege('pg_catalog.' || t, 'SELECT'))`,
		pq.Array(logQuerySensitiveCatalogs))
	check("none of the denied functions executable, and every one of them found",
		`SELECT count(DISTINCT p.proname) = cardinality($1::text[]) AND NOT bool_or(has_function_privilege(p.oid, 'EXECUTE'))
		 FROM pg_proc p WHERE p.pronamespace = 'pg_catalog'::regnamespace AND p.proname = ANY($1)`,
		pq.Array(logQueryDeniedFunctions))
	check("no executable function outside the system schemas",
		`SELECT NOT EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		   AND has_schema_privilege(n.oid, 'USAGE') AND has_function_privilege(p.oid, 'EXECUTE'))`)
	check("default_transaction_read_only on", `SELECT current_setting('default_transaction_read_only') = 'on'`)
	check(fmt.Sprintf("a statement_timeout of at most %s", LogQueryStatementTimeout),
		`SELECT setting::bigint BETWEEN 1 AND $1 FROM pg_settings WHERE name = 'statement_timeout'`,
		LogQueryStatementTimeout.Milliseconds())
	check("a temp_file_limit of at most "+logQueryTempFileLimit,
		`SELECT setting::bigint BETWEEN 0 AND $1 FROM pg_settings WHERE name = 'temp_file_limit'`, logQueryTempFileLimitKB)
	if len(bad) > 0 {
		return fmt.Errorf("pgstore: the query role is not safe to serve — it does not hold: %s", strings.Join(bad, "; "))
	}
	return nil
}

// ServerIdentity is which Postgres server a connection reached: the cluster's `system_identifier` (shared
// by a primary and its PHYSICAL standbys) and whether it is in recovery (a standby). Two connections with
// the same pair reached the same server — or two standbys of one primary, which the main connection never
// is.
type ServerIdentity struct {
	SystemID   string
	InRecovery bool
}

// Same is whether `a` and `b` are the same server.
func (a ServerIdentity) Same(b ServerIdentity) bool {
	return a.SystemID == b.SystemID && a.InRecovery == b.InRecovery
}

// IdentityOf reads the server identity of `conn`. Both reads are PUBLIC on a default installation.
func IdentityOf(ctx context.Context, conn *sql.DB) (ServerIdentity, error) {
	var id ServerIdentity
	if err := conn.QueryRowContext(ctx, `SELECT system_identifier::text, pg_is_in_recovery() FROM pg_control_system()`).
		Scan(&id.SystemID, &id.InRecovery); err != nil {
		return id, fmt.Errorf("pgstore: reading the server's identity: %w", err)
	}
	return id, nil
}

// ErrOtherOwnersIndexed is the SQL route's single-owner precondition failing on the DATA: the transcript
// index holds a session another owner uploaded (#337 audit round 2, finding A).
var ErrOtherOwnersIndexed = errors.New("transcript_sessions holds owner(s) other than the provisioned one")

// RefuseOtherTranscriptOwners answers [ErrOtherOwnersIndexed] while `transcript_sessions` holds ANY row
// whose owner is not `owner` — the owner the query role's views are provisioned for.
//
// 🔴 WHY THE DATA, NOT THE FLAG. The EXPLAIN pre-flight ([tooBroad]) reads whole-table statistics, so it
// is safe only while every row in the table is the caller's own. `-transcript-single-user` does not make
// that true: a `-worker-owner` change, or a Backfill of an archive an earlier owner uploaded, indexes
// another owner's sessions under THEIR owner while the instance is still single-user. This check is the
// precondition ENFORCED. `transcript_units` needs no check of its own: it carries no owner column, and
// every unit references its session (`ON DELETE CASCADE`), so a foreign unit implies a foreign session.
//
// Cheap by construction: two `EXISTS` range probes on `transcript_sessions_owner_last_idx` (owner is its
// leading column), each stopping at its first row — `owner <> $1` would be a filter over a full scan.
// It runs on `conn`, the MAIN connection: the query role cannot read the base tables, and the primary
// sees a foreign row no later than a standby does.
func RefuseOtherTranscriptOwners(ctx context.Context, conn *sql.DB, owner string) error {
	if owner == "" {
		return errors.New("pgstore: the single-owner check needs the provisioned owner")
	}
	var other bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM transcript_sessions WHERE owner < $1)
		OR EXISTS (SELECT 1 FROM transcript_sessions WHERE owner > $1)`, owner).Scan(&other); err != nil {
		return fmt.Errorf("pgstore: reading the transcript index's owners: %w", err)
	}
	if other {
		return ErrOtherOwnersIndexed
	}
	return nil
}

// LogQuerier runs the SQL route's statements as the query role. It satisfies [transcript.Querier].
type LogQuerier struct {
	db     *sql.DB
	owner  string
	guards queryGuards
	// scanCostLimit is the EXPLAIN pre-flight's limit ([tooBroad]); 0 runs no pre-flight. Production is
	// [LogQueryScanCostLimit]. NOT one of [queryGuards]: it refuses no escape, it refuses a slow statement.
	scanCostLimit float64
}

var _ transcript.Querier = (*LogQuerier)(nil)

// queryGuards are the executor's own layers, NAMED so the escape battery can remove each one and watch
// which escapes it alone refuses. Production runs every one ([allGuards]); the role and the views are
// the other layers, and they live in the database.
type queryGuards struct {
	// wrap makes the statement a subquery of the executor's own SELECT.
	wrap bool
	// prepared sends it through the extended protocol (one Parse — one statement).
	prepared bool
	// readOnly opens the transaction READ ONLY.
	readOnly bool
	// rollback ends it with ROLLBACK, never COMMIT.
	rollback bool
	// timeout sets `statement_timeout` and `work_mem` for the transaction.
	timeout bool
}

var allGuards = queryGuards{wrap: true, prepared: true, readOnly: true, rollback: true, timeout: true}

// OpenLogQuery connects as the query role named by `dsn`, VERIFIES it ([VerifyLogQueryRole]), and
// answers for `owner`.
//
// 🔴 THE POOL KEEPS NO IDLE CONNECTION: every request gets a connection of its own, closed after it, so
// nothing a statement does to its session — a setting, a lock, a `LISTEN`, a temp object — reaches the
// next request. It costs one connection setup per query, which is an agent's rate, not a page's.
func OpenLogQuery(ctx context.Context, dsn, owner string) (*LogQuerier, error) {
	if dsn == "" {
		return nil, ErrNoDSN
	}
	pool, err := sql.Open(DriverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("pgstore: opening the query-role pool failed (the connection string is deliberately not echoed): %w", redact(err, dsn))
	}
	pool.SetMaxOpenConns(logQueryConnections)
	pool.SetMaxIdleConns(0)
	if err := pool.PingContext(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pgstore: the query role could not connect (the connection string is deliberately not echoed): %w", redact(err, dsn))
	}
	if err := VerifyLogQueryRole(ctx, pool, owner); err != nil {
		pool.Close()
		return nil, err
	}
	return &LogQuerier{db: pool, owner: owner, guards: allGuards, scanCostLimit: logQueryScanCostLimit}, nil
}

// Owner is the uploader key the views were verified to serve.
func (q *LogQuerier) Owner() string { return q.owner }

// Verify re-runs [VerifyLogQueryRole] for the querier's owner, every clause on ONE connection (the pool
// keeps none idle, so a check through the pool would set up a connection per clause). `cairn-ui` calls
// it while serving, so a role widened after the route came up is noticed without a reconnect.
func (q *LogQuerier) Verify(ctx context.Context) error {
	conn, err := q.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pgstore: the query role could not connect to re-verify: %w", err)
	}
	defer conn.Close()
	return VerifyLogQueryRole(ctx, conn, q.owner)
}

// rowQuerier is what [VerifyLogQueryRole] reads through: a pool or one connection.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ErrSchemaNotMigrated is [OpenForProvisioning] on a database this build has not migrated.
var ErrSchemaNotMigrated = errors.New("pgstore: the database's schema is not at this build's version")

// OpenForProvisioning connects for the provisioning mode WITHOUT MIGRATING, and refuses a database whose
// schema is not at exactly this build's version.
//
// 🔴 WHY NOT [Open]: Open MIGRATES, and the provisioning connection is a SUPERUSER — so any migration it
// applied would create SUPERUSER-OWNED tables that `cairn-ui`, running as its own role, could then not
// alter (#328 audit round 1). The schema is applied by `cairn-ui` itself, as the role it runs as; this
// mode only reads that it was.
func OpenForProvisioning(ctx context.Context, dsn string) (*DB, error) {
	if dsn == "" {
		return nil, ErrNoDSN
	}
	pool, err := sql.Open(DriverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("pgstore: opening the connection pool failed (the connection string is deliberately not echoed — it carries a password): %w", redact(err, dsn))
	}
	pool.SetMaxOpenConns(2)
	fail := func(err error) (*DB, error) { pool.Close(); return nil, err }
	if err := pool.PingContext(ctx); err != nil {
		return fail(fmt.Errorf("pgstore: the database did not answer a ping (the connection string is deliberately not echoed — it carries a password): %w", redact(err, dsn)))
	}
	var applied []int64
	var ledger bool
	if err := pool.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&ledger); err != nil {
		return fail(fmt.Errorf("pgstore: reading the schema version: %w", err))
	}
	if ledger {
		if err := pool.QueryRowContext(ctx, `SELECT coalesce(array_agg(version ORDER BY version), '{}') FROM schema_migrations`).
			Scan(pq.Array(&applied)); err != nil {
			return fail(fmt.Errorf("pgstore: reading the schema version: %w", err))
		}
	}
	known := knownVersions()
	same := len(applied) == len(known)
	for i := 0; same && i < len(known); i++ {
		same = applied[i] == int64(known[i])
	}
	if !same {
		return fail(fmt.Errorf("%w (applied %v, this build's %v). Start cairn-ui against this database first — AS THE "+
			"ROLE IT RUNS AS, so it applies the schema and owns the tables — then re-run the provisioning mode; this mode "+
			"never migrates, because its connection is a superuser's", ErrSchemaNotMigrated, applied, known))
	}
	return &DB{sql: pool}, nil
}

// Identity is the server the query connection reaches.
func (q *LogQuerier) Identity(ctx context.Context) (ServerIdentity, error) {
	return IdentityOf(ctx, q.db)
}

// Close closes the pool.
func (q *LogQuerier) Close() error { return q.db.Close() }

// trimStatement drops surrounding whitespace and ONE trailing `;` — the terminator a human types, which
// the subquery would otherwise refuse as a syntax error.
func trimStatement(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ";")
	return strings.TrimSpace(s)
}

// Query runs `stmt` as the query role. See this file's header for what that guarantees.
func (q *LogQuerier) Query(ctx context.Context, stmt string, maxRows, maxBytes int) (transcript.QueryAnswer, error) {
	var ans transcript.QueryAnswer
	stmt = trimStatement(stmt)
	if stmt == "" {
		return ans, &transcript.QueryRefusal{Message: "the statement is empty"}
	}
	if maxRows < 1 || maxBytes < 1 {
		return ans, errors.New("pgstore: a query needs a row cap and a byte cap")
	}
	g := q.guards
	conn, err := q.db.Conn(ctx)
	if err != nil {
		return ans, fmt.Errorf("pgstore: the query role's connection: %w", err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: g.readOnly})
	if err != nil {
		return ans, refusal(fmt.Errorf("pgstore: beginning the query transaction: %w", err))
	}
	defer tx.Rollback()
	if g.timeout {
		for _, set := range []string{
			fmt.Sprintf(`SET LOCAL statement_timeout = '%dms'`, logQueryTimeout.Milliseconds()),
			`SET LOCAL work_mem = '` + logQueryWorkMem + `'`,
		} {
			if _, err := tx.ExecContext(ctx, set); err != nil {
				return ans, fmt.Errorf("pgstore: the query transaction's settings: %w", err)
			}
		}
	}
	run := func(query string) (*sql.Rows, error) {
		if !g.prepared {
			// No arguments: `lib/pq` sends a SIMPLE query, which carries any number of statements.
			return tx.QueryContext(ctx, query)
		}
		st, err := tx.PrepareContext(ctx, query)
		if err != nil {
			return nil, err
		}
		// The statement is closed with the transaction.
		return st.QueryContext(ctx)
	}
	if g.wrap {
		// 🔴 THE PRE-FLIGHT RUNS ON THE SAME TRANSACTION, ROLE AND TIMEOUT AS THE STATEMENT, and EXPLAINs the
		// EXACT row statement [wrappedQuery] will run — never a reconstruction of it. A statement refused here
		// never ran. Only the wrapped path has it: the unwrapped one is the escape battery's weakened executor.
		if q.scanCostLimit > 0 {
			if err := preflight(run, rowsStatement(stmt, maxRows, maxBytes), q.scanCostLimit); err != nil {
				return transcript.QueryAnswer{}, refusal(err)
			}
		}
		ans, err = wrappedQuery(run, stmt, maxRows, maxBytes)
	} else {
		ans, err = rawQuery(run, stmt, maxRows)
	}
	if err != nil {
		return transcript.QueryAnswer{}, refusal(err)
	}
	if g.rollback {
		err = tx.Rollback()
	} else {
		err = tx.Commit()
	}
	if err != nil {
		return transcript.QueryAnswer{}, refusal(err)
	}
	return ans, nil
}

// refusal is a database error as the caller's refusal — its SQLSTATE and message — and anything else
// unchanged (a 500).
func refusal(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return &transcript.QueryRefusal{Code: string(pqErr.Code), Message: pqErr.Message}
	}
	return err
}

// wrappedQuery runs `stmt` as a subquery: once with `LIMIT 0` for its columns, then for its rows, each
// rendered by Postgres as JSON (`row_to_json`) with a running byte total — and a row past `maxBytes`
// arrives as NULL, so the listener never receives more than the cap plus one row's length field.
//
// The subquery's own ORDER BY is kept: the outer query numbers rows in the order the subquery yields
// them and returns them in that order.
func wrappedQuery(run func(string) (*sql.Rows, error), stmt string, maxRows, maxBytes int) (transcript.QueryAnswer, error) {
	var ans transcript.QueryAnswer
	rows, err := run("SELECT * FROM " + innerQuery(stmt) + " LIMIT 0")
	if err != nil {
		return ans, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		rows.Close()
		return ans, err
	}
	for _, ct := range types {
		ans.Columns = append(ans.Columns, transcriptwire.LogQueryColumn{Name: ct.Name(), Type: strings.ToLower(ct.DatabaseTypeName())})
	}
	if err := rows.Close(); err != nil {
		return ans, err
	}
	rows, err = run(rowsStatement(stmt, maxRows, maxBytes))
	if err != nil {
		return ans, err
	}
	defer rows.Close()
	for rows.Next() {
		var j sql.NullString
		var total int64
		if err := rows.Scan(&j, &total); err != nil {
			return ans, err
		}
		if len(ans.Rows) == maxRows {
			ans.TruncatedBy = transcriptwire.TruncatedByRows
			break
		}
		if !j.Valid {
			ans.TruncatedBy = transcriptwire.TruncatedByBytes
			break
		}
		values, err := orderedValues(j.String)
		if err != nil {
			return ans, err
		}
		if len(values) != len(ans.Columns) {
			return ans, fmt.Errorf("pgstore: a row rendered %d values for %d columns", len(values), len(ans.Columns))
		}
		ans.Rows = append(ans.Rows, values)
	}
	return ans, rows.Err()
}

// innerQuery is the caller's statement as the executor's subquery.
func innerQuery(stmt string) string { return "(\n" + stmt + "\n) AS cairn_query" }

// rowsStatement is the ONE statement that reads an answer's rows — run by [wrappedQuery], and EXPLAINed,
// byte for byte, by [preflight].
func rowsStatement(stmt string, maxRows, maxBytes int) string {
	return fmt.Sprintf(`SELECT CASE WHEN r.total <= %d THEN r.j END, r.total FROM (
	SELECT n.i, n.j, sum(octet_length(n.j)) OVER (ORDER BY n.i ROWS UNBOUNDED PRECEDING) AS total FROM (
		SELECT row_number() OVER () AS i, row_to_json(cairn_query)::text AS j FROM %s LIMIT %d
	) AS n
) AS r ORDER BY r.i`, maxBytes, innerQuery(stmt), maxRows+1)
}

// preflight EXPLAINs `rowsQuery` (no ANALYZE: nothing runs) and answers a [transcript.QueryRefusal] of kind
// [transcriptwire.ErrorQueryTooBroad] when [tooBroad] says its plan reads the whole of a large units table.
// A statement the planner refuses (a syntax error, a permission) answers that error, exactly as running it
// would.
func preflight(run func(string) (*sql.Rows, error), rowsQuery string, limit float64) error {
	rows, err := run("EXPLAIN (FORMAT JSON) " + rowsQuery)
	if err != nil {
		return err
	}
	defer rows.Close()
	var plan []byte
	for rows.Next() {
		var line []byte
		if err := rows.Scan(&line); err != nil {
			return err
		}
		plan = append(plan, line...)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cost, broad, err := tooBroad(plan, limit)
	if err != nil {
		return fmt.Errorf("pgstore: reading the query's plan: %w", err)
	}
	if broad {
		return &transcript.QueryRefusal{Kind: transcriptwire.ErrorQueryTooBroad, Message: tooBroadMessage(cost, limit)}
	}
	return nil
}

// tooBroadMessage is the pre-flight's refusal. 🔴 IT IS THE STEERING: the eval's agents ignored the same
// advice in tool text, and an error naming the remedy at the moment of failure is what this route has
// left. Every remedy it names was MEASURED to plan without a sequential scan of the units table (the
// Postgres tier's `TestThePreflight…` pins each shape); one that does not would turn a refusal into a loop.
// That is why `tsv_en @@` is NOT offered as a remedy: `@@` is not leakproof, so through the barrier an
// unbounded one scans and is itself refused (the tier pins that too). Word search over everything is
// `cairn log search`, which reads the index outside these views. A session set picked out THROUGH
// `log_sessions` (`session IN (SELECT …)`, a join) plans as a semi/hash join over a units scan and is
// refused (audit #337 round 1, F4), so the message says to list the ids literally — a two-step lookup.
func tooBroadMessage(cost, limit float64) string {
	return fmt.Sprintf("refused before running: the plan reads EVERY stored unit (a sequential scan of log_units, "+
		"estimated cost %.0f, limit %.0f, that the planner does not expect to stop early), which the %s timeout "+
		"cuts before it answers. Narrow it so an index serves it: "+
		"a time range on at (WHERE at >= now() - interval '7 days') "+
		"or a session (WHERE session = '…'). "+
		"A session set chosen through a subquery or join on log_sessions is NOT a bound (the plan still scans "+
		"every unit): list the session ids literally (WHERE session IN ('…', '…')). "+
		"No index serves a text match here (LIKE/ILIKE/~ on text, to_tsvector(text) or tsv_en @@), so it needs "+
		"one of those bounds. To find words across the whole archive, use `cairn log search`.",
		cost, limit, LogQueryStatementTimeout)
}

// unitsTable is the base relation `log_units` reads — the ONE table a scan of which the pre-flight refuses.
const unitsTable = "transcript_units"

// planNode is the part of one `EXPLAIN (FORMAT JSON)` node the rule reads.
type planNode struct {
	NodeType     string     `json:"Node Type"`
	RelationName string     `json:"Relation Name"`
	TotalCost    float64    `json:"Total Cost"`
	Plans        []planNode `json:"Plans"`
}

// tooBroad is THE RULE, decided from the plan alone. The statement is refused iff BOTH:
//
//   - some node of its plan is a `Seq Scan` of [unitsTable] (parallel or not — Postgres spells both `Seq
//     Scan` in JSON, with `Parallel Aware`) whose own estimated `Total Cost` exceeds `limit` — the units
//     table is LARGE and this plan reads it from end to end; and
//   - the plan's ROOT `Total Cost` exceeds `limit` too — the planner does NOT expect the read to stop early.
//
// It answers the largest such scan's cost.
//
// 🔴 WHY THE SCAN'S OWN COST: a scan node's cost is not discounted by a LIMIT above it. It is `pages ×
// seq_page_cost + rows × (cpu_tuple_cost + its filter's cost)` — on the default settings roughly the
// table's PAGES, i.e. its SIZE. So a small instance, where a scan is the right plan, is never refused,
// whatever the statement.
//
// 🔴 WHY THE ROOT'S COST AS WELL — the first draft refused on the scan alone, and was measured WRONG. The
// executor wraps every statement in `LIMIT <rows+1>`, and under a LIMIT the planner picks a sequential scan
// that it expects to FILL the limit early: rows of a word in most units (`ILIKE '%gamma%'` in the Postgres
// tier's fixture, PostgreSQL 18.6) answer at the row cap in milliseconds, and refusing them refused a
// statement that never risked the timeout. The root's cost carries the planner's discount: a scan it expects to stop early costs a FRACTION at the
// root, while one it expects to finish (a rare `ILIKE` match, a `count(*)`, an `ORDER BY` over the scan)
// costs at least the whole scan there.
//
// ⚠ WHAT IT DOES NOT SEE: the planner's estimate is the input, so a statement it wrongly expects to stop
// early (a pattern it thinks common that is rare) is admitted and meets the statement timeout instead; and
// an INDEX scan repeated per outer row (a nested loop over every session) can read every unit while no node
// is a sequential scan. The timeout bounds both. The eval's timeouts were whole-table scans.
//
// ⚠ AND WHAT IT REFUSES THAT USED TO ANSWER: the planner gives every `LIKE '%…%'` the same low match
// estimate, so the root is never discounted for one, and an unbounded `ILIKE` whose matches would have
// filled the row cap early (measured, 8–43 ms before) is refused with the rare one that reads everything.
// That is the design (an unbounded text match on a large archive is refused); the remedies still answer.
func tooBroad(planJSON []byte, limit float64) (float64, bool, error) {
	var top []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &top); err != nil {
		return 0, false, err
	}
	if len(top) != 1 || top[0].Plan.NodeType == "" {
		return 0, false, fmt.Errorf("EXPLAIN answered %d plans, want one", len(top))
	}
	worst, found := 0.0, false
	var walk func(n planNode)
	walk = func(n planNode) {
		if n.NodeType == "Seq Scan" && n.RelationName == unitsTable && n.TotalCost > limit {
			found = true
			worst = max(worst, n.TotalCost)
		}
		for _, c := range n.Plans {
			walk(c)
		}
	}
	walk(top[0].Plan)
	if !found || top[0].Plan.TotalCost <= limit {
		return 0, false, nil
	}
	return worst, true, nil
}

// orderedValues is a `row_to_json` object's values in column order — by position, so two columns of
// one name are two values.
func orderedValues(object string) ([]transcriptwire.RawJSON, error) {
	dec := json.NewDecoder(strings.NewReader(object))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("pgstore: a row did not render as a JSON object")
	}
	var out []transcriptwire.RawJSON
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, transcriptwire.RawJSON(bytes.Clone(v)))
	}
	return out, nil
}

// rawQuery runs `stmt` as written — reached ONLY with the wrap guard removed, which is the escape
// battery's weakened executor — and renders every value as a JSON string.
func rawQuery(run func(string) (*sql.Rows, error), stmt string, maxRows int) (transcript.QueryAnswer, error) {
	var ans transcript.QueryAnswer
	rows, err := run(stmt)
	if err != nil {
		return ans, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return ans, err
	}
	for _, c := range cols {
		ans.Columns = append(ans.Columns, transcriptwire.LogQueryColumn{Name: c})
	}
	for rows.Next() {
		if len(ans.Rows) == maxRows {
			ans.TruncatedBy = transcriptwire.TruncatedByRows
			break
		}
		cells := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return ans, err
		}
		row := make([]transcriptwire.RawJSON, len(cols))
		for i, c := range cells {
			if c.Valid {
				b, _ := json.Marshal(c.String)
				row[i] = b
			}
		}
		ans.Rows = append(ans.Rows, row)
	}
	return ans, rows.Err()
}
