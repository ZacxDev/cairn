package client

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ROUND-1 AUDIT FIXES on #338 (comment 7439176752): Y1, Y3, G1, G2, G3, G4, at the verbs. The
// pod-side half of the freeze (Y2) is `internal/api/freeze_test.go`.

// requirementsEntry is a beta-notes entry with a `## Requirements` section and a journal.
func requirementsEntry(service, requirements string, journal ...string) string {
	return "---\nservice: " + service + "\nscope: beta-notes\n---\n\n## What it is\n\nA synthetic gadget.\n\n" +
		"## Requirements\n\n" + requirements + "\n\n## Nuance / work-history\n\n" + strings.Join(journal, "\n") + "\n"
}

// TestAppendRefusesAMarkerBehindAUnicodeSpace — Y1 at the verb. RED at 5477a18: each of the six
// texts below exits 0 and is SENT, because the judge read the raw text while the pod stores it
// stripped (`write.StoredBulletText`), as a declared marker.
func TestAppendRefusesAMarkerBehindAUnicodeSpace(t *testing.T) {
	writes := writeHost(t, "gearbox", nil)
	for _, sp := range []string{" ", " ", "　"} {
		for _, marker := range []string{"OPEN: a smuggled chore", "RESOLVED abc1234: a smuggled closure"} {
			text := sp + marker
			code, _, stderr := runCLI(t, "append", "--scope", "beta-notes", "--ref", "gearbox",
				"--session", "ses-w3v5", "--text", text)
			if code != ExitWriteRefused || !strings.Contains(stderr, "refused: this write ADDS an `OPEN:`/`RESOLVED`") {
				t.Errorf("append %q: exit %d, want %d with the freeze's sentence\n%s", text, code, ExitWriteRefused, stderr)
			}
		}
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("%d smuggled marker append(s) reached the pod", n)
	}
	// Control: a leading NBSP on a kinded, marker-free text is sent.
	if code, _, stderr := runCLI(t, "append", "--scope", "beta-notes", "--ref", "gearbox", "--session",
		"ses-w3v5", "--text", " conclusion: the reaper wins"); code != ExitOK || writes.Load() != 1 {
		t.Fatalf("the control: exit %d writes %d\n%s", code, writes.Load(), stderr)
	}
}

// TestTheFreezeCoversRequirementsMarkers — G1. RED at 5477a18: the requirements section was not
// judged, so both refusal rows exit 0 (validate) and send the put (exit 0, 1 write).
func TestTheFreezeCoversRequirementsMarkers(t *testing.T) {
	baseBody := requirementsEntry("gearbox", "- OPEN: (operator) the gearbox names its owner.",
		"- 2000-01-01: pointer: runbooks/gearbox.md")
	added := requirementsEntry("gearbox",
		"- OPEN: (operator) the gearbox names its owner.\n- OPEN: (operator) a brand new tracked chore.",
		"- 2000-01-01: pointer: runbooks/gearbox.md")
	flipped := requirementsEntry("gearbox", "- RESOLVED 9a8b7c6: (operator) the gearbox names its owner.",
		"- 2000-01-01: pointer: runbooks/gearbox.md")

	t.Run("validate", func(t *testing.T) {
		ledgerHost(t)
		base := draft(t, "base-copy", "gearbox.md", baseBody)
		for _, r := range []struct {
			name, body string
			want       int
		}{{"added", added, ExitCorrupt}, {"flipped", flipped, ExitOK}} {
			p := draft(t, "beta-notes", "gearbox.md", r.body)
			code, stdout, stderr := runCLI(t, "validate", "--file", p, "--base", base, "--json")
			if code != r.want {
				t.Errorf("%s: exit %d, want %d\n%s", r.name, code, r.want, stderr)
			}
			var doc struct {
				Markers struct {
					Requirements struct{ Base, Draft struct{ Open, Resolved int } }
				}
			}
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatalf("%s: %v\n%s", r.name, err, stdout)
			}
			if doc.Markers.Requirements.Base.Open != 1 {
				t.Errorf("%s: markers.requirements.base = %+v, want 1 open", r.name, doc.Markers.Requirements.Base)
			}
		}
	})
	t.Run("put", func(t *testing.T) {
		writes := writeHost(t, "gearbox", []byte(baseBody))
		f := filepath.Join(t.TempDir(), "gearbox.md")
		if err := os.WriteFile(f, []byte(added), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCLI(t, "put", "--scope", "beta-notes", "--ref", "gearbox", "--file", f)
		if code != ExitWriteRefused || writes.Load() != 0 {
			t.Fatalf("an added requirements OPEN: exit %d writes %d, want %d and 0\n%s",
				code, writes.Load(), ExitWriteRefused, stderr)
		}
		if !strings.Contains(stderr, "under ## Requirements open 1 → 2") {
			t.Errorf("the refusal does not name the requirements count:\n%s", stderr)
		}
	})
}

// TestValidateFileNeverJudgesADraftAgainstItself — G2. RED at 5477a18: `--file` naming the cached
// copy itself (and `--base` naming the `--file`) compared the draft with itself, so a brand-new
// `OPEN:` exited 0 with `base.source: cache`/`flag`.
func TestValidateFileNeverJudgesADraftAgainstItself(t *testing.T) {
	home, _ := ledgerHost(t)
	body := policyEntry("self-probe", "- 2000-02-01: OPEN: a brand-new chore written into the cache.")
	cached := filepath.Join(home, ".cache", "subsystem-store", "beta-notes", "self-probe.md")
	if err := os.WriteFile(cached, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// A symlink is the same INODE under a different path string, so a path comparison alone
	// would miss it.
	link := filepath.Join(t.TempDir(), "alias.md")
	if err := os.Symlink(cached, link); err != nil {
		t.Fatal(err)
	}
	for name, argv := range map[string][]string{
		"--file is the cached copy":            {"validate", "--file", cached, "--json"},
		"--base is the --file":                 {"validate", "--file", cached, "--base", cached, "--json"},
		"--base is the --file, through a link": {"validate", "--file", cached, "--base", link, "--json"},
	} {
		code, stdout, stderr := runCLI(t, argv...)
		if code != ExitCorrupt {
			t.Errorf("%s: exit %d, want %d\n%s\n%s", name, code, ExitCorrupt, stdout, stderr)
		}
		if !strings.Contains(stdout, `"source": "none"`) || !strings.Contains(stderr, "compared with itself") {
			t.Errorf("%s: the base was not discarded as the draft itself\n%s\n%s", name, stdout, stderr)
		}
	}
	// Control: a DIFFERENT base that already holds the marker accepts the same draft.
	other := draft(t, "base-copy", "self-probe.md", body)
	if code, _, stderr := runCLI(t, "validate", "--file", cached, "--base", other); code != ExitOK {
		t.Fatalf("a distinct base holding the marker: exit %d\n%s", code, stderr)
	}
}

// TestPutIfMatchWithNoCachedCopyLeavesTheFreezeToThePod — G3. RED at 5477a18: the put was refused
// at 6 with "this write ADDS … open 0 → 1" although it only keeps (and rewords) an existing
// `OPEN:`; nothing was sent.
func TestPutIfMatchWithNoCachedCopyLeavesTheFreezeToThePod(t *testing.T) {
	writes := writeHost(t, "gearbox", nil)
	f := filepath.Join(t.TempDir(), "gearbox.md")
	if err := os.WriteFile(f, []byte(policyEntry("gearbox",
		"- 2000-01-03: OPEN: the drain hook races the reaper, reworded.")), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t, "put", "--scope", "beta-notes", "--ref", "gearbox", "--file", f,
		"--if-match", "0123456789abcdef")
	if code != ExitOK || writes.Load() != 1 {
		t.Fatalf("exit %d writes %d, want 0 and 1 (sent, for the pod to judge)\n%s", code, writes.Load(), stderr)
	}
	want := "cairn: put: the OPEN:/RESOLVED freeze was not checked here (no cached copy of beta-notes/gearbox " +
		"to compare the draft with); the store checks it against the revision it holds and refuses at 422 " +
		"if this write adds a marker\n"
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks the hand-off line\nwant: %q\ngot:  %q", want, stderr)
	}
	if strings.Contains(stderr, "ADDS") {
		t.Errorf("the put still claims the write adds a marker:\n%s", stderr)
	}
}

// TestRecallJSONCarriesTheCitationsAndTheMissHint — Y3. RED at 5477a18: the document has neither
// key (and the key-set test there pins their absence).
func TestRecallJSONCarriesTheCitationsAndTheMissHint(t *testing.T) {
	home, _ := ledgerHost(t)
	seedCited(t, home)
	_, text, _ := runCLI(t, "recall", "--scope", "beta-notes", "--ref", "gearbox", "--no-sync")
	tokenOf := func(session string) string {
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, session) && !strings.Contains(line, "cairn log read") {
				return cbToken.FindString(line)
			}
		}
		return ""
	}
	code, stdout, stderr := runCLI(t, "recall", "--scope", "beta-notes", "--ref", "gearbox", "--no-sync", "--json")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	var doc struct {
		Citations []struct {
			Session, Command string
			Bullets          []string
		} `json:"citations"`
		MissHint *string `json:"miss_hint"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Citations) != 2 {
		t.Fatalf("citations = %+v, want 2\n%s", doc.Citations, stdout)
	}
	for i, session := range []string{"ses-k4m9", "ses-p2r7"} {
		c := doc.Citations[i]
		tok := tokenOf(session)
		if c.Session != session || c.Command != "cairn log read "+session+" --from 1" ||
			len(c.Bullets) != 1 || tok == "" || c.Bullets[0] != tok {
			t.Errorf("citation %d = %+v, want session %s, its log-read command, bullets [%s]", i, c, session, tok)
		}
	}
	if doc.MissHint == nil || *doc.MissHint != "" {
		t.Errorf("a hit's miss_hint must be present and empty, got %v", doc.MissHint)
	}
	_, stdout, _ = runCLI(t, "recall", "--scope", "beta-notes", "--ref", "no-such-gadget", "--no-sync", "--json")
	doc.Citations, doc.MissHint = nil, nil
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.MissHint == nil || *doc.MissHint != "cairn log search 'no-such-gadget' --all-repos" {
		t.Errorf("miss_hint = %v, want the L2 search command", doc.MissHint)
	}
	if doc.Citations == nil || len(doc.Citations) != 0 {
		t.Errorf("a miss's citations must be an empty array, got %#v", doc.Citations)
	}
}

// TestTheMissHintIsACommandThatParses — G4's seam: the printed hint, split by a REAL shell, is a
// `log search` this client's parser accepts, carrying the query verbatim and `--all-repos` (so it
// does not depend on the cwd being the scope's repo). RED at 5477a18: no `--all-repos`.
func TestTheMissHintIsACommandThatParses(t *testing.T) {
	for _, query := range []string{"zygomorphic quokka", "it's absent", "$HOME `x` \"y\""} {
		line := l0MissLine("search-no-match", query)
		command := strings.TrimPrefix(line, "no L0 entry matches; try L2: ")
		rest, ok := strings.CutPrefix(command, "cairn ")
		if !ok {
			t.Fatalf("the hint is not a cairn command: %q", line)
		}
		out, err := exec.Command("sh", "-c", "set -- "+rest+`; printf '%s\0' "$@"`).Output()
		if err != nil {
			t.Fatalf("sh could not split %q: %v", rest, err)
		}
		argv := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		verb, opts, perr := Parse(argv)
		if perr != nil {
			t.Fatalf("%q does not parse: %v", command, perr)
		}
		if verb.Name != "log" || opts.Action != "search" || opts.Query != query || !opts.AllRepos {
			t.Errorf("%q parsed as verb %s action %q query %q all-repos %v", command, verb.Name,
				opts.Action, opts.Query, opts.AllRepos)
		}
	}
}
