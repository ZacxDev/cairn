//go:build pgtest

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/control"
	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/redact"
	"github.com/ZacxDev/cairn/internal/transcript/archive"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
	"github.com/ZacxDev/cairn/internal/worker"
)

// THE L2 SQL ROUTE on the real binary (Phase 2 of the v1 event-log plan): what no package test can see
// is `main`'s wiring — the query role PROVISIONED through the main connection, verified, and handed to
// the read side only on a single-user instance. Everything is SYNTHETIC.

func hexToken(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// freshDatabaseDSN is the tier's DSN pointed at a DATABASE created for this test and dropped after it.
//
// 🔴 A DATABASE, NOT `schemaDSN`'s SCHEMA: provisioning the query role revokes `TEMP` and EXECUTE on
// several functions from PUBLIC, database-wide, and that must not leak into the shared tier database
// (`internal/pgstore`'s rig says why the same way).
func freshDatabaseDSN(t *testing.T) (string, func(role string)) {
	t.Helper()
	base := requirePgtestDSN(t)
	admin, err := sql.Open(pgstore.DriverName, base)
	if err != nil {
		t.Fatalf("could not vouch: %v", err)
	}
	name := "cq_ui_" + hexToken(t, 5)
	if _, err := admin.Exec(`CREATE DATABASE ` + name); err != nil {
		admin.Close()
		t.Fatalf("could not vouch: creating a database: %v", err)
	}
	var roles []string
	t.Cleanup(func() {
		defer admin.Close()
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`); err != nil {
			t.Logf("leaked database %s: %v", name, err)
		}
		for _, r := range roles {
			_, _ = admin.Exec(`DROP ROLE IF EXISTS ` + r)
		}
	})
	dsn := base + " dbname=" + name
	if strings.HasPrefix(base, "postgres://") || strings.HasPrefix(base, "postgresql://") {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		dsn = u.String()
	}
	return dsn, func(role string) { roles = append(roles, role) }
}

func asRole(dsn, role, password string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, _ := url.Parse(dsn)
		u.User = url.UserPassword(role, password)
		return u.String()
	}
	return dsn + " user=" + role + " password=" + password
}

// runProvisionMode runs `cairn-ui -provision-log-query-role` and answers its exit code and output (stdout,
// then stderr). `mainRole` "" omits `-log-query-main-role`.
func runProvisionMode(t *testing.T, adminDSN, queryDSN, owner, mainRole string) (int, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	args := []string{"-" + flagProvisionLogQuery, "-db-dsn", adminDSN, "-worker-owner", owner}
	if mainRole != "" {
		args = append(args, "-"+flagLogQueryMainRole, mainRole)
	}
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Env = []string{reexecEnv + "=1", EnvUILogQueryDSN + "=" + queryDSN}
	stdout := &syncBuffer{}
	c := startChild(t, cmd, cancel, stdout, &syncBuffer{})
	code := c.exit(t)
	return code, stdout.String() + c.out.String()
}

// migrateAs applies the schema to `dsn` the way `cairn-ui` does at startup — as `dsn`'s own user — and
// answers that user, the main role a provisioning run names.
func migrateAs(t *testing.T, dsn string) string {
	t.Helper()
	db, err := pgstore.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("migrating: %v", err)
	}
	defer db.Close()
	var user string
	if err := db.SQL().QueryRow(`SELECT current_user`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	return user
}

// TestTheProvisioningModeIsIdempotentAndDropsItsOldRoles — the operator mode on the real binary: run twice
// it exits 0 both times and leaves one marked role; run for a role of ANOTHER name it drops the first.
// Without an owner it refuses (78) and creates nothing.
func TestTheProvisioningModeIsIdempotentAndDropsItsOldRoles(t *testing.T) {
	dsn, dropRole := freshDatabaseDSN(t)
	first, second, password := "cq_ui_a_"+hexToken(t, 4), "cq_ui_b_"+hexToken(t, 4), hexToken(t, 16)
	dropRole(first)
	dropRole(second)
	owner := worker.Owner{Kind: control.KindUser, ID: capiWriter}.String()
	mainRole := migrateAs(t, dsn)
	db, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	roles := func() []string {
		rows, err := db.Query(`SELECT rolname FROM pg_roles WHERE rolname IN ($1, $2) ORDER BY 1`, first, second)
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
	if code, out := runProvisionMode(t, dsn, asRole(dsn, first, password), "", mainRole); code != exitConfig || !strings.Contains(out, "-worker-owner") {
		t.Fatalf("without an owner: exit %d:\n%s", code, out)
	}
	if got := roles(); len(got) != 0 {
		t.Fatalf("a refused run created %v", got)
	}
	for i := 0; i < 2; i++ {
		if code, out := runProvisionMode(t, dsn, asRole(dsn, first, password), owner, mainRole); code != 0 || !strings.Contains(out, "provisioned the query role") {
			t.Fatalf("run %d: exit %d:\n%s", i+1, code, out)
		} else if strings.Contains(out, password) {
			t.Fatalf("the mode's output carries the password")
		}
	}
	if got := roles(); len(got) != 1 || got[0] != first {
		t.Fatalf("after two runs: roles %v, want only %s", got, first)
	}
	if code, out := runProvisionMode(t, dsn, asRole(dsn, second, password), owner, mainRole); code != 0 {
		t.Fatalf("a run under a new name: exit %d:\n%s", code, out)
	}
	if got := roles(); len(got) != 1 || got[0] != second {
		t.Fatalf("after a run under a new name: roles %v, want only %s (the old one dropped)", got, second)
	}
}

// sqlWorld is a single-user instance's inputs: a fresh database, one stored session of the owner's, a
// worker token file, and a query role's name and password (NOT provisioned).
type sqlWorld struct {
	journal, dsn, dir, tokens string
	role, password            string
	// mainRole is the user `cairn-ui` runs as (the DSN's), which applied the schema.
	mainRole string
	owner    worker.Owner
}

func newSQLWorld(t *testing.T) sqlWorld {
	t.Helper()
	journal, _ := memoJournal(t)
	dsn, dropRole := freshDatabaseDSN(t)
	w := sqlWorld{journal: journal, dsn: dsn, dir: t.TempDir(), role: "cq_ui_role_" + hexToken(t, 4),
		password: hexToken(t, 16), owner: worker.Owner{Kind: control.KindUser, ID: capiWriter}}
	dropRole(w.role)
	w.mainRole = migrateAs(t, dsn)
	red, err := redact.New(redact.SelfTestKey(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := archive.Open(archive.Config{Dir: w.dir, Retention: 90 * 24 * time.Hour, Quota: 1 << 30, Recheck: red})
	if err != nil {
		t.Fatal(err)
	}
	rec := `{"type":"user","timestamp":"2000-01-02T03:04:05Z","cwd":"/work/alpha","message":{"role":"user","content":"count the zircon ledgers"}}`
	if _, err := a.AppendRecords(archive.Uploader{Owner: w.owner.String(), Host: "host-a"},
		archive.Upload{Root: "s-sql-0001", Runtime: "claude", From: "", To: "1"}, "main", []archive.Record{{Src: "0", Rec: []byte(rec)}}); err != nil {
		t.Fatal(err)
	}
	w.tokens = filepath.Join(t.TempDir(), "worker-tokens")
	if err := os.WriteFile(w.tokens, []byte(worker.NewTokenRow(worker.KindCapture, w.owner, "host-a", childCaptureToken).String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

// child starts `cairn-ui` over the world with the SQL gate re-verifying every 100 ms, `queryDSN` as the
// query role's connection string, and `extra` flags.
func (w sqlWorld) child(t *testing.T, queryDSN string, singleUser bool, extra ...string) *presenceChild {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	args := []string{"-control-journal", w.journal, "-db-dsn", w.dsn, "-store", t.TempDir(),
		"-token-file", filepath.Join(t.TempDir(), "absent-token"), "-host", "127.0.0.1", "-port", "0",
		"-client-api-addr", "127.0.0.1:0", "-worker-addr", "127.0.0.1:0", "-worker-tokens", w.tokens,
		"-worker-owner", w.owner.String(), "-transcript-dir", w.dir, "-transcript-retention", "90d",
		"-transcript-quota", "1GiB", "-log-query-dsn", queryDSN}
	if singleUser {
		args = append(args, "-transcript-single-user")
	}
	cmd := exec.CommandContext(ctx, self, append(args, extra...)...)
	cmd.Env = []string{reexecEnv + "=1", testLogQueryRetryEnv + "=100ms"}
	c := startChild(t, cmd, cancel, &syncBuffer{}, &syncBuffer{})
	c.serving(t)
	return c
}

var anyClientAPI = regexp.MustCompile(`client API on (127\.0\.0\.1:\d+) \((\d+) route\(s\), machine tokens only\)`)

// base is the child's client listener and the number of routes it announces.
func base(t *testing.T, c *presenceChild) (string, string) {
	t.Helper()
	m := anyClientAPI.FindStringSubmatch(c.out.String())
	if m == nil {
		t.Fatalf("no client listener announced:\n%s", c.out.String())
	}
	return "http://" + m[1], m[2]
}

func sqlCall(t *testing.T, base, stmt string) wire {
	t.Helper()
	return call(t, base, http.MethodGet, transcriptwire.LogPathPrefix+transcriptwire.RouteLogQuery+"?"+
		url.Values{transcriptwire.ParamSQL: {stmt}}.Encode(), capiTokAgentA, "")
}

// until polls `f` for up to 30 s and answers its last value.
func until(f func() wire, ok func(wire) bool) wire {
	var got wire
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if got = f(); ok(got) {
			break
		}
	}
	return got
}

func unavailable(reason string) func(wire) bool {
	return func(w wire) bool {
		return w.status == http.StatusServiceUnavailable && strings.Contains(w.body, `"error":"sql-unavailable"`) &&
			strings.Contains(w.body, reason)
	}
}

// TestTheSQLRouteComesUpByItselfOnceItsRoleIsProvisioned — ANY SQL-verb failure disables only the verb
// (operator decision on #328). A single-user child given a DSN for a role NOBODY provisioned STARTS: search
// serves, the SQL route exists (10 routes) and answers 503 `sql-unavailable` naming the provisioning mode,
// and the log says UNAVAILABLE. The operator mode then provisions the role on the primary and — WITHOUT a
// restart — the gate's re-verification brings the route up: the owner's agent credential reads its session
// through `log_sessions`, the log says AVAILABLE, and a statement reading `sessions` or calling
// `set_config` is the role's 400/42501. This tier has ONE server, so the child runs with
// `-log-query-allow-shared-primary` (the isolation refusal is the next test).
func TestTheSQLRouteComesUpByItselfOnceItsRoleIsProvisioned(t *testing.T) {
	w := newSQLWorld(t)
	c := w.child(t, asRole(w.dsn, w.role, w.password), true, "-"+flagLogQueryAllowShared)
	b, routes := base(t, c)
	if routes != "12" {
		t.Fatalf("the client listener announces %s routes, want 12 (search's 11 plus SQL):\n%s", routes, c.out.String())
	}
	search := call(t, b, http.MethodGet, transcriptwire.LogPathPrefix+transcriptwire.RouteLogSearch+"?q=zircon", capiTokAgentA, "")
	if search = until(func() wire {
		return call(t, b, http.MethodGet, transcriptwire.LogPathPrefix+transcriptwire.RouteLogSearch+"?q=zircon", capiTokAgentA, "")
	}, func(w wire) bool { return strings.Contains(w.body, "s-sql-0001") }); search.status != http.StatusOK {
		t.Fatalf("search does not serve while the SQL route is down: %d %s", search.status, search.body)
	}
	if got := until(func() wire { return sqlCall(t, b, `SELECT 1`) }, unavailable("-"+flagProvisionLogQuery)); !unavailable("-" + flagProvisionLogQuery)(got) {
		t.Fatalf("an unprovisioned role: %d %s, want the 503 naming the provisioning mode", got.status, got.body)
	}
	if !strings.Contains(c.out.String(), "transcript SQL route UNAVAILABLE") {
		t.Fatalf("no UNAVAILABLE line:\n%s", c.out.String())
	}
	if code, out := runProvisionMode(t, w.dsn, asRole(w.dsn, w.role, w.password), w.owner.String(), w.mainRole); code != 0 {
		t.Fatalf("the provisioning mode: exit %d:\n%s", code, out)
	}
	want := `{"schema":1,"columns":[{"name":"session","type":"text"},{"name":"cwd","type":"text"}],"rows":[["s-sql-0001","/work/alpha"]]}` + "\n"
	if got := until(func() wire { return sqlCall(t, b, `SELECT session, cwd FROM log_sessions`) },
		func(w wire) bool { return w.body == want }); got.body != want {
		t.Fatalf("after provisioning, without a restart: %d %q, want %q\n%s", got.status, got.body, want, c.out.String())
	}
	if !strings.Contains(c.out.String(), "transcript SQL route AVAILABLE") {
		t.Errorf("no AVAILABLE line:\n%s", c.out.String())
	}
	if strings.Contains(c.out.String(), w.password) {
		t.Errorf("the output carries the query role's password")
	}
	for _, stmt := range []string{`SELECT count(*) FROM sessions`, `SELECT set_config('role', 'x', false)`} {
		if got := sqlCall(t, b, stmt); got.status != http.StatusBadRequest || !strings.Contains(got.body, `"detail":"sql: 42501: permission denied`) {
			t.Errorf("%s answered %d %q, want the role's 42501", stmt, got.status, got.body)
		}
	}
	// 🔴 #328 audit round 1, finding 3: a GRANT made WHILE the route serves closes it at the next periodic
	// re-check (100 ms in this child) — without a restart and without a failed connection — and re-provisioning
	// (which revokes it) brings it back.
	admin, err := sql.Open(pgstore.DriverName, w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(`GRANT SELECT ON sessions TO ` + w.role); err != nil {
		t.Fatal(err)
	}
	widened := unavailable("re-verification while serving failed")
	if got := until(func() wire { return sqlCall(t, b, `SELECT 1`) }, widened); !widened(got) ||
		!strings.Contains(got.body, "no privilege on any relation") {
		t.Fatalf("a GRANT while serving: %d %s, want the 503 naming the re-check and the clause\n%s", got.status, got.body, c.out.String())
	}
	if code, out := runProvisionMode(t, w.dsn, asRole(w.dsn, w.role, w.password), w.owner.String(), w.mainRole); code != 0 {
		t.Fatalf("re-provisioning: exit %d:\n%s", code, out)
	}
	if got := until(func() wire { return sqlCall(t, b, `SELECT session, cwd FROM log_sessions`) },
		func(w wire) bool { return w.body == want }); got.body != want {
		t.Fatalf("after re-provisioning: %d %q, want %q", got.status, got.body, want)
	}
}

// TestAnotherOwnersIndexedSessionDisablesTheSQLRoute — #337 audit round 2, finding A: the single-owner
// precondition the EXPLAIN pre-flight rests on is ENFORCED on the data, not read off the flag. A
// single-user instance provisioned for owner A whose ARCHIVE also holds a session an earlier owner B
// uploaded (the `-worker-owner`-change / Backfill path) indexes it under B, and the route must then be
// DISABLED — 503 naming the reason, logged — while A's search still serves. Removing B's session brings
// the route back WITHOUT a restart. Both sides of the owner comparison are reached: B sorts BELOW A, and
// a second foreign owner C, inserted while serving, sorts ABOVE it and closes the route at the re-check.
func TestAnotherOwnersIndexedSessionDisablesTheSQLRoute(t *testing.T) {
	const reason = "transcript_sessions holds owner(s) other than the provisioned one"
	w := newSQLWorld(t)
	below := worker.Owner{Kind: control.KindUser, ID: control.ID("usr_aaa_previous")}.String()
	above := worker.Owner{Kind: control.KindUser, ID: control.ID("usr_zzz_other")}.String()
	if !(below < w.owner.String() && w.owner.String() < above) {
		t.Fatalf("fixture: want %q < %q < %q", below, w.owner.String(), above)
	}
	red, err := redact.New(redact.SelfTestKey(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := archive.Open(archive.Config{Dir: w.dir, Retention: 90 * 24 * time.Hour, Quota: 1 << 30, Recheck: red})
	if err != nil {
		t.Fatal(err)
	}
	rec := `{"type":"user","timestamp":"2000-01-03T03:04:05Z","cwd":"/work/beta","message":{"role":"user","content":"the previous owner's quartz ledgers"}}`
	if _, err := a.AppendRecords(archive.Uploader{Owner: below, Host: "host-b"},
		archive.Upload{Root: "s-sql-prev", Runtime: "claude", From: "", To: "1"}, "main", []archive.Record{{Src: "0", Rec: []byte(rec)}}); err != nil {
		t.Fatal(err)
	}
	if code, out := runProvisionMode(t, w.dsn, asRole(w.dsn, w.role, w.password), w.owner.String(), w.mainRole); code != 0 {
		t.Fatalf("the provisioning mode: exit %d:\n%s", code, out)
	}
	c := w.child(t, asRole(w.dsn, w.role, w.password), true, "-"+flagLogQueryAllowShared)
	b, _ := base(t, c)
	admin, err := sql.Open(pgstore.DriverName, w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	owners := func() map[string]int {
		rows, err := admin.Query(`SELECT owner, count(*) FROM transcript_sessions GROUP BY owner`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		m := map[string]int{}
		for rows.Next() {
			var o string
			var n int
			if err := rows.Scan(&o, &n); err != nil {
				t.Fatal(err)
			}
			m[o] = n
		}
		return m
	}
	// POSITIVE CONTROL on the fixture: the Backfill really indexed the earlier owner's session under ITS owner.
	for deadline := time.Now().Add(30 * time.Second); owners()[below] == 0 && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
	}
	if got := owners(); got[below] != 1 || got[w.owner.String()] != 1 {
		t.Fatalf("the index holds %v, want one session of %s and one of %s", got, w.owner, below)
	}
	disabled := unavailable(reason)
	if got := until(func() wire { return sqlCall(t, b, `SELECT session FROM log_sessions`) }, disabled); !disabled(got) {
		t.Fatalf("another owner's indexed session: %d %s, want the 503 naming %q\n%s", got.status, got.body, reason, c.out.String())
	}
	if out := c.out.String(); !strings.Contains(out, "transcript SQL route UNAVAILABLE") || !strings.Contains(out, "DISABLED: "+reason) {
		t.Fatalf("the route is not logged DISABLED with the reason:\n%s", out)
	}
	if got := call(t, b, http.MethodGet, transcriptwire.LogPathPrefix+transcriptwire.RouteLogList, capiTokAgentA, ""); got.status != http.StatusOK {
		t.Errorf("search's list while the SQL route is disabled: %d %s", got.status, got.body)
	}
	// The foreign session goes (retention's cascade, by hand): the route comes back by itself.
	if _, err := admin.Exec(`DELETE FROM transcript_sessions WHERE owner = $1`, below); err != nil {
		t.Fatal(err)
	}
	want := `{"schema":1,"columns":[{"name":"session","type":"text"}],"rows":[["s-sql-0001"]]}` + "\n"
	if got := until(func() wire { return sqlCall(t, b, `SELECT session FROM log_sessions`) },
		func(w wire) bool { return w.body == want }); got.body != want {
		t.Fatalf("after the foreign session is gone, without a restart: %d %q, want %q\n%s", got.status, got.body, want, c.out.String())
	}
	// A foreign owner sorting ABOVE the provisioned one, arriving WHILE the route serves: the periodic re-check
	// closes it.
	if _, err := admin.Exec(`INSERT INTO transcript_sessions (root, owner, host, runtime) VALUES ('s-sql-next', $1, 'host-c', 'claude')`, above); err != nil {
		t.Fatal(err)
	}
	// (The reason alone: the re-check's "re-verification while serving failed" prefix lasts one 100 ms backoff
	// before the re-open answers the same reason without it.)
	if got := until(func() wire { return sqlCall(t, b, `SELECT session FROM log_sessions`) }, disabled); !disabled(got) {
		t.Fatalf("a foreign owner above the provisioned one, while serving: %d %s, want the 503 naming %q\n%s",
			got.status, got.body, reason, c.out.String())
	}
}

// TestASharedServerOrADownStandbyIsA503NotAnOutage — the isolation check and an unreachable standby, each
// on a running child: a verified role on the main database's OWN server (no override) is 503 naming the
// shared server; a query DSN whose server does not answer is 503 too — and in both, search still serves.
func TestASharedServerOrADownStandbyIsA503NotAnOutage(t *testing.T) {
	w := newSQLWorld(t)
	if code, out := runProvisionMode(t, w.dsn, asRole(w.dsn, w.role, w.password), w.owner.String(), w.mainRole); code != 0 {
		t.Fatalf("the provisioning mode: exit %d:\n%s", code, out)
	}
	down := "host=" + filepath.Join(t.TempDir(), "no-server-here") + " user=" + w.role + " password=" + w.password + " dbname=cairn sslmode=disable connect_timeout=2"
	for name, tc := range map[string]struct{ dsn, reason string }{
		"the main server itself": {asRole(w.dsn, w.role, w.password), "reaches the SAME server as -db-dsn"},
		"a standby that is down": {down, "could not connect"},
	} {
		c := w.child(t, tc.dsn, true)
		b, _ := base(t, c)
		if got := until(func() wire { return sqlCall(t, b, `SELECT 1`) }, unavailable(tc.reason)); !unavailable(tc.reason)(got) {
			t.Errorf("%s: %d %s, want the 503 naming %q", name, got.status, got.body, tc.reason)
		}
		if got := call(t, b, http.MethodGet, transcriptwire.LogPathPrefix+transcriptwire.RouteLogList, capiTokAgentA, ""); got.status != http.StatusOK {
			t.Errorf("%s: search's list answered %d %s", name, got.status, got.body)
		}
	}
}

// TestAQueryRoleOnAMultiUserInstanceLeavesTheRouteAbsent — Q2 at the process: the DSN on an instance that
// does not serve search (no `-transcript-single-user`) STARTS, logs the route DISABLED, answers the route
// as absent (the no-route 404, #321's gating — not a 503), and creates no role. A DSN that does not parse
// is the one SQL configuration that still refuses to start.
func TestAQueryRoleOnAMultiUserInstanceLeavesTheRouteAbsent(t *testing.T) {
	w := newSQLWorld(t)
	c := w.child(t, asRole(w.dsn, w.role, w.password), false)
	b, _ := base(t, c)
	if !strings.Contains(c.out.String(), "transcript SQL route DISABLED") || !strings.Contains(c.out.String(), "operator decision Q2") {
		t.Fatalf("the multi-user child does not log the route disabled:\n%s", c.out.String())
	}
	if got := sqlCall(t, b, `SELECT 1`); got.status != http.StatusNotFound || strings.Contains(got.body, "sql-unavailable") {
		t.Errorf("the route on a multi-user instance: %d %q, want the no-route 404", got.status, got.body)
	}
	db, err := sql.Open(pgstore.DriverName, w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pg_roles WHERE rolname = $1`, w.role).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the multi-user start created the role (%d, %v)", n, err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	cmd := exec.CommandContext(ctx, self, "-control-journal", w.journal, "-db-dsn", w.dsn, "-store", t.TempDir(),
		"-token-file", filepath.Join(t.TempDir(), "absent-token"), "-host", "127.0.0.1", "-port", "0",
		"-log-query-dsn", "host=x password='unterminated")
	cmd.Env = []string{reexecEnv + "=1"}
	bad := startChild(t, cmd, cancel, &syncBuffer{}, &syncBuffer{})
	if code := bad.exit(t); code != exitConfig || !strings.Contains(bad.out.String(), "does not parse") {
		t.Errorf("a DSN that does not parse: exit %d, want %d:\n%s", code, exitConfig, bad.out.String())
	}
}

// TestProvisioningKeepsANonSuperuserMainRoleWorking — #328 audit round 1, finding 1, end to end on the real
// binary. `cairn-ui` runs as a NON-SUPERUSER role that owns its database and applied its schema. The
// provisioning mode WITHOUT `-log-query-main-role` must REFUSE (78, naming the flag) — the old default
// granted the revoked functions to the superuser admin, and the main role then lost `set_config` and its
// migration lock (`pg_advisory_lock`: 42501, `cairn-ui` exit 78 on its next start; measured on 18.6). WITH
// the flag, the main role keeps `set_config` and the advisory locks, and `pgstore.Open` — `cairn-ui`'s
// migrate path — still succeeds as it. NEGATIVE CONTROL: another non-superuser role DID lose `set_config`,
// so the revoke happened and the main role's survival is the grant-back, not a revoke that never ran.
func TestProvisioningKeepsANonSuperuserMainRoleWorking(t *testing.T) {
	ctx := context.Background()
	dsn, dropRole := freshDatabaseDSN(t)
	mainRole, other, role, password := "cq_ui_main_"+hexToken(t, 4), "cq_ui_oth_"+hexToken(t, 4), "cq_ui_q_"+hexToken(t, 4), hexToken(t, 16)
	for _, r := range []string{mainRole, other, role} {
		dropRole(r)
	}
	admin, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var db string
	if err := admin.QueryRow(`SELECT current_database()`).Scan(&db); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE ROLE ` + mainRole + ` LOGIN NOSUPERUSER PASSWORD '` + password + `'`,
		`CREATE ROLE ` + other + ` LOGIN NOSUPERUSER PASSWORD '` + password + `'`,
		// The database's owner owns `public` (pg_database_owner), so the main role can apply the schema.
		`ALTER DATABASE ` + db + ` OWNER TO ` + mainRole,
	} {
		if _, err := admin.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	mainDSN := asRole(dsn, mainRole, password)
	if got := migrateAs(t, mainDSN); got != mainRole {
		t.Fatalf("migrated as %s, want %s", got, mainRole)
	}
	owner := worker.Owner{Kind: control.KindUser, ID: capiWriter}.String()
	queryDSN := asRole(dsn, role, password)
	// mainWorks answers what the main role can no longer do: `set_config`, the session advisory lock, and
	// `cairn-ui`'s own open-and-migrate path.
	mainWorks := func() []string {
		var lost []string
		p, err := sql.Open(pgstore.DriverName, mainDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		for _, stmt := range []string{`SELECT set_config('application_name', 'x', false)`,
			`SELECT pg_advisory_lock(7)`, `SELECT pg_advisory_unlock(7)`} {
			if _, err := p.Exec(stmt); err != nil {
				lost = append(lost, stmt+": "+err.Error())
			}
		}
		if d, err := pgstore.Open(ctx, mainDSN); err != nil {
			lost = append(lost, "pgstore.Open: "+err.Error())
		} else {
			d.Close()
		}
		return lost
	}
	if lost := mainWorks(); len(lost) != 0 {
		t.Fatalf("before provisioning the main role already cannot: %q", lost)
	}
	code, out := runProvisionMode(t, dsn, queryDSN, owner, "")
	if lost := mainWorks(); code != exitConfig || !strings.Contains(out, "-"+flagLogQueryMainRole) || len(lost) != 0 {
		t.Fatalf("without -%s: exit %d, main role lost %q; want exit %d naming the flag and nothing lost:\n%s",
			flagLogQueryMainRole, code, lost, exitConfig, out)
	}
	// #328 audit round 2: an EXISTING but WRONG main role — the admin, the old default's value — must be
	// refused too (exit 78, naming the schema's real owner), and the main role must have lost nothing.
	var adminUser string
	if err := admin.QueryRow(`SELECT current_user`).Scan(&adminUser); err != nil {
		t.Fatal(err)
	}
	code, out = runProvisionMode(t, dsn, queryDSN, owner, adminUser)
	if lost := mainWorks(); code != exitConfig || !strings.Contains(out, `schema_migrations is owned by "`+mainRole+`"`) || len(lost) != 0 {
		t.Fatalf("with the WRONG -%s %s: exit %d, main role lost %q; want exit %d naming the owner %s and nothing lost:\n%s",
			flagLogQueryMainRole, adminUser, code, lost, exitConfig, mainRole, out)
	}
	if code, out := runProvisionMode(t, dsn, queryDSN, owner, mainRole); code != 0 {
		t.Fatalf("with -%s %s: exit %d:\n%s", flagLogQueryMainRole, mainRole, code, out)
	}
	if lost := mainWorks(); len(lost) != 0 {
		t.Errorf("after provisioning for it, the NON-SUPERUSER main role lost: %q", lost)
	}
	p, err := sql.Open(pgstore.DriverName, asRole(dsn, other, password))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.Exec(`SELECT set_config('application_name', 'x', false)`); err == nil {
		t.Errorf("NEGATIVE CONTROL: another non-superuser role still calls set_config — the PUBLIC revoke did not happen")
	}
}

// TestTheProvisioningModeNeverMigrates — #328 audit round 1, finding 4: the mode's `-db-dsn` is a SUPERUSER,
// so applying the schema through it would make superuser-owned tables. On a database `cairn-ui` has not yet
// migrated it refuses (78, telling the operator to start `cairn-ui` first), leaves NO migration ledger, and
// creates no role. POSITIVE CONTROL: once the schema is applied, the same run succeeds.
func TestTheProvisioningModeNeverMigrates(t *testing.T) {
	dsn, dropRole := freshDatabaseDSN(t)
	role, password := "cq_ui_nm_"+hexToken(t, 4), hexToken(t, 16)
	dropRole(role)
	owner := worker.Owner{Kind: control.KindUser, ID: capiWriter}.String()
	admin, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var user string
	if err := admin.QueryRow(`SELECT current_user`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	code, out := runProvisionMode(t, dsn, asRole(dsn, role, password), owner, user)
	var ledger bool
	var roles int
	if err := admin.QueryRow(`SELECT to_regclass('schema_migrations') IS NOT NULL, (SELECT count(*) FROM pg_roles WHERE rolname = $1)`,
		role).Scan(&ledger, &roles); err != nil {
		t.Fatal(err)
	}
	if code != exitConfig || !strings.Contains(out, "Start cairn-ui against this database first") || ledger || roles != 0 {
		t.Fatalf("an unmigrated database: exit %d, ledger created %v, roles %d; want exit %d, no ledger, no role:\n%s",
			code, ledger, roles, exitConfig, out)
	}
	migrateAs(t, dsn)
	if code, out := runProvisionMode(t, dsn, asRole(dsn, role, password), owner, user); code != 0 {
		t.Fatalf("POSITIVE CONTROL: a migrated database: exit %d:\n%s", code, out)
	}
}
