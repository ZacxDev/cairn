//go:build pgtest

package pgstore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/control"
	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/redact"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcript/archive"
	"github.com/ZacxDev/cairn/internal/transcript/transcripttest"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// THE L2 TRANSCRIPT INDEX (migration 4; Phase 1 of `claudedocs/plan-cairn-v1-event-log.md`) against a
// real server: the class CHECK, the batch write's replace-by-key, the query parser, the RANKING
// (exit criterion c) and — end to end over a real archive and the real indexer — the deletion cascade
// (exit criterion b) and the unit count (exit criterion a). Everything is SYNTHETIC: owners
// `user:usr_pgidx_*`, sessions `s-pgidx-…`, year 2000.

const (
	pgOwnerA = "user:usr_pgidx_a"
	pgOwnerB = "user:usr_pgidx_b"
)

var pgT0 = time.Date(2000, 1, 2, 3, 0, 0, 0, time.UTC)

func unit(key string, n int, class transcript.Class, text string) transcript.IndexUnit {
	return transcript.IndexUnit{Key: key, Unit: n, Seq: int64(len(key)) + int64(n), At: pgT0, Class: class, Text: text, TextBytes: len(text)}
}

func pgBatch(root, owner, stream string, through int64, units ...transcript.IndexUnit) transcript.IndexBatch {
	b := transcript.IndexBatch{Session: transcript.IndexSession{Root: root, Owner: owner, Host: "host-a", Runtime: "claude",
		FirstAt: pgT0, LastAt: pgT0}, Stream: stream, Units: units, Through: through}
	for _, u := range units {
		if !slices.Contains(b.Keys, u.Key) {
			b.Keys = append(b.Keys, u.Key)
		}
	}
	return inDir(b, "/work/"+root)
}

// inDir is `b` with every record in directory `dir`: the session's first cwd, each unit's, and the one
// per-directory row, spanning the session.
func inDir(b transcript.IndexBatch, dir string) transcript.IndexBatch {
	b.Session.Cwd = dir
	for i := range b.Units {
		b.Units[i].Cwd = dir
	}
	b.Cwds = []transcript.IndexCwd{{Cwd: dir, FirstAt: b.Session.FirstAt, LastAt: b.Session.LastAt}}
	return b
}

func mustApply(t *testing.T, ix *pgstore.TranscriptIndex, b transcript.IndexBatch) {
	t.Helper()
	if err := ix.Apply(context.Background(), b); err != nil {
		t.Fatalf("Apply(%s/%s): %v", b.Session.Root, b.Stream, err)
	}
}

func countRows(t *testing.T, db *pgstore.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.SQL().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// TestTheIndexTableRefusesAClassQ3DoesNotIndex — the class CHECK is Q3 stated by the database: a
// `thinking` unit cannot be stored, whatever the indexer does. POSITIVE CONTROL: the same batch with a
// `human-text` unit is stored.
func TestTheIndexTableRefusesAClassQ3DoesNotIndex(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	for _, class := range []transcript.Class{transcript.Thinking, transcript.Bookkeeping, transcript.Runtime, transcript.Duplicate} {
		if err := ix.Apply(context.Background(), pgBatch("s-pgidx-check", pgOwnerA, "main", 1, unit("1", 0, class, "a musing"))); err == nil ||
			!strings.Contains(err.Error(), "check") {
			t.Errorf("a %s unit was stored (err %v), want the class CHECK's refusal", class, err)
		}
	}
	mustApply(t, ix, pgBatch("s-pgidx-check", pgOwnerA, "main", 1, unit("1", 0, transcript.HumanText, "a prompt")))
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units`); n != 1 {
		t.Fatalf("POSITIVE CONTROL: %d rows after a human-text batch, want 1", n)
	}
}

// TestABatchReplacesByKeyAndResolvesAResultsToolAcrossBatches — the write's idempotence and the tool
// join: re-applying both batches (a crash before the cursor moved) leaves the same rows, the cursor
// only moves forward, and a Claude result arriving in a LATER batch than its call is indexed under
// the call's tool.
func TestABatchReplacesByKeyAndResolvesAResultsToolAcrossBatches(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	call := unit("2", 1, transcript.ToolCall, "Bash\nls")
	call.Tool, call.CallID = "Bash", "toolu_pg1"
	result := unit("3", 0, transcript.ToolResult, "alpha beta")
	result.CallID = "toolu_pg1"
	one := pgBatch("s-pgidx-tool", pgOwnerA, "main", 2, unit("2", 0, transcript.AssistantText, "running it"), call)
	two := pgBatch("s-pgidx-tool", pgOwnerA, "main", 3, result)
	for round := 0; round < 2; round++ {
		mustApply(t, ix, one)
		mustApply(t, ix, two)
	}
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units WHERE root = 's-pgidx-tool'`); n != 3 {
		t.Fatalf("%d rows after applying both batches twice, want 3", n)
	}
	var tool string
	if err := db.SQL().QueryRow(`SELECT tool_name FROM transcript_units WHERE class = 'tool-result'`).Scan(&tool); err != nil || tool != "Bash" {
		t.Fatalf("the result's tool is %q (%v), want its call's Bash", tool, err)
	}
	mustApply(t, ix, pgBatch("s-pgidx-tool", pgOwnerA, "main", 1)) // an older cursor
	if c, err := ix.Cursors(context.Background(), "s-pgidx-tool"); err != nil || c["main"].Through != 3 {
		t.Fatalf("the cursor is %v (%v), want main=3 — it never moves back", c, err)
	}
}

// rankWorld is owner A's documents: pairwise-distinct term counts for "zircon", so the ranking has a
// strict order to keep.
func rankWorld(t *testing.T, ix *pgstore.TranscriptIndex) {
	t.Helper()
	texts := []string{
		"zircon",
		"zircon zircon and a lot of other words around it so the vector is long",
		"zircon zircon zircon",
		"zircon ledger zircon ledger zircon ledger zircon",
		"a ledger that never names the mineral",
	}
	for i, text := range texts {
		mustApply(t, ix, pgBatch(fmt.Sprintf("s-pgidx-a%d", i), pgOwnerA, "main", 1, unit("1", 0, transcript.HumanText, text)))
	}
}

func searchA(t *testing.T, ix *pgstore.TranscriptIndex, limit int) []string {
	t.Helper()
	page, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: limit})
	if err != nil {
		t.Fatal(err)
	}
	hits := page.Hits
	var out []string
	for _, h := range hits {
		out = append(out, fmt.Sprintf("%s#%d@%.6f", h.Root, h.Seq, h.Rank))
	}
	return out
}

// TestTheRankingOfOneOwnersHitsIgnoresEveryOtherOwnersRows — EXIT CRITERION (c): owner A's hits — the
// set, the ORDER and each RANK VALUE — are identical before and after another owner's rows are added,
// rows chosen to move any corpus statistic (two hundred documents, most repeating the term, some
// sharing A's exact texts). And at a limit smaller than A's hit count, the page holds A's best hits,
// not fewer because B's ranked above them.
//
// Mutants, each RED here (measured): `s.owner = $2` dropped from the WHERE (B's hits are A's), and
// `ts_rank` divided by the corpus's match count (every rank value moves).
func TestTheRankingOfOneOwnersHitsIgnoresEveryOtherOwnersRows(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	rankWorld(t, ix)
	before, page := searchA(t, ix, 50), searchA(t, ix, 2)
	if len(before) != 4 {
		t.Fatalf("INSTRUMENT CONTROL: owner A has %d hits, want 4 (the fifth never names the term): %v", len(before), before)
	}
	ranks := map[string]bool{}
	for _, h := range before {
		ranks[h[strings.LastIndex(h, "@"):]] = true
	}
	if len(ranks) != 4 {
		t.Fatalf("INSTRUMENT CONTROL: A's ranks are not pairwise distinct (%v), so an order change could hide", before)
	}
	for i := 0; i < 200; i++ {
		text := strings.Repeat("zircon ", 1+i%9) + "padding words"
		if i%10 == 0 {
			text = "zircon zircon zircon" // one of A's own texts, under another owner
		}
		mustApply(t, ix, pgBatch(fmt.Sprintf("s-pgidx-b%03d", i), pgOwnerB, "main", 1, unit("1", 0, transcript.HumanText, text)))
	}
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units u JOIN transcript_sessions s USING (root) WHERE s.owner = $1`, pgOwnerB); n != 200 {
		t.Fatalf("INSTRUMENT CONTROL: %d hidden rows, want 200", n)
	}
	after, pageAfter := searchA(t, ix, 50), searchA(t, ix, 2)
	t.Logf("before: %v", before)
	t.Logf("after:  %v", after)
	if !slices.Equal(before, after) {
		t.Errorf("owner A's ranking moved when another owner's rows were added:\n  before %v\n  after  %v", before, after)
	}
	if !slices.Equal(page, pageAfter) || len(pageAfter) != 2 {
		t.Errorf("owner A's first page moved: before %v, after %v", page, pageAfter)
	}
}

// TestTheSearchTextIsNeverSQL — injection safety: every hostile string is a QUERY (parsed by
// `websearch_to_tsquery`, which accepts any input), answered without error, and the tables are intact
// after. POSITIVE CONTROL: a text holding a quote and a double quote is FOUND by a query naming it, so
// the parser is not simply matching nothing.
func TestTheSearchTextIsNeverSQL(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	rankWorld(t, ix)
	mustApply(t, ix, pgBatch("s-pgidx-quote", pgOwnerA, "main", 1, unit("1", 0, transcript.HumanText, `ask O'Brien about the "quoted" zircon`)))
	rows := countRows(t, db, `SELECT count(*) FROM transcript_units`)
	for _, q := range []string{
		`'; DROP TABLE transcript_units; --`, `") OR 1=1 --`, `zircon' OR '1'='1`, `\`, `'`, `"`, `"unterminated`,
		`!!!`, `& | ! <->`, `zircon:*`, `-zircon`, `zircon or`, `or or or`, `$1`, `%`, `_`, "\x01\x02", "zircon\x00",
		`(((`, `)))`, strings.Repeat("(", 200), `\u0000`, `E'\\x00'`,
	} {
		if _, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: q, Limit: 10}); err != nil {
			if errors.Is(err, transcript.ErrQueryUnsearchable) {
				continue // an exclusion-only query is refused as the query's fault, by design
			}
			if strings.Contains(q, "\x00") {
				continue // a NUL never reaches here: `transcript.ParseLogQuery` is upstream, and lib/pq refuses it client-side
			}
			t.Errorf("query %q: %v", q, err)
		}
	}
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units`); n != rows {
		t.Fatalf("the table holds %d rows after the hostile queries, %d before", n, rows)
	}
	page, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: `O'Brien "quoted"`, Limit: 10})
	hits := page.Hits
	if err != nil || len(hits) != 1 || hits[0].Root != "s-pgidx-quote" {
		t.Fatalf("POSITIVE CONTROL: a query naming the quoted text found %v (%v)", hits, err)
	}
	if !strings.Contains(hits[0].Snippet, "**") {
		t.Errorf("the snippet %q does not mark the match", hits[0].Snippet)
	}
}

// TestSearchAndListFilterAndPage — the filters each narrow (session, cwd prefix, the time window with
// `until` EXCLUSIVE), and two pages are disjoint and together the whole.
func TestSearchAndListFilterAndPage(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	for i := 0; i < 6; i++ {
		u := unit("1", 0, transcript.HumanText, "zircon")
		u.At = pgT0.Add(time.Duration(i) * time.Hour)
		b := pgBatch(fmt.Sprintf("s-pgidx-f%d", i), pgOwnerA, "main", 1, u)
		b.Session.FirstAt, b.Session.LastAt = u.At, u.At
		b = inDir(b, b.Session.Cwd)
		if i >= 3 {
			b = inDir(b, "/other/place")
		}
		mustApply(t, ix, b)
	}
	ctx := context.Background()
	n := func(q transcript.IndexSearch) int {
		q.Owner, q.Query = pgOwnerA, "zircon"
		if q.Limit == 0 {
			q.Limit = 50
		}
		page, err := ix.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Hits)
	}
	for name, tc := range map[string]struct {
		q    transcript.IndexSearch
		want int
	}{
		"all":                  {transcript.IndexSearch{}, 6},
		"one session":          {transcript.IndexSearch{Session: "s-pgidx-f2"}, 1},
		"a cwd prefix":         {transcript.IndexSearch{Cwd: "/other"}, 3},
		"a prefix, not a LIKE": {transcript.IndexSearch{Cwd: "/work/s-pgidx-f_"}, 0},
		// `cwd_under` (`cairn log`'s default repo scope): the directory itself or below it, at a
		// path-component boundary, any of several, never a string prefix and never a LIKE —
		// `transcriptwire.CwdUnderAny`'s cases, here measured in SQL.
		"under a parent":                 {transcript.IndexSearch{CwdUnder: []string{"/other"}}, 3},
		"under, the dir itself":          {transcript.IndexSearch{CwdUnder: []string{"/other/place"}}, 3},
		"under, a trailing slash":        {transcript.IndexSearch{CwdUnder: []string{"/other/place/"}}, 3},
		"under is not a string prefix":   {transcript.IndexSearch{CwdUnder: []string{"/other/pla"}}, 0},
		"under is not a LIKE":            {transcript.IndexSearch{CwdUnder: []string{"/work/s-pgidx-f_"}}, 0},
		"under any of several":           {transcript.IndexSearch{CwdUnder: []string{"/work/s-pgidx-f0", "/nowhere", "/work/s-pgidx-f2"}}, 2},
		"under, with a cwd prefix (AND)": {transcript.IndexSearch{Cwd: "/work", CwdUnder: []string{"/other"}}, 0},
		"since (inclusive)":              {transcript.IndexSearch{Since: pgT0.Add(2 * time.Hour)}, 4},
		"until (exclusive)":              {transcript.IndexSearch{Until: pgT0.Add(2 * time.Hour)}, 2},
	} {
		if got := n(tc.q); got != tc.want {
			t.Errorf("%s: %d hits, want %d", name, got, tc.want)
		}
	}
	r1, _ := ix.Search(ctx, transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 4})
	r2, _ := ix.Search(ctx, transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 4, Offset: 4})
	p1, p2 := r1.Hits, r2.Hits
	seen := map[string]bool{}
	for _, h := range append(p1, p2...) {
		seen[h.Root] = true
	}
	if len(p1) != 4 || len(p2) != 2 || len(seen) != 6 {
		t.Errorf("pages of %d and %d covering %d sessions, want 4, 2 and 6", len(p1), len(p2), len(seen))
	}
	sessions, err := ix.Sessions(ctx, transcript.IndexList{Owner: pgOwnerA, Limit: 50, Until: pgT0.Add(3 * time.Hour)})
	if err != nil || len(sessions) != 3 || sessions[0].Root != "s-pgidx-f2" {
		t.Errorf("sessions before 03:00 are %v (%v), want three, newest (f2) first", sessions, err)
	}
	for name, tc := range map[string]struct {
		under []string
		want  int
	}{
		"none":            {nil, 6},
		"a parent":        {[]string{"/other"}, 3},
		"a string prefix": {[]string{"/other/pla"}, 0},
		"two dirs":        {[]string{"/work/s-pgidx-f1", "/other/place"}, 4},
	} {
		got, err := ix.Sessions(ctx, transcript.IndexList{Owner: pgOwnerA, Limit: 50, CwdUnder: tc.under})
		if err != nil || len(got) != tc.want {
			t.Errorf("%s: sessions under %q: %d (%v), want %d", name, tc.under, len(got), err, tc.want)
		}
	}
	if other, _ := ix.Sessions(ctx, transcript.IndexList{Owner: pgOwnerB, Limit: 50}); len(other) != 0 {
		t.Errorf("owner B lists %d of owner A's sessions", len(other))
	}
}

// TestForgetRemovesEveryRowOfTheRoot — the session row, its units and its cursors, through the
// foreign keys; another root's rows untouched.
func TestForgetRemovesEveryRowOfTheRoot(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	for _, root := range []string{"s-pgidx-gone", "s-pgidx-kept"} {
		mustApply(t, ix, pgBatch(root, pgOwnerA, "main", 1, unit("1", 0, transcript.HumanText, "zircon")))
		mustApply(t, ix, pgBatch(root, pgOwnerA, "subagent:x1", 1, unit("1", 0, transcript.AgentPrompt, "zircon")))
	}
	if err := ix.Forget(context.Background(), "s-pgidx-gone"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"transcript_sessions", "transcript_units", "transcript_index_cursors", "transcript_session_cwds"} {
		if n := countRows(t, db, `SELECT count(*) FROM `+table+` WHERE root = 's-pgidx-gone'`); n != 0 {
			t.Errorf("%s holds %d row(s) of the forgotten root", table, n)
		}
		if n := countRows(t, db, `SELECT count(*) FROM `+table+` WHERE root = 's-pgidx-kept'`); n == 0 {
			t.Errorf("POSITIVE CONTROL: %s holds nothing of the kept root", table)
		}
	}
}

// TestTheRepoScopeIsPerRecordInSQL — the SQL half of `internal/transcript`'s TestTheRepoScopeIsPerRecord:
// one session launched in `/w/a` that then worked in `/w/b-client` (and once in `/w/a-other`, a sibling
// whose NAME starts like `/w/a`), and one that only ran in `/w/b-client`. A search keeps the hits whose
// own unit is in scope; a filtered list names each session with ANY directory row in scope, answering
// the earliest-first passing directory, ITS prompt, and the span over every passing one. RED at
// 5f9e69c: the filters tested `transcript_sessions.cwd`, the session's first directory.
func TestTheRepoScopeIsPerRecordInSQL(t *testing.T) {
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	at := func(m int) time.Time { return pgT0.Add(time.Duration(m) * time.Minute) }
	u := func(seq int, dir, text string) transcript.IndexUnit {
		x := unit(fmt.Sprint(seq), 0, transcript.HumanText, text)
		x.Seq, x.At, x.Cwd = int64(seq), at(seq), dir
		return x
	}
	ab := pgBatch("s-pgidx-ab", pgOwnerA, "main", 5, u(1, "/w/a", "zircon alpha"), u(2, "/w/a", "zircon alpha two"),
		u(3, "/w/b-client", "zircon bravo"), u(4, "/w/b-client", "zircon bravo two"), u(5, "/w/a-other", "zircon sibling"))
	for i, d := range []string{"/w/a", "/w/a", "/w/b-client", "/w/b-client", "/w/a-other"} {
		ab.Units[i].Cwd = d
	}
	ab.Session.Cwd, ab.Session.FirstAt, ab.Session.LastAt, ab.Session.FirstPrompt = "/w/a", at(1), at(5), "zircon alpha"
	ab.Cwds = []transcript.IndexCwd{{Cwd: "/w/a", FirstPrompt: "zircon alpha", FirstAt: at(1), LastAt: at(2)},
		{Cwd: "/w/b-client", FirstPrompt: "zircon bravo", FirstAt: at(3), LastAt: at(4)},
		{Cwd: "/w/a-other", FirstPrompt: "zircon sibling", FirstAt: at(5), LastAt: at(5)}}
	mustApply(t, ix, ab)
	b2 := inDir(pgBatch("s-pgidx-b2", pgOwnerA, "main", 1, u(9, "", "zircon second")), "/w/b-client")
	b2.Session.FirstAt, b2.Session.LastAt, b2.Session.FirstPrompt = at(9), at(9), "zircon second"
	b2.Cwds[0].FirstPrompt, b2.Cwds[0].FirstAt, b2.Cwds[0].LastAt = "zircon second", at(9), at(9)
	mustApply(t, ix, b2)
	ctx := context.Background()
	hits := func(q transcript.IndexSearch) []string {
		t.Helper()
		q.Owner, q.Query, q.Limit = pgOwnerA, "zircon", 50
		page, err := ix.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range page.Hits {
			out = append(out, fmt.Sprintf("%s#%d@%s", h.Root, h.Seq, h.Cwd))
		}
		slices.Sort(out)
		return out
	}
	for name, tc := range map[string]struct {
		q    transcript.IndexSearch
		want []string
	}{
		"repo A":       {transcript.IndexSearch{CwdUnder: []string{"/w/a"}}, []string{"s-pgidx-ab#1@/w/a", "s-pgidx-ab#2@/w/a"}},
		"client B":     {transcript.IndexSearch{CwdUnder: []string{"/w/b-client"}}, []string{"s-pgidx-ab#3@/w/b-client", "s-pgidx-ab#4@/w/b-client", "s-pgidx-b2#9@/w/b-client"}},
		"A + sibling":  {transcript.IndexSearch{CwdUnder: []string{"/w/a", "/w/a-other"}}, []string{"s-pgidx-ab#1@/w/a", "s-pgidx-ab#2@/w/a", "s-pgidx-ab#5@/w/a-other"}},
		"--cwd prefix": {transcript.IndexSearch{Cwd: "/w/b"}, []string{"s-pgidx-ab#3@/w/b-client", "s-pgidx-ab#4@/w/b-client", "s-pgidx-b2#9@/w/b-client"}},
	} {
		if got := hits(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("search, %s: %v\nwant %v", name, got, tc.want)
		}
	}
	rows := func(q transcript.IndexList) []string {
		t.Helper()
		q.Owner, q.Limit = pgOwnerA, 50
		got, err := ix.Sessions(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range got {
			out = append(out, fmt.Sprintf("%s@%s|%s|%s..%s", r.Root, r.Cwd, r.FirstPrompt, r.FirstAt.Format("15:04"), r.LastAt.Format("15:04")))
		}
		return out
	}
	for name, tc := range map[string]struct {
		q    transcript.IndexList
		want []string
	}{
		"repo A":      {transcript.IndexList{CwdUnder: []string{"/w/a"}}, []string{"s-pgidx-ab@/w/a|zircon alpha|03:01..03:02"}},
		"client B":    {transcript.IndexList{CwdUnder: []string{"/w/b-client"}}, []string{"s-pgidx-b2@/w/b-client|zircon second|03:09..03:09", "s-pgidx-ab@/w/b-client|zircon bravo|03:03..03:04"}},
		"A + sibling": {transcript.IndexList{CwdUnder: []string{"/w/a-other", "/w/a"}}, []string{"s-pgidx-ab@/w/a|zircon alpha|03:01..03:05"}},
		"nowhere":     {transcript.IndexList{CwdUnder: []string{"/w/c"}}, nil},
		"no filter":   {transcript.IndexList{}, []string{"s-pgidx-b2@/w/b-client|zircon second|03:09..03:09", "s-pgidx-ab@/w/a|zircon alpha|03:01..03:05"}},
	} {
		if got := rows(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("list, %s: %v\nwant %v", name, got, tc.want)
		}
	}
	// The per-directory rows MERGE: a later batch's prompt does not replace the first, the span widens.
	more := pgBatch("s-pgidx-ab", pgOwnerA, "main", 6)
	more.Session = ab.Session
	more.Cwds = []transcript.IndexCwd{{Cwd: "/w/b-client", FirstPrompt: "a later prompt", FirstAt: at(6), LastAt: at(7)}}
	mustApply(t, ix, more)
	if got := rows(transcript.IndexList{CwdUnder: []string{"/w/b-client"}, Session: "s-pgidx-ab"}); !slices.Equal(got,
		[]string{"s-pgidx-ab@/w/b-client|zircon bravo|03:03..03:07"}) {
		t.Errorf("after a later batch the directory row is %v", got)
	}
}

// TestMigrationFiveReindexesAVersionFourDatabaseInPlace — the up-path and the BACKFILL path: a unit
// written at version 4 has no directory, so after migrating it carries `cwd = ”` and its stream's
// cursor is ZEROED. A scoped search keeps nothing (fail closed) while an unscoped one still answers;
// the indexer's re-read then replaces the row BY KEY with one that carries its directory — one row, as
// before, now in scope.
func TestMigrationFiveReindexesAVersionFourDatabaseInPlace(t *testing.T) {
	db := openTestDBWith(t, pgstore.OpenThroughForTest(4))
	ctx := context.Background()
	for _, stmt := range []string{
		`INSERT INTO transcript_sessions (root, owner, host, runtime, cwd, first_at, last_at) VALUES ('s-pgidx-v4', '` + pgOwnerA + `', 'host-a', 'claude', '/w/a', '2000-01-02T03:00:00Z', '2000-01-02T03:00:00Z')`,
		`INSERT INTO transcript_units (root, stream, ukey, unit, seq, at, class, text, text_bytes) VALUES ('s-pgidx-v4', 'main', '1', 0, 1, '2000-01-02T03:00:00Z', 'human-text', 'zircon', 6)`,
		`INSERT INTO transcript_index_cursors (root, stream, through) VALUES ('s-pgidx-v4', 'main', 7)`,
	} {
		if _, err := db.SQL().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units WHERE cwd = ''`); n != 1 {
		t.Fatalf("after migrating, %d units with no directory, want the 1 written at version 4", n)
	}
	if n := countRows(t, db, `SELECT through FROM transcript_index_cursors WHERE root = 's-pgidx-v4'`); n != 0 {
		t.Fatalf("after migrating, the cursor is %d, want 0 (the backfill re-reads the stream)", n)
	}
	ix := pgstore.NewTranscriptIndex(db)
	scoped := transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50, CwdUnder: []string{"/w/a"}}
	if page, err := ix.Search(ctx, scoped); err != nil || len(page.Hits) != 0 {
		t.Fatalf("before the re-read a scoped search answers %d hit(s) (%v), want none", len(page.Hits), err)
	}
	if page, err := ix.Search(ctx, transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50}); err != nil || len(page.Hits) != 1 {
		t.Fatalf("CONTROL: before the re-read an unscoped search answers %d hit(s) (%v), want 1", len(page.Hits), err)
	}
	// The re-read: the same key, now with its record's directory.
	re := inDir(pgBatch("s-pgidx-v4", pgOwnerA, "main", 7, unit("1", 0, transcript.HumanText, "zircon")), "/w/a")
	mustApply(t, ix, re)
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units WHERE root = 's-pgidx-v4'`); n != 1 {
		t.Errorf("the re-read left %d unit rows, want the 1 it replaced", n)
	}
	if page, err := ix.Search(ctx, scoped); err != nil || len(page.Hits) != 1 || page.Hits[0].Cwd != "/w/a" {
		t.Errorf("after the re-read a scoped search answers %+v (%v), want the one hit in /w/a", page.Hits, err)
	}
}

// TestTheDocumentedIndexDropSucceedsAndReUpgrades — `refuseFromTheFuture`'s recipe for DROPPING the
// derived index (versions 4 and 5), exactly as written there: it runs over an index holding rows of
// every table — round 1 🟢4 of cairn#329, the version-4 recipe failed on version 5's foreign key — and
// a re-upgrade re-creates every table.
func TestTheDocumentedIndexDropSucceedsAndReUpgrades(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	mustApply(t, pgstore.NewTranscriptIndex(db), pgBatch("s-pgidx-drop", pgOwnerA, "main", 1, unit("1", 0, transcript.HumanText, "zircon")))
	if n := countRows(t, db, `SELECT count(*) FROM transcript_session_cwds`); n != 1 {
		t.Fatalf("INSTRUMENT CONTROL: %d directory rows, want 1 (the foreign key the drop must survive)", n)
	}
	for _, stmt := range []string{
		`DELETE FROM schema_migrations WHERE version IN (5, 4)`,
		`DROP VIEW IF EXISTS log_units, log_sessions`,
		`DROP TABLE transcript_session_cwds, transcript_index_cursors, transcript_units, transcript_sessions`,
	} {
		if _, err := db.SQL().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("the documented recipe fails at %q: %v", stmt, err)
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("re-upgrading after the drop: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name LIKE 'transcript\_%'`); n != 4 {
		t.Errorf("after the re-upgrade %d transcript tables, want 4", n)
	}
}

// TestMigrationFourUpgradesAVersionThreeDatabase — the up-path from the deployed schema.
func TestMigrationFourUpgradesAVersionThreeDatabase(t *testing.T) {
	db := openTestDBWith(t, pgstore.OpenThroughForTest(3))
	const tables = `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name LIKE 'transcript\_%'`
	if n := countRows(t, db, tables); n != 0 {
		t.Fatalf("a version-3 database already has %d transcript tables", n)
	}
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Three from version 4, and `transcript_session_cwds` from version 5 (this migrates to the newest).
	if n := countRows(t, db, tables); n != 4 {
		t.Fatalf("after migrating, %d transcript tables, want 4", n)
	}
}

// TestTheTranscriptIndexRollbackRecipeLetsAnOlderBuildStartAndReUpgrades — the recipe on
// `refuseFromTheFuture` for version 4, in its three steps.
func TestTheTranscriptIndexRollbackRecipeLetsAnOlderBuildStartAndReUpgrades(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	mustApply(t, pgstore.NewTranscriptIndex(db), pgBatch("s-pgidx-rb", pgOwnerA, "main", 1, unit("1", 0, transcript.HumanText, "zircon")))
	if err := pgstore.OlderBuildRefusalForTest(ctx, db, 3); err == nil {
		t.Fatal("an older build would START against a version-4 database — the refusal the recipe exists for is gone")
	}
	// Version 5 first: an older build refuses ANY version it does not know.
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM schema_migrations WHERE version IN (5, 4)`); err != nil {
		t.Fatal(err)
	}
	if err := pgstore.OlderBuildRefusalForTest(ctx, db, 3); err != nil {
		t.Fatalf("after the recipe an older build still refuses: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("re-upgrading over the tables the rollback left: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM transcript_units`); n != 1 {
		t.Fatalf("after rollback and re-upgrade, %d unit rows, want the 1 indexed before", n)
	}
}

// ---------------------------------------------------------------- end to end: archive → indexer → index

var pgViewer = transcript.Viewer{Principal: control.Principal{Kind: control.KindUser, ID: "usr_pgidx_a"}}

func pgRecheck(t *testing.T) *redact.Redactor {
	t.Helper()
	red, err := redact.New(redact.SelfTestKey(41), nil)
	if err != nil {
		t.Fatal(err)
	}
	return red
}

// e2eRig is a real archive whose deletion cascade is wired to a real indexer over a real index.
type e2eRig struct {
	db *pgstore.DB
	a  *archive.Archive
	x  *transcript.Indexer
	s  *transcript.Store
}

func newE2E(t *testing.T, now func() time.Time) *e2eRig {
	t.Helper()
	db := openTestDB(t)
	ix := pgstore.NewTranscriptIndex(db)
	x := transcript.NewIndexer(ix, 0, func(line string) { t.Log(line) })
	a, err := archive.Open(archive.Config{Dir: t.TempDir(), Retention: transcripttest.Retention, Quota: 1 << 30,
		Recheck: pgRecheck(t), Now: now, Derived: x})
	if err != nil {
		t.Fatal(err)
	}
	s := transcript.NewStore(a, t.TempDir()).WithPolicy(transcript.Policy{SingleUser: true}).WithIndex(ix)
	return &e2eRig{db: db, a: a, x: x, s: s}
}

func (r *e2eRig) index(t *testing.T, roots ...string) {
	t.Helper()
	for _, root := range roots {
		if err := r.x.IndexRoot(context.Background(), r.s, root); err != nil {
			t.Fatalf("indexing %s: %v", root, err)
		}
	}
}

func (r *e2eRig) rows(t *testing.T, root string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"transcript_sessions", "transcript_units", "transcript_index_cursors"} {
		out[table] = countRows(t, r.db, `SELECT count(*) FROM `+table+` WHERE root = $1`, root)
	}
	return out
}

var e2eRecords = []string{
	`{"type":"user","timestamp":"2000-01-02T03:00:00Z","cwd":"/work/alpha","message":{"role":"user","content":"find the zircon ledger"}}`,
	`{"type":"assistant","timestamp":"2000-01-02T03:00:01Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"a private musing","signature":"c2ln"},{"type":"text","text":"looking for the zircon ledger"},{"type":"tool_use","id":"toolu_e2e1","name":"Grep","input":{"pattern":"zircon"}}]}}`,
	`{"type":"user","timestamp":"2000-01-02T03:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_e2e1","content":"ledger.md: zircon"}]},"toolUseResult":{"stdout":"ledger.md: zircon"}}`,
	`{"type":"attachment","attachment":{"type":"hook_success"}}`,
}

// TestEveryToolAnswersTheOneMissForADeletedSessionAndItsRowsAreGone — EXIT CRITERION (b) against the
// real index: for the owner's delete, a withdrawal and the retention sweep, the session's rows leave
// ALL THREE tables in the cascade, and search, list (each naming the session) and the records route
// `log read` asks all answer `transcriptwire.UnseenBody` — the same body as a session never stored.
// RED with the cascade's `Derived.Forget` call removed (measured: 1 session, 4 unit and 1 cursor row
// left in each case).
func TestEveryToolAnswersTheOneMissForADeletedSessionAndItsRowsAreGone(t *testing.T) {
	ask := func(t *testing.T, r *e2eRig, route string, q url.Values) (int, string) {
		t.Helper()
		var code int
		var body []byte
		var err error
		if route == transcriptwire.RouteRecords {
			code, body, err = r.s.Answer(pgViewer, route, q)
		} else {
			code, body, err = r.s.AnswerLog(context.Background(), pgViewer, route, q)
		}
		if err != nil {
			t.Fatal(err)
		}
		return code, string(body)
	}
	for _, how := range []string{"owner-delete", "withdrawn", "retention"} {
		t.Run(how, func(t *testing.T) {
			clock := transcripttest.Clock
			r := newE2E(t, func() time.Time { return clock })
			for _, root := range []string{"s-pgidx-gone", "s-pgidx-kept"} {
				transcripttest.Append(t, r.a, transcripttest.Session{Root: root, Owner: pgOwnerA}, "main", e2eRecords)
			}
			r.index(t, "s-pgidx-gone", "s-pgidx-kept")
			if got := r.rows(t, "s-pgidx-gone"); got["transcript_units"] != 4 || got["transcript_sessions"] != 1 {
				t.Fatalf("INSTRUMENT CONTROL: before the deletion the session's rows are %v", got)
			}
			if code, body := ask(t, r, transcriptwire.RouteLogSearch, url.Values{"q": {"zircon"}, "session": {"s-pgidx-gone"}}); code != 200 ||
				!strings.Contains(body, "s-pgidx-gone") {
				t.Fatalf("INSTRUMENT CONTROL: before the deletion its search answers %d %s", code, body)
			}
			switch how {
			case "owner-delete":
				owner := transcript.Viewer{Principal: pgViewer.Principal}
				if ok, err := r.s.Delete(owner, "s-pgidx-gone"); !ok || err != nil {
					t.Fatalf("delete: %v %v", ok, err)
				}
			case "withdrawn":
				if ok, err := r.a.Withdraw(archive.Uploader{Owner: pgOwnerA, Host: transcripttest.Host}, "s-pgidx-gone"); !ok || err != nil {
					t.Fatalf("withdraw: %v %v", ok, err)
				}
			case "retention":
				clock = clock.Add(transcripttest.Retention)
				transcripttest.Append(t, r.a, transcripttest.Session{Root: "s-pgidx-kept", Owner: pgOwnerA}, "main",
					[]string{`{"type":"user","message":{"role":"user","content":"still here"}}`})
				clock = clock.Add(time.Hour)
				if swept, err := r.a.Sweep(); err != nil || !slices.Equal(swept, []string{"s-pgidx-gone"}) {
					t.Fatalf("the sweep deleted %v (%v)", swept, err)
				}
			}
			if got := r.rows(t, "s-pgidx-gone"); got["transcript_sessions"]+got["transcript_units"]+got["transcript_index_cursors"] != 0 {
				t.Errorf("after %s the index still holds %v for the session", how, got)
			}
			for name, q := range map[string]struct {
				route string
				q     url.Values
			}{
				"search":       {transcriptwire.RouteLogSearch, url.Values{"q": {"zircon"}, "session": {"s-pgidx-gone"}}},
				"list":         {transcriptwire.RouteLogList, url.Values{"session": {"s-pgidx-gone"}}},
				"read":         {transcriptwire.RouteRecords, url.Values{"session": {"s-pgidx-gone"}, "view": {"raw"}}},
				"never-stored": {transcriptwire.RouteLogSearch, url.Values{"q": {"zircon"}, "session": {"s-pgidx-never"}}},
				"read, never":  {transcriptwire.RouteRecords, url.Values{"session": {"s-pgidx-never"}}},
			} {
				if code, body := ask(t, r, q.route, q.q); code != http.StatusNotFound || body != transcriptwire.UnseenBody {
					t.Errorf("%s: %d %q, want 404 %q", name, code, body, transcriptwire.UnseenBody)
				}
			}
			if code, body := ask(t, r, transcriptwire.RouteLogSearch, url.Values{"q": {"zircon"}}); code != 200 ||
				strings.Contains(body, "s-pgidx-gone") || !strings.Contains(body, "s-pgidx-kept") {
				t.Errorf("an unfiltered search answers %d %s — want the kept session only", code, body)
			}
		})
	}
}

// TestTheRealIndexHoldsTheClassifiersUnitsAndNoThinking — EXIT CRITERION (a) against the real index,
// on a Claude Code session with a subagent and an opencode session shipped twice (a part changed): per
// stream, the rows equal the classifier's indexed-class units counted by hand, and no row holds the
// thinking text. (The whole synthetic world is counted against the in-memory index in
// `internal/transcript`, which reads the generator's file; this is the same relationship through the
// SQL.)
func TestTheRealIndexHoldsTheClassifiersUnitsAndNoThinking(t *testing.T) {
	r := newE2E(t, func() time.Time { return transcripttest.Clock })
	cc := transcripttest.Session{Root: "s-pgidx-cc", Owner: pgOwnerA}
	transcripttest.Append(t, r.a, cc, "main", e2eRecords)
	transcripttest.Append(t, r.a, cc, "subagent:a1", []string{
		// A subagent's records name their own cwd, as Claude Code writes them: the directory is per
		// RECORD (migration 5), and a stream naming none has none.
		`{"type":"user","isSidechain":true,"cwd":"/work/alpha","message":{"role":"user","content":"the parent's zircon prompt"}}`,
		`{"type":"assistant","isSidechain":true,"cwd":"/work/alpha","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`})
	oc := transcripttest.Session{Root: "ses_pgidxoc01", Owner: pgOwnerA, Runtime: "opencode"}
	transcripttest.Append(t, r.a, oc, "main", []string{
		`{"id":"ses_pgidxoc01","directory":"/work/beta"}`,
		`{"id":"msg_u1","role":"user","time":{"created":946782000000}}`,
		`{"id":"prt_1","messageID":"msg_u1","type":"text","text":"zircon in opencode"}`,
		`{"id":"msg_a1","role":"assistant"}`,
		`{"id":"prt_2","messageID":"msg_a1","type":"reasoning","text":"a private musing"}`,
		`{"id":"prt_3","messageID":"msg_a1","type":"tool","tool":"bash","callID":"c1","state":{"status":"running","input":{"command":"ls"}}}`,
	}, "info@01", "msg:msg_u1@01", "prt:prt_1@01", "msg:msg_a1@01", "prt:prt_2@01", "prt:prt_3@01")
	r.index(t, "s-pgidx-cc", "ses_pgidxoc01")
	transcripttest.Append(t, r.a, oc, "main", []string{
		`{"id":"prt_3","messageID":"msg_a1","type":"tool","tool":"bash","callID":"c1","state":{"status":"completed","input":{"command":"ls"},"output":"zircon.txt"}}`,
	}, "prt:prt_3@02")
	r.index(t, "ses_pgidxoc01")
	// An upload of bookkeeping alone: a batch with no keys, which only moves the cursor.
	transcripttest.Append(t, r.a, cc, "main", []string{`{"type":"attachment","attachment":{"type":"hook_success"}}`})
	r.index(t, "s-pgidx-cc")
	if c, err := pgstore.NewTranscriptIndex(r.db).Cursors(context.Background(), "s-pgidx-cc"); err != nil || c["main"] != (transcript.Cursor{Through: 5, Cwd: "/work/alpha"}) {
		t.Fatalf("after a bookkeeping-only upload the cursor is %v (%v), want main=5 in /work/alpha (the cwd carried "+
			"past the cwd-less record, stored with the cursor)", c, err)
	}
	want := map[string]int{
		"s-pgidx-cc/main":        4, // the prompt, the text, the call, the result (the thinking block is not one)
		"s-pgidx-cc/subagent:a1": 2, // the parent's prompt, the subagent's text
		"ses_pgidxoc01/main":     3, // the user text, the call, the result (the reasoning part is not one)
	}
	for key, n := range want {
		root, stream, _ := strings.Cut(key, "/")
		got := countRows(t, r.db, `SELECT count(*) FROM transcript_units WHERE root = $1 AND stream = $2`, root, stream)
		t.Logf("%s: classifier=%d index=%d", key, n, got)
		if got != n {
			t.Errorf("%s holds %d rows, the classifier says %d", key, got, n)
		}
	}
	if n := countRows(t, r.db, `SELECT count(*) FROM transcript_units WHERE text LIKE '%private musing%'`); n != 0 {
		t.Errorf("%d rows hold thinking text", n)
	}
	var result string
	if err := r.db.SQL().QueryRow(`SELECT text FROM transcript_units WHERE root = 'ses_pgidxoc01' AND class = 'tool-result'`).Scan(&result); err != nil ||
		result != "zircon.txt" {
		t.Errorf("the opencode result reads %q (%v), want its LAST version's output", result, err)
	}
	body, err := r.s.Search(context.Background(), pgViewer, transcript.LogQuery{Query: "zircon", Limit: 50})
	if err != nil || len(body.Hits) == 0 {
		t.Fatalf("the store's search found %v (%v)", body, err)
	}
	for _, h := range body.Hits {
		if h.Kind == "tool-result" && h.Session == "s-pgidx-cc" && h.Tool != "Grep" {
			t.Errorf("the Claude result is indexed under tool %q, want its call's Grep", h.Tool)
		}
		if h.Cwd == "" {
			t.Errorf("hit %s #%d carries no cwd", h.Session, h.Seq)
		}
	}
	// Round 1 🟡2 of cairn#329: an opencode unit carries its session's `directory`, so the repo scope
	// keeps the opencode session's units under /work/beta and the Claude session's under /work/alpha.
	for dir, want := range map[string]string{"/work/beta": "ses_pgidxoc01", "/work/alpha": "s-pgidx-cc"} {
		body, err := r.s.Search(context.Background(), pgViewer, transcript.LogQuery{Query: "zircon", Limit: 50, CwdUnder: []string{dir}})
		if err != nil || len(body.Hits) == 0 {
			t.Fatalf("the search under %s found %v (%v)", dir, body.Hits, err)
		}
		for _, h := range body.Hits {
			if h.Session != want || h.Cwd != dir {
				t.Errorf("the search under %s answered %s #%d in %q, want only %s's units there", dir, h.Session, h.Seq, h.Cwd, want)
			}
		}
	}
}

// ---------------------------------------------------------------- the search's bounds (latency)

// boundWorld is owner A's five "zircon" units at pgNow minus one to five hours — inside the window —
// where the OLDEST says the word the most, so it out-ranks every newer one.
var pgNow = time.Date(2000, 6, 1, 12, 0, 0, 0, time.UTC)

func boundWorld(t *testing.T) *pgstore.TranscriptIndex {
	t.Helper()
	db := openTestDB(t)
	db.Now = func() time.Time { return pgNow }
	ix := pgstore.NewTranscriptIndex(db)
	for i := 1; i <= 5; i++ {
		u := unit("1", 0, transcript.HumanText, strings.Repeat("zircon ", 1+boolInt(i == 5)*9)+"ledger")
		u.At = pgNow.Add(-time.Duration(i) * time.Hour)
		b := pgBatch(fmt.Sprintf("s-pgidx-k%d", i), pgOwnerA, "main", 1, u)
		b.Session.FirstAt, b.Session.LastAt = u.At, u.At
		mustApply(t, ix, b)
	}
	return ix
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func roots(hits []transcript.IndexHit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Root)
	}
	return out
}

// scopedBoundWorld is `boundWorld`'s clock with a SMALL repo beside a busy one: `s-pgidx-small` ran in
// `/w/small` an hour ago; ten `s-pgidx-busy*` sessions ran in `/w/busy`, each with a match inside the
// window and one far outside it. And `s-pgidx-liar`, whose unit NAMES `/w/small` while its directory
// rows say `/w/busy` — rows the indexer never writes, so only the session narrowing can keep it out.
func scopedBoundWorld(t *testing.T) *pgstore.TranscriptIndex {
	t.Helper()
	db := openTestDB(t)
	db.Now = func() time.Time { return pgNow }
	ix := pgstore.NewTranscriptIndex(db)
	small := unit("1", 0, transcript.HumanText, "zircon small")
	small.At = pgNow.Add(-time.Hour)
	b := pgBatch("s-pgidx-small", pgOwnerA, "main", 1, small)
	b.Session.FirstAt, b.Session.LastAt = small.At, small.At
	mustApply(t, ix, inDir(b, "/w/small"))
	for i := 0; i < 10; i++ {
		recent, old := unit("1", 0, transcript.HumanText, "zircon busy"), unit("2", 0, transcript.HumanText, "zircon busy old")
		recent.At, old.At = pgNow.Add(-2*time.Hour), pgNow.Add(-90*24*time.Hour)
		b := pgBatch(fmt.Sprintf("s-pgidx-busy%d", i), pgOwnerA, "main", 2, recent, old)
		b.Session.FirstAt, b.Session.LastAt = old.At, recent.At
		mustApply(t, ix, inDir(b, "/w/busy"))
	}
	liar := unit("1", 0, transcript.HumanText, "zircon liar")
	liar.At = pgNow.Add(-90 * 24 * time.Hour)
	lb := pgBatch("s-pgidx-liar", pgOwnerA, "main", 1, liar)
	lb.Session.FirstAt, lb.Session.LastAt = liar.At, liar.At
	lb = inDir(lb, "/w/busy")
	lb.Units[0].Cwd = "/w/small"
	mustApply(t, ix, lb)
	return ix
}

// TestASmallRepoScopedSearchIsAnsweredByTheWindowStep — round 1 🟡3 of cairn#329: a scoped search
// reads only its repo's sessions, and when every one of its records lies inside the window the WINDOW
// step answers it — no all-time step, so no Partial. Here the all-time step is STALLED: a search that
// reached it would answer Partial. CONTROL: the same query unscoped falls to the stalled all-time step
// and is Partial. RED before: the window step read every session, counted fewer than K matches, and
// always fell to the all-time step.
func TestASmallRepoScopedSearchIsAnsweredByTheWindowStep(t *testing.T) {
	ix := scopedBoundWorld(t)
	defer pgstore.StallTheAllTimeStepForTest()()
	type step struct {
		windowed bool
		roots    []string
	}
	var steps []step
	defer pgstore.RecordSearchStepsForTest(func(w bool, roots []string) { steps = append(steps, step{w, roots}) })()
	got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50,
		CwdUnder: []string{"/w/small"}})
	if err != nil || got.Partial || !slices.Equal(roots(got.Hits), []string{"s-pgidx-small"}) {
		t.Fatalf("a small repo's scoped search: %v partial=%v (%v), want its one hit, not Partial", roots(got.Hits), got.Partial, err)
	}
	if len(steps) != 1 || !steps[0].windowed || !slices.Equal(steps[0].roots, []string{"s-pgidx-small"}) {
		t.Errorf("the steps that ran: %+v, want the window step alone, narrowed to s-pgidx-small", steps)
	}
	if got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50}); err != nil || !got.Partial {
		t.Errorf("CONTROL: the unscoped search answered partial=%v (%v), want Partial (it reaches the stalled all-time step)", got.Partial, err)
	}
	if got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50,
		CwdUnder: []string{"/w/nowhere"}}); err != nil || len(got.Hits) != 0 || got.Partial {
		t.Errorf("a scope naming no session answered %v partial=%v (%v), want nothing", roots(got.Hits), got.Partial, err)
	}
}

// TestAScopedAllTimeStepReadsOnlyTheScopesSessions — when the scope holds records older than the window
// the all-time step runs, and it too reads ONLY the scope's sessions: `s-pgidx-liar`'s unit names
// `/w/small` but its session is not in the scope, so the session narrowing (not the per-unit
// directory) keeps it out. The busy repo's search reaches both steps, each narrowed to its ten sessions.
func TestAScopedAllTimeStepReadsOnlyTheScopesSessions(t *testing.T) {
	ix := scopedBoundWorld(t)
	var steps [][]string
	defer pgstore.RecordSearchStepsForTest(func(_ bool, roots []string) { steps = append(steps, roots) })()
	got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50,
		CwdUnder: []string{"/w/busy"}})
	if err != nil || got.Partial || len(got.Hits) != 20 {
		t.Fatalf("the busy repo's scoped search: %d hits partial=%v (%v), want its 20", len(got.Hits), got.Partial, err)
	}
	if len(steps) != 2 || len(steps[0]) != 11 || len(steps[1]) != 11 {
		t.Errorf("the steps were narrowed to %d sessions, want both steps, each to the 11 with a /w/busy row", len(steps))
	}
	// The liar is in the busy scope by its rows, but its unit names /w/small: kept out per unit.
	for _, h := range got.Hits {
		if h.Root == "s-pgidx-liar" {
			t.Errorf("the busy scope answered the liar's /w/small unit")
		}
	}
	// The small repo gains a record far outside the window, so its search takes the all-time step too —
	// which must not read the liar's old unit naming /w/small: only the session narrowing keeps it out.
	oldUnit := unit("2", 0, transcript.HumanText, "zircon small old")
	oldUnit.At = pgNow.Add(-90 * 24 * time.Hour)
	b := pgBatch("s-pgidx-small", pgOwnerA, "main", 2, oldUnit)
	b.Session.FirstAt, b.Session.LastAt = oldUnit.At, oldUnit.At
	mustApply(t, ix, inDir(b, "/w/small"))
	// A scope holding a unit with NO time is not window-only: only the all-time step reads it.
	timed, untimed := unit("1", 0, transcript.HumanText, "zircon timed"), unit("2", 0, transcript.HumanText, "zircon untimed")
	timed.At, untimed.At = pgNow.Add(-time.Hour), time.Time{}
	ub := pgBatch("s-pgidx-untimed", pgOwnerA, "main", 2, timed, untimed)
	ub.Session.FirstAt, ub.Session.LastAt = timed.At, timed.At
	mustApply(t, ix, inDir(ub, "/w/untimed"))
	if got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50,
		CwdUnder: []string{"/w/untimed"}}); err != nil || len(got.Hits) != 2 {
		t.Errorf("a scope with an untimed unit answered %d hit(s) (%v), want both (the untimed one needs the all-time step)", len(got.Hits), err)
	}
	steps = nil
	old, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 50,
		CwdUnder: []string{"/w/small"}})
	if err != nil || !slices.Equal(roots(old.Hits), []string{"s-pgidx-small", "s-pgidx-small"}) {
		t.Errorf("the small scope with an old record: %v (%v), want s-pgidx-small's two hits only (never the liar)", roots(old.Hits), err)
	}
	if len(steps) != 2 || !slices.Equal(steps[1], []string{"s-pgidx-small"}) {
		t.Errorf("the small scope's steps were narrowed to %v, want the all-time step too, to s-pgidx-small", steps)
	}
}

// TestOnlyTheKMostRecentMatchesAreRanked — the candidate bound: with K shrunk to 3, a search ranks the
// 3 most recent matches only, so the OLDEST unit — the best-ranked of all five — is not a hit, and the
// hits are exactly the three newest. POSITIVE CONTROL: with K at its production value every one of the
// five is a hit and the oldest ranks first. RED with the candidate `LIMIT $9` removed (measured: the
// oldest ranks first under K=3 too). The production values are pinned here as literals (an invariant
// guard: they are what the PR's latency table was measured at).
func TestOnlyTheKMostRecentMatchesAreRanked(t *testing.T) {
	if pgstore.SearchCandidates != 1000 || pgstore.SearchWindow != 7*24*time.Hour || pgstore.SearchBudget != 4*time.Second {
		t.Fatalf("the search bounds moved (K=%d window=%v budget=%v) from what the latency table measured",
			pgstore.SearchCandidates, pgstore.SearchWindow, pgstore.SearchBudget)
	}
	ix := boundWorld(t)
	q := transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 10}
	full, err := ix.Search(context.Background(), q)
	if err != nil || len(full.Hits) != 5 || full.Hits[0].Root != "s-pgidx-k5" {
		t.Fatalf("POSITIVE CONTROL: at K=%d the hits are %v (%v), want all five with the oldest first", pgstore.SearchCandidates, roots(full.Hits), err)
	}
	defer pgstore.ShrinkSearchCandidatesForTest(3)()
	got, err := ix.Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if r := roots(got.Hits); len(r) != 3 || slices.Contains(r, "s-pgidx-k5") || slices.Contains(r, "s-pgidx-k4") || got.Partial {
		t.Fatalf("at K=3 the hits are %v (partial %v), want the three most recent (k1..k3) and not the older, better-ranked k5", r, got.Partial)
	}
}

// TestARareWordOutsideTheWindowIsStillFound — the all-time step: a word whose only match is older than
// the window is found, and the answer is not partial. RED with the all-time step skipped (measured).
func TestARareWordOutsideTheWindowIsStillFound(t *testing.T) {
	ix := boundWorld(t)
	old := unit("1", 0, transcript.HumanText, "a quaternion of zircon")
	old.At = pgNow.Add(-30 * 24 * time.Hour)
	b := pgBatch("s-pgidx-old", pgOwnerA, "main", 1, old)
	b.Session.FirstAt, b.Session.LastAt = old.At, old.At
	mustApply(t, ix, b)
	got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "quaternion", Limit: 10})
	if err != nil || len(got.Hits) != 1 || got.Hits[0].Root != "s-pgidx-old" || got.Partial {
		t.Fatalf("a match older than the window: %v partial=%v (%v), want s-pgidx-old, complete", roots(got.Hits), got.Partial, err)
	}
}

// TestAnAllTimeStepThatRunsOutAnswersTheWindowPartial — the budget: when the all-time step outlives
// what is left of it, the statement timeout cancels it and the search answers the WINDOW step's hits,
// flagged Partial — no error, so no 500. The step is replaced by a real `pg_sleep`, so the cancellation
// is Postgres's own (SQLSTATE 57014), under the savepoint. RED with the 57014 branch removed (measured:
// the search errors). And the transaction is usable after the rollback to the savepoint: the answer
// carries the window's snippets.
func TestAnAllTimeStepThatRunsOutAnswersTheWindowPartial(t *testing.T) {
	ix := boundWorld(t)
	defer pgstore.StallTheAllTimeStepForTest()()
	start := time.Now()
	got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 10})
	if err != nil {
		t.Fatalf("a search whose all-time step ran out failed (%v) — that is the 500 the budget exists to prevent", err)
	}
	if !got.Partial || len(got.Hits) != 5 || got.Hits[0].Snippet == "" {
		t.Fatalf("the answer is %v partial=%v, want the window's five hits with snippets, flagged partial", roots(got.Hits), got.Partial)
	}
	if took := time.Since(start); took > pgstore.SearchBudget+time.Second {
		t.Errorf("the search took %v, past its %v budget", took, pgstore.SearchBudget)
	}
}

// TestTheSearchTransactionSetsWorkMemAndItsTimeout — read back INSIDE the search transaction: `work_mem`
// is the search's 64MB (the server default 4MB made a common word's bitmap lossy) and the statement
// timeout is set. RED with the `SET LOCAL work_mem` removed (measured: 4MB).
func TestTheSearchTransactionSetsWorkMemAndItsTimeout(t *testing.T) {
	ix := boundWorld(t)
	var workMem, timeout string
	defer pgstore.HookSearchTransactionForTest(func(tx *sql.Tx) {
		_ = tx.QueryRow(`SHOW work_mem`).Scan(&workMem)
		_ = tx.QueryRow(`SHOW statement_timeout`).Scan(&timeout)
	})()
	if _, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 10}); err != nil {
		t.Fatal(err)
	}
	if workMem != "64MB" || timeout != "5s" {
		t.Fatalf("inside the search transaction work_mem=%q statement_timeout=%q, want 64MB and 5s", workMem, timeout)
	}
}

// TestATruncatedSearchSaysHowMuchItLeftUnranked — the operator's "flag every truncation": a common
// term with more matches than K carries the structured fields (a LOWER-bound count from the window
// step, how many it ranked, their span); a rare term that is not truncated carries none; and a
// truncation found by the all-time step carries an EXACT count. RED with `truncation` setting nothing
// (measured), and with its `r.n > r.ranked` test inverted (the rare term then carries fields).
func TestATruncatedSearchSaysHowMuchItLeftUnranked(t *testing.T) {
	ix := boundWorld(t)
	defer pgstore.ShrinkSearchCandidatesForTest(3)()
	got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.Matches != 5 || got.MatchesExact || got.Ranked != 3 ||
		!got.Oldest.Equal(pgNow.Add(-3*time.Hour)) || !got.Newest.Equal(pgNow.Add(-time.Hour)) {
		t.Fatalf("a truncated common-term search says truncated=%v matches=%d exact=%v ranked=%d span=%v..%v, want "+
			"true 5 false 3 %v..%v", got.Truncated, got.Matches, got.MatchesExact, got.Ranked, got.Oldest, got.Newest,
			pgNow.Add(-3*time.Hour), pgNow.Add(-time.Hour))
	}
	// A rare term with ONE real match (ranked, so a test of `n > ranked` is exercised, not skipped).
	r := unit("1", 0, transcript.HumanText, "a quaternion")
	r.At = pgNow.Add(-2 * time.Hour)
	rb := pgBatch("s-pgidx-rare", pgOwnerA, "main", 1, r)
	rb.Session.FirstAt, rb.Session.LastAt = r.At, r.At
	mustApply(t, ix, rb)
	rare, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "quaternion", Limit: 10})
	if err != nil || len(rare.Hits) != 1 {
		t.Fatalf("INSTRUMENT CONTROL: the rare term found %d hits (%v), want 1", len(rare.Hits), err)
	}
	if rare.Truncated || rare.Matches != 0 || rare.Ranked != 0 || !rare.Oldest.IsZero() {
		t.Fatalf("a search that ranked every match carries truncation fields: %+v", rare)
	}
	// Two more matches OLDER than the window: with K=3, the window holds 5 ≥ K, so add a world where
	// it does not — one match in the window, four before it — and the all-time step counts them all.
	ix2 := boundWorld(t)
	for i := 1; i <= 4; i++ {
		u := unit("1", 0, transcript.HumanText, "a monotonic clock")
		u.At = pgNow.Add(-time.Duration(30+i) * 24 * time.Hour)
		b := pgBatch(fmt.Sprintf("s-pgidx-m%d", i), pgOwnerA, "main", 1, u)
		b.Session.FirstAt, b.Session.LastAt = u.At, u.At
		mustApply(t, ix2, b)
	}
	exact, err := ix2.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "monotonic", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !exact.Truncated || exact.Matches != 4 || !exact.MatchesExact || exact.Ranked != 3 {
		t.Fatalf("an all-time truncation says truncated=%v matches=%d exact=%v ranked=%d, want true 4 true 3",
			exact.Truncated, exact.Matches, exact.MatchesExact, exact.Ranked)
	}
}

// TestAQueryWithNothingToLookForIsRefused — a pure negation parses to the querytree `T`, which the
// text index cannot narrow (measured live: 9.5 s, then a 500). It is refused as the query's fault,
// before anything runs. POSITIVE CONTROL: a negation beside a term searches. RED with the querytree
// check removed (measured: no refusal).
func TestAQueryWithNothingToLookForIsRefused(t *testing.T) {
	ix := boundWorld(t)
	for _, q := range []string{"-zzzqqq", "-zircon -ledger"} {
		if _, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: q, Limit: 10}); !errors.Is(err, transcript.ErrQueryUnsearchable) {
			t.Errorf("%q answered %v, want ErrQueryUnsearchable", q, err)
		}
	}
	if got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon -quaternion", Limit: 10}); err != nil || len(got.Hits) != 5 {
		t.Fatalf("POSITIVE CONTROL: a negation beside a term found %d hits (%v)", len(got.Hits), err)
	}
}

// TestAWindowStepThatRunsOutIsTooBroadNotAnError — the window step is under the statement timeout,
// not the budget; when Postgres cancels it (a real `pg_sleep` under a 200ms timeout, SQLSTATE 57014)
// the search answers ErrQueryTooBroad — the query's fault, a 400 upstream — never an internal error.
// RED with the window step's 57014 branch removed (measured: a wrapped internal error).
func TestAWindowStepThatRunsOutIsTooBroadNotAnError(t *testing.T) {
	ix := boundWorld(t)
	defer pgstore.StallTheWindowStepForTest()()
	if _, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 10}); !errors.Is(err, transcript.ErrQueryTooBroad) {
		t.Fatalf("a window step the statement timeout cancelled answered %v, want ErrQueryTooBroad", err)
	}
}

// TestALongSessionThatStartedBeforeTheWindowIsInIt — the window selects sessions by `last_at` (their
// newest record), never `first_at`: a session that began a month ago and is still active has its
// recent matches in the window. With K=2 and three recent matches, the WINDOW step answers (its count a
// lower bound). RED with `last_at >= $4` changed to `first_at >= $4` (measured: the window misses the
// session and the all-time step answers, with an exact count).
func TestALongSessionThatStartedBeforeTheWindowIsInIt(t *testing.T) {
	db := openTestDB(t)
	db.Now = func() time.Time { return pgNow }
	ix := pgstore.NewTranscriptIndex(db)
	var units []transcript.IndexUnit
	for i := 1; i <= 3; i++ {
		u := unit(fmt.Sprint(i), 0, transcript.HumanText, "a zircon ledger")
		u.Seq, u.At = int64(i), pgNow.Add(-time.Duration(i)*time.Hour)
		units = append(units, u)
	}
	b := pgBatch("s-pgidx-long", pgOwnerA, "main", 3, units...)
	b.Session.FirstAt, b.Session.LastAt = pgNow.Add(-30*24*time.Hour), pgNow.Add(-time.Hour)
	mustApply(t, ix, b)
	defer pgstore.ShrinkSearchCandidatesForTest(2)()
	got, err := ix.Search(context.Background(), transcript.IndexSearch{Owner: pgOwnerA, Query: "zircon", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) != 2 || !got.Truncated || got.MatchesExact || got.Matches != 3 {
		t.Fatalf("a long session's recent matches: %d hits truncated=%v exact=%v matches=%d, want 2 hits answered by the "+
			"window (truncated, a lower-bound count of 3)", len(got.Hits), got.Truncated, got.MatchesExact, got.Matches)
	}
}

// TestARegexStyleQueryFindsWhatItsTranslationFinds — a grep-style query, through the real parser and
// the real `websearch_to_tsquery`, answers the SAME hits as the web-search query it translates to, and
// says so. Before the translator, `deploy\|fail` was `'deploy' & 'fail'` (measured: no session holds
// both words, so no hits) and `zircon.*ledger` was the phrase `'zircon' <-> 'ledger'` (no unit has
// them adjacent). POSITIVE CONTROL: each translated form finds a non-empty set.
func TestARegexStyleQueryFindsWhatItsTranslationFinds(t *testing.T) {
	r := newE2E(t, func() time.Time { return transcripttest.Clock })
	for root, text := range map[string]string{
		"s-pgidx-rx-deploy": "the deploy finished cleanly",
		"s-pgidx-rx-fail":   "the build will fail again",
		"s-pgidx-rx-both":   "a zircon sits beside the old ledger",
		"s-pgidx-rx-none":   "nothing relevant here",
	} {
		transcripttest.Append(t, r.a, transcripttest.Session{Root: root, Owner: pgOwnerA}, "main",
			[]string{`{"type":"user","timestamp":"2000-01-02T03:00:00Z","message":{"role":"user","content":"` + text + `"}}`})
		r.index(t, root)
	}
	ask := func(q string) transcriptwire.LogSearchBody {
		t.Helper()
		code, body, err := r.s.AnswerLog(context.Background(), pgViewer, transcriptwire.RouteLogSearch, url.Values{"q": {q}})
		if err != nil || code != http.StatusOK {
			t.Fatalf("q=%q answered %d %s (%v)", q, code, body, err)
		}
		var b transcriptwire.LogSearchBody
		if err := json.Unmarshal(body, &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	sessions := func(b transcriptwire.LogSearchBody) []string {
		var out []string
		for _, h := range b.Hits {
			out = append(out, h.Session)
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		grep, plain string
		want        []string
	}{
		{`deploy\|fail`, `deploy OR fail`, []string{"s-pgidx-rx-deploy", "s-pgidx-rx-fail"}},
		{`deploy|fail`, `deploy OR fail`, []string{"s-pgidx-rx-deploy", "s-pgidx-rx-fail"}},
		{`zircon.*ledger`, `zircon ledger`, []string{"s-pgidx-rx-both"}},
		{`^zircon\s+ledger`, `zircon ledger`, []string{"s-pgidx-rx-both"}},
	} {
		plain, grep := ask(tc.plain), ask(tc.grep)
		if got := sessions(plain); !slices.Equal(got, tc.want) {
			t.Fatalf("POSITIVE CONTROL: %q finds %v, want %v", tc.plain, got, tc.want)
		}
		if plain.Translated != nil {
			t.Errorf("%q is plain web-search syntax and was translated: %+v", tc.plain, plain.Translated)
		}
		if got := sessions(grep); !slices.Equal(got, tc.want) {
			t.Errorf("%q finds %v, want what %q finds: %v", tc.grep, got, tc.plain, tc.want)
		}
		if grep.Translated == nil || grep.Translated.From != tc.grep || grep.Translated.SearchedAs != tc.plain {
			t.Errorf("%q answered translated=%+v, want from %q searched as %q", tc.grep, grep.Translated, tc.grep, tc.plain)
		}
	}
}
