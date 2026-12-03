package archive

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/redact"
)

// failingDerived is a [Derived] whose Forget fails for the roots in `fail`.
type failingDerived struct {
	fail   map[string]bool
	forgot []string
}

func (d *failingDerived) Committed(string) {}
func (d *failingDerived) Forget(root string) error {
	if d.fail[root] {
		return errors.New("the index is down")
	}
	d.forgot = append(d.forgot, root)
	return nil
}

// TestOneRootWhoseDeletionFailsDoesNotStopTheSweep — two expired sessions; the derived index fails to
// forget the FIRST (in the sweep's sorted order). The second is still deleted, the first is left whole
// (its meta stays), and the sweep's error says one session could not be deleted. RED before: the
// sweep returned at the first failure and the second outlived its retention.
func TestOneRootWhoseDeletionFailsDoesNotStopTheSweep(t *testing.T) {
	red, err := redact.New(redact.SelfTestKey(41), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2000, 1, 2, 3, 4, 5, 0, time.UTC)
	d := &failingDerived{fail: map[string]bool{"s-sweep-01": true}}
	a, err := Open(Config{Dir: t.TempDir(), Retention: time.Hour, Quota: 1 << 30, Recheck: red, Now: func() time.Time { return now }, Derived: d})
	if err != nil {
		t.Fatal(err)
	}
	who := Uploader{Owner: "user:usr_sweep", Host: "host-a"}
	for _, root := range []string{"s-sweep-01", "s-sweep-02"} {
		if _, err := a.AppendRecords(who, Upload{Root: root, Runtime: "claude", To: "1"}, "main",
			[]Record{{Src: "0", Rec: []byte(`{"type":"user","message":{"role":"user","content":"synthetic"}}`)}}); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(2 * time.Hour)
	deleted, err := a.Sweep()
	if err == nil || !strings.Contains(err.Error(), "1 session(s) could not be deleted") {
		t.Errorf("the sweep's error is %v, want one naming 1 failed session", err)
	}
	if len(deleted) != 1 || deleted[0] != "s-sweep-02" {
		t.Fatalf("the sweep deleted %v, want s-sweep-02 — the root after the failed one", deleted)
	}
	if m, _ := a.ReadMeta("s-sweep-01"); m == nil {
		t.Error("the root whose forget failed lost its meta: a failed deletion must leave the session whole")
	}
	if m, _ := a.ReadMeta("s-sweep-02"); m != nil {
		t.Error("s-sweep-02 is still stored")
	}
}
