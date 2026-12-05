package client

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/store"
	"github.com/ZacxDev/cairn/internal/write"
)

// =============================================================================
// PHASE 3a, CLIENT HALF: the bullet policy at the write verbs and `validate --file`,
// L2 citation pointers under `recall`/`search`, and an explicit L0 miss.
// (`claudedocs/plan-cairn-v1-phase3-slim-curated.md` §5.1, §5.3.)
// =============================================================================
//
// 🔴 THE RULES ARE `write.JudgeEntry`/`write.JudgeAppend`; THIS FILE ONLY DECIDES WHAT
// THE BASE IS AND HOW A VERDICT IS PRINTED. A second spelling of "what is a new
// bullet" or "what is a marker" here would be the duplicated predicate that drifts.
//
// EXIT CODES, each the convention its verb already uses for "change the request":
//   - `append`/`put`/`create`: `ExitWriteRefused` (6), the "do NOT retry
//     byte-for-byte" code the write protocol already branches on. The refusal is this
//     client's and comes before the write is sent (`put` may already have synced to
//     derive its base), and the sentence says the write was never sent.
//   - `validate --file`: `ExitCorrupt` (5), the code a draft the write would refuse
//     already gets.

// policyBase is the bytes a draft is judged against, and where they came from. `Data ==
// nil` means there is no base, so every journal bullet in the draft counts as new.
type policyBase struct {
	Data   []byte
	Source string // "flag", "cache", "derived" (put's live-synced base) or "none"
	Path   string
	// Why is printed in a refusal so the caller can see which base made the call.
	Why string
	// Unproven means the write HAS a base, but this client could not read it: `put
	// --if-match` with no cached copy at that revision. The freeze is then left to the pod.
	Unproven bool
}

// printKindAdvisory writes the kind findings to stderr, one header and one line per bullet.
// It prints nothing when there is nothing to report, so a clean write stays quiet.
func printKindAdvisory(env Env, label string, p write.BulletPolicy) {
	if len(p.Kinds) == 0 {
		return
	}
	mode := "advisory"
	if p.KindsRefused() {
		mode = "REFUSED"
	}
	fmt.Fprintf(env.Stderr, "cairn: %s: kind (%s): %d of %d new bullet(s) lead with no kind or an "+
		"unknown one — a new bullet should open with %s\n",
		label, mode, len(p.Kinds), p.NewBullets, kindVocabularyText())
	for _, f := range p.Kinds {
		what := "no kind"
		if f.Token != "" {
			what = "unknown kind " + store.PyRepr(f.Token)
		}
		fmt.Fprintf(env.Stderr, "cairn: %s:   %s: %s\n", label, what, oneLineOf(f.Line, 160))
	}
}

// kindVocabularyText is `conclusion:|decision:|gotcha:|pointer:`, `write`'s one spelling.
func kindVocabularyText() string { return write.KindVocabularyText() }

// policyRefusal applies both rules for a WRITE verb: prints the kind advisory, then
// returns the exit code and sentence of a refusal, or 0. The sentence is
// `write.BulletPolicy.Refusal`, the one the pod answers with for the same write.
//
// A base with `Unproven` set (`put --if-match` with no cached copy at that revision) is
// NOT judged for markers here: with no base every existing marker would read as added, so
// the refusal would be wrong as often as right (round-1 audit G3). The pod judges the same
// draft against the revision it holds, and the line printed says so.
func policyRefusal(env Env, label string, p write.BulletPolicy, base policyBase) int {
	if base.Unproven {
		fmt.Fprintf(env.Stderr, "cairn: %s: the OPEN:/RESOLVED freeze was not checked here (%s); the "+
			"store checks it against the revision it holds and refuses at 422 if this write adds a "+
			"marker\n", label, base.Why)
		return ExitOK
	}
	printKindAdvisory(env, label, p)
	if refusal := p.Refusal(base.Why); refusal != "" {
		fmt.Fprintf(env.Stderr, "🔴 cairn: %s: %s. Nothing was written: the write was "+
			"never sent.\n", label, refusal)
		return ExitWriteRefused
	}
	return ExitOK
}

// revisionOf is `sha256(bytes)[:16]`, the entry revision an `If-Match` names.
func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// cachedEntryFor is the cached file `put` would derive its revision from: `<ref>.md`, or
// the one `<ref>.*.md` variant. "" when there is not exactly one.
func cachedEntryFor(scopeDir, ref string) string {
	exact := ref + ".md"
	matches := anchoredNames(scopeDir, func(name string) bool { return name == exact })
	if len(matches) == 0 {
		matches = anchoredNames(scopeDir, func(name string) bool { return refVariantName(name, ref) })
	}
	if len(matches) != 1 {
		return ""
	}
	return filepath.Join(scopeDir, matches[0])
}

// explicitIfMatchBase is `put --if-match`'s base. That path does not sync, so the cached
// copy is the base ONLY when its bytes ARE the revision the caller named. Otherwise the
// base exists but is UNPROVEN here: the draft is not judged for markers by this client
// (with no base, an unchanged or reworded `OPEN:` would read as added), and the pod, which
// holds the revision, judges it instead (`policyRefusal`).
func explicitIfMatchBase(cache, scope, ref, ifMatch string) policyBase {
	path := cachedEntryFor(filepath.Join(cache, scope), ref)
	if path == "" {
		return policyBase{Source: "none", Unproven: true, Why: "no cached copy of " + scope + "/" + ref +
			" to compare the draft with"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return policyBase{Source: "none", Unproven: true, Why: "the cached copy could not be read (" +
			pyOSError(err) + ")"}
	}
	if got := revisionOf(data); got != ifMatch {
		return policyBase{Source: "none", Unproven: true, Path: path, Why: "the cached copy is revision " +
			got + ", not the --if-match " + ifMatch}
	}
	return policyBase{Data: data, Source: "cache", Path: path,
		Why: "the cached copy at revision " + ifMatch}
}

// sameFile is whether two paths name one file: the same path, or the same inode (a
// hard link, a symlink, `./x` against `x`). False when either cannot be stat'ed.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// validateBase is `validate --file`'s base: `--base PATH` when given; otherwise the
// routed instance's CACHED copy of the entry the draft will be written as, read without
// a sync (the verb is offline); otherwise none. A routing or cache failure is not an
// error here. It means there is no base, and the JSON document and any refusal say so.
//
// 🔴 A BASE THAT IS THE DRAFT ITSELF IS NO BASE (round-1 audit G2). `--file` pointed at the
// cached copy (or `--base` at the `--file`) compared the draft with itself, so a brand-new
// `OPEN:` written straight into the cache was "accepted". Such a base is discarded and the
// draft is judged with none, which the refusal and the JSON `base.source: none` say.
func validateBase(opts Options, scope, filename string) (policyBase, error) {
	if opts.Base != "" {
		data, err := os.ReadFile(opts.Base)
		if err != nil {
			return policyBase{}, err
		}
		if sameFile(opts.Base, opts.File) {
			return policyBase{Source: "none", Path: opts.Base, Why: "no base: --base " + opts.Base +
				" is the --file itself, so the draft would be compared with itself — pass the " +
				"entry's previous version"}, nil
		}
		return policyBase{Data: data, Source: "flag", Path: opts.Base, Why: "--base " + opts.Base}, nil
	}
	_, _, cache, err := readInstance(opts, scope)
	if err != nil {
		return policyBase{Source: "none", Why: "no base: the scope is not routed on this host, so " +
			"no cached copy was read — pass --base PATH"}, nil
	}
	path := filepath.Join(cache, scope, filename)
	data, err := os.ReadFile(path)
	if err != nil {
		return policyBase{Source: "none", Why: "no base: no cached copy at " + path +
			" (a new entry, or pass --base PATH)"}, nil
	}
	if sameFile(path, opts.File) {
		return policyBase{Source: "none", Path: path, Why: "no base: --file " + opts.File + " IS the " +
			"cached copy at " + path + ", so the draft would be compared with itself — edit a copy, " +
			"or pass --base PATH with the entry's previous version"}, nil
	}
	return policyBase{Data: data, Source: "cache", Path: path,
		Why: "the cached copy at " + path + " (not synced)"}, nil
}

// --- validate --json -----------------------------------------------------------------

// validateDoc is `validate --file … --json`, the versioned document (`schema: 1`).
type validateDoc struct {
	Schema   int               `json:"schema"`
	Verb     string            `json:"verb"`
	File     string            `json:"file"`
	Scope    string            `json:"scope"`
	Filename string            `json:"filename"`
	Exit     int               `json:"exit"`
	Accepted bool              `json:"accepted"`
	Refusal  string            `json:"refusal"`
	Base     validateDocBase   `json:"base"`
	Kinds    validateDocKinds  `json:"kinds"`
	Markers  validateDocMarker `json:"markers"`
}

type validateDocBase struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

type validateDocKinds struct {
	Enforcement string                `json:"enforcement"`
	Vocabulary  []string              `json:"vocabulary"`
	NewBullets  int                   `json:"new_bullets"`
	Missing     int                   `json:"missing"`
	Unknown     int                   `json:"unknown"`
	Findings    []validateDocKindFind `json:"findings"`
}

type validateDocKindFind struct {
	Kind string `json:"kind"`
	Line string `json:"line"`
}

type validateDocMarker struct {
	Base  write.MarkerCounts `json:"base"`
	Draft write.MarkerCounts `json:"draft"`
	// Requirements is the same pair under `## Requirements`, judged on its own.
	Requirements validateDocReqMarkers `json:"requirements"`
	Added        bool                  `json:"added"`
}

type validateDocReqMarkers struct {
	Base  write.MarkerCounts `json:"base"`
	Draft write.MarkerCounts `json:"draft"`
}

func newValidateDoc(file, scope, filename string, base policyBase, p write.BulletPolicy) validateDoc {
	doc := validateDoc{
		Schema: JSONSchema, Verb: "validate", File: file, Scope: scope, Filename: filename,
		Base: validateDocBase{Source: base.Source, Path: base.Path},
		Kinds: validateDocKinds{
			Enforcement: string(write.KindEnforcement),
			Vocabulary:  write.KindVocabulary,
			NewBullets:  p.NewBullets,
			Findings:    []validateDocKindFind{},
		},
		Markers: validateDocMarker{Base: p.Base, Draft: p.Draft, Added: p.MarkersAdded(),
			Requirements: validateDocReqMarkers{Base: p.BaseRequirements, Draft: p.DraftRequirements}},
	}
	for _, f := range p.Kinds {
		if f.Token == "" {
			doc.Kinds.Missing++
		} else {
			doc.Kinds.Unknown++
		}
		doc.Kinds.Findings = append(doc.Kinds.Findings, validateDocKindFind{Kind: f.Token, Line: f.Line})
	}
	return doc
}

// --- recall / search: L2 citation pointers and the explicit L0 miss --------------------

// citationPointer is one session an L0 bullet's attribution trailer names, and the
// bullets (by the label the report printed) that name it.
type citationPointer struct {
	Session string
	Labels  []string
}

// addPointer files one bullet's attribution under its session, keeping first-seen order.
func addPointer(out []citationPointer, index map[string]int, lines []string, label string) []citationPointer {
	attrs := write.ParseAttributions(lines)
	for _, piece := range attrs.Pieces {
		i, ok := index[piece.Session]
		if !ok {
			i = len(out)
			index[piece.Session] = i
			out = append(out, citationPointer{Session: piece.Session})
		}
		out[i].Labels = append(out[i].Labels, label)
	}
	return out
}

// recallPointers is every session named by a bullet the recall body printed. It walks the
// SAME bullets the renderer annotates with `[cb:…]`: the surfaced sections of each
// printed entry, grouped by `store.ParseJournalBullets`. Each bullet is labelled by that
// same citation token, so a pointer can be matched to a line above it.
func recallPointers(rep report.RecallReport) []citationPointer {
	var out []citationPointer
	index := map[string]int{}
	for _, e := range rep.Entries {
		for _, heading := range report.SurfacedHeadings {
			for _, b := range store.ParseJournalBullets(e.Sections[heading]) {
				out = addPointer(out, index, b.Lines, strings.TrimSpace(store.CitationToken(b.CitationID())))
			}
		}
	}
	return out
}

// searchPointers is every session named by a printed hunk. A hunk is labelled by the
// `<scope>/<file>:<start>` its own header prints, because search prints no `[cb:…]` token.
func searchPointers(rep report.SearchReport) []citationPointer {
	var out []citationPointer
	index := map[string]int{}
	for _, h := range rep.Hunks {
		out = addPointer(out, index, h.Lines, fmt.Sprintf("%s/%s:%d", h.Scope, h.Filename, h.Start))
	}
	return out
}

// citationBlock renders the pointers, or "" when no printed bullet names a session.
//
// 🔴 A BLOCK AFTER THE REPORT, NOT A SUFFIX ON EACH BULLET LINE, FOR TWO REASONS.
//   - The report text is `internal/report`'s and the pod serves the same bytes. Its
//     goldens are frozen contracts, so the client adds a block and leaves the shared
//     renderer alone.
//   - An agent echoes what it read back into writes (measured at 99.3% for one
//     consumer; see `write.citationTokenPattern`). The write path strips a `[cb:…]` or
//     `[cairn:…]` at the END of a bullet and nothing else, so a pointer appended to a
//     bullet line would end up in the prose of every echoed bullet and break the
//     content-hash dedupe. A separate block is never part of a bullet.
//
// 🔴 ARCHIVE MEMBERSHIP IS NOT CHECKED, AND THE BLOCK SAYS SO. The only existence check
// the log API offers is `log list --session ID`, one session per request against
// `cairn-ui`'s listener. That is a round trip per pointer, and it would make an offline,
// cache-served read depend on a second service. So a pointer is printed for every
// session a trailer names, and a session past L2 retention, or never captured, answers
// `not-found` when followed. `sessionClass` admits only `[A-Za-z0-9_.-]`, so a session
// id is shell-safe as printed.
func citationBlock(pointers []citationPointer) string {
	if len(pointers) == 0 {
		return ""
	}
	lines := []string{"", "L2 CITATIONS — the session that wrote each bullet above; read its source " +
		"with the command beside it (not checked against the archive: a session past L2 " +
		"retention, or never captured, answers not-found):"}
	for _, p := range pointers {
		lines = append(lines, "  "+citationCommand(p.Session)+"   ← "+strings.Join(p.Labels, " "))
	}
	return strings.Join(lines, "\n")
}

// l0MissStatuses are the report statuses that mean "L0 holds nothing for this question".
// The `*-unreadable` statuses are NOT in it: there L0 could not be read, which is not a
// miss, and the hint would claim one.
var l0MissStatuses = map[string]bool{
	report.StatusScopeAbsent:   true,
	report.StatusScopeEmpty:    true,
	report.StatusRefAbsent:     true,
	report.StatusRefToAbsent:   true,
	report.StatusTagAbsent:     true,
	report.StatusSearchNoMatch: true,
}

// l0MissLine is the explicit miss, or "" when the status is not a miss. `query` is what
// the L2 search should look for: the search query, or for `recall` the ref, the ref-to,
// the tag or the scope, the narrowest operand the caller gave.
func l0MissLine(status, query string) string {
	command := l0MissCommand(status, query)
	if command == "" {
		return ""
	}
	return "no L0 entry matches; try L2: " + command
}

// l0MissCommand is the L2 search a miss suggests, or "" when the status is not a miss.
//
// 🔴 `--all-repos`, ALWAYS (round-1 audit G4). `log search` covers the CURRENT repo's
// records by default and refuses outside a repo, while an L0 scope is often not the cwd's
// repo at all, so the repo-scoped default searched the wrong sessions or refused. The hint
// is a command to paste, so it must mean the same thing wherever it is pasted.
func l0MissCommand(status, query string) string {
	if !l0MissStatuses[status] {
		return ""
	}
	return "cairn log search " + shellQuote(query) + " --all-repos"
}

// citationCommand is the `log read` a pointer prints, one spelling for the text block and
// the `recall --json` `citations` array.
func citationCommand(session string) string {
	return "cairn log read " + session + " --from 1"
}

// recallMissQuery is the operand a recall miss should search L2 for.
func recallMissQuery(opts Options, scope string) string {
	switch {
	case opts.HasRef && opts.Ref != "":
		return opts.Ref
	case opts.HasRefTo && opts.RefTo != "":
		return opts.RefTo
	case opts.HasTag && opts.Tag != "":
		return opts.Tag
	}
	return scope
}

// shellQuote is POSIX single-quoting, so a printed command can be pasted as-is whatever
// the query holds.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
