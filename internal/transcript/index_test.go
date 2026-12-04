package transcript

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ZacxDev/cairn/internal/control"
	"github.com/ZacxDev/cairn/internal/redact"
	"github.com/ZacxDev/cairn/internal/transcript/archive"
	"github.com/ZacxDev/cairn/internal/transcript/transcripttest"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// THE L2 INDEX (Phase 1 of `claudedocs/plan-cairn-v1-event-log.md`) over a real archive and an
// in-memory index with the Postgres store's semantics ([memIndex]). The SQL itself — ranking, the
// query parser, the class CHECK — is measured in the Postgres tier
// (`internal/pgstore/transcriptindex_pgtest_test.go`). Everything here is SYNTHETIC: the generator's
// world (`testdata/synthetic_world.json`), sessions `s-…`, the owner `user:usr_idxowner`, year 2000.

const idxOwner = "user:usr_idxowner"

var idxViewer = Viewer{Principal: control.Principal{Kind: control.KindUser, ID: "usr_idxowner"}}

// indexedClassesLiteral is Q3's set spelled BY HAND, so the count below is not derived from the
// function it checks ([IndexedClass]).
var indexedClassesLiteral = map[Class]bool{"human-text": true, "agent-prompt": true, "assistant-text": true,
	"tool-call": true, "tool-result": true}

func opencodeSrc(key string, raw []byte) string {
	sum := sha256.Sum256(raw)
	return key + "@" + hex.EncodeToString(sum[:6])
}

// opencodeExportUnits splits a v1 opencode export the way the capture agent does: the session's
// `info`, then each message's `info` and its parts.
func opencodeExportUnits(t *testing.T, raw json.RawMessage) (keys []string, recs []string) {
	t.Helper()
	var doc struct {
		Info     json.RawMessage `json:"info"`
		Messages []struct {
			Info  json.RawMessage   `json:"info"`
			Parts []json.RawMessage `json:"parts"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	keys, recs = append(keys, "info"), append(recs, string(doc.Info))
	for _, m := range doc.Messages {
		var mi struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(m.Info, &mi)
		keys, recs = append(keys, "msg:"+mi.ID), append(recs, string(m.Info))
		for _, p := range m.Parts {
			var pi struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(p, &pi)
			keys, recs = append(keys, "prt:"+pi.ID), append(recs, string(p))
		}
	}
	return keys, recs
}

// storeOpencodeExport appends every unit of one export whose bytes differ from what `seen` holds — a
// later export ships only its new and changed units, as the capture agent does.
func storeOpencodeExport(t *testing.T, a *archive.Archive, s transcripttest.Session, stream string, raw json.RawMessage, seen map[string]string) int {
	t.Helper()
	keys, recs := opencodeExportUnits(t, raw)
	var outRecs, outSrcs []string
	for i, k := range keys {
		if seen[stream+"|"+k] == recs[i] {
			continue
		}
		seen[stream+"|"+k] = recs[i]
		outRecs, outSrcs = append(outRecs, recs[i]), append(outSrcs, opencodeSrc(k, []byte(recs[i])))
	}
	if len(outRecs) > 0 {
		transcripttest.Append(t, a, s, stream, hostRedacted(t, outRecs), outSrcs...)
	}
	return len(outRecs)
}

// storeWorld stores every Claude Code session of the synthetic world, and its opencode root and child
// at the export's BEFORE state; `after` then ships the AFTER export's new and changed units.
func storeWorld(t *testing.T, a *archive.Archive) (roots []string, after func()) {
	t.Helper()
	w := loadWorld(t)
	var paths []string
	for path := range w.Claude.Files {
		if strings.HasSuffix(path, ".jsonl") {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	seenRoot := map[string]bool{}
	for _, path := range paths {
		rest := strings.TrimPrefix(path[strings.Index(path, "/")+1:], "")
		root, stream := strings.TrimSuffix(rest, ".jsonl"), "main"
		if i := strings.Index(rest, "/subagents/agent-"); i >= 0 {
			root, stream = rest[:i], "subagent:"+strings.TrimSuffix(rest[i+len("/subagents/agent-"):], ".jsonl")
		}
		lines := strings.Split(strings.TrimRight(w.Claude.Files[path]["utf8"], "\n"), "\n")
		transcripttest.Append(t, a, transcripttest.Session{Root: root, Owner: idxOwner}, stream, hostRedacted(t, lines))
		if !seenRoot[root] {
			seenRoot[root] = true
			roots = append(roots, root)
		}
	}
	ocRoot, ocChild := w.Sessions["oc-root"].ID, w.Sessions["oc-child"].ID
	oc := transcripttest.Session{Root: ocRoot, Owner: idxOwner, Runtime: "opencode"}
	seen := map[string]string{}
	storeOpencodeExport(t, a, oc, "main", w.Opencode.Exports["before"][ocRoot], seen)
	storeOpencodeExport(t, a, oc, "child:"+ocChild, w.Opencode.Exports["before"][ocChild], seen)
	roots = append(roots, ocRoot)
	return roots, func() {
		n := storeOpencodeExport(t, a, oc, "main", w.Opencode.Exports["after"][ocRoot], seen)
		n += storeOpencodeExport(t, a, oc, "child:"+ocChild, w.Opencode.Exports["after"][ocChild], seen)
		if n == 0 {
			t.Fatal("INSTRUMENT CONTROL: the AFTER export shipped no unit — the versioned path is not exercised")
		}
	}
}

// classifierCount is the classifier's own answer for one stored stream: how many of its units are of
// an indexed class — every record of a Claude Code stream; each opencode unit at its LAST version. It
// asks the classifier and the literal class set, never the indexer.
func classifierCount(t *testing.T, a *archive.Archive, root, stream string) (indexed, thinking int) {
	t.Helper()
	meta, err := a.ReadMeta(root)
	if err != nil || meta == nil {
		t.Fatalf("%s is not stored (%v)", root, err)
	}
	recs, err := a.ReadStream(root, stream)
	if err != nil {
		t.Fatal(err)
	}
	tally := func(units []Unit) {
		for _, u := range units {
			if indexedClassesLiteral[u.Class] {
				indexed++
			}
			if u.Class == Thinking {
				thinking++
			}
		}
	}
	if meta.Runtime != "opencode" {
		for _, r := range recs {
			if rec := decodeObject(r.Rec); rec != nil {
				tally(ClassifyClaude(rec))
			}
		}
		return indexed, thinking
	}
	last := map[string]archive.StoredRecord{}
	for _, r := range recs {
		last[opencodeKey(r.Src)] = r
	}
	roles := map[string]string{}
	for k, r := range last {
		if id, ok := strings.CutPrefix(k, "msg:"); ok {
			roles[id], _ = decodeObject(r.Rec)["role"].(string)
		}
	}
	for k, r := range last {
		if strings.HasPrefix(k, "prt:") {
			part := decodeObject(r.Rec)
			msg, _ := part["messageID"].(string)
			tally(ClassifyOpencodePart(roles[msg], stream != "main", part))
		}
	}
	return indexed, thinking
}

// indexAll runs the indexer's per-root pass over every root, with no rate limit.
func indexAll(t *testing.T, x *Indexer, s *Store, roots []string) {
	t.Helper()
	for _, r := range roots {
		if err := x.IndexRoot(context.Background(), s, r); err != nil {
			t.Fatalf("indexing %s: %v", r, err)
		}
	}
}

func newIdx(t *testing.T, a *archive.Archive) (*memIndex, *Indexer, *Store) {
	t.Helper()
	ix := newMemIndex()
	x := NewIndexer(ix, 0, func(line string) { t.Log(line) })
	s := NewStore(a, t.TempDir()).WithPolicy(Policy{SingleUser: true}).WithIndex(ix)
	return ix, x, s
}

// TestTheIndexHoldsExactlyTheClassifiersIndexedUnitsPerStream — exit criterion (a): over the whole
// synthetic world (eleven Claude Code sessions, a rich one with two subagents, and an opencode root
// with a child session), PER STREAM, the rows the index holds equal the classifier's indexed-class
// units — counted independently, and reported as pairs. The opencode session is then shipped a SECOND
// export (one added part, three changed) and indexed again: the pair must still hold, which is the
// versioned-unit rewrite (a later version REPLACES the earlier rows).
//
// CONTROLS: the world holds thinking units (so "skip thinking" is exercised, and the index holds
// none); the total is non-zero.
func TestTheIndexHoldsExactlyTheClassifiersIndexedUnitsPerStream(t *testing.T) {
	a := transcripttest.Open(t)
	roots, after := storeWorld(t, a)
	ix, x, s := newIdx(t, a)
	check := func(phase string) {
		t.Helper()
		total, thinking, streams := 0, 0, 0
		for _, root := range roots {
			meta, _ := a.ReadMeta(root)
			for stream := range meta.Streams {
				want, th := classifierCount(t, a, root, stream)
				got := ix.count(root, stream)
				t.Logf("%s %s/%s: classifier=%d index=%d", phase, root, stream, want, got)
				if got != want {
					t.Errorf("%s: %s/%s holds %d rows, the classifier says %d indexed units", phase, root, stream, got, want)
				}
				total, thinking, streams = total+want, thinking+th, streams+1
			}
		}
		t.Logf("%s: %d streams, %d indexed units, %d thinking units not indexed", phase, streams, total, thinking)
		if total == 0 || thinking == 0 || streams < 14 {
			t.Fatalf("INSTRUMENT CONTROL: %d streams, %d indexed and %d thinking units — the world does not exercise the count", streams, total, thinking)
		}
	}
	indexAll(t, x, s, roots)
	check("before")
	after()
	indexAll(t, x, s, roots)
	check("after")
}

// TestAnUploadInPiecesIndexesEveryUnitOnce — a session arriving in three uploads, indexed after each
// and again with nothing new, and then from cursor 0 as a crash would leave it: the same rows every
// time, never a duplicate. [memIndex] refuses a duplicate key as the primary key does, so an indexer
// that rewrote a record without naming its key is RED here (measured: dropping `bt.add`'s key append).
func TestAnUploadInPiecesIndexesEveryUnitOnce(t *testing.T) {
	a := transcripttest.Open(t)
	sess := transcripttest.Session{Root: "s-idx-pieces", Owner: idxOwner}
	recs := []string{
		`{"type":"user","timestamp":"2000-01-02T03:00:00Z","cwd":"/work/alpha","message":{"role":"user","content":"first synthetic prompt"}}`,
		`{"type":"assistant","timestamp":"2000-01-02T03:00:01Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hidden musing","signature":"c2ln"},{"type":"text","text":"an answer"},{"type":"tool_use","id":"toolu_p1","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","timestamp":"2000-01-02T03:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_p1","content":"alpha beta"}]},"toolUseResult":{"stdout":"alpha beta"}}`,
		`{"type":"attachment","attachment":{"type":"hook_success"}}`,
		`{"type":"user","timestamp":"2000-01-02T03:00:04Z","message":{"role":"user","content":"second synthetic prompt"}}`,
	}
	ix, x, s := newIdx(t, a)
	for _, piece := range [][]string{recs[:2], recs[2:4], recs[4:]} {
		transcripttest.Append(t, a, sess, "main", piece)
		indexAll(t, x, s, []string{sess.Root})
	}
	want, _ := classifierCount(t, a, sess.Root, "main")
	if want != 5 {
		t.Fatalf("INSTRUMENT CONTROL: the classifier counts %d indexed units, want 5 (two prompts, the text, the call, its result)", want)
	}
	if got := ix.count(sess.Root, "main"); got != want {
		t.Fatalf("after three uploads the index holds %d rows, want %d", got, want)
	}
	indexAll(t, x, s, []string{sess.Root})
	ix.cursors[sess.Root]["main"] = Cursor{} // a crash before the cursor moved
	indexAll(t, x, s, []string{sess.Root})
	if got := ix.count(sess.Root, "main"); got != want {
		t.Fatalf("re-indexing from cursor 0 left %d rows, want %d", got, want)
	}
	// The result's tool is its call's, resolved across the two uploads it arrived in.
	for _, u := range ix.rows {
		if u.Class == ToolResult && u.Tool != "Bash" {
			t.Errorf("the tool result is indexed under tool %q, want its call's Bash", u.Tool)
		}
		if u.Class == Thinking || strings.Contains(u.Text, "hidden musing") {
			t.Errorf("thinking text reached the index: %+v", u)
		}
	}
	got := ix.sessions[sess.Root]
	if got.Cwd != "/work/alpha" || got.FirstPrompt != "first synthetic prompt" ||
		!got.FirstAt.Equal(time.Date(2000, 1, 2, 3, 0, 0, 0, time.UTC)) || !got.LastAt.Equal(time.Date(2000, 1, 2, 3, 0, 4, 0, time.UTC)) {
		t.Errorf("the session row is %+v", got)
	}
}

// searchAnswer asks the search route through [Store.AnswerLog].
func searchAnswer(t *testing.T, s *Store, q url.Values) (int, string) {
	t.Helper()
	code, body, err := s.AnswerLog(context.Background(), idxViewer, transcriptwire.RouteLogSearch, q)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(body)
}

func listAnswer(t *testing.T, s *Store, q url.Values) (int, string) {
	t.Helper()
	code, body, err := s.AnswerLog(context.Background(), idxViewer, transcriptwire.RouteLogList, q)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(body)
}

func recordsAnswer(t *testing.T, s *Store, session string) (int, string) {
	t.Helper()
	code, body, err := s.Answer(idxViewer, RouteRecords, url.Values{ParamSession: {session}, ParamView: {ViewRaw}})
	if err != nil {
		t.Fatal(err)
	}
	return code, string(body)
}

// deletionWorld is two indexed sessions of the owner: the one a test deletes, and a control that stays.
func deletionWorld(t *testing.T, now func() time.Time) (*archive.Archive, *memIndex, *Store) {
	t.Helper()
	ix := newMemIndex()
	x := NewIndexer(ix, 0, nil)
	a, err := archive.Open(archive.Config{Dir: t.TempDir(), Retention: transcripttest.Retention, Quota: 1 << 30,
		Recheck: transcripttestRecheck(t), Now: now, Derived: x})
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"s-idx-gone", "s-idx-kept"} {
		transcripttest.Append(t, a, transcripttest.Session{Root: root, Owner: idxOwner}, "main", []string{
			`{"type":"user","timestamp":"2000-01-02T03:00:00Z","message":{"role":"user","content":"the zircon ledger"}}`})
	}
	s := NewStore(a, t.TempDir()).WithPolicy(Policy{SingleUser: true}).WithIndex(ix)
	indexAll(t, x, s, []string{"s-idx-gone", "s-idx-kept"})
	for _, root := range []string{"s-idx-gone", "s-idx-kept"} {
		if ix.count(root, "") != 1 {
			t.Fatalf("INSTRUMENT CONTROL: %s is indexed as %d rows, want 1", root, ix.count(root, ""))
		}
		if code, body := searchAnswer(t, s, url.Values{"q": {"zircon"}, "session": {root}}); code != 200 || !strings.Contains(body, root) {
			t.Fatalf("INSTRUMENT CONTROL: before the deletion a search of %s answers %d %s", root, code, body)
		}
	}
	return a, ix, s
}

// requireGone is criterion (b)'s observable for one root: no row in the index, and every tool's
// answer for it is the ONE miss — search and list naming it, and the records route `log read` asks —
// while the control session still answers.
func requireGone(t *testing.T, ix *memIndex, s *Store, root string) {
	t.Helper()
	if n := ix.count(root, ""); n != 0 || len(ix.cursors[root]) != 0 {
		t.Errorf("the index still holds %d row(s) and cursors %v for the deleted %s", n, ix.cursors[root], root)
	}
	if _, held := ix.sessions[root]; held {
		t.Errorf("the index still holds the session row of the deleted %s", root)
	}
	for name, ask := range map[string]func() (int, string){
		"search --session": func() (int, string) { return searchAnswer(t, s, url.Values{"q": {"zircon"}, "session": {root}}) },
		"list --session":   func() (int, string) { return listAnswer(t, s, url.Values{"session": {root}}) },
		"read":             func() (int, string) { return recordsAnswer(t, s, root) },
		"absent control":   func() (int, string) { return recordsAnswer(t, s, "s-idx-never") },
	} {
		if code, body := ask(); code != http.StatusNotFound || body != UnseenBody {
			t.Errorf("%s of the deleted %s answers %d %q, want 404 %q", name, root, code, body, UnseenBody)
		}
	}
	if _, body := searchAnswer(t, s, url.Values{"q": {"zircon"}}); strings.Contains(body, root) || !strings.Contains(body, "s-idx-kept") {
		t.Errorf("an unfiltered search answers %s — want the kept session and not the deleted one", body)
	}
}

// TestADeletedSessionLeavesTheIndexInTheSameCascade — exit criterion (b), for each of the three ways
// a session is deleted: the owner's delete, a capture agent's withdrawal, and the retention sweep.
// Each ends in `archive.deleteLocked`, whose [archive.Derived] call removes the rows. RED with that
// call removed from the cascade (measured: every subtest's "still holds" line), GREEN with it.
func TestADeletedSessionLeavesTheIndexInTheSameCascade(t *testing.T) {
	owner := Viewer{Principal: control.Principal{Kind: control.KindUser, ID: "usr_idxowner"}}
	t.Run("owner-delete", func(t *testing.T) {
		_, ix, s := deletionWorld(t, func() time.Time { return transcripttest.Clock })
		if ok, err := s.Delete(owner, "s-idx-gone"); !ok || err != nil {
			t.Fatalf("the owner's delete: %v %v", ok, err)
		}
		requireGone(t, ix, s, "s-idx-gone")
	})
	t.Run("withdrawn", func(t *testing.T) {
		a, ix, s := deletionWorld(t, func() time.Time { return transcripttest.Clock })
		if ok, err := a.Withdraw(archive.Uploader{Owner: idxOwner, Host: transcripttest.Host}, "s-idx-gone"); !ok || err != nil {
			t.Fatalf("the withdrawal: %v %v", ok, err)
		}
		requireGone(t, ix, s, "s-idx-gone")
	})
	t.Run("retention", func(t *testing.T) {
		clock := transcripttest.Clock
		a, ix, s := deletionWorld(t, func() time.Time { return clock })
		// Keep the control: a later upload moves its retention clock.
		clock = clock.Add(transcripttest.Retention)
		transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-kept", Owner: idxOwner}, "main",
			[]string{`{"type":"user","message":{"role":"user","content":"still here"}}`})
		clock = clock.Add(time.Hour)
		swept, err := a.Sweep()
		if err != nil || len(swept) != 1 || swept[0] != "s-idx-gone" {
			t.Fatalf("the sweep deleted %v (%v), want exactly s-idx-gone", swept, err)
		}
		requireGone(t, ix, s, "s-idx-gone")
	})
}

// TestARowThatOutlivedItsSessionIsNeverServed — the RE-CHECK alone: rows for a root the archive does
// not hold (a crash between journal and delete, an older build with no cascade hook) are in the index,
// and no search or list serves them. RED with [visibility.sees] answering true without asking
// [Store.View] (measured).
func TestARowThatOutlivedItsSessionIsNeverServed(t *testing.T) {
	a := transcripttest.Open(t)
	ix, x, s := newIdx(t, a)
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-live", Owner: idxOwner}, "main",
		[]string{`{"type":"user","timestamp":"2000-01-02T03:00:00Z","message":{"role":"user","content":"the zircon ledger"}}`})
	indexAll(t, x, s, []string{"s-idx-live"})
	ix.put(IndexSession{Root: "s-idx-ghost", Owner: idxOwner, LastAt: transcripttest.Clock.Add(time.Hour)}, "main",
		IndexUnit{Key: "1", Seq: 1, Class: HumanText, Text: "the zircon ledger zircon zircon"})
	_, body := searchAnswer(t, s, url.Values{"q": {"zircon"}})
	if strings.Contains(body, "s-idx-ghost") || !strings.Contains(body, "s-idx-live") {
		t.Errorf("search served %s — want the live session only", body)
	}
	if _, body := listAnswer(t, s, url.Values{}); strings.Contains(body, "s-idx-ghost") || !strings.Contains(body, "s-idx-live") {
		t.Errorf("list served %s — want the live session only", body)
	}
	// And the orphan sweep removes it.
	x.Backfill(context.Background(), s)
	if _, held := ix.sessions["s-idx-ghost"]; held {
		t.Error("the backfill's orphan sweep left the ghost's rows")
	}
}

// TestASessionDeletedWhileItIsBeingIndexedWritesNothing — the race [archive.Archive.Hold] closes: the
// indexer has read the meta and the stream, the cascade runs, and only THEN would the batch be
// written. Under the root's lock it sees no session and writes nothing. RED with the batch applied
// outside `Hold` (measured: the deleted session's row is written after its Forget).
func TestASessionDeletedWhileItIsBeingIndexedWritesNothing(t *testing.T) {
	ix := newMemIndex()
	x := NewIndexer(ix, 0, nil)
	a, err := archive.Open(archive.Config{Dir: t.TempDir(), Retention: transcripttest.Retention, Quota: 1 << 30,
		Recheck: transcripttestRecheck(t), Now: func() time.Time { return transcripttest.Clock }, Derived: x})
	if err != nil {
		t.Fatal(err)
	}
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-race", Owner: idxOwner}, "main",
		[]string{`{"type":"user","message":{"role":"user","content":"the zircon ledger"}}`})
	s := NewStore(a, t.TempDir()).WithPolicy(Policy{SingleUser: true}).WithIndex(ix)
	x.beforeWrite = func(root string) {
		x.beforeWrite = nil
		if ok, err := a.Withdraw(archive.Uploader{Owner: idxOwner, Host: transcripttest.Host}, root); !ok || err != nil {
			t.Errorf("the withdrawal mid-index: %v %v", ok, err)
		}
	}
	if err := x.IndexRoot(context.Background(), s, "s-idx-race"); err != nil {
		t.Fatal(err)
	}
	if x.beforeWrite != nil {
		t.Fatal("INSTRUMENT CONTROL: the indexer never reached a write, so the window was never exercised")
	}
	if n := ix.count("s-idx-race", ""); n != 0 || ix.applies != 0 {
		t.Fatalf("a session deleted mid-index left %d row(s) after %d write(s)", n, ix.applies)
	}
}

// TestTheSearchRoutesExistOnlyOnASingleUserStoreWithAnIndex — the gate, on the store: a multi-user
// store, a store with no index and a nil store answer the one miss and report [Store.LogEnabled]
// false; the single-user store with an index answers.
func TestTheSearchRoutesExistOnlyOnASingleUserStoreWithAnIndex(t *testing.T) {
	a := transcripttest.Open(t)
	ix := newMemIndex()
	base := NewStore(a, t.TempDir())
	var nilStore *Store
	for name, tc := range map[string]struct {
		s    *Store
		want bool
	}{
		"single-user with an index": {base.WithPolicy(Policy{SingleUser: true}).WithIndex(ix), true},
		"multi-user with an index":  {base.WithIndex(ix), false},
		"single-user, no index":     {base.WithPolicy(Policy{SingleUser: true}), false},
		"nil":                       {nilStore, false},
	} {
		if got := tc.s.LogEnabled(); got != tc.want {
			t.Errorf("%s: LogEnabled = %v, want %v", name, got, tc.want)
		}
		code, body, _ := tc.s.AnswerLog(context.Background(), idxViewer, transcriptwire.RouteLogList, url.Values{})
		if served := code == http.StatusOK; served != tc.want || (!served && body2(body) != UnseenBody) {
			t.Errorf("%s: list answers %d %q", name, code, body)
		}
	}
}

func body2(b []byte) string { return string(b) }

// transcripttestRecheck is the pod's refusing re-check as `transcripttest` wires it, for a test that
// opens its own archive (to wire [archive.Config.Derived]).
func transcripttestRecheck(t *testing.T) *redact.Redactor {
	t.Helper()
	red, err := redact.New(redact.SelfTestKey(41), nil)
	if err != nil {
		t.Fatal(err)
	}
	return red
}

func errorsAs(err error, target any) bool { return errors.As(err, target) }

func utf8Valid(s string) bool { return utf8.ValidString(s) }

// TestTheSearchParametersAreBounded — every bound a request can push on is refused at 400 naming the
// parameter, decided before any session is asked about; the edges are admitted.
func TestTheSearchParametersAreBounded(t *testing.T) {
	long := strings.Repeat("x", MaxQueryBytes+1)
	for name, tc := range map[string]struct {
		route string
		q     url.Values
		param string // "" = admitted
	}{
		"no query":             {"search", url.Values{}, "q"},
		"a blank query":        {"search", url.Values{"q": {"  "}}, "q"},
		"a query too long":     {"search", url.Values{"q": {long}}, "q"},
		"a query at the bound": {"search", url.Values{"q": {long[1:]}}, ""},
		"limit 0":              {"search", url.Values{"q": {"a"}, "limit": {"0"}}, "limit"},
		"limit past the cap":   {"search", url.Values{"q": {"a"}, "limit": {"51"}}, "limit"},
		"limit at the cap":     {"search", url.Values{"q": {"a"}, "limit": {"50"}}, ""},
		"list limit past":      {"list", url.Values{"limit": {"201"}}, "limit"},
		"list limit at":        {"list", url.Values{"limit": {"200"}}, ""},
		"a bad since":          {"list", url.Values{"since": {"yesterday"}}, "since"},
		"until before since":   {"list", url.Values{"since": {"2000-01-03"}, "until": {"2000-01-01"}}, "until"},
		"until the same day":   {"list", url.Values{"since": {"2000-01-03"}, "until": {"2000-01-03"}}, ""},
		"until not after":      {"list", url.Values{"since": {"2000-01-03T00:00:00Z"}, "until": {"2000-01-03T00:00:00Z"}}, "until"},
		"a cwd too long":       {"list", url.Values{"cwd": {strings.Repeat("/", MaxCwdBytes+1)}}, "cwd"},
		"cwd_under, relative":  {"list", url.Values{"cwd_under": {"/w/a", "w/b"}}, "cwd_under"},
		"cwd_under, empty":     {"list", url.Values{"cwd_under": {""}}, "cwd_under"},
		"cwd_under too long":   {"list", url.Values{"cwd_under": {"/" + strings.Repeat("x", MaxCwdBytes)}}, "cwd_under"},
		"cwd_under too many":   {"list", url.Values{"cwd_under": slices.Repeat([]string{"/w"}, transcriptwire.MaxCwdUnder+1)}, "cwd_under"},
		"cwd_under at the cap": {"search", url.Values{"q": {"a"}, "cwd_under": slices.Repeat([]string{"/w"}, transcriptwire.MaxCwdUnder)}, ""},
	} {
		_, err := ParseLogQuery(tc.route, tc.q)
		var qe *QueryError
		switch {
		case tc.param == "" && err != nil:
			t.Errorf("%s: refused (%v), want admitted", name, err)
		case tc.param != "" && (err == nil || !errorsAs(err, &qe) || qe.Param != tc.param):
			t.Errorf("%s: %v, want a refusal naming %q", name, err, tc.param)
		}
	}
	// A date `until` is the END of that day.
	lq, err := ParseLogQuery("list", url.Values{"until": {"2000-01-02"}})
	if err != nil || !lq.Until.Equal(time.Date(2000, 1, 3, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("until 2000-01-02 reads as %v (%v), want the next midnight", lq.Until, err)
	}
}

// TestASearchAnswerIsBounded — the answer's own bounds: at most `limit` hits with `more` set past it,
// each snippet at most [SnippetBytes] on a character boundary.
func TestASearchAnswerIsBounded(t *testing.T) {
	a := transcripttest.Open(t)
	ix, x, s := newIdx(t, a)
	var recs []string
	long := strings.Repeat("zircon é ", 200)
	for i := 0; i < 30; i++ {
		recs = append(recs, `{"type":"user","timestamp":"2000-01-02T03:00:00Z","message":{"role":"user","content":"`+long+`"}}`)
	}
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-bound", Owner: idxOwner}, "main", recs)
	indexAll(t, x, s, []string{"s-idx-bound"})
	if ix.count("s-idx-bound", "") != 30 {
		t.Fatalf("INSTRUMENT CONTROL: %d rows, want 30", ix.count("s-idx-bound", ""))
	}
	for limit, wantMore := range map[int]bool{5: true, 30: false, 50: false} {
		got, err := s.Search(context.Background(), idxViewer, LogQuery{Query: "zircon", Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Hits) != min(limit, 30) || got.More != wantMore {
			t.Errorf("limit %d: %d hits, more=%v; want %d, more=%v", limit, len(got.Hits), got.More, min(limit, 30), wantMore)
		}
		for _, h := range got.Hits {
			if len(h.Snippet) > SnippetBytes || !utf8Valid(h.Snippet) || h.TextBytes != len(long) {
				t.Errorf("a snippet of %d bytes (valid UTF-8: %v), text_bytes %d", len(h.Snippet), utf8Valid(h.Snippet), h.TextBytes)
			}
		}
	}
}

// perRecordWorld is two sessions of the owner. `s-idx-ab` was LAUNCHED in `/w/a` and then worked in
// `/w/b-client` — one record there names no cwd (it inherits `/w/b-client`) — and ends with a record in
// `/w/a-other`, a sibling whose NAME starts like `/w/a`. `s-idx-b2` only ever ran in `/w/b-client`.
func perRecordWorld(t *testing.T) (*memIndex, *Indexer, *Store, []string) {
	t.Helper()
	a := transcripttest.Open(t)
	ix, x, s := newIdx(t, a)
	user := func(ts, cwd, text string) string {
		c := ""
		if cwd != "" {
			c = `"cwd":"` + cwd + `",`
		}
		return `{"type":"user","timestamp":"2000-01-02T03:0` + ts + `:00Z",` + c + `"message":{"role":"user","content":"` + text + `"}}`
	}
	said := func(ts, cwd, text string) string {
		c := ""
		if cwd != "" {
			c = `"cwd":"` + cwd + `",`
		}
		return `{"type":"assistant","timestamp":"2000-01-02T03:0` + ts + `:00Z",` + c +
			`"message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}`
	}
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-ab", Owner: idxOwner}, "main", []string{
		user("0", "/w/a", "zircon alpha prompt"),
		said("1", "/w/a", "zircon alpha answer"),
		user("2", "/w/b-client", "zircon bravo prompt"),
		said("3", "", "zircon bravo answer"),
		said("4", "/w/a-other", "zircon sibling answer"),
	})
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-b2", Owner: idxOwner}, "main", []string{
		user("5", "/w/b-client", "zircon second prompt"),
	})
	roots := []string{"s-idx-ab", "s-idx-b2"}
	indexAll(t, x, s, roots)
	return ix, x, s, roots
}

// hitsOf is a search answer's hits as `<session>#<seq>@<cwd>`, sorted; rowsOf a list answer's rows as
// `<session>@<cwd>|<first prompt>|<first>..<last>`, in answer order.
func hitsOf(t *testing.T, body string) []string {
	t.Helper()
	var b transcriptwire.LogSearchBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	var out []string
	for _, h := range b.Hits {
		out = append(out, h.Session+"#"+strconv.FormatInt(h.Seq, 10)+"@"+h.Cwd)
	}
	slices.Sort(out)
	return out
}

func rowsOf(t *testing.T, body string) []string {
	t.Helper()
	var b transcriptwire.LogListBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	var out []string
	for _, r := range b.Sessions {
		out = append(out, r.Session+"@"+r.Cwd+"|"+r.FirstPrompt+"|"+r.FirstAt+".."+r.LastAt)
	}
	return out
}

// TestTheRepoScopeIsPerRecord — operator decision on cairn#329: `cwd_under` and `cwd` keep RECORDS. A
// session launched in repo A that then worked in client repo B answers A's search with A's records only
// and B's with B's only — the record that names no cwd going with the one before it — and a sibling whose
// name starts like A's is not A. A filtered list names every session with ANY record in scope, showing
// an IN-SCOPE directory, ITS first prompt and the span there — never the session's first cwd or prompt.
// RED at 5f9e69c: the filter tested the session's FIRST cwd, so A's search answered B's records and B's
// search missed `s-idx-ab` entirely.
func TestTheRepoScopeIsPerRecord(t *testing.T) {
	_, _, s, _ := perRecordWorld(t)
	for name, tc := range map[string]struct {
		q    url.Values
		want []string
	}{
		"repo A": {url.Values{"q": {"zircon"}, "cwd_under": {"/w/a"}}, []string{"s-idx-ab#1@/w/a", "s-idx-ab#2@/w/a"}},
		"client repo B": {url.Values{"q": {"zircon"}, "cwd_under": {"/w/b-client"}},
			[]string{"s-idx-ab#3@/w/b-client", "s-idx-ab#4@/w/b-client", "s-idx-b2#1@/w/b-client"}},
		"A and its sibling worktree": {url.Values{"q": {"zircon"}, "cwd_under": {"/w/a", "/w/a-other"}},
			[]string{"s-idx-ab#1@/w/a", "s-idx-ab#2@/w/a", "s-idx-ab#5@/w/a-other"}},
		"--cwd, a per-record string prefix": {url.Values{"q": {"zircon"}, "cwd": {"/w/a"}},
			[]string{"s-idx-ab#1@/w/a", "s-idx-ab#2@/w/a", "s-idx-ab#5@/w/a-other"}},
		"no filter": {url.Values{"q": {"zircon"}}, []string{"s-idx-ab#1@/w/a", "s-idx-ab#2@/w/a", "s-idx-ab#3@/w/b-client",
			"s-idx-ab#4@/w/b-client", "s-idx-ab#5@/w/a-other", "s-idx-b2#1@/w/b-client"}},
	} {
		if code, body := searchAnswer(t, s, tc.q); code != 200 || !slices.Equal(hitsOf(t, body), tc.want) {
			t.Errorf("search, %s: %d %v\nwant %v", name, code, hitsOf(t, body), tc.want)
		}
	}
	const t0 = "2000-01-02T03:0"
	for name, tc := range map[string]struct {
		q    url.Values
		want []string
	}{
		"repo A": {url.Values{"cwd_under": {"/w/a"}}, []string{"s-idx-ab@/w/a|zircon alpha prompt|" + t0 + "0:00Z.." + t0 + "1:00Z"}},
		"client repo B": {url.Values{"cwd_under": {"/w/b-client"}}, []string{
			"s-idx-b2@/w/b-client|zircon second prompt|" + t0 + "5:00Z.." + t0 + "5:00Z",
			"s-idx-ab@/w/b-client|zircon bravo prompt|" + t0 + "2:00Z.." + t0 + "3:00Z"}},
		// Two passing directories: the earliest-first one answers, the span covers both.
		"A and its sibling worktree": {url.Values{"cwd_under": {"/w/a-other", "/w/a"}},
			[]string{"s-idx-ab@/w/a|zircon alpha prompt|" + t0 + "0:00Z.." + t0 + "4:00Z"}},
		"nowhere": {url.Values{"cwd_under": {"/w/c"}}, nil},
		// Unfiltered: the session rows themselves, as before.
		"no filter": {url.Values{}, []string{"s-idx-b2@/w/b-client|zircon second prompt|" + t0 + "5:00Z.." + t0 + "5:00Z",
			"s-idx-ab@/w/a|zircon alpha prompt|" + t0 + "0:00Z.." + t0 + "4:00Z"}},
	} {
		if code, body := listAnswer(t, s, tc.q); code != 200 || !slices.Equal(rowsOf(t, body), tc.want) {
			t.Errorf("list, %s: %d %v\nwant %v", name, code, rowsOf(t, body), tc.want)
		}
	}
}

// TestMigrationFiveReindexesInPlace — the backfill path of `internal/pgstore` migration 5, on the
// indexer: rows written before it carry no directory and no per-directory rows, and every cursor is
// zeroed. Before the re-read the scoped search keeps NOTHING (fail closed) while the unscoped one still
// answers; the indexer's ordinary pass then re-reads every stream and replaces the rows BY KEY — the
// same row count, now each with its record's directory. (The Postgres tier measures the SQL half.)
func TestMigrationFiveReindexesInPlace(t *testing.T) {
	ix, x, s, roots := perRecordWorld(t)
	before := len(ix.rows)
	ix.mu.Lock()
	for k, u := range ix.rows {
		u.Cwd = ""
		ix.rows[k] = u
	}
	ix.cwds = map[string]map[string]IndexCwd{}
	for _, streams := range ix.cursors {
		for st := range streams {
			streams[st] = Cursor{}
		}
	}
	ix.mu.Unlock()
	scoped := url.Values{"q": {"zircon"}, "cwd_under": {"/w/a"}}
	if _, body := searchAnswer(t, s, scoped); len(hitsOf(t, body)) != 0 {
		t.Fatalf("before the re-read a scoped search answers %v, want nothing (fail closed)", hitsOf(t, body))
	}
	if _, body := searchAnswer(t, s, url.Values{"q": {"zircon"}}); len(hitsOf(t, body)) != 6 {
		t.Fatalf("CONTROL: before the re-read an unscoped search answers %v, want all 6", hitsOf(t, body))
	}
	indexAll(t, x, s, roots)
	if len(ix.rows) != before {
		t.Errorf("the re-read left %d rows, want the %d it replaced", len(ix.rows), before)
	}
	if _, body := searchAnswer(t, s, scoped); !slices.Equal(hitsOf(t, body), []string{"s-idx-ab#1@/w/a", "s-idx-ab#2@/w/a"}) {
		t.Errorf("after the re-read the scoped search answers %v", hitsOf(t, body))
	}
	if _, body := listAnswer(t, s, url.Values{"cwd_under": {"/w/b-client"}}); len(rowsOf(t, body)) != 2 {
		t.Errorf("after the re-read the scoped list answers %v, want both sessions", rowsOf(t, body))
	}
}

// TestTheRecordCwdCarriesAcrossPassesAndTheFirstPromptStays — a record naming no cwd takes the one an
// earlier record of its stream named EVEN WHEN THAT RECORD WAS INDEXED IN AN EARLIER PASS (the cursor
// skips it, the directory does not reset); and a directory's list row keeps the FIRST human prompt
// recorded there, not a later one of the same pass or of a later pass.
func TestTheRecordCwdCarriesAcrossPassesAndTheFirstPromptStays(t *testing.T) {
	a := transcripttest.Open(t)
	_, x, s := newIdx(t, a)
	sess := transcripttest.Session{Root: "s-idx-late", Owner: idxOwner}
	transcripttest.Append(t, a, sess, "main", []string{
		`{"type":"user","timestamp":"2000-01-02T03:00:00Z","cwd":"/w/b-client","message":{"role":"user","content":"zircon first prompt"}}`,
		`{"type":"user","timestamp":"2000-01-02T03:01:00Z","cwd":"/w/b-client","message":{"role":"user","content":"zircon second prompt"}}`,
	})
	indexAll(t, x, s, []string{sess.Root})
	transcripttest.Append(t, a, sess, "main", []string{
		`{"type":"user","timestamp":"2000-01-02T03:02:00Z","message":{"role":"user","content":"zircon late prompt"}}`,
	})
	indexAll(t, x, s, []string{sess.Root})
	if _, body := searchAnswer(t, s, url.Values{"q": {"zircon"}, "cwd_under": {"/w/b-client"}}); !slices.Equal(hitsOf(t, body),
		[]string{"s-idx-late#1@/w/b-client", "s-idx-late#2@/w/b-client", "s-idx-late#3@/w/b-client"}) {
		t.Errorf("the later pass's cwd-less record is not in its stream's directory: %v", hitsOf(t, body))
	}
	if _, body := listAnswer(t, s, url.Values{"cwd_under": {"/w/b-client"}}); !slices.Equal(rowsOf(t, body),
		[]string{"s-idx-late@/w/b-client|zircon first prompt|2000-01-02T03:00:00Z..2000-01-02T03:02:00Z"}) {
		t.Errorf("the directory's row is %v, want its FIRST prompt and the span over both passes", rowsOf(t, body))
	}
}

// TestAPassResumesTheCarriedCwdFromItsCursor — round 1 🟡1: the cwd in force at the cursor is stored
// WITH it, so the next pass decodes ONLY the records after the cursor and takes their carried
// directory from the cursor, not from re-reading the stream. The stored directory is overwritten here
// to one no record names: a pass that re-read the stream would answer the record's own directory.
func TestAPassResumesTheCarriedCwdFromItsCursor(t *testing.T) {
	a := transcripttest.Open(t)
	ix, x, s := newIdx(t, a)
	sess := transcripttest.Session{Root: "s-idx-resume", Owner: idxOwner}
	transcripttest.Append(t, a, sess, "main", []string{
		`{"type":"user","timestamp":"2000-01-02T03:00:00Z","cwd":"/w/b-client","message":{"role":"user","content":"zircon first"}}`,
	})
	indexAll(t, x, s, []string{sess.Root})
	ix.mu.Lock()
	if c := ix.cursors[sess.Root]["main"]; c != (Cursor{Through: 1, Cwd: "/w/b-client"}) {
		ix.mu.Unlock()
		t.Fatalf("after the first pass the cursor is %+v, want through 1 in /w/b-client", c)
	}
	ix.cursors[sess.Root]["main"] = Cursor{Through: 1, Cwd: "/w/from-the-cursor"}
	ix.mu.Unlock()
	transcripttest.Append(t, a, sess, "main", []string{
		`{"type":"user","timestamp":"2000-01-02T03:01:00Z","message":{"role":"user","content":"zircon later"}}`,
	})
	var decoded []int64
	x.onDecode = func(seq int64) { decoded = append(decoded, seq) }
	indexAll(t, x, s, []string{sess.Root})
	x.onDecode = nil
	if !slices.Equal(decoded, []int64{2}) {
		t.Errorf("the second pass decoded records %v, want only the one after its cursor (2)", decoded)
	}
	if _, body := searchAnswer(t, s, url.Values{"q": {"zircon"}, "session": {sess.Root}}); !slices.Equal(hitsOf(t, body),
		[]string{"s-idx-resume#1@/w/b-client", "s-idx-resume#2@/w/from-the-cursor"}) {
		t.Errorf("the later record's directory is not the cursor's: %v", hitsOf(t, body))
	}
}

// TestAnOpencodeUnitIsScopedByItsSessionsDirectory — round 1 🟡2: an opencode unit carries its
// session's `directory` (opencode records name no cwd of their own), so the repo scope keeps it in that
// directory and nowhere else, and a filtered list names the session there.
func TestAnOpencodeUnitIsScopedByItsSessionsDirectory(t *testing.T) {
	a := transcripttest.Open(t)
	_, x, s := newIdx(t, a)
	oc := transcripttest.Session{Root: "ses_idxoc01", Owner: idxOwner, Runtime: "opencode"}
	transcripttest.Append(t, a, oc, "main", []string{
		`{"id":"ses_idxoc01","directory":"/w/oc-repo"}`,
		`{"id":"msg_u1","role":"user","time":{"created":946782000000}}`,
		`{"id":"prt_1","messageID":"msg_u1","type":"text","text":"zircon in opencode"}`,
	}, "info@01", "msg:msg_u1@01", "prt:prt_1@01")
	cc := transcripttest.Session{Root: "s-idx-cc", Owner: idxOwner}
	transcripttest.Append(t, a, cc, "main", []string{
		`{"type":"user","timestamp":"2000-01-02T03:00:00Z","cwd":"/w/a","message":{"role":"user","content":"zircon in claude"}}`,
	})
	indexAll(t, x, s, []string{oc.Root, cc.Root})
	for dir, want := range map[string][]string{
		"/w/oc-repo": {"ses_idxoc01#3@/w/oc-repo"},
		"/w/a":       {"s-idx-cc#1@/w/a"},
	} {
		if _, body := searchAnswer(t, s, url.Values{"q": {"zircon"}, "cwd_under": {dir}}); !slices.Equal(hitsOf(t, body), want) {
			t.Errorf("search under %s: %v, want %v", dir, hitsOf(t, body), want)
		}
	}
	if _, body := listAnswer(t, s, url.Values{"cwd_under": {"/w/oc-repo"}}); len(rowsOf(t, body)) != 1 ||
		!strings.HasPrefix(rowsOf(t, body)[0], "ses_idxoc01@/w/oc-repo|zircon in opencode|") {
		t.Errorf("list under /w/oc-repo: %v, want the opencode session there with its prompt", rowsOf(t, body))
	}
}

// TestAnExcerptIsBoundedAndNULFree — what one unit puts in the index: at most [ExcerptBytes], cut on
// a character boundary, with every NUL replaced (Postgres `text` refuses one), and its whole size.
func TestAnExcerptIsBoundedAndNULFree(t *testing.T) {
	// One ASCII byte first, so the cut at ExcerptBytes falls INSIDE a two-byte character (a fixture of
	// only two-byte characters lands on a boundary and cannot see a cut that ignores them).
	s := "a" + strings.Repeat("é", ExcerptBytes) + "\x00tail"
	got, whole := excerpt(s, ExcerptBytes)
	if len(got) > ExcerptBytes || !utf8Valid(got) || whole != len(s) {
		t.Errorf("excerpt is %d bytes (valid %v), whole %d", len(got), utf8Valid(got), whole)
	}
	if got, _ := excerpt("a\x00b", 10); got != "a b" {
		t.Errorf("a NUL survives: %q", got)
	}
}

// TestTheIndexerQueuesOnlyWhileRunning — an indexer wired for the cascade alone (a multi-user
// instance with a database never runs it) queues nothing, so no queue grows that nobody drains.
func TestTheIndexerQueuesOnlyWhileRunning(t *testing.T) {
	x := NewIndexer(newMemIndex(), 0, nil)
	x.Committed("s-idx-q")
	if len(x.pending) != 0 {
		t.Fatalf("an indexer that is not running queued %v", x.pending)
	}
	x.running.Store(true)
	x.Committed("s-idx-q")
	if !x.pending["s-idx-q"] {
		t.Fatal("POSITIVE CONTROL: a running indexer did not queue the root")
	}
}

// TestTheRateLimitPacesTheBackfill — every batch waits `units / rate` seconds, so a backfill over a
// whole archive is paced; a rate of 0 does not wait.
func TestTheRateLimitPacesTheBackfill(t *testing.T) {
	a := transcripttest.Open(t)
	var recs []string
	for i := 0; i < 10; i++ {
		recs = append(recs, `{"type":"user","message":{"role":"user","content":"synthetic"}}`)
	}
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-rate", Owner: idxOwner}, "main", recs)
	ix := newMemIndex()
	x := NewIndexer(ix, 5, nil)
	var waited time.Duration
	x.sleep = func(d time.Duration) { waited += d }
	s := NewStore(a, t.TempDir()).WithPolicy(Policy{SingleUser: true}).WithIndex(ix)
	x.Backfill(context.Background(), s)
	if waited != 2*time.Second || ix.count("s-idx-rate", "") != 10 {
		t.Fatalf("10 units at 5/s waited %v and indexed %d, want 2s and 10", waited, ix.count("s-idx-rate", ""))
	}
}

// TestAFailedPassIsRetriedWithoutANewUpload — a transient database error on the backfill's write:
// the root is retried on the backoff and indexed, with NO new upload and no restart, and the failure
// is logged once for its one backoff step. RED before: a failed pass was dropped until the root's
// next upload, so a finished session stayed unsearchable.
func TestAFailedPassIsRetriedWithoutANewUpload(t *testing.T) {
	a := transcripttest.Open(t)
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-idx-retry", Owner: idxOwner}, "main",
		[]string{`{"type":"user","message":{"role":"user","content":"the zircon ledger"}}`})
	ix := newMemIndex()
	ix.failApplies = 1
	var mu sync.Mutex
	var failures int
	x := NewIndexer(ix, 0, func(line string) {
		if strings.Contains(line, "indexing a session failed") {
			mu.Lock()
			failures++
			mu.Unlock()
		}
	})
	x.retryFirst = 20 * time.Millisecond
	s := NewStore(a, t.TempDir()).WithPolicy(Policy{SingleUser: true}).WithIndex(ix)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go x.Run(ctx, s)
	deadline := time.Now().Add(5 * time.Second)
	for ix.count("s-idx-retry", "") == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ix.count("s-idx-retry", "") != 1 {
		t.Fatal("a pass that failed once was never retried: the session stays unindexed until its next upload")
	}
	x.mu.Lock()
	left := len(x.retries)
	x.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if failures != 1 || left != 0 {
		t.Errorf("%d failure line(s) and %d retry(ies) still scheduled, want 1 and 0", failures, left)
	}
}

// TestAQueryTheIndexRefusesIsA400NamingWhy — the index's two refusals of a QUERY (nothing to look for;
// too broad to finish in time) are the caller's to fix: a 400 naming `q` and why, never a 500 and never
// the session miss. RED with either mapping removed from `AnswerLog` (measured: 500).
func TestAQueryTheIndexRefusesIsA400NamingWhy(t *testing.T) {
	a := transcripttest.Open(t)
	_, _, s := newIdx(t, a)
	for q, why := range map[string]string{"-only": "has no term the index can match", "too broad": "is too broad to search in time"} {
		code, body, _ := s.AnswerLog(context.Background(), idxViewer, transcriptwire.RouteLogSearch, url.Values{"q": {q}})
		if code != http.StatusBadRequest || !strings.Contains(string(body), `"detail":"q: `+why) {
			t.Errorf("q=%q answered %d %s, want 400 naming q: %s", q, code, body, why)
		}
	}
}
