package client

import (
	"archive/tar"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// PHASE 3a, CLIENT HALF (`claudedocs/plan-cairn-v1-phase3-slim-curated.md` §5.1, §5.3): the kind
// vocabulary (advisory), the OPEN:/RESOLVED freeze (refused), L2 citation pointers under
// recall/search, and the explicit L0 miss. The rules are `internal/write`'s and tested there;
// these tests pin the verbs' wiring, exit codes and printed contract.
//
// Fixture values are chosen so none can equal a constant an assertion names: session ids
// `ses-k4m9`/`ses-p2r7` (not a kind, not a status), counts 2 missing / 1 unknown / 5 new
// (pairwise distinct, none 0 or 1 on the totals a hard-coded mutant would print).

// policyEntry is a well-formed beta-notes entry whose nuance section is `journal`.
func policyEntry(service string, journal ...string) string {
	return "---\nservice: " + service + "\nscope: beta-notes\n---\n\n" +
		"## What it is\n\nA synthetic gadget.\n\n" +
		"## Nuance / work-history\n\n" + strings.Join(journal, "\n") + "\n"
}

// ---------------------------------------------------------------- validate --file: kinds

// TestValidateFileWarnsOnNewUnkindedBulletsAndCountsThemInJSON — item 1. RED at the base
// (origin/main `03827f8`): `--base` and `--json` are not validate flags there, so both runs
// refuse at 2; and the text run prints no kind warning.
func TestValidateFileWarnsOnNewUnkindedBulletsAndCountsThemInJSON(t *testing.T) {
	ledgerHost(t)
	base := draft(t, "base-copy", "kind-probe.md", policyEntry("kind-probe",
		"- 2000-01-01: legacy prose, grandfathered."))
	p := draft(t, "beta-notes", "kind-probe.md", policyEntry("kind-probe",
		"- 2000-02-05: decision: shard by tenant.",
		"- 2000-02-04: an untyped line.",
		"- 2000-02-03: another untyped line.",
		"- 2000-02-02: musing: not a kind.",
		"- 2000-02-01: gotcha: the probe lies.",
		"- 2000-01-01: legacy prose, grandfathered."))

	code, stdout, stderr := runCLI(t, "validate", "--file", p, "--base", base)
	if code != ExitOK {
		t.Fatalf("an advisory finding moved the exit code: %d\n%s", code, stderr)
	}
	wantHead := "cairn: " + p + ": kind (advisory): 3 of 5 new bullet(s) lead with no kind or an " +
		"unknown one — a new bullet should open with conclusion:|decision:|gotcha:|pointer:\n"
	if !strings.Contains(stderr, wantHead) {
		t.Fatalf("stderr lacks the kind warning\nwant: %q\ngot:  %q", wantHead, stderr)
	}
	for _, want := range []string{
		"cairn: " + p + ":   no kind: - 2000-02-04: an untyped line.\n",
		"cairn: " + p + ":   no kind: - 2000-02-03: another untyped line.\n",
		"cairn: " + p + ":   unknown kind 'musing': - 2000-02-02: musing: not a kind.\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q", want)
		}
	}
	if strings.Contains(stderr, "legacy prose") {
		t.Errorf("a bullet the base already holds was judged (grandfathering broken):\n%s", stderr)
	}
	if strings.Contains(stdout, "kind (advisory)") {
		t.Errorf("the kind warning belongs on stderr; stdout carried it:\n%s", stdout)
	}

	code, stdout, _ = runCLI(t, "validate", "--file", p, "--base", base, "--json")
	if code != ExitOK {
		t.Fatalf("--json: exit %d", code)
	}
	var doc struct {
		Schema   int    `json:"schema"`
		Verb     string `json:"verb"`
		Exit     int    `json:"exit"`
		Accepted bool   `json:"accepted"`
		Refusal  string `json:"refusal"`
		Base     struct{ Source, Path string }
		Kinds    struct {
			Enforcement string   `json:"enforcement"`
			Vocabulary  []string `json:"vocabulary"`
			NewBullets  int      `json:"new_bullets"`
			Missing     int      `json:"missing"`
			Unknown     int      `json:"unknown"`
			Findings    []struct{ Kind, Line string }
		}
		Markers struct {
			Added bool `json:"added"`
		}
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
	}
	if doc.Schema != 1 || doc.Verb != "validate" || doc.Exit != 0 || !doc.Accepted || doc.Refusal != "" {
		t.Errorf("verdict fields: %+v", doc)
	}
	if doc.Base.Source != "flag" || doc.Base.Path != base {
		t.Errorf("base = %+v, want source flag, path %s", doc.Base, base)
	}
	if doc.Kinds.Enforcement != "advisory" || doc.Kinds.NewBullets != 5 || doc.Kinds.Missing != 2 ||
		doc.Kinds.Unknown != 1 || len(doc.Kinds.Findings) != 3 {
		t.Errorf("kinds = %+v, want advisory, 5 new, 2 missing, 1 unknown, 3 findings", doc.Kinds)
	}
	if strings.Join(doc.Kinds.Vocabulary, ",") != "conclusion,decision,gotcha,pointer" {
		t.Errorf("vocabulary = %v", doc.Kinds.Vocabulary)
	}
	if doc.Markers.Added {
		t.Error("a marker-free draft reported markers.added")
	}
}

// TestValidateJSONAndBaseNeedAFile: neither flag means anything over a cached scope.
//
// ⚠ AN INVARIANT GUARD, NOT REGRESSION COVERAGE: it PASSES at the base too, where both flags
// are unknown to `validate` and the parser refuses them at 2. It pins that adding them did not
// make the cached-scope path silently accept and ignore them.
func TestValidateJSONAndBaseNeedAFile(t *testing.T) {
	ledgerHost(t)
	for _, argv := range [][]string{
		{"validate", "--scope", "beta-notes", "--no-sync", "--json"},
		{"validate", "--scope", "beta-notes", "--no-sync", "--base", "x.md"},
	} {
		if code, stdout, _ := runCLI(t, argv...); code != ExitUsage || stdout != "" {
			t.Errorf("%v: exit %d stdout %q, want 2 and nothing printed", argv, code, stdout)
		}
	}
}

// ---------------------------------------------------------------- validate --file: the freeze

// TestValidateFileRefusesANewlyAddedMarkerAndAllowsAFlip — item 2. RED at the base: every
// refusal row below exits 0 there (no freeze), and `--base` is not a flag.
func TestValidateFileRefusesANewlyAddedMarkerAndAllowsAFlip(t *testing.T) {
	ledgerHost(t)
	baseBody := policyEntry("freeze-probe",
		"- 2000-01-03: OPEN: the drain hook races the reaper.",
		"- 2000-01-02: RESOLVED abc1234: the pager loop.",
		"- 2000-01-01: pointer: runbooks/freeze.md")
	base := draft(t, "base-copy", "freeze-probe.md", baseBody)
	rows := []struct {
		name string
		body string
		want int
	}{
		{"unchanged", baseBody, ExitOK},
		{"prose around the OPEN edited", policyEntry("freeze-probe",
			"- 2000-01-03: OPEN: the drain hook races the reaper on shutdown.",
			"- 2000-01-02: RESOLVED abc1234: the pager loop, fixed upstream.",
			"- 2000-01-01: pointer: runbooks/freeze.md"), ExitOK},
		{"OPEN flipped to RESOLVED", policyEntry("freeze-probe",
			"- 2000-01-03: RESOLVED 9a8b7c6: the drain hook races the reaper.",
			"- 2000-01-02: RESOLVED abc1234: the pager loop.",
			"- 2000-01-01: pointer: runbooks/freeze.md"), ExitOK},
		{"a new OPEN", policyEntry("freeze-probe",
			"- 2000-02-01: OPEN: a new chore.",
			"- 2000-01-03: OPEN: the drain hook races the reaper.",
			"- 2000-01-02: RESOLVED abc1234: the pager loop.",
			"- 2000-01-01: pointer: runbooks/freeze.md"), ExitCorrupt},
		{"a new RESOLVED", policyEntry("freeze-probe",
			"- 2000-02-01: RESOLVED 7654321: another closure.",
			"- 2000-01-03: OPEN: the drain hook races the reaper.",
			"- 2000-01-02: RESOLVED abc1234: the pager loop.",
			"- 2000-01-01: pointer: runbooks/freeze.md"), ExitCorrupt},
	}
	for _, r := range rows {
		p := draft(t, "beta-notes", "freeze-probe.md", r.body)
		code, _, stderr := runCLI(t, "validate", "--file", p, "--base", base)
		if code != r.want {
			t.Errorf("%s: exit %d, want %d\n%s", r.name, code, r.want, stderr)
		}
		refused := strings.Contains(stderr, "refused: this write ADDS an `OPEN:`/`RESOLVED` lifecycle marker")
		if refused != (r.want == ExitCorrupt) {
			t.Errorf("%s: refusal sentence present=%v, want %v\n%s", r.name, refused, r.want == ExitCorrupt, stderr)
		}
	}
}

// TestValidateFileJudgesAgainstTheCachedCopyWhenNoBaseIsGiven: the offline default base is the
// routed instance's cached copy. The SAME draft (it keeps the cached entry's OPEN) passes with
// the copy cached and is refused without it, which is the control that the cache is read.
func TestValidateFileJudgesAgainstTheCachedCopyWhenNoBaseIsGiven(t *testing.T) {
	home, _ := ledgerHost(t)
	body := policyEntry("cached-probe", "- 2000-01-03: OPEN: the drain hook races the reaper.")
	p := draft(t, "beta-notes", "cached-probe.md", body)
	if code, _, stderr := runCLI(t, "validate", "--file", p); code != ExitCorrupt {
		t.Fatalf("with no cached copy the OPEN is added: exit %d, want 5\n%s", code, stderr)
	}
	cached := filepath.Join(home, ".cache", "subsystem-store", "beta-notes", "cached-probe.md")
	if err := os.WriteFile(cached, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCLI(t, "validate", "--file", p, "--json"); code != ExitOK ||
		!strings.Contains(stdout, `"source": "cache"`) {
		t.Fatalf("with the copy cached: exit %d, want 0 and base source cache\n%s\n%s", code, stdout, stderr)
	}
}

// ---------------------------------------------------------------- the write verbs

// writeHost routes beta-notes to a fake pod and counts the requests that are not the snapshot.
// `snapshot` is served as `beta-notes/<ref>.md` when non-nil.
func writeHost(t *testing.T, ref string, snapshot []byte) (writes *atomic.Int32) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CAIRN_MIRROR_ROOT", "")
	writes = &atomic.Int32{}
	var tarball []byte
	if snapshot != nil {
		tarball = gzTar(t, func(tw *tar.Writer) {
			regular(tw, "beta-notes/"+ref+".md", snapshot, time.Unix(946684800, 0))
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/snapshot" {
			w.Header().Set("X-Store-Entries", "1")
			_, _ = w.Write(tarball)
			return
		}
		writes.Add(1)
		w.Header().Set("X-Store-Status", "replaced")
		w.Header().Set("ETag", `"0123456789abcdef"`)
		_, _ = w.Write([]byte("ok\n"))
	}))
	t.Cleanup(srv.Close)
	for _, old := range []string{"SUBSYSTEM_STORE_URL", "SUBSYSTEM_STORE_TOKEN"} {
		t.Setenv(old, "")
		os.Unsetenv(old)
	}
	t.Setenv("CAIRN_URL", srv.URL)
	t.Setenv("CAIRN_TOKEN", "t-synthetic")
	dir := configuredHost(t, filepath.Join(home, "config"))
	writeTable(t, dir, `{"beta-notes": "`+DefaultAlias+`"}`)
	return writes
}

// TestAppendRefusesAMarkerBeforeTheNetwork — item 2 at `append`. RED at the base: the marker
// append is SENT (writes=1) and exits 0. The kinded control proves the fake pod is reachable,
// so the zero is this guard and not a dead route.
func TestAppendRefusesAMarkerBeforeTheNetwork(t *testing.T) {
	writes := writeHost(t, "gearbox", nil)
	for _, text := range []string{"OPEN: a new chore", "RESOLVED 1234567: closed it"} {
		code, _, stderr := runCLI(t, "append", "--scope", "beta-notes", "--ref", "gearbox", "--session", "ses-w3v5", "--text", text)
		if code != ExitWriteRefused {
			t.Errorf("append %q: exit %d, want %d\n%s", text, code, ExitWriteRefused, stderr)
		}
		if !strings.Contains(stderr, "the write was never sent") {
			t.Errorf("append %q: the refusal does not say nothing was sent:\n%s", text, stderr)
		}
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("%d marker append(s) reached the pod", n)
	}
	// Positive control, and the advisory: an unkinded append is SENT, exits 0, and warns.
	code, _, stderr := runCLI(t, "append", "--scope", "beta-notes", "--ref", "gearbox", "--session", "ses-w3v5", "--text", "an untyped note")
	if code != ExitOK || writes.Load() != 1 {
		t.Fatalf("the control append: exit %d, writes %d; want 0 and 1\n%s", code, writes.Load(), stderr)
	}
	if !strings.Contains(stderr, "kind (advisory): 1 of 1 new bullet(s)") {
		t.Errorf("an unkinded append did not warn:\n%s", stderr)
	}
}

// TestPutAllowsAFlipAndRefusesAnAddedMarker — item 2 at `put`, against the base it derives its
// If-Match from. RED at the base: the added-marker put is sent and exits 0.
func TestPutAllowsAFlipAndRefusesAnAddedMarker(t *testing.T) {
	live := policyEntry("gearbox",
		"- 2000-01-03: OPEN: the drain hook races the reaper.",
		"- 2000-01-01: pointer: runbooks/gearbox.md")
	writes := writeHost(t, "gearbox", []byte(live))
	put := func(body string) (int, string) {
		f := filepath.Join(t.TempDir(), "gearbox.md")
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCLI(t, "put", "--scope", "beta-notes", "--ref", "gearbox", "--file", f)
		return code, stderr
	}
	code, stderr := put(policyEntry("gearbox",
		"- 2000-02-01: OPEN: a new chore.",
		"- 2000-01-03: OPEN: the drain hook races the reaper.",
		"- 2000-01-01: pointer: runbooks/gearbox.md"))
	if code != ExitWriteRefused || writes.Load() != 0 {
		t.Fatalf("an added OPEN: exit %d writes %d, want %d and 0\n%s", code, writes.Load(), ExitWriteRefused, stderr)
	}
	code, stderr = put(policyEntry("gearbox",
		"- 2000-01-03: RESOLVED 9a8b7c6: the drain hook races the reaper.",
		"- 2000-01-01: pointer: runbooks/gearbox.md"))
	if code != ExitOK || writes.Load() != 1 {
		t.Fatalf("the flip: exit %d writes %d, want 0 and 1\n%s", code, writes.Load(), stderr)
	}
}

// TestCreateRefusesAMarkerBeforeTheNetwork — item 2 at `create`, which has no base.
func TestCreateRefusesAMarkerBeforeTheNetwork(t *testing.T) {
	writes := writeHost(t, "gearbox", nil)
	f := filepath.Join(t.TempDir(), "fresh.md")
	if err := os.WriteFile(f, []byte(policyEntry("fresh", "- 2000-01-01: OPEN: a chore.")), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t, "create", "--scope", "beta-notes", "--ref", "fresh", "--file", f)
	if code != ExitWriteRefused || writes.Load() != 0 {
		t.Fatalf("exit %d writes %d, want %d and 0\n%s", code, writes.Load(), ExitWriteRefused, stderr)
	}
}

// ---------------------------------------------------------------- recall / search

// citedEntry carries two attributed bullets (distinct sessions) and one with no trailer.
const citedEntry = "---\nservice: gearbox\nscope: beta-notes\n---\n\n" +
	"## What it is\n\nThe gearbox.\n\n" +
	"## Nuance / work-history\n\n" +
	"- 2000-04-02: conclusion: the flywheel stalls under load. [cairn: ops-bot/ses-k4m9]\n" +
	"- 2000-04-01: decision: keep the clutch. [cairn: ops-bot/ses-p2r7]\n" +
	"- 2000-03-31: gotcha: this one carries no trailer.\n"

func seedCited(t *testing.T, home string) {
	t.Helper()
	p := filepath.Join(home, ".cache", "subsystem-store", "beta-notes", "gearbox.md")
	if err := os.WriteFile(p, []byte(citedEntry), 0o644); err != nil {
		t.Fatal(err)
	}
}

var cbToken = regexp.MustCompile(`\[cb:[0-9a-f]{8}\]`)

// TestRecallPrintsALogReadPointerPerCitedSession — item 3. RED at the base: no `L2 CITATIONS`
// block. Each pointer is tied to its bullet by the `[cb:…]` token the RENDERER printed on that
// bullet's line, read out of the output rather than recomputed here.
func TestRecallPrintsALogReadPointerPerCitedSession(t *testing.T) {
	home, _ := ledgerHost(t)
	seedCited(t, home)
	code, stdout, stderr := runCLI(t, "recall", "--scope", "beta-notes", "--ref", "gearbox", "--no-sync")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	tokenOn := func(fragment string) string {
		for _, line := range strings.Split(stdout, "\n") {
			if strings.Contains(line, fragment) && !strings.Contains(line, "cairn log read") {
				return cbToken.FindString(line)
			}
		}
		t.Fatalf("no body line carries %q:\n%s", fragment, stdout)
		return ""
	}
	k4, p2 := tokenOn("ses-k4m9"), tokenOn("ses-p2r7")
	if k4 == "" || p2 == "" || k4 == p2 {
		t.Fatalf("the renderer's tokens: %q %q", k4, p2)
	}
	for _, want := range []string{
		"\n  cairn log read ses-k4m9 --from 1   ← " + k4 + "\n",
		"\n  cairn log read ses-p2r7 --from 1   ← " + p2 + "\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks the pointer line %q\n%s", want, stdout)
		}
	}
	if n := strings.Count(stdout, "cairn log read "); n != 2 {
		t.Errorf("%d pointer lines, want 2 (the untrailered bullet gets none)", n)
	}
	if !strings.Contains(stdout, "not checked against the archive") {
		t.Error("the block does not say archive membership is unchecked")
	}
}

// TestSearchPointsAtTheSessionOfEachHunk — item 3 on `search`. The label is the location the
// hunk's own header printed, read back from the output.
func TestSearchPointsAtTheSessionOfEachHunk(t *testing.T) {
	home, _ := ledgerHost(t)
	seedCited(t, home)
	code, stdout, stderr := runCLI(t, "search", "flywheel stalls under load", "--scope", "beta-notes", "--no-sync")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	loc := regexp.MustCompile(`\((beta-notes/gearbox\.md:\d+)-\d+, `).FindStringSubmatch(stdout)
	if loc == nil {
		t.Fatalf("no hunk header for gearbox.md:\n%s", stdout)
	}
	if want := "\n  cairn log read ses-k4m9 --from 1   ← " + loc[1] + "\n"; !strings.Contains(stdout, want) {
		t.Fatalf("stdout lacks %q\n%s", want, stdout)
	}
}

// TestAnL0MissSaysSoAndNamesTheL2Search — item 4, the WHOLE line pinned. RED at the base: the
// line is absent. RED at 5477a18 too, for G4: the command there had no `--all-repos`. The hit row is the control that it is printed only on a miss.
func TestAnL0MissSaysSoAndNamesTheL2Search(t *testing.T) {
	home, _ := ledgerHost(t)
	seedCited(t, home)
	lastLine := func(s string) string {
		lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
		return lines[len(lines)-1]
	}
	_, stdout, _ := runCLI(t, "search", "zygomorphic quokka", "--scope", "beta-notes", "--no-sync")
	if got, want := lastLine(stdout), "no L0 entry matches; try L2: cairn log search 'zygomorphic quokka' --all-repos"; got != want {
		t.Errorf("search miss: last line %q, want %q", got, want)
	}
	_, stdout, _ = runCLI(t, "search", "it's absent", "--scope", "beta-notes", "--no-sync")
	if got, want := lastLine(stdout), `no L0 entry matches; try L2: cairn log search 'it'\''s absent' --all-repos`; got != want {
		t.Errorf("a quote in the query: last line %q, want %q", got, want)
	}
	_, stdout, _ = runCLI(t, "recall", "--scope", "beta-notes", "--ref", "no-such-gadget", "--no-sync")
	if got, want := lastLine(stdout), "no L0 entry matches; try L2: cairn log search 'no-such-gadget' --all-repos"; got != want {
		t.Errorf("recall ref miss: last line %q, want %q", got, want)
	}
	_, stdout, _ = runCLI(t, "search", "flywheel stalls under load", "--scope", "beta-notes", "--no-sync")
	if strings.Contains(stdout, "no L0 entry matches") {
		t.Errorf("a search HIT printed the miss line:\n%s", stdout)
	}
}
