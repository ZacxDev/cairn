package capture

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The round-2 audit's 🔴: a foreign root checked once and then RE-OPENED BY PATH for discovery and
// for every read. A container swaps the root's last component for a link to a host directory after
// the check, and the host ships host files. These swap the root at the FIRST file open of the run —
// after the root was checked and listed — the way the audit's run hooks did.
//
// Synthetic throughout; the host "secret" is a marker string.

const hostMarker = "HOST-ONLY-MARKER-ZQX"

// swapRootAtFirstOpen moves `root` aside and puts a link to `host` in its place, once, the first
// time a session file is about to be opened.
func swapRootAtFirstOpen(t *testing.T, root, host string) {
	t.Helper()
	done := false
	openInRace = func() {
		if done {
			return
		}
		done = true
		if err := os.Rename(root, root+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(host, root); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { openInRace = func() {} })
}

// hostTree is a host directory laid out exactly like the foreign root, so every relative path the
// run already listed resolves inside it.
func hostTree(t *testing.T, stream string, blob []byte) string {
	t.Helper()
	host := filepath.Join(t.TempDir(), "host-home")
	proj := filepath.Join(host, "-fixture-project")
	if err := os.MkdirAll(filepath.Join(proj, "s-pod"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "s-pod.jsonl"), []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	if blob != nil {
		if err := os.WriteFile(filepath.Join(proj, "s-pod", "tool-result.txt"), blob, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return host
}

func shippedAnything(e env, needle string) bool {
	for _, recs := range e.sink.records {
		for _, r := range recs {
			if bytes.Contains(r.Rec, []byte(needle)) {
				return true
			}
		}
	}
	for _, b := range e.sink.blobs {
		if bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

// TestARootSwappedForAHostLinkAfterItsCheckShipsNoHostStream: the swap lands at the session's first
// stream open; its SECOND stream (a subagent's) is read after it. The host tree holds a byte-identical
// main stream and a host file where the subagent stream is.
func TestARootSwappedForAHostLinkAfterItsCheckShipsNoHostStream(t *testing.T) {
	e := repoEnv(t)
	root := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", "/work", 3)
	subRel := filepath.Join("-fixture-project", "s-pod", "subagents", "agent-a1.jsonl")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, subRel)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, subRel), []byte(claudeLine("s-pod", "/work", 9)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stream, err := os.ReadFile(filepath.Join(root, "-fixture-project", "s-pod.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	host := hostTree(t, string(stream), nil)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(host, subRel)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, subRel), []byte(claudeLine("s-pod", "/"+hostMarker, 0)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	swapRootAtFirstOpen(t, root, host)
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{root}
	mustRun(t, a)
	if shippedAnything(e, hostMarker) {
		t.Fatal("a host file reached the instance as a stream through a root swapped after its check")
	}
	if n := len(spooled(t, e, "personal", "s-pod", "subagent:a1")); n != 1 {
		t.Fatalf("CONTROL: the volume's own subagent record should ship from the held root, got %d", n)
	}
}

// TestARootSwappedForAHostLinkAfterItsCheckShipsNoHostBlob: the host tree carries a byte-identical
// copy of the stream (so the stream read alone cannot tell) and a host "key" where the session's
// blob is. The blob must come from the volume.
func TestARootSwappedForAHostLinkAfterItsCheckShipsNoHostBlob(t *testing.T) {
	e := repoEnv(t)
	root := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", "/work", 2)
	sdir := filepath.Join(root, "-fixture-project", "s-pod")
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "tool-result.txt"), []byte("volume blob\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stream, err := os.ReadFile(filepath.Join(root, "-fixture-project", "s-pod.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	swapRootAtFirstOpen(t, root, hostTree(t, string(stream), []byte(hostMarker+" private key\n")))
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{root}
	mustRun(t, a)
	if shippedAnything(e, hostMarker) {
		t.Fatal("a host file reached the instance as a blob through a root swapped after its check")
	}
	if got := string(e.sink.blobs["personal/s-pod/tool-result.txt"]); got != "volume blob\n" {
		t.Fatalf("CONTROL: the volume's own blob should ship from the held root, got %q", got)
	}
}

// TestEachProjectsRootIsOpenedOncePerRun is the behavioural spy: across a whole run — discovery,
// every stream, every blob, of the host root and two foreign roots — the ONLY opens of a projects
// root by path are the one per root at the start. Any later re-open by path is the swap window.
func TestEachProjectsRootIsOpenedOncePerRun(t *testing.T) {
	e := repoEnv(t)
	claudeIn(t, e, "s-host", "/nowhere", 2)
	f1 := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-one", "/work", 2)
	f2 := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-two", "/work", 3)
	if err := os.MkdirAll(filepath.Join(f2, "-fixture-project", "s-two", "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"s-two/tool-result.txt", "s-two/subagents/agent-b.jsonl"} {
		if err := os.WriteFile(filepath.Join(f2, "-fixture-project", p), []byte(claudeLine("s-two", "/work", 0)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var opened, beneath []string
	openRootFn = func(dir string) (*os.Root, error) { opened = append(opened, dir); return os.OpenRoot(dir) }
	openDirBeneathFn = func(base, rel string) (*os.File, error) {
		beneath = append(beneath, filepath.Join(base, rel))
		return openDirBeneath(base, rel)
	}
	t.Cleanup(func() { openRootFn, openDirBeneathFn = os.OpenRoot, openDirBeneath })
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{f1, f2}
	mustRun(t, a)
	if len(spooled(t, e, "personal", "s-two", "subagent:b")) != 1 || len(e.sink.blobs) != 1 {
		t.Fatalf("CONTROL: the run must have read streams AND a blob under a foreign root (blobs=%d)", len(e.sink.blobs))
	}
	// The host root is opened by its path once; each foreign root is RESOLVED once (beneath the base)
	// and its Root made from that fd through /proc — never from its path.
	if len(opened) != 3 || opened[0] != e.claude || !strings.HasPrefix(opened[1], "/proc/self/fd/") ||
		!strings.HasPrefix(opened[2], "/proc/self/fd/") {
		t.Fatalf("roots opened: %q — want the host root's path, then two /proc/self/fd handles", opened)
	}
	if strings.Join(beneath, "\n") != f1+"\n"+f2 {
		t.Fatalf("foreign roots resolved: %q, want %q and %q once each", beneath, f1, f2)
	}
}

// TestNoCodeOpensAProjectsRootByPathButTheOneOpener is the structural half: the capture package
// reaches a projects root's contents only through the held handle, so no file in it may list or
// walk or open a directory by path. `openRootFn = os.OpenRoot` is the one sanctioned spelling.
func TestNoCodeOpensAProjectsRootByPathButTheOneOpener(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := strings.Replace(string(b), "var openRootFn = os.OpenRoot", "", 1)
		for _, banned := range []string{"os.ReadDir(", "filepath.WalkDir(", "os.OpenRoot("} {
			if strings.Contains(src, banned) {
				t.Errorf("%s calls %s — a projects root must be read only through its held handle", f, banned)
			}
		}
	}
}

// TestAMissingForeignRootBaseIsRefusedNotReportedAsAbsentRoots: a mistyped base would make every
// root beneath it read "absent" — the report a removed volume gets. It is one clear log line and
// every root it covers counted `refused=`; the host root still ships.
func TestAMissingForeignRootBaseIsRefusedNotReportedAsAbsentRoots(t *testing.T) {
	e := repoEnv(t)
	claudeIn(t, e, "s-host", "/nowhere", 2)
	// The roots are named beneath the base the operator MEANT; the base given does not exist, so
	// neither do they — exactly what a removed volume looks like, root by root.
	base := filepath.Join(t.TempDir(), "storge") // mistyped
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{filepath.Join(base, "pv1_ns_claim", "claude", "projects"),
		"acme=" + filepath.Join(base, "pv2_ns_claim", "claude", "projects")}
	a.ForeignRootBase = base
	sum := mustRun(t, a)
	if sum.Refused != 2 || strings.Contains(log.String(), "is absent") ||
		!strings.Contains(log.String(), "refused -foreign-root-base "+a.ForeignRootBase) {
		t.Fatalf("refused=%d log=%q — want 2 refusals and one base line, no 'absent'", sum.Refused, log.String())
	}
	if len(spooled(t, e, "personal", "s-host", "main")) != 2 {
		t.Fatal("CONTROL: the host root must still ship")
	}
}

// TestAForeignRootThatIsItselfALinkIsRefused: the swap done BEFORE the run — `projects` already a
// link to a host directory when the run starts.
func TestAForeignRootThatIsItselfALinkIsRefused(t *testing.T) {
	e := repoEnv(t)
	host := filepath.Join(t.TempDir(), "host")
	foreignIn(t, host, "s-host-tree", "/nowhere", 1)
	vol := t.TempDir()
	root := filepath.Join(vol, "projects")
	if err := os.Symlink(host, root); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &log)
	a.ForeignClaudeRoots = []string{root}
	sum := mustRun(t, a)
	if shippedAnything(e, "s-host-tree") || e.sink.has("personal", "s-host-tree") || sum.Refused != 1 {
		t.Fatalf("a root that is itself a link was read: refused=%d log=%q", sum.Refused, log.String())
	}
}

// TestARootSwappedAfterItsResolutionReadsThePinnedDirectory: the root's last component is swapped
// for a link to a host directory AFTER the kernel resolved it and BEFORE the Root is made from the
// fd. The Root is the pinned directory (through /proc/self/fd), so the volume's own session ships
// and nothing of the host's.
func TestARootSwappedAfterItsResolutionReadsThePinnedDirectory(t *testing.T) {
	e := repoEnv(t)
	root := foreignIn(t, filepath.Join(t.TempDir(), "projects"), "s-pod", "/work", 1)
	host := hostTree(t, claudeLine("s-pod", "/"+hostMarker, 0)+"\n", nil)
	openRootFn = func(dir string) (*os.Root, error) {
		if strings.HasPrefix(dir, "/proc/self/fd/") {
			if err := os.Rename(root, root+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(host, root); err != nil {
				t.Fatal(err)
			}
		}
		return os.OpenRoot(dir)
	}
	t.Cleanup(func() { openRootFn = os.OpenRoot })
	a := newAgent(t, e, repoRouting, &fakeRunner{}, &bytes.Buffer{})
	a.ForeignClaudeRoots = []string{root}
	mustRun(t, a)
	if shippedAnything(e, hostMarker) || len(spooled(t, e, "personal", "s-pod", "main")) != 1 {
		t.Fatalf("host marker shipped=%v, volume records=%d — want false and 1", shippedAnything(e, hostMarker),
			len(spooled(t, e, "personal", "s-pod", "main")))
	}
}
