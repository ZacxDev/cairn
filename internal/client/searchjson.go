package client

import (
	"strconv"
	"strings"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/write"
)

// searchNotes is `cairn search --help`'s note on the machine-readable form. It states the two
// choices a consumer cannot infer from the field list: what an unanswered run prints, and which
// flag `--json` refuses.
const searchNotes = "--json prints ONE JSON document on stdout and nothing else (warnings stay on stderr;\n" +
	"the exit code is the same as without it): schema, verb, status, scope, query, threshold,\n" +
	"served_from (live|cache), entries_searched, hunks_total and hunks[] — each hunk with entry,\n" +
	"heading, path, line_start, line_end, score, kind, sensitivity, sensitivity_declared,\n" +
	"declared_sensitivity, text and, when an attribution trailer names one, session; plus\n" +
	"state_detail, malformed and malformed_elsewhere. The cache banner goes to stderr. A run that\n" +
	"answers nothing — a store unreachable with no cache (exit 3), a usage error (exit 2), an\n" +
	"unrouted scope — prints NO document: an empty stdout means \"no answer\", never \"no hits\".\n" +
	"Exit 3 WITH a document is different: the scope was read but no entry in it parsed\n" +
	"(status search-unreadable; the reasons are in malformed).\n" +
	"--json cannot combine with --all-scopes (exit 2): the document answers for one scope."

// Served-from values: whether this run reached the store, or answered from the local cache.
const (
	ServedLive  = "live"
	ServedCache = "cache"
)

// servedFrom maps a cache State onto the document's two-valued `served_from`. 🔴 IT MUST BE
// CALLED ON THE STATE `ResolveState` RETURNED, BEFORE `emptyState` PROMOTES IT: the promotion
// renames a live read to `scope-empty`, and that run still reached the store.
func servedFrom(state State) string {
	if state.Name == StateLive {
		return ServedLive
	}
	return ServedCache
}

// jsonAllScopesRefusal is the one spelling of why `search --json --all-scopes` exits 2.
const jsonAllScopesRefusal = "search --json cannot combine with --all-scopes: the document " +
	"answers for ONE scope (pass --scope S or --repo R); the text form covers every scope."

// searchDoc is `search --json`. Every field after `verb` is the contract a consumer was built
// against and is never renamed or dropped; adding one is compatible, in the README's sense.
type searchDoc struct {
	Schema          int        `json:"schema"`
	Verb            string     `json:"verb"`
	Status          string     `json:"status"`
	Scope           string     `json:"scope"`
	Query           string     `json:"query"`
	Threshold       float64    `json:"threshold"`
	ServedFrom      string     `json:"served_from"`
	EntriesSearched int        `json:"entries_searched"`
	HunksTotal      int        `json:"hunks_total"`
	Hunks           []jsonHunk `json:"hunks"`

	// StateDetail is `recall --json`'s `state_detail`: the banner's detail sentence (how the
	// cache was reached, its age and revision). The banner itself goes to stderr.
	StateDetail string `json:"state_detail"`
	// Malformed and MalformedElsewhere are `recall --json`'s fields of the same names: entry
	// files in the searched scope that could not be read (so a hit from the rest is a partial
	// view of the scope), and rejects in other scopes. Both are computed by the search itself.
	Malformed          []jsonMalformed `json:"malformed"`
	MalformedElsewhere []jsonMalformed `json:"malformed_elsewhere"`
}

// jsonHunk is one printed hunk. Every field is a fact the text header prints for the same
// hunk, so the two forms cannot disagree about which lines matched.
type jsonHunk struct {
	Entry               string  `json:"entry"`
	Heading             string  `json:"heading"`
	Path                string  `json:"path"`
	LineStart           int     `json:"line_start"`
	LineEnd             int     `json:"line_end"`
	Score               float64 `json:"score"`
	Kind                string  `json:"kind"`
	Sensitivity         string  `json:"sensitivity"`
	SensitivityDeclared bool    `json:"sensitivity_declared"`
	DeclaredSensitivity string  `json:"declared_sensitivity"`
	Text                string  `json:"text"`
	Session             string  `json:"session,omitempty"`
}

// printedScore is the score as the text header prints it (`format(x, '.2f')`), as a number.
// Two decimals and not the raw double, so `score` in the document and `[0.89 line]` in the
// prose are the same value for the same hunk.
func printedScore(x float64) float64 {
	v, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	if err != nil {
		// Unreachable: FormatFloat's output always parses.
		return x
	}
	return v
}

func hunkJSON(h report.Hunk) jsonHunk {
	session := ""
	if pieces := write.ParseAttributions(h.Lines).Pieces; len(pieces) > 0 {
		session = pieces[0].Session
	}
	return jsonHunk{
		Entry:               h.Scope + "/" + h.Ref,
		Heading:             report.ShortHeading(h.Section),
		Path:                h.Scope + "/" + h.Filename,
		LineStart:           h.Start,
		LineEnd:             h.End(),
		Score:               printedScore(h.Score),
		Kind:                h.Basis,
		Sensitivity:         h.Sensitivity,
		SensitivityDeclared: h.SensitivityDeclared,
		DeclaredSensitivity: h.DeclaredSensitivity,
		// The lines as the report holds them; the text renderer adds only a 4-space indent.
		Text:    strings.Join(h.Lines, "\n"),
		Session: session,
	}
}

// searchJSON is the document for one scope's report.
func searchJSON(rep *report.SearchReport, readState State, stateDetail string) searchDoc {
	hunks := make([]jsonHunk, 0, len(rep.Hunks))
	for _, h := range rep.Hunks {
		hunks = append(hunks, hunkJSON(h))
	}
	return searchDoc{
		Schema:          JSONSchema,
		Verb:            "search",
		Status:          rep.Status,
		Scope:           rep.Scope,
		Query:           rep.Query,
		Threshold:       rep.Threshold,
		ServedFrom:      servedFrom(readState),
		EntriesSearched: rep.EntriesSearched,
		HunksTotal:      rep.TotalHits,
		Hunks:           hunks,

		StateDetail:        stateDetail,
		Malformed:          malformedJSON(rep.Malformed),
		MalformedElsewhere: malformedJSON(rep.MalformedElsewhere),
	}
}
