package client

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// `cairn log query` (Phase 2 of the v1 event-log plan) against the stub client listener, whose SQL route
// answers through the REAL `transcript.Store.AnswerQuery` over [cliQuerier]. What the statement can
// reach is the Postgres tier's; here the client's half: the request, the table, `--json`, the exits.
// Everything is SYNTHETIC.

type cliQuerier struct {
	owner     string
	down      string
	refuse    *transcript.QueryRefusal
	truncated string
}

func (q *cliQuerier) Owner() string { return q.owner }
func (q *cliQuerier) Query(context.Context, string, int, int) (transcript.QueryAnswer, error) {
	if q.down != "" {
		return transcript.QueryAnswer{}, &transcript.QueryUnavailable{Reason: q.down}
	}
	if q.refuse != nil {
		return transcript.QueryAnswer{}, q.refuse
	}
	return transcript.QueryAnswer{
		Columns: []transcriptwire.LogQueryColumn{{Name: "tool_name", Type: "text"}, {Name: "n", Type: "int8"}, {Name: "note", Type: "text"}},
		Rows: [][]transcriptwire.RawJSON{
			{transcriptwire.RawJSON(`"Bash"`), transcriptwire.RawJSON(`3`), transcriptwire.RawJSON(`null`)},
			{transcriptwire.RawJSON(`"Read"`), transcriptwire.RawJSON(`12`), transcriptwire.RawJSON(`"two\nlines"`)},
		},
		TruncatedBy: q.truncated,
	}, nil
}

func queryHost(t *testing.T) (*transcriptStub, *cliQuerier) {
	t.Helper()
	stub, _ := transcriptHost(t)
	q := &cliQuerier{owner: "user:usr_clireader"}
	stub.mu.Lock()
	stub.logStore = stub.logStore.WithQuerier(q)
	stub.mu.Unlock()
	return stub, q
}

// TestTheQueryActionPrintsATableOrTheAnswerVerbatim — the table, byte for byte (header, rule, one line
// per row, NULL, a cell's newline folded), the row count, each cap's line; `--json` prints the
// listener's body unchanged; and the statement and `--limit` are what the request carries.
func TestTheQueryActionPrintsATableOrTheAnswerVerbatim(t *testing.T) {
	stub, q := queryHost(t)
	code, out, stderr := runCLI(t, "log", "query", "SELECT tool_name, count(*) AS n FROM log_units GROUP BY 1;", "--limit", "7")
	want := "" +
		"tool_name  n   note\n" +
		"---------  --  ---------\n" +
		"Bash       3   NULL\n" +
		"Read       12  two lines\n" +
		"(2 rows)\n"
	if code != ExitOK || out != want {
		t.Fatalf("exit %d, stdout %q (stderr %q), want 0 and %q", code, out, stderr, want)
	}
	stub.mu.Lock()
	u, err := url.Parse(stub.requests[len(stub.requests)-1])
	stub.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/client/v1/log/query" || u.Query().Get("sql") != "SELECT tool_name, count(*) AS n FROM log_units GROUP BY 1;" ||
		u.Query().Get("limit") != "7" {
		t.Errorf("the request was %s", u)
	}
	code, out, _ = runCLI(t, "log", "query", "SELECT 1", "--json")
	if wantJSON := `{"schema":1,"columns":[{"name":"tool_name","type":"text"},{"name":"n","type":"int8"},{"name":"note","type":"text"}],` +
		`"rows":[["Bash",3,null],["Read",12,"two\nlines"]]}` + "\n"; code != ExitOK || out != wantJSON {
		t.Errorf("--json: exit %d, stdout %q, want %q", code, out, wantJSON)
	}
	for by, line := range map[string]string{
		transcriptwire.TruncatedByRows:  "(truncated: the statement produced more than the 100-row cap; raise --limit (at most 1000) or narrow it)\n",
		transcriptwire.TruncatedByBytes: "(truncated: the rows reached the answer's 1048576-byte cap; select fewer or narrower columns, or aggregate)\n",
	} {
		q.truncated = by
		if _, out, _ := runCLI(t, "log", "query", "SELECT 1"); !strings.HasSuffix(out, "(2 rows)\n"+line) {
			t.Errorf("truncated by %s: %q", by, out)
		}
	}
}

// TestTheQueryActionsExitsAndRefusals — a refused statement is exit 2 naming its SQLSTATE; one the
// EXPLAIN pre-flight refused (`query-too-broad`) is exit 12 printing the listener's message; a credential
// that is not the bound owner's is the one miss, exit 3; an instance without the route is exit 3 saying
// what it needs; and usage errors (no SQL, `--json` on another action, another action's flag) are exit 2
// without a request.
func TestTheQueryActionsExitsAndRefusals(t *testing.T) {
	stub, q := queryHost(t)
	q.refuse = &transcript.QueryRefusal{Code: "42501", Message: "permission denied for table sessions"}
	if code, out, stderr := runCLI(t, "log", "query", "SELECT * FROM sessions"); code != ExitUsage || out != "" ||
		stderr != "cairn: log query: refused — sql: 42501: permission denied for table sessions\n" {
		t.Errorf("a refused statement: exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	// The pre-flight's refusal: its own exit, its message VERBATIM. Its message carries no SQLSTATE, and a
	// 400 that is NOT `query-too-broad` but carries the same text stays exit 2 (the kind decides, not text).
	tooBroad := "a synthetic remedy line naming at, session and log search"
	q.refuse = &transcript.QueryRefusal{Message: tooBroad, Kind: transcriptwire.ErrorQueryTooBroad}
	if code, out, stderr := runCLI(t, "log", "query", "SELECT * FROM log_units WHERE text ILIKE '%x%'"); code != 12 || out != "" || stderr != "cairn: log query: refused before it ran — sql: "+tooBroad+"\n" {
		t.Errorf("a too-broad statement: exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	q.refuse = &transcript.QueryRefusal{Message: tooBroad}
	if code, _, stderr := runCLI(t, "log", "query", "SELECT 1"); code != ExitUsage || stderr != "cairn: log query: refused — sql: "+tooBroad+"\n" {
		t.Errorf("the same text as an ordinary refusal: exit %d, stderr %q", code, stderr)
	}
	q.refuse, q.down = nil, "the standby is down"
	if code, out, stderr := runCLI(t, "log", "query", "SELECT 1"); code != ExitUnreachableNoCache || out != "" ||
		!strings.Contains(stderr, "UNAVAILABLE right now") || !strings.Contains(stderr, "the standby is down") {
		t.Errorf("an unavailable route: exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	q.down, q.owner = "", "user:usr_cli_somebody_else"
	if code, _, stderr := runCLI(t, "log", "query", "SELECT 1"); code != ExitUnreachableNoCache || !strings.Contains(stderr, "not the instance owner's") {
		t.Errorf("not the owner: exit %d, stderr %q", code, stderr)
	}
	for _, argv := range [][]string{{"log", "query"}, {"log", "query", "  "}, {"log", "list", "--json"}, {"log", "query", "SELECT 1", "--since", "2000-01-01"}} {
		before := stub.count()
		if code, _, stderr := runCLI(t, argv...); code != ExitUsage || stub.count() != before {
			t.Errorf("%q: exit %d (stderr %q), reached the listener %v; want a usage exit and no request", argv, code, stderr, stub.count() != before)
		}
	}
	stub.mu.Lock()
	stub.logStore = stub.logStore.WithQuerier(nil)
	stub.mu.Unlock()
	if code, _, stderr := runCLI(t, "log", "query", "SELECT 1"); code != ExitUnreachableNoCache ||
		!strings.Contains(stderr, "does not serve the SQL route") {
		t.Errorf("an instance without the route: exit %d, stderr %q", code, stderr)
	}
}
