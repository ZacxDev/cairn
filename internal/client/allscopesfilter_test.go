package client

// `search --all-scopes` ON A MULTI-INSTANCE HOST MUST APPLY `--tag` AND `--ref-to`.
//
// 🔴 RED BEFORE THE FIX, FOR ONE REASON: the fan-out (`searchEveryInstance`) built its own
// `report.SearchOptions` by hand and that copy carried neither filter, so a filtered fan-out
// printed every hit the UNFILTERED search prints and exited 0 — a narrowing the caller asked
// for, silently not applied. The single-instance branch built its options correctly; the two
// constructions now go through one function (`searchOptionsFor`).

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// seedFilterEntries writes the three-entry shape the fan-out filter tests read on ONE
// instance: one entry carrying the tag, one carrying the ref, one carrying neither. Every body
// matches the query, so an unfiltered search returns all three and each filter has exactly one
// entry to KEEP and two to REMOVE.
func seedFilterEntries(t *testing.T, root, scope, suffix string) {
	t.Helper()
	write := func(name, frontmatter string) {
		dir := filepath.Join(root, scope)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := "---\nservice: " + name + "\nscope: " + scope + "\n" + frontmatter + "---\n\n" +
			"## What it is\n\nsynthetic.\n\n## Pointers\n\n- none\n\n" +
			"## Nuance / work-history\n\n- 2000-01-01: a bullet mentioning readiness.\n"
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tagged-"+suffix, "tags: [launch]\n")
	write("cited-"+suffix, "refs: [github:example-org/example-repo#101]\n")
	write("plain-"+suffix, "")
}

// filterFanOutHost is `twoInstanceHost` plus the three-entry filter shape on EACH instance.
// Entry names differ per instance (`-a` on the default instance, `-g` on the secondary), so a
// fan-out that searched one cache twice, or applied the filter on one instance only, prints a
// different set from the one asserted.
func filterFanOutHost(t *testing.T) {
	t.Helper()
	home := twoInstanceHost(t)
	seedFilterEntries(t, filepath.Join(home, ".cache", "subsystem-store"), "alpha-notes", "a")
	seedFilterEntries(t, filepath.Join(home, ".cache", "subsystem-store-secondary"),
		"gamma-notes", "g")
}

// hitLine is one rendered hunk header: `  [1.00 line] <scope>/<entry>  ## <section> …`.
var hitLine = regexp.MustCompile(`(?m)^  \[[0-9.]+ [a-z]+\] (\S+)  `)

// printedHits is every hunk's `<scope>/<entry>` in the order printed.
func printedHits(stdout string) []string {
	var hits []string
	for _, m := range hitLine.FindAllStringSubmatch(stdout, -1) {
		hits = append(hits, m[1])
	}
	return hits
}

// filterQuery matches every seeded body, and nothing the base `twoInstanceHost` entries hold.
const filterQuery = "readiness"

func TestAllScopesFanOutUnfilteredReturnsEveryEntry(t *testing.T) {
	// The POSITIVE CONTROL for the two filter tests below: with no filter the fan-out prints
	// all six entries, so each filter's smaller set is the filter's doing, and the hit parser
	// is shown able to count something other than zero.
	filterFanOutHost(t)
	code, stdout, stderr := capture(t, searchRun, fanOutOpts(filterQuery))
	if code != ExitOK {
		t.Fatalf("unfiltered fan-out: exit %d, want 0\n%s", code, stderr)
	}
	want := []string{
		"alpha-notes/cited-a", "alpha-notes/plain-a", "alpha-notes/tagged-a",
		"gamma-notes/cited-g", "gamma-notes/plain-g", "gamma-notes/tagged-g",
	}
	if got := printedHits(stdout); !slices.Equal(got, want) {
		t.Fatalf("unfiltered fan-out printed %v, want %v\n%s", got, want, stdout)
	}
}

func TestAllScopesFanOutAppliesTagOnEveryInstance(t *testing.T) {
	filterFanOutHost(t)
	opts := fanOutOpts(filterQuery)
	opts.Tag, opts.HasTag = "launch", true
	code, stdout, stderr := capture(t, searchRun, opts)
	if code != ExitOK {
		t.Fatalf("tag-filtered fan-out: exit %d, want 0\n%s", code, stderr)
	}
	want := []string{"alpha-notes/tagged-a", "gamma-notes/tagged-g"}
	if got := printedHits(stdout); !slices.Equal(got, want) {
		t.Fatalf("--tag launch over two instances printed %v, want exactly %v — the tag "+
			"filter was not applied on the fan-out\n%s", got, want, stdout)
	}
}

func TestAllScopesFanOutAppliesRefToOnEveryInstance(t *testing.T) {
	filterFanOutHost(t)
	opts := fanOutOpts(filterQuery)
	opts.RefTo, opts.HasRefTo = "github:example-org/example-repo#101", true
	code, stdout, stderr := capture(t, searchRun, opts)
	if code != ExitOK {
		t.Fatalf("ref-to-filtered fan-out: exit %d, want 0\n%s", code, stderr)
	}
	want := []string{"alpha-notes/cited-a", "gamma-notes/cited-g"}
	if got := printedHits(stdout); !slices.Equal(got, want) {
		t.Fatalf("--ref-to over two instances printed %v, want exactly %v — the ref-to "+
			"filter was not applied on the fan-out\n%s", got, want, stdout)
	}
}

func TestAllScopesFanOutRefusesAMalformedFilterBeforeReading(t *testing.T) {
	// The single-instance branch runs the reader's option ladder; the fan-out did not, so once
	// the filters reach it an unvalidated operand would too. Exit 2 with the reader's sentence
	// and NOTHING on stdout — no instance section was printed for a question that was refused.
	//
	// 🔴 "BEFORE READING" IS PINNED BY THE `every instance unreadable` ROWS, NOT BY THE OTHERS.
	// With both caches readable, a ladder moved INSIDE the walk (after `ResolveState` and the
	// unread-instance `continue`) still refuses at 2 on the first instance, so those rows are
	// green either way. With EVERY cache gone, that misplaced ladder is never reached: the run
	// prints the PARTIAL banner and exits 3. Only a ladder that runs before the walk answers 2.
	for _, tc := range []struct {
		name    string
		set     func(*Options)
		message string
	}{
		{"ref-to", func(o *Options) { o.RefTo, o.HasRefTo = "not-a-ref", true },
			"ref-to is not a well-formed"},
		{"tag", func(o *Options) { o.Tag, o.HasTag = "!!!", true },
			"normalizes to the empty string"},
		// A blank query is the same ladder's first rung. The fan-out used to answer it with
		// a no-match section per instance and exit 0.
		{"blank query", func(o *Options) { o.Query = "   " },
			"query must be a non-empty string"},
	} {
		for _, unreadable := range []bool{false, true} {
			name := tc.name
			if unreadable {
				name += "/every instance unreadable"
			}
			t.Run(name, func(t *testing.T) {
				filterFanOutHost(t)
				if unreadable {
					home := os.Getenv("HOME")
					for _, root := range []string{"subsystem-store", "subsystem-store-secondary"} {
						if err := os.RemoveAll(filepath.Join(home, ".cache", root)); err != nil {
							t.Fatal(err)
						}
					}
				}
				opts := fanOutOpts(filterQuery)
				tc.set(&opts)
				code, stdout, stderr := capture(t, searchRun, opts)
				if code != ExitUsage {
					t.Fatalf("malformed operand (%s) on the fan-out: exit %d, want %d\n%s",
						name, code, ExitUsage, stderr)
				}
				if !strings.Contains(stderr, tc.message) {
					t.Fatalf("stderr must carry the reader's refusal %q:\n%s", tc.message, stderr)
				}
				if strings.Contains(stderr, "PARTIAL") {
					t.Fatalf("a refused question reads no instance, so it has no PARTIAL:\n%s",
						stderr)
				}
				if stdout != "" {
					t.Fatalf("a refused fan-out prints nothing on stdout, got:\n%s", stdout)
				}
			})
		}
	}
}
