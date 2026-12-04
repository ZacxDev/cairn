//go:build pgtest

package main

import (
	"database/sql"
	"io"
	"net/http"
	"os"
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

// L2 TRANSCRIPT SEARCH on the real binary (Phase 1 of the v1 event-log plan): what no package test can
// see is `main`'s wiring — the indexer RUN (its backfill), the index handed to the read side, and the
// indexer wired into the archive's deletion cascade. Everything is SYNTHETIC.

var clientAPIRoutes = regexp.MustCompile(`client API on (127\.0\.0\.1:\d+) \((\d+) route\(s\), machine tokens only\)`)

// TestTheBinaryBackfillsSearchesAndForgetsOnASingleUserInstance — a single-user child with a database
// starts over a transcript directory that ALREADY holds one of the owner's sessions: its backfill
// indexes it, the owner's narrowed agent credential finds it through the client listener, and a
// withdrawal through the worker listener removes its rows in the cascade — after which the same
// search naming it is the one miss. RED with `main`'s `go logIndexer.Run` removed (measured: the
// search never finds the session) and with `openTranscriptArchive` handed no indexer (measured: the
// rows outlive the withdrawal).
func TestTheBinaryBackfillsSearchesAndForgetsOnASingleUserInstance(t *testing.T) {
	journal, _ := memoJournal(t)
	dsn := schemaDSN(t)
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
	// Launched in `/work/alpha`, then working in `/work/bravo-client`: the repo scope is per RECORD.
	rec := `{"type":"user","timestamp":"2000-01-02T03:04:05Z","cwd":"/work/alpha","message":{"role":"user","content":"find the zircon ledger"}}`
	rec2 := `{"type":"user","timestamp":"2000-01-02T03:04:06Z","cwd":"/work/bravo-client","message":{"role":"user","content":"zircon in the client tree"}}`
	if _, err := a.AppendRecords(archive.Uploader{Owner: owner.String(), Host: "host-a"},
		archive.Upload{Root: "s-e2e-0001", Runtime: "claude", From: "", To: "2"}, "main",
		[]archive.Record{{Src: "0", Rec: []byte(rec)}, {Src: "1", Rec: []byte(rec2)}}); err != nil {
		t.Fatal(err)
	}
	tokens := filepath.Join(t.TempDir(), "worker-tokens")
	if err := os.WriteFile(tokens, []byte(worker.NewTokenRow(worker.KindCapture, owner, "host-a", childCaptureToken).String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := startMemoChild(t, journal, dsn, "-client-api-addr", "127.0.0.1:0",
		"-worker-addr", "127.0.0.1:0", "-worker-tokens", tokens, "-worker-owner", owner.String(),
		"-transcript-dir", dir, "-transcript-retention", "90d", "-transcript-quota", "1GiB", "-transcript-single-user")
	c.serving(t)
	if !strings.Contains(c.out.String(), "transcript SEARCH on") {
		t.Fatalf("a single-user child with a database does not announce search:\n%s", c.out.String())
	}
	m := clientAPIRoutes.FindStringSubmatch(c.out.String())
	if m == nil || m[2] != "11" {
		t.Fatalf("the client listener does not announce its 11 routes (the 7 plus search's 2, GET and POST):\n%s", c.out.String())
	}
	base := "http://" + m[1]
	search := base + transcriptwire.LogPathPrefix + transcriptwire.RouteLogSearch + "?q=zircon"
	var got wire
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if got = call(t, base, http.MethodGet, strings.TrimPrefix(search, base), capiTokAgentA, ""); got.status == http.StatusOK &&
			strings.Contains(got.body, `"session":"s-e2e-0001"`) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got.status != http.StatusOK || !strings.Contains(got.body, `"session":"s-e2e-0001"`) || !strings.Contains(got.body, `"cwd":"/work/alpha"`) {
		t.Fatalf("the backfill never made the stored session searchable: %d %s", got.status, got.body)
	}
	// `cairn log`'s repo scope, through the real listener and the real SQL, PER RECORD: POSTed as a
	// form, each directory keeps only ITS record of the one session (RED at 5f9e69c: the filter tested
	// the session's FIRST directory, so `/work/alpha` answered the client tree's record and
	// `/work/bravo-client` answered nothing); a directory whose NAME merely starts the same keeps nothing.
	searchPath := transcriptwire.LogPathPrefix + transcriptwire.RouteLogSearch
	if got := call(t, base, http.MethodPost, searchPath, capiTokAgentA, "q=zircon&cwd_under=%2Fwork%2Falpha"); got.status != http.StatusOK ||
		!strings.Contains(got.body, `"cwd":"/work/alpha"`) || strings.Contains(got.body, "client tree") {
		t.Fatalf("a POSTed search under /work/alpha answered %d %s, want its own record only", got.status, got.body)
	}
	if got := call(t, base, http.MethodPost, searchPath, capiTokAgentA, "q=zircon&cwd_under=%2Fwork%2Fbravo-client"); got.status != http.StatusOK ||
		!strings.Contains(got.body, "client tree") || strings.Contains(got.body, `"cwd":"/work/alpha"`) || strings.Contains(got.body, "ledger") {
		t.Fatalf("a POSTed search under /work/bravo-client answered %d %s, want its own record only", got.status, got.body)
	}
	listPath := transcriptwire.LogPathPrefix + transcriptwire.RouteLogList
	if got := call(t, base, http.MethodPost, listPath, capiTokAgentA, "cwd_under=%2Fwork%2Fbravo-client"); got.status != http.StatusOK ||
		!strings.Contains(got.body, `"cwd":"/work/bravo-client"`) || !strings.Contains(got.body, `"first_prompt":"zircon in the client tree"`) {
		t.Fatalf("a POSTed list under /work/bravo-client answered %d %s, want the session with its client-tree prompt", got.status, got.body)
	}
	if got := call(t, base, http.MethodPost, searchPath, capiTokAgentA, "q=zircon&cwd_under=%2Fwork%2Falp"); got.status != http.StatusOK ||
		strings.Contains(got.body, `"session":"s-e2e-0001"`) {
		t.Fatalf("a POSTed search under a string-prefix sibling answered %d %s", got.status, got.body)
	}

	req, _ := http.NewRequest(http.MethodPost, "http://"+c.workerAddr(t)[1]+"/capture/v1/sessions/s-e2e-0001/withdraw", nil)
	req.Header.Set("Authorization", "Bearer "+childCaptureToken)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "true") {
		t.Fatalf("the withdrawal answered %d %s", resp.StatusCode, body)
	}
	db, err := sql.Open(pgstore.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM transcript_units WHERE root = 's-e2e-0001') +
		(SELECT count(*) FROM transcript_sessions WHERE root = 's-e2e-0001')`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("after the withdrawal the index holds %d row(s) of the session (%v)", rows, err)
	}
	if got := call(t, base, http.MethodGet, strings.TrimPrefix(search, base)+"&session=s-e2e-0001", capiTokAgentA, ""); got.status != http.StatusNotFound ||
		got.body != transcriptwire.UnseenBody {
		t.Fatalf("a search naming the withdrawn session answered %d %q, want the one miss", got.status, got.body)
	}
}
