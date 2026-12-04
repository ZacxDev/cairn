package client

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ZacxDev/cairn/internal/store"
)

// DefaultAssociateMinPaths is how many of the given paths must name an entry before `associate`
// counts it as MATCHED rather than BELOW THRESHOLD. One, the same bar `recall`'s focus window
// uses (`report.FocusMinPaths`): a caller asking "which entries do these paths touch" wants every
// entry any path names, and can raise the bar with `--min-paths`.
const DefaultAssociateMinPaths = 1

// Associate is `associate --scope S --paths-from FILE|-`: which entries of one scope a list of
// repo-relative paths names, read from the local cache through `store.AssociatePaths` — the same
// matcher `recall`'s focus window resolves a handoff doc's quoted paths with, so the two cannot
// disagree about what a path names.
//
// The path list is one path per line; blank lines are skipped. `-` reads stdin. Text output is
// one `<ref>\t<n> path(s)` line per matched entry, then `below-threshold\t<ref>\t<n> path(s)`,
// `ambiguous\t<ref>\t<candidates>` and `unmatched\t<path>` lines — or the single line
// `scope-absent\t<scope>`; `--json` prints the `associate` document (`README.md`,
// "Machine-readable output").
//
// Exit codes are the reader's: 0 answered (an empty match set included — the document says so in
// `considered_paths`/`unmatched_paths`), 2 usage, 3/4 a cache that could not be read, 5 a scope
// holding malformed entries (the answer is still printed; it covers the entries that parsed). A
// scope the cache does not hold is `recall`'s answer: exit 0 with status `scope-absent`, so a
// typo'd scope reads as absent and never as an empty match.
func Associate(env Env, opts Options) (int, error) {
	if opts.PathsFrom == "" {
		fmt.Fprintln(env.Stderr, "cairn: associate requires --paths-from FILE (or - for stdin)")
		return ExitUsage, nil
	}
	minPaths := DefaultAssociateMinPaths
	if opts.MinPaths != nil {
		minPaths = *opts.MinPaths
	}
	if minPaths < 1 {
		fmt.Fprintf(env.Stderr, "cairn: --min-paths must be at least 1, got %d\n", minPaths)
		return ExitUsage, nil
	}
	scope, scopeReason := ScopeOrReason(opts.Scope, opts.Repo)
	if scopeReason != "" {
		fmt.Fprintln(env.Stderr, scopeReason)
		return ExitUsage, nil
	}
	paths, err := readPathList(env, opts.PathsFrom)
	if err != nil {
		fmt.Fprintf(env.Stderr, "cairn: associate: cannot read --paths-from %s: %v\n", opts.PathsFrom, err)
		return ExitUsage, nil
	}

	alias, label, cache, err := readInstance(opts, scope)
	if err != nil {
		return 0, err
	}
	state, err := ResolveState(cache, opts.NoSync, "", opts.Timeout, alias)
	if err != nil {
		return 0, err
	}
	if state.ExitHint != 0 {
		fmt.Fprintln(env.Stderr, BannerNamed(state.Name, state.Detail, label))
		return state.ExitHint, nil
	}
	index, err := store.LoadStore(cache, "associated", store.VisibleScopeSet([]string{scope}))
	if err != nil {
		return 0, err
	}
	env.recordRead(alias, scope)
	malformed := index.MalformedIn(scope)
	// 🔴 A SCOPE THE CACHE DOES NOT HOLD IS AN ANSWER, NOT A USAGE ERROR — and it is
	// `recall`'s answer: status `scope-absent`, exit 0, so a caller branches on the
	// STATUS. It is deliberately the same answer for "never existed" and "not visible
	// to this credential" (the cache only ever holds what the token could read), and it
	// is never an empty `matched` list wearing a success: the status says no scope was
	// matched against.
	if !index.HasScope(scope) {
		if opts.JSON {
			doc := newAssociateDoc(scope, alias, cache, state, minPaths, StatusScopeAbsent)
			doc.ConsideredPaths = nonNil(paths)
			doc.UnmatchedPaths = nonNil(paths)
			doc.Malformed = malformedJSON(malformed)
			if err := writeJSON(env.Stdout, doc); err != nil {
				return 0, err
			}
			return ExitOK, nil
		}
		fmt.Fprintln(env.Stderr, BannerNamed(state.Name, state.Detail, label))
		fmt.Fprintf(env.Stdout, "%s\t%s\n", StatusScopeAbsent, scope)
		return ExitOK, nil
	}
	assoc, err := store.AssociatePaths(paths, index, scope, minPaths)
	if err != nil {
		fmt.Fprintf(env.Stderr, "cairn: associate: %v\n", err)
		return ExitUsage, nil
	}
	code := ExitOK
	if len(malformed) > 0 {
		code = ExitCorrupt
		for _, bad := range malformed {
			fmt.Fprintf(env.Stderr, "cairn: %s: malformed: %s\n", scope, bad.Line())
		}
	}

	if opts.JSON {
		doc := newAssociateDoc(scope, alias, cache, state, minPaths, StatusAssociated)
		doc.Matched = matchesJSON(assoc.Matched)
		doc.BelowThreshold = matchesJSON(assoc.BelowThreshold)
		doc.Ambiguous = ambiguousJSON(assoc.Ambiguous)
		doc.UnmatchedPaths = nonNil(assoc.UnmatchedPaths)
		doc.ConsideredPaths = nonNil(assoc.ConsideredPaths)
		doc.Malformed = malformedJSON(malformed)
		if err := writeJSON(env.Stdout, doc); err != nil {
			return 0, err
		}
		return code, nil
	}
	fmt.Fprintln(env.Stderr, BannerNamed(state.Name, state.Detail, label))
	for _, m := range assoc.Matched {
		fmt.Fprintf(env.Stdout, "%s\t%d path(s)\n", m.Entry.Ref(), m.PathCount())
	}
	for _, m := range assoc.BelowThreshold {
		fmt.Fprintf(env.Stdout, "below-threshold\t%s\t%d path(s)\n", m.Entry.Ref(), m.PathCount())
	}
	for _, a := range assoc.Ambiguous {
		fmt.Fprintf(env.Stdout, "ambiguous\t%s\t%s\n", a.Ref, strings.Join(a.Candidates, ","))
	}
	for _, p := range assoc.UnmatchedPaths {
		fmt.Fprintf(env.Stdout, "unmatched\t%s\n", p)
	}
	return code, nil
}

// readPathList reads one path per line from a file, or from stdin for `-`. Surrounding
// whitespace is trimmed and blank lines are skipped; nothing else is interpreted.
func readPathList(env Env, from string) ([]string, error) {
	var r io.Reader
	if from == "-" {
		r = env.Stdin
		if r == nil {
			r = os.Stdin
		}
	} else {
		f, err := os.Open(from)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	var out []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			out = append(out, line)
		}
	}
	return out, sc.Err()
}
