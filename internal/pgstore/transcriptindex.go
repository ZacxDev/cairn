package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/ZacxDev/cairn/internal/transcript"
)

// TranscriptIndex is the L2 transcript index's store (migration 4; Phase 1 of
// `claudedocs/plan-cairn-v1-event-log.md`): `transcript.Index` over three tables in this database.
//
// 🔴 IT DECIDES NO VISIBILITY. Its queries take the caller's OWNER key as a prefilter and nothing
// else; `transcript.Store` re-checks every session a hit or a row names through `Store.View` before
// anything leaves. Read the authorization story there, not here.
//
// 🔴 NO VALUE IS EVER SPLICED INTO SQL. The search text reaches Postgres as a bound parameter of
// `websearch_to_tsquery`, which PARSES it (quotes, `or`, `-`) and cannot fail on any input; a batch's
// rows and keys reach it as ONE bound `jsonb` document, expanded by `jsonb_to_recordset`. So there is
// no query string a transcript or a caller can shape.
//
// 🔴 RANKING IS PER DOCUMENT. `ts_rank` scores a unit from its own vector and the query, with
// normalisation 0 (no length or corpus term) — unlike a BM25 over the table, it reads no statistic
// of any OTHER row, so the order of one owner's hits cannot move when another's rows are added. The
// owner prefilter runs before the LIMIT for the same reason.
type TranscriptIndex struct {
	db *DB
}

var _ transcript.Index = (*TranscriptIndex)(nil)

// NewTranscriptIndex is the index over `db`, whose schema [Open] has applied.
func NewTranscriptIndex(db *DB) *TranscriptIndex { return &TranscriptIndex{db: db} }

// searchStatementTimeout bounds one search or list statement (the plan's §3.3 cap): a pathological
// query costs at most this, whatever the index holds.
var searchStatementTimeout = "5s"

// Cursors is how far each stream of `root` is indexed, and the directory in force there.
func (x *TranscriptIndex) Cursors(ctx context.Context, root string) (map[string]transcript.Cursor, error) {
	rows, err := x.db.sql.QueryContext(ctx, `SELECT stream, through, cwd FROM transcript_index_cursors WHERE root = $1`, root)
	if err != nil {
		return nil, fmt.Errorf("pgstore: reading the index cursors: %w", err)
	}
	defer rows.Close()
	out := map[string]transcript.Cursor{}
	for rows.Next() {
		var stream string
		var c transcript.Cursor
		if err := rows.Scan(&stream, &c.Through, &c.Cwd); err != nil {
			return nil, fmt.Errorf("pgstore: reading the index cursors: %w", err)
		}
		out[stream] = c
	}
	return out, rows.Err()
}

// unitRow is one unit as the batch's `jsonb` document carries it.
type unitRow struct {
	Key   string     `json:"ukey"`
	Unit  int        `json:"unit"`
	Seq   int64      `json:"seq"`
	At    *time.Time `json:"at"`
	Class string     `json:"class"`
	Tool  string     `json:"tool"`
	Call  string     `json:"call"`
	Text  string     `json:"text"`
	Bytes int        `json:"bytes"`
	Cwd   string     `json:"cwd"`
}

// cwdRow is one [transcript.IndexCwd] as the batch's `jsonb` document carries it.
type cwdRow struct {
	Cwd     string     `json:"cwd"`
	Prompt  string     `json:"prompt"`
	FirstAt *time.Time `json:"first_at"`
	LastAt  *time.Time `json:"last_at"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

// Apply writes one batch in ONE transaction: the session row (merged), every row under the batch's
// keys REPLACED by its units, a Claude result's tool name resolved from its call, and the cursor.
//
// 🔴 A BATCH WITH NO KEYS IS ORDINARY — a stream whose new records are all bookkeeping, an opencode
// pass where nothing changed — and only moves the cursor. Its keys are sent as `[]`, never as the
// `null` a nil slice marshals to: `jsonb_array_elements_text` refuses a scalar, which failed every
// such batch (caught by this package's Postgres tier, not by the in-memory index the indexer's own
// tests use).
func (x *TranscriptIndex) Apply(ctx context.Context, b transcript.IndexBatch) error {
	keys, err := json.Marshal(append([]string{}, b.Keys...))
	if err != nil {
		return err
	}
	rows := make([]unitRow, 0, len(b.Units))
	for _, u := range b.Units {
		r := unitRow{Key: u.Key, Unit: u.Unit, Seq: u.Seq, Class: string(u.Class), Tool: u.Tool, Call: u.CallID,
			Text: u.Text, Bytes: u.TextBytes, Cwd: u.Cwd}
		if !u.At.IsZero() {
			at := u.At.UTC()
			r.At = &at
		}
		rows = append(rows, r)
	}
	units, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	cwdRows := make([]cwdRow, 0, len(b.Cwds))
	for _, c := range b.Cwds {
		cwdRows = append(cwdRows, cwdRow{Cwd: c.Cwd, Prompt: c.FirstPrompt, FirstAt: timePtr(c.FirstAt), LastAt: timePtr(c.LastAt)})
	}
	cwds, err := json.Marshal(cwdRows)
	if err != nil {
		return err
	}
	tx, err := x.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pgstore: index batch: %w", err)
	}
	defer tx.Rollback()
	s := b.Session
	// The session row: identity fixed by the first write; the first cwd and first prompt seen win;
	// the time span only widens (`LEAST`/`GREATEST` skip a NULL).
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO transcript_sessions (root, owner, host, runtime, cwd, first_prompt, first_at, last_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (root) DO UPDATE SET
			cwd          = CASE WHEN transcript_sessions.cwd = '' THEN EXCLUDED.cwd ELSE transcript_sessions.cwd END,
			first_prompt = CASE WHEN transcript_sessions.first_prompt = '' THEN EXCLUDED.first_prompt ELSE transcript_sessions.first_prompt END,
			first_at     = LEAST(transcript_sessions.first_at, EXCLUDED.first_at),
			last_at      = GREATEST(transcript_sessions.last_at, EXCLUDED.last_at)`,
		s.Root, s.Owner, s.Host, s.Runtime, s.Cwd, s.FirstPrompt, nullTime(s.FirstAt), nullTime(s.LastAt)); err != nil {
		return fmt.Errorf("pgstore: index batch: the session row: %w", err)
	}
	// The per-directory rows a filtered list reads: merged, never replaced — the first prompt kept once
	// set (a reindex re-reads in order, so the first one written is the first one), the span widening.
	if len(cwdRows) > 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO transcript_session_cwds AS t (root, cwd, first_prompt, first_at, last_at)
			SELECT $1, c.cwd, c.prompt, c.first_at, c.last_at
			FROM jsonb_to_recordset($2::jsonb) AS c(cwd text, prompt text, first_at timestamptz, last_at timestamptz)
			ON CONFLICT (root, cwd) DO UPDATE SET
				first_prompt = CASE WHEN t.first_prompt = '' THEN EXCLUDED.first_prompt ELSE t.first_prompt END,
				first_at     = LEAST(t.first_at, EXCLUDED.first_at),
				last_at      = GREATEST(t.last_at, EXCLUDED.last_at)`,
			s.Root, string(cwds)); err != nil {
			return fmt.Errorf("pgstore: index batch: the directory rows: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM transcript_units
		WHERE root = $1 AND stream = $2 AND ukey IN (SELECT jsonb_array_elements_text($3::jsonb))`,
		s.Root, b.Stream, string(keys)); err != nil {
		return fmt.Errorf("pgstore: index batch: replacing the batch's keys: %w", err)
	}
	if len(rows) > 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO transcript_units (root, stream, ukey, unit, seq, at, class, tool_name, call_id, text, text_bytes, cwd)
			SELECT $1, $2, u.ukey, u.unit, u.seq, u.at, u.class, u.tool, u.call, u.text, u.bytes, u.cwd
			FROM jsonb_to_recordset($3::jsonb)
				AS u(ukey text, unit integer, seq bigint, at timestamptz, class text, tool text, call text, text text, bytes integer, cwd text)`,
			s.Root, b.Stream, string(units)); err != nil {
			return fmt.Errorf("pgstore: index batch: the units: %w", err)
		}
		// A Claude Code tool RESULT names only its call's id; its tool is the call's. A result whose
		// call arrives in a LATER batch is resolved by that batch, since every unresolved result of
		// the stream is asked again.
		if _, err := tx.ExecContext(ctx, `
			UPDATE transcript_units r SET tool_name = c.tool_name
			FROM transcript_units c
			WHERE r.root = $1 AND r.stream = $2 AND r.class = 'tool-result' AND r.tool_name = '' AND r.call_id <> ''
			  AND c.root = r.root AND c.stream = r.stream AND c.call_id = r.call_id AND c.class = 'tool-call'
			  AND c.tool_name <> ''`, s.Root, b.Stream); err != nil {
			return fmt.Errorf("pgstore: index batch: resolving result tools: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO transcript_index_cursors (root, stream, through, cwd) VALUES ($1, $2, $3, $4)
		ON CONFLICT (root, stream) DO UPDATE SET
			cwd     = CASE WHEN EXCLUDED.through >= transcript_index_cursors.through THEN EXCLUDED.cwd ELSE transcript_index_cursors.cwd END,
			through = GREATEST(transcript_index_cursors.through, EXCLUDED.through)`,
		s.Root, b.Stream, b.Through, b.ThroughCwd); err != nil {
		return fmt.Errorf("pgstore: index batch: the cursor: %w", err)
	}
	return tx.Commit()
}

// Forget removes every row of `root` — the session row, and through `ON DELETE CASCADE` its units and
// cursors. Removing nothing is not an error: a session never indexed has no rows.
func (x *TranscriptIndex) Forget(ctx context.Context, root string) error {
	if _, err := x.db.sql.ExecContext(ctx, `DELETE FROM transcript_sessions WHERE root = $1`, root); err != nil {
		return fmt.Errorf("pgstore: forgetting an indexed session: %w", err)
	}
	return nil
}

// Roots is every root the index holds a session row for.
func (x *TranscriptIndex) Roots(ctx context.Context) ([]string, error) {
	rows, err := x.db.sql.QueryContext(ctx, `SELECT root FROM transcript_sessions ORDER BY root`)
	if err != nil {
		return nil, fmt.Errorf("pgstore: listing indexed sessions: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// readOnly runs `fn` in a READ ONLY transaction with the statement timeout and `work_mem` set.
func (x *TranscriptIndex) readOnly(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := x.db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '`+searchStatementTimeout+`'`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL work_mem = '`+searchWorkMem+`'`); err != nil {
		return err
	}
	if searchTxHook != nil {
		searchTxHook(tx)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// headlineOptions is `ts_headline`'s: one short fragment, the match marked `**…**`.
const headlineOptions = `MaxWords=30, MinWords=12, MaxFragments=1, StartSel=**, StopSel=**`

// 🔴 THE SEARCH'S BOUNDS, MEASURED ON A LIVE CORPUS (3.8M units, 11 GB) — the PR that set them has the
// table. Ranking EVERY match timed out: a common word matches a quarter of the table, so fetching each
// match's row read nearly the whole 3.3 GB heap (19 s for `run` before any ranking), and `ts_rank`
// then detoasted each match's vector (27 s). What bounds it now:
const (
	// SearchCandidates is K: only the K MOST RECENT matches are ranked. So a hit list is "the best
	// among the K most recent matches", not the best of all time — the `log search` help says so.
	SearchCandidates = 1000
	// SearchWindow is where the K are looked for first: a match newer than it is fetched through
	// the `(root, at)` index ANDed with the text index, so only the window's rows are read. A common
	// word has K matches inside it; when it has fewer, every match is read (the all-time step).
	SearchWindow = 7 * 24 * time.Hour
	// SearchBudget bounds one search; the all-time step gets what is left of it (at least
	// searchStepFloor). When that runs out the page is the window's hits, flagged PARTIAL — never a 500.
	SearchBudget    = 4 * time.Second
	searchStepFloor = 500 * time.Millisecond
	// searchWorkMem is the search transaction's `work_mem`. At the server's default (4 MB) a common
	// word's bitmap goes LOSSY and every row on a matched page is rechecked — its vector detoasted —
	// which measured 6.9 s for a count alone.
	searchWorkMem = "64MB"
)

// searchCandidates is [SearchCandidates]; the Postgres tier shrinks it to watch the bound bite.
var searchCandidates = SearchCandidates

// searchWindow is the window step — [searchStep]; the Postgres tier replaces it to make the statement
// timeout fire deterministically.
var searchWindow = searchStep

// searchAllTime is the all-time step — [searchStep]; the Postgres tier replaces it to make the
// budget run out deterministically.
var searchAllTime = searchStep

// searchTxHook, when set (the Postgres tier only), runs inside the search transaction once its
// settings are made — so a test can read them back where they apply.
var searchTxHook func(*sql.Tx)

// cwdUnderSQL is `transcriptwire.CwdUnderAny(col, param)` in SQL, TRUE when `param` (a text[]) is
// NULL or empty: `col` equals a directory (a trailing `/` ignored) or lies below one — a path-component
// boundary, never a string prefix, and never a LIKE (`_` and `%` in a path are literal). The Postgres
// tier pins it against the Go spelling's cases.
func cwdUnderSQL(col, param string) string {
	return `(coalesce(cardinality(` + param + `::text[]), 0) = 0 OR EXISTS (SELECT 1 FROM unnest(` + param + `::text[]) AS d(p)
		WHERE d.p <> '' AND (` + col + ` = d.p OR ` + col + ` = rtrim(d.p, '/') OR starts_with(` + col + `, rtrim(d.p, '/') || '/'))))`
}

// searchSQL is the search statement: the K most recent matches (in the window, or anywhere), ranked
// per document, one page of them, each with its snippet and the number of matches the step found.
func searchSQL(windowed bool) string {
	window := ""
	if windowed {
		// The `(root, at)` index can serve "units since $4" only per root, so the window names the
		// sessions active since then. A session's `last_at` is the newest record time it holds. A
		// scoped search names only the scope's sessions ($11, [scopeRoots]).
		window = `
				  AND u.root = ANY (ARRAY(SELECT root FROM transcript_sessions
				                          WHERE owner = $2 AND last_at >= $4
				                            AND ($3 = '' OR root = $3)
				                            AND ($11::text[] IS NULL OR root = ANY ($11::text[]))))`
	}
	return `
		SELECT h.root, h.stream, h.seq, h.at, h.class, h.tool_name, h.cwd, h.text_bytes, h.rank, h.n, h.ranked, h.oldest, h.newest,
		       ts_headline('english', h.text, websearch_to_tsquery('english', $1), '` + headlineOptions + `')
		FROM (
			SELECT c.root, c.stream, c.seq, c.unit, c.at, u.class, u.tool_name, c.cwd, u.text_bytes, u.text, c.n,
			       count(*) OVER () AS ranked, min(c.at) OVER () AS oldest, max(c.at) OVER () AS newest,
			       ts_rank(u.tsv_en, websearch_to_tsquery('english', $1)) AS rank
			FROM (
				SELECT u.root, u.stream, u.ukey, u.seq, u.unit, u.at, u.cwd, count(*) OVER () AS n
				FROM transcript_units u
				JOIN transcript_sessions s ON s.root = u.root
				WHERE s.owner = $2
				  AND u.tsv_en @@ websearch_to_tsquery('english', $1)
				  AND ($3 = '' OR u.root = $3)
				  AND ($4::timestamptz IS NULL OR u.at >= $4)
				  AND ($5::timestamptz IS NULL OR u.at < $5)
				  AND ($6 = '' OR starts_with(u.cwd, $6))
				  AND ` + cwdUnderSQL("u.cwd", "$10") + `
				  AND ($11::text[] IS NULL OR u.root = ANY ($11::text[]))` + window + `
				ORDER BY u.at DESC NULLS LAST, u.root, u.stream, u.seq, u.unit
				LIMIT $9
			) c
			JOIN transcript_units u ON u.root = c.root AND u.stream = c.stream AND u.ukey = c.ukey AND u.unit = c.unit
			ORDER BY rank DESC, c.at DESC NULLS LAST, c.root, c.stream, c.seq, c.unit
			LIMIT $7 OFFSET $8
		) h
		ORDER BY h.rank DESC, h.at DESC NULLS LAST, h.root, h.stream, h.seq, h.unit`
}

// stepResult is one step's page and what it counted: how many units it matched (n) and, of the
// candidates it ranked, how many and their time span.
type stepResult struct {
	hits           []transcript.IndexHit
	n, ranked      int64
	oldest, newest time.Time
}

// searchStep runs one step of the search. `roots`, when not nil, is the scope's sessions
// ([scopeRoots]): the step reads only their units.
func searchStep(ctx context.Context, tx *sql.Tx, q transcript.IndexSearch, windowed bool, since time.Time, roots []string) (stepResult, error) {
	var r stepResult
	var rootSet any
	if roots != nil {
		rootSet = pq.Array(roots)
	}
	rows, err := tx.QueryContext(ctx, searchSQL(windowed),
		q.Query, q.Owner, q.Session, nullTime(since), nullTime(q.Until), q.Cwd, q.Limit, q.Offset, searchCandidates,
		pq.Array(q.CwdUnder), rootSet)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var h transcript.IndexHit
		var at, oldest, newest sql.NullTime
		var class string
		if err := rows.Scan(&h.Root, &h.Stream, &h.Seq, &at, &class, &h.Tool, &h.Cwd, &h.TextBytes, &h.Rank, &r.n, &r.ranked,
			&oldest, &newest, &h.Snippet); err != nil {
			return r, err
		}
		h.Class = transcript.Class(class)
		if at.Valid {
			h.At = at.Time.UTC()
		}
		r.oldest, r.newest = oldest.Time.UTC(), newest.Time.UTC()
		r.hits = append(r.hits, h)
	}
	return r, rows.Err()
}

// scopeRoots is a SCOPED search's sessions — those with a directory row ([transcript.IndexCwd]) the
// filter keeps — read from `transcript_session_cwds` (a handful of rows per session, never a unit), and
// whether the window step alone can answer it: every kept directory's first record is inside the window
// (at or after `lower`) and none of those sessions holds a unit with no time, which only the all-time
// step reads.
//
// 🔴 WHY THIS EXISTS (round 1 of cairn#329): the directory is per UNIT, on a column no index serves,
// so without it a scoped search read every match of the owner and kept its repo's. A small repo's
// window holds fewer than K matches, so it always fell to the all-time step — measured on a live index,
// 182,902 all-time matches of a common word against 0 under the repo, 2.35 s to count — and past the
// budget it answered Partial. Naming the sessions lets both steps read only their units through the
// `(root, at)` index, and a repo whose records are all recent never runs the all-time step at all.
func scopeRoots(ctx context.Context, tx *sql.Tx, q transcript.IndexSearch, lower time.Time) ([]string, bool, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT c.root, bool_and(c.first_at IS NOT NULL AND c.first_at >= $5)
		FROM transcript_session_cwds c
		JOIN transcript_sessions s ON s.root = c.root
		WHERE s.owner = $1
		  AND ($2 = '' OR c.root = $2)
		  AND ($3 = '' OR starts_with(c.cwd, $3))
		  AND `+cwdUnderSQL("c.cwd", "$4")+`
		GROUP BY c.root`,
		q.Owner, q.Session, q.Cwd, pq.Array(q.CwdUnder), lower)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	roots := []string{}
	recent := true
	for rows.Next() {
		var root string
		var inWindow bool
		if err := rows.Scan(&root, &inWindow); err != nil {
			return nil, false, err
		}
		roots = append(roots, root)
		recent = recent && inWindow
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(roots) == 0 || !recent {
		return roots, false, nil
	}
	var untimed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM transcript_units WHERE root = ANY ($1::text[]) AND at IS NULL)`,
		pq.Array(roots)).Scan(&untimed); err != nil {
		return nil, false, err
	}
	return roots, !untimed, nil
}

// truncation marks `page` truncated when step `r` matched more than it ranked; `exact` says whether
// its match count covers every match (the all-time step) or only the window (a lower bound).
func truncation(page *transcript.IndexPage, r stepResult, exact bool) {
	if r.n > r.ranked && r.ranked > 0 {
		page.Truncated, page.Matches, page.MatchesExact = true, r.n, exact
		page.Ranked, page.Oldest, page.Newest = r.ranked, r.oldest, r.newest
	}
}

// canceled is a statement Postgres cancelled for its `statement_timeout` (SQLSTATE 57014) while the
// caller's own context is still live.
func canceled(ctx context.Context, err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == queryCanceled && ctx.Err() == nil
}

// Search is one page of `q.Owner`'s units matching `q.Query`: the best — rank, then newest, then
// position — among the [SearchCandidates] most recent matches.
//
// Two steps. The WINDOW step looks for the K most recent matches inside [SearchWindow] before the
// search's anchor (its `until`, else now, by this store's clock). When it found K, those ARE the K
// most recent matches, and the page comes from them. When it found fewer — a rare word — the
// ALL-TIME step reads every match, under a savepoint and the rest of [SearchBudget]; if that runs out,
// the page is the window step's, flagged Partial.
//
// ⚠ A page that ends early (fewer hits than asked for) cannot tell the caller whether the window step
// counted short because the window held fewer matches or because the page was past them — so a page
// with an OFFSET beyond the window's matches always takes the all-time step. Correct, and only ever a
// rare word's cost.
func (x *TranscriptIndex) Search(ctx context.Context, q transcript.IndexSearch) (transcript.IndexPage, error) {
	var page transcript.IndexPage
	start := time.Now()
	err := x.readOnly(ctx, func(tx *sql.Tx) error {
		anchor := x.db.now()
		if !q.Until.IsZero() && q.Until.Before(anchor) {
			anchor = q.Until
		}
		lower := anchor.Add(-SearchWindow)
		// A `since` inside the window makes the window the whole request: one step answers it.
		covered := !q.Since.IsZero() && !q.Since.Before(lower)
		if covered {
			lower = q.Since
		}
		// 🔴 A QUERY WITH NOTHING TO LOOK FOR IS REFUSED BEFORE IT RUNS. `-word` alone parses to the
		// querytree `T` ("everything but"), which the text index cannot narrow: measured, a pure
		// negation read the whole table for 9.5 s and ended in a 500.
		var tree string
		if err := tx.QueryRowContext(ctx, `SELECT querytree(websearch_to_tsquery('english', $1))`, q.Query).Scan(&tree); err != nil {
			return err
		}
		if tree == "T" {
			return transcript.ErrQueryUnsearchable
		}
		// A scoped search reads only its sessions, and one whose records all lie inside the window is
		// answered by the window step alone ([scopeRoots]). A scope naming no session answers nothing.
		var roots []string
		if q.Cwd != "" || len(q.CwdUnder) > 0 {
			var recent bool
			var err error
			if roots, recent, err = scopeRoots(ctx, tx, q, lower); err != nil {
				return err
			}
			if len(roots) == 0 {
				return nil
			}
			covered = covered || recent
		}
		win, err := searchWindow(ctx, tx, q, true, lower, roots)
		if canceled(ctx, err) {
			// The window step is under the statement timeout, not the budget: a query broad enough to
			// outlive it (a long OR, measured at 9.7 s) is answered "narrow it", never a 500.
			return transcript.ErrQueryTooBroad
		}
		if err != nil {
			return err
		}
		hits, n := win.hits, win.n
		if n >= int64(searchCandidates) || covered {
			page.Hits = hits
			truncation(&page, win, false)
			return nil
		}
		budget := max(SearchBudget-time.Since(start), searchStepFloor)
		if _, err := tx.ExecContext(ctx, `SAVEPOINT search_all_time`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = '%dms'`, budget.Milliseconds())); err != nil {
			return err
		}
		all, err := searchAllTime(ctx, tx, q, false, q.Since, roots)
		if canceled(ctx, err) {
			if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT search_all_time`); err != nil {
				return err
			}
			page.Hits, page.Partial = hits, true
			return nil
		}
		if err != nil {
			return err
		}
		page.Hits = all.hits
		truncation(&page, all, true)
		return nil
	})
	if errors.Is(err, transcript.ErrQueryUnsearchable) || errors.Is(err, transcript.ErrQueryTooBroad) {
		return transcript.IndexPage{}, err
	}
	if err != nil {
		return transcript.IndexPage{}, fmt.Errorf("pgstore: transcript search: %w", err)
	}
	return page, nil
}

// queryCanceled is Postgres's SQLSTATE for a statement its `statement_timeout` cancelled.
const queryCanceled = "57014"

// sessionsSQL is the unfiltered listing: the session rows themselves.
const sessionsSQL = `
	SELECT root, owner, host, runtime, cwd, first_prompt, first_at, last_at
	FROM transcript_sessions
	WHERE owner = $1
	  AND ($2 = '' OR root = $2)
	  AND ($3::timestamptz IS NULL OR last_at >= $3)
	  AND ($4::timestamptz IS NULL OR first_at < $4)
	ORDER BY last_at DESC NULLS LAST, root
	LIMIT $5 OFFSET $6`

// sessionsInSQL is the listing filtered by directory ($5 a prefix, $8 the `cwd_under` set): a session
// is listed when ANY of its per-directory rows passes, and the row it answers carries the passing
// directory with the earliest first record (ties: the smaller), that directory's first prompt, and the
// span over every passing directory. It reads `transcript_session_cwds` — a handful of rows per
// session — and never a unit.
var sessionsInSQL = `
	SELECT root, owner, host, runtime, cwd, first_prompt, first_at, last_at FROM (
		SELECT DISTINCT ON (s.root) s.root, s.owner, s.host, s.runtime, c.cwd, c.first_prompt,
		       min(c.first_at) OVER w AS first_at, max(c.last_at) OVER w AS last_at
		FROM transcript_session_cwds c
		JOIN transcript_sessions s ON s.root = c.root
		WHERE s.owner = $1
		  AND ($2 = '' OR s.root = $2)
		  AND ($5 = '' OR starts_with(c.cwd, $5))
		  AND ` + cwdUnderSQL("c.cwd", "$8") + `
		WINDOW w AS (PARTITION BY s.root)
		ORDER BY s.root, c.first_at NULLS LAST, c.cwd
	) x
	WHERE ($3::timestamptz IS NULL OR last_at >= $3)
	  AND ($4::timestamptz IS NULL OR first_at < $4)
	ORDER BY last_at DESC NULLS LAST, root
	LIMIT $6 OFFSET $7`

// Sessions is one page of `q.Owner`'s indexed sessions, newest first — filtered per directory
// ([transcript.IndexList]) when a prefix or a `cwd_under` set is given.
func (x *TranscriptIndex) Sessions(ctx context.Context, q transcript.IndexList) ([]transcript.IndexSession, error) {
	var out []transcript.IndexSession
	stmt, args := sessionsSQL, []any{q.Owner, q.Session, nullTime(q.Since), nullTime(q.Until), q.Limit, q.Offset}
	if q.Cwd != "" || len(q.CwdUnder) > 0 {
		stmt, args = sessionsInSQL, []any{q.Owner, q.Session, nullTime(q.Since), nullTime(q.Until), q.Cwd, q.Limit, q.Offset,
			pq.Array(q.CwdUnder)}
	}
	err := x.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s transcript.IndexSession
			var first, last sql.NullTime
			if err := rows.Scan(&s.Root, &s.Owner, &s.Host, &s.Runtime, &s.Cwd, &s.FirstPrompt, &first, &last); err != nil {
				return err
			}
			if first.Valid {
				s.FirstAt = first.Time.UTC()
			}
			if last.Valid {
				s.LastAt = last.Time.UTC()
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("pgstore: transcript sessions: %w", err)
	}
	return out, nil
}
