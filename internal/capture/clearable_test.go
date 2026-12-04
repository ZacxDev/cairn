package capture

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/client"
)

// A hold whose `instance` is empty is NOT proof that nothing of the session ever left this host: a
// withdrawal empties it too. Clearing such a hold re-sent the session to the instance it had been
// withdrawn from, which holds a FINAL deletion of it, and the 410 marked it `deleted` for good —
// measured on a two-instance host as dozens of sessions lost after one `--clear-held`. Synthetic
// throughout: the generated world's `cc-plain`, the instances `personal` and `client`, and a scope
// `gamma-notes` the table first routes to an instance this host does not configure.

// gammaRoutes is twoInstances plus `gamma-notes` → `gamma`, an alias no instance carries: a session
// that reads it is HELD ("is routed by the table to instance gamma, which this host does not configure").
var gammaRoutes = client.Routing{
	Instances:    twoInstances.Instances,
	Routes:       map[string]string{"alpha-notes": "personal", "beta-notes": "client", "gamma-notes": "gamma"},
	RoutesSource: "the test's table",
}

// fixedGamma is the table after the operator fixes it: `gamma-notes` now lives on `client`.
var fixedGamma = client.Routing{
	Instances:    twoInstances.Instances,
	Routes:       map[string]string{"alpha-notes": "personal", "beta-notes": "client", "gamma-notes": "client"},
	RoutesSource: "the test's edited table",
}

var gammaRead = strings.Replace(betaRead, "beta-notes", "gamma-notes", 1)

// withdrawnAndHeld ships `cc-plain` to `client`, then has it read `gamma-notes`: the next pass
// WITHDRAWS it from `client` (which journals a final deletion — tombstone) and holds it, leaving
// `instance` empty. Then the table is fixed so `gamma-notes` routes to `client`.
func withdrawnAndHeld(t *testing.T) (*Agent, env, string, string) {
	t.Helper()
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	path := filepath.Join(e.claude, s.Project, s.ID+".jsonl")
	appendTo(t, path, betaRead)
	e.sink.tombstone = true
	a := newAgent(t, e, gammaRoutes, &fakeRunner{}, &bytes.Buffer{})
	mustRun(t, a)
	if a.State.Sessions[s.ID].Instance != "client" || !e.sink.has("client", s.ID) {
		t.Fatal("CONTROL: run 1 did not ship the session to client")
	}
	appendTo(t, path, gammaRead)
	mustRun(t, a)
	ss := a.State.Sessions[s.ID]
	if !ss.Held || ss.Instance != "" || len(e.sink.withdrawn["client"]) != 1 || !e.sink.deletedOn["client/"+s.ID] {
		t.Fatalf("CONTROL: run 2 did not withdraw and hold the session: held=%v instance=%q withdrawn=%v",
			ss.Held, ss.Instance, e.sink.withdrawn)
	}
	a.Routing = fixedGamma
	return a, e, s.ID, path
}

// TestClearHeldRefusesASessionItWithdrew is the reproduction. Held after a withdrawal, instance "",
// `--clear-held`, next pass. Red at main: the hold was cleared, the pass re-sent the session to
// `client`, `client` answered 410, and the session was marked DELETED. Now the hold is kept, with a
// reason that names the withdrawal, and the next pass sends nothing.
func TestClearHeldRefusesASessionItWithdrew(t *testing.T) {
	a, e, id, _ := withdrawnAndHeld(t)
	cleared, kept := a.State.ClearHeld()
	attempts := e.sink.attempts["main"]
	sum := mustRun(t, a)
	ss := a.State.Sessions[id]
	if ss.Deleted != "" || sum.Deleted != 0 || !ss.Held {
		t.Fatalf("after --clear-held and a pass: deleted=%q held=%v (%+v) — want still held, never deleted", ss.Deleted, ss.Held, sum)
	}
	if len(cleared) != 0 || len(kept) != 1 || kept[0].Root != id {
		t.Fatalf("--clear-held cleared %+v and kept %+v — want the withdrawn session KEPT", cleared, kept)
	}
	if e.sink.attempts["main"] != attempts {
		t.Fatalf("the pass sent the session again (%d → %d writes)", attempts, e.sink.attempts["main"])
	}
}

// TestAWithdrawnHoldSaysWhyItIsKept: the refusal names the instance it was withdrawn from.
func TestAWithdrawnHoldSaysWhyItIsKept(t *testing.T) {
	a, _, _, _ := withdrawnAndHeld(t)
	held := a.State.Held()
	if len(held) != 1 || !strings.Contains(held[0].Kept(), "withdrawn from client") {
		t.Fatalf("the kept reason does not name the withdrawal: %+v", held)
	}
}

// TestALegacyEmptyInstanceHoldIsNotClearable: a state written by an agent that kept no shipping
// history. Its empty `instance` cannot tell "never shipped" from "withdrawn", and the state has no
// counter of what ever shipped (a withdrawal resets every watermark) — so it is NOT clearable. Red
// at main: it was.
func TestALegacyEmptyInstanceHoldIsNotClearable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := `{"schema":1,"sessions":{"s-legacy":{"runtime":"claude","held":true,` +
		`"held_reason":"its scopes route to more than one instance","evidence":{}}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadState(path)
	if err != nil {
		t.Fatalf("a legacy state did not load: %v", err)
	}
	held := s.Held()
	if len(held) != 1 || held[0].Instance != "" {
		t.Fatalf("CONTROL: the legacy hold did not load as an empty-instance hold: %+v", held)
	}
	if held[0].Clearable() {
		t.Fatalf("a legacy empty-instance hold is clearable: %+v", held[0])
	}
	if cleared, kept := s.ClearHeld(); len(cleared) != 0 || len(kept) != 1 || !s.Sessions["s-legacy"].Held {
		t.Fatalf("ClearHeld cleared a legacy hold: cleared=%+v kept=%+v", cleared, kept)
	}
}

// TestANeverShippedHoldIsStillClearable: a session HELD on its very first pass — never bound,
// never withdrawn, first seen by this agent — is exactly what `--clear-held` exists for, and the
// next pass ships it under the fixed table. ⚠ An INVARIANT guard, green at main too: it pins that
// the fix did not make every empty-instance hold permanent.
func TestANeverShippedHoldIsStillClearable(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	appendTo(t, filepath.Join(e.claude, s.Project, s.ID+".jsonl"), gammaRead)
	a := newAgent(t, e, gammaRoutes, &fakeRunner{}, &bytes.Buffer{})
	mustRun(t, a)
	if ss := a.State.Sessions[s.ID]; !ss.Held || ss.Instance != "" || e.sink.has("client", s.ID) || e.sink.has("personal", s.ID) {
		t.Fatalf("CONTROL: run 1 did not hold the session before shipping anything: %+v", ss)
	}
	cleared, kept := a.State.ClearHeld()
	if len(cleared) != 1 || len(kept) != 0 {
		t.Fatalf("a never-shipped hold was not cleared: cleared=%+v kept=%+v", cleared, kept)
	}
	a.Routing = fixedGamma
	mustRun(t, a)
	if ss := a.State.Sessions[s.ID]; ss.Held || ss.Deleted != "" || ss.Instance != "client" || !e.sink.has("client", s.ID) {
		t.Fatalf("the cleared session did not ship under the fixed table: %+v", ss)
	}
}

// TestAHoldOnceBoundIsNotClearable: a session that was ever bound to an instance may have left this
// host, even when nothing says it was withdrawn — `bound_ever` is the "ever shipped" fact (a binding
// is saved before the first upload), so such a hold is kept.
func TestAHoldOnceBoundIsNotClearable(t *testing.T) {
	e := HeldEntry{Root: "s", HistoryKept: true, BoundEver: []string{"client"}}
	if e.Clearable() || !strings.Contains(e.Kept(), "bound to client") {
		t.Fatalf("a once-bound hold is clearable or does not say why: %q", e.Kept())
	}
	if never := (HeldEntry{Root: "s", HistoryKept: true}); !never.Clearable() {
		t.Fatalf("CONTROL: a never-bound hold with its history kept is not clearable: %q", never.Kept())
	}
}

// TestABindingIsRecordedInTheHistory: the agent writes `bound_ever` when it binds a session, and a
// session it first sees carries `history_kept`.
func TestABindingIsRecordedInTheHistory(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	appendTo(t, filepath.Join(e.claude, s.Project, s.ID+".jsonl"), betaRead)
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	mustRun(t, a)
	if ss := a.State.Sessions[s.ID]; !ss.HistoryKept || len(ss.BoundEver) != 1 || ss.BoundEver[0] != "client" {
		t.Fatalf("history_kept=%v bound_ever=%v — want true and [client]", ss.HistoryKept, ss.BoundEver)
	}
}

// noProbeSink answers every position probe as "nothing stored here", so a 410 reaches the UPLOAD —
// the backstop below is reached only when the probe did not catch the deletion first.
type noProbeSink struct{ *memSink }

func (noProbeSink) Position(Upload, string) (string, error) { return "", nil }

// TestA410AfterASelfWithdrawalHoldsNotDeletes: a session this agent withdrew from `client` reaches
// an upload to `client` (its hold cleared by an earlier agent, and a probe that did not answer 410),
// and the upload is answered 410. Red at main: marked `deleted`. Now: HELD, with the reason, and
// never deleted — the 410 is the consequence of this agent's own withdrawal, not an owner delete.
func TestA410AfterASelfWithdrawalHoldsNotDeletes(t *testing.T) {
	a, e, id, _ := withdrawnAndHeld(t)
	a.State.Sessions[id].Held, a.State.Sessions[id].HeldReason = false, "" // cleared by an earlier agent
	a.Sink = noProbeSink{e.sink}
	attempts := e.sink.attempts["main"]
	sum := mustRun(t, a)
	ss := a.State.Sessions[id]
	if e.sink.attempts["main"] == attempts {
		t.Fatal("CONTROL: no upload reached the sink, so the 410 backstop was never exercised")
	}
	if ss.Deleted != "" || sum.Deleted != 0 || !ss.Held || !strings.Contains(ss.HeldReason, "410: withdrawn or deleted there") {
		t.Fatalf("a 410 after a self-withdrawal: deleted=%q held=%v (%q) %+v — want held with the reason, never deleted",
			ss.Deleted, ss.Held, ss.HeldReason, sum)
	}
}

// TestAWithdrawnSessionIsProbedBeforeItIsResent: the same un-held session, with the probe live.
// The probe answers 410 BEFORE anything is uploaded, and the session is held. Red at main: no probe
// ran (it runs only for a bound session), the upload answered 410 and the session was deleted.
func TestAWithdrawnSessionIsProbedBeforeItIsResent(t *testing.T) {
	a, e, id, _ := withdrawnAndHeld(t)
	a.State.Sessions[id].Held, a.State.Sessions[id].HeldReason = false, ""
	attempts := e.sink.attempts["main"]
	sum := mustRun(t, a)
	ss := a.State.Sessions[id]
	if ss.Deleted != "" || sum.Deleted != 0 || !ss.Held {
		t.Fatalf("deleted=%q held=%v %+v — want held, never deleted", ss.Deleted, ss.Held, sum)
	}
	if e.sink.attempts["main"] != attempts {
		t.Fatalf("an upload left before the probe answered (%d → %d writes)", attempts, e.sink.attempts["main"])
	}
}

// TestALegacyUnboundSessionIsProbedBeforeItsFirstBinding: a legacy state cannot say whether an
// unbound session was withdrawn, so it is probed before it is bound. A 410 holds it; CONTROL: a
// destination that answers a position takes the upload as before.
func TestALegacyUnboundSessionIsProbedBeforeItsFirstBinding(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	appendTo(t, filepath.Join(e.claude, s.Project, s.ID+".jsonl"), betaRead)
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	a.State.Sessions[s.ID] = &SessionState{Runtime: "claude"} // written by an agent that kept no history
	e.sink.deletedOn = map[string]bool{"client/" + s.ID: true}
	sum := mustRun(t, a)
	ss := a.State.Sessions[s.ID]
	if ss.Deleted != "" || sum.Deleted != 0 || !ss.Held || e.sink.attempts["main"] != 0 {
		t.Fatalf("legacy session vs a 410 destination: deleted=%q held=%v writes=%d — want held, nothing sent",
			ss.Deleted, ss.Held, e.sink.attempts["main"])
	}
	e2 := materialize(t, w, "cc-plain")
	appendTo(t, filepath.Join(e2.claude, s.Project, s.ID+".jsonl"), betaRead)
	b := newAgent(t, e2, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	b.State.Sessions[s.ID] = &SessionState{Runtime: "claude"}
	mustRun(t, b)
	if !e2.sink.has("client", s.ID) || len(e2.sink.probes) != 1 {
		t.Fatalf("CONTROL: a legacy session whose destination answers a position did not ship (probes %v)", e2.sink.probes)
	}
}

// lostAckSink performs every withdrawal (the instance journals the deletion) and then loses the
// answer, as a dropped connection or a kill before the state is saved does.
type lostAckSink struct{ *memSink }

func (s lostAckSink) Withdraw(instance, root string) (bool, error) {
	if _, err := s.memSink.Withdraw(instance, root); err != nil {
		return false, err
	}
	return false, errors.New("connection reset: the withdrawal's answer was lost")
}

// TestALostWithdrawalAckThenRouteBackHoldsNotDeletes: the instance deleted the session on a
// withdrawal whose answer was lost, so `instance` still names it. When the table routes the session
// back THERE, no move (and so no probe) happens: the upload is answered 410. Red before the
// withdrawal was recorded ahead of the request: marked `deleted="client"`. Now: held.
func TestALostWithdrawalAckThenRouteBackHoldsNotDeletes(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	path := filepath.Join(e.claude, s.Project, s.ID+".jsonl")
	appendTo(t, path, betaRead)
	e.sink.tombstone = true
	a := newAgent(t, e, gammaRoutes, &fakeRunner{}, &bytes.Buffer{})
	mustRun(t, a)
	appendTo(t, path, gammaRead)
	a.Sink = lostAckSink{e.sink}
	a.Run()
	ss := a.State.Sessions[s.ID]
	if ss.Instance != "client" || !e.sink.deletedOn["client/"+s.ID] {
		t.Fatalf("CONTROL: the lost-ack withdrawal did not leave the session bound to a client that deleted it: %+v", ss)
	}
	a.Sink, a.Routing = e.sink, fixedGamma
	sum, _ := a.Run()
	ss = a.State.Sessions[s.ID]
	if ss.Deleted != "" || sum.Deleted != 0 || !ss.Held {
		t.Fatalf("lost ack, then routed back: deleted=%q held=%v %+v — want held, never deleted", ss.Deleted, ss.Held, sum)
	}
}

// TestAFirstBindingIsProbedEvenWithNoStateFile: the state file is absent (lost or wiped), so every
// root looks new and its history complete — but the server remembers withdrawing it. The first
// binding is probed, unconditionally, and the 410 holds the session. Red when only legacy or
// withdrawn sessions were probed: uploaded, 410, `deleted="client"`.
func TestAFirstBindingIsProbedEvenWithNoStateFile(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	s := w.Sessions["cc-plain"]
	appendTo(t, filepath.Join(e.claude, s.Project, s.ID+".jsonl"), betaRead)
	a := newAgent(t, e, twoInstances, &fakeRunner{}, &bytes.Buffer{})
	st, err := LoadState(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil || len(st.Sessions) != 0 {
		t.Fatalf("CONTROL: an absent state file did not load empty: %v", err)
	}
	a.State = st
	e.sink.deletedOn = map[string]bool{"client/" + s.ID: true}
	sum := mustRun(t, a)
	ss := a.State.Sessions[s.ID]
	if ss.Deleted != "" || sum.Deleted != 0 || !ss.Held || e.sink.attempts["main"] != 0 {
		t.Fatalf("no state file vs a server that withdrew it: deleted=%q held=%v writes=%d — want held, nothing sent",
			ss.Deleted, ss.Held, e.sink.attempts["main"])
	}
}
