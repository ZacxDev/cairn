package client

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/ZacxDev/cairn/internal/store"
)

// Fold is `fold --file PATH|- --json`: the reader's OWN ref fold, for strings that are not (yet)
// an entry's — a service name typed on a command line, a repo basename, the components of a path
// no entry matched. `refs`, `parse` and `associate` answer questions about ENTRIES; this is the
// one question with no entry to ask about, so without it a consumer re-implements the fold.
//
// The input is ONE JSON array of strings, so any string — empty, all dashes, leading `--`,
// surrounding whitespace — is carried exactly; a line or argv form would have to escape or
// refuse those. Each result is, in input order:
//
//   - `ref`: `store.NormalizeRef(input)` — the fold `recall --ref`, `create --ref` and the
//     resolver apply. `""` means "not a ref", never a wildcard.
//   - `path_refs`: `store.PathRefs(input)` — the `(component, ref)` candidates `associate`
//     matches a repo-relative path by: every component's fold, plus the FINAL component's stem
//     with ONE extension stripped; duplicates collapsed, order kept, empty folds dropped.
//
// Offline: no cache, no pod, no network. Exit 0 on any array of strings (an empty array included),
// 2 when the input cannot be read or is not an array of strings.
func Fold(env Env, opts Options) (int, error) {
	if opts.File == "" {
		fmt.Fprintln(env.Stderr, "cairn: fold requires --file PATH (or - for stdin): a JSON array of strings")
		return ExitUsage, nil
	}
	if !opts.JSON {
		fmt.Fprintln(env.Stderr, "cairn: fold prints a document only; pass --json")
		return ExitUsage, nil
	}
	var data []byte
	var err error
	if opts.File == "-" {
		var r io.Reader = env.Stdin
		if r == nil {
			r = os.Stdin
		}
		data, err = io.ReadAll(r)
	} else {
		data, err = os.ReadFile(opts.File)
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "cairn: fold: cannot read %s: %v\n", opts.File, err)
		return ExitUsage, nil
	}
	inputs, ok := decodeStringArray(data)
	if !ok {
		fmt.Fprintf(env.Stderr, "cairn: fold: %s is not a JSON array of strings\n", opts.File)
		return ExitUsage, nil
	}
	doc := foldDoc{Schema: JSONSchema, Verb: "fold", Results: make([]foldResult, 0, len(inputs))}
	for _, in := range inputs {
		res := foldResult{Input: in, Ref: store.NormalizeRef(in), PathRefs: []foldPathRef{}}
		for _, pair := range store.PathRefs(in) {
			res.PathRefs = append(res.PathRefs, foldPathRef{Component: pair[0], Ref: pair[1]})
		}
		doc.Results = append(doc.Results, res)
	}
	if err := writeJSON(env.Stdout, doc); err != nil {
		return 0, err
	}
	return ExitOK, nil
}

// decodeStringArray is `data` as a JSON array of strings. 🔴 ELEMENT BY ELEMENT, because
// `json.Unmarshal` into `[]string` turns a `null` element into "" — a fold of "" ("not a ref")
// reported for an input nobody sent.
func decodeStringArray(data []byte) ([]string, bool) {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		var s *string
		if err := json.Unmarshal(r, &s); err != nil || s == nil {
			return nil, false
		}
		out = append(out, *s)
	}
	return out, true
}

type foldDoc struct {
	Schema  int          `json:"schema"`
	Verb    string       `json:"verb"`
	Results []foldResult `json:"results"`
}

type foldResult struct {
	Input    string        `json:"input"`
	Ref      string        `json:"ref"`
	PathRefs []foldPathRef `json:"path_refs"`
}

type foldPathRef struct {
	Component string `json:"component"`
	Ref       string `json:"ref"`
}
