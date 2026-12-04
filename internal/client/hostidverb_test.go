package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/hostid"
)

// The `hostid` verb's contract: one JSON document (`schema: 1`) whose `host` is the identity every
// rendered `host:` line prints, with the label, WHAT DECIDED IT, and the full machine id. Every
// expectation below is a LITERAL; the fixture labels are pairwise distinct per variable, so a
// precedence mutant cannot print the right label from the wrong source.

const hostidFixtureID = "0123456789abcdef0123456789abcdef"

// hostidHost points the machine-id read at a synthetic file holding `id` ("" = no readable file)
// and sets the three label variables (an absent key is set EMPTY, which hostid treats as unset).
func hostidHost(t *testing.T, id string, labels map[string]string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "machine-id")
	if id != "" {
		if err := os.WriteFile(path, []byte(id+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := hostid.MachineIDFiles
	t.Cleanup(func() { hostid.MachineIDFiles = saved })
	hostid.MachineIDFiles = []string{path}
	for _, name := range []string{"CAIRN_HOST", "ASIB_HOST", "ACTIVITY_HOST"} {
		t.Setenv(name, labels[name])
	}
}

func hostidDoc(t *testing.T) map[string]any {
	t.Helper()
	code, stdout, stderr := runCLI(t, "hostid", "--json")
	if code != ExitOK || stderr != "" {
		t.Fatalf("hostid --json: exit %d, stderr %q", code, stderr)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("hostid --json printed no JSON document: %v\n%s", err, stdout)
	}
	return doc
}

func TestHostIDLabelPrecedenceIsCairnThenAsibThenActivityThenHostname(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Skip("this machine has no hostname to fall back to")
	}
	for _, tc := range []struct {
		name               string
		labels             map[string]string
		wantLabel, wantSrc string
	}{
		{"all three set: CAIRN_HOST wins",
			map[string]string{"CAIRN_HOST": "label-one", "ASIB_HOST": "label-two", "ACTIVITY_HOST": "label-three"},
			"label-one", "CAIRN_HOST"},
		{"CAIRN_HOST blank: ASIB_HOST wins",
			map[string]string{"CAIRN_HOST": " \t", "ASIB_HOST": "label-two", "ACTIVITY_HOST": "label-three"},
			"label-two", "ASIB_HOST"},
		{"only ACTIVITY_HOST",
			map[string]string{"ACTIVITY_HOST": "label-three"},
			"label-three", "ACTIVITY_HOST"},
		{"CAIRN_HOST and ACTIVITY_HOST: CAIRN_HOST wins",
			map[string]string{"CAIRN_HOST": "label-one", "ACTIVITY_HOST": "label-three"},
			"label-one", "CAIRN_HOST"},
		{"stripped and sanitised per code point",
			map[string]string{"CAIRN_HOST": "  my host/1 "},
			"my-host-1", "CAIRN_HOST"},
		// The hostname is this machine's, so the expected label is read from the OS — never
		// from the function under test. The SOURCE is the literal.
		{"none set: the hostname",
			map[string]string{},
			regexpSanitise(hostname), "hostname"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostidHost(t, hostidFixtureID, tc.labels)
			doc := hostidDoc(t)
			if doc["label"] != tc.wantLabel || doc["label_source"] != tc.wantSrc {
				t.Errorf("label %q from %q, want %q from %q", doc["label"], doc["label_source"], tc.wantLabel, tc.wantSrc)
			}
			if want := tc.wantLabel + "-0123456789ab"; doc["host"] != want {
				t.Errorf("host %q, want %q", doc["host"], want)
			}
		})
	}
}

// regexpSanitise is the label rule spelled independently: every code point outside
// `[A-Za-z0-9._-]` becomes `-`.
func regexpSanitise(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func TestHostIDDocumentIsPinned(t *testing.T) {
	hostidHost(t, hostidFixtureID, map[string]string{"ASIB_HOST": "box-7"})
	code, stdout, _ := runCLI(t, "hostid", "--json")
	want := `{
  "schema": 1,
  "verb": "hostid",
  "host": "box-7-0123456789ab",
  "label": "box-7",
  "label_source": "ASIB_HOST",
  "label_env": [
    "CAIRN_HOST",
    "ASIB_HOST",
    "ACTIVITY_HOST"
  ],
  "machine_id": "0123456789abcdef0123456789abcdef"
}
`
	if code != ExitOK || stdout != want {
		t.Errorf("exit %d, stdout:\n%s\nwant:\n%s", code, stdout, want)
	}
}

func TestHostIDUnreadableMachineIDIsNullNotAFailure(t *testing.T) {
	hostidHost(t, "", map[string]string{"CAIRN_HOST": "box-8"})
	doc := hostidDoc(t)
	if v, ok := doc["machine_id"]; !ok || v != nil {
		t.Errorf("machine_id = %#v (present %v), want an explicit null", v, ok)
	}
	if doc["host"] != "box-8-machine-id-unreadable" {
		t.Errorf("host %q, want box-8-machine-id-unreadable", doc["host"])
	}
}

func TestHostIDMalformedMachineIDIsUnreadable(t *testing.T) {
	// Upper-case hex is not the documented shape, so it is not an id.
	hostidHost(t, strings.ToUpper(hostidFixtureID), map[string]string{"CAIRN_HOST": "box-9"})
	doc := hostidDoc(t)
	if doc["machine_id"] != nil || doc["host"] != "box-9-machine-id-unreadable" {
		t.Errorf("machine_id %#v host %q, want null and box-9-machine-id-unreadable", doc["machine_id"], doc["host"])
	}
}

func TestHostIDLabelThatCarriesTheIDIsTheHost(t *testing.T) {
	hostidHost(t, hostidFixtureID, map[string]string{"CAIRN_HOST": "unit-" + hostidFixtureID})
	doc := hostidDoc(t)
	if want := "unit-" + hostidFixtureID; doc["host"] != want {
		t.Errorf("host %q, want %q", doc["host"], want)
	}
}

func TestHostIDTextFormPrintsNoFullMachineID(t *testing.T) {
	hostidHost(t, hostidFixtureID, map[string]string{"ACTIVITY_HOST": "box-10"})
	code, stdout, stderr := runCLI(t, "hostid")
	want := "host: box-10-0123456789ab\nlabel: box-10  (from ACTIVITY_HOST)\n"
	if code != ExitOK || stdout != want || stderr != "" {
		t.Errorf("exit %d stdout %q stderr %q, want %q", code, stdout, stderr, want)
	}
	if strings.Contains(stdout, hostidFixtureID) {
		t.Errorf("the text form printed the full machine id")
	}
}

func TestHostIDTakesNoScope(t *testing.T) {
	if code, stdout, _ := runCLI(t, "hostid", "--scope", "alpha-notes"); code != ExitUsage || stdout != "" {
		t.Errorf("hostid --scope: exit %d stdout %q, want %d and nothing", code, stdout, ExitUsage)
	}
}

func TestHostIDIsInTheVerbTable(t *testing.T) {
	i := slices.IndexFunc(Verbs(), func(v Verb) bool { return v.Name == "hostid" })
	if i < 0 {
		t.Fatal("hostid is not a verb")
	}
	if v := Verbs()[i]; v.Ledger != LedgerNone || !slices.Equal(v.Flags, []string{"--json"}) {
		t.Errorf("hostid: ledger %q flags %v, want none and [--json]", v.Ledger, v.Flags)
	}
}
