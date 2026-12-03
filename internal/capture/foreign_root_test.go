package capture

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// `-foreign-claude-root`: more Claude Code projects roots whose sessions ran on ANOTHER filesystem.
// Synthetic throughout, on repo_route_test.go's world: owner `acme` routed to `client`.

// foreignIn writes session `id` under a second projects root `root`, as claudeIn does under the
// host's, and returns that root.
func foreignIn(t *testing.T, root, id, cwd string, n int) string {
	t.Helper()
	e := env{claude: root}
	claudeIn(t, e, id, cwd, n)
	return root
}

// TestAForeignSessionsCwdIsNeverResolvedOnThisHost is the property the flag exists for. The SAME
// session shape — no recorded scope, a cwd that IS a repository on this machine whose origin owner
// routes to `client` — goes to `client` under the host root (the control) and to the DEFAULT
// instance under a foreign root: its cwd names the other filesystem, so the host's repo at that path
// must not place it.
func TestAForeignSessionsCwdIsNeverResolvedOnThisHost(t *testing.T) {
	e := repoEnv(t)
	repo := gitRepo(t, t.TempDir(), "gamma-notes", "git@git.example.invalid:acme/gamma-notes.git")
	claudeIn(t, e, "s-host", repo, 2)
	foreign := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", repo, 3)
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{foreign}
	setOwnerRoutes(a, OwnerRoutes{"acme": "client"})
	mustRun(t, a)
	mustBeEmptyV(t, a, "s-host")
	mustBeEmptyV(t, a, "s-pod")
	if got := a.State.Sessions["s-host"].Instance; got != "client" {
		t.Fatalf("CONTROL: the host-root session in an acme repo was bound to %q, want client", got)
	}
	ss := a.State.Sessions["s-pod"]
	if ss.Instance != "personal" || ss.Dir != "" || ss.Repo != nil {
		t.Fatalf("the foreign session: instance=%q dir=%q repo=%v — want personal, no dir, no repo", ss.Instance, ss.Dir, ss.Repo)
	}
	if n := len(spooled(t, e, "personal", "s-pod", "main")); n != 3 || e.sink.has("client", "s-pod") {
		t.Fatalf("the foreign session's records: %d on personal, any on client=%v — want 3 and false", n, e.sink.has("client", "s-pod"))
	}
}

// TestAnUnreadableForeignRootRefusesOnlyItself: a volume that cannot be read is one refusal; the
// host's sessions and every other foreign root's still ship, and the run returns no error.
func TestAnUnreadableForeignRootRefusesOnlyItself(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 directory")
	}
	e := repoEnv(t)
	claudeIn(t, e, "s-host", "/nowhere", 2)
	bad := filepath.Join(t.TempDir(), "projects")
	foreignIn(t, bad, "s-bad", "/nowhere", 1)
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o700) })
	good := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-good", "/nowhere", 4)
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{bad, good, filepath.Join(t.TempDir(), "absent")}
	sum := mustRun(t, a)
	if sum.Refused != 1 || !strings.Contains(log.String(), "refused claude root "+bad) {
		t.Fatalf("refused=%d log=%q — want exactly the unreadable root refused, by name", sum.Refused, log.String())
	}
	if len(spooled(t, e, "personal", "s-host", "main")) != 2 || len(spooled(t, e, "personal", "s-good", "main")) != 4 {
		t.Fatalf("host=%d good=%d records shipped — want 2 and 4", len(spooled(t, e, "personal", "s-host", "main")),
			len(spooled(t, e, "personal", "s-good", "main")))
	}
}

// TestAnUnreadableHostRootStillFailsTheRun pins that the host root's contract is unchanged.
func TestAnUnreadableHostRootStillFailsTheRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 directory")
	}
	e := repoEnv(t)
	claudeIn(t, e, "s-host", "/nowhere", 1)
	if err := os.Chmod(e.claude, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.claude, 0o700) })
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", "/nowhere", 1)}
	if _, err := a.Run(); err == nil {
		t.Fatal("an unreadable host root returned no error")
	}
}

// TestASessionIdIsCapturedFromTheFirstRootOnly: the state is keyed by id, so a second copy of one id
// (host first, then foreign; and two foreign roots) is skipped and logged, never interleaved.
func TestASessionIdIsCapturedFromTheFirstRootOnly(t *testing.T) {
	e := repoEnv(t)
	claudeIn(t, e, "s-dup", "/nowhere", 2)
	f1 := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-dup", "/nowhere", 5)
	f2 := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-two", "/nowhere", 3)
	f3 := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-two", "/nowhere", 7)
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{f1, f2, f3}
	mustRun(t, a)
	if n := len(spooled(t, e, "personal", "s-dup", "main")); n != 2 {
		t.Fatalf("s-dup shipped %d records — want the host copy's 2", n)
	}
	if n := len(spooled(t, e, "personal", "s-two", "main")); n != 3 {
		t.Fatalf("s-two shipped %d records — want the first foreign copy's 3", n)
	}
	if got := strings.Count(log.String(), "already captured from another root"); got != 2 {
		t.Fatalf("%d skip lines logged, want 2:\n%s", got, log.String())
	}
}

// TestADryRunDoesNotResolveAForeignCwd: `--dry-run` prints the same decision `--run` makes.
func TestADryRunDoesNotResolveAForeignCwd(t *testing.T) {
	e := repoEnv(t)
	repo := gitRepo(t, t.TempDir(), "gamma-notes", "git@git.example.invalid:acme/gamma-notes.git")
	foreign := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", repo, 1)
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{foreign}
	setOwnerRoutes(a, OwnerRoutes{"acme": "client"})
	var out bytes.Buffer
	if err := a.DryRun(&out); err != nil {
		t.Fatal(err)
	}
	line := out.String()
	if !strings.Contains(line, "claude s-pod ") || strings.Contains(line, "client") {
		t.Fatalf("dry-run line for the foreign session names the owner-routed instance:\n%s", line)
	}
}

// ---- a container owns its volume: nothing it plants may make the HOST read a host file ----

// hostFile is a file OUTSIDE every projects root, shaped like a transcript so that, if it were read,
// it would ship line by line. Its marker must never reach any instance.
func hostFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "host-secret.txt")
	if err := os.WriteFile(p, []byte(claudeLine("s-link", "/nowhere", 0)+"\n"+claudeLine("s-link", "/nowhere", 1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// nothingOf fails if any instance holds any record of `id`.
func nothingOf(t *testing.T, e env, id string) {
	t.Helper()
	for _, inst := range []string{"personal", "client"} {
		if e.sink.has(inst, id) {
			t.Fatalf("records of %s reached %s", id, inst)
		}
	}
}

// TestASymlinkedSessionFileUnderAForeignRootIsRefusedNotFollowed is the audit's 🔴: a container
// makes `<project>/<id>.jsonl` a symlink to a host file; the host must not open it through the link.
func TestASymlinkedSessionFileUnderAForeignRootIsRefusedNotFollowed(t *testing.T) {
	e := repoEnv(t)
	root := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-real", "/nowhere", 2)
	link := filepath.Join(root, "-fixture-project", "s-link.jsonl")
	if err := os.Symlink(hostFile(t), link); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{root}
	sum := mustRun(t, a)
	nothingOf(t, e, "s-link")
	if sum.Refused < 1 || !strings.Contains(log.String(), "refused "+link) {
		t.Fatalf("refused=%d log=%q — want the link refused and named", sum.Refused, log.String())
	}
	if n := len(spooled(t, e, "personal", "s-real", "main")); n != 2 {
		t.Fatalf("CONTROL: the real session beside it shipped %d records, want 2", n)
	}
}

// TestASymlinkedProjectDirUnderAForeignRootIsNotFollowed: a project "directory" that is a link to a
// directory OUTSIDE the root, holding a well-formed session file. ⚠ Not followed at 9e40dad either
// (directory entries are lstat-typed); what is new is that the refusal is logged by path.
func TestASymlinkedProjectDirUnderAForeignRootIsNotFollowed(t *testing.T) {
	e := repoEnv(t)
	outside := foreignIn(t, filepath.Join(t.TempDir(), "outside"), "s-out", "/nowhere", 3)
	root := filepath.Join(t.TempDir(), "projects")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "-linked-project")
	if err := os.Symlink(filepath.Join(outside, "-fixture-project"), link); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{root}
	mustRun(t, a)
	nothingOf(t, e, "s-out")
	if !strings.Contains(log.String(), "refused "+link) {
		t.Fatalf("the linked project directory was skipped silently: %q", log.String())
	}
}

// TestAForeignRootWhosePathRunsThroughASymlinkIsRefused: the root's last components are the
// container's (`<volume>/claude/projects`); `claude` made a link to a host directory would make the
// host open THAT as the root.
func TestAForeignRootWhosePathRunsThroughASymlinkIsRefused(t *testing.T) {
	e := repoEnv(t)
	hostDir := t.TempDir()
	foreignIn(t, filepath.Join(hostDir, "projects"), "s-host-tree", "/nowhere", 2)
	vol := t.TempDir()
	if err := os.Symlink(hostDir, filepath.Join(vol, "claude")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(vol, "claude", "projects")
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{root}
	sum := mustRun(t, a)
	nothingOf(t, e, "s-host-tree")
	if sum.Refused != 1 || !strings.Contains(log.String(), "refused claude root "+root) {
		t.Fatalf("refused=%d log=%q — want the root refused", sum.Refused, log.String())
	}
}

// TestASymlinkedSessionFileUnderTheHostRootIsRefusedToo: the host root gets the same read-time
// rule. Measured: neither host this runs on holds a single symlink under its projects root, so
// nothing real is lost, and a link there is the same hazard from any other writer.
func TestASymlinkedSessionFileUnderTheHostRootIsRefusedToo(t *testing.T) {
	e := repoEnv(t)
	claudeIn(t, e, "s-real", "/nowhere", 2)
	link := filepath.Join(e.claude, "-fixture-project", "s-link.jsonl")
	if err := os.Symlink(hostFile(t), link); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	sum := mustRun(t, a)
	nothingOf(t, e, "s-link")
	if sum.Refused < 1 || len(spooled(t, e, "personal", "s-real", "main")) != 2 {
		t.Fatalf("refused=%d, real session %d records — want the link refused and the real one shipped",
			sum.Refused, len(spooled(t, e, "personal", "s-real", "main")))
	}
}

// TestAnAbsentForeignRootIsLoggedNotFailed: a removed volume is no sessions and no failure — and
// the run SAYS it was absent, which an empty volume does not.
func TestAnAbsentForeignRootIsLoggedNotFailed(t *testing.T) {
	e := repoEnv(t)
	absent := filepath.Join(t.TempDir(), "gone", "projects")
	empty := filepath.Join(t.TempDir(), "projects")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{absent, empty}
	sum := mustRun(t, a)
	if sum.Refused != 0 || strings.Count(log.String(), "is absent") != 1 || !strings.Contains(log.String(), absent+" is absent") {
		t.Fatalf("refused=%d log=%q — want exactly the absent root logged, no refusal", sum.Refused, log.String())
	}
}

// TestAForeignRootsOwnerPlacesItsSessionsByOriginOwner: `OWNER=DIR`. A session that recorded no
// scope under a root owned by `acme` (routed to `client`) lands on client; one under a root whose
// owner no rule names, and one under a root with no owner, land on the default.
func TestAForeignRootsOwnerPlacesItsSessionsByOriginOwner(t *testing.T) {
	e := repoEnv(t)
	acme := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-acme", "/work/r", 3)
	globex := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-globex", "/work/r", 2)
	bare := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-bare", "/work/r", 4)
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{"acme=" + acme, "globex=" + globex, bare}
	setOwnerRoutes(a, OwnerRoutes{"acme": "client"})
	mustRun(t, a)
	for id, want := range map[string]string{"s-acme": "client", "s-globex": "personal", "s-bare": "personal"} {
		if ss := a.State.Sessions[id]; ss == nil || ss.Instance != want {
			t.Fatalf("%s bound to %+v, want %s", id, ss, want)
		}
	}
	if n := len(spooled(t, e, "client", "s-acme", "main")); n != 3 || e.sink.has("personal", "s-acme") {
		t.Fatalf("s-acme: %d records on client, any on personal=%v", n, e.sink.has("personal", "s-acme"))
	}
}

// TestOpenInRefusesLinksAndNonRegularFiles is the READ-time layer on its own — what holds when a
// container swaps a file for a link after discovery listed it as regular (a unit test of [openIn]:
// it has no 9e40dad counterpart). Each case is a different way out of `base`.
func TestOpenInRefusesLinksAndNonRegularFiles(t *testing.T) {
	base := t.TempDir()
	outside := hostFile(t)
	mk := func(rel string) string {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	regular := mk("p/s.jsonl")
	if err := os.WriteFile(regular, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	finalOut, finalIn, fifo := mk("p/out.jsonl"), mk("p/in.jsonl"), mk("p/fifo.jsonl")
	parentLink := filepath.Join(base, "q")
	for _, err := range []error{
		os.Symlink(outside, finalOut),                 // final component -> outside base
		os.Symlink("s.jsonl", finalIn),                // final component -> INSIDE base (relative): still a link
		os.Symlink(filepath.Dir(outside), parentLink), // a parent directory -> outside base
		syscall.Mkfifo(fifo, 0o600),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if f, err := openIn(heldRoot(t, base), regular); err != nil {
		t.Fatalf("CONTROL: a regular file was refused: %v", err)
	} else {
		f.Close()
	}
	for _, p := range []string{finalOut, finalIn, filepath.Join(parentLink, filepath.Base(outside)), fifo, outside} {
		if f, err := openIn(heldRoot(t, base), p); err == nil {
			f.Close()
			t.Fatalf("openIn(%s) succeeded; want refused", p)
		}
	}
}

// TestOpenInRefusesAFileSwappedForALinkAfterItsLstat: the window a container could race — the
// session file is regular when lstat'ed and a link (to a host file) when opened. Only the
// descriptor-is-the-lstat'ed-file check catches it.
func TestOpenInRefusesAFileSwappedForALinkAfterItsLstat(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "s.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(base, "other.jsonl") // in-root, regular: the root and O_NOFOLLOW alone pass it
	if err := os.WriteFile(inside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	openInRace = func() {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("other.jsonl", p); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { openInRace = func() {} }()
	if f, err := openIn(heldRoot(t, base), p); err == nil {
		f.Close()
		t.Fatal("a file swapped for a link between lstat and open was opened")
	}
}

// TestACorrectedOwnerReroutesASessionNothingOfWhichShipped: run 1 names the owner wrongly
// (`acmee=`) and nothing of the session is acknowledged; run 2 corrects it (`acme=`) and the session
// lands on acme's instance — the owner is re-read from the flag, not trusted from the state.
func TestACorrectedOwnerReroutesASessionNothingOfWhichShipped(t *testing.T) {
	e := repoEnv(t)
	root := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", "/work", 3)
	e.sink.fail = map[string]error{"main": errors.New("the instance is down")}
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	setOwnerRoutes(a, OwnerRoutes{"acme": "client"})
	a.ForeignClaudeRoots = []string{"acmee=" + root}
	if _, err := a.Run(); err != nil {
		t.Fatal(err)
	}
	if ss := a.State.Sessions["s-pod"]; ss == nil || (ss.Streams["main"] != nil && ss.Streams["main"].Offset != 0) {
		t.Fatalf("CONTROL: run 1 must acknowledge nothing; state %+v", ss)
	}
	e.sink.fail = nil
	a.ForeignClaudeRoots = []string{"acme=" + root}
	mustRun(t, a)
	if got := a.State.Sessions["s-pod"].Instance; got != "client" {
		t.Fatalf("after the owner was corrected the session is bound to %q, want client", got)
	}
	if n := len(spooled(t, e, "client", "s-pod", "main")); n != 3 || e.sink.has("personal", "s-pod") {
		t.Fatalf("client holds %d records, personal holds any=%v — want 3 and false", n, e.sink.has("personal", "s-pod"))
	}
}

// TestAnOwnerChangeNeverMovesAShippedSession: once anything is acknowledged the owner the session
// was placed by is kept — a flag edit is not a decision to move shipped transcripts.
func TestAnOwnerChangeNeverMovesAShippedSession(t *testing.T) {
	e := repoEnv(t)
	root := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", "/work", 3)
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	setOwnerRoutes(a, OwnerRoutes{"acme": "client"})
	a.ForeignClaudeRoots = []string{"acmee=" + root}
	mustRun(t, a)
	a.ForeignClaudeRoots = []string{"acme=" + root}
	mustRun(t, a)
	if got := a.State.Sessions["s-pod"].Instance; got != "personal" || e.sink.has("client", "s-pod") || len(e.sink.withdrawn) != 0 {
		t.Fatalf("a shipped session moved on an owner edit: bound %q, on client=%v, withdrawals %v", got,
			e.sink.has("client", "s-pod"), e.sink.withdrawn)
	}
}
