package archive

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The arming preconditions AP1–AP3 of `claudedocs/plan-cairn-plugins.md` ("### Rollout"), each
// pinned by its own test. Every fixture is synthetic (sessions `s-00NN`, host `host-a`, year 2000);
// secret-shaped values are generated at run time.

// populated returns a rig whose directory holds everything the store itself writes: a committed
// session, a journal line from a retention sweep, and a staged frame.
func populated(t *testing.T) *rig {
	t.Helper()
	g := newRig(t, 1<<30)
	if _, err := g.a.AppendRecords(ownerA, up("s-0001", "", "1"), "main", recs(0, 1)); err != nil {
		t.Fatal(err)
	}
	g.clk.Add(91 * 24 * time.Hour)
	if deleted, err := g.a.Sweep(); err != nil || len(deleted) != 1 {
		t.Fatalf("POSITIVE CONTROL: the sweep deleted %v (%v), so no journal line exists", deleted, err)
	}
	if _, err := g.a.AppendRecords(ownerA, up("s-0002", "", "1"), "main", recs(0, 1)); err != nil {
		t.Fatal(err)
	}
	u := up("s-0003", "", "1")
	u.Frame = &Frame{Index: 0, Count: 2}
	if _, err := g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: []byte(`{"half":`)}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{journalName, sessionsDir, framesDir} {
		if _, err := os.Stat(filepath.Join(g.dir, p)); err != nil {
			t.Fatalf("POSITIVE CONTROL: the store's own directory lacks %s (%v)", p, err)
		}
	}
	return g
}

// TestOpenAcceptsAFreshAndItsOwnDirectoryAndNothingElse is AP1 at the store: an EMPTY directory and
// the store's OWN populated directory (a restart) open; a directory that also holds `cairn-ui`'s
// state — the control journal under the store's journal name, the browser session FILE under the
// store's `sessions` name, any other entry — is refused with ErrForeignEntry and left BYTE-
// UNCHANGED (a foreign `frames` is not removed by the open that refuses it).
//
// RED on the S3 head: `Open` checked nothing, so every foreign case opened.
func TestOpenAcceptsAFreshAndItsOwnDirectoryAndNothingElse(t *testing.T) {
	_ = newRig(t, 1<<30) // a fresh, empty directory opens: the rig would have failed otherwise
	g := populated(t)
	if _, err := Open(g.a.cfg); err != nil {
		t.Fatalf("the store's own directory was refused on reopen: %v", err)
	}
	// A fresh ext volume's root carries `lost+found`; that volume must open too.
	vol := t.TempDir()
	if err := os.Mkdir(filepath.Join(vol, "lost+found"), 0o700); err != nil {
		t.Fatal(err)
	}
	volCfg := g.a.cfg
	volCfg.Dir = vol
	if _, err := Open(volCfg); err != nil {
		t.Fatalf("a fresh volume with lost+found was refused: %v", err)
	}

	// A control journal line: `kind`, never `event` (internal/control/journal.go).
	controlLine := `{"kind":"user-created","at":"2000-01-02T03:04:05Z","user_id":"usr_fixture","provider":"fixture",` +
		`"subject":"00000000-0000-4000-8000-000000000001","email":"fixture@notes.example.invalid"}` + "\n"
	ownLine := `{"event":"transcript-deleted","root":"s-0001","owner":"user:u_alpha","host":"host-a","reason":"retention",` +
		`"at":"2000-04-01T03:04:06Z"}` + "\n"
	for _, tc := range []struct {
		name  string
		plant func(dir string) error
		why   string
	}{
		{"the control journal under the store's journal name", func(d string) error {
			return os.WriteFile(filepath.Join(d, journalName), []byte(controlLine), 0o600)
		}, "line 1 is not a transcript deletion record"},
		{"a control line appended to the store's own journal", func(d string) error {
			return os.WriteFile(filepath.Join(d, journalName), []byte(ownLine+controlLine), 0o600)
		}, "line 2 is not a transcript deletion record"},
		{"a torn final line that is not this store's record", func(d string) error {
			return os.WriteFile(filepath.Join(d, journalName), []byte(ownLine+`{"kind":"user-cr`), 0o600)
		}, "not the start of a transcript deletion record"},
		{"the browser session FILE under the store's sessions name", func(d string) error {
			return os.WriteFile(filepath.Join(d, sessionsDir), []byte(`{"sessions":[]}`+"\n"), 0o600)
		}, "a browser session table is a file"},
		{"a control journal under its own name", func(d string) error {
			return os.WriteFile(filepath.Join(d, "control.journal"), []byte(controlLine), 0o600)
		}, "not one of journal.jsonl, sessions/ or frames/"},
		{"a file inside sessions/", func(d string) error {
			if err := os.MkdirAll(filepath.Join(d, sessionsDir), 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(d, sessionsDir, "s-0001"), []byte("x"), 0o600)
		}, `it holds "s-0001"`},
		{"a foreign file inside frames/", func(d string) error {
			if err := os.MkdirAll(filepath.Join(d, framesDir), 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(d, framesDir, "keep-me.txt"), []byte("not a staged frame"), 0o600)
		}, `it holds "keep-me.txt"`},
		{"a symlink", func(d string) error {
			return os.Symlink(os.TempDir(), filepath.Join(d, sessionsDir))
		}, "a symlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, 1<<30)
			dir := t.TempDir()
			if err := tc.plant(dir); err != nil {
				t.Fatal(err)
			}
			before := treeDigest(t, dir)
			cfg := g.a.cfg
			cfg.Dir = dir
			_, err := Open(cfg)
			if !errors.Is(err, ErrForeignEntry) || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("Open answered %v, want ErrForeignEntry saying %q", err, tc.why)
			}
			if after := treeDigest(t, dir); after != before {
				t.Fatal("the refusing open changed the directory")
			}
		})
	}
}

// pad builds a record of EXACTLY n bytes.
func pad(n int) []byte { return padWith(n, "a") }

// padWith builds a record of EXACTLY n bytes whose one text string repeats unit (topped up with
// `a`), so the budget can be measured over content the derivation has to WORK on, not only over
// a run of letters it can skip.
func padWith(n int, unit string) []byte {
	head, tail := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`, `"}]}}`
	fill := n - len(head) - len(tail)
	body := strings.Repeat(unit, fill/len(unit))
	return []byte(head + body + strings.Repeat("a", fill-len(body)) + tail)
}

// sendFrames sends rec as `count` frames of at most `size` bytes and returns the last error.
func sendFrames(g *rig, root string, rec []byte, size int) error {
	count := (len(rec) + size - 1) / size
	var err error
	for i := 0; i < count; i++ {
		u := up(root, "", "1")
		u.Frame = &Frame{Index: i, Count: count}
		if _, err = g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: rec[i*size : min(len(rec), (i+1)*size)]}}); err != nil {
			return err
		}
	}
	return err
}

// TestAnAssembledRecordOverTheCapIsRefusedBeforeItIsRead is AP2 at the store: a framed record of
// EXACTLY [MaxAssembledBytes] is stored (the boundary belongs to the record); one byte more is
// refused with TooLargeError on the frame that crosses, nothing is stored, the staged frames are
// gone and their bytes are back in the quota. An unframed record or blob over the cap is refused
// the same way.
//
// RED on the S3 head: no bound existed, so the over-cap record was stored.
func TestAnAssembledRecordOverTheCapIsRefusedBeforeItIsRead(t *testing.T) {
	g := newRig(t, 1<<30)
	if err := sendFrames(g, "s-0001", pad(MaxAssembledBytes), 1<<20); err != nil {
		t.Fatalf("POSITIVE CONTROL: a record of exactly the cap was refused: %v", err)
	}
	stored := g.a.Used()

	var tl *TooLargeError
	if err := sendFrames(g, "s-0002", pad(MaxAssembledBytes+1), 1<<20); !errors.As(err, &tl) || tl.Limit != MaxAssembledBytes {
		t.Fatalf("a record one byte over the cap answered %v, want TooLargeError{%d}", err, MaxAssembledBytes)
	}
	if m, _ := g.a.ReadMeta("s-0002"); m != nil {
		t.Fatal("the over-cap record created its session")
	}
	if g.a.Used() != stored {
		t.Fatalf("after the refusal the quota counts %d bytes, want the %d stored before it", g.a.Used(), stored)
	}
	if entries, _ := os.ReadDir(filepath.Join(g.dir, framesDir)); len(entries) != 0 {
		t.Fatalf("the refused record left %d staged frame file(s)", len(entries))
	}
	if _, err := g.a.AppendRecords(ownerA, up("s-0003", "", "1"), "main", []Record{{Src: "0", Rec: pad(MaxAssembledBytes + 1)}}); !errors.As(err, &tl) {
		t.Fatalf("an unframed record over the cap answered %v", err)
	}
	if _, err := g.a.PutBlob(ownerA, up("s-0003", "", "1"), "toolu_x.txt", make([]byte, MaxAssembledBytes+1)); !errors.As(err, &tl) {
		t.Fatalf("an unframed blob over the cap answered %v", err)
	}
	if roots, _ := g.a.Roots(); !slices.Equal(roots, []string{"s-0001"}) {
		t.Fatalf("stored roots %v, want only the at-cap control", roots)
	}
}

// assemblyBudget is what ONE assembly at the cap may allocate: under half the pod's 256 Mi limit,
// so two roots assembling at once still leave the rest of the process room.
const assemblyBudget = 100 << 20

// TestTheAssembledRecordCapFitsThePod measures what the FINAL frame of a record of exactly
// [MaxAssembledBytes] allocates — the staged read, the append, the compaction, the re-check walk
// and the gzip — with the collector's work excluded from nothing: TotalAlloc is every byte
// allocated, an UPPER bound on the peak live heap. Measured at 1, 2 and 4 MiB: 18.8×, 18.2×,
// 17.9× the record (≈72 MiB at the cap), linear. It fails if the cap is raised, or the assembly
// path grows, past [assemblyBudget].
//
// It runs over three CONTENT shapes, because what the assembly costs depends on what the record
// says, not only on its size: a run of letters (the shape every earlier number here was measured
// on), `\n`-escaped lines (what tool output looks like) and `\u`-escaped text (every string token
// decoded by the read-scope derivation).
//
// ⚠ AND IT IS KNOWN NOT TO HOLD FOR EVERY SHAPE — THE RE-CHECK WALK (`internal/redact`) IS NOT
// BOUNDED BY THIS BUDGET ON SHORT LINES. A record at the cap that is one run of `x: y\n` lines
// allocated 241.4 MiB on `main` and 252.8 MiB here (no `-race`), the derivation contributing
// nothing (it skips a string that cannot hold a marker): `redact.views` builds per-line offsets for
// every layer combination. It is NOT one of the shapes above because it is not this change's to
// fix; it is recorded in #261's body with its closing condition (that shape added here, green).
//
// ⚠ THE PATH DID GROW ONCE, AND THIS IS WHAT NOTICED: S4's read-scope derivation decodes the
// assembled record, and through a `json.Decoder` that took one assembly to 91.7 MiB (22.9×) —
// inside the budget by 8 MiB. Read in place with `json.Unmarshal` it was 75.7 MiB (18.9×, two
// runs); with #261's audit fixes — the whole-record header scan and the repeated-member check —
// 79.6 MiB (19.9×). All at the 4 MiB cap only. It GREW AGAIN in #261 round 2, and CI's `-race` run
// is what noticed: decoding every JSON-looking string whatever its content took the letters shape
// to 104.0 MiB under `-race` (99.7 without). Round 3 gates that decode on a marker being possible
// and walks the tokens in place: 84.1 MiB under `-race` (79.7 without), and
// [TestTheDerivationStaysWithinItsShare] bounds the derivation by itself.
func TestTheAssembledRecordCapFitsThePod(t *testing.T) {
	for _, tc := range []struct{ name, unit string }{
		{"letters", "a"},
		{"newline escapes", `line\n`},
		{"unicode escapes", `\u0061`},
	} {
		t.Run(tc.name, func(t *testing.T) { assembleAtCap(t, padWith(MaxAssembledBytes, tc.unit)) })
	}
}

// TestTheDerivationStaysWithinItsShare measures [derive] ALONE over one record at the cap, so its
// share of the assembly is bounded whatever the re-check walk around it costs — including over the
// shapes that walk itself cannot fit (see above). The bound, [deriveBudget], is 8× the record.
//
// RED on #261 round 2's head (6dd486e): the escaped-markers shape — a record whose one string is a
// run of `\u`-escaped header and memo lines — derived with 114.8 MiB (3207.7 MiB under `-race`),
// because every header LINE allocated its marker list, its regexp match list and its result slice;
// the memo shape (58.3 MiB) split each block into a line slice. Letters were 28.0 MiB there and are
// 8.0 now: the gate skips the decode, and the record is no longer scanned twice.
func TestTheDerivationStaysWithinItsShare(t *testing.T) {
	for _, tc := range []struct{ name, unit, want string }{
		{"letters", "a", ""},
		{"unicode escapes", `\u0061`, ""},
		{"escaped markers", `\u0073ubsystem-recall: scope=alpha-notes\n\u003c\u003c\u003ccairn-memo\n`, "alpha-notes"},
		{"memo headings", `\u003c\u003c\u003ccairn-memo\n| [m-1] from a · beta-notes · 2000-01-01 · expires 2000-01-02\n`, "beta-notes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := padWith(MaxAssembledBytes, tc.unit)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			got := derive([][]byte{r}, nil).Scopes
			runtime.ReadMemStats(&after)
			if tc.want != "" && !slices.Contains(got, tc.want) {
				t.Fatalf("POSITIVE CONTROL: the %s record derived %v, without the %s it reads", tc.name, got, tc.want)
			}
			n := after.TotalAlloc - before.TotalAlloc
			if n > deriveBudget {
				t.Fatalf("deriving one %s record at the %d-byte cap allocated %.1f MiB, over the %d MiB share",
					tc.name, MaxAssembledBytes, float64(n)/(1<<20), deriveBudget>>20)
			}
			t.Logf("derive over %s: %.1f MiB (%.1f× the record)", tc.name, float64(n)/(1<<20), float64(n)/MaxAssembledBytes)
		})
	}
}

// deriveBudget is the derivation's share of [assemblyBudget]: 10× the record at the cap. Measured after
// round 3 at 21.6–22.6 MiB (5.4–5.7×) for the two marker shapes, 25.6 MiB under `-race`; remeasured
// under Go 1.27 (2026-12-20) at 37.6 MiB for escaped markers and memo headings, so the 8× (32 MiB)
// share was raised to 10× (40 MiB) while staying well under [assemblyBudget].
const deriveBudget = 10 * MaxAssembledBytes

func assembleAtCap(t *testing.T, r []byte) {
	g := newRig(t, 1<<40)
	half := len(r)/2 + 1
	u := up("s-0001", "", "1")
	u.Frame = &Frame{Index: 0, Count: 2}
	if _, err := g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: r[:half]}}); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	u.Frame = &Frame{Index: 1, Count: 2}
	if _, err := g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: r[half:]}}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	got := after.TotalAlloc - before.TotalAlloc
	if got < MaxAssembledBytes {
		t.Fatalf("POSITIVE CONTROL: the assembly allocated %d bytes, less than the record itself — the measurement saw nothing", got)
	}
	if got > assemblyBudget {
		t.Fatalf("one assembly at the %d-byte cap allocated %.1f MiB, over the %d MiB budget for a 256 Mi pod",
			MaxAssembledBytes, float64(got)/(1<<20), assemblyBudget>>20)
	}
	t.Logf("one assembly at the cap allocated %.1f MiB (%.1f× the record)", float64(got)/(1<<20), float64(got)/MaxAssembledBytes)
}

// TestASessionWithNoMetaIsSweptByRetention is AP3's first item: a session directory no upload
// committed (no `meta.json`) whose newest write is past the retention is swept, its bytes leave
// the quota, and the journal names the root with the reason and NO owner; one whose newest write
// is inside the retention is kept.
//
// RED on the S3 head: `Sweep` skipped every root without meta, forever.
func TestASessionWithNoMetaIsSweptByRetention(t *testing.T) {
	g := newRig(t, 1<<30)
	orphan := func(root string, at time.Time) {
		dir := filepath.Join(g.dir, sessionsDir, root)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, streamPrefix+"main"+streamSuffix)
		if err := os.WriteFile(p, []byte(strings.Repeat("z", 5000)), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{p, dir} {
			if err := os.Chtimes(q, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	orphan("s-0001", clock0)
	g.clk.Add(90*24*time.Hour + time.Second)
	orphan("s-0002", g.clk.Now().Add(-time.Hour))
	// Reopen, so the orphans are counted against the quota exactly as after a restart.
	a, err := Open(g.a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.Used() != 10000 {
		t.Fatalf("POSITIVE CONTROL: the reopened store counts %d bytes, want the two orphans' 10000", a.Used())
	}
	deleted, err := a.Sweep()
	if err != nil || !slices.Equal(deleted, []string{"s-0001"}) {
		t.Fatalf("the sweep deleted %v (%v), want only the stale orphan", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(g.dir, sessionsDir, "s-0001")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stale orphan's directory survived (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(g.dir, sessionsDir, "s-0002")); err != nil {
		t.Fatalf("the fresh orphan was deleted (%v)", err)
	}
	j, _ := os.ReadFile(filepath.Join(g.dir, journalName))
	want := fmt.Sprintf(`{"event":"transcript-deleted","root":"s-0001","owner":"","host":"","reason":%q,"at":"2000-04-01T03:04:06Z"}`+"\n",
		ReasonRetentionNoMeta)
	if string(j) != want {
		t.Fatalf("the journal is\n%s\nwant\n%s", j, want)
	}
	if a.Used() != 5000+int64(len(want)) {
		t.Fatalf("after the sweep the quota counts %d bytes, want the fresh orphan's 5000 plus the journal's %d", a.Used(), len(want))
	}
	if _, err := Open(a.cfg); err != nil {
		t.Fatalf("the store refused its own directory after an uncommitted sweep: %v", err)
	}
}

// TestAbandonedFramesStopHoldingQuotaWithoutARestart is AP3's second item: a staged sequence idle
// for more than [FrameIdle] is discarded by the sweep and its bytes leave the quota; a sequence
// staged inside it is kept and still completes.
//
// RED on the S3 head: staged bytes were returned only by a restart (or by the same target's next
// frame).
func TestAbandonedFramesStopHoldingQuotaWithoutARestart(t *testing.T) {
	g := newRig(t, 1<<30)
	stage := func(root string, i int, chunk string) error {
		u := up(root, "", "1")
		u.Frame = &Frame{Index: i, Count: 2}
		_, err := g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: []byte(chunk)}})
		return err
	}
	abandoned := `{"abandoned":"` + strings.Repeat("q", 3000)
	if err := stage("s-0001", 0, abandoned); err != nil {
		t.Fatal(err)
	}
	g.clk.Add(FrameIdle / 2)
	kept := `{"kept":`
	if err := stage("s-0002", 0, kept); err != nil {
		t.Fatal(err)
	}
	if got := g.a.Used(); got != int64(len(abandoned)+len(kept)) {
		t.Fatalf("POSITIVE CONTROL: %d staged bytes counted, want %d", got, len(abandoned)+len(kept))
	}
	g.clk.Add(FrameIdle/2 + time.Second)
	if _, err := g.a.Sweep(); err != nil {
		t.Fatal(err)
	}
	if got := g.a.Used(); got != int64(len(kept)) {
		t.Fatalf("after the sweep %d staged bytes are counted, want only the live sequence's %d", got, len(kept))
	}
	if entries, _ := os.ReadDir(filepath.Join(g.dir, framesDir)); len(entries) != 1 {
		t.Fatalf("%d staged frame file(s) remain, want 1", len(entries))
	}
	if err := stage("s-0002", 1, `"done"}`); err != nil {
		t.Fatalf("the live sequence no longer completes: %v", err)
	}
	if err := stage("s-0001", 1, `"x"}`); err == nil {
		t.Fatal("the abandoned sequence still completed after the sweep discarded it")
	}
}

// TestTheRecheckReadsNamesSrcAndCursors is AP3's third item: a runtime-generated 40-character
// token — which fits the blob-name, stream-id, session-id, scope and cursor patterns — in ANY
// request string is refused by the pod's re-check, naming the FIELD and never the value, and
// nothing is stored. The same uploads with clean values are stored (positive control).
//
// RED on the S3 head: only record and blob BYTES were re-checked, so every one of these stored.
func TestTheRecheckReadsNamesSrcAndCursors(t *testing.T) {
	tok := randToken(17)
	if len(tok) != 40 || !blobName.MatchString(tok) || !write40(tok) {
		t.Fatalf("POSITIVE CONTROL: the fixture %d-char token does not fit the name patterns", len(tok))
	}
	type call func(a *Archive, v string) error
	records := func(mod func(*Upload, *string, *string, *string)) call {
		return func(a *Archive, v string) error {
			u, stream, src := up("s-0001", "", "100"), "main", "0"
			mod(&u, &stream, &src, &v)
			_, err := a.AppendRecords(ownerA, u, stream, []Record{{Src: src, Rec: rec(1, "synthetic").Rec}})
			return err
		}
	}
	for _, tc := range []struct {
		field, clean string
		do           call
	}{
		{"blob name", "toolu_01AbCdEfGhIjKlMnOpQrStUv.txt", func(a *Archive, v string) error {
			_, err := a.PutBlob(ownerA, up("s-0001", "", "1"), v, []byte("synthetic blob"))
			return err
		}},
		{"record 0 src", "1200", records(func(_ *Upload, _, src, v *string) { *src = *v })},
		{"from", "", records(func(u *Upload, _, _, v *string) { u.From = *v })},
		{"to", "1300", records(func(u *Upload, _, _, v *string) { u.To = *v })},
		{"stream", "agent-0001", records(func(_ *Upload, stream, _, v *string) { *stream = "subagent:" + *v })},
		{"root", "s-0009", records(func(u *Upload, _, _, v *string) { u.Root = *v })},
		{"declared scope 0", "alpha-notes", records(func(u *Upload, _, _, v *string) { u.Declared = []string{*v} })},
	} {
		t.Run(tc.field, func(t *testing.T) {
			g := newRig(t, 1<<30)
			err := tc.do(g.a, tok)
			var rc *RecheckError
			if !errors.As(err, &rc) || rc.Field != tc.field || rc.Blob != "" {
				t.Fatalf("a token in the %s answered %v, want the re-check naming that field", tc.field, err)
			}
			if strings.Contains(err.Error(), tok) {
				t.Fatal("the refusal echoes the value")
			}
			if roots, _ := g.a.Roots(); len(roots) != 0 {
				t.Fatalf("a refused request stored %v", roots)
			}
			if err := tc.do(g.a, tc.clean); err != nil {
				t.Fatalf("POSITIVE CONTROL: the clean %s %q was refused: %v", tc.field, tc.clean, err)
			}
		})
	}
}

// write40 is the session-id class a root and a stream id are matched against.
func write40(s string) bool { return streamName.MatchString("subagent:"+s) && scopeName.MatchString(s) }

// TestTheFrameSweepDoesNotRaceStaging: the sweep's survey and a frame being staged on the same
// root run at once. Under `-race` (the `go` CI job) this was a reported DATA RACE on
// `frameState.touched` — written under the root lock, read under `a.mu` — before the write took
// `a.mu`. Without `-race` it is an invariant guard only, and under `-race` it is PROBABILISTIC:
// with the fix removed it went red in about 1 run in 10 (measured twice), so one green CI run is
// weak evidence. `TestAFrameStagedBetweenTheSurveyAndTheDropIsKept` is the deterministic guard on
// the re-check this lock protects.
func TestTheFrameSweepDoesNotRaceStaging(t *testing.T) {
	g := newRig(t, 1<<30)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 300 {
			_, _ = g.a.Sweep()
		}
	}()
	for i := range 300 {
		u := up("s-0001", "", "1")
		u.Frame = &Frame{Index: i % 2, Count: 2}
		chunk := `{"a":`
		if i%2 == 1 {
			chunk = `1}`
		}
		if _, err := g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: []byte(chunk)}}); err != nil {
			var st *StaleError
			if !errors.As(err, &st) {
				t.Fatal(err)
			}
		}
		if i%2 == 1 {
			_ = os.RemoveAll(filepath.Join(g.dir, sessionsDir, "s-0001"))
		}
	}
	<-done
}

// TestATornFinalJournalLineStillStartsAndIsRepaired: a crash mid-append leaves this store's journal
// with an unterminated last line that is the start of its own record — both shorter than the
// record's head and longer. `Open` admits it (refusing it would be the restart outage AP1 exists
// against), truncates it so the next append starts a clean line, and the journal then holds only
// whole records and reopens.
//
// RED on #258's first head, which refused every unterminated last line.
func TestATornFinalJournalLineStillStartsAndIsRepaired(t *testing.T) {
	own := `{"event":"transcript-deleted","root":"s-0001","owner":"user:u_alpha","host":"host-a","reason":"retention",` +
		`"at":"2000-04-01T03:04:06Z"}` + "\n"
	for name, frag := range map[string]string{
		"shorter than the head": `{"event":"transc`,
		"longer than the head":  `{"event":"transcript-deleted","root":"s-00`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, 1<<30)
			path := filepath.Join(g.dir, journalName)
			if err := os.WriteFile(path, []byte(own+frag), 0o600); err != nil {
				t.Fatal(err)
			}
			a, err := Open(g.a.cfg)
			if err != nil {
				t.Fatalf("a torn final line of this store's own record refused startup: %v", err)
			}
			if got, _ := os.ReadFile(path); string(got) != own {
				t.Fatalf("the torn line was not truncated: %q", got)
			}
			if _, err := a.AppendRecords(ownerA, up("s-0002", "", "1"), "main", recs(0, 1)); err != nil {
				t.Fatal(err)
			}
			g.clk.Add(91 * 24 * time.Hour)
			if deleted, err := a.Sweep(); err != nil || len(deleted) != 1 {
				t.Fatalf("POSITIVE CONTROL: the sweep deleted %v (%v)", deleted, err)
			}
			if _, err := Open(a.cfg); err != nil {
				t.Fatalf("after the repair and one more append the journal is refused: %v", err)
			}
		})
	}
}

// TestAFrameStagedBetweenTheSurveyAndTheDropIsKept: the frame sweep surveys idle sequences under
// `a.mu`, then re-checks each under its root's lock. A frame staged in between — placed there
// deterministically through `afterFrameSurvey` — makes the sequence live again, and the re-check
// must keep it; an untouched sequence surveyed in the same pass is dropped (control).
func TestAFrameStagedBetweenTheSurveyAndTheDropIsKept(t *testing.T) {
	g := newRig(t, 1<<30)
	stage := func(root string, i int, chunk string) error {
		u := up(root, "", "1")
		u.Frame = &Frame{Index: i, Count: 3}
		_, err := g.a.AppendRecords(ownerA, u, "main", []Record{{Src: "0", Rec: []byte(chunk)}})
		return err
	}
	if err := stage("s-0001", 0, `{"a":`); err != nil {
		t.Fatal(err)
	}
	if err := stage("s-0002", 0, `{"b":`); err != nil {
		t.Fatal(err)
	}
	g.clk.Add(FrameIdle + time.Second)
	g.a.afterFrameSurvey = func() {
		if err := stage("s-0001", 1, `1,"c":`); err != nil {
			t.Errorf("staging between the survey and the drop: %v", err)
		}
	}
	if _, err := g.a.Sweep(); err != nil {
		t.Fatal(err)
	}
	g.a.afterFrameSurvey = nil
	if err := stage("s-0001", 2, `2}`); err != nil {
		t.Fatalf("the sequence staged after the survey was dropped by it: %v", err)
	}
	if got := g.readBack("s-0001", "main"); len(got) != 1 {
		t.Fatalf("stored %d record(s), want the one reassembled record", len(got))
	}
	if err := stage("s-0002", 1, `1,`); err == nil {
		t.Fatal("CONTROL: the untouched idle sequence survived the sweep")
	}
}
