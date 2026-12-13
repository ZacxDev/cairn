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

var searchContractKeys = []string{
	"entries_searched", "hunks", "hunks_total", "query", "scope", "served_from", "status", "threshold",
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
	for _, k := range searchContractKeys {
		if _, ok := doc[k]; !ok {
			t.Errorf("contract field %q is missing; keys: %v", k, keysOf(doc))
		}
	}
	for k, want := range map[string]string{
		"status": "search-hit", "scope": "beta-notes", "query": "flywheel stalls quokka",
		"threshold": "0.6", "served_from": "cache", "entries_searched": "3", "hunks_total": "1",
		"schema": "1", "verb": "search", "exit": "0", "miss_hint": "",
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
		"session": "ses-k4m9",
		"sessions": ["ses-k4m9"],
		"instance": "personal"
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
		"hunks_total": "0", "hunks": "[]", "best_below": "",
		"miss_hint": "cairn log search 'zygomorphic quokka' --all-repos",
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
		"text": "- 2000-01-01: synthetic.",
		"sessions": [],
		"instance": "personal"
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

func TestSearchJSONAllScopesOnOneInstanceNamesEachHunksEntry(t *testing.T) {
	ledgerHost(t)
	code, stdout, stderr := runCLI(t, "search", "synthetic", "--all-scopes", "--no-sync", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	if got := jsonString(doc["all_scopes"]); got != "true" {
		t.Errorf("all_scopes = %q", got)
	}
	if got := toStrings(doc["scopes_searched"]); !slices.Equal(got, []string{"alpha-notes", "beta-notes"}) {
		t.Errorf("scopes_searched = %v", got)
	}
	entries := map[string]bool{}
	for _, h := range hunksOf(t, doc) {
		entries[jsonString(h.(map[string]any)["entry"])] = true
	}
	if !entries["alpha-notes/one"] || !entries["beta-notes/two"] {
		t.Errorf("every hunk names its own scope/entry; got %v", entries)
	}
}

func TestSearchJSONFanOutMergesEveryInstanceIntoOneDocument(t *testing.T) {
	twoInstanceHost(t)
	code, stdout, stderr := runCLI(t, "search", "synthetic", "--all-scopes", "--no-sync", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decodeOnly(t, stdout)
	got := map[string]string{}
	for _, h := range hunksOf(t, doc) {
		m := h.(map[string]any)
		got[jsonString(m["entry"])+"@"+jsonString(m["line_start"])] = jsonString(m["instance"])
	}
	sameJSON(t, "hunk -> instance", got, `{
		"alpha-notes/one@8": "personal", "alpha-notes/one@16": "personal",
		"gamma-notes/two@8": "secondary", "gamma-notes/two@16": "secondary"
	}`)
	for k, want := range map[string]string{
		"status": "search-hit", "entries_searched": "2", "hunks_total": "4",
		"served_from": "cache", "unread_instances": "[]",
	} {
		if g := jsonString(doc[k]); g != want {
			t.Errorf("%s = %q, want %q", k, g, want)
		}
	}
	if n := len(doc["instances"].([]any)); n != 2 {
		t.Errorf("instances lists %d, want 2", n)
	}
}

func TestSearchJSONFanOutRefusesAFilterItCannotApply(t *testing.T) {
	twoInstanceHost(t)
	// Control: the same fan-out WITHOUT the filter answers, so the 2 below is the refusal and
	// not a broken fixture.
	if code, _, stderr := runCLI(t, "search", "synthetic", "--all-scopes", "--no-sync", "--json"); code != ExitOK {
		t.Fatalf("control: unfiltered fan-out exited %d\n%s", code, stderr)
	}
	for _, flag := range [][]string{{"--tag", "tooling"}, {"--ref-to", "gh:ZacxDev/cairn#7"}} {
		argv := append([]string{"search", "synthetic", "--all-scopes", "--no-sync", "--json"}, flag...)
		code, stdout, stderr := runCLI(t, argv...)
		if code != ExitUsage {
			t.Errorf("%v: exit %d, want 2", flag, code)
		}
		if strings.TrimSpace(stdout) != "" {
			t.Errorf("%v: a refusal printed a document: %q", flag, stdout)
		}
		if !strings.Contains(stderr, "cannot combine with --ref-to or --tag") {
			t.Errorf("%v: stderr does not say why: %q", flag, stderr)
		}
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
