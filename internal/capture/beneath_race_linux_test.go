//go:build linux

package capture

import (
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"unsafe"
)

// The round-3 audit's 🔴: a container that owns `<volume>/claude` EXCHANGES it, in a loop, with a
// link to a host directory that has a `projects` child (renameat2 RENAME_EXCHANGE). Any check that
// resolves the path more than once can be won. These race that exchange against the root opener
// and count the handles that land in the HOST directory. Synthetic throughout.

const raceHostMarker = "HOST-ONLY-MARKER-RACE"

// renameExchange is renameat2(AT_FDCWD, a, AT_FDCWD, b, RENAME_EXCHANGE): package syscall has no
// wrapper, and the number differs by architecture.
func renameExchange(a, b string) error {
	var nr uintptr
	switch runtime.GOARCH {
	case "amd64":
		nr = 316
	case "arm64":
		nr = 276
	default:
		return syscall.ENOSYS
	}
	pa, _ := syscall.BytePtrFromString(a)
	pb, _ := syscall.BytePtrFromString(b)
	const atFDCWD, renameExchangeFlag = ^uintptr(99), 2 // AT_FDCWD = -100
	if _, _, e := syscall.Syscall6(nr, atFDCWD, uintptr(unsafe.Pointer(pa)), atFDCWD, uintptr(unsafe.Pointer(pb)), renameExchangeFlag, 0); e != 0 {
		return e
	}
	return nil
}

// raceWorld is a base, a volume whose `claude` is a real directory holding `projects`, and beside it
// `claude.alt`, a link to a host directory OUTSIDE the base whose `projects` carries the marker.
func raceWorld(t *testing.T) (base, root, claude, alt string) {
	t.Helper()
	base = t.TempDir()
	claude = filepath.Join(base, "vol", "claude")
	if err := os.MkdirAll(filepath.Join(claude, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	host := t.TempDir()
	if err := os.MkdirAll(filepath.Join(host, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "projects", raceHostMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alt = filepath.Join(base, "vol", "claude.alt")
	if err := os.Symlink(host, alt); err != nil {
		t.Fatal(err)
	}
	return base, filepath.Join(claude, "projects"), claude, alt
}

// raceOpens runs `n` root opens against a goroutine exchanging `claude` and `claude.alt` as fast as
// it can, and returns how many opens succeeded and how many of those were the HOST directory.
func raceOpens(t *testing.T, n int) (ok, host int) {
	t.Helper()
	base, root, claude, alt := raceWorld(t)
	var stop atomic.Bool
	done := make(chan error, 1)
	go func() {
		for !stop.Load() {
			if err := renameExchange(claude, alt); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < n; i++ {
		pr, err := openProjectsRoot(root, base)
		if err != nil {
			continue
		}
		ok++
		if _, err := pr.r.Stat(raceHostMarker); err == nil {
			host++
		}
		pr.r.Close()
	}
	stop.Store(true)
	if err := <-done; err != nil {
		t.Fatalf("the exchange loop could not run (renameat2: %v) — the race was not exercised", err)
	}
	return ok, host
}

const raceN = 20000

// TestAnIntermediateComponentRaceNeverYieldsAHostRoot (openat2). `ok` > 0 is the positive control:
// the opener did resolve the real volume while the race ran, so a zero host count is a measurement.
func TestAnIntermediateComponentRaceNeverYieldsAHostRoot(t *testing.T) {
	ok, host := raceOpens(t, raceN)
	t.Logf("openat2: %d opens, %d succeeded, %d host-directory handles", raceN, ok, host)
	if ok == 0 {
		t.Fatal("CONTROL: no open succeeded during the race; nothing was measured")
	}
	if host != 0 {
		t.Fatalf("%d of %d successful opens were the HOST directory", host, ok)
	}
}

// TestAnIntermediateComponentRaceNeverYieldsAHostRootOnTheWalk is the same race on the fallback a
// kernel without openat2 takes (forced: openat2 answers ENOSYS).
func TestAnIntermediateComponentRaceNeverYieldsAHostRootOnTheWalk(t *testing.T) {
	openat2Fn = func(int, string, *openHow) (int, error) { return -1, syscall.ENOSYS }
	t.Cleanup(func() { openat2Fn = openat2 })
	ok, host := raceOpens(t, raceN)
	t.Logf("walk: %d opens, %d succeeded, %d host-directory handles", raceN, ok, host)
	if ok == 0 {
		t.Fatal("CONTROL: no open succeeded during the race; nothing was measured")
	}
	if host != 0 {
		t.Fatalf("%d of %d successful opens were the HOST directory", host, ok)
	}
}

// TestAStaticIntermediateLinkIsRefused is the negative control: `claude` IS a link to the host
// directory before anything runs. Refused on both mechanisms.
func TestAStaticIntermediateLinkIsRefused(t *testing.T) {
	for _, walk := range []bool{false, true} {
		base, root, claude, alt := raceWorld(t)
		if err := renameExchange(claude, alt); err != nil {
			t.Fatal(err)
		}
		if walk {
			openat2Fn = func(int, string, *openHow) (int, error) { return -1, syscall.ENOSYS }
		}
		pr, err := openProjectsRoot(root, base)
		openat2Fn = openat2
		if err == nil {
			pr.r.Close()
			t.Fatalf("walk=%v: a root reached through a linked intermediate component was opened", walk)
		}
	}
}

// TestAnIntermediateLinkToASiblingVolumeIsRefused: a link that stays INSIDE the base (one volume's
// `claude` pointing at another volume's) is no escape, so only "no symlink at any component" refuses
// it — the base is shared by every volume, and no volume may reach another's.
func TestAnIntermediateLinkToASiblingVolumeIsRefused(t *testing.T) {
	for _, walk := range []bool{false, true} {
		base := t.TempDir()
		if err := os.MkdirAll(filepath.Join(base, "other", "claude", "projects"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(base, "vol"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../other/claude", filepath.Join(base, "vol", "claude")); err != nil {
			t.Fatal(err)
		}
		if walk {
			openat2Fn = func(int, string, *openHow) (int, error) { return -1, syscall.ENOSYS }
		}
		pr, err := openProjectsRoot(filepath.Join(base, "vol", "claude", "projects"), base)
		openat2Fn = openat2
		if err == nil {
			pr.r.Close()
			t.Fatalf("walk=%v: a root reached through a link to a sibling volume was opened", walk)
		}
	}
}

// TestTheWalkHoldsEachComponentItOpened is the deterministic variant: the walk is stopped after each
// component and the NEXT one is exchanged for the host link. Swapped before it is opened, it is
// refused (O_NOFOLLOW); swapped after, the walk continues from the fd it holds, so the root is the
// real volume.
func TestTheWalkHoldsEachComponentItOpened(t *testing.T) {
	openat2Fn = func(int, string, *openHow) (int, error) { return -1, syscall.ENOSYS }
	t.Cleanup(func() { openat2Fn, walkStepHook = openat2, func(string) {} })
	for _, after := range []string{"vol", "claude"} {
		base, root, claude, alt := raceWorld(t)
		swapped := false
		walkStepHook = func(opened string) {
			if opened == after && !swapped {
				swapped = true
				if err := renameExchange(claude, alt); err != nil {
					t.Fatal(err)
				}
			}
		}
		pr, err := openProjectsRoot(root, base)
		if !swapped {
			t.Fatalf("CONTROL: the hook never fired after %q", after)
		}
		switch after {
		case "vol": // `claude` is the link when the walk reaches it
			if err == nil {
				pr.r.Close()
				t.Fatal("swapped before it was opened: the link was followed")
			}
		case "claude": // `claude` was already held; `projects` resolves beneath the held directory
			if err != nil {
				t.Fatalf("swapped after it was opened: %v", err)
			}
			if _, serr := pr.r.Stat(raceHostMarker); serr == nil {
				t.Fatal("swapped after it was opened: the root is the HOST directory")
			}
			pr.r.Close()
		}
	}
}

// TestRootFromDirRefusesARootThatIsNotTheFdsInode reaches the identity refusal itself: the
// /proc/self/fd open is answered with a DIFFERENT directory (as a /proc that lies, or a reused fd,
// would), and the Root must be refused rather than trusted.
func TestRootFromDirRefusesARootThatIsNotTheFdsInode(t *testing.T) {
	base, _, _, _ := raceWorld(t)
	f, err := openDirBeneath(base, "vol/claude/projects")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	elsewhere := t.TempDir()
	openRootFn = func(dir string) (*os.Root, error) { return os.OpenRoot(elsewhere) }
	t.Cleanup(func() { openRootFn = os.OpenRoot })
	if r, err := rootFromDir(f); err == nil {
		r.Close()
		t.Fatal("a Root that is not the fd's directory was accepted")
	}
}

// TestRootFromDirIsThePinnedInode:the /proc/self/fd route lands on the directory the fd holds,
// even after that directory's PATH was replaced by a link to somewhere else.
func TestRootFromDirIsThePinnedInode(t *testing.T) {
	base, root, claude, alt := raceWorld(t)
	f, err := openDirBeneath(base, "vol/claude/projects")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := renameExchange(claude, alt); err != nil { // the PATH now leads to the host
		t.Fatal(err)
	}
	r, err := rootFromDir(f)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Stat(raceHostMarker); err == nil {
		t.Fatal("the Root made from the fd is the host directory")
	}
	if _, err := os.Stat(filepath.Join(root, raceHostMarker)); err != nil {
		t.Fatal("CONTROL: after the exchange the PATH should reach the host marker")
	}
}
