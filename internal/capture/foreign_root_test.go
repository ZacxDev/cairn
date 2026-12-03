package capture

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
