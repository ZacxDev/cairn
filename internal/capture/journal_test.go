package capture

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSaveSessionsAppendsOnlyChangedRootsAndLoadReplays: an incremental save must leave the
// snapshot untouched, write only the changed roots to the journal, and LoadState must reconstruct
// the full state from snapshot + journal.
func TestSaveSessionsAppendsOnlyChangedRootsAndLoadReplays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := &State{Schema: 1, Sessions: map[string]*SessionState{
		"root-a": {Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 10}}},
		"root-b": {Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 20}}},
	}}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(journalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a full save must leave no journal behind: %v", err)
	}
	snapBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	s.Sessions["root-a"].Streams["main"].Offset = 99
	s.Sessions["root-c"] = &SessionState{Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 30}}}
	if err := s.SaveSessions(path, []string{"root-a", "root-c"}); err != nil {
		t.Fatal(err)
	}
	snapAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(snapBefore, snapAfter) {
		t.Fatal("an incremental save rewrote the full snapshot")
	}
	jraw, err := os.ReadFile(journalPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(jraw, []byte("root-b")) {
		t.Fatalf("journal carried the unchanged root-b: %s", jraw)
	}
	if !bytes.Contains(jraw, []byte("root-a")) || !bytes.Contains(jraw, []byte("root-c")) {
		t.Fatalf("journal is missing a changed root: %s", jraw)
	}

	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sessions["root-a"].Streams["main"].Offset != 99 ||
		got.Sessions["root-b"].Streams["main"].Offset != 20 ||
		got.Sessions["root-c"].Streams["main"].Offset != 30 {
		t.Fatalf("replayed offsets wrong: a=%d b=%d c=%d", got.Sessions["root-a"].Streams["main"].Offset,
			got.Sessions["root-b"].Streams["main"].Offset, got.Sessions["root-c"].Streams["main"].Offset)
	}
}

// TestStaleGenerationJournalRecordsAreIgnored: a crash between compaction's snapshot rename and
// the journal's removal leaves a journal for the OLD generation; it must not overwrite the newer
// snapshot on load.
func TestStaleGenerationJournalRecordsAreIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := &State{Schema: 1, Sessions: map[string]*SessionState{
		"root-a": {Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 1}}},
	}}
	if err := s.Save(path); err != nil { // gen 1
		t.Fatal(err)
	}
	if err := s.SaveSessions(path, []string{"root-a"}); err != nil { // journal gen 1
		t.Fatal(err)
	}
	s.Sessions["root-a"].Streams["main"].Offset = 7
	if err := s.Save(path); err != nil { // compact to gen 2, journal removed
		t.Fatal(err)
	}
	if _, err := os.Stat(journalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("compaction left the journal behind: %v", err)
	}
	old := journalRecord{Gen: 1, Sessions: []journalSession{{
		Root:  "root-a",
		State: &SessionState{Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 555}}},
	}}}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath(path), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sessions["root-a"].Streams["main"].Offset != 7 {
		t.Fatalf("a stale-generation record reverted the snapshot: offset=%d", got.Sessions["root-a"].Streams["main"].Offset)
	}
}

// TestTornJournalTailIsIgnoredAndRepairedOnAppend: a crash mid-append leaves a line without its
// newline; it is ignored on load and truncated before the next append so it cannot swallow a new
// record.
func TestTornJournalTailIsIgnoredAndRepairedOnAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := &State{Schema: 1, Sessions: map[string]*SessionState{
		"root-a": {Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 1}}},
	}}
	if err := s.Save(path); err != nil { // snapshot gen 1
		t.Fatal(err)
	}
	s.Sessions["root-a"].Streams["main"].Offset = 2
	if err := s.SaveSessions(path, []string{"root-a"}); err != nil { // journal gen 1
		t.Fatal(err)
	}
	f, err := os.OpenFile(journalPath(path), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"gen":1,"sessions":[{"root":"root-a","state":`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	got, err := LoadState(path)
	if err != nil {
		t.Fatalf("torn tail rejected on load: %v", err)
	}
	if got.Sessions["root-a"].Streams["main"].Offset != 2 {
		t.Fatalf("valid record lost: offset=%d", got.Sessions["root-a"].Streams["main"].Offset)
	}
	s.Sessions["root-a"].Streams["main"].Offset = 3
	if err := s.SaveSessions(path, []string{"root-a"}); err != nil {
		t.Fatalf("append after torn tail failed: %v", err)
	}
	got2, err := LoadState(path)
	if err != nil {
		t.Fatalf("append did not repair the torn tail: %v", err)
	}
	if got2.Sessions["root-a"].Streams["main"].Offset != 3 {
		t.Fatalf("new record not applied: offset=%d", got2.Sessions["root-a"].Streams["main"].Offset)
	}
}

// TestJournalCompactsPastTheThreshold: once the journal exceeds the threshold, SaveSessions writes
// a new snapshot generation and removes the journal.
func TestJournalCompactsPastTheThreshold(t *testing.T) {
	old := journalCompactBytes
	journalCompactBytes = 1
	t.Cleanup(func() { journalCompactBytes = old })

	path := filepath.Join(t.TempDir(), "state.json")
	s := &State{Schema: 1, Sessions: map[string]*SessionState{
		"root-a": {Runtime: "claude", Streams: map[string]*StreamState{"main": {Offset: 1}}},
	}}
	if err := s.Save(path); err != nil { // gen 1
		t.Fatal(err)
	}
	s.Sessions["root-a"].Streams["main"].Offset = 5
	if err := s.SaveSessions(path, []string{"root-a"}); err != nil {
		t.Fatal(err)
	}
	if s.Generation != 2 {
		t.Fatalf("compaction did not advance the generation: got %d", s.Generation)
	}
	if _, err := os.Stat(journalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("compaction left the journal behind: %v", err)
	}
	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sessions["root-a"].Streams["main"].Offset != 5 {
		t.Fatalf("compacted snapshot lost the delta: offset=%d", got.Sessions["root-a"].Streams["main"].Offset)
	}
}

// TestAgentCheckpointsReplayFromTheDeltaJournal: with CheckpointSessions wired (as production
// does), a whole run's immediate and routine saves append only to the journal — the snapshot file
// is not rewritten — and a fresh LoadState reconstructs the same sessions.
func TestAgentCheckpointsReplayFromTheDeltaJournal(t *testing.T) {
	w := loadWorld(t)
	e := materialize(t, w)
	path := filepath.Join(t.TempDir(), "state.json")
	if err := (&State{Schema: 1, Sessions: map[string]*SessionState{}}).Save(path); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	a := newAgent(t, e, oneInstance, &fakeRunner{}, &bytes.Buffer{})
	a.State = st
	a.Checkpoint = func() error { return a.State.Save(path) }
	a.CheckpointSessions = func(roots []string) error { return a.State.SaveSessions(path, roots) }
	a.CheckpointEvery = time.Hour
	sum := mustRun(t, a)
	if sum.Sessions < 8 {
		t.Fatalf("control: run covered %d sessions", sum.Sessions)
	}
	snapRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snap State
	if err := json.Unmarshal(snapRaw, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Sessions) != 0 {
		t.Fatalf("checkpoints rewrote the snapshot (%d sessions in it) instead of appending to the journal", len(snap.Sessions))
	}
	if fi, err := os.Stat(journalPath(path)); err != nil || fi.Size() == 0 {
		t.Fatalf("journal missing or empty: %v", err)
	}
	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != len(a.State.Sessions) || len(got.Sessions) == 0 {
		t.Fatalf("replayed %d sessions, agent holds %d", len(got.Sessions), len(a.State.Sessions))
	}
	want, _ := json.Marshal(a.State.Sessions)
	have, _ := json.Marshal(got.Sessions)
	if !bytes.Equal(want, have) {
		t.Fatal("replayed sessions differ from the agent's state")
	}
}
