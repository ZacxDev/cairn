package client

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

func TestRefsOnAnUnknownScopeIsAUsageError(t *testing.T) {
	ledgerHost(t)
	if code, stdout, _ := runCLI(t, "refs", "--no-sync", "--scope", "nope-notes", "--json"); code != ExitUsage || stdout != "" {
		t.Fatalf("exit %d stdout %q", code, stdout)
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
