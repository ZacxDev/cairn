//go:build linux

package capture

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// openat2(2) is not in package syscall. 437 is its number on every Linux architecture that uses the
// unified syscall table — amd64, arm64, 386, arm, riscv64, ppc64, s390x — but NOT on MIPS (4437 /
// 5437 / 6437 by ABI), where 437 is a different call. So on MIPS openat2 is never issued and the
// O_NOFOLLOW walk is used; anywhere else an ENOSYS (a kernel before 5.6) falls back to the walk too.
// `struct open_how` is three u64s.
const sysOpenat2 = 437

const (
	resolveNoMagiclinks = 0x02
	resolveNoSymlinks   = 0x04
	resolveBeneath      = 0x08
)

type openHow struct {
	Flags, Mode, Resolve uint64
}

// openat2Fn is [openat2], a variable only so a test can force the ENOSYS fallback.
var openat2Fn = openat2

func openat2(dirfd int, path string, how *openHow) (int, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	// EAGAIN: a concurrent rename raced a RESOLVE_ lookup and the kernel asks for a retry. BOUNDED,
	// so a container renaming in a loop costs this root one refusal for the run, not a hung pass.
	var e syscall.Errno
	for i := 0; i < 64; i++ {
		r, _, en := syscall.Syscall6(sysOpenat2, uintptr(dirfd), uintptr(unsafe.Pointer(p)),
			uintptr(unsafe.Pointer(how)), unsafe.Sizeof(*how), 0, 0)
		if e = en; e == syscall.EINTR || e == syscall.EAGAIN {
			continue
		}
		if e != 0 {
			return -1, e
		}
		return int(r), nil
	}
	return -1, e
}

// walkStepHook runs after each component [walkBeneath] opens; only a test sets it, to swap the
// next component in that window.
var walkStepHook = func(opened string) {}

// walkBeneath opens `rel` beneath `dirfd` one component at a time, each `O_NOFOLLOW|O_DIRECTORY`
// relative to the fd of the one before: a symlink at ANY component fails that open (ELOOP or
// ENOTDIR), and a component swapped after it was opened is irrelevant — the next lookup is
// relative to the fd, not to a path.
func walkBeneath(dirfd int, rel string) (int, error) {
	cur, owned := dirfd, false
	for _, comp := range strings.Split(rel, "/") {
		fd, err := syscall.Openat(cur, comp, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if owned {
			syscall.Close(cur)
		}
		if err != nil {
			return -1, err
		}
		cur, owned = fd, true
		walkStepHook(comp)
	}
	return cur, nil
}

// openDirBeneath opens `base/rel` as a directory with NO symlink followed in ANY component of
// `rel`, enforced by the kernel: openat2 with RESOLVE_NO_SYMLINKS | RESOLVE_NO_MAGICLINKS |
// RESOLVE_BENEATH relative to `base`'s fd, or — where the kernel predates openat2 (ENOSYS) — a
// per-component `openat(O_NOFOLLOW|O_DIRECTORY)` walk. `base` itself is opened as configured: it is
// the operator-trusted ancestor, and nothing beneath it is trusted.
func openDirBeneath(base, rel string) (*os.File, error) {
	if err := checkRel(rel); err != nil {
		return nil, err
	}
	b, err := os.Open(base)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	bfd := int(b.Fd())
	fd, err := -1, error(syscall.ENOSYS)
	if !strings.HasPrefix(runtime.GOARCH, "mips") {
		fd, err = openat2Fn(bfd, rel, &openHow{
			Flags:   uint64(syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_CLOEXEC),
			Resolve: resolveNoSymlinks | resolveNoMagiclinks | resolveBeneath,
		})
	}
	if errors.Is(err, syscall.ENOSYS) {
		fd, err = walkBeneath(bfd, rel)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open beneath " + base, Path: rel, Err: err}
	}
	return os.NewFile(uintptr(fd), base+"/"+rel), nil
}

// rootFromDir turns an open directory into an [os.Root] WITHOUT resolving its path again: the
// stdlib has no fd-to-Root constructor, so it opens `/proc/self/fd/<n>`, a magic link the kernel
// resolves to the pinned inode itself — and then requires the Root to BE that inode (fstat of the
// fd vs. stat of the Root), so a /proc that answered anything else is refused, not trusted.
func rootFromDir(f *os.File) (*os.Root, error) {
	want, err := f.Stat()
	if err != nil {
		return nil, err
	}
	r, err := openRootFn(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil {
		return nil, err
	}
	got, err := r.Stat(".")
	if err != nil || !os.SameFile(want, got) {
		r.Close()
		return nil, fmt.Errorf("capture: %s: the root opened through /proc is not the directory resolved", f.Name())
	}
	return r, nil
}
