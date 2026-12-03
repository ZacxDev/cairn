//go:build !linux

package capture

import (
	"errors"
	"os"
)

// errForeignRootsLinuxOnly: a foreign root is opened with openat2 / an O_NOFOLLOW openat walk,
// which this platform's package syscall does not offer. Refused rather than opened by path.
var errForeignRootsLinuxOnly = errors.New("capture: -foreign-claude-root is supported on Linux only")

func openDirBeneath(base, rel string) (*os.File, error) { return nil, errForeignRootsLinuxOnly }

func rootFromDir(f *os.File) (*os.Root, error) { return nil, errForeignRootsLinuxOnly }
