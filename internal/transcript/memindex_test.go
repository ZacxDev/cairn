package transcript

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// memIndex is an in-memory [Index] for this package's tests, with `internal/pgstore`'s SEMANTICS where
// a test depends on them — and the Postgres tier (`internal/pgstore/transcriptindex_pgtest_test.go`)
// measuring the real one.
//
// 🔴 A ROW KEY THAT ALREADY EXISTS IS AN ERROR, AS THE PRIMARY KEY MAKES IT IN POSTGRES — never a
// silent overwrite. So an indexer that forgot to name a key it rewrites ([IndexBatch.Keys]) fails its
// write here exactly as it would there, instead of looking idempotent.
//
// Its match is a case-insensitive "every word appears" and its rank the unit's own count of those
// words: per document, like `ts_rank`.
type memIndex struct {
	mu       sync.Mutex
	sessions map[string]IndexSession
	rows     map[string]IndexUnit // rowKey → unit
	rowRoot  map[string]string
	rowStrm  map[string]string
	cursors  map[string]map[string]Cursor
	// cwds is each root's per-directory rows ([IndexCwd]), merged as the SQL merges them.
	cwds    map[string]map[string]IndexCwd
	applies int
	// beforeApply, when set, runs at the start of every Apply (a test's seam).
	beforeApply func(IndexBatch)
	// onCursors, when set, runs at the start of every Cursors call.
	onCursors func(root string)
	// failApplies is how many Apply calls to fail before succeeding — a transient database error.
	failApplies int
}

// inDirs is the per-record directory filter both the SQL and this double apply: a prefix (`cwd`) and
// the `cwd_under` set ([transcriptwire.CwdUnderAny]), each ignored when empty.
func inDirs(cwd, prefix string, under []string) bool {
	return strings.HasPrefix(cwd, prefix) && (len(under) == 0 || transcriptwire.CwdUnderAny(cwd, under))
}

func newMemIndex() *memIndex {
	return &memIndex{sessions: map[string]IndexSession{}, rows: map[string]IndexUnit{}, rowRoot: map[string]string{},
		rowStrm: map[string]string{}, cursors: map[string]map[string]Cursor{}, cwds: map[string]map[string]IndexCwd{}}
}

func rowKey(root, stream, key string, unit int) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", root, stream, key, unit)
}

func (m *memIndex) Cursors(_ context.Context, root string) (map[string]Cursor, error) {
	if m.onCursors != nil {
		m.onCursors(root)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Cursor{}
	for s, n := range m.cursors[root] {
		out[s] = n
	}
	return out, nil
}

func (m *memIndex) Apply(_ context.Context, b IndexBatch) error {
	if m.beforeApply != nil {
		m.beforeApply(b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failApplies > 0 {
		m.failApplies--
		return fmt.Errorf("memIndex: the database is briefly unavailable")
	}
	m.applies++
	root := b.Session.Root
	s, ok := m.sessions[root]
	if !ok {
		s = b.Session
	} else {
		if s.Cwd == "" {
			s.Cwd = b.Session.Cwd
		}
		if s.FirstPrompt == "" {
			s.FirstPrompt = b.Session.FirstPrompt
		}
		if s.FirstAt.IsZero() || (!b.Session.FirstAt.IsZero() && b.Session.FirstAt.Before(s.FirstAt)) {
			s.FirstAt = b.Session.FirstAt
		}
		if b.Session.LastAt.After(s.LastAt) {
			s.LastAt = b.Session.LastAt
		}
	}
	if m.cwds[root] == nil {
		m.cwds[root] = map[string]IndexCwd{}
	}
	for _, c := range b.Cwds {
		old, ok := m.cwds[root][c.Cwd]
		if ok {
			if old.FirstPrompt != "" {
				c.FirstPrompt = old.FirstPrompt
			}
			if !old.FirstAt.IsZero() && (c.FirstAt.IsZero() || old.FirstAt.Before(c.FirstAt)) {
				c.FirstAt = old.FirstAt
			}
			if old.LastAt.After(c.LastAt) {
				c.LastAt = old.LastAt
			}
		}
		m.cwds[root][c.Cwd] = c
	}
	for k, u := range m.rows {
		if m.rowRoot[k] == root && m.rowStrm[k] == b.Stream && slices.Contains(b.Keys, u.Key) {
			delete(m.rows, k)
		}
	}
	for _, u := range b.Units {
		if !IndexedClass(u.Class) {
			return fmt.Errorf("memIndex: class %q violates the class CHECK", u.Class)
		}
		k := rowKey(root, b.Stream, u.Key, u.Unit)
		if _, dup := m.rows[k]; dup {
			return fmt.Errorf("memIndex: duplicate key %q", k)
		}
		m.rows[k], m.rowRoot[k], m.rowStrm[k] = u, root, b.Stream
	}
	// Resolve result tools from calls, as the SQL does.
	calls := map[string]string{}
	for k, u := range m.rows {
		if m.rowRoot[k] == root && m.rowStrm[k] == b.Stream && u.Class == ToolCall && u.CallID != "" {
			calls[u.CallID] = u.Tool
		}
	}
	for k, u := range m.rows {
		if m.rowRoot[k] == root && m.rowStrm[k] == b.Stream && u.Class == ToolResult && u.Tool == "" && calls[u.CallID] != "" {
			u.Tool = calls[u.CallID]
			m.rows[k] = u
		}
	}
	m.sessions[root] = s
	if m.cursors[root] == nil {
		m.cursors[root] = map[string]Cursor{}
	}
	if old := m.cursors[root][b.Stream]; b.Through >= old.Through {
		m.cursors[root][b.Stream] = Cursor{Through: b.Through, Cwd: b.ThroughCwd}
	}
	return nil
}

func (m *memIndex) Forget(_ context.Context, root string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, root)
	delete(m.cursors, root)
	delete(m.cwds, root)
	for k := range m.rows {
		if m.rowRoot[k] == root {
			delete(m.rows, k)
		}
	}
	return nil
}

func (m *memIndex) Roots(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for r := range m.sessions {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

// put stores rows for a root directly — a row that OUTLIVED its session, as a crash or an older build
// would leave one.
func (m *memIndex) put(s IndexSession, stream string, units ...IndexUnit) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[s.Root] = s
	for _, u := range units {
		k := rowKey(s.Root, stream, u.Key, u.Unit)
		m.rows[k], m.rowRoot[k], m.rowStrm[k] = u, s.Root, stream
	}
}

// count is how many rows the index holds for `root` (every stream when stream is "").
func (m *memIndex) count(root, stream string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k := range m.rows {
		if m.rowRoot[k] == root && (stream == "" || m.rowStrm[k] == stream) {
			n++
		}
	}
	return n
}

func (m *memIndex) Search(_ context.Context, q IndexSearch) (IndexPage, error) {
	switch q.Query {
	case "-only": // what the Postgres index refuses: nothing to look for
		return IndexPage{}, ErrQueryUnsearchable
	case "too broad": // what it refuses when the window step outlives its timeout
		return IndexPage{}, ErrQueryTooBroad
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	words := strings.Fields(strings.ToLower(q.Query))
	type row struct {
		h    IndexHit
		unit int
	}
	var all []row
	for k, u := range m.rows {
		root := m.rowRoot[k]
		s := m.sessions[root]
		if s.Owner != q.Owner || (q.Session != "" && root != q.Session) || !inDirs(u.Cwd, q.Cwd, q.CwdUnder) {
			continue
		}
		if (!q.Since.IsZero() && (u.At.IsZero() || u.At.Before(q.Since))) || (!q.Until.IsZero() && (u.At.IsZero() || !u.At.Before(q.Until))) {
			continue
		}
		text := strings.ToLower(u.Text)
		rank := 0
		for _, w := range words {
			n := strings.Count(text, w)
			if n == 0 {
				rank = -1
				break
			}
			rank += n
		}
		if rank <= 0 {
			continue
		}
		all = append(all, row{IndexHit{Root: root, Stream: m.rowStrm[k], Seq: u.Seq, At: u.At, Class: u.Class, Tool: u.Tool,
			Cwd: u.Cwd, Snippet: u.Text, TextBytes: u.TextBytes, Rank: float64(rank)}, u.Unit})
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		switch {
		case a.h.Rank != b.h.Rank:
			return a.h.Rank > b.h.Rank
		case !a.h.At.Equal(b.h.At):
			return a.h.At.After(b.h.At)
		case a.h.Root != b.h.Root:
			return a.h.Root < b.h.Root
		case a.h.Stream != b.h.Stream:
			return a.h.Stream < b.h.Stream
		case a.h.Seq != b.h.Seq:
			return a.h.Seq < b.h.Seq
		}
		return a.unit < b.unit
	})
	var out []IndexHit
	for i := q.Offset; i < len(all) && len(out) < q.Limit; i++ {
		out = append(out, all[i].h)
	}
	return IndexPage{Hits: out}, nil
}

func (m *memIndex) Sessions(_ context.Context, q IndexList) ([]IndexSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []IndexSession
	for root, s := range m.sessions {
		if s.Owner != q.Owner || (q.Session != "" && root != q.Session) {
			continue
		}
		if q.Cwd != "" || len(q.CwdUnder) > 0 {
			// The SQL's filtered listing: any passing directory row; the earliest-first one (ties: the
			// smaller) answers its directory and prompt; the span covers every passing row.
			var pass []IndexCwd
			for _, c := range m.cwds[root] {
				if inDirs(c.Cwd, q.Cwd, q.CwdUnder) {
					pass = append(pass, c)
				}
			}
			if len(pass) == 0 {
				continue
			}
			sort.Slice(pass, func(i, j int) bool {
				a, b := pass[i], pass[j]
				switch {
				case a.FirstAt.IsZero() != b.FirstAt.IsZero():
					return !a.FirstAt.IsZero()
				case !a.FirstAt.Equal(b.FirstAt):
					return a.FirstAt.Before(b.FirstAt)
				}
				return a.Cwd < b.Cwd
			})
			s.Cwd, s.FirstPrompt, s.FirstAt, s.LastAt = pass[0].Cwd, pass[0].FirstPrompt, time.Time{}, time.Time{}
			for _, c := range pass {
				if !c.FirstAt.IsZero() && (s.FirstAt.IsZero() || c.FirstAt.Before(s.FirstAt)) {
					s.FirstAt = c.FirstAt
				}
				if c.LastAt.After(s.LastAt) {
					s.LastAt = c.LastAt
				}
			}
		}
		if (!q.Since.IsZero() && s.LastAt.Before(q.Since)) || (!q.Until.IsZero() && !s.FirstAt.Before(q.Until)) {
			continue
		}
		all = append(all, s)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].LastAt.Equal(all[j].LastAt) {
			return all[i].LastAt.After(all[j].LastAt)
		}
		return all[i].Root < all[j].Root
	})
	var out []IndexSession
	for i := q.Offset; i < len(all) && len(out) < q.Limit; i++ {
		out = append(out, all[i])
	}
	return out, nil
}

var _ Index = (*memIndex)(nil)
