package client

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// `cairn log list|search` cover the CURRENT REPO's sessions by default (operator decision): one
// instance holds every repo's transcripts, and whatever a search prints lands in the caller's own
// captured transcript. "The repo" is every worktree of it — worktrees are SIBLING directories here
// (`<ws>/repo`, `<ws>/repo-wt`), which no path prefix of the base clone names — and NOT a sibling that
// merely shares the name's start (`<ws>/repo-other`, its own repo). Everything is SYNTHETIC.

// repoWorld is a workspace of real git repos: `repo` with a linked worktree `repo-wt` beside it and a
// second one NESTED inside it (`repo/.wt/nested`, the shape agent tools create), an unrelated repo
// `repo-other` beside both, and `plain`, a directory in no repo.
type repoWorld struct{ ws, repo, wt, nested, other, plain string }

func newRepoWorld(t *testing.T) repoWorld {
	t.Helper()
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// git must not find a repository ABOVE the workspace (a TMPDIR inside a checkout would make
	// `plain` a repo's subdirectory, and the refusal test vacuous).
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(ws))
	w := repoWorld{ws: ws, repo: filepath.Join(ws, "repo"), wt: filepath.Join(ws, "repo-wt"),
		nested: filepath.Join(ws, "repo", ".wt", "nested"), other: filepath.Join(ws, "repo-other"), plain: filepath.Join(ws, "plain")}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid",
			"-c", "init.defaultBranch=main"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", w.repo)
	git("-C", w.repo, "commit", "-q", "--allow-empty", "-m", "fixture")
	git("-C", w.repo, "worktree", "add", "-q", w.wt)
	git("-C", w.repo, "worktree", "add", "-q", "--detach", w.nested)
	git("init", "-q", w.other)
	for _, d := range []string{filepath.Join(w.repo, "sub"), w.plain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// lastQuery is the query of the stub's latest request.
func (s *transcriptStub) lastQuery(t *testing.T) url.Values {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.requests[len(s.requests)-1]
	last = strings.TrimPrefix(last, "POST ") // the stub records a POST as `POST <path>?<form>`
	u, err := url.Parse(last)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// TestLogDefaultsToTheCurrentReposWorktrees — with no scope flag, from a WORKTREE of the repo (as the
// working directory, and as --repo), search and list print the sessions under the base clone (a
// subdirectory included) and under the sibling worktree, and NOT the sibling repo whose name starts
// the same nor an unrelated directory; the request names both worktrees as `cwd_under`, and stderr
// says what was covered. RED on main: every directory's session was printed and nothing was said.
func TestLogDefaultsToTheCurrentReposWorktrees(t *testing.T) {
	stub, _ := transcriptHost(t)
	w := newRepoWorld(t)
	logStubRepoCwds = []string{filepath.Join(w.repo, "sub"), w.wt, w.other, "/work/elsewhere", w.nested}
	t.Cleanup(func() { logStubRepoCwds = nil })
	// Three worktrees; the nested one is inside `repo`, so only two directories are sent.
	wantErr := "cairn: sessions=repo:" + w.repo + " worktrees=3\n"
	wantSearch := "" +
		"s-cli-01 #1  2000-01-02T03:04:05Z  user/text  cwd=" + w.repo + "/sub\n" +
		"    zircon at " + w.repo + "/sub\n" +
		"s-cli-01 #2  2000-01-02T03:04:05Z  user/text  cwd=" + w.wt + "\n" +
		"    zircon at " + w.wt + "\n" +
		"s-cli-01 #5  2000-01-02T03:04:05Z  user/text  cwd=" + w.nested + "\n" +
		"    zircon at " + w.nested + "\n"
	wantList := "" +
		"s-cli-01  2000-01-02T03:04:05Z  2000-01-02T03:04:05Z  " + w.repo + "/sub  prompt 1\n" +
		"s-cli-01  2000-01-02T03:04:05Z  2000-01-02T03:04:05Z  " + w.wt + "  prompt 2\n" +
		"s-cli-01  2000-01-02T03:04:05Z  2000-01-02T03:04:05Z  " + w.nested + "  prompt 5\n"
	t.Chdir(w.wt)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"log", "search", "zircon"}, wantSearch},
		{[]string{"log", "list"}, wantList},
		{[]string{"log", "search", "zircon", "--repo", filepath.Join(w.repo, "sub")}, wantSearch},
	} {
		code, out, stderr := runCLI(t, tc.argv...)
		if code != ExitOK || out != tc.want || stderr != wantErr {
			t.Errorf("%v: exit %d\nstdout %q\nwant   %q\nstderr %q\nwant   %q", tc.argv, code, out, tc.want, stderr, wantErr)
		}
		if q := stub.lastQuery(t); !slices.Equal(q["cwd_under"], []string{w.repo, w.wt}) || q.Has("cwd") {
			t.Errorf("%v sent %v, want cwd_under=[%s %s] and no cwd", tc.argv, q, w.repo, w.wt)
		}
		// As a POST form: hundreds of worktrees do not fit a proxied request line.
		if last := stub.requests[len(stub.requests)-1]; !strings.HasPrefix(last, "POST /client/v1/log/") {
			t.Errorf("%v was sent as %.60q, want a POST", tc.argv, last)
		}
	}
	// --repo names the repo the default covers: from inside the worktree, the OTHER repo's sessions.
	code, out, stderr := runCLI(t, "log", "search", "zircon", "--repo", w.other)
	if want := "s-cli-01 #3  2000-01-02T03:04:05Z  user/text  cwd=" + w.other + "\n    zircon at " + w.other + "\n"; code != ExitOK ||
		out != want || stderr != "cairn: sessions=repo:"+w.other+" worktrees=1\n" {
		t.Errorf("--repo %s: exit %d\nstdout %q\nwant   %q\nstderr %q", w.other, code, out, want, stderr)
	}
}

// TestLogScopeFlags — --all-repos covers every session and sends no filter; --cwd replaces the default
// with its prefix; the two together are a usage error (2) with no request made; and outside any git
// repo, with neither, the verb REFUSES (2) naming both rather than searching everything. `read` names
// its session and needs no repo. RED on main: --all-repos was an unknown flag, and outside a repo
// every session was searched.
func TestLogScopeFlags(t *testing.T) {
	stub, _ := transcriptHost(t)
	w := newRepoWorld(t)
	logStubRepoCwds = []string{w.repo, w.other}
	t.Cleanup(func() { logStubRepoCwds = nil })
	t.Chdir(w.repo)

	code, out, stderr := runCLI(t, "log", "search", "zircon", "--all-repos")
	if code != ExitOK || strings.Count(out, "s-cli-01 #") != 2 || stderr != "cairn: sessions=all-repos\n" {
		t.Errorf("--all-repos: exit %d\nstdout %q\nstderr %q", code, out, stderr)
	}
	if q := stub.lastQuery(t); q.Has("cwd_under") || q.Has("cwd") {
		t.Errorf("--all-repos sent %v, want no filter", q)
	}
	code, out, stderr = runCLI(t, "log", "list", "--cwd", w.other)
	if code != ExitOK || stderr != "cairn: sessions=cwd:"+w.other+"\n" || out != "s-cli-01  2000-01-02T03:04:05Z  2000-01-02T03:04:05Z  "+w.other+"  prompt 2\n" {
		t.Errorf("--cwd: exit %d\nstdout %q\nstderr %q", code, out, stderr)
	}
	if q := stub.lastQuery(t); q.Has("cwd_under") || q.Get("cwd") != w.other {
		t.Errorf("--cwd sent %v, want cwd=%s and no cwd_under", q, w.other)
	}

	for name, tc := range map[string]struct {
		dir  string
		argv []string
		want []string
	}{
		"--all-repos with --cwd":      {w.repo, []string{"log", "search", "zircon", "--all-repos", "--cwd", "/w"}, []string{"--all-repos and --cwd"}},
		"list --all-repos with --cwd": {w.repo, []string{"log", "list", "--cwd", "/w", "--all-repos"}, []string{"--all-repos and --cwd"}},
		"search outside a repo":       {w.plain, []string{"log", "search", "zircon"}, []string{"not in one", "--cwd PREFIX", "--all-repos"}},
		"list outside a repo":         {w.plain, []string{"log", "list"}, []string{"not in one", "--cwd PREFIX", "--all-repos"}},
		"--repo naming no repo":       {w.repo, []string{"log", "list", "--repo", w.plain}, []string{"not in one", "--all-repos"}},
		"--all-repos on read":         {w.repo, []string{"log", "read", "s-cli-01", "--from", "1", "--all-repos"}, []string{"does not take --all-repos"}},
		"--all-repos takes no value":  {w.repo, []string{"log", "list", "--all-repos=yes"}, []string{"takes no value"}},
	} {
		t.Chdir(tc.dir)
		before := stub.count()
		code, out, stderr := runCLI(t, tc.argv...)
		named := true
		for _, s := range tc.want {
			named = named && strings.Contains(stderr, s)
		}
		if code != ExitUsage || out != "" || !named || stub.count() != before {
			t.Errorf("%s: exit %d (want 2), stdout %q, reached=%v\nstderr %q (want it to name %q)", name, code, out,
				stub.count() != before, stderr, tc.want)
		}
	}
	// The control for the refusal: the same command, in the same directory, with --all-repos is served.
	t.Chdir(w.plain)
	if code, _, _ := runCLI(t, "log", "search", "zircon", "--all-repos"); code != ExitOK {
		t.Errorf("CONTROL: --all-repos outside a repo exits %d, want 0", code)
	}
	if code, _, _ := runCLI(t, "log", "read", "s-cli-01", "--from", "1"); code != ExitOK {
		t.Errorf("read outside a repo exits %d, want 0 (it names its session)", code)
	}
}

// TestALogAnswerOutsideTheRepoScopeIsNeverPrinted — a listener older than `cwd_under` either refuses
// the POST (405) or ignores the parameter and answers EVERY repo's sessions with no echo: either way
// the verb prints nothing and exits 3 (nothing was read), naming the way out. One that echoes the
// filter yet names a session outside it is 5. RED on main: the other repo's hit was printed at exit 0.
func TestALogAnswerOutsideTheRepoScopeIsNeverPrinted(t *testing.T) {
	w := newRepoWorld(t)
	var answer string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if answer == "405" {
			http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	newMemoHost(t).configure(t, "", uiLines(srv.URL)...)
	t.Chdir(w.repo)
	echo := `["` + w.repo + `","` + w.wt + `"]` // what the verb sends from w.repo: both worktrees
	hit := `{"session":"s-x","stream":"main","seq":1,"at":"","class":"human-text","role":"user","kind":"text","cwd":"` +
		w.other + `","snippet":"another repo's words","text_bytes":5}`
	for name, tc := range map[string]struct {
		argv   []string
		answer string
		code   int
		why    string
	}{
		"search, the POST refused": {[]string{"log", "search", "words"}, "405", ExitUnreachableNoCache, "does not take the repo filter"},
		"search, no echo":          {[]string{"log", "search", "words"}, `{"hits":[` + hit + `],"more":false}`, ExitUnreachableNoCache, "did not apply the repo filter"},
		"list, no echo": {[]string{"log", "list"}, `{"sessions":[{"session":"s-x","cwd":"` + w.other + `"}],"more":false}`,
			ExitUnreachableNoCache, "did not apply the repo filter"},
		"search, echoed but outside": {[]string{"log", "search", "words"}, `{"hits":[` + hit + `],"more":false,"cwd_under":` +
			echo + `}`, ExitCorrupt, "hit outside the repo filter"},
		"list, echoed but outside": {[]string{"log", "list"}, `{"sessions":[{"session":"s-x","cwd":"` + w.other +
			`"}],"more":false,"cwd_under":` + echo + `}`, ExitCorrupt, "session outside the repo filter"},
	} {
		answer = tc.answer
		code, out, stderr := runCLI(t, tc.argv...)
		if code != tc.code || out != "" || !strings.Contains(stderr, tc.why) || strings.Contains(stderr, "another repo's words") {
			t.Errorf("%s: exit %d (want %d)\nstdout %q\nstderr %q (want it to name %q)", name, code, tc.code, out, stderr, tc.why)
		}
	}
	// The control: the same hit under the repo, echoed, is printed.
	answer = `{"hits":[` + strings.Replace(hit, w.other, w.repo+"/sub", 1) + `],"more":false,"cwd_under":` + echo + `}`
	if code, out, _ := runCLI(t, "log", "search", "words"); code != ExitOK || !strings.Contains(out, "another repo's words") {
		t.Errorf("CONTROL: an in-scope echoed hit: exit %d, stdout %q", code, out)
	}
}

// The parameter this file's assertions spell as "cwd_under" is the wire's.
var _ = transcriptwire.ParamCwdUnder
