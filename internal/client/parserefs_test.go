package client

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/write"
)

// `parse` and `refs`: the reader's own parse and resolver, exposed as versioned documents so a
// consumer never re-implements the grammar or the collision walk. Every expectation is a literal
// chosen by the fixture.

func TestParseAnEntryReturnsTheReadersStructure(t *testing.T) {
	ledgerHost(t)
	p := draft(t, "beta-notes", "widget-api.md", widgetEntry)
	code, stdout, stderr := runCLI(t, "parse", "--json", "--file", p)
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	want := []string{"bullets", "front_matter", "headings", "mode", "schema", "sections", "source", "verb"}
	if got := keysOf(doc); !slices.Equal(got, want) {
		t.Fatalf("keys:\n got  %v\n want %v", got, want)
	}
	if jsonString(doc["verb"]) != "parse" || jsonString(doc["mode"]) != "entry" || jsonString(doc["schema"]) != "1" {
		t.Fatalf("verb/mode/schema = %v/%v/%v", doc["verb"], doc["mode"], doc["schema"])
	}
	fm := doc["front_matter"].(map[string]any)
	if fm["service"] != "widget-api" || !slices.Equal(toStrings(fm["aliases"]), []string{"gizmo"}) ||
		!slices.Equal(toStrings(fm["tags"]), []string{"tooling"}) {
		t.Errorf("front_matter = %v", fm)
	}
	if got := toStrings(doc["headings"]); !slices.Equal(got, []string{"## What it is", "## Pointers", "## Nuance / work-history"}) {
		t.Errorf("headings = %v", got)
	}
	sections := doc["sections"].(map[string]any)
	if s := jsonString(sections["## Pointers"]); s != "- `internal/widget/main.go`" {
		t.Errorf("Pointers section = %q", s)
	}
	bullets := doc["bullets"].([]any)
	if len(bullets) != 2 {
		t.Fatalf("bullets = %d, want the nuance section's 2", len(bullets))
	}
	b0, b1 := bullets[0].(map[string]any), bullets[1].(map[string]any)
	for k, v := range map[string]string{"start_line": "0", "date": "2000-01-01", "openness": "open", "population": "open"} {
		if jsonString(b0[k]) != v {
			t.Errorf("bullet 0 %s = %v, want %s", k, b0[k], v)
		}
	}
	for k, v := range map[string]string{"start_line": "1", "date": "2000-01-02", "openness": "", "population": "none"} {
		if jsonString(b1[k]) != v {
			t.Errorf("bullet 1 %s = %v, want %s", k, b1[k], v)
		}
	}
	if jsonString(b0["citation_id"]) == "" || len(jsonString(b0["citation_id"])) != 8 {
		t.Errorf("citation_id = %v, want the 8-hex id", b0["citation_id"])
	}
}

// --bullets reads ANY text with the journal grammar — every population, from stdin.
func TestParseBulletsCoversEveryPopulation(t *testing.T) {
	ledgerHost(t)
	body := "- 2026-01-02: RESOLVED abc1234: fixed\n- RESOLVED: no sha\n- **OPEN**: bold\n" +
		"- FIX (now): the bug\n- 2026-01-03: OPEN: real\n- a note\n"
	var out bytes.Buffer
	errFile, _ := os.CreateTemp(t.TempDir(), "stderr")
	defer errFile.Close()
	code := Run(Env{Stdout: &out, Stderr: errFile, Stdin: strings.NewReader(body),
		Host: func() string { return "fixture-host-000000000000" }},
		[]string{"parse", "--json", "--bullets", "--file", "-"})
	if code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	doc := decode(t, out.String())
	if jsonString(doc["mode"]) != "bullets" || len(doc["headings"].([]any)) != 0 {
		t.Fatalf("mode/headings = %v/%v", doc["mode"], doc["headings"])
	}
	var pops []string
	for _, b := range doc["bullets"].([]any) {
		pops = append(pops, jsonString(b.(map[string]any)["population"]))
	}
	if want := []string{"resolved", "unverifiable", "near-miss", "unmarked", "open", "none"}; !slices.Equal(pops, want) {
		t.Fatalf("populations = %v, want %v", pops, want)
	}
	if rb := jsonString(doc["bullets"].([]any)[0].(map[string]any)["resolved_by"]); rb != "abc1234" {
		t.Errorf("resolved_by = %q", rb)
	}
}

func TestParseRefusesWithoutJSONOrAFile(t *testing.T) {
	ledgerHost(t)
	p := draft(t, "beta-notes", "widget-api.md", widgetEntry)
	for name, argv := range map[string][]string{
		"no --json": {"parse", "--file", p},
		"no --file": {"parse", "--json"},
		"no such":   {"parse", "--json", "--file", filepath.Join(t.TempDir(), "absent.md")},
	} {
		if code, stdout, _ := runCLI(t, argv...); code != ExitUsage || stdout != "" {
			t.Errorf("%s: exit %d stdout %q; want 2 and nothing", name, code, stdout)
		}
	}
}

func entryFile(t *testing.T, cache, scope, name, service, aliases string) {
	t.Helper()
	dir := filepath.Join(cache, scope)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fm := "---\nservice: " + service + "\nscope: " + scope + "\n"
	if aliases != "" {
		fm += "aliases: [" + aliases + "]\n"
	}
	body := fm + "---\n\n## What it is\n\nx\n\n## Pointers\n\n- none\n\n## Nuance / work-history\n\n- 2000-01-01: y\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The resolver decides: two entries sharing an alias collide in the ALIAS tier; a slug with two
// kinds collides in the FILENAME tier for the bare ref; an alias equal to ANOTHER entry's slug is
// not a collision (the filename tier wins).
func TestRefsReportsExactlyTheResolversAmbiguities(t *testing.T) {
	home, _ := ledgerHost(t)
	cache := filepath.Join(home, ".cache", "subsystem-store")
	entryFile(t, cache, "beta-notes", "alpha-svc.md", "alpha-svc", "shared, two")
	entryFile(t, cache, "beta-notes", "bravo-svc.md", "bravo-svc", "shared")
	entryFile(t, cache, "beta-notes", "widget.md", "widget", "")
	entryFile(t, cache, "beta-notes", "widget.process.md", "widget", "")

	code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--scope", "beta-notes", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	insts := doc["instances"].([]any)
	if len(insts) != 1 {
		t.Fatalf("instances = %d", len(insts))
	}
	scopes := insts[0].(map[string]any)["scopes"].([]any)
	if len(scopes) != 1 {
		t.Fatalf("scopes = %v", scopes)
	}
	sc := scopes[0].(map[string]any)
	var got []string
	for _, c := range sc["collisions"].([]any) {
		m := c.(map[string]any)
		got = append(got, jsonString(m["ref"])+"|"+jsonString(m["tier"])+"|"+strings.Join(toStrings(m["candidates"]), ","))
	}
	want := []string{
		"shared|alias|alpha-svc.md,bravo-svc.md",
		"widget|filename|widget.md,widget.process.md",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("collisions:\n got  %v\n want %v", got, want)
	}
	// The denominator, counted by hand over the fixture: `two` (ledgerHost's two.md, and also an
	// alias of alpha-svc — tried once), `alpha-svc`, `bravo-svc`, `shared`, `widget`,
	// `widget.process`. `two` as an alias equal to another entry's slug is NOT a collision.
	if tried := jsonString(sc["refs_tried"]); tried != "6" {
		t.Errorf("refs_tried = %s, want 6", tried)
	}
}

// F4: a `--scope` the routing table sends to this host but the cache does not hold is an ANSWER —
// `recall`'s and `associate`'s `scope-absent`, exit 0 — not a usage error.
func TestRefsOnAScopeTheCacheDoesNotHoldAnswersScopeAbsent(t *testing.T) {
	ledgerHost(t)
	code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--scope", "nope-notes", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d, want 0\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	if jsonString(doc["status"]) != "scope-absent" {
		t.Fatalf("status = %v, want scope-absent", doc["status"])
	}
	insts := doc["instances"].([]any)
	if len(insts) != 1 || len(insts[0].(map[string]any)["scopes"].([]any)) != 0 {
		t.Fatalf("instances = %v, want one instance with no scopes", insts)
	}
	code, stdout, _ = runCLI(t, "refs", "--no-sync", "--scope", "nope-notes")
	if code != ExitOK || stdout != "scope-absent\tnope-notes\n" {
		t.Fatalf("text form: exit %d stdout %q, want 0 and one scope-absent line", code, stdout)
	}
	// And a scope it DOES hold answers `answered` — the status is not a constant — under the
	// scope's FOLDED name too, as `recall --scope` resolves it.
	for _, spelled := range []string{"beta-notes", "Beta_Notes"} {
		code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--scope", spelled, "--json")
		if code != ExitOK {
			t.Fatalf("held scope %q: exit %d\n%s", spelled, code, stderr)
		}
		doc := decode(t, stdout)
		scopes := doc["instances"].([]any)[0].(map[string]any)["scopes"].([]any)
		if jsonString(doc["status"]) != "answered" || len(scopes) != 1 ||
			jsonString(scopes[0].(map[string]any)["scope"]) != "beta-notes" {
			t.Fatalf("held scope %q: status %v scopes %v, want answered and beta-notes", spelled, doc["status"], scopes)
		}
	}
}

// --all-scopes counts each scope ONCE, in the instance the routing table sends it to; a copy
// cached on another instance is listed under that instance's not_routed_here.
func TestRefsAllScopesCountsEachScopeOnceInItsRoutedInstance(t *testing.T) {
	home := twoInstanceHost(t)
	writeTable(t, filepath.Join(home, "config"), `{"alpha-notes": "`+DefaultAlias+`", "gamma-notes": "secondary"}`)
	// A stale copy of alpha-notes on the SECONDARY instance — not where alpha-notes is routed.
	seedCache(t, filepath.Join(home, ".cache", "subsystem-store-secondary"), "alpha-notes", "stale")

	code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--all-scopes", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	counted := map[string][]string{}
	notHere := map[string][]string{}
	for _, raw := range doc["instances"].([]any) {
		inst := raw.(map[string]any)
		alias := jsonString(inst["instance"])
		for _, s := range inst["scopes"].([]any) {
			counted[alias] = append(counted[alias], jsonString(s.(map[string]any)["scope"]))
		}
		notHere[alias] = toStrings(inst["not_routed_here"])
	}
	if !slices.Equal(counted[DefaultAlias], []string{"alpha-notes"}) || !slices.Equal(counted["secondary"], []string{"gamma-notes"}) {
		t.Fatalf("counted = %v", counted)
	}
	if !slices.Equal(notHere["secondary"], []string{"alpha-notes"}) {
		t.Fatalf("not_routed_here = %v, want the stale alpha-notes copy on secondary", notHere)
	}
}

// F2: on a TWO-instance host whose table names `alpha-notes` only, `gamma-notes` (cached on the
// secondary) has no route — `recall --scope gamma-notes` refuses it at 11. `refs --all-scopes`
// must not file it quietly beside the routed-elsewhere copies at exit 0: it is listed under
// `unrouted`, named on stderr, and the run exits 11 with the document still printed.
func TestRefsAllScopesIsLoudAboutAnUnroutedScope(t *testing.T) {
	home := twoInstanceHost(t)
	writeTable(t, filepath.Join(home, "config"), `{"alpha-notes": "`+DefaultAlias+`"}`)

	if code, _, _ := runCLI(t, "recall", "--no-sync", "--scope", "gamma-notes"); code != ExitUnrouted {
		t.Fatalf("recall --scope gamma-notes exit %d, want %d — the fixture must exhibit the refusal", code, ExitUnrouted)
	}
	code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--all-scopes", "--json")
	if code != ExitUnrouted {
		t.Fatalf("exit %d, want %d (recall's refusal for the same scope)\n%s", code, ExitUnrouted, stderr)
	}
	if !strings.Contains(stderr, "'gamma-notes'") || !strings.Contains(stderr, "secondary") {
		t.Errorf("stderr does not name the unrouted scope and its instance:\n%s", stderr)
	}
	doc := decode(t, stdout)
	for _, raw := range doc["instances"].([]any) {
		inst := raw.(map[string]any)
		alias := jsonString(inst["instance"])
		var counted []string
		for _, s := range inst["scopes"].([]any) {
			counted = append(counted, jsonString(s.(map[string]any)["scope"]))
		}
		switch alias {
		case DefaultAlias:
			if !slices.Equal(counted, []string{"alpha-notes"}) || len(toStrings(inst["unrouted"])) != 0 {
				t.Errorf("default: counted %v unrouted %v", counted, inst["unrouted"])
			}
		case "secondary":
			if len(counted) != 0 || !slices.Equal(toStrings(inst["unrouted"]), []string{"gamma-notes"}) ||
				len(toStrings(inst["not_routed_here"])) != 0 {
				t.Errorf("secondary: counted %v unrouted %v not_routed_here %v; want gamma-notes under unrouted only",
					counted, inst["unrouted"], inst["not_routed_here"])
			}
		default:
			t.Errorf("unexpected instance %q", alias)
		}
	}
}

// F3: one instance with no cache is `search --all-scopes`'s PARTIAL — what the others hold is
// still printed, the unread one is named (document and stderr), and the exit is the unread
// state's 3 — not an empty stdout.
func TestRefsAllScopesPrintsAPartialAnswerWhenAnInstanceIsUnread(t *testing.T) {
	home := twoInstanceHost(t)
	writeTable(t, filepath.Join(home, "config"), `{"alpha-notes": "`+DefaultAlias+`", "gamma-notes": "secondary"}`)
	if err := os.RemoveAll(filepath.Join(home, ".cache", "subsystem-store-secondary")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--all-scopes", "--json")
	if code != ExitUnreachableNoCache {
		t.Fatalf("exit %d, want %d\n%s", code, ExitUnreachableNoCache, stderr)
	}
	if !strings.Contains(stderr, "PARTIAL — 1 of 2 instance(s) could not be read (secondary)") {
		t.Errorf("stderr lacks the PARTIAL line:\n%s", stderr)
	}
	doc := decode(t, stdout)
	if got := toStrings(doc["unread_instances"]); !slices.Equal(got, []string{"secondary"}) {
		t.Fatalf("unread_instances = %v, want [secondary]", got)
	}
	insts := doc["instances"].([]any)
	if len(insts) != 1 || jsonString(insts[0].(map[string]any)["instance"]) != DefaultAlias {
		t.Fatalf("instances = %v, want the default instance only", insts)
	}
	scopes := insts[0].(map[string]any)["scopes"].([]any)
	if len(scopes) != 1 || jsonString(scopes[0].(map[string]any)["scope"]) != "alpha-notes" {
		t.Fatalf("scopes = %v, want alpha-notes", scopes)
	}
	// Text form: the same exit, the same PARTIAL line.
	code, _, stderr = runCLI(t, "refs", "--no-sync", "--all-scopes")
	if code != ExitUnreachableNoCache || !strings.Contains(stderr, "PARTIAL") {
		t.Fatalf("text form: exit %d stderr %q", code, stderr)
	}
}

// F5: the `refs` document's field names are the contract a consumer reads (one reads
// `entries`, `cache_root`, `malformed`, `collisions`). Every level's key set is pinned
// literally, so a rename without a `schema` bump is a red test.
func TestRefsDocumentFieldNamesArePinned(t *testing.T) {
	home, _ := ledgerHost(t)
	cache := filepath.Join(home, ".cache", "subsystem-store")
	entryFile(t, cache, "beta-notes", "alpha-svc.md", "alpha-svc", "shared")
	entryFile(t, cache, "beta-notes", "bravo-svc.md", "bravo-svc", "shared")
	code, stdout, stderr := runCLI(t, "refs", "--no-sync", "--scope", "beta-notes", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	check := func(level string, m map[string]any, want ...string) {
		t.Helper()
		if got := keysOf(m); !slices.Equal(got, want) {
			t.Errorf("%s keys:\n got  %v\n want %v", level, got, want)
		}
	}
	check("document", doc, "instances", "schema", "status", "unread_instances", "verb")
	inst := doc["instances"].([]any)[0].(map[string]any)
	check("instance", inst, "cache_root", "instance", "not_routed_here", "scopes", "state", "state_detail", "unrouted")
	if jsonString(inst["cache_root"]) != cache {
		t.Errorf("cache_root = %v, want %s", inst["cache_root"], cache)
	}
	sc := inst["scopes"].([]any)[0].(map[string]any)
	check("scope", sc, "collisions", "entries", "malformed", "refs_tried", "scope")
	entries := sc["entries"].([]any)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want alpha-svc, bravo-svc and ledgerHost's two", len(entries))
	}
	check("entry", entries[0].(map[string]any), "aliases", "filename", "kind", "ref", "slug")
	collisions := sc["collisions"].([]any)
	if len(collisions) != 1 {
		t.Fatalf("collisions = %v, want the shared alias", collisions)
	}
	check("collision", collisions[0].(map[string]any), "candidates", "ref", "tier")
	if m, ok := sc["malformed"].([]any); !ok || len(m) != 0 {
		t.Errorf("malformed = %v, want an empty list", sc["malformed"])
	}
}

// F1: `fold` is the reader's `NormalizeRef`/`PathRefs`, so a consumer keeps no copy. The `ref`
// rows are the seven folding rows of a downstream consumer's reference fixture, produced by the
// retired Python oracle; the `path_refs` rows were produced by that consumer's own Python copy of
// `path_refs` — the copy this verb retires. Literal, both: an independent implementation, never
// this one.
func TestFoldIsTheReadersRefFold(t *testing.T) {
	ledgerHost(t)
	refRows := [][2]string{
		{"Widget_API", "widget-api"},
		{"  --a..b--  ", "a..b"},
		{"ünïcode", "n-code"},
		{"x.process", "x.process"},
		{"", ""},
		{"A B  C", "a-b-c"},
		{"--", ""},
	}
	pathRows := []struct {
		in, ref string
		pairs   []string
	}{
		{"apps/Widget_API/values.yaml", "apps-widget-api-values.yaml",
			[]string{"apps|apps", "Widget_API|widget-api", "values.yaml|values.yaml", "values|values"}},
		{"pkg/foo.tar.gz", "pkg-foo.tar.gz", []string{"pkg|pkg", "foo.tar.gz|foo.tar.gz", "foo.tar|foo.tar"}},
		{".gitignore", ".gitignore", []string{".gitignore|.gitignore"}},
		{"a/a/values.yaml", "a-a-values.yaml", []string{"a|a", "values.yaml|values.yaml", "values|values"}},
		{"./src//My File.GO", ".-src-my-file.go", []string{"src|src", "My File.GO|my-file.go", "My File|my-file"}},
		{"...", "...", []string{"...|..."}},
		{"x/--", "x", []string{"x|x"}},
	}
	var inputs []string
	for _, r := range refRows {
		inputs = append(inputs, r[0])
	}
	for _, r := range pathRows {
		inputs = append(inputs, r.in)
	}
	raw, _ := json.Marshal(inputs)
	var out bytes.Buffer
	errFile, _ := os.CreateTemp(t.TempDir(), "stderr")
	defer errFile.Close()
	code := Run(Env{Stdout: &out, Stderr: errFile, Stdin: bytes.NewReader(raw),
		Host: func() string { return "fixture-host-000000000000" }},
		[]string{"fold", "--json", "--file", "-"})
	if code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	doc := decode(t, out.String())
	if got := keysOf(doc); !slices.Equal(got, []string{"results", "schema", "verb"}) {
		t.Fatalf("document keys = %v", got)
	}
	if jsonString(doc["schema"]) != "1" || jsonString(doc["verb"]) != "fold" {
		t.Fatalf("schema/verb = %v/%v", doc["schema"], doc["verb"])
	}
	results := doc["results"].([]any)
	if len(results) != len(inputs) {
		t.Fatalf("results = %d, want %d (one per input, in order)", len(results), len(inputs))
	}
	for i, r := range refRows {
		res := results[i].(map[string]any)
		if got := keysOf(res); !slices.Equal(got, []string{"input", "path_refs", "ref"}) {
			t.Fatalf("result keys = %v", got)
		}
		if jsonString(res["input"]) != r[0] || jsonString(res["ref"]) != r[1] {
			t.Errorf("fold(%q) = %q (input echoed %q), want %q", r[0], res["ref"], res["input"], r[1])
		}
	}
	for j, r := range pathRows {
		res := results[len(refRows)+j].(map[string]any)
		if jsonString(res["input"]) != r.in || jsonString(res["ref"]) != r.ref {
			t.Errorf("fold(%q).ref = %q, want %q", r.in, res["ref"], r.ref)
		}
		var pairs []string
		for _, p := range res["path_refs"].([]any) {
			m := p.(map[string]any)
			if got := keysOf(m); !slices.Equal(got, []string{"component", "ref"}) {
				t.Fatalf("path_refs keys = %v", got)
			}
			pairs = append(pairs, jsonString(m["component"])+"|"+jsonString(m["ref"]))
		}
		if !slices.Equal(pairs, r.pairs) {
			t.Errorf("fold(%q).path_refs:\n got  %v\n want %v", r.in, pairs, r.pairs)
		}
	}
}

func TestFoldRefusesAnythingButAJSONArrayOfStrings(t *testing.T) {
	ledgerHost(t)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"object":       `{"a": "b"}`,
		"null":         `null`,
		"null element": `["a", null]`,
		"number":       `["a", 1]`,
		"not json":     `Widget_API`,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, stdout, _ := runCLI(t, "fold", "--json", "--file", p); code != ExitUsage || stdout != "" {
			t.Errorf("%s: exit %d stdout %q; want 2 and nothing", name, code, stdout)
		}
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := runCLI(t, "fold", "--json", "--file", empty); code != ExitOK ||
		len(decode(t, stdout)["results"].([]any)) != 0 {
		t.Errorf("[]: exit %d stdout %q; want 0 and no results", code, stdout)
	}
	if code, stdout, _ := runCLI(t, "fold", "--file", empty); code != ExitUsage || stdout != "" {
		t.Errorf("no --json: exit %d stdout %q", code, stdout)
	}
}

// F6: `parse`'s read cap IS the store's body cap — `write.MaxEntryBytes`, not a private copy.
// ⚠ An INVARIANT guard: the private constant had the same value, so this was green before the
// change too; it fails if the two caps ever diverge.
func TestParseCapIsTheStoresBodyCap(t *testing.T) {
	ledgerHost(t)
	dir := t.TempDir()
	at := filepath.Join(dir, "at.md")
	over := filepath.Join(dir, "over.md")
	if err := os.WriteFile(at, bytes.Repeat([]byte("x"), write.MaxEntryBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(over, bytes.Repeat([]byte("x"), write.MaxEntryBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI(t, "parse", "--json", "--file", at); code != ExitOK {
		t.Errorf("exactly MaxEntryBytes: exit %d\n%s", code, stderr)
	}
	if code, stdout, _ := runCLI(t, "parse", "--json", "--file", over); code != ExitUsage || stdout != "" {
		t.Errorf("MaxEntryBytes+1: exit %d stdout %q; want 2 and nothing", code, stdout)
	}
}
