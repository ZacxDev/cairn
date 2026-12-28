// Package capture is the host-side capture agent behind `cmd/cairn-capture`: it reads Claude
// Code JSONL by byte offset and opencode through `opencode export`, derives each session's read
// scopes, decides where the session may go, redacts, and hands the redacted bytes to a [Sink].
//
// It uploads through [HTTPSink] (S3b of `claudedocs/plan-cairn-plugins.md`), the capture/v1
// contract `internal/worker` serves. A Sink write is the "acknowledgement": every watermark advances
// only after its write succeeds, which for [HTTPSink] means a 200.
//
// 🔴 STDLIB ONLY, AND MEASURED SO: `cmd/cairn-capture` is in `internal/depspolicy`'s
// `LinkedBinaryRoots`, so its whole import closure — this package included — is under the ban.
package capture

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/ZacxDev/cairn/internal/transcript/scopeuse"
)

// StreamState is one stream's watermark.
//
// A Claude Code stream is a byte OFFSET into its JSONL file plus a FINGERPRINT of the file's first
// bytes (up to 4 KiB): a file whose fingerprint changed was rewritten, not appended, and is refused
// rather than resumed into different bytes. An opencode stream is the version (digest) of every
// unit already shipped, because opencode MUTATES parts and its export carries no `time_updated`.
//
// `Cursor` is an opencode stream's position on the instance ([chainCursor]); a Claude Code
// stream's is its `Offset`. `Refused` is FINAL for the stream: a rewritten file, or a write whose
// 422 named a request FIELD (the stream's own name or a cursor matched the pod's table) — that
// stream is held and never resent. A 422 naming a RECORD does not hold the stream; see `Rechecked`.
type StreamState struct {
	Offset      int64             `json:"offset,omitempty"`
	Fingerprint string            `json:"fp,omitempty"`
	FPLen       int               `json:"fp_len,omitempty"`
	Cursor      string            `json:"cursor,omitempty"`
	Refused     string            `json:"refused,omitempty"`
	Units       map[string]string `json:"units,omitempty"`
	// Pending is THE write of an opencode stream that was sent and not acknowledged whole: the
	// units it carried and the cursor after each — saved BEFORE the request leaves.
	//
	// 🔴 WHY IT IS PERSISTED: an opencode cursor is a hash chain over the units as they were when
	// sent, and opencode MUTATES units in place. When an acknowledgement is lost (a dropped answer,
	// a kill before the state is saved) the instance holds a position the NEXT export can no longer
	// reproduce, so its 409 would name a cursor nothing recomputes — the stream wedged for good,
	// measured. The plan is what the instance's position is matched against instead
	// ([StreamState.reconcile]).
	//
	// 🔴 AND THERE IS AT MOST ONE. While a plan is pending NO new write is planned or sent: the
	// agent first ASKS the instance where the stream is ([Sink.Position], which stores nothing) and
	// settles the plan against the answer. A list of plans with an eviction bound was built first;
	// enough failed runs over a changing export evicted the one plan the instance held.
	Pending []PendingUnit `json:"pending,omitempty"`
	// Rechecked is every record of this stream the pod's re-check refused (422) and that is not
	// stored yet: its `src` → the digest of the bytes that were refused. Saved BEFORE the
	// placeholder is sent, so a later run sends the placeholder at once and never those bytes.
	Rechecked map[string]string `json:"rechecked,omitempty"`
}

// shippedNothing reports that no write of the session was ever acknowledged: no stream holds an
// offset, a cursor, a shipped unit or a pending plan, and no blob is recorded.
func (ss *SessionState) shippedNothing() bool {
	for _, st := range ss.Streams {
		if st == nil {
			continue
		}
		if st.Offset != 0 || st.Cursor != "" || len(st.Units) != 0 || len(st.Pending) != 0 {
			return false
		}
	}
	return len(ss.Blobs) == 0
}

// PendingUnit is one unit of a sent, unacknowledged write: its key, the version (digest of its
// raw bytes) that was sent, and the stream cursor once it is stored.
type PendingUnit struct {
	Key    string `json:"key"`
	Digest string `json:"digest"`
	End    string `json:"end"`
}

// reconcile settles the pending plan against the position the instance says it holds. At the
// cursor the agent already has, nothing of the plan landed; at the end of one of the plan's units,
// every unit up to it is stored AS IT WAS SENT and the cursor is that position. Either way the
// plan is settled; any other position is reported false and the plan is kept.
func (st *StreamState) reconcile(storedTo string) bool {
	if storedTo == st.Cursor {
		st.Pending = nil
		return true
	}
	for k, u := range st.Pending {
		if u.End != storedTo {
			continue
		}
		for _, done := range st.Pending[:k+1] {
			st.Units[done.Key] = done.Digest
		}
		st.Cursor, st.Pending = storedTo, nil
		return true
	}
	return false
}

// SessionState is everything the agent remembers about one ROOT session.
type SessionState struct {
	Runtime string `json:"runtime"`
	// Instance is where this session's prefix is bound NOW, "" when nowhere. ⚠ "" does NOT mean
	// "nothing of it ever left this host": a withdrawal empties it too. That question is answered
	// by the shipping history below, never by this field.
	Instance string `json:"instance,omitempty"`
	// BoundEver is every instance this session was EVER bound to, recorded with the binding — so
	// saved before its first upload there left. WithdrawnFrom is every instance this agent ASKED to
	// withdraw it, saved BEFORE the request leaves (a lost answer must not hide one): such an instance
	// may have journaled a deletion, which is FINAL for this (owner, host) there — any later upload
	// of the root is answered 410.
	//
	// 🔴 HistoryKept says both lists are COMPLETE: true only for a session this state first recorded
	// with an agent that keeps them. A state written by an earlier agent loads with it false, and for
	// such a session an empty BoundEver/WithdrawnFrom proves NOTHING — the earlier agent withdrew
	// sessions and set `instance` to "" without a trace. So a legacy hold is never clearable
	// ([HeldEntry.Clearable]) and a legacy session is probed before its first binding.
	BoundEver     []string `json:"bound_ever,omitempty"`
	WithdrawnFrom []string `json:"withdrawn_from,omitempty"`
	HistoryKept   bool     `json:"history_kept,omitempty"`
	// Held is FINAL: V only grows, so a held session stays held (decision 16). Nothing in a run
	// clears it, and a held session is skipped before routing on every later pass — so a rule change
	// never recovers one. The operator remedy is `cairn-capture --clear-held` (only for a hold
	// [HeldEntry.Clearable] admits), and the level is the run line's `held-backlog=`.
	Held       bool   `json:"held,omitempty"`
	HeldReason string `json:"held_reason,omitempty"`
	// Deleted names the instance that answered 410 for this session: its transcript was deleted
	// there (by its owner, a withdrawal or retention), which is FINAL — nothing of the session is
	// read, derived or sent again. "" when no instance has said so.
	Deleted string `json:"deleted,omitempty"`
	// V is what routing reads, grow-only: [scopeuse.Result]'s `Declare` accumulated, so WITHOUT F1's
	// `*` (#309). F1 asks "is the ledger EMPTY" — a fact about ONE run — and reaches routing for that
	// run only ([DecideRun]); persisted here, a pass that ran before the ledger line landed froze `*`
	// for good, and every later run placed the session owner-only on the default instance and
	// declared it so.
	V []string `json:"v,omitempty"`
	// Declared is what the agent DECLARES to the pod, grow-only: `V`, plus the `*` [Agent.route]
	// adds for an owner-only decision that is not F1's alone ([Decision.DeclaresStar]). F1 the pod
	// decides ITSELF, at view time, from the ledger it holds — a `*` declared here while this run's
	// ledger was empty would sit in the pod's grow-only `declared_scopes` and make the session
	// owner-only for good, after the ledger that answers F1 had landed (#266's audit, #309).
	Declared []string `json:"declared,omitempty"`
	// F1Since is when (unix seconds) the current F1 episode's DEFERRAL window began: the first pass
	// that saw F1 live while the session was bound to an instance on a multi-instance host
	// ([F1DeferWindow], [DecideRun]). F1Lapsed says that window has expired and the episode fell back
	// to the base rule (logged once). Both are CLEARED on any pass where F1 is false, so a later
	// episode gets a fresh window; 0/false is "no episode".
	F1Since  int64 `json:"f1_since,omitempty"`
	F1Lapsed bool  `json:"f1_lapsed,omitempty"`
	// OpencodeUpdated and OpencodeExportedAt are an opencode root's export-skip record
	// ([Agent.exportSettled]): the `updated` its `session list` row carried (epoch ms) at the last
	// pass whose export and ship of the root AND every child completed with nothing refused, held,
	// pending or left unshipped, and the wall-clock time (epoch ms) that pass's export began. Both
	// 0 when there is no such pass — and any pass that does not complete clears them.
	// Dir is the directory the session ran in — a Claude Code transcript's first `cwd`, an opencode
	// root's listed `directory` — and Repo what git said about it ([deriveRepo]), nil until a settled
	// answer exists. Both are recorded only for a session whose V is empty, the one case [Decide]
	// places by repository; Repo holds a scope and an owner, never a remote URL.
	Dir                string                  `json:"dir,omitempty"`
	Repo               *Repo                   `json:"repo,omitempty"`
	OpencodeUpdated    int64                   `json:"oc_updated,omitempty"`
	OpencodeExportedAt int64                   `json:"oc_exported_at,omitempty"`
	Evidence           scopeuse.Evidence       `json:"evidence"`
	Streams            map[string]*StreamState `json:"streams,omitempty"`
	Blobs              map[string]BlobState    `json:"blobs,omitempty"`
}

// BlobState is what was shipped of one blob. Size and modification time are compared FIRST, so
// an unchanged blob is never re-read: hashing every persisted tool result on every 60-second run
// cost ~311 MB of reads per run on the measured host (review round 1); decision 5's "idle
// sessions cost one stat per file" is what this makes true.
//
// `Cursor` is the version the instance holds ([blobCursor]); `Refused` marks a version whose 422
// named a request FIELD (the blob's name matched the pod's table) — held, and not resent until the
// file changes. `Rechecked` is the digest of a version whose CONTENT the pod's re-check refused:
// saved before its placeholder is sent, so those bytes are not sent by a later run.
type BlobState struct {
	Size      int64  `json:"size"`
	MtimeNs   int64  `json:"mtime_ns"`
	Digest    string `json:"digest"`
	Cursor    string `json:"cursor,omitempty"`
	Refused   string `json:"refused,omitempty"`
	Rechecked string `json:"rechecked,omitempty"`
}

// State is the agent's whole local state: one 0600 snapshot file, plus the append-only delta
// journal beside it (see [State.SaveSessions]).
type State struct {
	Schema   int                      `json:"schema"`
	Sessions map[string]*SessionState `json:"sessions"`
	// Generation tags the snapshot. Journal records carry the generation of the snapshot they
	// apply to; records from an older generation (left by a crash between compaction's rename and
	// the journal's removal) are ignored on load.
	Generation uint64 `json:"gen,omitempty"`
}

// journalCompactBytes is the journal size above which [State.SaveSessions] compacts into a full
// snapshot. The whole state is tens of MB (an 84 MB snapshot at ~5,700 sessions), so rewriting it
// per crash-critical save (one per stream write plan / binding — 14 in a measured pass) was
// ~1.2 GB written in one 5-minute pass. Deltas keep a pass to its changed sessions; compaction
// bounds both the journal and the read done by LoadState.
var journalCompactBytes int64 = 16 << 20

// journalRecord is one appended journal line: the full SessionState of every root changed by one
// checkpoint. Full per-session states (not field patches) keep replay a plain map assignment.
type journalRecord struct {
	Gen      uint64           `json:"gen"`
	Sessions []journalSession `json:"sessions"`
}

type journalSession struct {
	Root  string        `json:"root"`
	State *SessionState `json:"state"`
}

func journalPath(path string) string { return path + ".journal" }

// LoadState reads the state snapshot and replays the delta journal, or returns an empty state
// when neither exists.
//
// 🔴 AN UNREADABLE OR MALFORMED STATE IS AN ERROR, NOT A FRESH START. Starting over would re-ship
// every session from offset 0 under watermarks nobody can see — the duplicate the watermark exists
// to prevent.
func LoadState(path string) (*State, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		s := &State{Schema: 1, Sessions: map[string]*SessionState{}}
		if jerr := loadJournal(path, s); jerr != nil {
			return nil, jerr
		}
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("capture: the state file %s could not be opened: %w", path, err)
	}
	defer f.Close()
	var s State
	dec := json.NewDecoder(f)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("capture: the state file %s is malformed (%v); refusing rather than re-shipping everything", path, err)
	}
	if s.Schema != 1 {
		return nil, fmt.Errorf("capture: the state file %s has schema %d; this agent knows 1", path, s.Schema)
	}
	if s.Sessions == nil {
		s.Sessions = map[string]*SessionState{}
	}
	if err := loadJournal(path, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// loadJournal applies the delta journal's complete lines for this snapshot generation. A trailing
// line without its newline is a write torn by a crash and is ignored; a later append truncates it
// first ([appendJournal]).
func loadJournal(path string, s *State) error {
	jp := journalPath(path)
	data, err := os.ReadFile(jp)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("capture: the state journal %s could not be read: %w", jp, err)
	}
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break // torn tail from a killed append: never applied
		}
		line := data[:i]
		data = data[i+1:]
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec journalRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("capture: the state journal %s is malformed (%v); refusing rather than re-shipping everything", jp, err)
		}
		if rec.Gen != s.Generation {
			continue // a record for an older snapshot generation
		}
		for _, js := range rec.Sessions {
			s.Sessions[js.Root] = js.State
		}
	}
	return nil
}

// Save writes the FULL state snapshot atomically (a 0600 temporary file, fsynced, renamed over the
// old one), bumps the generation, and removes the delta journal. Compact JSON, not indented: the
// digest maps dominate the file, so indentation is pure extra bytes on every rewrite.
func (s *State) Save(path string) error {
	oldGen := s.Generation
	s.Generation = oldGen + 1
	raw, err := json.Marshal(s)
	if err != nil {
		s.Generation = oldGen
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		s.Generation = oldGen
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		s.Generation = oldGen
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		s.Generation = oldGen
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		s.Generation = oldGen
		return err
	}
	if err := tmp.Close(); err != nil {
		s.Generation = oldGen
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		s.Generation = oldGen
		return err
	}
	// After the rename the journal's old-generation records are ignored by LoadState, so removing
	// it is cleanup rather than part of crash safety; a failure to remove it cannot lose state.
	_ = os.Remove(journalPath(path))
	return nil
}

// SaveSessions appends ONLY the named roots' current state to the delta journal (fsynced), then
// compacts via [State.Save] once the journal exceeds [journalCompactBytes]. This is what crash-
// critical checkpoints and routine checkpoints call: writing the whole 75–84 MB state per stream
// plan/binding was measured at ~1.2 GB per 5-minute pass. An empty root set saves nothing.
func (s *State) SaveSessions(path string, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	// A snapshot must exist for a journal record to attach to: a fresh state (or one whose
	// snapshot the operator removed) compacts first instead of journaling against nothing.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return s.Save(path)
	} else if err != nil {
		return err
	}
	rec := journalRecord{Gen: s.Generation}
	for _, root := range roots {
		ss := s.Sessions[root]
		if ss == nil {
			continue
		}
		rec.Sessions = append(rec.Sessions, journalSession{Root: root, State: ss})
	}
	if len(rec.Sessions) == 0 {
		return nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	jp := journalPath(path)
	if err := appendJournal(jp, raw); err != nil {
		return err
	}
	if fi, err := os.Stat(jp); err == nil && fi.Size() > journalCompactBytes {
		return s.Save(path)
	}
	return nil
}

// appendJournal appends one complete JSON line (fsynced). A torn trailing line left by a killed
// append is truncated to the last newline first, so it cannot corrupt the new record.
func appendJournal(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if size := fi.Size(); size > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], size-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			keep := int64(0)
			const chunk = 64 * 1024
			for end := size; end > 0 && keep == 0; {
				start := end - chunk
				if start < 0 {
					start = 0
				}
				buf := make([]byte, end-start)
				if _, err := f.ReadAt(buf, start); err != nil {
					return err
				}
				if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
					keep = start + int64(i) + 1
				}
				end = start
			}
			if err := f.Truncate(keep); err != nil {
				return err
			}
		}
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		return err
	}
	return f.Sync()
}

// HeldEntry is one held session, as an operator listing shows it: enough to decide what to do with
// it and nothing that is transcript content.
type HeldEntry struct {
	Root          string
	Runtime       string
	Reason        string
	Instance      string
	Deleted       string
	BoundEver     []string
	WithdrawnFrom []string
	HistoryKept   bool
}

// Clearable reports whether clearing this hold is SAFE: [HeldEntry.Kept] has nothing to say.
func (e HeldEntry) Clearable() bool { return e.Kept() == "" }

// Kept is why clearing this hold is NOT safe, "" when it is. Only a hold that PROVABLY never left
// this host is clearable: the next pass then reads it and routes it under whatever the rules say.
//
//   - an instance answered 410, or a prefix is bound to one: clearing and shipping again can strand
//     that copy or duplicate it;
//   - it was WITHDRAWN from an instance: that instance journaled a final deletion, and the next
//     pass would re-send it there, be answered 410 and mark it deleted — the measured data loss
//     this guard closes;
//   - it was bound to an instance at all: something of it may have landed;
//   - its state predates the shipping history ([SessionState.HistoryKept]): the agent that wrote
//     it withdrew sessions and emptied `instance` without a trace, so "instance is empty" proves
//     nothing. The state carries no counter of what ever shipped (a withdrawal resets every
//     watermark), so no such hold can be proven safe, and it is kept.
func (e HeldEntry) Kept() string {
	switch {
	case e.Deleted != "":
		return "instance " + e.Deleted + " answered that this session's transcript was deleted there"
	case e.Instance != "":
		return "its prefix is bound to instance " + e.Instance
	case len(e.WithdrawnFrom) != 0:
		return "it was withdrawn from " + strings.Join(e.WithdrawnFrom, ",") + ", which may refuse a re-send for good (410)"
	case len(e.BoundEver) != 0:
		return "it was bound to " + strings.Join(e.BoundEver, ",") + ", so something of it may have left this host"
	case !e.HistoryKept:
		return "its state predates the shipping history, so nothing proves it never left this host (it may have been withdrawn)"
	}
	return ""
}

// Held lists the sessions the state marks HELD, sorted by root. 🔴 THE RUN SUMMARY'S `held=` CANNOT
// ANSWER THIS: it counts the holds made BY ONE PASS, so a permanently held session is in this list
// and in `held=0` at the same time.
func (s *State) Held() []HeldEntry {
	out := make([]HeldEntry, 0, len(s.Sessions))
	for root, ss := range s.Sessions {
		if ss == nil || !ss.Held {
			continue
		}
		out = append(out, HeldEntry{Root: root, Runtime: ss.Runtime, Reason: ss.HeldReason,
			Instance: ss.Instance, Deleted: ss.Deleted, BoundEver: ss.BoundEver, WithdrawnFrom: ss.WithdrawnFrom,
			HistoryKept: ss.HistoryKept})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	return out
}

// HeldCount is [State.Held]'s length.
func (s *State) HeldCount() int {
	n := 0
	for _, ss := range s.Sessions {
		if ss != nil && ss.Held {
			n++
		}
	}
	return n
}

// ClearHeld clears the hold on every session whose hold is [HeldEntry.Clearable], and returns the
// roots it cleared and those it left (with the reason it left them). It does NOT save: the caller
// decides when, and under the run lock only. `*` and `held_reason` are the ONLY fields touched — the
// watermarks, the binding and the withdrawal obligation are left exactly as they were.
func (s *State) ClearHeld() (cleared, kept []HeldEntry) {
	for _, e := range s.Held() {
		if !e.Clearable() {
			kept = append(kept, e)
			continue
		}
		ss := s.Sessions[e.Root]
		ss.Held = false
		ss.HeldReason = ""
		cleared = append(cleared, e)
	}
	return cleared, kept
}

func (s *State) session(root, runtime string) *SessionState {
	ss := s.Sessions[root]
	if ss == nil {
		// First seen by this agent: its shipping history is complete from here on.
		ss = &SessionState{Runtime: runtime, HistoryKept: true}
		s.Sessions[root] = ss
	}
	if ss.Streams == nil {
		ss.Streams = map[string]*StreamState{}
	}
	if ss.Blobs == nil {
		ss.Blobs = map[string]BlobState{}
	}
	return ss
}

func (ss *SessionState) stream(name string) *StreamState {
	st := ss.Streams[name]
	if st == nil {
		st = &StreamState{}
		ss.Streams[name] = st
	}
	if st.Units == nil {
		st.Units = map[string]string{}
	}
	return st
}

// shipped reports whether any upload of this session was ever ACKNOWLEDGED, as this state records
// it: a stream past its start, or a blob version the instance holds.
func (ss *SessionState) shipped() bool {
	for _, st := range ss.Streams {
		if st.Offset > 0 || st.Cursor != "" || len(st.Units) > 0 {
			return true
		}
	}
	for _, b := range ss.Blobs {
		if b.Cursor != "" {
			return true
		}
	}
	return false
}

// reset forgets every watermark, so the next ship starts from offset 0 (a re-ship, decision 16).
// Refusals are kept, a stream's and a blob's alike: a rewritten file is no less rewritten, and a
// name the re-check refuses no less refused, for moving instance.
func (ss *SessionState) reset() {
	for _, st := range ss.Streams {
		st.Offset, st.Fingerprint, st.FPLen, st.Cursor = 0, "", 0, ""
		st.Units = map[string]string{}
		st.Pending = nil
	}
	kept := map[string]BlobState{}
	for name, b := range ss.Blobs {
		if b.Refused != "" || b.Rechecked != "" {
			// Size and mtime go too unless it is held: a rechecked blob must be read again so its
			// placeholder ships to the new instance.
			if b.Refused == "" {
				b = BlobState{Rechecked: b.Rechecked}
			}
			b.Cursor = ""
			kept[name] = b
		}
	}
	ss.Blobs = kept
}

// ErrRunning is [LockState]'s answer when another run holds the lock.
var ErrRunning = errors.New("another capture run holds the lock")

// LockState takes the run lock — `<state>.lock`, an exclusive non-blocking `flock` — so two runs
// (a slow one and the next timer tick) never interleave writes of one session or overwrite each
// other's state. The lock goes with the process, so a crashed run leaves nothing to clean up.
func LockState(path string) (release func(), err error) {
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("capture: the run lock %s.lock cannot be opened: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrRunning
		}
		return nil, fmt.Errorf("capture: the run lock %s.lock cannot be taken: %w", path, err)
	}
	return func() { f.Close() }, nil
}

// CleanStateTemps removes the `.state-*` files a killed [State.Save] left beside the state file.
// Called under the run lock, so no live save owns one.
func CleanStateTemps(path string) {
	stale, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".state-*"))
	for _, p := range stale {
		_ = os.Remove(p)
	}
}
