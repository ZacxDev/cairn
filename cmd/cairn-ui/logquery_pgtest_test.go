//go:build pgtest

package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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

// TestTheBinaryServesSQLOnlyThroughItsProvisionedRole — a single-user child given a query-role DSN for a
// role that does NOT exist yet: it provisions the role, announces the route (10 client routes: search's
// 9 plus this one), and the owner's narrowed agent credential reads the stored session through the
// `log_sessions` view; a statement reading the `sessions` table, and one calling `set_config`, are each
// the 400 carrying 42501 — the ROLE refused them, on the binary's own connection. RED with `main`'s
// `WithQuerier` call removed (measured: 9 routes, and the route is the no-route 404).
func TestTheBinaryServesSQLOnlyThroughItsProvisionedRole(t *testing.T) {
	journal, _ := memoJournal(t)
	dsn, dropRole := freshDatabaseDSN(t)
	role, password := "cq_ui_role_"+hexToken(t, 4), hexToken(t, 16)
	dropRole(role)
	owner := worker.Owner{Kind: control.KindUser, ID: capiWriter}
	dir := t.TempDir()
	red, err := redact.New(redact.SelfTestKey(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := archive.Open(archive.Config{Dir: dir, Retention: 90 * 24 * time.Hour, Quota: 1 << 30, Recheck: red})
	if err != nil {
		t.Fatal(err)
	}
	rec := `{"type":"user","timestamp":"2000-01-02T03:04:05Z","cwd":"/work/alpha","message":{"role":"user","content":"count the ledgers"}}`
	if _, err := a.AppendRecords(archive.Uploader{Owner: owner.String(), Host: "host-a"},
		archive.Upload{Root: "s-sql-0001", Runtime: "claude", From: "", To: "1"}, "main", []archive.Record{{Src: "0", Rec: []byte(rec)}}); err != nil {
		t.Fatal(err)
	}
	tokens := filepath.Join(t.TempDir(), "worker-tokens")
	if err := os.WriteFile(tokens, []byte(worker.NewTokenRow(worker.KindCapture, owner, "host-a", childCaptureToken).String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := startMemoChild(t, journal, dsn, "-client-api-addr", "127.0.0.1:0",
		"-worker-addr", "127.0.0.1:0", "-worker-tokens", tokens, "-worker-owner", owner.String(),
		"-transcript-dir", dir, "-transcript-retention", "90d", "-transcript-quota", "1GiB", "-transcript-single-user",
		"-log-query-dsn", asRole(dsn, role, password))
	c.serving(t)
	if !strings.Contains(c.out.String(), `transcript SQL on (query role "`+role+`"`) {
		t.Fatalf("the child does not announce the SQL route:\n%s", c.out.String())
	}
	if strings.Contains(c.out.String(), password) {
		t.Fatalf("the startup output carries the query role's password")
	}
	m := clientAPIRoutes.FindStringSubmatch(c.out.String())
	if m == nil || m[2] != "10" {
		t.Fatalf("the client listener does not announce its 10 routes (search's 9 plus SQL):\n%s", c.out.String())
	}
	base := "http://" + m[1]
	q := func(stmt string) wire {
		return call(t, base, http.MethodGet, transcriptwire.LogPathPrefix+transcriptwire.RouteLogQuery+"?"+
			url.Values{transcriptwire.ParamSQL: {stmt}}.Encode(), capiTokAgentA, "")
	}
	var got wire
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if got = q(`SELECT session, cwd FROM log_sessions`); got.status == http.StatusOK && strings.Contains(got.body, `"s-sql-0001"`) {
			break
		}
	}
	if want := `{"schema":1,"columns":[{"name":"session","type":"text"},{"name":"cwd","type":"text"}],"rows":[["s-sql-0001","/work/alpha"]]}` + "\n"; got.body != want {
		t.Fatalf("POSITIVE CONTROL: the owner's agent credential read %d %q, want %q", got.status, got.body, want)
	}
	for _, stmt := range []string{`SELECT count(*) FROM sessions`, `SELECT set_config('role', 'x', false)`} {
		if got := q(stmt); got.status != http.StatusBadRequest || !strings.Contains(got.body, `"detail":"sql: 42501: permission denied`) {
			t.Errorf("%s answered %d %q, want the role's 42501", stmt, got.status, got.body)
		}
	}
}

// TestTheBinaryRefusesAQueryRoleOnAnInstanceWithoutSearch — Q2 at the process: the same DSN on an
// instance that does not serve search (no `-transcript-single-user`: MULTI-USER) exits 78 naming the
// decision, and creates no role.
func TestTheBinaryRefusesAQueryRoleOnAnInstanceWithoutSearch(t *testing.T) {
	journal, _ := memoJournal(t)
	dsn, dropRole := freshDatabaseDSN(t)
	role := "cq_ui_role_" + hexToken(t, 4)
	dropRole(role)
	owner := worker.Owner{Kind: control.KindUser, ID: capiWriter}
	tokens := filepath.Join(t.TempDir(), "worker-tokens")
	if err := os.WriteFile(tokens, []byte(worker.NewTokenRow(worker.KindCapture, owner, "host-a", childCaptureToken).String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := startMemoChild(t, journal, dsn, "-client-api-addr", "127.0.0.1:0",
		"-worker-addr", "127.0.0.1:0", "-worker-tokens", tokens, "-worker-owner", owner.String(),
		"-transcript-dir", t.TempDir(), "-transcript-retention", "90d", "-transcript-quota", "1GiB",
		"-log-query-dsn", asRole(dsn, role, "pw-"+hexToken(t, 8)))
	if code := c.exit(t); code != exitConfig {
		t.Fatalf("exit %d, want %d:\n%s", code, exitConfig, c.out.String())
	}
	if !strings.Contains(c.out.String(), "operator decision Q2") {
		t.Fatalf("the refusal does not name the decision:\n%s", c.out.String())
	}
	db, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pg_roles WHERE rolname = $1`, role).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the refused start created the role (%d, %v)", n, err)
	}
}
