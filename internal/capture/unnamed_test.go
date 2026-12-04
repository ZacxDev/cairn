package capture

// The operator decision of #330: a scope the routing table does NOT NAME is placed like `*` — the
// session ships to the default instance OWNER-ONLY — instead of HOLDING the session. The hold is
// kept only for a scope the table explicitly routes to an instance this host does not configure.
//
// Why it mattered: `scopeuse` takes header-shaped text anywhere in a transcript (grep output, a
// source read, assistant prose) as a read, so a fixture name like `alpha-notes` in a test's output
// froze a whole session for good — and holding an already-shipped session WITHDREW it first.
// Measured on a two-instance host: 14 of 15 such holds were fixture names.
//
// Synthetic throughout: `twoInstances` (personal, client) names `alpha-notes` and `beta-notes`, so
// `gamma-notes` is a scope the table does not name.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/client"
)

// unnamedRead is a recorded read of `gamma-notes`, a scope `twoInstances`' table does not name.
var unnamedRead = strings.Replace(betaRead, "beta-notes", "gamma-notes", 1)

// TestAnUnnamedScopeIsPlacedOwnerOnlyOnTheDefault is the routing rule itself. Red at origin/main:
// every case was `Held: true` ("scope gamma-notes routes to no configured instance").
func TestAnUnnamedScopeIsPlacedOwnerOnlyOnTheDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    []string
	}{
		{"alone", []string{"gamma-notes"}},
		{"beside a default-instance scope", []string{"alpha-notes", "gamma-notes"}},
		// The other instance's scope does not win: an unnamed scope forces the default, as `*` does,
		// in either order.
		{"beside the other instance's scope", []string{"beta-notes", "gamma-notes"}},
		{"before the other instance's scope", []string{"gamma-notes", "beta-notes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.v, Repo{}, twoInstances, RepoRules{})
			if d.Held || d.Deferred {
				t.Fatalf("V=%v → held/deferred (%s); an unnamed scope must be placed", tc.v, d.Reason)
			}
			if d.Instance != "personal" || !d.OwnerOnly || !d.DeclaresStar() {
				t.Fatalf("V=%v → %+v, want personal, owner-only, declared", tc.v, d)
			}
		})
	}
	if d := Decide([]string{"gamma-notes"}, Repo{}, twoInstances, RepoRules{}); d.OwnerOnlyBy != OwnerOnlyUnnamedScope ||
		d.Reason != "scope gamma-notes is not in the routing table (treated as *): shipped to personal, owner-only" {
		t.Fatalf("an unnamed scope alone → cause %v, reason %q", d.OwnerOnlyBy, d.Reason)
	}
	// With NO table at all on a two-instance host every scope is unnamed: placed the same way.
	noTable := client.Routing{Instances: twoInstances.Instances}
	if d := Decide([]string{"alpha-notes"}, Repo{}, noTable, RepoRules{}); d.Held || d.Instance != "personal" || !d.OwnerOnly {
		t.Fatalf("two instances, no table → %+v, want personal owner-only", d)
	}
}

// TestAnUnnamedScopeShipsOwnerOnlyAndIsNeitherHeldNorWithdrawn drives the agent: a NEW session that
// read an unnamed scope ships to the default instance with `*` declared. Red at origin/main: held,
// nothing shipped.
func TestAnUnnamedScopeShipsOwnerOnlyAndIsNeitherHeldNorWithdrawn(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	appendTo(t, filepath.Join(e.claude, s.Project, s.ID+".jsonl"), unnamedRead)
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	sum := mustRun(t, a)
	ss := a.State.Sessions[s.ID]
	if sum.Held != 0 || ss.Held || sum.Withdrawn != 0 {
		t.Fatalf("%+v held=%v (%s) — want shipped, not held", sum, ss.Held, ss.HeldReason)
	}
	if !slices.Contains(ss.V, "gamma-notes") {
		t.Fatalf("CONTROL: the session did not record the unnamed scope: V=%v", ss.V)
	}
	if ss.Instance != "personal" || !e.sink.has("personal", s.ID) || e.sink.has("client", s.ID) {
		t.Fatalf("bound to %q; on personal=%v client=%v — want personal only", ss.Instance,
			e.sink.has("personal", s.ID), e.sink.has("client", s.ID))
	}
	if !slices.Contains(e.sink.declared["personal/"+s.ID], "*") || !slices.Contains(ss.Declared, "*") {
		t.Fatalf("not declared owner-only: sink %v, state %v", e.sink.declared["personal/"+s.ID], ss.Declared)
	}
}

// TestAShippedSessionThatReadsAnUnnamedScopeIsNotWithdrawn is the measured damage: a session already
// on the default instance gains an unnamed scope. Red at origin/main: it was WITHDRAWN from personal
// and held. Now it stays, its new record ships there, and `*` is declared from then on.
func TestAShippedSessionThatReadsAnUnnamedScopeIsNotWithdrawn(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	path := filepath.Join(e.claude, s.Project, s.ID+".jsonl")
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	mustRun(t, a)
	shipped := len(spooled(t, e, "personal", s.ID, "main"))
	if shipped == 0 || a.State.Sessions[s.ID].Instance != "personal" {
		t.Fatal("CONTROL: run 1 did not ship the session to personal")
	}
	appendTo(t, path, unnamedRead)
	sum := mustRun(t, a)
	ss := a.State.Sessions[s.ID]
	if sum.Withdrawn != 0 || len(e.sink.withdrawn["personal"]) != 0 || len(ss.WithdrawnFrom) != 0 {
		t.Fatalf("the session was WITHDRAWN: %+v withdrawn=%v", sum, e.sink.withdrawn)
	}
	if sum.Held != 0 || ss.Held || ss.Instance != "personal" {
		t.Fatalf("run 2: %+v held=%v (%s) bound=%q — want still shipping to personal", sum, ss.Held, ss.HeldReason, ss.Instance)
	}
	if got := len(spooled(t, e, "personal", s.ID, "main")); got != shipped+1 {
		t.Fatalf("the record that read the unnamed scope did not ship (%d → %d)", shipped, got)
	}
	if !slices.Contains(e.sink.declared["personal/"+s.ID], "*") {
		t.Fatalf("not declared owner-only after the unnamed read: %v", e.sink.declared["personal/"+s.ID])
	}
}

// TestAScopeRoutedToAnUnconfiguredAliasIsStillHeldAndSaysWhy: the one routing hold left, with a reason
// that says what it is. The hold itself is an INVARIANT GUARD (green at origin/main too); the reason
// text is new (red there: "routes to no configured instance", which also described unnamed scopes).
func TestAScopeRoutedToAnUnconfiguredAliasIsStillHeldAndSaysWhy(t *testing.T) {
	r := client.Routing{Instances: twoInstances.Instances, RoutesSource: "the test's table",
		Routes: map[string]string{"alpha-notes": "personal", "delta-notes": "elsewhere"}}
	for _, v := range [][]string{{"delta-notes"}, {"alpha-notes", "delta-notes"}, {"gamma-notes", "delta-notes"}, {"*", "delta-notes"}} {
		d := Decide(v, Repo{}, r, RepoRules{})
		if !d.Held || d.Reason != "scope delta-notes is routed by the table to instance elsewhere, which this host does not configure" {
			t.Fatalf("V=%v → %+v, want HELD naming the unconfigured alias", v, d)
		}
	}
}

// TestStarIsUnchanged: `*` keeps its own cause and placement (INVARIANT GUARD — green at origin/main).
func TestStarIsUnchanged(t *testing.T) {
	d := Decide([]string{"*", "beta-notes"}, Repo{}, twoInstances, RepoRules{})
	if d.Held || d.Instance != "personal" || d.OwnerOnlyBy != OwnerOnlyStar {
		t.Fatalf("`*` → %+v, want personal, OwnerOnlyStar", d)
	}
	if d := Decide([]string{"*"}, Repo{}, oneInstance, RepoRules{}); d.Held || d.OwnerOnly {
		t.Fatalf("one-instance `*` → %+v", d)
	}
}

// --- the re-evaluation of EXISTING holds -------------------------------------------------------------

const legacyGamma = "scope gamma-notes routes to no configured instance"

// reevalRouting is twoInstances plus `delta-notes` explicitly routed to an alias this host lacks.
var reevalRouting = client.Routing{Instances: twoInstances.Instances, RoutesSource: "the test's table",
	Routes: map[string]string{"alpha-notes": "personal", "beta-notes": "client", "delta-notes": "elsewhere"}}

func reevalState() *State {
	return &State{Schema: 1, Sessions: map[string]*SessionState{
		// eligible: an unnamed scope, legacy history.
		"r-ship": {Runtime: "claude", Held: true, HeldReason: legacyGamma, V: []string{"gamma-notes"}},
		// eligible: unnamed beside the other instance's scope → personal, owner-only.
		"r-cross": {Runtime: "opencode", Held: true, HeldReason: legacyGamma, V: []string{"beta-notes", "gamma-notes"}, HistoryKept: true},
		// the old text, but the scope IS named — for an unconfigured alias: still held.
		"r-unconfigured": {Runtime: "claude", Held: true, HeldReason: "scope delta-notes routes to no configured instance",
			V: []string{"delta-notes"}},
		// eligible under the rule, but WITHDRAWN on the server: the probe answers 410.
		"r-withdrawn": {Runtime: "claude", Held: true, HeldReason: legacyGamma, V: []string{"gamma-notes"}},
		// operator-frozen; one bound, one not — the unbound one would otherwise look placeable.
		"r-frozen": {Runtime: "claude", Held: true, Instance: "personal", V: []string{"beta-notes"},
			HeldReason: "routed back to client, which deleted this session's transcript: kept on personal"},
		"r-frozen-unbound": {Runtime: "claude", Held: true, V: []string{"gamma-notes"},
			HeldReason: "routed back to client, which deleted this session's transcript: kept on personal"},
		"r-other":   {Runtime: "claude", Held: true, HeldReason: "prefix not withdrawn: not held by this owner and host on client", V: []string{"gamma-notes"}},
		"r-notheld": {Runtime: "claude", V: []string{"gamma-notes"}},
	}}
}

func reevalAgent(t *testing.T, withSink bool) (*Agent, *memSink) {
	t.Helper()
	a := &Agent{State: reevalState(), ClaudeRoot: t.TempDir(), Routing: reevalRouting, Log: &bytes.Buffer{}}
	sink := newMemSink()
	sink.deletedOn = map[string]bool{"personal/r-withdrawn": true}
	if withSink {
		a.Sink = sink
	}
	return a, sink
}

func outcomes(rs []Reevaluation) map[string]string {
	out := map[string]string{}
	for _, r := range rs {
		out[r.Root] = r.Outcome
	}
	return out
}

func stateJSON(t *testing.T, s *State) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantOutcomes(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("outcomes %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: outcome %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}

// TestReevaluateDryRunListsTheRightSetAndChangesNothing: no sink, so nothing is probed; the state is
// byte-identical afterwards.
func TestReevaluateDryRunListsTheRightSetAndChangesNothing(t *testing.T) {
	a, sink := reevalAgent(t, false)
	before := stateJSON(t, a.State)
	rs := a.ReevaluateHeld()
	wantOutcomes(t, outcomes(rs), map[string]string{
		"r-ship": ReevalUnprobed, "r-cross": ReevalUnprobed, "r-withdrawn": ReevalUnprobed,
		"r-unconfigured": ReevalStillHeld, "r-frozen": ReevalExcluded, "r-frozen-unbound": ReevalExcluded, "r-other": ReevalExcluded,
	})
	for _, r := range rs {
		if r.Outcome == ReevalUnprobed && (r.Target != "personal" || !r.OwnerOnly) {
			t.Fatalf("%s → target %q owner-only=%v, want personal owner-only", r.Root, r.Target, r.OwnerOnly)
		}
		if strings.HasPrefix(r.Root, "r-frozen") && !strings.Contains(r.Detail, "frozen by operator decision") {
			t.Fatalf("%s was excluded, but not as operator-frozen: %q", r.Root, r.Detail)
		}
	}
	if after := stateJSON(t, a.State); after != before {
		t.Fatalf("a dry run changed the state:\n%s\n%s", before, after)
	}
	if len(sink.probes) != 0 {
		t.Fatalf("a dry run with no sink probed: %v", sink.probes)
	}
}

// TestReevaluateProbesAndApplyClearsOnlyTheEligible: with a sink every candidate's destination is
// probed (and nothing else is sent); apply clears exactly the `ship` ones; the 410 one is reported
// needs-server-restore and left held with its ORIGINAL reason.
func TestReevaluateProbesAndApplyClearsOnlyTheEligible(t *testing.T) {
	a, sink := reevalAgent(t, true)
	before := stateJSON(t, a.State)
	rs := a.ReevaluateHeld()
	wantOutcomes(t, outcomes(rs), map[string]string{
		"r-ship": ReevalShip, "r-cross": ReevalShip, "r-withdrawn": ReevalNeedsRestore,
		"r-unconfigured": ReevalStillHeld, "r-frozen": ReevalExcluded, "r-frozen-unbound": ReevalExcluded, "r-other": ReevalExcluded,
	})
	slices.Sort(sink.probes)
	if want := []string{"personal/r-cross/main", "personal/r-ship/main", "personal/r-withdrawn/main"}; !slices.Equal(sink.probes, want) {
		t.Fatalf("probed %v, want %v", sink.probes, want)
	}
	if len(sink.records) != 0 || len(sink.blobs) != 0 || len(sink.withdrawn) != 0 {
		t.Fatal("the re-evaluation sent something other than a probe")
	}
	if stateJSON(t, a.State) != before {
		t.Fatal("evaluating changed the state; only an apply may")
	}
	cleared := a.State.ApplyReevaluation(rs)
	var roots []string
	for _, r := range cleared {
		roots = append(roots, r.Root)
	}
	slices.Sort(roots)
	if !slices.Equal(roots, []string{"r-cross", "r-ship"}) {
		t.Fatalf("cleared %v, want r-cross and r-ship", roots)
	}
	for _, root := range []string{"r-ship", "r-cross"} {
		if ss := a.State.Sessions[root]; ss.Held || ss.HeldReason != "" {
			t.Fatalf("%s still held", root)
		}
	}
	for root, ss := range reevalState().Sessions {
		if root == "r-ship" || root == "r-cross" {
			continue
		}
		if got := a.State.Sessions[root]; got.Held != ss.Held || got.HeldReason != ss.HeldReason {
			t.Fatalf("%s changed: held=%v %q", root, got.Held, got.HeldReason)
		}
	}
}

// TestApplyRechecksTheStateAtTheWrite: an evaluation is a snapshot; a hold whose state moved since
// (here: its reason) is not cleared on the strength of it.
func TestApplyRechecksTheStateAtTheWrite(t *testing.T) {
	a, _ := reevalAgent(t, true)
	rs := a.ReevaluateHeld()
	// Another legacy unnamed-scope text, so ONLY the "same reason as evaluated" check can refuse it.
	a.State.Sessions["r-ship"].HeldReason = "scope zeta-notes routes to no configured instance"
	cleared := a.State.ApplyReevaluation(rs)
	for _, r := range cleared {
		if r.Root == "r-ship" {
			t.Fatal("a hold whose reason changed after the evaluation was cleared")
		}
	}
	if !a.State.Sessions["r-ship"].Held {
		t.Fatal("r-ship was un-held")
	}
}

// TestReevaluateProbeFailureIsNotCleared: no answer is not a yes.
func TestReevaluateProbeFailureIsNotCleared(t *testing.T) {
	a, sink := reevalAgent(t, true)
	sink.probeErr = errors.New("connection refused")
	rs := a.ReevaluateHeld()
	if o := outcomes(rs); o["r-ship"] != ReevalProbeFailed || o["r-withdrawn"] != ReevalProbeFailed {
		t.Fatalf("outcomes %v", o)
	}
	if cleared := a.State.ApplyReevaluation(rs); len(cleared) != 0 {
		t.Fatalf("cleared %d on failed probes", len(cleared))
	}
}

// TestAReevaluatedSessionShipsOnTheNextPassAndAWithdrawnOneDoesNotLoop drives the whole sequence
// through the agent: a legacy unnamed-scope hold the destination will take is cleared and ships
// owner-only on the next pass; one the destination answers 410 for is left held — with its original
// reason, so the next pass skips it before routing, sends nothing and re-holds nothing.
func TestAReevaluatedSessionShipsOnTheNextPassAndAWithdrawnOneDoesNotLoop(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain", "cc-hook-recall")
	plain, other := w.Sessions["cc-plain"].ID, w.Sessions["cc-hook-recall"].ID
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	a.State.Sessions[plain] = &SessionState{Runtime: "claude", Held: true, HeldReason: legacyGamma, V: []string{"gamma-notes"}}
	a.State.Sessions[other] = &SessionState{Runtime: "claude", Held: true, HeldReason: legacyGamma, V: []string{"gamma-notes"}}
	e.sink.deletedOn = map[string]bool{"personal/" + other: true}

	rs := a.ReevaluateHeld()
	if o := outcomes(rs); o[plain] != ReevalShip || o[other] != ReevalNeedsRestore {
		t.Fatalf("outcomes %v", o)
	}
	for _, r := range rs {
		if r.Bytes <= 0 {
			t.Fatalf("%s: bytes on disk %d, want the transcript's size", r.Root, r.Bytes)
		}
	}
	a.State.ApplyReevaluation(rs)
	probes := len(e.sink.probes)
	sum := mustRun(t, a)
	ps := a.State.Sessions[plain]
	if ps.Held || ps.Instance != "personal" || !e.sink.has("personal", plain) || !slices.Contains(e.sink.declared["personal/"+plain], "*") {
		t.Fatalf("the cleared session: held=%v bound=%q shipped=%v declared=%v", ps.Held, ps.Instance,
			e.sink.has("personal", plain), e.sink.declared["personal/"+plain])
	}
	ws := a.State.Sessions[other]
	if !ws.Held || ws.HeldReason != legacyGamma || e.sink.has("personal", other) || sum.Held != 0 {
		t.Fatalf("the withdrawn session: held=%v %q shipped=%v run-held=%d — want untouched", ws.Held, ws.HeldReason,
			e.sink.has("personal", other), sum.Held)
	}
	for _, p := range e.sink.probes[probes:] {
		if strings.Contains(p, other) {
			t.Fatalf("the pass probed the needs-restore session again: %v", e.sink.probes[probes:])
		}
	}
}

// TestAClientBoundSessionThatReadsAnUnnamedScopeMovesOwnerOnlyToTheDefault pins the path the operator's
// "treat it like `*`" decision implies for a session bound to a NON-default instance: it is WITHDRAWN
// from that instance, rebound to the default, and re-shipped WHOLE from offset 0 there, owner-only.
// Red at origin/main differently: withdrawn from client and HELD, nothing re-shipped.
func TestAClientBoundSessionThatReadsAnUnnamedScopeMovesOwnerOnlyToTheDefault(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	path := filepath.Join(e.claude, s.Project, s.ID+".jsonl")
	appendTo(t, path, betaRead)
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	mustRun(t, a)
	if a.State.Sessions[s.ID].Instance != "client" || !e.sink.has("client", s.ID) || e.sink.has("personal", s.ID) {
		t.Fatal("CONTROL: run 1 did not ship the beta-notes session to client only")
	}
	appendTo(t, path, unnamedRead)
	sum := mustRun(t, a)
	ss := a.State.Sessions[s.ID]
	if sum.Withdrawn != 1 || !slices.Contains(e.sink.withdrawn["client"], s.ID) || !slices.Contains(ss.WithdrawnFrom, "client") {
		t.Fatalf("not withdrawn from client: %+v sink=%v state=%v", sum, e.sink.withdrawn, ss.WithdrawnFrom)
	}
	// (memSink's withdrawal clears the stored POSITION, not the spooled records, so `has` cannot see it.)
	if _, held := e.sink.pos["client/"+s.ID+"/main"]; held {
		t.Fatal("client still holds the stream's position after the withdrawal")
	}
	if ss.Held || sum.Held != 0 || ss.Instance != "personal" || !slices.Contains(ss.BoundEver, "personal") {
		t.Fatalf("held=%v (%s) bound=%q ever=%v — want rebound to personal, not held", ss.Held, ss.HeldReason, ss.Instance, ss.BoundEver)
	}
	full, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := spooled(t, e, "personal", s.ID, "main")
	if len(got) != lineCount(full) || got[0].Src != "0" {
		t.Fatalf("personal got %d records (want the whole %d-line session from offset 0)", len(got), lineCount(full))
	}
	if !slices.Contains(e.sink.declared["personal/"+s.ID], "*") || !slices.Contains(ss.Declared, "*") {
		t.Fatalf("not owner-only on personal: sink %v state %v", e.sink.declared["personal/"+s.ID], ss.Declared)
	}
}
