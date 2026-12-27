package capture

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestStateSaveIsCompact pins the on-disk encoding: a whole-state save is dominated by the
// per-stream digest maps, and indentation adds bytes (and CPU) to every checkpoint.
func TestStateSaveIsCompact(t *testing.T) {
	s := &State{Schema: 1, Sessions: map[string]*SessionState{
		"synthetic-root": {Runtime: "claude", Streams: map[string]*StreamState{
			"main": {Offset: 12, Fingerprint: "synthetic-fp"},
		}},
	}}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsAny(raw, "\n\r\t") || bytes.Contains(raw, []byte(": ")) {
		head := raw
		if len(head) > 80 {
			head = head[:80]
		}
		t.Fatalf("state was saved with whitespace (indented?): first bytes %q", head)
	}
	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sessions["synthetic-root"].Streams["main"].Offset != 12 {
		t.Fatalf("round-trip lost the offset: %+v", got.Sessions["synthetic-root"].Streams["main"])
	}
}

// TestARunShorterThanTheIntervalSavesOnlyAtTheEnd: the routine checkpoint clock starts with the
// RUN, so several sessions changed inside a pass shorter than CheckpointEvery cost one save (the
// end-of-run one), not one per session or one on the first change plus the end. Crash-critical
// saves (a routing bind, a write plan, a re-check refusal) are separate and still happen at once.
func TestARunShorterThanTheIntervalSavesOnlyAtTheEnd(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w)
	a := newAgent(t, e, oneInstance, &fakeRunner{}, &bytes.Buffer{})
	saves := 0
	a.Checkpoint = func() error { saves++; return nil }
	a.CheckpointEvery = time.Hour
	mustRun(t, a)

	for _, key := range []string{"cc-plain", "cc-f2-cache-read"} {
		s := w.Sessions[key]
		appendTo(t, filepath.Join(e.claude, s.Project, s.ID+".jsonl"),
			`{"type":"user","message":{"role":"user","content":"synthetic follow-up"}}`)
	}
	saves = 0
	// Every timer pass starts a fresh process (Agent.saved zero); Run must start its
	// routine-checkpoint clock itself instead of treating the zero Time as "last saved
	// long ago", which made the first changed session save at once.
	a.saved = time.Time{}
	sum := mustRun(t, a)
	if sum.Sessions < 8 || sum.Records == 0 {
		t.Fatalf("control: run covered %d sessions and shipped %d records — no change to checkpoint", sum.Sessions, sum.Records)
	}
	if saves != 1 {
		t.Fatalf("a run shorter than CheckpointEvery saved %d times, want 1 (the end-of-run save)", saves)
	}
}
