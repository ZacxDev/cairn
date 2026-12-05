package client

import (
	"slices"
	"testing"
)

// writeVerbsLedger is every verb the dispatch table marks `Writes: true`, asserted. 🔴 A WRITE VERB
// ADDED OR REMOVED FAILS [TestEveryWriteVerbLedgersItsResolvedScope] until it is listed here, so the
// change has to be looked at as a VISIBILITY change too — see that test.
var writeVerbsLedger = []string{"append", "arc-register", "create", "memo-retract", "memo-send", "put"}

// TestEveryWriteVerbLedgersItsResolvedScope pins the client write ledger as the TRAILER-INDEPENDENT
// WRITE HALF of a transcript's visibility set `V` (operator decision on cairn#334, item 2).
//
// A served write records the scope it RESOLVED in the session's read ledger, and the pod folds that
// ledger into `V` (`internal/transcript`'s `VisibilitySet`, through `Meta.LedgerScopes`). That is
// what keeps a session's `V` holding every scope it wrote to when the bullet's attribution trailer
// is absent — never written (Phase 3 slims L0), or rewritten away before any walk saw it. Without
// it, losing a trailer WIDENS who can read the transcript: `V` is "every scope must be readable",
// so a smaller `V` admits more readers (only an EMPTY `V` narrows, to owner-only).
//
// 🔴 THE WRITE SET IS DERIVED FROM THE VERB TABLE, NOT LISTED BY HAND, and compared with
// [writeVerbsLedger] in both directions, so a new write verb cannot slip past by not being named.
// 🔴 EACH IS CHECKED BY ITS BEHAVIOUR, NOT ONLY ITS CLASS: `TestEveryVerbRecordsWhatItsLedgerClassSays`
// holds a verb to whatever its class says, so reclassing a write verb `none` and removing its record
// together leaves that test green. This one asks the served call for a record of the verb and its
// resolved scope regardless of the class.
func TestEveryWriteVerbLedgersItsResolvedScope(t *testing.T) {
	var writes []string
	for _, v := range Verbs() {
		if v.Writes {
			writes = append(writes, v.Name)
		}
	}
	slices.Sort(writes)
	if !slices.Equal(writes, writeVerbsLedger) {
		t.Fatalf("the verbs marked Writes are %v, the asserted ledger is %v — a write verb's ledger record is the "+
			"trailer-independent write half of transcript visibility; make the new verb record its resolved scope, "+
			"then update writeVerbsLedger", writes, writeVerbsLedger)
	}
	probes := ledgerProbes(t)
	for _, v := range Verbs() {
		if !v.Writes {
			continue
		}
		t.Run(v.Name, func(t *testing.T) {
			if v.Ledger != LedgerResolved {
				t.Errorf("write verb %s is ledger class %q, want %q: its record is what keeps its scope in V", v.Name, v.Ledger, LedgerResolved)
			}
			mk, ok := probes[v.Name]
			if !ok {
				t.Fatalf("write verb %s has no ledger probe", v.Name)
			}
			p := mk(t.TempDir())
			if p.scope == "" {
				t.Fatalf("write verb %s's probe names no resolved scope", v.Name)
			}
			records, code, out, stderr := ledgerProbeRecords(t, p)
			if code != ExitOK {
				t.Fatalf("%v: exit %d, want a SERVED write\n%s\n%s", p.argv, code, out, stderr)
			}
			if !slices.ContainsFunc(records, func(r LedgerRecord) bool { return r.Verb == v.Name && r.Scope == p.scope }) {
				t.Errorf("%v: a served write left no ledger record (verb %s, scope %s); got %+v", p.argv, v.Name, p.scope, records)
			}
		})
	}
}
