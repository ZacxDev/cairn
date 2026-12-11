package arcs

import (
	"os"
	"sync"
	"time"
)

// Cache holds the last DECODED journal, so a read whose file has not changed costs one `stat`
// instead of an `os.ReadFile` plus a full fold. The zero value is ready to use and safe for
// concurrent callers. Stdlib only, like every package the pod imports.
//
// 🔴 THE KEY IS (path, size, mtime), AND WHY THAT IS ENOUGH HERE. The journal is append-only: every
// registration `Register` makes grows the file, so a change is always a size change even on a
// filesystem whose mtime is coarse. What the key CANNOT see is a same-size rewrite within one mtime
// tick — an operator replacing the file by hand with exactly as many bytes in the same instant. That
// is not a path this package writes, and the next append (or any touch) clears it.
//
// 🔴 A STAT/READ RACE NEVER SERVES STALE CONTENT, ONLY A SPARE READ. The key is taken BEFORE the
// read: if the file grows between the two, the newer bytes are cached under the older key, the next
// stat yields a different key, and the file is read again.
//
// 🔴 ONLY A SUCCESSFUL READ OF AN EXISTING FILE IS CACHED. A missing journal (`Missing`) and an
// unreadable one (`*JournalUnreadableError`) are re-evaluated on every call, so "could not look" is
// never remembered and the first registration is visible at once.
//
// ⚠ THE RETURNED SNAPSHOT IS SHARED, READ-ONLY. Callers get the same `Latest` map and member slices
// until the file changes; every caller in this repo reads them and copies before sorting
// (`Sorted`, `report.ArcReport.SortedMembers`). A caller that mutated one would corrupt every later
// answer, so none may.
type Cache struct {
	mu   sync.Mutex
	key  cacheKey
	snap Snapshot
	ok   bool
	// read is the decoder, a seam for the test that counts reads; nil means `Journal.Read`.
	read func(path string) (Snapshot, error)
}

type cacheKey struct {
	path  string
	size  int64
	mtime time.Time
}

// Read is [Journal.Read] through the cache. `fresh` is true when THIS call decoded the file — the
// caller's signal for anything that should happen once per journal version (a damage warning), not
// once per request.
func (c *Cache) Read(path string) (snap Snapshot, fresh bool, err error) {
	info, statErr := os.Stat(path)
	var key cacheKey
	cacheable := statErr == nil && info.Mode().IsRegular()
	if cacheable {
		key = cacheKey{path: path, size: info.Size(), mtime: info.ModTime()}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cacheable && c.ok && c.key.path == key.path && c.key.size == key.size && c.key.mtime.Equal(key.mtime) {
		return c.snap, false, nil
	}
	read := c.read
	if read == nil {
		read = func(p string) (Snapshot, error) { return Journal{Path: p}.Read() }
	}
	snap, err = read(path)
	if err != nil || !cacheable || snap.Missing {
		c.ok = false
		return snap, true, err
	}
	c.key, c.snap, c.ok = key, snap, true
	return snap, true, nil
}
