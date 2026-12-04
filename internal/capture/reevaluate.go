package capture

import (
	"errors"
	"slices"
	"sort"
	"strings"
)

// The one-off re-evaluation of EXISTING holds after the 2026-12-03 operator decision ([Decide]): a
// scope the routing table does not name is placed like `*` now, but `held` is FINAL in the state, so
// the sessions the old rule held stay held until an operator clears them. `--clear-held` cannot: every
// such hold on the measured host was LEGACY ([SessionState.HistoryKept] false), and a legacy hold is
// never clearable, because nothing in a legacy state proves the session was not WITHDRAWN — and a
// withdrawn session re-sent to the instance it was withdrawn from is refused 410 for good.
//
// So this mode does not decide from the state alone. It selects the holds the OLD rule made for an
// unnamed scope, re-decides each under the CURRENT rule, and asks the destination — the same position
// probe every first binding is sent, which stores nothing — whether it would take the session:
//
//   - a position: the destination has no deletion of this root, so clearing the hold is safe; the
//     next pass binds it (probing again) and ships it.
//   - 410: the destination holds a FINAL deletion of it — this agent's own earlier withdrawal, an
//     owner delete or retention, which only the SERVER's journal can tell apart. It is NOT cleared:
//     cleared, the next pass's first-binding probe would answer 410 and hold it again, silently. It is
//     reported `needs-server-restore` (internal/capture/README.md § *Restoring sessions a capture bug
//     deleted*).
//   - no answer: not cleared, reported, asked again on the next invocation.
//
// 🔴 THE `routed back to …, which deleted this session's transcript` HOLDS ARE EXCLUDED BY NAME
// (operator decision: those stay frozen), before anything else is looked at — even though their reason
// would never match the unnamed-scope text, the exclusion is stated, not incidental.

// Reevaluation outcomes.
const (
	// ReevalShip: the current rule places it, and the destination answered the probe with a position
	// — an apply clears the hold.
	ReevalShip = "ship"
	// ReevalUnprobed: the current rule places it, and no probe was made (no sink: a dry run given no
	// `-worker`). An apply always probes first.
	ReevalUnprobed = "unprobed"
	// ReevalNeedsRestore: the destination answered 410. Never cleared here.
	ReevalNeedsRestore = "needs-server-restore"
	// ReevalProbeFailed: the destination gave no usable answer. Not cleared; ask again.
	ReevalProbeFailed = "probe-failed"
	// ReevalStillHeld: the current rule still holds it (a scope in V the table routes to an
	// instance this host does not configure).
	ReevalStillHeld = "still-held"
	// ReevalExcluded: not an unnamed-scope routing hold, or one this mode must not touch.
	ReevalExcluded = "excluded"
)

// Reevaluation is one held session as the re-evaluation sees it: no transcript content.
type Reevaluation struct {
	HeldEntry
	// Outcome is one of the Reeval* constants; Detail says why.
	Outcome, Detail string
	// Target is the instance the current rule ships it to ("" when it does not), OwnerOnly whether
	// it would be owner-only there.
	Target    string
	OwnerOnly bool
	// Bytes is the size of the session's transcript files under the Claude Code root, -1 when
	// unknown (an opencode session, whose transcript lives in opencode's database, or a Claude Code
	// one not found under the root).
	Bytes int64
}

// legacyUnnamedHold reports whether `reason` is the hold text the PRE-2026-12-03 rule wrote for a
// scope it could not route: "scope X routes to no configured instance". That text was written for an
// UNNAMED scope on a multi-instance host AND for a scope named for an unconfigured alias, so matching
// it only SELECTS a candidate — [Decide] over the session's V says which it was.
func legacyUnnamedHold(reason string) bool {
	return strings.HasPrefix(reason, "scope ") && strings.HasSuffix(reason, " routes to no configured instance")
}

// frozenDeletedHold reports a hold the operator froze: the session was routed back to an instance
// that deleted its transcript ([Agent.route]'s probe on a move).
func frozenDeletedHold(reason string) bool {
	return strings.HasPrefix(reason, "routed back to ") && strings.Contains(reason, "which deleted this session's transcript")
}

// ReevaluateHeld classifies every held session (sorted by root). It probes the destination of each
// candidate through [Agent.Sink] when one is set and [Agent.Uploadable] admits the destination; with
// no Sink it probes nothing. It WRITES NOTHING: neither the state nor the instance (a probe stores
// nothing).
func (a *Agent) ReevaluateHeld() []Reevaluation {
	held := a.State.Held()
	bytesByRoot := a.claudeBytes()
	out := make([]Reevaluation, 0, len(held))
	for _, e := range held {
		r := Reevaluation{HeldEntry: e, Bytes: -1}
		if n, ok := bytesByRoot[e.Root]; ok {
			r.Bytes = n
		}
		ss := a.State.Sessions[e.Root]
		switch {
		case frozenDeletedHold(e.Reason):
			r.Outcome, r.Detail = ReevalExcluded, "frozen by operator decision: routed back to an instance that deleted it"
		case !legacyUnnamedHold(e.Reason):
			r.Outcome, r.Detail = ReevalExcluded, "not an unnamed-scope routing hold"
		case e.Deleted != "":
			r.Outcome, r.Detail = ReevalExcluded, "instance "+e.Deleted+" answered that its transcript was deleted there"
		case e.Instance != "":
			r.Outcome, r.Detail = ReevalExcluded, "its prefix is bound to instance "+e.Instance
		default:
			a.reevaluate(&r, ss)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	return out
}

func (a *Agent) reevaluate(r *Reevaluation, ss *SessionState) {
	// Not bound (checked by the caller), and f1 false: F1 defers only a BOUND session, and its `*` is
	// a fact about a run this mode is not.
	dec := Decide(ss.V, Repo{}, a.Routing, RepoRules{Uploadable: a.Uploadable})
	switch {
	case dec.Held:
		r.Outcome, r.Detail = ReevalStillHeld, dec.Reason
		return
	case dec.Deferred || dec.Instance == "":
		r.Outcome, r.Detail = ReevalStillHeld, "the current rule places it nowhere this run: "+dec.Reason
		return
	}
	r.Target, r.OwnerOnly = dec.Instance, dec.OwnerOnly
	hint := ""
	switch {
	case slices.Contains(r.WithdrawnFrom, dec.Instance):
		hint = "; the state records a withdrawal from " + dec.Instance + ", so expect 410"
	case !r.HistoryKept:
		hint = "; legacy state: a withdrawal may be unrecorded"
	}
	if a.Sink == nil || !a.uploadable(dec.Instance) {
		r.Outcome, r.Detail = ReevalUnprobed, dec.Reason+" (destination not probed"+hint+")"
		return
	}
	_, err := a.Sink.Position(Upload{Instance: dec.Instance, Root: r.Root, Runtime: probeRuntime(ss), Declared: ss.Declared}, "main")
	switch {
	case errors.Is(err, ErrDeleted):
		r.Outcome, r.Detail = ReevalNeedsRestore, "instance "+dec.Instance+" answered 410 (withdrawn or deleted there): "+
			"the server's deletion journal decides whether it may be restored; not cleared"
	case err != nil:
		r.Outcome, r.Detail = ReevalProbeFailed, "instance "+dec.Instance+" could not be asked: "+err.Error()
	default:
		r.Outcome, r.Detail = ReevalShip, dec.Reason
	}
}

func (a *Agent) uploadable(alias string) bool { return a.Uploadable == nil || a.Uploadable[alias] }

// ApplyReevaluation clears the hold of every [ReevalShip] entry in `rs` whose state is STILL the hold
// that was evaluated (held, same reason, unbound, not deleted) — re-read here, at the moment of the
// write, not trusted from the evaluation. Only `held` and `held_reason` move, as [State.ClearHeld]'s.
// It does not save: the caller does, under the run lock.
func (s *State) ApplyReevaluation(rs []Reevaluation) (cleared []Reevaluation) {
	for _, r := range rs {
		if r.Outcome != ReevalShip {
			continue
		}
		ss := s.Sessions[r.Root]
		if ss == nil || !ss.Held || ss.HeldReason != r.Reason || ss.Instance != "" || ss.Deleted != "" ||
			!legacyUnnamedHold(ss.HeldReason) {
			continue
		}
		ss.Held, ss.HeldReason = false, ""
		cleared = append(cleared, r)
	}
	return cleared
}

// claudeBytes is the size on disk of every Claude Code session under [Agent.ClaudeRoot] — its main
// JSONL, subagent streams and blobs — by root. Read-only; a root it cannot read answers nothing.
func (a *Agent) claudeBytes() map[string]int64 {
	out := map[string]int64{}
	sessions, _, closeAll, err := a.claudeSessions()
	defer closeAll()
	if err != nil {
		return out
	}
	for _, cs := range sessions {
		var n int64
		for _, p := range cs.Streams {
			if info, err := statIn(cs.In, p); err == nil {
				n += info.Size()
			}
		}
		for _, p := range cs.Blobs {
			if info, err := statIn(cs.In, p); err == nil {
				n += info.Size()
			}
		}
		out[cs.Root] = n
	}
	return out
}
