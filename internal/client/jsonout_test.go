package client

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The machine-readable contracts: `recall --json`, `validate --file`, `associate` and
// `routes --json`. Consumers parse these (`README.md`, "Machine-readable output"), so every
// expectation below is a LITERAL — a key set, a value the fixture put there — and never a value
// read back out of the implementation under test.

// decode parses one JSON document from stdout, refusing an empty stdout: a document that never
// printed would otherwise decode as "no fields" and every absence assertion would pass.
func decode(t *testing.T, stdout string) map[string]any {
	t.Helper()
	if strings.TrimSpace(stdout) == "" {
		t.Fatal("stdout is EMPTY — no document was printed, so nothing below would be measured")
	}
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
	}
	return doc
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// widgetEntry is an entry with every surfaced section, an alias, a tag and a ref, so each
// field of the document carries a value the fixture chose and a mutant that hard-codes an
// empty one is visible.
const widgetEntry = "---\nservice: widget-api\nscope: beta-notes\naliases: [gizmo]\n" +
	"tags: [tooling]\nrefs: [gh:ZacxDev/cairn#7]\nsensitivity: personal\n---\n\n" +
	"## What it is\n\nThe widget API.\n\n## Pointers\n\n- `internal/widget/main.go`\n\n" +
	"## Nuance / work-history\n\n- 2000-01-01: OPEN: the retry loop.\n- 2000-01-02: settled.\n"

func seedWidget(t *testing.T, home string) {
	t.Helper()
	p := filepath.Join(home, ".cache", "subsystem-store", "beta-notes", "widget-api.md")
	if err := os.WriteFile(p, []byte(widgetEntry), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- B1: recall --json

var recallKeys = []string{
	"cache_root", "candidates", "citations", "entries", "exit", "instance", "known_scopes", "listing",
	"listing_page", "listing_pages", "listing_total", "malformed", "malformed_elsewhere", "miss_hint", "mode",
	"ref", "schema", "scope", "state", "state_detail", "status", "total_in_scope", "verb", "warning",
}

var entryKeys = []string{
	"bullet_count", "declared_sensitivity", "filename", "missing_sections", "mtime",
	"near_miss_count", "open_count", "refs", "sections", "sensitivity", "tags",
	"unverifiable_count",
	"ref",
}

func TestRecallJSONCarriesTheEntryTheTextDigestShows(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)

	code, stdout, stderr := runCLI(t, "recall", "--no-sync", "--scope", "beta-notes", "--ref", "gizmo", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d, want 0\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	if got := keysOf(doc); !slices.Equal(got, recallKeys) {
		t.Fatalf("top-level keys are the contract:\n got  %v\n want %v", got, recallKeys)
	}
	want := map[string]string{
		"schema": "1", "verb": "recall", "status": "recalled", "scope": "beta-notes",
		"instance": DefaultAlias, "ref": "gizmo", "exit": "0",
		"cache_root": filepath.Join(home, ".cache", "subsystem-store"),
	}
	for k, v := range want {
		if got := jsonString(doc[k]); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	entries, _ := doc["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("one entry recalled by alias, got %d: %v", len(entries), doc["entries"])
	}
	e := entries[0].(map[string]any)
	keys := append([]string{}, entryKeys...)
	sort.Strings(keys)
	if got := keysOf(e); !slices.Equal(got, keys) {
		t.Fatalf("entry keys are the contract:\n got  %v\n want %v", got, keys)
	}
	for k, v := range map[string]string{
		"ref": "widget-api", "filename": "widget-api.md", "sensitivity": "personal",
		"bullet_count": "2", "open_count": "1",
	} {
		if got := jsonString(e[k]); got != v {
			t.Errorf("entry %s = %q, want %q", k, got, v)
		}
	}
	sections := e["sections"].(map[string]any)
	if got := jsonString(sections["## What it is"]); !strings.Contains(got, "The widget API.") {
		t.Errorf("the `What it is` section is the body the file holds, got %q", got)
	}
	if got := jsonString(sections["## Pointers"]); !strings.Contains(got, "internal/widget/main.go") {
		t.Errorf("the `Pointers` section is the body the file holds, got %q", got)
	}
	if got := e["tags"].([]any); len(got) != 1 || got[0] != "tooling" {
		t.Errorf("tags = %v, want [tooling]", got)
	}
	if got := e["refs"].([]any); len(got) != 1 || got[0] != "gh:ZacxDev/cairn#7" {
		t.Errorf("refs = %v, want [gh:ZacxDev/cairn#7]", got)
	}
}

// The verdict and the exit code are the reader's, unchanged by `--json`. The non-zero case is a
// scope whose only entry is malformed (the reader exits 3 and names it); the zero case is an
// absent ref, which the reader answers at 0 with `ref-absent`.
func TestRecallJSONKeepsTheReadersVerdictAndExitCode(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)
	bad := filepath.Join(home, ".cache", "subsystem-store", "alpha-notes", "one.md")
	if err := os.WriteFile(bad, []byte("---\nscope: alpha-notes\n---\nno service\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	textCode, _, _ := runCLI(t, "recall", "--no-sync", "--scope", "alpha-notes")
	code, stdout, stderr := runCLI(t, "recall", "--no-sync", "--scope", "alpha-notes", "--json")
	if textCode == ExitOK {
		t.Fatal("control: an all-malformed scope must exit non-zero in TEXT form, or this test measures nothing")
	}
	if code != textCode {
		t.Fatalf("--json exited %d, the text form %d — the flag must not move the exit code", code, textCode)
	}
	doc := decode(t, stdout)
	if got := jsonString(doc["exit"]); got != strconv.Itoa(code) {
		t.Errorf("the document's exit = %q, the process exited %d", got, code)
	}
	if got := len(doc["malformed"].([]any)); got != 1 {
		t.Errorf("malformed lists %d file(s), want 1", got)
	}
	if w := jsonString(doc["warning"]); w == "" || !strings.Contains(stderr, w) {
		t.Errorf("the warning must be in the document AND on stderr: doc %q stderr %q", w, stderr)
	}

	code, stdout, _ = runCLI(t, "recall", "--no-sync", "--scope", "beta-notes", "--ref", "no-such-thing", "--json")
	doc = decode(t, stdout)
	if got := jsonString(doc["status"]); got != "ref-absent" {
		t.Errorf("status = %q, want ref-absent", got)
	}
	if entries := doc["entries"].([]any); len(entries) != 0 {
		t.Errorf("an absent ref recalls nothing, got %v", entries)
	}
	if jsonString(doc["exit"]) != strconv.Itoa(code) {
		t.Errorf("exit field %v, process %d", doc["exit"], code)
	}
}

// No answer, no document: a refusal before the reader ran prints nothing on stdout, so a
// consumer cannot mistake it for an empty answer.
func TestRecallJSONPrintsNoDocumentWhenItRefuses(t *testing.T) {
	ledgerHost(t)
	code, stdout, _ := runCLI(t, "recall", "--no-sync", "--scope", "ghost-scope", "--json")
	if code == ExitOK {
		t.Fatalf("an unroutable scope must refuse, got exit 0")
	}
	if strings.TrimSpace(stdout) != "" {
		t.Fatalf("a refusal printed a document: %q", stdout)
	}
}

func TestSearchDoesNotAcceptJSON(t *testing.T) {
	ledgerHost(t)
	if code, _, _ := runCLI(t, "search", "synthetic", "--no-sync", "--scope", "beta-notes", "--json"); code != ExitUsage {
		t.Fatalf("search --json is not part of the contract and must refuse at 2, got %d", code)
	}
}

// ---------------------------------------------------------------- B2: validate --file

func draft(t *testing.T, scope, name, body string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), scope)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// withoutOpenMarker is `body` with the fixture's one `OPEN:` declaration removed. Phase 3a
// FREEZES lifecycle markers, so a draft judged against NO base that declares one is now
// refused at 5; the tests below measure the scope and filename rules, not the freeze, so their
// drafts carry none.
func withoutOpenMarker(t *testing.T, body string) string {
	t.Helper()
	out := strings.Replace(body, "OPEN: the retry loop.", "the retry loop.", 1)
	if out == body {
		t.Fatal("the fixture no longer carries the `OPEN:` this helper removes")
	}
	return out
}

func TestValidateFileAcceptsADraftTheWritePathWouldAccept(t *testing.T) {
	ledgerHost(t)
	p := draft(t, "beta-notes", "widget-api.md", widgetEntry)
	// The draft keeps its `OPEN:` (the advisory below counts it), so it is judged against a
	// base that already declares it: an unchanged marker is not an ADDED one.
	base := draft(t, "base-copy", "widget-api.md", widgetEntry)
	code, stdout, stderr := runCLI(t, "validate", "--file", p, "--base", base)
	if code != ExitOK {
		t.Fatalf("exit %d, want 0\n%s", code, stderr)
	}
	if want := "cairn: " + p + ": 1 of 1 entry file(s) parse, 0 malformed"; !strings.Contains(stdout, want) {
		t.Fatalf("got %q, want a line containing %q", stdout, want)
	}
	// The advisories run too: the draft declares one OPEN bullet.
	if !strings.Contains(stdout, "1 declared `OPEN:`") {
		t.Errorf("the write-protocol advisories did not print:\n%s", stdout)
	}
}

func TestValidateFileRefusesADraftTheLoaderWouldReject(t *testing.T) {
	ledgerHost(t)
	p := draft(t, "beta-notes", "nameless.md", "---\nscope: beta-notes\n---\n\n## What it is\n\nx\n")
	code, stdout, stderr := runCLI(t, "validate", "--file", p)
	if code != ExitCorrupt {
		t.Fatalf("exit %d, want %d (malformed)\n%s", code, ExitCorrupt, stderr)
	}
	if !strings.Contains(stderr, "service:") {
		t.Errorf("the refusal must name the loader's reason (missing `service:`), got %q", stderr)
	}
	if !strings.Contains(stdout, "0 of 1 entry file(s) parse, 1 malformed") {
		t.Errorf("got %q", stdout)
	}
}

// 🔴 THE CASE THAT PROVES IT IS THE WRITE PATH'S PREDICATE AND NOT THE LOADER'S. The loader
// ACCEPTS an off-vocabulary tag (an entry carrying one still reads); `create`/`put` refuse it.
// A `validate --file` built on the loader alone would pass this draft and the write would then
// be refused — the drift this verb exists to remove.
func TestValidateFileRefusesAnOffVocabularyTagLikeCreateWould(t *testing.T) {
	ledgerHost(t)
	body := strings.Replace(widgetEntry, "tags: [tooling]", "tags: [not-a-vocabulary-term]", 1)
	p := draft(t, "beta-notes", "widget-api.md", body)
	code, _, stderr := runCLI(t, "validate", "--file", p)
	if code != ExitCorrupt {
		t.Fatalf("exit %d, want %d — create would refuse this tag\n%s", code, ExitCorrupt, stderr)
	}
	if !strings.Contains(stderr, "not-a-vocabulary-term") {
		t.Errorf("the refusal must name the tag, got %q", stderr)
	}
}

func TestValidateFileIsAUsageErrorForAMissingFile(t *testing.T) {
	ledgerHost(t)
	code, stdout, _ := runCLI(t, "validate", "--file", filepath.Join(t.TempDir(), "absent.md"))
	if code != ExitUsage {
		t.Fatalf("exit %d, want %d", code, ExitUsage)
	}
	if stdout != "" {
		t.Errorf("a missing file printed a verdict: %q", stdout)
	}
}

// The scope comes from the directory holding the draft unless `--scope` names one, and the
// loader's scope rule is what decides it: front matter naming a DIFFERENT scope is overridden,
// not honoured. Measured through the one observable that depends on the scope — nothing — so
// this pins only that a draft whose front-matter scope disagrees with its directory still parses.
func TestValidateFileTakesTheScopeFromItsDirectory(t *testing.T) {
	ledgerHost(t)
	body := strings.Replace(withoutOpenMarker(t, widgetEntry), "scope: beta-notes", "scope: elsewhere", 1)
	p := draft(t, "beta-notes", "widget-api.md", body)
	if code, _, stderr := runCLI(t, "validate", "--file", p); code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
}

// F1: `validate --file` vs the write path. Every expectation below was MEASURED against the
// real pod (`cairn-server` + `cairn create`, this branch, 2026-12-03) before it was written:
//
//	file           --ref        validate(no ref)  validate(--ref)  create --ref
//	draft.md       widget-api   5                 0                0 (201)
//	widget-api.md  other        0                 5                6 [entry-shape]
//	x.runbook.md   x            5                 0                0 (201)
//	x.process.md   x.process    0                 2                6 [bad-request] invalid path component
//	big.md (>1MiB) widget-big   5                 5                6 [bad-request] unreadable request body
func TestValidateFileWithRefJudgesUnderTheFilenameCreateUses(t *testing.T) {
	ledgerHost(t)
	body := strings.Replace(withoutOpenMarker(t, widgetEntry), "scope: beta-notes\n", "", 1)
	rows := []struct {
		file, ref      string
		noRef, withRef int
	}{
		{"draft.md", "widget-api", ExitCorrupt, ExitOK},
		{"widget-api.md", "other", ExitOK, ExitCorrupt},
	}
	for _, r := range rows {
		p := draft(t, "beta-notes", r.file, body)
		if code, _, stderr := runCLI(t, "validate", "--file", p); code != r.noRef {
			t.Errorf("%s without --ref: exit %d, want %d\n%s", r.file, code, r.noRef, stderr)
		}
		if code, _, stderr := runCLI(t, "validate", "--file", p, "--ref", r.ref); code != r.withRef {
			t.Errorf("%s --ref %s: exit %d, want %d\n%s", r.file, r.ref, code, r.withRef, stderr)
		}
	}
}

func TestValidateFileWithRefOnAKindQualifiedDraftName(t *testing.T) {
	ledgerHost(t)
	body := strings.Replace(strings.Replace(withoutOpenMarker(t, widgetEntry), "service: widget-api", "service: x", 1), "aliases: [gizmo]\n", "", 1)
	p := draft(t, "beta-notes", "x.runbook.md", body)
	if code, _, _ := runCLI(t, "validate", "--file", p); code != ExitCorrupt {
		t.Errorf("x.runbook.md without --ref: exit %d, want %d (`runbook` is not a kind)", code, ExitCorrupt)
	}
	if code, _, stderr := runCLI(t, "validate", "--file", p, "--ref", "x"); code != ExitOK {
		t.Errorf("x.runbook.md --ref x: exit %d, want 0 (create --ref x accepts it)\n%s", code, stderr)
	}
	// A dotted ref is not a path component the pod accepts: it refuses before the body.
	code, stdout, stderr := runCLI(t, "validate", "--file", p, "--ref", "x.runbook")
	if code != ExitUsage || stdout != "" || !strings.Contains(stderr, "not a path component") {
		t.Errorf("--ref x.runbook: exit %d stdout %q stderr %q; want 2 naming the path component", code, stdout, stderr)
	}
}

func TestValidateFileRefusesABodyOverTheStoresCapInBothModes(t *testing.T) {
	ledgerHost(t)
	big := widgetEntry + "- 2000-01-03: " + strings.Repeat("z", 1<<20) + "\n"
	p := draft(t, "beta-notes", "widget-api.md", big)
	for _, argv := range [][]string{{"validate", "--file", p}, {"validate", "--file", p, "--ref", "widget-api"}} {
		code, _, stderr := runCLI(t, argv...)
		if code != ExitCorrupt || !strings.Contains(stderr, "1048576-byte body") {
			t.Errorf("%v: exit %d stderr %q; want 5 naming the cap", argv, code, stderr)
		}
	}
	// The boundary itself: a body of exactly the cap is not refused for its size.
	exact := widgetEntry + strings.Repeat("\n", (1<<20)-len(widgetEntry))
	q := draft(t, "beta-notes", "widget-api.md", exact)
	if _, _, stderr := runCLI(t, "validate", "--file", q); strings.Contains(stderr, "byte body") {
		t.Errorf("a body of exactly the cap was refused for its size: %s", stderr)
	}
}

func TestValidateRefWithoutFileIsAUsageError(t *testing.T) {
	ledgerHost(t)
	if code, _, _ := runCLI(t, "validate", "--no-sync", "--scope", "beta-notes", "--ref", "x"); code != ExitUsage {
		t.Fatalf("exit %d, want 2", code)
	}
}

// ---------------------------------------------------------------- B3: associate

func pathList(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "paths.txt")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var associateKeys = []string{
	"ambiguous", "below_threshold", "cache_root", "considered_paths", "instance", "malformed",
	"matched", "min_paths", "schema", "scope", "state", "state_detail", "status", "unmatched_paths",
	"verb",
}

func TestAssociateNamesTheEntriesThePathsTouch(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)
	list := pathList(t, "internal/gizmo/handler.go", "docs/two.md", "", "README.md")

	code, stdout, stderr := runCLI(t, "associate", "--no-sync", "--scope", "beta-notes", "--paths-from", list, "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	if got := keysOf(doc); !slices.Equal(got, associateKeys) {
		t.Fatalf("keys are the contract:\n got  %v\n want %v", got, associateKeys)
	}
	if jsonString(doc["status"]) != "associated" {
		t.Errorf("status = %v, want associated", doc["status"])
	}
	if jsonString(doc["schema"]) != "1" || jsonString(doc["verb"]) != "associate" || jsonString(doc["min_paths"]) != "1" {
		t.Errorf("schema/verb/min_paths = %v/%v/%v", doc["schema"], doc["verb"], doc["min_paths"])
	}
	matched := doc["matched"].([]any)
	var refs []string
	for _, m := range matched {
		refs = append(refs, jsonString(m.(map[string]any)["ref"]))
	}
	sort.Strings(refs)
	// `gizmo` is widget-api's ALIAS, `two` is the seeded entry's slug (a filename stem).
	if want := []string{"two", "widget-api"}; !slices.Equal(refs, want) {
		t.Fatalf("matched = %v, want %v", refs, want)
	}
	if got := toStrings(doc["unmatched_paths"]); !slices.Equal(got, []string{"README.md"}) {
		t.Errorf("unmatched_paths = %v, want [README.md]", got)
	}
	// The blank line is skipped, not considered.
	if got := toStrings(doc["considered_paths"]); len(got) != 3 {
		t.Errorf("considered_paths = %v, want the three non-blank lines", got)
	}
}

func TestAssociateTextFormAndStdin(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)
	var out bytes.Buffer
	errFile, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()
	code := Run(Env{Stdout: &out, Stderr: errFile, Stdin: strings.NewReader("internal/gizmo/x.go\nnowhere/y.go\n"),
		Host: func() string { return "fixture-host-000000000000" }},
		[]string{"associate", "--no-sync", "--scope", "beta-notes", "--paths-from", "-"})
	if code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	if want := "widget-api\t1 path(s)\nunmatched\tnowhere/y.go\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

// `--min-paths` moves an entry named by fewer paths from `matched` to `below_threshold`.
func TestAssociateMinPathsIsTheBar(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)
	list := pathList(t, "internal/gizmo/a.go", "internal/gizmo/b.go", "docs/two.md")
	_, stdout, _ := runCLI(t, "associate", "--no-sync", "--scope", "beta-notes", "--paths-from", list, "--min-paths", "2", "--json")
	doc := decode(t, stdout)
	var matched, below []string
	for _, m := range doc["matched"].([]any) {
		matched = append(matched, jsonString(m.(map[string]any)["ref"]))
	}
	for _, m := range doc["below_threshold"].([]any) {
		below = append(below, jsonString(m.(map[string]any)["ref"]))
	}
	if !slices.Equal(matched, []string{"widget-api"}) || !slices.Equal(below, []string{"two"}) {
		t.Fatalf("matched %v below %v; want [widget-api] / [two]", matched, below)
	}
}

func TestAssociateRefusesABadBarAndAMissingPathList(t *testing.T) {
	ledgerHost(t)
	list := pathList(t, "a/b.go")
	for name, argv := range map[string][]string{
		"min-paths 0":     {"associate", "--no-sync", "--scope", "beta-notes", "--paths-from", list, "--min-paths", "0"},
		"no --paths-from": {"associate", "--no-sync", "--scope", "beta-notes"},
	} {
		code, stdout, _ := runCLI(t, argv...)
		if code == ExitOK {
			t.Errorf("%s: exit 0, must refuse", name)
		}
		if strings.TrimSpace(stdout) != "" {
			t.Errorf("%s: printed an answer: %q", name, stdout)
		}
	}
}

// F2: a scope the cache does not hold is `recall`'s answer — status `scope-absent`, exit 0
// — in a DOCUMENT, never a usage error with nothing on stdout and never an empty `matched`
// list that reads as "these paths touch nothing".
func TestAssociateOnAnUnknownScopeAnswersScopeAbsent(t *testing.T) {
	ledgerHost(t)
	list := pathList(t, "internal/gizmo/a.go")
	code, stdout, stderr := runCLI(t, "associate", "--no-sync", "--scope", "alpha-notes-typo", "--paths-from", list, "--json")
	if code != ExitOK {
		t.Fatalf("exit %d, want 0 (recall's convention for scope-absent)\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	if got := keysOf(doc); !slices.Equal(got, associateKeys) {
		t.Fatalf("a scope-absent answer carries the same keys:\n got  %v\n want %v", got, associateKeys)
	}
	if jsonString(doc["status"]) != "scope-absent" || jsonString(doc["scope"]) != "alpha-notes-typo" {
		t.Fatalf("status/scope = %v/%v", doc["status"], doc["scope"])
	}
	if n := len(doc["matched"].([]any)); n != 0 {
		t.Errorf("matched = %d, want 0", n)
	}
	if got := toStrings(doc["unmatched_paths"]); !slices.Equal(got, []string{"internal/gizmo/a.go"}) {
		t.Errorf("unmatched_paths = %v", got)
	}
	// And the text form says it in one line, not as an empty listing.
	code, stdout, _ = runCLI(t, "associate", "--no-sync", "--scope", "alpha-notes-typo", "--paths-from", list)
	if code != ExitOK || stdout != "scope-absent\talpha-notes-typo\n" {
		t.Fatalf("text form: exit %d stdout %q", code, stdout)
	}
}

// F3: the text form prints the below-threshold entries too.
func TestAssociateTextFormPrintsBelowThreshold(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)
	list := pathList(t, "internal/gizmo/a.go", "internal/gizmo/b.go", "docs/two.md")
	code, stdout, _ := runCLI(t, "associate", "--no-sync", "--scope", "beta-notes", "--paths-from", list, "--min-paths", "2")
	if code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	if want := "widget-api\t2 path(s)\nbelow-threshold\ttwo\t1 path(s)\n"; stdout != want {
		t.Fatalf("got %q, want %q", stdout, want)
	}
}

// A scope holding a malformed entry still answers for the entries that parsed, and exits 5 so
// a caller branching on the code knows the answer is partial.
func TestAssociateOverAMalformedEntryAnswersAndExitsFive(t *testing.T) {
	home, _ := ledgerHost(t)
	seedWidget(t, home)
	bad := filepath.Join(home, ".cache", "subsystem-store", "beta-notes", "broken.md")
	if err := os.WriteFile(bad, []byte("---\nscope: beta-notes\n---\nno service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runCLI(t, "associate", "--no-sync", "--scope", "beta-notes", "--paths-from", pathList(t, "internal/gizmo/a.go"), "--json")
	if code != ExitCorrupt {
		t.Fatalf("exit %d, want %d", code, ExitCorrupt)
	}
	doc := decode(t, stdout)
	if got := len(doc["malformed"].([]any)); got != 1 {
		t.Errorf("malformed lists %d, want 1", got)
	}
	if got := len(doc["matched"].([]any)); got != 1 {
		t.Errorf("the parsed entry must still match, got %d", got)
	}
}

// ---------------------------------------------------------------- B4: routes --json

func TestRoutesJSONNamesEveryInstancesCacheRootAndTheTable(t *testing.T) {
	home := twoInstanceHost(t)
	writeTable(t, filepath.Join(home, "config"), `{"alpha-notes": "`+DefaultAlias+`", "gamma-notes": "secondary"}`)

	code, stdout, stderr := runCLI(t, "routes", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	if got, want := keysOf(doc), []string{"instances", "multi_instance", "routes", "routes_source", "schema", "verb"}; !slices.Equal(got, want) {
		t.Fatalf("keys:\n got  %v\n want %v", got, want)
	}
	if doc["multi_instance"] != true {
		t.Errorf("two instances are multi_instance, got %v", doc["multi_instance"])
	}
	got := map[string]string{}
	for _, raw := range doc["instances"].([]any) {
		inst := raw.(map[string]any)
		got[jsonString(inst["alias"])] = jsonString(inst["cache_root"])
		if (jsonString(inst["alias"]) == DefaultAlias) != (inst["default"] == true) {
			t.Errorf("instance %v: default flag wrong", inst)
		}
	}
	want := map[string]string{
		DefaultAlias: filepath.Join(home, ".cache", "subsystem-store"),
		"secondary":  filepath.Join(home, ".cache", "subsystem-store-secondary"),
	}
	if len(got) != len(want) || got[DefaultAlias] != want[DefaultAlias] || got["secondary"] != want["secondary"] {
		t.Fatalf("instances = %v, want %v", got, want)
	}
	routes := doc["routes"].(map[string]any)
	if routes["gamma-notes"] != "secondary" || routes["alpha-notes"] != DefaultAlias || len(routes) != 2 {
		t.Errorf("routes = %v", routes)
	}
}

// No table is `null`, a different fact from an empty table.
func TestRoutesJSONSaysNullWhenNoTableIsConfigured(t *testing.T) {
	twoInstanceHost(t)
	_, stdout, _ := runCLI(t, "routes", "--json")
	doc := decode(t, stdout)
	if v, present := doc["routes"]; !present || v != nil {
		t.Fatalf("routes = %v (present %v), want null", v, present)
	}
}

func TestRoutesJSONWithCheckIsRefused(t *testing.T) {
	twoInstanceHost(t)
	if code, stdout, _ := runCLI(t, "routes", "--json", "--check"); code != ExitUsage || stdout != "" {
		t.Fatalf("exit %d stdout %q; want 2 and nothing", code, stdout)
	}
}

// ---------------------------------------------------------------- helpers

func jsonString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, jsonString(x))
	}
	return out
}
