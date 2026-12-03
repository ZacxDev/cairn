package capture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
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
	// Owner is the `OWNER=` a `-foreign-claude-root OWNER=DIR` named: the origin owner of the repo
	// the container's agent worked in, said by whoever configured the root because the cwd cannot be
	// asked. A foreign session that recorded no scope is placed by it exactly as a host session is by
	// its repo's `origin` owner ([decideByRepo]'s rule 2, `-route-origin-owner`); "" places it on the
	// default instance (rule 3).
	Owner string
	// Base is the projects root the session was found under. EVERY file of the session is opened
	// beneath it and only beneath it ([openIn]).
	Base string
}

// foreignRepo is the [Repo] a foreign session that recorded no scope is placed by: its root's
// OWNER, with no scope (the repo's name was not given, so the table's scope rule cannot apply). Nil
// for a host session or a root with no owner — the default instance.
func (cs claudeSession) foreignRepo() *Repo {
	if !cs.Foreign || cs.Owner == "" {
		return nil
	}
	return &Repo{Owner: cs.Owner}
}

// parseForeignRoot splits a `-foreign-claude-root` value: `DIR` or `OWNER=DIR`, DIR absolute. An
// absolute path starts with `/`, so a value that does not is `OWNER=` followed by one.
func parseForeignRoot(v string) (owner, dir string, err error) {
	if !strings.HasPrefix(v, "/") {
		i := strings.Index(v, "=/")
		if i <= 0 || strings.ContainsAny(v[:i], "/= ") {
			return "", "", fmt.Errorf("-foreign-claude-root %q: want an absolute DIR or OWNER=DIR", v)
		}
		owner, v = v[:i], v[i+1:]
	}
	return owner, filepath.Clean(v), nil
}

// ParseForeignRoots checks every `-foreign-claude-root` value up front, so a malformed one is a
// usage error before anything is read.
func ParseForeignRoots(values []string) error {
	for _, v := range values {
		if _, _, err := parseForeignRoot(v); err != nil {
			return err
		}
	}
	return nil
}

// errNotRegular is a session file that is not a regular file where one was listed — a symlink,
// a FIFO, a device. It is refused, never read.
var errNotRegular = errors.New("not a regular file")

// openIn opens `path`, which lies beneath `base`, for reading.
//
// 🔴 A PROJECTS ROOT MAY BE WRITTEN BY SOMEONE ELSE, AND THE HOST READS IT. A container agent owns
// its volume: a `<id>.jsonl` it makes a symlink to a host path would otherwise be opened ON THE
// HOST, following the link, and its lines shipped as transcript. So:
//   - the path is resolved through an [os.Root] on `base`: no component — a project directory, the
//     session directory, `subagents/` — may lead outside `base`, however it is swapped mid-run
//     (the root's traversal is openat-based, not a string check);
//   - the final component must not be a symlink even when its target lies inside `base`: it is
//     lstat'ed (beneath the root) and must be a REGULAR file, then opened, and the OPENED file must
//     be that same file (fstat, [os.SameFile]) — a swap to a link between the two is refused. ⚠
//     `O_NOFOLLOW` is passed but is NOT what enforces this: measured, [os.Root.OpenFile] still
//     follows a relative in-root symlink with it set;
//   - `O_NONBLOCK`, so a FIFO planted there is refused by the lstat without the open ever blocking.
//     The descriptor IS the lstat'ed regular file (SameFile), so nothing can change between the
//     check and the read.
//
// Discovery already skips non-regular entries by their directory type (an lstat); this is the
// check that holds at READ time, when the container may have replaced the file since.
func openIn(base, path string) (*os.File, error) {
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("capture: %s is not beneath %s", path, base)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	listed, err := r.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !listed.Mode().IsRegular() {
		return nil, fmt.Errorf("capture: %s: %w", path, errNotRegular)
	}
	openInRace()
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !os.SameFile(listed, info) {
		f.Close()
		return nil, fmt.Errorf("capture: %s: %w (or replaced while it was opened)", path, errNotRegular)
	}
	return f, nil
}

// openInRace runs between [openIn]'s lstat and its open; only a test sets it, to swap the file in
// that window.
var openInRace = func() {}

// statIn is [openIn] plus fstat: a blob's size and time, from the file that would be read.
func statIn(base, path string) (os.FileInfo, error) {
	f, err := openIn(base, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// readIn is [openIn] plus a whole read.
func readIn(base, path string) ([]byte, error) {
	f, err := openIn(base, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// checkForeignRoot refuses a foreign root whose own path runs through a symlink.
//
// 🔴 THE ROOT'S LAST COMPONENTS ARE THE CONTAINER'S TOO. `<volume>/claude/projects` names
// directories the container created; `claude` replaced by a link to a host directory would make
// [os.OpenRoot] open THAT as the root, and everything beneath it would pass [openIn]'s checks. So
// the configured path must already be the real one (EvalSymlinks changes nothing), and the root a
// run opens must be the same directory as that path afterwards — a swap between the two is caught
// by the second check.
func checkForeignRoot(dir string) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if real != dir {
		return fmt.Errorf("capture: foreign root %s runs through a symlink (to %s); refused", dir, real)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	opened, err := r.Stat(".")
	if err != nil {
		return err
	}
	now, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, now) {
		return fmt.Errorf("capture: foreign root %s changed while it was opened; refused", dir)
	}
	return nil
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
	refused := 0
	if a.ClaudeRoot != "" {
		d, err := discoverClaude(a.ClaudeRoot)
		if err != nil {
			return nil, 0, err
		}
		refused += a.logRejected(d)
		out = d.sessions
	}
	seen := map[string]bool{}
	for _, cs := range out {
		seen[cs.Root] = true
	}
	for _, spec := range a.ForeignClaudeRoots {
		owner, root, err := parseForeignRoot(spec)
		if err == nil {
			err = checkForeignRoot(root)
			if errors.Is(err, os.ErrNotExist) {
				// 🔴 SAID, NOT SILENT: a removed volume is no sessions and no failure, but a root
				// that is absent reads exactly like one that is empty unless the run says which.
				a.logf("claude root %s is absent: no sessions read from it", root)
				continue
			}
		}
		var d discovery
		if err == nil {
			d, err = discoverClaude(root)
		}
		if err != nil {
			a.logf("refused claude root %s: %v", root, err)
			refused++
			continue
		}
		refused += a.logRejected(d)
		for _, cs := range d.sessions {
			if seen[cs.Root] {
				a.logf("skipped %s under %s: the session id is already captured from another root", cs.Root, root)
				continue
			}
			seen[cs.Root] = true
			cs.Foreign, cs.Owner = true, owner
			out = append(out, cs)
		}
	}
	return out, refused, nil
}

// logRejected logs each entry discovery refused and returns how many.
func (a *Agent) logRejected(d discovery) int {
	for _, p := range d.rejected {
		a.logf("refused %s: a symlink or other non-regular entry where a session file or project directory goes; not followed", p)
	}
	return len(d.rejected)
}

// discovery is one projects root's sessions, and the entries refused because they are links or
// other non-regular files where a session file or project directory goes.
type discovery struct {
	sessions []claudeSession
	rejected []string
}

// discoverClaude lists every root session under a Claude Code projects root.
//
// ⚠ `<project>/memory/` and anything else that is not `<project>/<id>.jsonl` or under
// `<project>/<id>/` is NOT transcript content and is never read (R1).
//
// 🔴 ENTRY TYPES ARE THE DIRECTORY'S OWN (lstat), SO NO LINK IS FOLLOWED HERE: a project
// "directory" or a `<id>.jsonl` that is a symlink is REJECTED, by path, and counted by the caller;
// inside a session directory the walk neither follows a linked directory nor lists a linked file.
// [openIn] repeats the check at read time.
func discoverClaude(root string) (discovery, error) {
	var out discovery
	projects, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	for _, p := range projects {
		if p.Type()&os.ModeSymlink != 0 {
			out.rejected = append(out.rejected, filepath.Join(root, p.Name()))
			continue
		}
		if !p.IsDir() {
			continue
		}
		pdir := filepath.Join(root, p.Name())
		entries, err := os.ReadDir(pdir)
		if err != nil {
			return out, err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			if !e.Type().IsRegular() {
				out.rejected = append(out.rejected, filepath.Join(pdir, name))
				continue
			}
			id := strings.TrimSuffix(name, ".jsonl")
			cs := claudeSession{Root: id, Streams: map[string]string{"main": filepath.Join(pdir, name)},
				Blobs: map[string]string{}, Base: root}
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
			out.sessions = append(out.sessions, cs)
		}
	}
	sort.Slice(out.sessions, func(i, j int) bool { return out.sessions[i].Root < out.sessions[j].Root })
	return out, nil
}

// openStream is [openIn], a variable only so a test can see WHICH stream files a run opened.
var openStream = openIn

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
func readNewLines(base, path string, st *StreamState, limit int64) ([][]byte, int64, string, int, error) {
	f, err := openStream(base, path)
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
