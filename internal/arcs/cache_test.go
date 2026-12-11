package arcs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const cacheRecord = `{"schema":1,"home":"alpha-notes","slug":"gadget-rollout","status":"open","closing_kind":"check",` +
	`"declared_scopes":["alpha-notes"],"writers_measured":false,"readers_measured":false,"commits_total":0,` +
	`"commits_unstamped":0,"reported_at":"","members":[{"session":"s-0042","role":"originated","first_seen":""}],` +
	`"registered_by":"fixture","registered_at":"2000-01-02T00:00:00Z"}` + "\n"

// countingCache is a Cache whose decoder counts how often the FILE was actually read.
func countingCache(reads *int) *Cache {
	return &Cache{read: func(p string) (Snapshot, error) {
		*reads++
		return Journal{Path: p}.Read()
	}}
}

// TestTheCacheReadsTheJournalOncePerVersion: an unchanged (size, mtime) is served without a read; an
// append (size moves) and a same-size touch (mtime moves) are each read again. RED with the key check
// removed (every call reads) and with the store-into-cache line removed (every call reads).
func TestTheCacheReadsTheJournalOncePerVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(path, []byte(cacheRecord), 0o644); err != nil {
		t.Fatal(err)
	}
	reads := 0
	c := countingCache(&reads)
	first, fresh, err := c.Read(path)
	if err != nil || !fresh || reads != 1 || first.Records != 1 {
		t.Fatalf("first read: fresh=%v reads=%d records=%d err=%v", fresh, reads, first.Records, err)
	}
	again, fresh, err := c.Read(path)
	if err != nil || fresh || reads != 1 || again.Records != 1 {
		t.Fatalf("an unchanged journal must not be re-read: fresh=%v reads=%d err=%v", fresh, reads, err)
	}

	// An append: the size moves.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(cacheRecord); err != nil {
		t.Fatal(err)
	}
	f.Close()
	grown, fresh, err := c.Read(path)
	if err != nil || !fresh || reads != 2 || grown.Records != 2 {
		t.Fatalf("an append must be read: fresh=%v reads=%d records=%d err=%v", fresh, reads, grown.Records, err)
	}

	// The same size, a different mtime (a whole second away, so a coarse filesystem moves too).
	later := time.Date(2000, 1, 3, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if _, fresh, err := c.Read(path); err != nil || !fresh || reads != 3 {
		t.Fatalf("an mtime change must be read: fresh=%v reads=%d err=%v", fresh, reads, err)
	}
	if _, fresh, _ := c.Read(path); fresh || reads != 3 {
		t.Fatalf("and then served from the cache again: fresh=%v reads=%d", fresh, reads)
	}
}

// TestTheCacheNeverRemembersAMissingOrUnreadableJournal: "could not look" and "nothing registered
// yet" are re-evaluated on every call, so the first registration and a repaired journal are seen at
// once.
func TestTheCacheNeverRemembersAMissingOrUnreadableJournal(t *testing.T) {
	dir := t.TempDir()
	reads := 0
	c := countingCache(&reads)
	missing := filepath.Join(dir, "journal.jsonl")
	for i := 1; i <= 2; i++ {
		snap, fresh, err := c.Read(missing)
		if err != nil || !snap.Missing || !fresh || reads != i {
			t.Fatalf("missing #%d: missing=%v fresh=%v reads=%d err=%v", i, snap.Missing, fresh, reads, err)
		}
	}
	if err := os.WriteFile(missing, []byte(cacheRecord), 0o644); err != nil {
		t.Fatal(err)
	}
	if snap, _, err := c.Read(missing); err != nil || snap.Records != 1 {
		t.Fatalf("the first registration is seen at once: %+v %v", snap, err)
	}

	unreadable := filepath.Join(dir, "as-a-directory")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	before := reads
	for i := 1; i <= 2; i++ {
		if _, _, err := c.Read(unreadable); err == nil || reads != before+i {
			t.Fatalf("unreadable #%d: reads=%d err=%v", i, reads-before, err)
		}
	}
}
