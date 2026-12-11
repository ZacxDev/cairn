package report

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// 🔴 THE `arcs/<scope>` LISTING AS JSON — `?format=json` on the pod, `cairn arcs --json` on the
// client — so a consumer can rank a repo's arcs by recency in ONE call, with no `arc-show` fan-out
// and no text parsing. It is the SAME [ArcsReport] the text listing renders (same `Arcs` derivation,
// same `VisibleTo` rule, same statuses), serialised; only the ORDER differs, and that on purpose.
//
// 🔴 THE PER-ARC FIELD SET IS MINIMAL BECAUSE SCHEMA 1 FREEZES IT: adding a field later is compatible,
// removing one is not. Everything else is one `arc/<home>/<slug>` read away.

// ArcsListSchema is the `schema` field of the JSON listing.
const ArcsListSchema = 1

// ArcsList is the JSON listing's document.
type ArcsList struct {
	Schema int `json:"schema"`
	// Status is the text listing's status token: `arcs-listed`, `no-arc-registered`, `scope-absent`
	// or `registrations-unconfigured`.
	Status string `json:"status"`
	Scope  string `json:"scope"`
	// Damaged is the journal's `Damaged()` fact (never its counts — the arcs rule).
	Damaged bool `json:"damaged"`
	// Arcs is never null. ORDER: newest `registered_at` first; ties by home, then slug, byte-wise.
	Arcs []ArcsListItem `json:"arcs"`
}

// ArcsListItem is one listed arc.
type ArcsListItem struct {
	Home   string `json:"home"`
	Slug   string `json:"slug"`
	Status string `json:"status"`
	// RegisteredAt is the pod's clock (RFC 3339, UTC) when the arc's LATEST registration was appended
	// — its last-update instant. An identical re-push appends nothing (`arc-unchanged`), so it moves
	// only when the arc changed. It is the sort key.
	RegisteredAt string `json:"registered_at"`
	// Summary is nil for an arc registered without one.
	Summary *ArcsListSummary `json:"summary"`
}

// ArcsListSummary carries the summary's source commit date — the date its own words are "as of".
type ArcsListSummary struct {
	CommittedAt string `json:"committed_at"`
}

// List is the report as the JSON document, sorted newest first (see [ArcsList.Arcs]).
func (r ArcsReport) List() ArcsList {
	out := ArcsList{Schema: ArcsListSchema, Status: r.Status, Scope: r.Scope, Damaged: r.Damaged,
		Arcs: []ArcsListItem{}}
	for _, a := range r.Arcs {
		item := ArcsListItem{Home: a.Home, Slug: a.Slug, Status: a.Status, RegisteredAt: a.RegisteredAt}
		if a.SummaryCommittedAt != "" {
			item.Summary = &ArcsListSummary{CommittedAt: a.SummaryCommittedAt}
		}
		out.Arcs = append(out.Arcs, item)
	}
	slices.SortStableFunc(out.Arcs, func(a, b ArcsListItem) int {
		// Compared as INSTANTS, not strings: a record carrying an offset other than `Z` must still
		// sort by when it happened. An unparseable stamp sorts after every parseable one.
		ta, ea := time.Parse(time.RFC3339, a.RegisteredAt)
		tb, eb := time.Parse(time.RFC3339, b.RegisteredAt)
		switch {
		case ea == nil && eb == nil && !ta.Equal(tb):
			return tb.Compare(ta)
		case (ea == nil) != (eb == nil):
			if ea == nil {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.Home, b.Home); c != 0 {
			return c
		}
		return strings.Compare(a.Slug, b.Slug)
	})
	return out
}

// JSON is the pod's body for `?format=json`: [ArcsReport.List], indented, with a trailing newline.
func (r ArcsReport) JSON() ([]byte, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r.List()); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}
