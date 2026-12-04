package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/store"
)

// 🔴 THIS IS THE DIFFERENTIAL GATE, AND IT IS WHAT MAKES A GREEN HTTP CORPUS WORTH
// ANYTHING FOR THE RENDERER. The corpus pins the bytes it was told to send, and no row in
// it carries an openness marker, a near-miss marker, a `tasks:` key, a duplicate heading, a
// fenced region, a scope over the 100-line index page, an ambiguous ref, a bare entry, an
// entry with no `## What it is`, an honoured `sensitivity:`, a name-only search hit, a
// sub-threshold near miss, a fuzzy match, a prefix or substring match, a joined compound
// term, a `--max-hits` truncation, a malformed entry BESIDE readable ones, or a
// `search-unreadable` scope. Every one is a branch here.
//
// So the expectations are the ORACLE's own rendered bytes, recorded by the retired Python
// reader and replayed against this port. A hand-written expectation would assert what
// somebody believed the oracle does; these assert what it did.
//
// 🔴 THE FIXTURE IS NOW A FROZEN CONTRACT. The oracle was deleted, so nothing can regenerate
// `testdata/reader_fixtures.json`; it is frozen as recorded at
// ec1b756b15ea37469124c635d0d82f6e10d57899, the last commit that had the oracle — the same
// rule as `tests/conformance/README.md`'s frozen corpus. A renderer change that moves an
// expectation is a CONTRACT change, argued in review; never re-record it from this renderer,
// which would make the test agree with itself.
//
// 🔴 THE TWO THINGS THAT CANNOT BE COMPARED LITERALLY ARE PINNED RATHER THAN IGNORED. The
// store path differs per run, so both sides substitute a placeholder for it; the host
// identity is the ONE line of this output that is SUPPOSED to be machine-dependent, so both
// sides are handed the same synthetic literal. Nothing else is normalized — no header set,
// no "ignore whitespace", no per-case exemptions.
//
// ⚠ IT CAN NO LONGER GO STALE IN THE OLD SENSE: there is no oracle left to drift from. Until
// the retirement, `tests/test_reader_fixtures.py` regenerated it from the oracle and diffed;
// that test now pins only that the committed file is the frozen one, and that its world is
// synthetic.

type fixtureFile struct {
	Host             string         `json:"host"`
	StorePlaceholder string         `json:"store_placeholder"`
	Scopes           []string       `json:"scopes"`
	Entries          []fixtureEntry `json:"entries"`
	Cases            []fixtureCase  `json:"cases"`

	DifflibPairs []struct {
		A        string `json:"a"`
		B        string `json:"b"`
		RatioHex string `json:"ratio_hex"`
	} `json:"difflib_pairs"`

	PyRoundCases []struct {
		ValueHex   string `json:"value_hex"`
		Digits     int    `json:"digits"`
		RoundedHex string `json:"rounded_hex"`
	} `json:"py_round_cases"`
}

type fixtureEntry struct {
	Path      string   `json:"path"`
	MTimeNS   int64    `json:"mtime_ns"`
	TextLines []string `json:"text_lines"`
	// StMTimeHex is `os.stat(path).st_mtime.hex()` — the EXACT double CPython computed for
	// this file, so the port's mtime expression is a measurement rather than a comment.
	StMTimeHex string `json:"st_mtime_hex"`
}

type fixtureCase struct {
	ID   string `json:"id"`
	Why  string `json:"why"`
	Kind string `json:"kind"`

	Scope string  `json:"scope"`
	Ref   *string `json:"ref"`
	Limit int     `json:"limit"`
	Mode  string  `json:"mode"`
	Page  int     `json:"page"`

	Query     string  `json:"query"`
	Context   int     `json:"context"`
	Threshold float64 `json:"threshold"`
	MaxHits   int     `json:"max_hits"`
	AllScopes bool    `json:"all_scopes"`

	// Visible is nil for UNRESTRICTED and a (possibly empty) list otherwise — the same
	// asymmetry `store.ScopeSet` carries, and the one a JSON round trip would lose if the
	// field were a plain slice with no pointer: `null` and `[]` are opposites here.
	Visible *[]string `json:"visible"`

	// FocusPaths / FocusSource are the CLI-only selector. No HTTP corpus row can carry
	// one, so these rows are the only differential gate over `store.AssociatePaths`.
	FocusPaths  []string `json:"focus_paths"`
	FocusSource *string  `json:"focus_source"`

	// Instance is the alias the report was read from, and `null` — the single-instance case
	// — is what the pod and every one-instance host produce. A POINTER rather than a plain
	// string, so a row that declares nothing and a row that declares the empty string cannot
	// be confused in this file: the renderer treats `""` as "no instance", and a fixture that
	// silently supplied one would be testing the wrong branch while looking correct.
	Instance *string `json:"instance"`

	Expect fixtureExpect `json:"expect"`
}

type fixtureExpect struct {
	Status    string   `json:"status"`
	Exit      int      `json:"exit"`
	Warning   string   `json:"warning"`
	TextLines []string `json:"text_lines"`
}

func loadFixture(t *testing.T) fixtureFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "reader_fixtures.json"))
	if err != nil {
		t.Fatalf("the fixture is the whole test: %v", err)
	}
	var fx fixtureFile
	if err := json.Unmarshal(data, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.Cases) == 0 || len(fx.Entries) == 0 {
		// 🔴 THE POSITIVE CONTROL ON THE HARNESS ITSELF. An empty fixture would make every
		// loop below run zero times and report a green with nothing measured, which is the
		// exact failure mode this file exists to close elsewhere.
		t.Fatalf("the fixture declares %d cases over %d entries; a zero here would make "+
			"this whole file vacuous", len(fx.Cases), len(fx.Entries))
	}
	return fx
}

// buildFixtureStore materialises the declared world. MTIMES ARE SET LAST AND FROM THE
// DECLARED INTEGER.
//
// 🔴 NANOSECONDS, NOT A FLOAT, AND BOTH SIDES SET THE SAME INTEGER. A float would be
// converted to nanoseconds twice — once by CPython's `os.utime` and once here — and the
// index order is decided by comparing those numbers, so a one-nanosecond disagreement
// would move a row for reasons that have nothing to do with the renderer. Two entries in
// this world share a whole second and differ only in the fraction, which is precisely
// where that would bite.
func buildFixtureStore(t *testing.T, fx fixtureFile) string {
	t.Helper()
	root := t.TempDir()
	for _, scope := range fx.Scopes {
		if err := os.MkdirAll(filepath.Join(root, scope), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range fx.Entries {
		target := filepath.Join(root, entry.Path)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(strings.Join(entry.TextLines, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range fx.Entries {
		target := filepath.Join(root, entry.Path)
		stamp := time.Unix(0, entry.MTimeNS)
		if err := os.Chtimes(target, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// instanceName is the alias to render with — `""` for a row that declares none, which is the
// renderer's own spelling of the single-instance case.
func (c fixtureCase) instanceName() string {
	if c.Instance == nil {
		return ""
	}
	return *c.Instance
}

func (c fixtureCase) visibleSet() store.ScopeSet {
	if c.Visible == nil {
		return store.Unrestricted()
	}
	return store.VisibleScopeSet(*c.Visible)
}

// replayFixtureCase runs ONE row through the exact sequence `internal/client` runs —
// `Recall`/`Search`, then `RenderText`, then `ExitFor` — and returns it in the pod's own
// `Rendered` shape so the assertions below are unchanged.
//
// 🔴 THE OPTION LADDER IS RUN, AND IT IS THE HANDLER'S RATHER THAN THE RENDERER'S. A fixture
// row that could not reach the renderer through a real route would be a row measuring
// something unreachable.
func replayFixtureCase(t *testing.T, root, host string, tc fixtureCase) (Rendered, error) {
	t.Helper()
	switch tc.Kind {
	case "recall":
		opts := RecallOptions{Scope: tc.Scope, Limit: tc.Limit, Mode: tc.Mode, Page: tc.Page}
		if tc.Ref != nil {
			opts.Ref, opts.HasRef = *tc.Ref, true
		}
		opts.FocusPaths = tc.FocusPaths
		if tc.FocusSource != nil {
			opts.FocusSource = *tc.FocusSource
		}
		if vErr := ValidateRecall(opts); vErr != nil {
			t.Fatalf("the fixture row does not pass the option ladder: %v", vErr)
		}
		rep, err := Recall(root, opts, tc.visibleSet())
		if err != nil {
			return Rendered{}, err
		}
		code, warning := ExitFor(rep.Status, rep.Scope+"/", rep.Malformed)
		return Rendered{
			Status:  rep.Status,
			Scope:   rep.Scope,
			Exit:    code,
			Text:    rep.RenderText(host, nil, tc.instanceName()),
			Warning: warning,
		}, nil
	case "search":
		opts := SearchOptions{
			Scope:     tc.Scope,
			Query:     tc.Query,
			Context:   tc.Context,
			Threshold: tc.Threshold,
			MaxHits:   tc.MaxHits,
			AllScopes: tc.AllScopes,
		}
		if vErr := ValidateSearch(opts); vErr != nil {
			t.Fatalf("the fixture row does not pass the option ladder: %v", vErr)
		}
		rep, err := Search(root, opts, tc.visibleSet())
		if err != nil {
			return Rendered{}, err
		}
		code, warning := ExitFor(rep.Status, rep.Label(), rep.Malformed)
		return Rendered{
			Status:  rep.Status,
			Scope:   rep.Scope,
			Exit:    code,
			Text:    rep.RenderText(host, nil, tc.instanceName()),
			Warning: warning,
		}, nil
	}
	t.Fatalf("unknown fixture kind %q", tc.Kind)
	return Rendered{}, nil
}

func TestTheRenderedBytesMatchTheORACLEOverShapesTheCorpusCannotSend(t *testing.T) {
	fx := loadFixture(t)
	root := buildFixtureStore(t, fx)

	// ⚠ `Reader` IS NOT USED HERE ANY MORE, AND THE REASON IS THE INSTANCE. `Reader` is the
	// POD's renderer and it renders with no instance by construction (a pod serves one store),
	// so a fixture row carrying an alias cannot be replayed through it. The rows are replayed
	// through the same `Recall`/`Search` + `RenderText` + `ExitFor` sequence `internal/client`
	// uses, which is what the CLI-only rows below were always measuring anyway.
	//
	// 🔴 `Reader` THEREFORE NEEDS ITS OWN COVERAGE, AND IT HAS IT:
	// `TestTheSERVERSRendererNeverAddsTheInstanceClause` below replays a row through BOTH and
	// pins that the pod's bytes are the no-instance bytes. Without that, moving off `Reader`
	// here would have quietly dropped the pod's renderer out of this file's measurement.
	for _, tc := range fx.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			got, err := replayFixtureCase(t, root, fx.Host, tc)
			if err != nil {
				t.Fatalf("%s (%s): %v", tc.ID, tc.Why, err)
			}
			if got.Status != tc.Expect.Status {
				t.Errorf("status: got %q, want %q", got.Status, tc.Expect.Status)
			}
			if got.Exit != tc.Expect.Exit {
				t.Errorf("exit: got %d, want %d", got.Exit, tc.Expect.Exit)
			}
			// 🔴 THE WARNING IS COMPARED, AND IT IS THE HALF THE ORACLE PRINTS TO STDERR.
			// Porting it as a returned value rather than a write is the one deliberate
			// difference in that path, so the SENTENCE has to be pinned or the difference
			// becomes a silent loss.
			if got.Warning != tc.Expect.Warning {
				t.Errorf("warning:\n got %q\nwant %q", got.Warning, tc.Expect.Warning)
			}
			want := strings.Join(tc.Expect.TextLines, "\n")
			have := strings.ReplaceAll(got.Text, root, fx.StorePlaceholder)
			if have != want {
				t.Errorf("rendered text differs (%s)\n%s", tc.Why, lineDiff(want, have))
			}
		})
	}
}

// lineDiff reports the FIRST differing line and its neighbourhood rather than two walls of
// text. A report body runs to hundreds of lines and a whole-string dump makes the one line
// that moved unfindable, which is how a real divergence gets waved through.
func lineDiff(want, have string) string {
	wantLines := strings.Split(want, "\n")
	haveLines := strings.Split(have, "\n")
	var b strings.Builder
	for i := 0; i < max(len(wantLines), len(haveLines)); i++ {
		w, h := "<absent>", "<absent>"
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(haveLines) {
			h = haveLines[i]
		}
		if w == h {
			continue
		}
		b.WriteString("  first difference at line ")
		b.WriteString(itoa(i + 1))
		b.WriteString(" of ")
		b.WriteString(itoa(len(wantLines)))
		b.WriteString("\n  oracle: ")
		b.WriteString(w)
		b.WriteString("\n  port:   ")
		b.WriteString(h)
		b.WriteString("\n")
		if len(wantLines) != len(haveLines) {
			b.WriteString("  (and the line COUNT differs: oracle " + itoa(len(wantLines)) +
				", port " + itoa(len(haveLines)) + ")\n")
		}
		return b.String()
	}
	return "  the lines are equal but the strings are not, which means a trailing-newline " +
		"difference\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestTheMTimeIsCPythonsSTMTIMEBitForBit(t *testing.T) {
	// 🔴 THIS CLAIM WAS A COMMENT AND NOTHING ELSE. `pyMtime` is
	// `float64(sec) + 1e-9*float64(nsec)` because that is CPython's own expression, and
	// `float64(nsec)/1e9` is NOT the same double for every nsec — `1e-9` is not exactly
	// representable. A mutant swapping the two SURVIVED the whole rendered-bytes battery,
	// because it takes a pair of timestamps whose relative ORDER flips before any output
	// moves, and this fixture's timestamps are far apart. So the exact double is recorded
	// per entry and compared here.
	//
	// ⚠ EXACT EQUALITY, NOT A TOLERANCE. A tolerance is the assertion that cannot see the
	// defect: the difference IS one bit, and one bit is what flips a comparison.
	fx := loadFixture(t)
	root := buildFixtureStore(t, fx)
	checked, moved := 0, 0
	for _, entry := range fx.Entries {
		if entry.StMTimeHex == "" {
			t.Fatalf("%s declares no st_mtime_hex, so this test is vacuous for it", entry.Path)
		}
		want, err := strconv.ParseFloat(entry.StMTimeHex, 64)
		if err != nil {
			t.Fatalf("%s: %v", entry.Path, err)
		}
		info, err := os.Stat(filepath.Join(root, entry.Path))
		if err != nil {
			t.Fatal(err)
		}
		got := pyMtime(info)
		if got != want {
			t.Errorf("%s: mtime %s, want %s (CPython's st_mtime for the same file)",
				entry.Path, strconv.FormatFloat(got, 'x', -1, 64), entry.StMTimeHex)
		}
		checked++
		// The POSITIVE CONTROL on the fixture's own inputs: a world whose every nsec were
		// 0 would make the two expressions agree trivially and this test would pass with
		// nothing to measure. Count the entries whose fraction is non-zero.
		if entry.MTimeNS%1_000_000_000 != 0 {
			moved++
		}
	}
	if checked == 0 || moved == 0 {
		t.Fatalf("checked %d entries of which %d carry a sub-second fraction; a zero in "+
			"either column makes this test vacuous", checked, moved)
	}
}

func TestTheDIFFLIBRatioIsCPythonsBitForBit(t *testing.T) {
	// 🔴 THE RENDERED BATTERY REACHES THIS FUNCTION ONCE, AT ONE SCORE, AND A MUTATION
	// MEASURED THAT. Relaxing the longest-match tie-break from `k > bestsize` to
	// `k >= bestsize` SURVIVED every rendered case — the decomposition changed and the
	// TOTAL matched size did not, for those two short tokens. So the function is compared
	// directly against CPython over pairs chosen for the mechanisms: typo classes,
	// repeated-character runs where the tie-break really decides the split, a pair whose
	// greedy score is strictly below the LCS, and strings at and over the 200-character
	// boundary where AUTOJUNK engages.
	//
	// ⚠ EXACT EQUALITY. The ratio is PRINTED with two decimals and also SORTED on, so a
	// tolerance would hide precisely the differences that move a line.
	fx := loadFixture(t)
	if len(fx.DifflibPairs) == 0 {
		t.Fatal("no difflib pairs declared, so this test is vacuous")
	}
	sawAutojunk, sawNonTrivial := false, false
	for _, pair := range fx.DifflibPairs {
		want, err := strconv.ParseFloat(pair.RatioHex, 64)
		if err != nil {
			t.Fatalf("%q/%q: %v", pair.A, pair.B, err)
		}
		got := ratio([]rune(pair.A), []rune(pair.B))
		if got != want {
			t.Errorf("ratio(%.20q, %.20q) = %s, CPython says %s",
				pair.A, pair.B, strconv.FormatFloat(got, 'x', -1, 64), pair.RatioHex)
		}
		if len([]rune(pair.B)) >= 200 {
			sawAutojunk = true
		}
		if got != 0.0 && got != 1.0 {
			sawNonTrivial = true
		}
	}
	// The POSITIVE CONTROLS on the table itself: a table of only 0.0 and 1.0 answers would
	// pass against almost any implementation, and one with no long string would leave
	// autojunk — a branch that CHANGES the answer — unreached.
	if !sawAutojunk || !sawNonTrivial {
		t.Fatalf("the table must reach autojunk (>=200 runes on the b side: %v) and produce "+
			"at least one ratio that is neither 0 nor 1 (%v)", sawAutojunk, sawNonTrivial)
	}
}

func TestPyRoundIsCPythonsRoundBitForBit(t *testing.T) {
	// 🔴 A MUTANT CHANGING THE DIGIT COUNT FROM 3 TO 2 SURVIVED THE RENDERED BATTERY,
	// because engineering a search score that lands on a `.xx5` boundary through the
	// scorer is not something a fixture can do reliably. Measuring the function is.
	//
	// The composition under test is "format correctly to N places, then parse back", which
	// is what CPython does; `math.Round(x*1000)/1000` is NOT it and disagrees on ordinary
	// inputs. The table is loaded with `.xx5` boundaries for that reason.
	fx := loadFixture(t)
	if len(fx.PyRoundCases) == 0 {
		t.Fatal("no rounding cases declared, so this test is vacuous")
	}
	moved := 0
	for _, row := range fx.PyRoundCases {
		in, err := strconv.ParseFloat(row.ValueHex, 64)
		if err != nil {
			t.Fatal(err)
		}
		want, err := strconv.ParseFloat(row.RoundedHex, 64)
		if err != nil {
			t.Fatal(err)
		}
		got := pyRound(in, row.Digits)
		if got != want {
			t.Errorf("pyRound(%s, %d) = %s, CPython says %s",
				row.ValueHex, row.Digits, strconv.FormatFloat(got, 'x', -1, 64), row.RoundedHex)
		}
		if in != want {
			moved++
		}
	}
	// The POSITIVE CONTROL: a table whose every value is already rounded would pass with
	// the function replaced by the identity.
	if moved == 0 {
		t.Fatal("no case in the table actually ROUNDS, so the identity function would pass")
	}
}

func TestACLIConsumesTheReportWithoutAServer(t *testing.T) {
	// 🔴 THIS IS THE P2 CONTRACT, EXERCISED RATHER THAN ASSERTED. The pod and the CLI must
	// run ONE renderer, so the package has to be consumable by a caller that has no HTTP
	// request, no server config and no handler to turn an error into a status. This walks
	// exactly that path: the report, its bytes with the CLI's OWN header lines, and the exit
	// decision with its warning sentence.
	//
	// 🔴 AND `extraHeader` IS OTHERWISE DEAD. The pod passes nil — its `/data` has no sync
	// stamp to print — so without this the parameter is a declaration nothing honours, and
	// the day the CLI passes one is the day its POSITION is discovered to be wrong.
	fx := loadFixture(t)
	root := buildFixtureStore(t, fx)

	rep, err := Recall(root, RecallOptions{
		Scope: "alpha-notes", Limit: DefaultEntryLimit, Mode: DefaultMode, Page: 1,
	}, store.Unrestricted())
	if err != nil {
		t.Fatal(err)
	}
	stamp := []string{"  read store: /cache/subsystem-store", "  synced: 2000-01-04T00:00:00Z"}
	text := rep.RenderText(fx.Host, stamp, "")
	code, warning := ExitFor(rep.Status, rep.Scope+"/", rep.Malformed)

	if code != 0 || warning != "" {
		t.Fatalf("a readable scope exits 0 with nothing to warn about: %d %q", code, warning)
	}
	// The extra lines land in the HEADER BLOCK — after the host line and BEFORE the caveat —
	// which is the whole reason the parameter exists rather than the caller prepending its
	// own text.
	lines := strings.Split(text, "\n")
	if len(lines) < 6 {
		t.Fatalf("too few lines to check the header block:\n%s", text)
	}
	if !strings.HasPrefix(lines[2], "  host: ") {
		t.Fatalf("line 3 should be the host line, got %q", lines[2])
	}
	if lines[3] != stamp[0] || lines[4] != stamp[1] {
		t.Fatalf("the extra header must sit between the host line and the caveat:\n%q\n%q",
			lines[3], lines[4])
	}
	if !strings.HasPrefix(lines[5], "  caveat: ") {
		t.Fatalf("the caveat must follow the extra header, got %q", lines[5])
	}
	// And the same report renders WITHOUT them, byte-identical apart from those two lines —
	// so the parameter adds and never reflows.
	bare := rep.RenderText(fx.Host, nil, "")
	if withoutStamp := strings.Replace(text, stamp[0]+"\n"+stamp[1]+"\n", "", 1); withoutStamp != bare {
		t.Fatalf("the extra header must be purely additive")
	}

	// The search half of the same contract, including the `*-unreachable` exit and its
	// sentence — the one output a CLI has to forward to its own stderr.
	sr, err := Search(root, SearchOptions{
		Scope: "rubble-heap", Query: "lease", Context: ContextBullet,
		Threshold: DefaultThreshold, MaxHits: DefaultMaxHits,
	}, store.Unrestricted())
	if err != nil {
		t.Fatal(err)
	}
	searchCode, searchWarning := ExitFor(sr.Status, sr.Label(), sr.Malformed)
	if searchCode != 3 {
		t.Fatalf("a scope nothing could be read from exits 3, got %d", searchCode)
	}
	if !strings.HasPrefix(searchWarning, "subsystem-recall: search-unreadable: all 2 entry files under `rubble-heap/` are MALFORMED") {
		t.Fatalf("the warning is the reader's own sentence: %q", searchWarning)
	}
	if !strings.Contains(sr.RenderText(fx.Host, stamp, ""), stamp[1]) {
		t.Fatal("the search renderer takes the same extra header")
	}
}

func TestTheNearMissScoreKeepsThreeDecimals(t *testing.T) {
	// 🔴 THE RENDERED BYTES CANNOT SEE THIS, AND A MUTANT PROVED IT. `pyRound(score, 3)` at
	// the call site was changed to `2` and the whole 49-case rendered battery stayed green,
	// because the near miss is PRINTED with two decimals — `0.333` and `0.33` both format to
	// `0.33`, and the suggested threshold (`score - 0.01`) formats the same too. The digit
	// count is a property of the STORED value, so it is asserted on the stored value.
	//
	// It is not unobservable in general: the oracle's `--json` payload emits this number
	// unrounded-by-the-formatter, so a JSON surface — which P2 owes — would show it. Until
	// then this is the assertion that keeps the constant honest.
	fx := loadFixture(t)
	root := buildFixtureStore(t, fx)
	rep, err := Search(root, SearchOptions{
		// Three tokens, ONE of which matches: the mean is exactly 1/3, so a three-place
		// rounding keeps a non-zero third decimal and a two-place one cannot.
		Scope: "alpha-notes", Query: "nginx zzzzqqqq wwwwqqqq",
		Threshold: DefaultThreshold, MaxHits: DefaultMaxHits, Context: ContextBullet,
	}, store.Unrestricted())
	if err != nil {
		t.Fatal(err)
	}
	if rep.BestBelow == nil {
		t.Fatal("no near miss was reported, so this test is vacuous")
	}
	// `round(1/3, 3)` in CPython. Written as the literal rather than derived from pyRound,
	// which would be asserting that the function agrees with itself.
	if rep.BestBelow.Score != 0.333 {
		t.Fatalf("near-miss score %v, want 0.333 — three decimals, as CPython rounds it",
			rep.BestBelow.Score)
	}
	// And the control that names WHY the literal is 0.333 and not 0.33: the two differ, so
	// the digit count is doing something.
	if pyRound(rep.BestBelow.Score, 2) == rep.BestBelow.Score {
		t.Fatal("the score is unchanged by a two-place rounding, so this case cannot tell " +
			"a three-place rounding from a two-place one")
	}
}

func TestTheListingTieBreakDoesNotDependOnTheCALLERSOrder(t *testing.T) {
	// 🔴 A MUTANT DELETING THE REF TIE-BREAK — `return false` on an mtime tie — SURVIVED
	// the whole rendered battery, and the reason is the SEAM rather than the function:
	// `Recall` always hands this a ref-ASCENDING slice, and a stable sort with no tie-break
	// preserves that order, so the two agree for every caller inside this package. They do
	// not agree for a caller that hands over an unsorted slice, which the CLI (P2) is free
	// to be. So the tie-break is pinned HERE, against an input in the WRONG order, which is
	// the only input that can see it.
	entries := []RecalledEntry{
		{Ref: "zulu", MTime: 100.0},
		{Ref: "alpha", MTime: 100.0},
		{Ref: "mike", MTime: 200.0},
	}
	got := ListingOrder(entries)
	want := []string{"mike", "alpha", "zulu"}
	for i, ref := range want {
		if got[i].Ref != ref {
			t.Fatalf("order: got %s, want %v", refsOf(got), want)
		}
	}
	// And the mtime axis still dominates, so this is not merely an alphabetical sort.
	if got[0].Ref != "mike" {
		t.Fatalf("newest-first must still hold: %s", refsOf(got))
	}
}

func refsOf(entries []RecalledEntry) string {
	refs := make([]string, 0, len(entries))
	for _, e := range entries {
		refs = append(refs, e.Ref)
	}
	return strings.Join(refs, ",")
}

func TestTheFixtureCoversTheSHAPESTheCorpusCannotSend(t *testing.T) {
	// 🔴 A LEDGER OVER THE FIXTURE'S OWN OUTPUT, NOT OVER ITS CASE IDS. A list of ids would
	// pass as soon as somebody named a case; what has to hold is that the RENDERED BYTES
	// somewhere in this fixture actually exercise each branch. So each row below names a
	// string only that branch can produce, and the check fails when the set SHRINKS —
	// which is what happens when a fixture row is quietly weakened or deleted.
	fx := loadFixture(t)
	all := strings.Builder{}
	for _, tc := range fx.Cases {
		all.WriteString(strings.Join(tc.Expect.TextLines, "\n"))
		all.WriteString("\n")
	}
	rendered := all.String()
	for _, row := range []struct{ branch, marker string }{
		{"the OPEN badge", "🔴 1 OPEN"},
		{"the NEAR-MISS badge", "🔴 1 NEAR-MISS"},
		{"the UNVERIFIABLE badge", "⚠ 1 UNVERIFIABLE"},
		{"the missing-heading badge, naming BOTH counted headings", "🔴 NO Pointers, Nuance / work-history"},
		// ⚠ THE BRANCH IS THE SAME ONE; ONLY ITS RENDERED WORD MOVED. It read
		// `🔗 2 tasks` until the badge was renamed to name the `refs:` key it counts, so
		// the covered set does not shrink — this row still pins the one branch no other
		// row can produce. The INPUT key `tasks:` is untouched and is still what
		// `marked-three` is written with, which is why this row proves the fold as well
		// as the badge.
		{"the refs badge", "🔗 2 refs"},
		// 🔴 THE WHOLE BADGE RUN, NOT THE TWO NEW BADGES SEPARATELY — because this ONE
		// LINE is the section-boundary proof. `marked-three` carries the byte-identical
		// bullet `- 2000-01-02: OPEN: the retry budget is still unbounded.` under BOTH
		// `## Nuance / work-history` and `## Requirements`. The nuance side contributes
		// `🔴 1 OPEN`; the requirements side contributes 4 of the section's 7 bullets to
		// `🔴 4 REQ OPEN`. A reader that took requirements from the ENTRY body instead of
		// the SECTION body folds the nuance bullet in and this line moves. So the
		// boundary, both new badges, and the promise that neither disturbed the three
		// existing ones are all pinned by a single normalised string — which is the
		// house rule (pin the whole line, not a substring another feature can spell).
		//
		// ⚠ IT ALSO PINS THE FENCE RULE ARITHMETICALLY. The section's fenced block holds
		// a seventh `- OPEN: (operator) …` line; if a fence stopped being skipped, REQ
		// OPEN reads 5 and this row fails. That is a stronger check than asserting the
		// fenced text is absent, because the text IS present — the BODY renders verbatim,
		// fence markers and all. Only the COUNT distinguishes sample text from a bullet.
		{"the requirements badge pair, and with it the section boundary and the fence rule",
			"🔴 1 OPEN   🔴 1 NEAR-MISS   ⚠ 1 UNVERIFIABLE   🔴 4 REQ OPEN   ✅ 2 REQ MET   🔗 2 refs"},
		// The section renders in a BODY like the other three, verbatim — fence markers
		// included. Without this row the pair above could hold while the section printed
		// nothing at all.
		{"the requirements section in a rendered body", "    ## Requirements"},
		{"a requirement's operator provenance, rendered verbatim in the body",
			"- OPEN: (operator) the listing should carry a per-row freshness stamp"},
		{"a requirement's inferred provenance", "OPEN: (inferred) the export should stream"},
		{"a met requirement naming the sha that closed it", "- RESOLVED def5678: (operator)"},
		{"a requirement with NO provenance, which is a decided answer",
			"- OPEN: the archive should keep its original timestamps"},
		// ⚠ THE BRANCH IS THE SAME ONE; ONLY ITS RENDERED LABEL MOVED, exactly as the badge
		// row above did — so the covered set does not shrink. It read `    tasks: github:`
		// until the label was renamed on an operator ruling.
		//
		// 🔴 AND IT IS NOW THE WHOLE LINE RATHER THAN A PREFIX, WHICH IS A MEASURED FIX AND
		// NOT A TIGHTENING FOR ITS OWN SAKE. The old spelling stopped at `github:`, and a
		// prefix is contained by any longer string — the badge guard in
		// `refsbadge_test.go` had an always-plural mutant SURVIVE for exactly that reason
		// (`🔗 1 refs` contains `🔗 1 ref`). The full line also pins the SEPARATOR and the
		// ORDER of the two refs, which is the file order the loader promises and which a
		// prefix could not see.
		{"the refs in a body, as a whole line",
			"    refs: github:example-org/example-repo#428, linear:ENG-441"},
		{"a sensitivity the schema HONOURED", "sensitivity=public"},
		{"a sensitivity the fail-safe OVERRODE", "(declared: internal)"},
		// 🔴 FOUR, NOT THREE, AND THE CHANGE FROM THREE IS THE FINDING THIS ROW NOW CARRIES.
		// It read `Three further badges say` until the requirements clause made a FOURTH
		// reachable — and the lead was a hand-written chain topping out at three whose
		// DEFAULT was the singular, so the first reader to see four badges would have been
		// told there was one. This row is what went red and said so.
		//
		// It is pinned at FOUR rather than loosened to `further badge` on purpose: the whole
		// point is that the cardinal is DERIVED (`cardinalBadgeLead`), and a row matching any
		// count would pass against the chain that could not count past three.
		{"the four-badge caveat clause, whose cardinal is DERIVED and not hand-listed", "Four further badges say"},
		{"the fill-in notice for a bare entry", "the entry exists but has not been filled in"},
		{"the missing-section body notice", "section)"},
		{"the no-parsable-What-it-is notice", "no parsable `## What it is`"},
		{"a malformed entry BESIDE readable ones", "READABLE entr"},
		{"the malformed-elsewhere count", "further malformed entr"},
		{"list mode's withdrawn completeness claim", "NOT the complete index"},
		{"list mode's clean completeness claim", "the complete index for"},
		{"the digest's own omission notice", "LISTED ABOVE but NOT shown in full"},
		{"full mode's --limit truncation notice", "NOT shown (--limit"},
		{"the paginated index header", "of the index for"},
		{"the page-past-the-end block", "IS PAST THE END"},
		{"the more-entries-on-later-pages notice", "NOT LISTED on this page"},
		{"an ambiguous ref", "AMBIGUOUS REF"},
		{"a qualified ref absence", "may name one of them"},
		{"an unqualified ref absence", "Nothing recorded under that name yet"},
		{"scope-empty", "exists but holds no entries"},
		{"scope-absent", "NOTHING RECORDED YET ON THIS HOST"},
		{"scope-unreadable", "NOTHING COULD BE READ"},
		{"search-unreadable's extra sentence", "was never run against anything"},
		{"a name-only search hit", "entry-name]"},
		// 🔴 THE SESSION-ATTRIBUTION TRAILER, WHICH THIS FIXTURE CARRIED ZERO OF.
		// Measured before it was added: 0 occurrences here against 8 in `server.py` as
		// a positive control — so the one gate that compares the two renderers
		// byte-for-byte had never rendered the line shape every appended bullet in a
		// real store ends with. Neither reader BRANCHES on a trailer, so these rows
		// claim bytes rather than branch coverage; what they stop is the trailer
		// silently leaving the world again, which is how it was absent in the first
		// place. Two actors, because a renderer printing a constant where the actor
		// goes agrees with itself on one.
		{"a bullet carrying a session-attribution trailer", " [cairn: fixture-actor/sess-0000000000000001]"},
		{"a SECOND actor's trailer, which one spelling cannot cover", " [cairn: other-actor/sess-0000000000000002]"},
		// 🔴 THE HIT LINE, NOT THE QUERY ECHO, AND THE FIRST DRAFT WAS THE ECHO.
		// This row read `query='fixtureactor'` — which is the case's INPUT, printed
		// in the status line of a MISS just as it is of a hit, so it survives the
		// join being deleted. Measured: regenerate the fixture with the
		// adjacent-pair join removed from the oracle and that case degrades from
		// `search-hit` to `search-no-match` while all three of these rows stay
		// green. The marker below is rendered by exactly one case and only when
		// the join scores, which is what the rule at the top of this list asks for.
		{"the adjacent-pair join spanning the hyphen INSIDE a trailer", "  [1.00 line] alpha-notes/marked-three  ## Nuance / work-history"},
		{"the difflib fuzzy rung", "[0.95 line]"},
		{"the prefix rung", "[0.92 line]"},
		{"the substring rung", "[0.85 line]"},
		{"a sub-threshold near miss with its score", "The closest candidate was"},
		{"an absent term, which is a DIFFERENT sentence", "No candidate scored above zero"},
		{"the --max-hits truncation notice", "NOT shown (--max-hits"},
		{"a raw ±N context window", "context=±2 raw lines"},
		{"a zero-line context window", "context=±0 raw lines"},
		{"an all-scopes search", "scope=(all scopes)"},
		{"a scope with no entries in the searched set", "(none)"},
		// The focus-window selector, which no HTTP row can reach. Each marker is a
		// string only ONE arm of `select_featured` produces, so the set below cannot
		// shrink to "a window was passed somewhere".
		{"a RESOLVED focus pick, via the filename tier", "resolved via claudedocs/handoff-alpha.md — 1 of 2 quoted path(s) name it: apps/gadget-two/values.yaml"},
		{"a RESOLVED focus pick, via the ALIAS tier", "name it: svc/lease-holder/main.go"},
		{"a window that was read and matched NOTHING", "(nothing quoted in claudedocs/handoff-alpha.md resolved to an entry)"},
		{"the `…` truncation of a basis naming more than three paths", "c/gadget-one/3.md …"},
		{"a window with no named source", "resolved via the supplied path window"},
		{"NO window at all, which is the pod's own case", "(no handoff doc to read a path window from)"},
		// The ranking's three keys, each reachable only from its own row: the PRIMARY key needs
		// two matched entries with DIFFERENT counts (every other focus row resolves exactly one
		// entry, so a mutant that sorted ascending survived all of them), and the LAST resort
		// needs equal counts AND an mtime tie.
		{"path COUNT beating the mtime signal", "2 of 3 quoted path(s) name it: a/gadget-one/1.md, b/gadget-one/2.md"},
		{"the REF as the last resort, on a nanosecond mtime tie", "name it: a/tied-alpha/1.md"},
		// The caveat's MULTI-INSTANCE clause, which reaches two different sentences. Each
		// marker below can be produced by exactly one of them: the host line's clause always
		// ends at the closing paren, and the fleet line's is preceded by its own lead-in. A
		// port that threaded the alias into one and not the other fails exactly one row.
		{"the multi-instance clause on the HOST line", "consulted no other, and this run read the `secondary` instance ONLY — with more than one instance configured, an absence here is also explainable by the scope living on another instance, so it is NOT an absence from the fleet)"},
		{"the multi-instance clause in the recall FLEET sentence", "NOT A FACT ABOUT THE FLEET — the store is read through a PER-HOST CACHE, only as fresh as its last sync; this run read THIS machine's disk and consulted no other, and this run read the `secondary` instance ONLY"},
		// 🔴 AND THE NEGATIVE HALF, WHICH IS THE COMPATIBILITY GUARANTEE ITSELF. A host line
		// with NO clause ends `consulted no other)`; with one it ends `from the fleet)`. A
		// port that added the clause unconditionally would produce ZERO of these and fail
		// here — which is a claim the ~59 unlabelled rows above also make, in bytes, but
		// which nothing NAMED until this row.
		{"a host line with NO instance clause, which is every single-instance host and the pod", "consulted no other)"},
		// 🔴 THE NUANCE-CEILING BADGE, PINNED AS BOTH SIDES OF ITS BOUNDARY — and the SILENT
		// row is the load-bearing half. The badge fires on `BulletCount >
		// NuanceBulletCeiling`; a world holding only the loud side cannot see a mutant that
		// changed `>` to `>=`, or the ceiling from 30 to 29, because the loud row goes on
		// rendering exactly as before. Only an entry sitting AT the ceiling and rendering
		// NOTHING can see those, which is why the fixture world holds `at-ceiling` beside
		// `over-ceiling` one bullet apart.
		//
		// ⚠ THE PRECEDING SENTENCE IS ABOUT THE WORLD, NOT ABOUT THESE TWO ROWS — see the
		// note on the position row below for what this ledger can and cannot fail on. These
		// rows pin that the fixture KEEPS both sides of the boundary; the Go renderer's own
		// agreement with the oracle is measured by the byte comparison.
		//
		// 🔴 BOTH ARE WHOLE LINES WITH THEIR OWN NEWLINES ON BOTH SIDES, NOT SUBSTRINGS, AND
		// THAT IS THE TRAP THIS FILE ALREADY DOCUMENTS ONE ROW OF. `  at-ceiling     30
		// nuance   public` is a PREFIX of the same row with a badge appended, so a bare
		// substring pin is satisfied by the very mutant it exists to catch — the identical
		// shape that let an always-plural `🔗 1 refs` mutant survive against `🔗 1 ref`.
		// Delimiting both ends makes the absence of a badge assertable.
		//
		// ⚠ AND THE CEILING IS SPELLED IN THE EXPECTED BYTES RATHER THAN INTERPOLATED FROM
		// [NuanceBulletCeiling], deliberately, inverting the rule the renderer follows. The
		// renderer interpolates so the printed bar cannot drift from the predicate; this
		// ledger is the differential record of what the ORACLE produced, so a literal is
		// what makes moving the constant in Go alone go red here instead of silently
		// re-deriving the new answer on both sides of the comparison.
		{"the nuance-ceiling badge firing one bullet OVER the ceiling, as a whole line",
			"\n  over-ceiling    31 nuance   public   ⚠ OVER 30 nuance — prune or split\n"},
		{"an entry AT the ceiling rendering NO badge, which is the boundary's silent half",
			"\n  at-ceiling      30 nuance   public\n"},
		// 🔴 THE BADGE'S POSITION — AND READ WHAT THIS ROW DOES AND DOES NOT DO, BECAUSE AN
		// EARLIER WORDING CLAIMED THE KILL FOR IT AND THAT WAS WRONG. A mutant moving the
		// emitter to the FRONT of the run originally SURVIVED, and what was missing was the
		// fixture ENTRY: both other bulky entries carry a single badge, so a one-badge run
		// renders identically wherever the append happens. Adding `mixed-ceiling` — over the
		// ceiling AND declaring open bullets AND carrying `refs:` — is what made the position
		// observable, and the guard that now KILLS that mutant is the byte comparison in
		// `TestTheRenderedBytesMatchTheORACLEOverShapesTheCorpusCannotSend`, not this ledger.
		//
		// ⚠ SO WHAT IS THIS ROW FOR? This ledger reads the fixture's STORED ORACLE BYTES, so it
		// is structurally blind to any Go-side mutant — measured: neither the position mutant
		// nor `>`→`>=` makes THIS test fail. What it uniquely catches is the fixture LOSING
		// that coverage: an entry quietly dropped, or a ceiling changed on the PYTHON side and
		// laundered through a regeneration, which would move these bytes while both renderers
		// still agreed with each other. That is a different claim from the byte comparison's,
		// and it is the one the covered-set-cannot-shrink rule is about.
		//
		// ⚠ IT ALSO PINS THAT THE COUNT IS EVERY BULLET AND NOT THE UNDECLARED ONES: the entry
		// holds 2 `OPEN:` bullets among 31, and the row reads `31 nuance`, so a reader that
		// counted only unmarked bullets would print 29 and render no badge at all.
		{"the size badge's POSITION — last in the run, after OPEN and after refs",
			"\n  mixed-ceiling   31 nuance   public   🔴 2 OPEN   🔗 1 ref   ⚠ OVER 30 nuance — prune or split\n"},
		// 🔴 THE PER-BULLET CITATION TOKEN, AND THIS BLOCK IS THE CLOSING CONDITION
		// `store.JournalBullet.CitationID`'s own comment DECLARED: "a
		// `reader_fixtures.json` row carrying `[cb:`". Before this change the derivation
		// existed and no surface printed it, so every guard over it was a contract pin over
		// a dead payload.
		//
		// 🔴 EVERY ROW IS A WHOLE LINE, FOR THE REASON THE TWO CEILING ROWS ABOVE ARE. A
		// substring pin is satisfied by the mutant it exists to catch — and the token makes
		// that sharper rather than softer, because an ANNOTATED line CONTAINS the
		// unannotated one.
		//
		// ⚠ WHICH MEANS **FOUR** ROWS ALREADY IN THIS LIST SILENTLY BECAME PREFIXES, NOT
		// TWO — AN EARLIER DRAFT OF THIS PARAGRAPH SAID TWO AND NAMED ONLY THE REQUIREMENT
		// ROWS. Re-derived over the fixture's own rendered lines, counting occurrences that
		// END the line, at `d7e1fec8` -> `902be517`:
		//
		//	`- OPEN: (operator) the listing should carry a per-row freshness stamp`   6/6 -> 0/6
		//	`- OPEN: the archive should keep its original timestamps`                 6/6 -> 0/6
		//	`" [cairn: fixture-actor/sess-0000000000000001]"`                        25/25 -> 9/25
		//	`" [cairn: other-actor/sess-0000000000000002]"`                           6/6 -> 0/6
		//
		// Each row's own claim — "this provenance renders in a body", "a trailer renders" —
		// is untouched and still true, so none is rewritten. What had to move is the
		// COVERAGE: the declared mitigation was "the rows below pin the same section's
		// lines END TO END, token included", and measured against the rows below it covered
		// only TWO of the four. `- OPEN: the archive …` is covered by the requirements row;
		// `fixture-actor` by the twice-written-bullet pair. `(operator) the listing …` and
		// `other-actor` were covered by NOTHING, so two rows are added below for them —
		// the covered set may not shrink, and the `other-actor` row is the one whose whole
		// point is that one spelling cannot cover.
		{"a `## Pointers` row carrying a citation token — THE SCOPE DECISION, which is " +
			"every surfaced section and not only nuance",
			"\n      - `docs/marked-three.md` [cb:63b7f79b]\n"},
		{"a `## Requirements` row carrying one, as a whole line",
			"\n      - OPEN: the archive should keep its original timestamps [cb:ca0cfc2b]\n"},
		// 🔴 THE TWO ROWS THAT PUT BACK THE END-OF-LINE POSITION THE TOKEN TOOK AWAY, and
		// they are here because the paragraph above MEASURED the mitigation short rather
		// than assuming it sufficient. Each re-pins, END TO END, a line whose substring row
		// earlier in this list stopped reaching the line's end at this change.
		//
		// ⚠ THE SECOND ONE IS THE LOAD-BEARING HALF. The `other-actor` substring row exists
		// precisely because "a renderer printing a constant where the actor goes agrees with
		// itself on one" — a SECOND actor is the only thing that can see it — and it was the
		// one row left with no end-to-end replacement. A whole-line pin on the second
		// actor's line also makes it the only row here that would fail if the trailer and
		// the token were emitted in the WRONG ORDER on a non-`fixture-actor` bullet.
		{"a requirement's OPERATOR provenance as a whole line, token included — the " +
			"end-of-line position its substring row above lost",
			"\n      - OPEN: (operator) the listing should carry a per-row freshness stamp " +
				"[cb:7cb03866]\n"},
		{"a SECOND actor's attribution trailer as a whole line, with the token after it — " +
			"the one weakened row nothing else re-covers",
			"\n      - 2000-01-07: an ordinary bullet that declares nothing. " +
				"[cairn: other-actor/sess-0000000000000002] [cb:738a8413]\n"},
		// 🔴 THE FENCE RULE, ON THE READ SURFACE, AS AN ABSENCE. The body renders VERBATIM,
		// fence markers and all, so this dash line is PRESENT; what makes it sample text
		// rather than a bullet is that it carries no token. Delimiting both ends is what
		// makes the absence assertable — `…not a bullet` is a prefix of `…not a bullet
		// [cb:xxxxxxxx]`, so a bare substring would pass against an annotator that had
		// stopped skipping fences. This is the one row in the list that fails if the
		// annotation got WIDER.
		{"a dash line INSIDE A FENCE, rendered in full and carrying NO token",
			"\n      - this is sample text inside a fence, not a bullet\n"},
		// 🔴 TWO BYTE-IDENTICAL OPENING LINES, TWO DIFFERENT IDS — and that is the contract
		// rather than a collision. `marked-three` carries the same opening line under
		// `## Nuance / work-history` and under `## Requirements`; the nuance one has a
		// CONTINUATION line and the requirements one does not, and the id is `sha256` over
		// the WHOLE bullet (`Lines` joined with "\n"), never over its opening line. So these
		// two rows pin the claim `JournalBullet.Lines`' own comment makes — a real bullet is
		// WRAPPED PROSE — in rendered bytes, which no other row in this list can do.
		//
		// ⚠ AND THEY ARE THE CONTROL AGAINST AN ANNOTATOR THAT HASHED ONLY `Lines[0]`: that
		// mutant renders ONE id on both lines, so the pair fails while every other row here
		// stays green.
		{"the nuance copy of a twice-written bullet, with the id of the WRAPPED bullet",
			"\n      - 2000-01-02: OPEN: the retry budget is still unbounded. " +
				"[cairn: fixture-actor/sess-0000000000000001] [cb:8a904c04]\n"},
		{"the requirements copy of the SAME opening line, with a DIFFERENT id",
			"\n      - 2000-01-02: OPEN: the retry budget is still unbounded. " +
				"[cairn: fixture-actor/sess-0000000000000001] [cb:2536180a]\n"},
		// The prose section's honest zero, as a whole line: `## What it is` is prose, it
		// opens no bullet, and it therefore carries no token. Without this a renderer that
		// annotated EVERY body line would satisfy all five rows above.
		{"a `## What it is` prose line, which carries no token because it opens no bullet",
			"\n      The entry that carries every openness population.\n"},
	} {
		if !strings.Contains(rendered, row.marker) {
			t.Errorf("no fixture case renders %s (looked for %q). The fixture's whole value "+
				"is covering what the HTTP corpus cannot send; a branch that dropped out of "+
				"it is a branch nothing measures.", row.branch, row.marker)
		}
	}
}

func TestTheSERVERSRendererNeverAddsTheInstanceClause(t *testing.T) {
	// 🔴 THIS IS WHAT STOPS `Reader` DROPPING OUT OF THE MEASUREMENT. The fixture replay above
	// calls `Recall`/`Search` + `RenderText` directly, because a row carrying an alias cannot
	// be replayed through `Reader` — `Reader` is the POD's renderer and a pod serves exactly
	// ONE store, so it has no instance to name. That is a real property and not an accident of
	// this test file, so it is pinned here: for the same report, the pod's bytes must be the
	// NO-INSTANCE bytes, not merely "some bytes".
	//
	// ⚠ IT IS AN INVARIANT GUARD, NOT REGRESSION COVERAGE. No defect ever made `Reader` emit
	// the clause; the hazard it closes is a future `Reader` field or a default that quietly
	// starts supplying one, which would make every pod response claim a routing this
	// deployment does not have.
	fx := loadFixture(t)
	root := buildFixtureStore(t, fx)
	renderer := Reader{Host: func() string { return fx.Host }}

	for _, scope := range []string{"alpha-notes", "ghost-void"} {
		opts := RecallOptions{Scope: scope, Limit: DefaultEntryLimit, Mode: DefaultMode, Page: 1}
		pod, err := renderer.Recall(root, opts, store.Unrestricted())
		if err != nil {
			t.Fatal(err)
		}
		rep, err := Recall(root, opts, store.Unrestricted())
		if err != nil {
			t.Fatal(err)
		}
		if pod.Text != rep.RenderText(fx.Host, nil, "") {
			t.Fatalf("%s: the pod's renderer must produce the NO-INSTANCE bytes", scope)
		}
		// And the control that says the comparison above can tell the two apart at all: with
		// an alias the bytes MOVE. Without this, a renderer that ignored the parameter
		// entirely would pass the assertion above.
		if pod.Text == rep.RenderText(fx.Host, nil, "secondary") {
			t.Fatalf("%s: naming an instance must change the rendered bytes, or this test "+
				"cannot see the difference it is asserting", scope)
		}
	}

	// The search half, and `ghost-void` is the row that carries BOTH interpolations.
	sopts := SearchOptions{Scope: "ghost-void", Query: "lease", Context: ContextBullet,
		Threshold: DefaultThreshold, MaxHits: DefaultMaxHits}
	pod, err := renderer.Search(root, sopts, store.Unrestricted())
	if err != nil {
		t.Fatal(err)
	}
	sr, err := Search(root, sopts, store.Unrestricted())
	if err != nil {
		t.Fatal(err)
	}
	if pod.Text != sr.RenderText(fx.Host, nil, "") {
		t.Fatal("the pod's search renderer must produce the NO-INSTANCE bytes")
	}
	if pod.Text == sr.RenderText(fx.Host, nil, "secondary") {
		t.Fatal("naming an instance must change the searched bytes too")
	}
	// 🔴 BOTH SENTENCES, COUNTED. `scope-absent` prints the host line AND the fleet line, and
	// a port that threaded the alias into one of them would still move the bytes above. Two
	// occurrences is the claim; one would pass a `Contains` check.
	named := sr.RenderText(fx.Host, nil, "secondary")
	if got := strings.Count(named, "this run read the `secondary` instance ONLY"); got != 2 {
		t.Fatalf("the clause must reach BOTH the host line and the fleet sentence: found %d", got)
	}
}
