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
// 🔴 THE GUARANTEE, AS IMPLEMENTED. A statement run here:
//   - reads rows of the two views [LogSessionsView] and [LogUnitsView] and nothing else outside the
//     system catalogs — the role holds SELECT on those two views, USAGE on their schema, and no other
//     table, sequence, column or schema privilege ([VerifyLogQueryRole] refuses to enable the route
//     otherwise, so a later stray GRANT disables the verb rather than widening it);
//   - sees only rows of sessions uploaded by the ONE owner the role is bound to: each view filters on
//     `transcript_query_roles`, keyed on `current_user`, and is a SECURITY BARRIER, so no expression of
//     the caller's that is not leakproof is evaluated on a row the filter rejects;
//   - cannot change who it is or what it may do: the role is a member of no role, is not a superuser,
//     cannot create anything (no CREATE on the database or any schema, no TEMP), and `set_config`,
//     the advisory-lock family, `pg_notify`, the two backend-signalling functions and the five
//     dynamic-SQL XML functions are not executable by it ([logQueryDeniedFunctions]);
//   - runs in a READ ONLY transaction that is always ROLLED BACK, under `statement_timeout`
//     ([LogQueryStatementTimeout]), `work_mem` and a role-level `temp_file_limit`, on a connection
//     opened for this request and closed after it — so no setting, lock, `LISTEN` or temp object
//     survives the request;
//   - is a subquery of the executor's own SELECT, sent through the extended protocol (one Parse), so a
//     second statement, a utility statement and a data-modifying CTE are syntax errors;
//   - answers at most `maxRows` rows and `maxBytes` bytes of row JSON, both cut by the statement itself.
//
// ⚠ WHAT IT DOES NOT CLAIM. The role can read the system catalogs PUBLIC can read: table and column
// NAMES, function definitions, settings, and per-table statistics such as `pg_class.reltuples` — on a
// single-user instance those describe the owner's own data. `pg_stats` is filtered to tables the role
// can SELECT (none of the base tables), and `pg_statistic`/`pg_authid` are refused. It can call the
// volatile catalog functions not on the deny list (`pg_sleep` among them — the timeout is what bounds
// it). Narrowing the catalog further needs per-object REVOKEs from PUBLIC that affect every role in
// the database, and is not done. And full-text matching through a view cannot use the text index
// (`@@` is not leakproof, so the barrier evaluates it after the owner filter): SQL is for structure
// and aggregates; `cairn log search` is the text search.

// The two views the query role may read, and the table binding each role to its owner.
const (
	LogSessionsView = "log_sessions"
	LogUnitsView    = "log_units"
	logQueryRoles   = "transcript_query_roles"
)

// The query route's bounds inside the database.
const (
	// LogQueryStatementTimeout bounds one statement (§3.3 proposes 5 s). Set per transaction AND as
	// the role's default, so the role layer alone still bounds a statement.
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
//   - `query_to_xml` and its siblings run a query STRING through SPI — a second statement the
//     subquery wrapper never parsed.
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
	"pg_logical_emit_message",
}

// logQuerySensitiveCatalogs are catalogs the role must NOT read; [VerifyLogQueryRole] asserts each.
var logQuerySensitiveCatalogs = []string{"pg_authid", "pg_statistic", "pg_statistic_ext_data", "pg_user_mapping",
	"pg_largeobject"}

// logQueryViewSQL is the two views and the binding table, created by [ProvisionLogQueryRole].
//
// 🔴 `current_user` IN A VIEW IS THE INVOKER, NOT THE VIEW'S OWNER: a view checks the underlying tables'
// privileges as its owner, but evaluates `current_user` in the caller's session. The binding is keyed on
// it, and the role cannot change it (see the package comment above).
//
// 🔴 `security_barrier`: without it the planner may push a caller's predicate below the owner filter
// and evaluate it — and raise its error, carrying a value — on another owner's row. The battery
// carries the leak, and shows it on a view with the option removed.
var logQueryViewSQL = []string{
	`CREATE TABLE IF NOT EXISTS ` + logQueryRoles + ` (
		role_name TEXT PRIMARY KEY,
		owner     TEXT NOT NULL
	)`,
	`CREATE OR REPLACE VIEW ` + LogSessionsView + ` WITH (security_barrier = true) AS
		SELECT s.root AS session, s.host, s.runtime, s.cwd, s.first_prompt, s.first_at, s.last_at
		FROM transcript_sessions s
		WHERE s.owner = (SELECT r.owner FROM ` + logQueryRoles + ` r WHERE r.role_name = current_user::text)`,
	`CREATE OR REPLACE VIEW ` + LogUnitsView + ` WITH (security_barrier = true) AS
		SELECT u.root AS session, u.stream, u.seq, u.unit, u.at, u.class, u.tool_name, u.call_id, u.text,
		       u.text_bytes, u.tsv_en
		FROM transcript_units u
		WHERE u.root IN (SELECT s.root FROM transcript_sessions s
		                 WHERE s.owner = (SELECT r.owner FROM ` + logQueryRoles + ` r WHERE r.role_name = current_user::text))`,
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

// ProvisionLogQueryRole creates or repairs the query role `role` — password `password`, bound to
// `owner` — and the two views, in ONE transaction. Idempotent: every statement converges the role to
// the same state, so a weakened role is put back.
//
// 🔴 IT NEEDS A SUPERUSER, AND THAT IS CHECKED RATHER THAN ASSUMED: `CREATE ROLE`, `REVOKE … FROM
// PUBLIC` on `pg_catalog` functions (owned by the bootstrap superuser) and a role-level
// `temp_file_limit` all require one. Run by a role without it, the transaction fails at the first
// such statement and nothing is changed — `cmd/cairn-ui` then refuses to start, naming this.
//
// ⚠ TWO OF ITS STATEMENTS CHANGE THE DATABASE FOR EVERY ROLE, NOT JUST THIS ONE: `TEMP` on the
// database, and EXECUTE on [logQueryDeniedFunctions], are revoked from PUBLIC (PUBLIC's grant would
// otherwise reach the role whatever is revoked from it directly). A superuser is unaffected; any other
// non-superuser role in this database loses them.
func ProvisionLogQueryRole(ctx context.Context, db *DB, role, password, owner string) error {
	if role == "" || password == "" || owner == "" {
		return errors.New("pgstore: provisioning the query role needs a role, a password and an owner")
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
	var super bool
	if err := tx.QueryRowContext(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&super); err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	if !super {
		return errors.New("pgstore: provisioning the query role needs the main database role to be a SUPERUSER " +
			"(CREATE ROLE, a role-level temp_file_limit, and REVOKE on pg_catalog functions); it is not, so nothing was changed")
	}
	// After the superuser check, which is what reaches a refusal: provisioning revokes this very function
	// from PUBLIC, so a non-superuser could not take it on a database provisioned before.
	if err := exec("the lock", `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey); err != nil {
		return err
	}
	for i, stmt := range logQueryViewSQL {
		if err := exec(fmt.Sprintf("view statement %d", i+1), stmt); err != nil {
			return err
		}
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	if !exists {
		if err := execFormatted("create the role", `'CREATE ROLE %I', $1::text`, role); err != nil {
			return err
		}
	}
	if err := execFormatted("the role's attributes",
		`'ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS CONNECTION LIMIT %s PASSWORD %L', $1::text, $2::int, $3::text`,
		role, logQueryConnections, password); err != nil {
		return err
	}
	// Every membership the role holds is dropped: a member of `pg_read_server_files`, or of the main
	// role, could read files or `SET ROLE` its way out.
	rows, err := tx.QueryContext(ctx, `SELECT format('REVOKE %I FROM %I', g.rolname, $1::text)
		FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles r ON r.oid = m.member
		WHERE r.rolname = $1`, role)
	if err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: its memberships: %w", err)
	}
	var revokes []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return err
		}
		revokes = append(revokes, s)
	}
	rows.Close()
	for _, s := range revokes {
		if err := exec("a membership", s); err != nil {
			return err
		}
	}
	settings := []struct{ name, value string }{
		{"search_path", ""}, // filled below: the views' schema, and nothing else
		{"default_transaction_read_only", "on"},
		{"statement_timeout", fmt.Sprintf("%dms", LogQueryStatementTimeout.Milliseconds())},
		{"temp_file_limit", logQueryTempFileLimit},
		{"work_mem", logQueryWorkMem},
		{"lock_timeout", logQueryLockTimeout},
		{"idle_in_transaction_session_timeout", logQueryIdleTimeout},
	}
	if err := execFormatted("reset the role's settings", `'ALTER ROLE %I RESET ALL', $1::text`, role); err != nil {
		return err
	}
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: %w", err)
	}
	settings[0].value = schema
	for _, s := range settings {
		f := `'ALTER ROLE %I SET %s = %L', $1::text, $2::text, $3::text`
		if s.name == "search_path" {
			f = `'ALTER ROLE %I SET %s = %I', $1::text, $2::text, $3::text`
		}
		if err := execFormatted("the role's "+s.name, f, role, s.name, s.value); err != nil {
			return err
		}
	}
	for _, step := range []struct{ what, format string }{
		{"TEMP on the database, from PUBLIC", `'REVOKE TEMPORARY ON DATABASE %I FROM PUBLIC', current_database()`},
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
		args := []any{}
		if strings.Contains(step.format, "$1") {
			args = append(args, role)
		}
		if err := execFormatted(step.what, step.format, args...); err != nil {
			return err
		}
	}
	fns, err := tx.QueryContext(ctx, `SELECT p.oid::regprocedure::text FROM pg_proc p
		WHERE p.pronamespace = 'pg_catalog'::regnamespace AND p.proname = ANY($1) ORDER BY 1`, pq.Array(logQueryDeniedFunctions))
	if err != nil {
		return fmt.Errorf("pgstore: provisioning the query role: the denied functions: %w", err)
	}
	var sigs []string
	for fns.Next() {
		var s string
		if err := fns.Scan(&s); err != nil {
			fns.Close()
			return err
		}
		sigs = append(sigs, s)
	}
	fns.Close()
	for _, sig := range sigs {
		// `sig` is `regprocedure`'s own rendering (`pg_catalog.set_config(text,text,boolean)`), read from
		// the catalog; the role name goes through `%I`.
		if err := execFormatted("EXECUTE on "+sig, `'REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC, %I', $1::text, $2::text`, sig, role); err != nil {
			return err
		}
	}
	// Exactly ONE role is bound: a role provisioned under an earlier name stops seeing any row.
	if err := exec("unbind other roles", `DELETE FROM `+logQueryRoles+` WHERE role_name <> $1`, role); err != nil {
		return err
	}
	if err := exec("bind the role to its owner", `INSERT INTO `+logQueryRoles+` (role_name, owner) VALUES ($1, $2)
		ON CONFLICT (role_name) DO UPDATE SET owner = EXCLUDED.owner`, role, owner); err != nil {
		return err
	}
	return tx.Commit()
}

// VerifyLogQueryRole checks, ON THE QUERY ROLE'S OWN CONNECTION, that the role is what provisioning made
// it — and answers an error naming every clause that does not hold. [OpenLogQuery] refuses to serve
// when it fails, so the guarantee in this file's header is CHECKED at startup rather than assumed of an
// operator: a role somebody later widened disables the verb.
func VerifyLogQueryRole(ctx context.Context, conn *sql.DB) error {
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
	check("only SELECT on the two views, in the role's own schema",
		`SELECT count(*) = 2 FROM pg_class c
		 WHERE c.oid IN (to_regclass($1), to_regclass($2)) AND c.relkind = 'v'
		   AND c.relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema())
		   AND has_table_privilege(c.oid, 'SELECT')
		   AND NOT has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
		   AND coalesce((SELECT bool_and(o.option_value = 'true') FROM pg_options_to_table(c.reloptions) o
		                 WHERE o.option_name = 'security_barrier'), false)`,
		LogSessionsView, LogUnitsView)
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

// LogQuerier runs the SQL route's statements as the query role. It satisfies [transcript.Querier].
type LogQuerier struct {
	db     *sql.DB
	owner  string
	guards queryGuards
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
	if err := VerifyLogQueryRole(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &LogQuerier{db: pool, owner: owner, guards: allGuards}, nil
}

// Owner is the uploader key the role is bound to.
func (q *LogQuerier) Owner() string { return q.owner }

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
	inner := "(\n" + stmt + "\n) AS cairn_query"
	rows, err := run("SELECT * FROM " + inner + " LIMIT 0")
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
	rows, err = run(fmt.Sprintf(`SELECT CASE WHEN r.total <= %d THEN r.j END, r.total FROM (
	SELECT n.i, n.j, sum(octet_length(n.j)) OVER (ORDER BY n.i ROWS UNBOUNDED PRECEDING) AS total FROM (
		SELECT row_number() OVER () AS i, row_to_json(cairn_query)::text AS j FROM %s LIMIT %d
	) AS n
) AS r ORDER BY r.i`, maxBytes, inner, maxRows+1))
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
