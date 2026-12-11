package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/report"
)

// `arc-memberships` against the REAL pod (`arcPod`), and against stand-ins for the answers a real pod
// cannot be made to give on demand. Every id is synthetic.

// TestArcMembershipsRoundTripsThroughTheRealPod: a member is `member-of` at 0 and the text is the
// report's own rendering of the pod's JSON; a non-member is `no-membership` at 0; `--json` is the pod's
// document. RED at the base: the verb does not exist (usage, 2).
func TestArcMembershipsRoundTripsThroughTheRealPod(t *testing.T) {
	tsrv := arcPod(t, t.TempDir()+"/journal.jsonl")
	home := arcClientHost(t, tsrv.URL)
	registerGadget(t, home) // alpha-notes/gadget-rollout, member s-0007 (originated)

	code, out, errOut := runCLI(t, "arc-memberships", "--scope", "alpha-notes", "--session", "s-0007")
	raw, _ := podBody(t, tsrv.URL, "/api/v1/memberships?session=s-0007")
	var rep report.MembershipsReport
	if err := json.Unmarshal([]byte(raw), &rep); err != nil {
		t.Fatalf("pod body: %v\n%s", err, raw)
	}
	if code != ExitOK || out != rep.RenderText() || errOut != "" ||
		!strings.HasPrefix(out, "cairn-memberships: status=member-of session=s-0007\n") ||
		!strings.Contains(out, "\n- alpha-notes/gadget-rollout · status open · role originated\n") {
		t.Fatalf("a member: %d\n%s\n--- stderr\n%s", code, out, errOut)
	}

	code, out, _ = runCLI(t, "arc-memberships", "--scope", "alpha-notes", "--session", "s-0999")
	if code != ExitOK || !strings.HasPrefix(out, "cairn-memberships: status=no-membership session=s-0999\n") {
		t.Fatalf("a non-member is answered at 0 with its own status: %d\n%s", code, out)
	}

	code, out, _ = runCLI(t, "arc-memberships", "--scope", "alpha-notes", "--session", "s-0007", "--json")
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("--json is not JSON: %v\n%s", err, out)
	}
	arcs, _ := doc["arcs"].([]any)
	if code != ExitOK || doc["status"] != "member-of" || doc["schema"] != float64(1) || doc["session"] != "s-0007" ||
		len(arcs) != 1 || arcs[0].(map[string]any)["slug"] != "gadget-rollout" {
		t.Fatalf("--json: %d\n%s", code, out)
	}
	if _, labelled := doc["instance"]; labelled {
		t.Fatalf("a single-instance host names no instance:\n%s", out)
	}
}

// TestArcMembershipsTellsNoneFromCouldNotLook is the exit contract: "none" (0, `no-membership`) and
// every "nothing was read" (3) never share a code, and a 200 that is not a memberships answer is 5.
// Each stand-in is checked to be REACHED — a test whose server was never asked proves nothing.
func TestArcMembershipsTellsNoneFromCouldNotLook(t *testing.T) {
	stand := func(t *testing.T, status int, body string, headers map[string]string) (*httptest.Server, *int) {
		hits := new(int)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*hits++
			for k, v := range headers {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return srv, hits
	}
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		headers map[string]string
		want    int
	}{
		{"none", 200, `{"schema":1,"status":"no-membership","session":"s-1","damaged":false,"arcs":[]}`,
			map[string]string{"X-Store-Status": "no-membership"}, ExitOK},
		{"a pod without the route (no-route 404)", 404, "no such endpoint\n", map[string]string{"X-Store-Status": "no-route"}, ExitUnreachableNoCache},
		{"journal unreadable (503)", 503, "store-unreachable\n", map[string]string{"X-Store-Status": "store-unreachable"}, ExitUnreachableNoCache},
		{"refused credential (401)", 401, "unauthorized\n", nil, ExitUnreachableNoCache},
		{"the pod refused the request (400)", 400, "bad request: session\n", map[string]string{"X-Store-Status": "bad-request"}, ExitUsage},
		{"a 200 that is not JSON", 200, "cairn-arcs: status=arcs-listed\n", map[string]string{"X-Store-Status": "arcs-listed"}, ExitCorrupt},
		{"a 200 whose status disagrees with its header", 200, `{"schema":1,"status":"member-of","session":"s-1","arcs":[]}`,
			map[string]string{"X-Store-Status": "no-membership"}, ExitCorrupt},
		// Each of the next three is otherwise well-formed, so its 5 is the consistency check's alone.
		{"an answer about another session", 200, `{"schema":1,"status":"no-membership","session":"s-2","damaged":false,"arcs":[]}`,
			map[string]string{"X-Store-Status": "no-membership"}, ExitCorrupt},
		{"member-of with no arc", 200, `{"schema":1,"status":"member-of","session":"s-1","damaged":false,"arcs":[]}`,
			map[string]string{"X-Store-Status": "member-of"}, ExitCorrupt},
		{"no-membership with an arc", 200, `{"schema":1,"status":"no-membership","session":"s-1","damaged":false,` +
			`"arcs":[{"home":"alpha-notes","slug":"x","status":"open","role":"wrote","summary":null}]}`,
			map[string]string{"X-Store-Status": "no-membership"}, ExitCorrupt},
		{"CONTROL: member-of with an arc", 200, `{"schema":1,"status":"member-of","session":"s-1","damaged":false,` +
			`"arcs":[{"home":"alpha-notes","slug":"x","status":"open","role":"wrote","summary":null}]}`,
			map[string]string{"X-Store-Status": "member-of"}, ExitOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := stand(t, tc.status, tc.body, tc.headers)
			arcClientHost(t, srv.URL)
			code, out, errOut := runCLI(t, "arc-memberships", "--scope", "alpha-notes", "--session", "s-1")
			if *hits != 1 {
				t.Fatalf("the stand-in was asked %d times", *hits)
			}
			if code != tc.want {
				t.Fatalf("exit %d, want %d\n%s\n--- stderr\n%s", code, tc.want, out, errOut)
			}
			if tc.want != ExitOK && strings.Contains(out, "no-membership") {
				t.Fatalf("a could-not-look answer printed a status:\n%s", out)
			}
		})
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	arcClientHost(t, url)
	if code, _, _ := runCLI(t, "arc-memberships", "--scope", "alpha-notes", "--session", "s-1"); code != ExitUnreachableNoCache {
		t.Fatalf("an unreachable pod is 3, never 0: got %d", code)
	}
}

// TestArcMembershipsRefusesABadIdBeforeTheNetwork: an id the pod would refuse is usage (2) and the pod
// is never asked.
func TestArcMembershipsRefusesABadIdBeforeTheNetwork(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	t.Cleanup(srv.Close)
	arcClientHost(t, srv.URL)
	for _, id := range []string{"bad]id", "-leading", "has space", ""} {
		// `--session=<id>`: a bare `-leading` operand would be read as a flag by the parser.
		code, _, errOut := runCLI(t, "arc-memberships", "--scope", "alpha-notes", "--session="+id)
		if code != ExitUsage || !strings.Contains(errOut, "is not a session id") {
			t.Fatalf("%q: %d %s", id, code, errOut)
		}
	}
	if hits != 0 {
		t.Fatalf("a malformed id reached the pod %d times", hits)
	}
}
