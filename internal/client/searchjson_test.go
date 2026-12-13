package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// `search --json`. Every expectation is a LITERAL the fixture put there — a line number counted
// off the fixture text, a session id written into its trailer, a score computed by hand from the
// query — and never a value read back out of the implementation under test.

// gearboxEntry declares a KNOWN sensitivity and carries an attribution trailer on its one
// bullet, which is line 17 of the file (counted: 5 front-matter lines, then the three sections).
const gearboxEntry = "---\nservice: gearbox\nscope: beta-notes\nsensitivity: personal\n---\n\n" +
	"## What it is\n\nThe gearbox.\n\n## Pointers\n\n- none\n\n" +
	"## Nuance / work-history\n\n" +
	"- 2000-04-02: conclusion: the flywheel stalls under load. [cairn: ops-bot/ses-k4m9]\n"

// clutchEntry declares a sensitivity the schema does NOT know, so the fold overrides it to the
// fail-safe default — yet the file DID declare one. Its bullet is line 13.
const clutchEntry = "---\nservice: clutch\nscope: beta-notes\nsensitivity: top-secret\n---\n\n" +
	"## What it is\n\nThe clutch.\n\n" +
	"## Nuance / work-history\n\n" +
	"- 2000-04-03: the clutch plate glazes when slipped.\n"

func seedSearchFixtures(t *testing.T, home string) {
	t.Helper()
	dir := filepath.Join(home, ".cache", "subsystem-store", "beta-notes")
	for name, body := range map[string]string{"gearbox.md": gearboxEntry, "clutch.md": clutchEntry} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// decodeOnly is `decode` plus the "nothing else on stdout" half of the contract: after the one
// document there may be whitespace and nothing more.
func decodeOnly(t *testing.T, stdout string) map[string]any {
	t.Helper()
	doc := decode(t, stdout)
	dec := json.NewDecoder(strings.NewReader(stdout))
	var first any
	if err := dec.Decode(&first); err != nil {
		t.Fatal(err)
	}
	var rest any
	if err := dec.Decode(&rest); err == nil {
		t.Fatalf("stdout holds MORE than one JSON value; the second is %v\n%s", rest, stdout)
	}
	tail := stdout[dec.InputOffset():]
	if strings.TrimSpace(tail) != "" {
		t.Fatalf("stdout carries text after the document: %q", tail)
	}
	return doc
}

// sameJSON compares a decoded value against a LITERAL JSON text, key set included.
func sameJSON(t *testing.T, what string, got any, wantJSON string) {
	t.Helper()
	var want any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatalf("bad literal for %s: %v", what, err)
	}
	gotBytes, _ := json.Marshal(got)
	var gotNorm any
	_ = json.Unmarshal(gotBytes, &gotNorm)
	if !reflect.DeepEqual(gotNorm, want) {
		t.Fatalf("%s:\n got  %s\n want %s", what, gotBytes, wantJSON)
	}
}

func hunksOf(t *testing.T, doc map[string]any) []any {
	t.Helper()
	hunks, ok := doc["hunks"].([]any)
	if !ok {
		t.Fatalf("hunks is not an array: %#v", doc["hunks"])
	}
	return hunks
}

// searchKeys is the WHOLE top-level key set, sorted: the contract fields plus `schema`/`verb`.
var searchKeys = []string{
	"entries_searched", "hunks", "hunks_total", "malformed", "malformed_elsewhere", "query", "schema",
	"scope", "served_from", "state_detail", "status", "threshold", "verb",
}

func TestSearchJSONHitCarriesTheContractFieldsAndTheHunk(t *testing.T) {
	home, _ := ledgerHost(t)
	seedSearchFixtures(t, home)

	// "flywheel stalls quokka": two of three query tokens match exactly and the third matches
	// nothing, so the coverage score is 2/3 — printed 0.67, clearing the 0.60 default.
	code, stdout, stderr := runCLI(t, "search", "flywheel stalls quokka", "--scope", "beta-notes",
		"--no-sync", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d, want 0\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	if got := keysOf(doc); !slices.Equal(got, searchKeys) {
		t.Fatalf("top-level keys:\n got  %v\n want %v", got, searchKeys)
	}
	for k, want := range map[string]string{
		"status": "search-hit", "scope": "beta-notes", "query": "flywheel stalls quokka",
		"threshold": "0.6", "served_from": "cache", "entries_searched": "3", "hunks_total": "1",
		"schema": "1", "verb": "search",
	} {
		if got := jsonString(doc[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	hunks := hunksOf(t, doc)
	if len(hunks) != 1 {
		t.Fatalf("want exactly the gearbox hunk, got %d: %v", len(hunks), hunks)
	}
	sameJSON(t, "the hit hunk", hunks[0], `{
		"entry": "beta-notes/gearbox",
		"heading": "Nuance / work-history",
		"path": "beta-notes/gearbox.md",
		"line_start": 17, "line_end": 17,
		"score": 0.67,
		"kind": "line",
		"sensitivity": "personal",
		"sensitivity_declared": true,
		"declared_sensitivity": "",
		"text": "- 2000-04-02: conclusion: the flywheel stalls under load. [cairn: ops-bot/ses-k4m9]",
		"session": "ses-k4m9"
	}`)
}

func TestSearchJSONNoHitIsADocumentNotAnEmptyStdout(t *testing.T) {
	home, _ := ledgerHost(t)
	seedSearchFixtures(t, home)

	textCode, _, _ := runCLI(t, "search", "zygomorphic quokka", "--scope", "beta-notes", "--no-sync")
	code, stdout, stderr := runCLI(t, "search", "zygomorphic quokka", "--scope", "beta-notes",
		"--no-sync", "--json")
	if code != textCode || code != ExitOK {
		t.Fatalf("--json exited %d, text %d; a no-match exits 0 in both\n%s", code, textCode, stderr)
	}
	doc := decodeOnly(t, stdout)
	for k, want := range map[string]string{
		"status": "search-no-match", "scope": "beta-notes", "entries_searched": "3",
		"hunks_total": "0", "hunks": "[]", "served_from": "cache",
	} {
		if got := jsonString(doc[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestSearchJSONSaysWhenTheSensitivityWasDefaultedRatherThanDeclared(t *testing.T) {
	home, _ := ledgerHost(t)
	seedSearchFixtures(t, home)

	// Entry `two` (seeded by ledgerHost) writes NO `sensitivity:`; its nuance bullet is line 16.
	_, stdout, stderr := runCLI(t, "search", "synthetic", "--scope", "beta-notes", "--no-sync", "--json")
	hunks := hunksOf(t, decodeOnly(t, stdout))
	var bullet any
	for _, h := range hunks {
		if m := h.(map[string]any); jsonString(m["line_start"]) == "16" {
			bullet = m
		}
	}
	if bullet == nil {
		t.Fatalf("no hunk at beta-notes/two.md:16 in %v\n%s", hunks, stderr)
	}
	sameJSON(t, "the undeclared-sensitivity hunk", bullet, `{
		"entry": "beta-notes/two",
		"heading": "Nuance / work-history",
		"path": "beta-notes/two.md",
		"line_start": 16, "line_end": 16,
		"score": 1,
		"kind": "line",
		"sensitivity": "client-confidential",
		"sensitivity_declared": false,
		"declared_sensitivity": "",
		"text": "- 2000-01-01: synthetic."
	}`)

	// The control the pair needs: an UNKNOWN declared marker folds to the SAME label, so a
	// mutant deriving `sensitivity_declared` from "label != default" goes red here.
	_, stdout, _ = runCLI(t, "search", "clutch plate glazes", "--scope", "beta-notes", "--no-sync", "--json")
	hunks = hunksOf(t, decodeOnly(t, stdout))
	if len(hunks) != 1 {
		t.Fatalf("want the one clutch hunk, got %v", hunks)
	}
	h := hunks[0].(map[string]any)
	for k, want := range map[string]string{
		"entry": "beta-notes/clutch", "line_start": "13", "sensitivity": "client-confidential",
		"sensitivity_declared": "true", "declared_sensitivity": "top-secret",
	} {
		if got := jsonString(h[k]); got != want {
			t.Errorf("clutch hunk %s = %q, want %q", k, got, want)
		}
	}
}

// The consumer's exact call shape: `--repo <path> -- <query>`. The repo fixture is the
// `alpha-notes` worktree ledgerHost creates, and that scope holds entry `one` with "synthetic" on
// lines 8 and 16.
func TestSearchJSONByRepoWithDoubleDashIsTheConsumersCall(t *testing.T) {
	home, _ := ledgerHost(t)
	repo := filepath.Join(home, "repos", "alpha-notes")
	code, stdout, stderr := runCLI(t, "search", "--json", "--repo", repo, "--no-sync", "--", "synthetic")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	for k, want := range map[string]string{
		"status": "search-hit", "scope": "alpha-notes", "query": "synthetic",
		"entries_searched": "1", "hunks_total": "2",
	} {
		if got := jsonString(doc[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	var at []string
	for _, h := range hunksOf(t, doc) {
		m := h.(map[string]any)
		at = append(at, jsonString(m["path"])+":"+jsonString(m["line_start"]))
	}
	if !slices.Equal(at, []string{"alpha-notes/one.md:8", "alpha-notes/one.md:16"}) {
		t.Errorf("hunks at %v", at)
	}
}

// `--json` with `--all-scopes` is refused on BOTH host shapes, before anything is read. The
// unflagged control on each host answers, so the 2 is the refusal and not a broken fixture.
func TestSearchJSONRefusesAllScopes(t *testing.T) {
	for _, host := range []struct {
		name  string
		setup func(*testing.T)
	}{
		{"one instance", func(t *testing.T) { ledgerHost(t) }},
		{"two instances", func(t *testing.T) { twoInstanceHost(t) }},
	} {
		t.Run(host.name, func(t *testing.T) {
			host.setup(t)
			if code, _, stderr := runCLI(t, "search", "synthetic", "--all-scopes", "--no-sync"); code != ExitOK {
				t.Fatalf("control: text --all-scopes exited %d\n%s", code, stderr)
			}
			code, stdout, stderr := runCLI(t, "search", "synthetic", "--all-scopes", "--no-sync", "--json")
			if code != ExitUsage {
				t.Errorf("exit %d, want 2", code)
			}
			if stdout != "" {
				t.Errorf("a refusal printed on stdout: %q", stdout)
			}
			if !strings.Contains(stderr, "search --json cannot combine with --all-scopes") {
				t.Errorf("stderr does not say why: %q", stderr)
			}
		})
	}
}

func TestSearchJSONPrintsNothingWhenNoCacheCouldBeRead(t *testing.T) {
	ledgerHost(t)
	empty := t.TempDir()
	code, stdout, stderr := runCLI(t, "--cache", empty, "search", "synthetic", "--scope", "beta-notes",
		"--no-sync", "--json")
	if code != ExitUnreachableNoCache {
		t.Fatalf("exit %d, want %d\n%s", code, ExitUnreachableNoCache, stderr)
	}
	if stdout != "" {
		t.Fatalf("no answer must mean an EMPTY stdout, got %q", stdout)
	}
	if !strings.Contains(stderr, "no cache") {
		t.Errorf("the banner stays on stderr: %q", stderr)
	}
}

func TestSearchJSONServedFromIsLiveOnlyForALiveRead(t *testing.T) {
	for _, c := range []struct {
		state State
		want  string
	}{
		{State{Name: StateLive}, "live"},
		{State{Name: StateCached}, "cache"},
	} {
		if got := servedFrom(c.state); got != c.want {
			t.Errorf("servedFrom(%q) = %q, want %q", c.state.Name, got, c.want)
		}
	}
}

func TestSearchHelpListsJSON(t *testing.T) {
	code, stdout, _ := runCLI(t, "search", "--help")
	if code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout, "\n  --json") {
		t.Errorf("--help does not list --json:\n%s", stdout)
	}
	if !strings.Contains(stdout, "prints NO document") {
		t.Errorf("--help does not state what an unanswered run prints:\n%s", stdout)
	}
}

// brokenEntry has front matter but no `service:`, so the loader rejects it.
const brokenEntry = "---\nscope: beta-notes\n---\nno service\n"

func writeEntry(t *testing.T, home, scope, name, body string) {
	t.Helper()
	p := filepath.Join(home, ".cache", "subsystem-store", scope, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A hit from a PARTLY malformed scope must say the scope was not fully read: exit 0 (the
// text form's code too), the hit, and the broken file in `malformed`.
func TestSearchJSONNamesTheBrokenEntryBesideAHit(t *testing.T) {
	home, _ := ledgerHost(t)
	seedSearchFixtures(t, home)
	writeEntry(t, home, "beta-notes", "broken.md", brokenEntry)

	code, stdout, stderr := runCLI(t, "search", "flywheel stalls quokka", "--scope", "beta-notes",
		"--no-sync", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d, want 0\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	if got := jsonString(doc["status"]); got != "search-hit" {
		t.Errorf("status = %q", got)
	}
	if got := len(hunksOf(t, doc)); got != 1 {
		t.Errorf("hunks = %d, want 1", got)
	}
	bad, _ := doc["malformed"].([]any)
	if len(bad) != 1 {
		t.Fatalf("malformed = %v, want exactly the broken file", doc["malformed"])
	}
	m := bad[0].(map[string]any)
	if got := keysOf(m); !slices.Equal(got, []string{"filename", "reason", "scope"}) {
		t.Errorf("malformed keys = %v", got)
	}
	if jsonString(m["scope"]) != "beta-notes" || jsonString(m["filename"]) != "broken.md" {
		t.Errorf("malformed[0] = %v, want beta-notes/broken.md", m)
	}
	if !strings.Contains(jsonString(m["reason"]), "service") {
		t.Errorf("the reason must name the missing `service`, got %q", m["reason"])
	}
	if got := jsonString(doc["malformed_elsewhere"]); got != "[]" {
		t.Errorf("malformed_elsewhere = %s, want []", got)
	}
}

// The store is unreachable (ledgerHost points CAIRN_URL at a closed port) and a cache exists:
// the answer comes from the cache, the banner says so on stderr, and the document says so too.
func TestSearchJSONFromACacheKeepsTheBannerOnStderr(t *testing.T) {
	ledgerHost(t)
	code, stdout, stderr := runCLI(t, "search", "synthetic", "--scope", "beta-notes", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	if got := jsonString(doc["served_from"]); got != "cache" {
		t.Errorf("served_from = %q, want cache", got)
	}
	if got := jsonString(doc["state_detail"]); !strings.Contains(got, "SERVED FROM CACHE") {
		t.Errorf("state_detail = %q, want the cached-read sentence", got)
	}
	if !strings.Contains(stderr, "SERVED FROM CACHE") {
		t.Errorf("the cache banner must reach stderr, got %q", stderr)
	}
}

// Every entry unreadable: exit 3 WITH a document (unlike exit 3 with none, which is an
// unreachable store with no cache), status search-unreadable, and a warning that points at the
// document rather than at stdout text that is not there.
func TestSearchJSONAllUnreadableExits3WithADocument(t *testing.T) {
	home, _ := ledgerHost(t)
	writeEntry(t, home, "alpha-notes", "one.md", brokenEntry)
	code, stdout, stderr := runCLI(t, "search", "synthetic", "--scope", "alpha-notes", "--no-sync", "--json")
	if code != 3 {
		t.Fatalf("exit %d, want 3\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	if got := jsonString(doc["status"]); got != "search-unreadable" {
		t.Errorf("status = %q", got)
	}
	bad, _ := doc["malformed"].([]any)
	if len(bad) != 1 || jsonString(bad[0].(map[string]any)["filename"]) != "one.md" {
		t.Errorf("malformed = %v, want alpha-notes/one.md", doc["malformed"])
	}
	if !strings.Contains(stderr, "Per-entry reasons are in the JSON document's `malformed` field") {
		t.Errorf("the warning must point at the document: %q", stderr)
	}
	if strings.Contains(stderr, "Per-entry reasons are on stdout") {
		t.Errorf("the warning claims stdout text that --json does not print: %q", stderr)
	}
}

// A live read end to end, against a fake pod that serves a one-entry snapshot holding
// `alpha-notes/one.md`. Both a hit and an ABSENT scope report served_from=live: the second is
// the case the `scope-empty` promotion renames, so it is what pins reading the state before it.
func TestSearchJSONLiveReadSaysLiveForAHitAndForAnAbsentScope(t *testing.T) {
	ledgerHost(t)
	body := "---\nservice: one\nscope: alpha-notes\n---\n\n## What it is\n\nsynthetic.\n"
	var served int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		w.Header().Set("X-Store-Entries", "1")
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(tinyArchive(t, "alpha-notes/one.md", body))
	}))
	defer srv.Close()
	t.Setenv("CAIRN_URL", srv.URL)

	code, stdout, stderr := runCLI(t, "search", "synthetic", "--scope", "alpha-notes", "--json")
	if code != ExitOK {
		t.Fatalf("hit: exit %d\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	for k, want := range map[string]string{"status": "search-hit", "served_from": "live", "hunks_total": "1"} {
		if got := jsonString(doc[k]); got != want {
			t.Errorf("hit: %s = %q, want %q", k, got, want)
		}
	}
	if got := jsonString(doc["state_detail"]); !strings.Contains(got, "fetched from "+srv.URL) {
		t.Errorf("hit: state_detail = %q", got)
	}

	// `beta-notes` is routed by ledgerHost's table but absent from the pod's snapshot.
	code, stdout, stderr = runCLI(t, "search", "synthetic", "--scope", "beta-notes", "--json")
	if code != ExitOK {
		t.Fatalf("absent: exit %d\n%s", code, stderr)
	}
	doc = decodeOnly(t, stdout)
	for k, want := range map[string]string{"status": "scope-absent", "served_from": "live"} {
		if got := jsonString(doc[k]); got != want {
			t.Errorf("absent scope: %s = %q, want %q", k, got, want)
		}
	}
	if served != 2 {
		t.Fatalf("control: the fake pod served %d requests, want 2 — otherwise nothing was live", served)
	}
}

// A bullet that wraps onto a continuation line is ONE hunk, and `text` keeps the line break
// and the continuation's own two-space indent byte for byte.
func TestSearchJSONMultiLineHunkKeepsTheBreakAndTheIndent(t *testing.T) {
	home, _ := ledgerHost(t)
	writeEntry(t, home, "beta-notes", "bearing.md", "---\nservice: bearing\nscope: beta-notes\n---\n\n"+
		"## Nuance / work-history\n\n"+
		"- 2000-04-04: the bearing race pits\n  under sustained vibration.\n")
	_, stdout, stderr := runCLI(t, "search", "bearing pits vibration", "--scope", "beta-notes", "--no-sync", "--json")
	hunks := hunksOf(t, decodeOnly(t, stdout))
	if len(hunks) != 1 {
		t.Fatalf("want the one bearing hunk, got %v\n%s", hunks, stderr)
	}
	h := hunks[0].(map[string]any)
	for k, want := range map[string]string{
		"path": "beta-notes/bearing.md", "line_start": "8", "line_end": "9",
		"text": "- 2000-04-04: the bearing race pits\n  under sustained vibration.",
	} {
		if got := jsonString(h[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}
