package main

// `--reevaluate-held`, end to end through run() against real in-process worker pods: the one-off
// recovery of the holds the pre-#330 rule made for a scope the routing table does not name.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/capture"
)

const legacyGammaHold = "scope gamma-notes routes to no configured instance"

// legacyHeldWorld is a two-instance world (personal, client; the table names only alpha-notes) whose
// one session s-0001 the state records as the OLD rule left it: held for the unnamed `gamma-notes`, a
// legacy history (no history_kept), unbound, nothing shipped — plus an operator-frozen
// "routed back to …, which deleted" hold that must never be touched.
func legacyHeldWorld(t *testing.T) repoWorld {
	t.Helper()
	w := repoRoutedWorld(t, `{"alpha-notes":"personal"}`)
	if err := os.MkdirAll(filepath.Dir(w.statePath()), 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"schema":1,"sessions":{` +
		`"s-0001":{"runtime":"claude","held":true,"held_reason":"` + legacyGammaHold + `","v":["gamma-notes"],"declared":["gamma-notes"],"evidence":{}},` +
		`"s-frozen":{"runtime":"claude","held":true,"instance":"personal","held_reason":"routed back to client, which deleted this session's transcript: kept on personal","v":["gamma-notes"],"evidence":{}}}}`
	if err := os.WriteFile(w.statePath(), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

func stateSum(t *testing.T, w repoWorld) [32]byte {
	t.Helper()
	h := sha256.New()
	for _, p := range []string{w.statePath(), w.statePath() + ".journal"} {
		raw, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		h.Write(raw)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func reevalRun(t *testing.T, w repoWorld, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"--reevaluate-held"}, args...), &out, &errb, w.env)
	return code, out.String(), errb.String()
}

func lineFor(out, root string) string {
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Split(l, "\t"); len(f) > 1 && f[1] == root {
			return l
		}
	}
	return ""
}

// TestReevaluateHeldDryRunListsAndWritesNothing: no -worker, no -apply — a listing, with the session
// id, runtime, history, destination, owner-only and bytes on disk, and a byte-identical state.
func TestReevaluateHeldDryRunListsAndWritesNothing(t *testing.T) {
	w := legacyHeldWorld(t)
	before := stateSum(t, w)
	code, out, errb := reevalRun(t, w)
	if code != exitOK {
		t.Fatalf("exit %d\n%s", code, errb)
	}
	info, err := os.Stat(w.session())
	if err != nil {
		t.Fatal(err)
	}
	want := "unprobed\ts-0001\tclaude\tlegacy\tpersonal\towner-only\t" + itoa(info.Size()) + "\t" + legacyGammaHold + "\t"
	if l := lineFor(out, "s-0001"); !strings.HasPrefix(l, want) {
		t.Fatalf("s-0001's line is\n%q\nwant prefix\n%q", l, want)
	}
	if l := lineFor(out, "s-frozen"); !strings.HasPrefix(l, "excluded\ts-frozen\t") || !strings.Contains(l, "frozen by operator decision") {
		t.Fatalf("the frozen hold's line is %q", l)
	}
	if !strings.Contains(errb, "held=2 ship=0 unprobed=1 needs-server-restore=0 probe-failed=0 still-held=0 excluded=1 — dry run") {
		t.Fatalf("summary:\n%s", errb)
	}
	if stateSum(t, w) != before {
		t.Fatal("a dry run changed the state file")
	}
	if _, err := os.Stat(w.statePath() + ".lock"); err == nil {
		t.Fatal("a dry run created the run lock")
	}
}

// TestReevaluateHeldApplyRefusesWithoutAProbe: every hold it exists for is legacy, so nothing is
// cleared without the destination's answer.
func TestReevaluateHeldApplyRefusesWithoutAProbe(t *testing.T) {
	w := legacyHeldWorld(t)
	before := stateSum(t, w)
	if code, _, errb := reevalRun(t, w, "-apply"); code != exitUsage || !strings.Contains(errb, "needs -host, -worker and -capture-token-file") {
		t.Fatalf("exit %d\n%s", code, errb)
	}
	var errb bytes.Buffer
	if code := run([]string{"--list-held", "-apply"}, &bytes.Buffer{}, &errb, w.env); code != exitUsage {
		t.Fatalf("-apply outside --reevaluate-held: exit %d", code)
	}
	if stateSum(t, w) != before {
		t.Fatal("a refused apply changed the state")
	}
}

// TestReevaluateHeldApplyClearsAndTheNextPassShipsOwnerOnly: the destination answers the probe, the
// hold is cleared, the frozen one is not, and the next --run ships s-0001 to personal with `*`.
func TestReevaluateHeldApplyClearsAndTheNextPassShipsOwnerOnly(t *testing.T) {
	personal, other := newRunPod(t, true), newRunPod(t, true)
	w := legacyHeldWorld(t)
	workers := []string{"-host", "host-a", "-worker", personal.url, "-capture-token-file", w.tokenFile,
		"-worker", "client=" + other.url, "-capture-token-file", "client=" + w.tokenFile}
	code, out, errb := reevalRun(t, w, append(workers, "-apply")...)
	if code != exitOK || !strings.HasPrefix(lineFor(out, "s-0001"), "ship\ts-0001\t") ||
		!strings.Contains(out, "cleared\ts-0001\tclaude\tpersonal\n") || strings.Contains(out, "cleared\ts-frozen") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errb)
	}
	if m, _ := personal.arc.ReadMeta("s-0001"); m != nil {
		t.Fatal("the re-evaluation itself stored the session; only the next pass may")
	}
	st := readState(t, w)
	if frozen := st["sessions"].(map[string]any)["s-frozen"].(map[string]any); frozen["held"] != true {
		t.Fatal("the operator-frozen hold was cleared")
	}
	mustRunPass(t, w, append([]string{"--run"}, workers...))
	ss := sessionOf(t, readState(t, w))
	if ss["held"] == true || ss["instance"] != "personal" {
		t.Fatalf("after the pass: %v", ss)
	}
	m, err := personal.arc.ReadMeta("s-0001")
	if err != nil || m == nil || !slices.Contains(m.Declared, "*") {
		t.Fatalf("personal holds %+v (%v) — want s-0001 declared owner-only", m, err)
	}
}

// TestReevaluateHeldReportsAWithdrawnSessionAsNeedsRestore is 69d10fb7's shape: shipped to personal
// by an older binary, WITHDRAWN there (a final deletion for this uploader), then held with a legacy
// state that recorded no withdrawal. The probe answers 410: it is reported, NOT cleared — and the next
// pass neither re-holds it under a new reason nor sends anything.
func TestReevaluateHeldReportsAWithdrawnSessionAsNeedsRestore(t *testing.T) {
	personal, other := newRunPod(t, true), newRunPod(t, true)
	w := legacyHeldWorld(t)
	workers := []string{"-host", "host-a", "-worker", personal.url, "-capture-token-file", w.tokenFile,
		"-worker", "client=" + other.url, "-capture-token-file", "client=" + w.tokenFile}
	tok, err := capture.ReadTokenFile(w.tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	sink := &capture.HTTPSink{Host: "host-a", MaxRequest: capture.DefaultMaxRequest,
		Endpoints: map[string]capture.Endpoint{"personal": {URL: personal.url, Token: tok}}}
	// Land something of s-0001 on personal, then withdraw it — as the older binary did.
	if _, err := sink.Records(capture.Upload{Instance: "personal", Root: "s-0001", Runtime: "claude", Declared: []string{"gamma-notes"}},
		"main", []capture.Record{{Src: "0", Rec: []byte(w.line(0)[:len(w.line(0))-1]), End: itoa(int64(len(w.line(0))))}}); err != nil {
		t.Fatalf("CONTROL: the prefix did not land: %v", err)
	}
	if deleted, err := sink.Withdraw("personal", "s-0001"); err != nil || !deleted {
		t.Fatalf("CONTROL: the withdrawal: deleted=%v %v", deleted, err)
	}
	before := stateSum(t, w)
	code, out, errb := reevalRun(t, w, append(workers, "-apply")...)
	if code != exitOK || !strings.HasPrefix(lineFor(out, "s-0001"), "needs-server-restore\ts-0001\tclaude\tlegacy\tpersonal\t") ||
		strings.Contains(out, "cleared\t") || !strings.Contains(errb, "needs-server-restore=1") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errb)
	}
	if stateSum(t, w) != before {
		t.Fatal("a needs-restore hold changed the state")
	}
	before = stateSum(t, w)
	log := mustRunPass(t, w, append([]string{"--run"}, workers...))
	ss := sessionOf(t, readState(t, w))
	if ss["held"] != true || ss["held_reason"] != legacyGammaHold || ss["deleted"] != nil {
		t.Fatalf("after a pass: %v\n%s", ss, log)
	}
	if stateSum(t, w) != before {
		t.Fatalf("the pass touched the held session's state\n%s", log)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
