package capture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// claudeSession is one ROOT Claude Code session on disk (R1): its own JSONL, each subagent's JSONL
// as a child stream, and every other file under its directory (persisted tool results, subagent
// metadata) as a blob.
type claudeSession struct {
	Root    string
	Streams map[string]string // stream name → path ("main", "subagent:<id>")
	Blobs   map[string]string // blob name (relative to the session dir) → path
	// Foreign is a session found under a `-foreign-claude-root`: it ran on another filesystem, so
	// its recorded `cwd` is never resolved on this one and a session that recorded no scope is
	// placed on the default instance ([decideByRepo]'s rule 3).
	//
	// 🔴 RESOLVING IT HERE WOULD ASK THE WRONG MACHINE. A container's `/work/repo` is a path on the
	// container's filesystem; asked of the host it is either absent (the zero Repo — harmless) or,
	// by coincidence, a DIFFERENT repository the host happens to hold at that path, whose `origin`
	// owner would then route the session. Not reading it removes the coincidence instead of hoping
	// the path is absent.
	Foreign bool
}

// claudeSessions is every root session under [Agent.ClaudeRoot] and then each of
// [Agent.ForeignClaudeRoots], in that order, and how many foreign roots were refused.
//
// 🔴 THE HOST ROOT FAILS THE RUN; A FOREIGN ROOT FAILS ONLY ITSELF. An unreadable host root is what
// it always was (the run's error). A foreign root is a volume another system creates and deletes —
// a container removed between two passes takes its volume with it — so one that cannot be read is
// logged and counted as one refusal, and every other session still ships. A root that does not
// exist is no sessions, as for the host root.
//
// 🔴 A SESSION ID IS CAPTURED FROM THE FIRST ROOT THAT HOLDS IT. The state is keyed by id; two roots
// holding one id (a copied volume) would otherwise interleave two files' offsets in one stream. The
// later copy is logged and skipped.
func (a *Agent) claudeSessions() ([]claudeSession, int, error) {
	var out []claudeSession
	if a.ClaudeRoot != "" {
		s, err := discoverClaude(a.ClaudeRoot)
		if err != nil {
			return nil, 0, err
		}
		out = s
	}
	seen := map[string]bool{}
	for _, cs := range out {
		seen[cs.Root] = true
	}
	refused := 0
	for _, root := range a.ForeignClaudeRoots {
		s, err := discoverClaude(root)
		if err != nil {
			a.logf("refused claude root %s: %v", root, err)
			refused++
			continue
		}
		for _, cs := range s {
			if seen[cs.Root] {
				a.logf("skipped %s under %s: the session id is already captured from another root", cs.Root, root)
				continue
			}
			seen[cs.Root] = true
			cs.Foreign = true
			out = append(out, cs)
		}
	}
	return out, refused, nil
}

// discoverClaude lists every root session under a Claude Code projects root.
//
// ⚠ `<project>/memory/` and anything else that is not `<project>/<id>.jsonl` or under
// `<project>/<id>/` is NOT transcript content and is never read (R1).
func discoverClaude(root string) ([]claudeSession, error) {
	projects, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []claudeSession
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		pdir := filepath.Join(root, p.Name())
		entries, err := os.ReadDir(pdir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			id := strings.TrimSuffix(name, ".jsonl")
			cs := claudeSession{Root: id, Streams: map[string]string{"main": filepath.Join(pdir, name)},
				Blobs: map[string]string{}}
			sdir := filepath.Join(pdir, id)
			_ = filepath.WalkDir(sdir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || !d.Type().IsRegular() {
					return nil
				}
				rel, _ := filepath.Rel(sdir, path)
				rel = filepath.ToSlash(rel)
				if dir, file := filepath.Split(rel); dir == "subagents/" && strings.HasPrefix(file, "agent-") &&
					strings.HasSuffix(file, ".jsonl") {
					cs.Streams["subagent:"+strings.TrimSuffix(strings.TrimPrefix(file, "agent-"), ".jsonl")] = path
					return nil
				}
				cs.Blobs[rel] = path
				return nil
			})
			out = append(out, cs)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	return out, nil
}

// openStream is os.Open, a variable only so a test can see WHICH stream files a run opened.
var openStream = os.Open

// FingerprintBytes is how much of a file's head the rewrite check remembers.
const FingerprintBytes = 4096

// ErrRewritten is a file whose already-shipped head changed, or which shrank below the watermark:
// it was rewritten, not appended, and an offset into it now points into different bytes.
var ErrRewritten = errors.New("capture: the file was rewritten, not appended; refusing to resume into different bytes")

// readNewLines returns every COMPLETE line after st.Offset, and the offset after the last one.
//
// 🔴 COMPLETE LINES ONLY. The runtime appends while this reads; a last line without its newline is
// a record still being written, and shipping it ships a fragment that does not parse. It waits
// for the next run.
//
// 🔴 AND IT REFUSES A REWRITE. Append-only was observed once (R2), not proven, so the head of the
// file already shipped is fingerprinted and re-checked before every resume.
//
// `limit` >= 0 stops at that offset: a re-ship from 0 reads only up to what the derivation saw.
func readNewLines(path string, st *StreamState, limit int64) ([][]byte, int64, string, int, error) {
	f, err := openStream(path)
	if err != nil {
		return nil, 0, "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, "", 0, err
	}
	size := info.Size()
	if size < st.Offset || (limit >= 0 && size < limit) {
		return nil, 0, "", 0, ErrRewritten
	}
	if st.FPLen > 0 {
		head := make([]byte, st.FPLen)
		if _, err := io.ReadFull(f, head); err != nil {
			return nil, 0, "", 0, ErrRewritten
		}
		if digest(head) != st.Fingerprint {
			return nil, 0, "", 0, ErrRewritten
		}
	}
	if st.Offset > 0 {
		// The byte BEFORE the watermark must still be the newline that ended the last shipped
		// line. The head fingerprint covers only the first 4 KiB; a rewrite past it that moved a
		// line boundary would otherwise resume mid-line into different bytes (review round 1).
		var nl [1]byte
		if _, err := f.ReadAt(nl[:], st.Offset-1); err != nil || nl[0] != '\n' {
			return nil, 0, "", 0, ErrRewritten
		}
	}
	if limit >= 0 {
		size = limit
	}
	if _, err := f.Seek(st.Offset, io.SeekStart); err != nil {
		return nil, 0, "", 0, err
	}
	buf, err := io.ReadAll(io.LimitReader(f, size-st.Offset))
	if err != nil {
		return nil, 0, "", 0, err
	}
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, st.Offset, st.Fingerprint, st.FPLen, nil
	}
	buf = buf[:end+1]
	var lines [][]byte
	for _, l := range bytes.SplitAfter(buf, []byte("\n")) {
		if len(l) == 0 {
			continue
		}
		lines = append(lines, bytes.TrimSuffix(l, []byte("\n")))
	}
	newOffset := st.Offset + int64(len(buf))
	fp, fpLen := st.Fingerprint, st.FPLen
	if fpLen < FingerprintBytes {
		n := newOffset
		if n > FingerprintBytes {
			n = FingerprintBytes
		}
		head := make([]byte, n)
		if _, err := f.ReadAt(head, 0); err != nil {
			return nil, 0, "", 0, err
		}
		fp, fpLen = digest(head), int(n)
	}
	return lines, newOffset, fp, fpLen, nil
}

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
