package client

import (
	"sort"
	"strconv"
	"strings"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/write"
)

// searchNotes is `cairn search --help`'s note on the machine-readable form. It states the one
// choice a consumer cannot infer from the field list: what an unreachable store prints.
const searchNotes = "--json prints ONE JSON document on stdout and nothing else (warnings stay on stderr;\n" +
	"the exit code is the same as without it): status, scope, query, threshold, served_from\n" +
	"(live|cache), entries_searched, hunks_total and hunks[] — each hunk with entry, heading,\n" +
	"path, line_start, line_end, score, kind, sensitivity, sensitivity_declared, text and, when an\n" +
	"attribution trailer names one, session. A run that answers nothing — a store unreachable\n" +
	"with no cache (exit 3), a usage error (exit 2), an unrouted scope — prints NO document:\n" +
	"an empty stdout means \"no answer\", never \"no hits\". With --all-scopes on a multi-instance\n" +
	"host the instances are merged into one document and each hunk names its instance; there\n" +
	"--json cannot combine with --ref-to or --tag (exit 2), because that fan-out does not\n" +
	"apply them."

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

// searchDoc is `search --json`. The first nine fields are the contract a consumer was built
// against and are never renamed; the rest are additive, in the README's sense.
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

	Exit               int              `json:"exit"`
	Warning            string           `json:"warning"`
	AllScopes          bool             `json:"all_scopes"`
	ScopesSearched     []string         `json:"scopes_searched"`
	MaxHits            int              `json:"max_hits"`
	RefTo              string           `json:"ref_to"`
	Tag                string           `json:"tag"`
	BestBelow          *jsonBestBelow   `json:"best_below"`
	Malformed          []jsonMalformed  `json:"malformed"`
	MalformedElsewhere []jsonMalformed  `json:"malformed_elsewhere"`
	MissHint           string           `json:"miss_hint"`
	Instances          []jsonSearchInst `json:"instances"`
	UnreadInstances    []string         `json:"unread_instances"`
}

// jsonSearchInst is one instance a search read: where, in what cache state, and what it said.
// A single-instance run has exactly one; the multi-instance `--all-scopes` fan-out has one per
// instance it COULD read, and names the rest in `unread_instances`.
type jsonSearchInst struct {
	Instance        string `json:"instance"`
	CacheRoot       string `json:"cache_root"`
	State           string `json:"state"`
	StateDetail     string `json:"state_detail"`
	ServedFrom      string `json:"served_from"`
	Status          string `json:"status"`
	Exit            int    `json:"exit"`
	EntriesSearched int    `json:"entries_searched"`
	HunksTotal      int    `json:"hunks_total"`
}

// jsonBestBelow is the near miss on a no-match: the best sub-threshold entry and its score.
type jsonBestBelow struct {
	Ref   string  `json:"ref"`
	Score float64 `json:"score"`
}

// jsonHunk is one printed hunk. Every field is a fact the text header prints for the same
// hunk, so the two forms cannot disagree about which lines matched.
type jsonHunk struct {
	Entry               string   `json:"entry"`
	Heading             string   `json:"heading"`
	Path                string   `json:"path"`
	LineStart           int      `json:"line_start"`
	LineEnd             int      `json:"line_end"`
	Score               float64  `json:"score"`
	Kind                string   `json:"kind"`
	Sensitivity         string   `json:"sensitivity"`
	SensitivityDeclared bool     `json:"sensitivity_declared"`
	DeclaredSensitivity string   `json:"declared_sensitivity"`
	Text                string   `json:"text"`
	Session             string   `json:"session,omitempty"`
	Sessions            []string `json:"sessions"`
	Instance            string   `json:"instance"`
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

func hunkJSON(h report.Hunk, instance string) jsonHunk {
	var sessions []string
	seen := map[string]bool{}
	for _, piece := range write.ParseAttributions(h.Lines).Pieces {
		if !seen[piece.Session] {
			seen[piece.Session] = true
			sessions = append(sessions, piece.Session)
		}
	}
	session := ""
	if len(sessions) > 0 {
		session = sessions[0]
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
		Text:     strings.Join(h.Lines, "\n"),
		Session:  session,
		Sessions: nonNil(sessions),
		Instance: instance,
	}
}

func hunksJSON(hunks []report.Hunk, instance string) []jsonHunk {
	out := make([]jsonHunk, 0, len(hunks))
	for _, h := range hunks {
		out = append(out, hunkJSON(h, instance))
	}
	return out
}

// searchJSON is the document for ONE instance's report.
func searchJSON(rep *report.SearchReport, state State, alias, cache string, code int,
	warning, missHint string, allScopes bool) searchDoc {
	var best *jsonBestBelow
	if rep.BestBelow != nil {
		best = &jsonBestBelow{Ref: rep.BestBelow.Ref, Score: rep.BestBelow.Score}
	}
	served := servedFrom(state)
	return searchDoc{
		Schema:             JSONSchema,
		Verb:               "search",
		Status:             rep.Status,
		Scope:              rep.Scope,
		Query:              rep.Query,
		Threshold:          rep.Threshold,
		ServedFrom:         served,
		EntriesSearched:    rep.EntriesSearched,
		HunksTotal:         rep.TotalHits,
		Hunks:              hunksJSON(rep.Hunks, alias),
		Exit:               code,
		Warning:            warning,
		AllScopes:          allScopes,
		ScopesSearched:     nonNil(rep.ScopesSearched),
		MaxHits:            rep.MaxHits,
		RefTo:              rep.RefTo,
		Tag:                rep.Tag,
		BestBelow:          best,
		Malformed:          malformedJSON(rep.Malformed),
		MalformedElsewhere: malformedJSON(rep.MalformedElsewhere),
		MissHint:           missHint,
		Instances: []jsonSearchInst{{
			Instance: alias, CacheRoot: cache, State: state.Name, StateDetail: state.Detail,
			ServedFrom: served, Status: rep.Status, Exit: code,
			EntriesSearched: rep.EntriesSearched, HunksTotal: rep.TotalHits,
		}},
		UnreadInstances: []string{},
	}
}

// mergeSearchDocs folds the per-instance documents of a multi-instance `--all-scopes` fan-out
// into one. Counts are summed; hunks are merged by score, descending, keeping instance order on
// a tie, and each one already names its instance. `served_from` is `live` only when EVERY
// instance read was live — one cached store makes the answer as old as that cache.
//
// Status: `search-hit` if any instance hit; otherwise the first instance's status that is not
// `search-no-match` (e.g. `search-unreadable`); otherwise `search-no-match`. `exit` is the
// worst code, which the caller passes in because an unread instance moves it too.
func mergeSearchDocs(docs []searchDoc, unread []string, worst int, missHint string) searchDoc {
	out := docs[0]
	out.Scope = "(all scopes)"
	out.AllScopes = true
	out.Exit = worst
	out.MissHint = missHint
	out.UnreadInstances = nonNil(unread)
	out.Status = report.StatusSearchNoMatch
	out.EntriesSearched, out.HunksTotal = 0, 0
	out.Hunks, out.ScopesSearched, out.Instances = nil, nil, nil
	out.Malformed, out.MalformedElsewhere = nil, nil
	out.BestBelow = nil
	var warnings []string
	fallback := ""
	for _, d := range docs {
		out.EntriesSearched += d.EntriesSearched
		out.HunksTotal += d.HunksTotal
		out.Hunks = append(out.Hunks, d.Hunks...)
		out.ScopesSearched = append(out.ScopesSearched, d.ScopesSearched...)
		out.Instances = append(out.Instances, d.Instances...)
		out.Malformed = append(out.Malformed, d.Malformed...)
		out.MalformedElsewhere = append(out.MalformedElsewhere, d.MalformedElsewhere...)
		if d.Warning != "" {
			warnings = append(warnings, d.Warning)
		}
		if d.ServedFrom != ServedLive {
			out.ServedFrom = ServedCache
		}
		if d.BestBelow != nil && (out.BestBelow == nil || d.BestBelow.Score > out.BestBelow.Score) {
			out.BestBelow = d.BestBelow
		}
		switch {
		case d.Status == report.StatusSearchHit:
			out.Status = report.StatusSearchHit
		case d.Status != report.StatusSearchNoMatch && fallback == "":
			fallback = d.Status
		}
	}
	if out.Status != report.StatusSearchHit && fallback != "" {
		out.Status = fallback
	}
	sort.SliceStable(out.Hunks, func(i, j int) bool { return out.Hunks[i].Score > out.Hunks[j].Score })
	out.Warning = strings.Join(warnings, "\n")
	out.Hunks = nonNil(out.Hunks)
	out.ScopesSearched = nonNil(out.ScopesSearched)
	out.Malformed = nonNil(out.Malformed)
	out.MalformedElsewhere = nonNil(out.MalformedElsewhere)
	return out
}
