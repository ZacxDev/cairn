package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/report"
)

// `cairn arcs --json` against the REAL pod, and against stand-ins for answers a real pod cannot be made
// to give on demand. Every id is synthetic.

// TestArcsJSONRoundTripsThroughTheRealPod: the listing prints the pod's document at 0, and a scope this
// credential cannot read is `scope-absent` with `"arcs": []` at 0 — an answer, not a failure. RED at the
// base: `--json` is not a flag of `arcs` (usage, 2).
func TestArcsJSONRoundTripsThroughTheRealPod(t *testing.T) {
	tsrv := arcPod(t, t.TempDir()+"/journal.jsonl")
	home := arcClientHost(t, tsrv.URL)
	registerGadget(t, home)

	code, out, errOut := runCLI(t, "arcs", "--scope", "alpha-notes", "--json")
	var doc report.ArcsList
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s\n%s", err, out, errOut)
	}
	if code != ExitOK || doc.Schema != 1 || doc.Status != "arcs-listed" || doc.Scope != "alpha-notes" ||
		len(doc.Arcs) != 1 || doc.Arcs[0].Slug != "gadget-rollout" || doc.Arcs[0].Home != "alpha-notes" ||
		doc.Arcs[0].RegisteredAt == "" || doc.Arcs[0].Summary != nil || strings.Contains(out, `"instance"`) {
		t.Fatalf("--json: %d\n%s\n--- stderr\n%s", code, out, errOut)
	}
	raw, _ := podBody(t, tsrv.URL, "/api/v1/arcs/alpha-notes?format=json")
	if out != raw {
		t.Fatalf("a single-instance host prints the pod's document unchanged:\n%s\n--- pod\n%s", out, raw)
	}

	code, out, _ = runCLI(t, "arcs", "--scope", "ghost-void", "--json")
	if code != ExitOK || !strings.Contains(out, `"status": "scope-absent"`) || !strings.Contains(out, `"arcs": []`) {
		t.Fatalf("scope-absent is an answer: %d\n%s", code, out)
	}
	if code, _, errOut := runCLI(t, "arcs", "--scope", "alpha-notes", "--json", "--check"); code != ExitUsage ||
		!strings.Contains(errOut, "does not combine with --check") {
		t.Fatalf("--json --check is usage: %d %s", code, errOut)
	}
}

// TestArcsJSONNeverReadsCouldNotLookAsAnEmptyList: an unreachable pod is 3, a non-200 is 3, and a 200
// that is not the JSON listing — the TEXT a pod predating `?format=json` answers — is 5. Nothing is
// printed to stdout in any of them, so no consumer can parse an empty list out of a failure.
func TestArcsJSONNeverReadsCouldNotLookAsAnEmptyList(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		headers map[string]string
		want    int
	}{
		{"a pod that predates format=json (text listing)", 200, "cairn-arcs: status=no-arc-registered scope=alpha-notes\n",
			map[string]string{"X-Store-Status": "no-arc-registered"}, ExitCorrupt},
		{"arcs-listed with no arc", 200, `{"schema":1,"status":"arcs-listed","scope":"alpha-notes","damaged":false,"arcs":[]}`,
			map[string]string{"X-Store-Status": "arcs-listed"}, ExitCorrupt},
		{"journal unreadable (503)", 503, "store-unreachable\n", map[string]string{"X-Store-Status": "store-unreachable"}, ExitUnreachableNoCache},
		{"CONTROL: an empty listing", 200, `{"schema":1,"status":"no-arc-registered","scope":"alpha-notes","damaged":false,"arcs":[]}`,
			map[string]string{"X-Store-Status": "no-arc-registered"}, ExitOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				if r.URL.Query().Get("format") != "json" {
					t.Errorf("the client did not ask for format=json: %s", r.URL)
				}
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			arcClientHost(t, srv.URL)
			code, out, errOut := runCLI(t, "arcs", "--scope", "alpha-notes", "--json")
			if hits != 1 || code != tc.want {
				t.Fatalf("hits=%d exit %d, want %d\n%s\n--- stderr\n%s", hits, code, tc.want, out, errOut)
			}
			if tc.want != ExitOK && out != "" {
				t.Fatalf("a failure printed to stdout:\n%s", out)
			}
		})
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	arcClientHost(t, url)
	if code, out, _ := runCLI(t, "arcs", "--scope", "alpha-notes", "--json"); code != ExitUnreachableNoCache || out != "" {
		t.Fatalf("an unreachable pod is 3 with nothing on stdout, got %d %q", code, out)
	}
}

// TestArcsJSONRefusesAnotherScopesListing: a well-formed 200 listing a DIFFERENT scope is 5 with
// nothing on stdout. The POSITIVE CONTROL is the real pod asked with a spelling that only FOLDS to the
// scope (`Alpha_Notes`): it echoes `alpha-notes`, and that real answer must be accepted — the case a
// raw string compare would refuse. RED without the scope check (the mismatch prints at 0), and RED for
// the control with a raw compare (5).
func TestArcsJSONRefusesAnotherScopesListing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Store-Status", "no-arc-registered")
		_, _ = w.Write([]byte(`{"schema":1,"status":"no-arc-registered","scope":"beta-notes","damaged":false,"arcs":[]}`))
	}))
	t.Cleanup(srv.Close)
	arcClientHost(t, srv.URL)
	if code, out, errOut := runCLI(t, "arcs", "--scope", "alpha-notes", "--json"); code != ExitCorrupt || out != "" {
		t.Fatalf("another scope's listing: exit %d\n%s\n--- stderr\n%s", code, out, errOut)
	}

	tsrv := arcPod(t, t.TempDir()+"/journal.jsonl")
	home := arcClientHost(t, tsrv.URL)
	registerGadget(t, home)
	code, out, errOut := runCLI(t, "arcs", "--scope", "Alpha_Notes", "--json")
	var doc report.ArcsList
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != ExitOK || doc.Scope != "alpha-notes" ||
		doc.Status != "arcs-listed" || len(doc.Arcs) != 1 {
		t.Fatalf("CONTROL: a folding spelling of the scope is the same scope: exit %d err %v\n%s\n--- stderr\n%s", code, err, out, errOut)
	}
}
