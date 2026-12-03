package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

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
const searchStatementTimeout = "5s"

// Cursors is how far each stream of `root` is indexed.
func (x *TranscriptIndex) Cursors(ctx context.Context, root string) (map[string]int64, error) {
	rows, err := x.db.sql.QueryContext(ctx, `SELECT stream, through FROM transcript_index_cursors WHERE root = $1`, root)
	if err != nil {
		return nil, fmt.Errorf("pgstore: reading the index cursors: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var stream string
		var through int64
		if err := rows.Scan(&stream, &through); err != nil {
			return nil, fmt.Errorf("pgstore: reading the index cursors: %w", err)
		}
		out[stream] = through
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
			Text: u.Text, Bytes: u.TextBytes}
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
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM transcript_units
		WHERE root = $1 AND stream = $2 AND ukey IN (SELECT jsonb_array_elements_text($3::jsonb))`,
		s.Root, b.Stream, string(keys)); err != nil {
		return fmt.Errorf("pgstore: index batch: replacing the batch's keys: %w", err)
	}
	if len(rows) > 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO transcript_units (root, stream, ukey, unit, seq, at, class, tool_name, call_id, text, text_bytes)
			SELECT $1, $2, u.ukey, u.unit, u.seq, u.at, u.class, u.tool, u.call, u.text, u.bytes
			FROM jsonb_to_recordset($3::jsonb)
				AS u(ukey text, unit integer, seq bigint, at timestamptz, class text, tool text, call text, text text, bytes integer)`,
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
		INSERT INTO transcript_index_cursors (root, stream, through) VALUES ($1, $2, $3)
		ON CONFLICT (root, stream) DO UPDATE SET through = GREATEST(transcript_index_cursors.through, EXCLUDED.through)`,
		s.Root, b.Stream, b.Through); err != nil {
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

// readOnly runs `fn` in a READ ONLY transaction with the statement timeout set.
func (x *TranscriptIndex) readOnly(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := x.db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '`+searchStatementTimeout+`'`); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// headlineOptions is `ts_headline`'s: one short fragment, the match marked `**…**`.
const headlineOptions = `MaxWords=30, MinWords=12, MaxFragments=1, StartSel=**, StopSel=**`

// Search is one page of `q.Owner`'s units matching `q.Query`, best first — rank, then newest, then
// position, so the order is total and a page boundary is stable.
func (x *TranscriptIndex) Search(ctx context.Context, q transcript.IndexSearch) ([]transcript.IndexHit, error) {
	var out []transcript.IndexHit
	err := x.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT h.root, h.stream, h.seq, h.at, h.class, h.tool_name, h.cwd, h.text_bytes, h.rank,
			       ts_headline('english', h.text, websearch_to_tsquery('english', $1), '`+headlineOptions+`')
			FROM (
				SELECT u.root, u.stream, u.seq, u.unit, u.at, u.class, u.tool_name, s.cwd, u.text_bytes, u.text,
				       GREATEST(ts_rank(u.tsv_en, qe), ts_rank(u.tsv_simple, qs)) AS rank
				FROM transcript_units u
				JOIN transcript_sessions s ON s.root = u.root,
				     websearch_to_tsquery('english', $1) AS qe,
				     websearch_to_tsquery('simple', $1) AS qs
				WHERE s.owner = $2
				  AND (u.tsv_en @@ qe OR u.tsv_simple @@ qs)
				  AND ($3 = '' OR u.root = $3)
				  AND ($4::timestamptz IS NULL OR u.at >= $4)
				  AND ($5::timestamptz IS NULL OR u.at < $5)
				  AND ($6 = '' OR starts_with(s.cwd, $6))
				ORDER BY rank DESC, u.at DESC NULLS LAST, u.root, u.stream, u.seq, u.unit
				LIMIT $7 OFFSET $8
			) h
			ORDER BY h.rank DESC, h.at DESC NULLS LAST, h.root, h.stream, h.seq, h.unit`,
			q.Query, q.Owner, q.Session, nullTime(q.Since), nullTime(q.Until), q.Cwd, q.Limit, q.Offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h transcript.IndexHit
			var at sql.NullTime
			var class string
			if err := rows.Scan(&h.Root, &h.Stream, &h.Seq, &at, &class, &h.Tool, &h.Cwd, &h.TextBytes, &h.Rank, &h.Snippet); err != nil {
				return err
			}
			h.Class = transcript.Class(class)
			if at.Valid {
				h.At = at.Time.UTC()
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("pgstore: transcript search: %w", err)
	}
	return out, nil
}

// Sessions is one page of `q.Owner`'s indexed sessions, newest first.
func (x *TranscriptIndex) Sessions(ctx context.Context, q transcript.IndexList) ([]transcript.IndexSession, error) {
	var out []transcript.IndexSession
	err := x.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT root, owner, host, runtime, cwd, first_prompt, first_at, last_at
			FROM transcript_sessions
			WHERE owner = $1
			  AND ($2 = '' OR root = $2)
			  AND ($3::timestamptz IS NULL OR last_at >= $3)
			  AND ($4::timestamptz IS NULL OR first_at < $4)
			  AND ($5 = '' OR starts_with(cwd, $5))
			ORDER BY last_at DESC NULLS LAST, root
			LIMIT $6 OFFSET $7`,
			q.Owner, q.Session, nullTime(q.Since), nullTime(q.Until), q.Cwd, q.Limit, q.Offset)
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
