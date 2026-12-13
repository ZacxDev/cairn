package client

import (
	"encoding/json"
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
	"entries_searched", "hunks", "hunks_total", "query", "schema", "scope", "served_from", "status",
	"threshold", "verb",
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
