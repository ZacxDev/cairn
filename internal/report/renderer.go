package report

import (
	"slices"
	"strconv"

	"github.com/ZacxDev/cairn/internal/arcs"
	"github.com/ZacxDev/cairn/internal/codesrc"
	"github.com/ZacxDev/cairn/internal/hostid"
	"github.com/ZacxDev/cairn/internal/store"
)

// Reader is the Renderer, and it is the ONLY type in this package that knows it is being
// called by a server.
//
// 🔴 IT IS DELIBERATELY THIN, BECAUSE THE CLI IS THE OTHER CALLER. The pod needs "give me
// the four-state status, the exit code and the bytes"; a CLI needs the REPORT — to emit
// JSON, to add its own header lines, to decide its own exit. So the work lives in `Recall`,
// `Search`, `RecallReport.RenderText`, `SearchReport.RenderText` and `ExitFor`, each of
// which takes and returns plain values, and this type only composes them. Nothing in this
// package imports `net/http`, reads server configuration, or returns an error a non-HTTP
// caller cannot classify.
type Reader struct {
	// Host is "whose disk is this", injected so a test can pin the one line of output that
	// is deliberately machine-dependent. nil means hostid.ThisHost.
	//
	// ⚠ IT IS A SEAM AND NOT A SETTING. A deployment does not choose its identity here —
	// `CAIRN_HOST` and `/etc/machine-id` do, through hostid — and a caller that passed a
	// constant would be stating one host's store as the fleet's, which is the one claim the
	// host line exists to prevent.
	Host func() string
}

func (rd Reader) host() string {
	if rd.Host != nil {
		return rd.Host()
	}
	return hostid.ThisHost()
}

// Recall renders one `/recall` request.
//
// 🔴 IT AND `Search` PASS NO INSTANCE TO `RenderText`, AND THAT IS A STATEMENT ABOUT THE POD
// RATHER THAN A DEFAULT NOBODY REVISITED. This is the `Renderer` the SERVER hands
// `internal/api`, and a pod serves exactly ONE store: there is no second place its answer
// could have come from, so the caveat's multi-instance clause would be false of it on every
// request. The CLI is the caller that can have several, and it reaches `RenderText` directly
// rather than through this type — see `internal/client`.
func (rd Reader) Recall(storeRoot string, opts RecallOptions, visible store.ScopeSet) (Rendered, error) {
	rep, err := Recall(storeRoot, opts, visible)
	if err != nil {
		return Rendered{}, err
	}
	// ⚠ THE LABEL IS THE REPORT'S NORMALIZED SCOPE, NOT THE CALLER'S SPELLING, and it is
	// the recall side's only difference from the search side here. The exit decision reads
	// it, and the sentence it lands in names a directory.
	code, warning := ExitFor(rep.Status, rep.Scope+"/", rep.Malformed)
	return Rendered{
		Status:  rep.Status,
		Scope:   rep.Scope,
		Exit:    code,
		Text:    rep.RenderText(rd.host(), nil, ""),
		Warning: warning,
	}, nil
}

// Search renders one `/search` request.
func (rd Reader) Search(storeRoot string, opts SearchOptions, visible store.ScopeSet) (Rendered, error) {
	rep, err := Search(storeRoot, opts, visible)
	if err != nil {
		return Rendered{}, err
	}
	code, warning := ExitFor(rep.Status, rep.Label(), rep.Malformed)
	return Rendered{
		Status:  rep.Status,
		Scope:   rep.Scope,
		Exit:    code,
		Text:    rep.RenderText(rd.host(), nil, ""),
		Warning: warning,
	}, nil
}

// Sessions renders one `/sessions` request.
//
// ⚠ UNLIKE `Recall` AND `Search` IT NEEDS NO HOST: the sessions report names no machine and no path,
// which is what lets the pod's body and the CLI's stdout carry the same report bytes.
func (rd Reader) Sessions(storeRoot, scope string, visible store.ScopeSet) (Rendered, error) {
	rep, err := Sessions(storeRoot, scope, visible)
	if err != nil {
		return Rendered{}, err
	}
	code, warning := rep.Exit()
	return Rendered{
		Status:  rep.Status,
		Scope:   rep.Scope,
		Exit:    code,
		Text:    rep.RenderText(),
		Warning: warning,
	}, nil
}

// Arcs renders one `/arcs/<scope>` request. Like `Sessions` it needs no host: the body names no
// machine and no path.
func (rd Reader) Arcs(storeRoot, scope string, visible store.ScopeSet, snap *arcs.Snapshot) (Rendered, error) {
	rep, err := Arcs(storeRoot, scope, visible, snap)
	if err != nil {
		return Rendered{}, err
	}
	return Rendered{Status: rep.Status, Scope: rep.Scope, Exit: rep.Exit(), Text: rep.RenderText()}, nil
}

// Arc renders one `/arc/<home>/<slug>` request.
//
// ⚠ `Scope` IS LEFT EMPTY: the answer is about an arc, and on `arc-unregistered` it deliberately
// names no scope at all.
//
// `View` is set only on `arc-found` AND only when the request named a view (`view.Named`): an
// unregistered or unconfigured answer is the same bytes in every view (`RenderView`), so naming a view
// there would be a claim about a rendering that did not happen — and the one header that differed
// would tell a hidden arc from an absent one; and a request naming no view gets the pre-views headers.
func (rd Reader) Arc(storeRoot, home, slug string, visible store.ScopeSet, snap *arcs.Snapshot, view ArcView) (Rendered, error) {
	rep, err := Arc(storeRoot, home, slug, visible, snap)
	if err != nil {
		return Rendered{}, err
	}
	rendered := Rendered{Status: rep.Status, Exit: rep.Exit(), Text: rep.RenderView(view)}
	if rep.Status == StatusArcFound && view.Named {
		rendered.View = view.Mode
	}
	return rendered, nil
}

// ArcsCheck renders one `/arcs/<scope>?check=1` request. Its status and exit come from
// `ArcsCheckExit`, the one mapping the client also consults.
func (rd Reader) ArcsCheck(storeRoot, scope string, allScopes bool, visible store.ScopeSet, snap *arcs.Snapshot) (Rendered, error) {
	rep, err := ArcsCheck(storeRoot, scope, allScopes, visible, snap)
	if err != nil {
		return Rendered{}, err
	}
	return Rendered{Status: rep.Status, Scope: rep.Scope, Exit: rep.Exit(), Text: rep.RenderText()}, nil
}

// ExitFor is the exit code, and the one warning line that goes with it. ONE decision site,
// for both report types.
//
// 🔴 CONTENT SERVED ⇒ 0; NOTHING READABLE ⇒ 3. A consumer branches on zero/non-zero and its
// instruction is "print the warning verbatim, note that recall was unavailable, and
// continue". That instruction is TRUE only when recall really was unavailable — a scope with
// 2 good entries and 1 malformed one has just served both good ones, and exiting non-zero
// would throw them away to report a defect the output already names, loudly, in band.
//
// 🔴 IT REUSES 3 RATHER THAN MINTING A CODE. 3 is already "the store is broken" for this
// CLI, the documented handling is identical for all of them, and a fourth code would need
// every consumer to learn it before it changed any behaviour — a declaration no code path
// honours.
//
// 🔴 THE WARNING IS RETURNED, NOT PRINTED, AND THAT IS THE ONE DELIBERATE DIFFERENCE FROM
// THE ORACLE. There it writes to `sys.stderr` from inside the library, which is why the pod
// gets the sentence in its log for free — and which is also a library deciding where a
// caller's diagnostics go. Returning it keeps the sentence identical while letting the pod
// put it on stderr and a CLI put it wherever its own convention says. The caller that drops
// it is the caller that loses the signal, so both callers forward it.
func ExitFor(status, label string, malformed []store.MalformedEntry) (int, string) {
	return exitFor(status, label, malformed, "on stdout")
}

// ExitForDocument is ExitFor for a caller whose stdout is a JSON document rather than the
// text report: the SAME code and the SAME sentence, except that it points at the document's
// `malformed` field, which is where the per-entry reasons are in that form.
func ExitForDocument(status, label string, malformed []store.MalformedEntry) (int, string) {
	return exitFor(status, label, malformed, "in the JSON document's `malformed` field")
}

func exitFor(status, label string, malformed []store.MalformedEntry, where string) (int, string) {
	if !slices.Contains(UnreadableStatuses, status) {
		return 0, ""
	}
	n := len(malformed)
	return 3, "subsystem-recall: " + status + ": all " + strconv.Itoa(n) + " entry file" +
		plural(n) + " under `" + label + "` are MALFORMED — nothing could be read, so recall " +
		"was unavailable. This is NOT an empty scope and NOT 'nothing recorded yet'. " +
		"Per-entry reasons are " + where + "; check a scope with `cairn validate --scope <scope>`, " +
		"which names each file that fails to parse."
}

// Sources renders one `/sources/<scope>` request. `snap` is nil when the pod has no sources
// journal configured.
func (rd Reader) Sources(storeRoot, scope string, visible store.ScopeSet, snap *codesrc.Snapshot) (Rendered, error) {
	rep, err := Sources(storeRoot, scope, visible, snap)
	if err != nil {
		return Rendered{}, err
	}
	return Rendered{Status: rep.Status, Scope: rep.Scope, Exit: rep.Exit(), Text: rep.RenderText()}, nil
}
