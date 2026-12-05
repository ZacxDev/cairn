package capture

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ZacxDev/cairn/internal/client"
	"github.com/ZacxDev/cairn/internal/store"
	"github.com/ZacxDev/cairn/internal/transcript"
)

// TestAWriteWithNoTrailerKeepsItsScopeInV pins the client WRITE LEDGER as the trailer-independent
// write half of a transcript's visibility set `V` (operator decision on cairn#334, item 2), end to
// end: the client's ledger record of a served `append` → the capture agent's routing `V` → the
// pod's ledger fold → `transcript.VisibilitySet`, over a store where NO bullet trailer names the
// session (Phase 3's slimmed L0: the write left no trailer, or the trailer was rewritten away
// before any walk saw it).
//
// Why it matters: `V` is "every scope must be readable", so a scope missing from it WIDENS who can
// read the transcript. With the trailer gone, the ledger record is the only thing that keeps
// `beta-notes` in `V` — and so the only thing that refuses a reader of `alpha-notes` alone.
//
// The record is the client's own [client.LedgerRecord], so the shape is the one the client writes.
// The trailer walk is positive-controlled: it DOES find another session's trailer in the same
// store, so its empty answer for this session is a fact about the session, not a dead walk.
func TestAWriteWithNoTrailerKeepsItsScopeInV(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w, "cc-plain")
	id := w.Sessions["cc-plain"].ID
	line := func(verb, scope string) string {
		b, err := json.Marshal(client.LedgerRecord{Schema: client.LedgerSchema, Session: id, Verb: verb,
			Instance: "personal", Scope: scope, Client: "go", ClientVersion: "(devel)", At: "2000-01-02T03:04:05Z"})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	// One read of alpha-notes, one WRITE to beta-notes.
	if err := os.WriteFile(filepath.Join(e.ledger, id+".jsonl"),
		[]byte(line("recall", "alpha-notes")+line("append", "beta-notes")), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newPod(t, podOpts{})
	var log bytes.Buffer
	a, _ := podAgent(t, e, p, 0, &log)
	if sum := mustRun(t, a); sum.Refused != 0 {
		t.Fatalf("%+v\n%s", sum, log.String())
	}
	want := []string{"alpha-notes", "beta-notes"}

	// The capture agent's routing set.
	if got := a.State.Sessions[id].V; !slices.Equal(got, want) {
		t.Fatalf("the agent's V is %v, want %v — the write's scope must be in it with no trailer", got, want)
	}

	// The store: beta-notes holds the bullet the write would have left, with NO trailer naming this
	// session — but one naming another, which the walk must find.
	root := t.TempDir()
	for scope, nuance := range map[string]string{
		"alpha-notes": "- 2000-01-03: unsigned\n",
		"beta-notes":  "- 2000-01-03: the write, trailer gone\n- 2000-01-03: another's [cairn: fixture-bot/s-other-99]\n",
	} {
		if err := os.MkdirAll(filepath.Join(root, scope), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "---\nservice: kettle\nscope: " + scope + "\n---\n\n## What it is\n\nsynthetic.\n\n" + store.NuanceHeading + "\n\n" + nuance
		if err := os.WriteFile(filepath.Join(root, scope, "kettle.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if other, err := transcript.WrittenScopes(root, []string{"s-other-99"}); err != nil ||
		!slices.Equal(other.Scopes, []string{"beta-notes"}) {
		t.Fatalf("positive control: the walk found %v (%v) for the session whose trailer IS there, want [beta-notes]", other.Scopes, err)
	}
	written, err := transcript.WrittenScopes(root, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if len(written.Scopes) != 0 || len(written.Unscanned) != 0 {
		t.Fatalf("the walk found %+v for a session with no trailer", written)
	}

	// The pod's half: what it stored, and the set every content read is decided over.
	meta, err := p.arc.ReadMeta(id)
	if err != nil || meta == nil {
		t.Fatalf("no meta: %v", err)
	}
	if got := transcript.VisibilitySet(meta, written); !slices.Equal(got, want) {
		t.Fatalf("the pod's V is %v, want %v (ledger %v) — with no trailer, the write ledger is the write half",
			got, want, meta.Ledger)
	}
	// The pod's OWN fold, not only the agent's declaration: `V` reaches beta-notes through both, and
	// an agent that declares less must not shrink it (`archive.foldLedger`). Without the declared
	// half, the pod's ledger alone must still hold the write.
	if !slices.Equal(meta.Ledger, want) {
		t.Fatalf("the pod folded the ledger to %v, want %v", meta.Ledger, want)
	}
	undeclared := *meta
	undeclared.Declared = nil
	if got := transcript.VisibilitySet(&undeclared, written); !slices.Equal(got, want) {
		t.Fatalf("the pod's V from its own ledger fold alone is %v, want %v", got, want)
	}
}
