package client

import (
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/ZacxDev/cairn/internal/store"
	"github.com/ZacxDev/cairn/internal/write"
)

// ParseEntry is `parse --file PATH|- [--bullets] --json`: the reader's OWN parse of one entry file (or
// of a bare journal body), as a document, so a consumer that needs an entry's structure never
// re-implements the grammar. Offline: no cache, no pod, no network.
//
//   - entry mode (default): `front_matter` (the reader's `ParseFrontMatter`: strings and lists of
//     strings), `headings` (every `#` heading line in order, fences respected), `sections` (each
//     heading's body, a repeated heading's bodies joined — `ExtractSections`), and `bullets`, the
//     `## Nuance / work-history` section's journal bullets.
//   - `--bullets`: the WHOLE input is one journal body (no front matter, no sections) — for text
//     that is not an entry but uses the bullet grammar, e.g. one line of a handoff doc.
//
// Each bullet is the reader's `JournalBullet`: `start_line` (index into the body's lines),
// `lines`, `date`, `openness` (`open`/`resolved`/""), `resolved_by`, `population` (exactly one of
// open, resolved, unverifiable, near-miss, unmarked, none) and `citation_id`.
//
// 🔴 IT IS NOT A WELL-FORMEDNESS VERDICT. `validate --file` answers "would the store accept this";
// `parse` reports what the reader sees in it, malformed or not. Exit 0 on any readable input, 2
// when the input cannot be read or is over the size cap.
func ParseEntry(env Env, opts Options) (int, error) {
	if opts.File == "" {
		fmt.Fprintln(env.Stderr, "cairn: parse requires --file PATH (or - for stdin)")
		return ExitUsage, nil
	}
	if !opts.JSON {
		fmt.Fprintln(env.Stderr, "cairn: parse prints a document only; pass --json")
		return ExitUsage, nil
	}
	var r io.Reader
	if opts.File == "-" {
		r = env.Stdin
		if r == nil {
			r = os.Stdin
		}
	} else {
		info, err := os.Stat(opts.File)
		if err != nil || !info.Mode().IsRegular() {
			fmt.Fprintf(env.Stderr, "cairn: parse: cannot read %s as a regular file\n", opts.File)
			return ExitUsage, nil
		}
		f, err := os.Open(opts.File)
		if err != nil {
			fmt.Fprintf(env.Stderr, "cairn: parse: cannot read %s: %v\n", opts.File, err)
			return ExitUsage, nil
		}
		defer f.Close()
		r = f
	}
	// Bounded by the store's own body cap (`write.MaxEntryBytes`, the constant `validate --file`
	// and the pod's request cap are defined from), so nothing larger than an entry the store
	// could hold is ever parsed here.
	data, err := io.ReadAll(io.LimitReader(r, write.MaxEntryBytes+1))
	if err != nil {
		fmt.Fprintf(env.Stderr, "cairn: parse: cannot read %s: %v\n", opts.File, err)
		return ExitUsage, nil
	}
	if len(data) > write.MaxEntryBytes {
		fmt.Fprintf(env.Stderr, "cairn: parse: %s is over the %d-byte cap\n", opts.File, write.MaxEntryBytes)
		return ExitUsage, nil
	}
	text := store.DecodeReplace(data)
	doc := parseDoc{Schema: JSONSchema, Verb: "parse", Source: opts.File,
		FrontMatter: map[string]any{}, Headings: []string{}, Sections: map[string]string{}}
	if opts.Bullets {
		doc.Mode = "bullets"
		doc.Bullets = bulletsJSON(store.ParseJournalBullets(text))
	} else {
		doc.Mode = "entry"
		for k, v := range store.ParseFrontMatter(text) {
			doc.FrontMatter[k] = v
		}
		doc.Headings = nonNil(store.HeadingInventory(text))
		unique := uniqueStrings(doc.Headings)
		doc.Sections = store.ExtractSections(text, unique)
		doc.Bullets = bulletsJSON(store.ParseJournalBullets(doc.Sections[store.NuanceHeading]))
	}
	if err := writeJSON(env.Stdout, doc); err != nil {
		return 0, err
	}
	return ExitOK, nil
}

func uniqueStrings(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

type parseDoc struct {
	Schema      int               `json:"schema"`
	Verb        string            `json:"verb"`
	Mode        string            `json:"mode"`
	Source      string            `json:"source"`
	FrontMatter map[string]any    `json:"front_matter"`
	Headings    []string          `json:"headings"`
	Sections    map[string]string `json:"sections"`
	Bullets     []jsonBullet      `json:"bullets"`
}

type jsonBullet struct {
	StartLine  int      `json:"start_line"`
	Lines      []string `json:"lines"`
	Date       string   `json:"date"`
	Openness   string   `json:"openness"`
	ResolvedBy string   `json:"resolved_by"`
	Population string   `json:"population"`
	CitationID string   `json:"citation_id"`
}

func bulletsJSON(bullets []store.JournalBullet) []jsonBullet {
	out := make([]jsonBullet, 0, len(bullets))
	for _, b := range bullets {
		out = append(out, jsonBullet{
			StartLine: b.StartLine, Lines: nonNil(b.Lines), Date: b.Date, Openness: b.Openness,
			ResolvedBy: b.ResolvedBy, Population: b.OpennessPopulation(), CitationID: b.CitationID(),
		})
	}
	return out
}
