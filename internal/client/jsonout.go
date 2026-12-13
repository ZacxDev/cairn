package client

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/store"
)

// JSONSchema is the version every machine-readable document this client prints carries in its
// `schema` field: `recall --json`, `search --json`, `associate --json`, `routes --json`, `refs --json`,
// `parse --json`, `fold --json`, `hostid --json` and `validate --file … --json`. The shapes are a
// CONTRACT, documented in `README.md` ("Machine-readable output"), because consumers parse them.
//
// 🔴 ADDING A FIELD IS COMPATIBLE AND DOES NOT MOVE THIS NUMBER; REMOVING, RENAMING OR RE-TYPING
// ONE DOES. A consumer is expected to ignore fields it does not know and to refuse a `schema`
// it does not know — so a breaking change that kept `1` would be read confidently and wrongly.
//
// ⚠ `doctor --json` IS NOT ON THIS LIST: it predates the versioned contract and carries no
// `schema` field.
const JSONSchema = 1

// writeJSON prints one document followed by a newline. `encoding/json`'s map-key sorting makes
// the bytes deterministic; HTML escaping is off because nothing here is ever embedded in HTML and
// `<`/`>`/`&` in entry text should reach a consumer as written.
func writeJSON(w io.Writer, doc any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// nonNil turns a nil slice into an empty one, so an absent list prints `[]` and never `null`:
// a consumer iterating the field must not have to special-case a null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

// jsonMalformed is one rejected entry file.
type jsonMalformed struct {
	Scope    string `json:"scope"`
	Filename string `json:"filename"`
	Reason   string `json:"reason"`
}

func malformedJSON(items []store.MalformedEntry) []jsonMalformed {
	out := make([]jsonMalformed, 0, len(items))
	for _, m := range items {
		out = append(out, jsonMalformed{Scope: m.Scope, Filename: m.Filename, Reason: m.Reason})
	}
	return out
}

// jsonEntry is one recalled entry. `sections` holds every surfaced heading the entry HAS, keyed
// by the heading text; a heading the entry lacks is absent from the map and named in
// `missing_sections` instead, which is the distinction the text renderer draws too.
type jsonEntry struct {
	Ref                 string            `json:"ref"`
	Filename            string            `json:"filename"`
	Sensitivity         string            `json:"sensitivity"`
	DeclaredSensitivity string            `json:"declared_sensitivity"`
	Sections            map[string]string `json:"sections"`
	MissingSections     []string          `json:"missing_sections"`
	BulletCount         int               `json:"bullet_count"`
	OpenCount           int               `json:"open_count"`
	NearMissCount       int               `json:"near_miss_count"`
	UnverifiableCount   int               `json:"unverifiable_count"`
	Tags                []string          `json:"tags"`
	Refs                []string          `json:"refs"`
	MTime               float64           `json:"mtime"`
}

func entryJSON(e report.RecalledEntry) jsonEntry {
	sections := map[string]string{}
	for k, v := range e.Sections {
		sections[k] = v
	}
	return jsonEntry{
		Ref:                 e.Ref,
		Filename:            e.Filename,
		Sensitivity:         e.Sensitivity,
		DeclaredSensitivity: e.DeclaredSensitivity,
		Sections:            sections,
		MissingSections:     nonNil(e.MissingSections),
		BulletCount:         e.BulletCount,
		OpenCount:           e.OpenCount,
		NearMissCount:       e.NearMissCount,
		UnverifiableCount:   e.UnverifiableCount,
		Tags:                nonNil(e.Tags),
		Refs:                nonNil(e.Tasks),
		MTime:               e.MTime,
	}
}

func entriesJSON(items []report.RecalledEntry) []jsonEntry {
	out := make([]jsonEntry, 0, len(items))
	for _, e := range items {
		out = append(out, entryJSON(e))
	}
	return out
}

// recallDoc is `recall --json`. It carries the same facts the text digest prints, so a consumer
// never has to parse the banner: `status` is the reader's verdict, `state`/`state_detail` the
// cache's (live, stale, …), `cache_root` the directory the answer was read from, and `exit` the
// code the command is about to exit with.
type recallDoc struct {
	Schema             int             `json:"schema"`
	Verb               string          `json:"verb"`
	Status             string          `json:"status"`
	Exit               int             `json:"exit"`
	Warning            string          `json:"warning"`
	Scope              string          `json:"scope"`
	Instance           string          `json:"instance"`
	CacheRoot          string          `json:"cache_root"`
	State              string          `json:"state"`
	StateDetail        string          `json:"state_detail"`
	Mode               string          `json:"mode"`
	Ref                *string         `json:"ref"`
	Candidates         []string        `json:"candidates"`
	KnownScopes        []string        `json:"known_scopes"`
	TotalInScope       int             `json:"total_in_scope"`
	Entries            []jsonEntry     `json:"entries"`
	Listing            []jsonEntry     `json:"listing"`
	ListingTotal       int             `json:"listing_total"`
	ListingPage        int             `json:"listing_page"`
	ListingPages       int             `json:"listing_pages"`
	Malformed          []jsonMalformed `json:"malformed"`
	MalformedElsewhere []jsonMalformed `json:"malformed_elsewhere"`
	// Citations and MissHint are the text output's `L2 CITATIONS` block and L0-miss command
	// (Phase 3a), added to the document so a `--json` consumer gets them too (round-1 audit
	// Y3). Additive: `schema` stays 1.
	Citations []jsonCitation `json:"citations"`
	MissHint  string         `json:"miss_hint"`
}

// jsonCitation is one L2 pointer: the session an attribution trailer names, the command
// that reads its source, and the `[cb:…]` tokens of the bullets naming it.
type jsonCitation struct {
	Session string   `json:"session"`
	Command string   `json:"command"`
	Bullets []string `json:"bullets"`
}

func citationsJSON(pointers []citationPointer) []jsonCitation {
	out := make([]jsonCitation, 0, len(pointers))
	for _, p := range pointers {
		out = append(out, jsonCitation{Session: p.Session, Command: citationCommand(p.Session),
			Bullets: nonNil(p.Labels)})
	}
	return out
}

func recallJSON(rep *report.RecallReport, state State, alias, cache string, code int, warning string,
	pointers []citationPointer, missHint string) recallDoc {
	var ref *string
	if rep.HasRef {
		r := rep.Ref
		ref = &r
	}
	return recallDoc{
		Schema:             JSONSchema,
		Verb:               "recall",
		Status:             rep.Status,
		Exit:               code,
		Warning:            warning,
		Scope:              rep.Scope,
		Instance:           alias,
		CacheRoot:          cache,
		State:              state.Name,
		StateDetail:        state.Detail,
		Mode:               rep.Mode,
		Ref:                ref,
		Candidates:         nonNil(rep.Candidates),
		KnownScopes:        nonNil(rep.KnownScopes),
		TotalInScope:       rep.TotalInScope,
		Entries:            entriesJSON(rep.Entries),
		Listing:            entriesJSON(rep.Listing),
		ListingTotal:       rep.ListingTotal,
		ListingPage:        rep.ListingPage,
		ListingPages:       rep.ListingPages,
		Malformed:          malformedJSON(rep.Malformed),
		MalformedElsewhere: malformedJSON(rep.MalformedElsewhere),
		Citations:          citationsJSON(pointers),
		MissHint:           missHint,
	}
}

// associateDoc is `associate --json`: which entries of one scope a set of repo-relative paths
// names, through the same matcher `recall`'s focus window uses (`store.AssociatePaths`).
type associateDoc struct {
	Schema          int             `json:"schema"`
	Verb            string          `json:"verb"`
	Status          string          `json:"status"`
	Scope           string          `json:"scope"`
	Instance        string          `json:"instance"`
	CacheRoot       string          `json:"cache_root"`
	State           string          `json:"state"`
	StateDetail     string          `json:"state_detail"`
	MinPaths        int             `json:"min_paths"`
	Matched         []jsonMatch     `json:"matched"`
	BelowThreshold  []jsonMatch     `json:"below_threshold"`
	Ambiguous       []jsonAmbiguous `json:"ambiguous"`
	UnmatchedPaths  []string        `json:"unmatched_paths"`
	ConsideredPaths []string        `json:"considered_paths"`
	Malformed       []jsonMalformed `json:"malformed"`
}

// The `associate` document's statuses. `scope-absent` is `recall`'s own spelling.
const (
	StatusAssociated  = "associated"
	StatusScopeAbsent = report.StatusScopeAbsent
)

func newAssociateDoc(scope, alias, cache string, state State, minPaths int, status string) associateDoc {
	return associateDoc{
		Schema: JSONSchema, Verb: "associate", Status: status, Scope: scope, Instance: alias,
		CacheRoot: cache, State: state.Name, StateDetail: state.Detail, MinPaths: minPaths,
		Matched: []jsonMatch{}, BelowThreshold: []jsonMatch{}, Ambiguous: []jsonAmbiguous{},
		UnmatchedPaths: []string{}, ConsideredPaths: []string{}, Malformed: []jsonMalformed{},
	}
}

type jsonEvidence struct {
	Path         string `json:"path"`
	Component    string `json:"component"`
	Ref          string `json:"ref"`
	Tier         string `json:"tier"`
	MatchedAlias string `json:"matched_alias"`
}

type jsonMatch struct {
	Ref      string         `json:"ref"`
	Filename string         `json:"filename"`
	Paths    []string       `json:"paths"`
	Evidence []jsonEvidence `json:"evidence"`
}

type jsonAmbiguous struct {
	Ref        string   `json:"ref"`
	Tier       string   `json:"tier"`
	Candidates []string `json:"candidates"`
	Paths      []string `json:"paths"`
}

func matchesJSON(items []store.SubsystemMatch) []jsonMatch {
	out := make([]jsonMatch, 0, len(items))
	for _, m := range items {
		ev := make([]jsonEvidence, 0, len(m.Evidence))
		for _, e := range m.Evidence {
			ev = append(ev, jsonEvidence{Path: e.Path, Component: e.Component, Ref: e.Ref,
				Tier: e.Tier, MatchedAlias: e.MatchedAlias})
		}
		out = append(out, jsonMatch{Ref: m.Entry.Ref(), Filename: m.Entry.Filename,
			Paths: nonNil(m.Paths), Evidence: ev})
	}
	return out
}

func ambiguousJSON(items []store.AmbiguousRef) []jsonAmbiguous {
	out := make([]jsonAmbiguous, 0, len(items))
	for _, a := range items {
		out = append(out, jsonAmbiguous{Ref: a.Ref, Tier: a.Tier,
			Candidates: nonNil(a.Candidates), Paths: nonNil(a.Paths)})
	}
	return out
}

// routesDoc is `routes --json`: the instances this host is configured for, the cache root the
// reader resolves for each, and the scope -> instance table. It is the structured answer to
// "where does scope S's cache live", which otherwise has to be scraped from a recall banner.
type routesDoc struct {
	Schema        int               `json:"schema"`
	Verb          string            `json:"verb"`
	MultiInstance bool              `json:"multi_instance"`
	Instances     []jsonInstance    `json:"instances"`
	RoutesSource  string            `json:"routes_source"`
	Routes        map[string]string `json:"routes"`
}

type jsonInstance struct {
	Alias     string `json:"alias"`
	Default   bool   `json:"default"`
	CacheRoot string `json:"cache_root"`
}
