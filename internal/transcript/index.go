package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ZacxDev/cairn/internal/transcript/archive"
)

// 🔴 THE L2 EVENT INDEX (Phase 1 of `claudedocs/plan-cairn-v1-event-log.md`, §3.1): full-text search
// over the stored transcripts, DERIVED from the archive and never a second source of truth. Nothing
// is written to it that the archive does not hold (it stores the archive's already-redacted bytes and
// re-reads nothing from a host), and nothing is served from it that [Store.View] would not serve
// (`logsearch.go` re-checks every hit). It can be dropped and rebuilt at any time: the backfill is the
// live path from record 1.
//
// 🔴 UNITS COME FROM THE ONE CLASSIFIER — [ClassifyClaude] and [ClassifyOpencodePart] — and are read
// out of a record by the reading model's own helpers ([at], [unitText], [resultContent], [indent]). A
// second classifier for the index would drift from what a reader is shown.
//
// 🔴 WHAT IS INDEXED IS OPERATOR DECISION Q3, AND IT IS [IndexedClass]: what a human typed, what an
// agent prompted a subagent with, what the assistant said, and tool calls and results — each a BOUNDED
// excerpt ([ExcerptBytes]). Thinking is NOT indexed, and neither is bookkeeping, a duplicate copy,
// runtime text, a binary payload, a child link or an unknown shape. The Postgres table states the
// same set a second time as a CHECK, so a row of another class cannot be stored at all.
//
// ⚠ SINGLE-USER ONLY in this phase: `cmd/cairn-ui` runs the indexer only under
// `-transcript-single-user`, and the routes answer as if absent without it. §5 of the plan lists what
// must hold before a shared instance indexes anything.

// ExcerptBytes bounds the text ONE unit puts in the index — the plan's "first 16 KiB". The unit's
// whole size is kept beside it ([IndexUnit.TextBytes]); `cairn log read` fetches the rest from the
// archive.
const ExcerptBytes = 16 << 10

// IndexedClass is Q3's set: is a unit of class `c` indexed? The one spelling every caller asks.
func IndexedClass(c Class) bool {
	switch c {
	case HumanText, AgentPrompt, AssistantText, ToolCall, ToolResult:
		return true
	}
	return false
}

// IndexUnit is one indexed unit: one row of the index.
type IndexUnit struct {
	// Key is the stored record's unit key: a Claude Code record's `seq` (records never change), an
	// opencode unit's key without its `@<digest>` version (a later version REPLACES the earlier rows).
	Key string
	// Unit is the unit's position in the classifier's output for that record — every class counted,
	// so it is stable whatever is indexed.
	Unit int
	// Seq is the stored record holding the unit (for opencode, its last stored version).
	Seq int64
	// At is the record's own timestamp; zero when it carries none.
	At    time.Time
	Class Class
	// Tool is the tool's name, for a call and for a result (a Claude result names only its call's
	// id: CallID, which the index resolves to the call's name).
	Tool   string
	CallID string
	// Text is at most [ExcerptBytes] of the unit's text, with every NUL replaced (Postgres `text`
	// refuses one); TextBytes is the whole text's size.
	Text      string
	TextBytes int
	// Cwd is the working directory of the RECORD holding the unit — its own `cwd`, or, for a Claude
	// Code record that names none, the last one an earlier record of the same stream named (an opencode
	// unit's is its session's directory); "" when none is known. Bounded like [IndexSession.Cwd].
	// 🔴 THE REPO SCOPE (`cwd_under`, `cwd`) FILTERS ON THIS, NEVER ON THE SESSION'S FIRST CWD: a
	// session launched in one repo that then worked in another holds records of both.
	Cwd string
}

// IndexCwd is what one session's records say about ONE working directory: the first human prompt of
// its main stream recorded there, and the time span of its records there. A filtered `list` is built
// from these rows — one per (session, directory), so a handful per session — never from the units.
type IndexCwd struct {
	Cwd, FirstPrompt string
	FirstAt, LastAt  time.Time
}

// IndexSession is one session's row: who uploaded it, from where, and what a list shows.
type IndexSession struct {
	Root, Owner, Host, Runtime string
	// Cwd is the working directory the session's records name (the first one seen); FirstPrompt the
	// first thing a human typed into its MAIN stream, bounded ([PromptBytes]). Both "" until seen.
	Cwd, FirstPrompt string
	// FirstAt and LastAt bound the timestamps its records carry; zero until one is seen.
	FirstAt, LastAt time.Time
}

// IndexBatch is one write: the session's row, and some units of ONE stream.
type IndexBatch struct {
	Session IndexSession
	Stream  string
	// Keys is every unit key the batch rewrites: each key's existing rows are REPLACED by Units'
	// rows with that key — which is what makes a re-run after a crash, and an opencode unit's later
	// version, write no duplicate.
	Keys  []string
	Units []IndexUnit
	// Cwds is what the batch's records say per working directory, MERGED into the stored rows (the
	// first prompt kept once set, the span only widening) — never replacing them.
	Cwds []IndexCwd
	// Through is the stream's cursor once the batch is written: every record up to it is indexed.
	Through int64
	// ThroughCwd is the working directory in force at Through (a Claude Code stream's carried cwd),
	// stored WITH the cursor so the next pass resumes it without re-reading the records before it.
	ThroughCwd string
}

// Cursor is how far one stream is indexed, and the working directory in force at that record.
type Cursor struct {
	Through int64
	Cwd     string
}

// IndexSearch is one search the index answers, for ONE owner's sessions (see [Store.Search]).
type IndexSearch struct {
	Owner, Query, Session, Cwd string
	// Cwd (a prefix) and CwdUnder ([transcriptwire.CwdUnderAny]; empty keeps every directory) filter
	// the UNITS by [IndexUnit.Cwd], and a hit's Cwd is its unit's.
	CwdUnder []string
	// Since and Until bound the unit's time: Since inclusive, Until EXCLUSIVE; zero is unbounded.
	Since, Until  time.Time
	Limit, Offset int
}

// IndexHit is one unit the index matched, best first.
type IndexHit struct {
	Root, Stream string
	Seq          int64
	At           time.Time
	Class        Class
	Tool, Cwd    string
	// Snippet is the index's excerpt around the match, unbounded here ([Store.Search] bounds it).
	Snippet   string
	TextBytes int
	// Rank is the unit's score against the query, computed from that unit and the query ALONE.
	Rank float64
}

// IndexPage is one page of an index search: its hits, best first, and whether it is PARTIAL — the
// search's time budget ran out before matches older than the recent window were read, so the hits
// are the best among the most recent matches only (`internal/pgstore`'s `TranscriptIndex.Search`).
type IndexPage struct {
	Hits    []IndexHit
	Partial bool
	// Truncated is set when the search matched MORE units than it ranked (the candidate cap): the
	// hits are the best among the Ranked most recent matches, which span Oldest..Newest. Matches is
	// how many it matched — exact when MatchesExact, else a LOWER BOUND (counted inside the recent
	// window only, since counting every match is what made a search slow).
	Truncated    bool
	Matches      int64
	MatchesExact bool
	Ranked       int64
	Oldest       time.Time
	Newest       time.Time
}

// The index's two refusals of a QUERY (never of a session): answered as a 400 naming why.
var (
	// ErrQueryUnsearchable is a query with no term the index can match — only exclusions (`-word`)
	// — which would have to read every unit to answer.
	ErrQueryUnsearchable = errors.New("has no term the index can match (only exclusions): add a word to look for")
	// ErrQueryTooBroad is a query whose recent-window step outlived the statement timeout.
	ErrQueryTooBroad = errors.New("is too broad to search in time: add terms, or use --since/--until")
)

// IndexList is one listing the index answers, for ONE owner's sessions.
type IndexList struct {
	Owner, Session, Cwd string
	// Cwd and CwdUnder keep a session when ANY of its [IndexCwd] rows passes them; the row it answers
	// then carries the passing directory with the EARLIEST first record (ties: the smaller), that
	// directory's first prompt, and the span over every passing directory — never the session's own
	// first cwd or prompt, which may belong to another repo.
	CwdUnder []string
	// Since and Until select sessions whose span reaches into [Since, Until).
	Since, Until  time.Time
	Limit, Offset int
}

// Index is the store the L2 index lives in — `internal/pgstore`'s `TranscriptIndex` in production.
// It holds no authorization of its own beyond the owner prefilter its queries take: every hit and
// every row is re-checked through [Store.View] before it leaves this package.
type Index interface {
	// Cursors is how far each stream of `root` is indexed.
	Cursors(ctx context.Context, root string) (map[string]Cursor, error)
	// Apply writes one batch in ONE transaction: the session row, the units, the cursor.
	Apply(ctx context.Context, b IndexBatch) error
	// Forget removes every row derived from `root`.
	Forget(ctx context.Context, root string) error
	// Roots is every root the index holds a row for.
	Roots(ctx context.Context) ([]string, error)
	Search(ctx context.Context, q IndexSearch) (IndexPage, error)
	Sessions(ctx context.Context, q IndexList) ([]IndexSession, error)
}

// PromptBytes bounds a session's first prompt as the index keeps it and a list shows it.
const PromptBytes = 512

// excerpt is `s` cut to at most `n` bytes on a character boundary, with every NUL replaced by a space
// — and the whole size.
func excerpt(s string, n int) (string, int) {
	whole := len(s)
	if len(s) > n {
		cut := n
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return strings.ReplaceAll(s, "\x00", " "), whole
}

// recordTime reads a record's own RFC 3339 `timestamp`; zero when it has none.
func recordTime(v any) time.Time {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// millis reads an opencode `time` value (milliseconds since the epoch); zero when it is not one.
func millis(v any) time.Time {
	n, ok := v.(json.Number)
	if !ok {
		return time.Time{}
	}
	ms, err := n.Int64()
	if err != nil || ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// claudeIndexUnits is one decoded Claude Code record's indexed units.
func claudeIndexUnits(stream string, seq int64, rec map[string]any) []IndexUnit {
	key := strconv.FormatInt(seq, 10)
	when := recordTime(rec["timestamp"])
	inChild := stream != mainStream
	var out []IndexUnit
	for i, u := range ClassifyClaude(rec) {
		class := u.Class
		if class == HumanText && inChild {
			// A subagent's stream is written by its parent agent ([reader.claudePiece]'s rule).
			class = AgentPrompt
		}
		if !IndexedClass(class) {
			continue
		}
		node := at(rec, u.Path)
		iu := IndexUnit{Key: key, Unit: i, Seq: seq, At: when, Class: class}
		var text string
		switch class {
		case ToolCall:
			block, _ := node.(map[string]any)
			iu.Tool, _ = block["name"].(string)
			iu.CallID, _ = block["id"].(string)
			text = iu.Tool + "\n" + indent(block["input"])
		case ToolResult:
			block, _ := node.(map[string]any)
			iu.CallID, _ = block["tool_use_id"].(string)
			text, _ = resultContent(block["content"])
		default:
			text = unitText(node)
		}
		iu.Text, iu.TextBytes = excerpt(text, ExcerptBytes)
		out = append(out, iu)
	}
	return out
}

// opencodeIndexUnits is one opencode PART's indexed units, at its last stored version `seq`. `role` is
// its message's role and `msgAt` its message's creation time (a part with no time of its own takes it).
func opencodeIndexUnits(stream, key string, seq int64, part map[string]any, role string, msgAt time.Time) []IndexUnit {
	at := msgAt
	if tm, ok := part["time"].(map[string]any); ok {
		if t := millis(tm["start"]); !t.IsZero() {
			at = t
		}
	}
	var out []IndexUnit
	for i, u := range ClassifyOpencodePart(role, stream != mainStream, part) {
		if !IndexedClass(u.Class) {
			continue
		}
		iu := IndexUnit{Key: key, Unit: i, Seq: seq, At: at, Class: u.Class}
		var text string
		switch u.Class {
		case ToolCall, ToolResult:
			t := opencodeTool(part, seq)
			iu.Tool = t.Name
			iu.CallID, _ = part["callID"].(string)
			if u.Class == ToolCall {
				text = t.Name + "\n" + t.Input
			} else {
				text = t.Result
			}
		default:
			text = unitText(part)
		}
		iu.Text, iu.TextBytes = excerpt(text, ExcerptBytes)
		out = append(out, iu)
	}
	return out
}

// ---------------------------------------------------------------- the indexer

// The indexer's bounds.
const (
	// BatchUnits and BatchTextBytes bound one write (and so the memory one stream's pass holds, and
	// how long an upload to that root can wait on [archive.Archive.Hold]).
	BatchUnits     = 500
	BatchTextBytes = 4 << 20
	// DefaultUnitsPerSecond is the indexer's rate: the backfill over a whole archive must not take
	// the database, the disk or the pod's CPU away from the listeners it shares them with.
	DefaultUnitsPerSecond = 2000
	// applyTimeout bounds one batch's write, which holds the root's lock while it runs.
	applyTimeout = 30 * time.Second
	// RetryFirst and RetryMax bound the backoff a failed pass is retried on: the first retry after
	// RetryFirst, each next one after twice the last, never more than RetryMax apart.
	RetryFirst = 5 * time.Second
	RetryMax   = 10 * time.Minute
)

// retry is one root whose last pass FAILED: how many times in a row, and when to try again.
type retry struct {
	attempt int
	due     time.Time
}

// Indexer keeps the index current: the archive tells it which roots committed ([Indexer.Committed],
// its half of [archive.Derived]), and [Indexer.Run] indexes them — after a BACKFILL of every stored
// root, which is the same per-root pass ([Indexer.IndexRoot]) from each stream's cursor.
//
// 🔴 ONE CODE PATH FOR LIVE INGEST AND BACKFILL, SO THE BACKFILL CANNOT INDEX DIFFERENTLY. A root is
// indexed from where its cursor stands (0 for a root never seen), so the backfill is RESUMABLE by
// construction: a restart re-reads the streams but writes only what no batch committed.
//
// ⚠ IT ASSUMES ONE `cairn-ui` REPLICA, as the archive does (decision 1, Q12).
type Indexer struct {
	index Index
	rate  int
	log   func(string)
	// sleep is the rate limit's clock; tests replace it.
	sleep func(time.Duration)
	// beforeWrite, when set (tests only), runs after a stream was read and before its batch is
	// written — so a deletion can be placed in that window deterministically.
	beforeWrite func(root string)
	// onDecode, when set (tests only), runs for every Claude Code record a pass decodes — so a test can
	// see that a pass never re-reads the records before its cursor.
	onDecode func(seq int64)

	// running is set by [Indexer.Run]. Until then [Indexer.Committed] queues nothing: an indexer
	// wired only for the cascade (a multi-user instance with a database) must not grow a queue
	// nobody drains, and a root committed before Run starts is the backfill's.
	running atomic.Bool

	mu      sync.Mutex
	pending map[string]bool
	wake    chan struct{}
	// retries is every root whose last pass failed, retried on a bounded backoff ([Indexer.failed])
	// until a pass succeeds — a root no longer stored succeeds (it writes nothing).
	retries map[string]retry
	// now and retryFirst are the backoff's clock and first step; tests replace them.
	now        func() time.Time
	retryFirst time.Duration
}

// NewIndexer builds an indexer writing to `ix` at most `unitsPerSecond` units a second (0 is
// unbounded). It indexes nothing until [Indexer.Run].
func NewIndexer(ix Index, unitsPerSecond int, log func(string)) *Indexer {
	if log == nil {
		log = func(string) {}
	}
	return &Indexer{index: ix, rate: unitsPerSecond, log: log, sleep: time.Sleep,
		pending: map[string]bool{}, wake: make(chan struct{}, 1), retries: map[string]retry{}, now: time.Now,
		retryFirst: RetryFirst}
}

var _ archive.Derived = (*Indexer)(nil)

// Committed queues `root` for indexing. It never blocks: the archive calls it under the root's lock.
func (x *Indexer) Committed(root string) {
	if !x.running.Load() {
		return
	}
	x.mu.Lock()
	x.pending[root] = true
	x.mu.Unlock()
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

// Forget removes `root` from the index — the archive's deletion cascade calls it ([archive.Derived]).
func (x *Indexer) Forget(root string) error {
	ctx, cancel := context.WithTimeout(context.Background(), applyTimeout)
	defer cancel()
	if err := x.index.Forget(ctx, root); err != nil {
		return fmt.Errorf("transcript index: forgetting a deleted session: %w", err)
	}
	return nil
}

// Run indexes until `ctx` ends: first the BACKFILL — every stored root, with any root an upload
// queued taken first — then whatever uploads queue. It runs in its own goroutine and never holds a
// lock an upload waits on for longer than one batch.
func (x *Indexer) Run(ctx context.Context, s *Store) {
	x.running.Store(true)
	x.Backfill(ctx, s)
	for {
		var due <-chan time.Time
		var t *time.Timer
		if d, ok := x.nextRetry(); ok {
			t = time.NewTimer(d)
			due = t.C
		}
		select {
		case <-ctx.Done():
			return
		case <-x.wake:
		case <-due:
		}
		if t != nil {
			t.Stop()
		}
		x.drain(ctx, s)
	}
}

// failed schedules `root` for another pass after the next backoff step, and logs that step ONCE.
//
// 🔴 A FAILED PASS IS NOT DROPPED. It used to be: the root stayed stale until its next upload or a
// restart, which for a finished session is never. It is retried for as long as the root exists.
func (x *Indexer) failed(root string, err error) {
	x.mu.Lock()
	r := x.retries[root]
	r.attempt++
	step := x.retryFirst
	for i := 1; i < r.attempt && step < RetryMax; i++ {
		step *= 2
	}
	step = min(step, RetryMax)
	r.due = x.now().Add(step)
	x.retries[root] = r
	x.mu.Unlock()
	x.log(fmt.Sprintf("transcript index: indexing a session failed (attempt %d), retrying in %v: %v", r.attempt, step, err))
}

// nextRetry is how long until the earliest scheduled retry, false when none is scheduled.
func (x *Indexer) nextRetry() (time.Duration, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	var first time.Time
	for _, r := range x.retries {
		if first.IsZero() || r.due.Before(first) {
			first = r.due
		}
	}
	if first.IsZero() {
		return 0, false
	}
	return max(first.Sub(x.now()), 0), true
}

// pass runs one pass over `root` and keeps the retry schedule: a success clears it, a failure
// schedules the next step.
func (x *Indexer) pass(ctx context.Context, s *Store, root string) bool {
	if err := x.IndexRoot(ctx, s, root); err != nil {
		if ctx.Err() == nil {
			x.failed(root, err)
		}
		return false
	}
	x.mu.Lock()
	delete(x.retries, root)
	x.mu.Unlock()
	return true
}

// Backfill indexes every stored root from its cursor, and first removes the rows of every root the
// archive no longer holds (a deletion made while no index was wired to the cascade).
func (x *Indexer) Backfill(ctx context.Context, s *Store) {
	if s == nil || s.archive == nil {
		return
	}
	forgot, err := x.sweepOrphans(ctx, s)
	if err != nil {
		x.log("transcript index: the orphan sweep failed: " + err.Error())
	}
	roots, err := s.archive.Roots()
	if err != nil {
		x.log("transcript index: the backfill cannot list the archive: " + err.Error())
		return
	}
	failed := 0
	for _, root := range roots {
		if ctx.Err() != nil {
			return
		}
		x.drain(ctx, s)
		if !x.pass(ctx, s, root) {
			failed++
		}
	}
	x.log(fmt.Sprintf("transcript index: backfill done — %d session(s) in the archive, %d failed (retried on backoff), %d orphan(s) forgotten",
		len(roots), failed, forgot))
}

// sweepOrphans forgets every root the index holds and the archive does not. A deletion is FINAL
// (`archive.gone`), so a root with no meta cannot come back while this runs.
func (x *Indexer) sweepOrphans(ctx context.Context, s *Store) (int, error) {
	held, err := x.index.Roots(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, root := range held {
		meta, err := s.archive.ReadMeta(root)
		if err != nil || meta != nil {
			continue
		}
		if err := x.index.Forget(ctx, root); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// drain indexes every root queued so far, and every failed root whose retry is due.
func (x *Indexer) drain(ctx context.Context, s *Store) {
	x.mu.Lock()
	roots := make([]string, 0, len(x.pending))
	for r := range x.pending {
		roots = append(roots, r)
	}
	clear(x.pending)
	now := x.now()
	for r, rt := range x.retries {
		if !rt.due.After(now) && !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	x.mu.Unlock()
	slices.Sort(roots)
	for _, root := range roots {
		if ctx.Err() != nil {
			return
		}
		x.pass(ctx, s, root)
	}
}

// IndexRoot brings one root's rows up to its stored records: every stream from its cursor. A root
// not stored (never, or deleted since it was queued) writes nothing.
func (x *Indexer) IndexRoot(ctx context.Context, s *Store, root string) error {
	meta, err := s.archive.ReadMeta(root)
	if err != nil || meta == nil {
		return err
	}
	cursors, err := x.index.Cursors(ctx, root)
	if err != nil {
		return err
	}
	sess := IndexSession{Root: meta.Root, Owner: meta.Owner, Host: meta.Host, Runtime: meta.Runtime}
	streams := make([]string, 0, len(meta.Streams))
	for name := range meta.Streams {
		// The read ledger is the client's report of what the session READ, folded into `V`; it is
		// not conversation and no reader shows it as one.
		if name != archive.LedgerStream {
			streams = append(streams, name)
		}
	}
	// `main` first, so its first prompt is the session's.
	slices.SortFunc(streams, func(a, b string) int {
		if (a == mainStream) != (b == mainStream) {
			if a == mainStream {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, stream := range streams {
		if cursors[stream].Through >= meta.Streams[stream].SeqTo {
			continue
		}
		if meta.Runtime == "opencode" {
			err = x.opencodeStream(ctx, s, meta, &sess, stream, cursors[stream].Through)
		} else {
			err = x.claudeStream(ctx, s, meta, &sess, stream, cursors[stream])
		}
		if errors.Is(err, archive.ErrNoSession) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// batcher collects one stream's units and writes them in bounded batches.
type batcher struct {
	x     *Indexer
	s     *Store
	b     IndexBatch
	bytes int
	// cwds is the batch's per-directory summary, keyed by directory, in first-seen order.
	cwds map[string]*IndexCwd
}

func (bt *batcher) add(key string, units []IndexUnit) {
	bt.b.Keys = append(bt.b.Keys, key)
	for _, u := range units {
		bt.b.Units = append(bt.b.Units, u)
		bt.bytes += len(u.Text)
	}
}

func (bt *batcher) full() bool { return len(bt.b.Units) >= BatchUnits || bt.bytes >= BatchTextBytes }

// flush writes the batch with the cursor at `through`, UNDER the root's lock ([archive.Archive.Hold]),
// then waits out the rate.
func (bt *batcher) flush(ctx context.Context, through int64) error {
	bt.b.Through = through
	n := len(bt.b.Units)
	if bt.x.beforeWrite != nil {
		bt.x.beforeWrite(bt.b.Session.Root)
	}
	bt.b.Cwds = bt.b.Cwds[:0]
	for _, c := range bt.cwds {
		bt.b.Cwds = append(bt.b.Cwds, *c)
	}
	sort.Slice(bt.b.Cwds, func(i, j int) bool { return bt.b.Cwds[i].Cwd < bt.b.Cwds[j].Cwd })
	bt.cwds = nil
	err := bt.s.archive.Hold(bt.b.Session.Root, func(*archive.Meta) error {
		actx, cancel := context.WithTimeout(ctx, applyTimeout)
		defer cancel()
		return bt.x.index.Apply(actx, bt.b)
	})
	bt.b.Keys, bt.b.Units, bt.b.Cwds, bt.bytes = nil, nil, nil, 0
	if err != nil {
		return err
	}
	if bt.x.rate > 0 && n > 0 {
		bt.x.sleep(time.Duration(n) * time.Second / time.Duration(bt.x.rate))
	}
	return nil
}

// note folds what one record says about its session into the row.
func (bt *batcher) note(stream string, at time.Time, cwd string, units []IndexUnit) {
	sess := &bt.b.Session
	if !at.IsZero() {
		if sess.FirstAt.IsZero() || at.Before(sess.FirstAt) {
			sess.FirstAt = at
		}
		if at.After(sess.LastAt) {
			sess.LastAt = at
		}
	}
	if sess.Cwd == "" && cwd != "" {
		sess.Cwd, _ = excerpt(cwd, PromptBytes)
	}
	prompt := ""
	if stream == mainStream {
		for _, u := range units {
			if u.Class == HumanText && strings.TrimSpace(u.Text) != "" {
				prompt, _ = excerpt(u.Text, PromptBytes)
				break
			}
		}
	}
	if sess.FirstPrompt == "" {
		sess.FirstPrompt = prompt
	}
	// The per-directory row: what this record says about ITS directory.
	if cwd == "" {
		return
	}
	cwd, _ = excerpt(cwd, PromptBytes)
	if bt.cwds == nil {
		bt.cwds = map[string]*IndexCwd{}
	}
	c := bt.cwds[cwd]
	if c == nil {
		c = &IndexCwd{Cwd: cwd}
		bt.cwds[cwd] = c
	}
	if c.FirstPrompt == "" {
		c.FirstPrompt = prompt
	}
	if !at.IsZero() {
		if c.FirstAt.IsZero() || at.Before(c.FirstAt) {
			c.FirstAt = at
		}
		if at.After(c.LastAt) {
			c.LastAt = at
		}
	}
}

// withCwd is `units` with each one's [IndexUnit.Cwd] set to `cwd`, bounded.
func withCwd(units []IndexUnit, cwd string) []IndexUnit {
	cwd, _ = excerpt(cwd, PromptBytes)
	for i := range units {
		units[i].Cwd = cwd
	}
	return units
}

// claudeStream indexes one Claude Code stream's records after `cursor`. Records never change, so the
// cursor is exact: each batch carries it to its own last record.
func (x *Indexer) claudeStream(ctx context.Context, s *Store, meta *archive.Meta, sess *IndexSession, stream string, cur Cursor) error {
	bt := &batcher{x: x, s: s, b: IndexBatch{Session: *sess, Stream: stream}}
	cursor := cur.Through
	last := cursor
	// cwd is the working directory in force at each record: its own `cwd`, else the last one named
	// before it in this stream. It RESUMES from the cursor ([Cursor.Cwd], written with every batch), so
	// a pass decodes only the records after the cursor — never the ones an earlier pass indexed.
	cwd := cur.Cwd
	err := scanTo(s.archive, meta, stream, func(r Record) error {
		if r.Seq <= cursor {
			return nil
		}
		last = r.Seq
		if x.onDecode != nil {
			x.onDecode(r.Seq)
		}
		rec := decodeObject(r.Rec)
		if c, _ := rec["cwd"].(string); c != "" {
			cwd = c
		}
		if rec == nil {
			return nil
		}
		units := withCwd(claudeIndexUnits(stream, r.Seq, rec), cwd)
		bt.note(stream, recordTime(rec["timestamp"]), cwd, units)
		if len(units) > 0 {
			bt.add(strconv.FormatInt(r.Seq, 10), units)
		}
		if bt.full() {
			bt.b.ThroughCwd = cwd
			return bt.flush(ctx, r.Seq)
		}
		return nil
	})
	if err != nil {
		return err
	}
	*sess = bt.b.Session
	if last > cursor {
		bt.b.ThroughCwd = cwd
		if err := bt.flush(ctx, last); err != nil {
			return err
		}
	}
	return nil
}

// opencodeStream indexes one opencode stream: every PART whose last stored version, or whose
// message's last stored version, came after `cursor`, rewritten whole.
//
// 🔴 TWO SCANS, SO MEMORY IS BOUNDED BY THE KEYS AND NEVER BY THE BYTES: the first finds each key's
// last version and each message's role (a part's class depends on it — [ClassifyOpencodePart]); the
// second reads only the parts that changed. An opencode unit is stored once per VERSION and only the
// last one is the unit, which is the reading model's rule ([reader.opencodeStream]) too.
//
// ⚠ The cursor moves only with the LAST batch, so a crash mid-stream rewrites the changed parts again
// rather than skipping any; the rewrite replaces by key, so it writes no duplicate.
func (x *Indexer) opencodeStream(ctx context.Context, s *Store, meta *archive.Meta, sess *IndexSession, stream string, cursor int64) error {
	type message struct {
		role string
		seq  int64
		at   time.Time
	}
	last := map[string]int64{}
	msgs := map[string]message{}
	var cwd string
	var through int64
	err := scanTo(s.archive, meta, stream, func(r Record) error {
		through = r.Seq
		key := opencodeKey(r.Src)
		last[key] = r.Seq
		switch {
		case strings.HasPrefix(key, "msg:"):
			if info := decodeObject(r.Rec); info != nil {
				m := message{seq: r.Seq}
				m.role, _ = info["role"].(string)
				if tm, ok := info["time"].(map[string]any); ok {
					m.at = millis(tm["created"])
				}
				msgs[strings.TrimPrefix(key, "msg:")] = m
			}
		case key == "info":
			if info := decodeObject(r.Rec); info != nil {
				cwd, _ = info["directory"].(string)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	bt := &batcher{x: x, s: s, b: IndexBatch{Session: *sess, Stream: stream}}
	bt.note(stream, time.Time{}, cwd, nil)
	err = scanTo(s.archive, meta, stream, func(r Record) error {
		key := opencodeKey(r.Src)
		if last[key] != r.Seq || !strings.HasPrefix(key, "prt:") {
			return nil
		}
		part := decodeObject(r.Rec)
		var units []IndexUnit
		changed := r.Seq > cursor
		if part != nil {
			msgID, _ := part["messageID"].(string)
			m := msgs[msgID]
			changed = changed || m.seq > cursor
			if !changed {
				return nil
			}
			units = withCwd(opencodeIndexUnits(stream, key, r.Seq, part, m.role, m.at), cwd)
			var at time.Time
			for _, u := range units {
				at = u.At
			}
			bt.note(stream, at, cwd, units)
		}
		if !changed {
			return nil
		}
		bt.add(key, units)
		if bt.full() {
			return bt.flush(ctx, cursor)
		}
		return nil
	})
	if err != nil {
		return err
	}
	*sess = bt.b.Session
	return bt.flush(ctx, through)
}
