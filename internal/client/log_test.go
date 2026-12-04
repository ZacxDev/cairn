package client

import (
	"bytes"
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// The `log` verb (Phase 1 of the v1 event-log plan) against the stub client listener, whose search
// routes answer through the REAL `transcript.Store.AnswerLog` — the re-check through `Store.View`
// included — over [logStubIndex]. The output format is a CONTRACT an eval harness parses, so every
// expectation below is a literal. Everything is SYNTHETIC.

var logT0 = time.Date(2000, 1, 2, 3, 4, 5, 0, time.UTC)

// logStubIndex answers fixed rows: three hits and a session row for the stub's stored session, and one
// of each for `s-cli-99`, which is NOT stored — the re-check must drop it.
type logStubIndex struct{}

func (logStubIndex) Cursors(context.Context, string) (map[string]int64, error) { return nil, nil }
func (logStubIndex) Apply(context.Context, transcript.IndexBatch) error        { return nil }
func (logStubIndex) Forget(context.Context, string) error                      { return nil }
func (logStubIndex) Roots(context.Context) ([]string, error)                   { return nil, nil }

func (logStubIndex) Search(_ context.Context, q transcript.IndexSearch) (transcript.IndexPage, error) {
	if q.Query == "too broad" {
		return transcript.IndexPage{}, transcript.ErrQueryTooBroad
	}
	if q.Query == "nothing" || q.Offset > 0 {
		return transcript.IndexPage{}, nil
	}
	trunc := transcript.IndexPage{Truncated: true, Matches: 5000, Ranked: 1000, Oldest: logT0, Newest: logT0.Add(time.Hour)}
	if q.Query == "truncated-hidden" {
		// Every hit names a session the archive does not hold: the re-check leaves none.
		trunc.Hits = []transcript.IndexHit{{Root: "s-cli-99", Stream: "main", Seq: 1, Class: transcript.HumanText}}
		return trunc, nil
	}
	all := []transcript.IndexHit{
		{Root: transcriptStubSession, Stream: "main", Seq: 1, At: logT0, Class: transcript.HumanText, Cwd: "/work/alpha",
			Snippet: "a synthetic **request**\n  with a newline"},
		{Root: "s-cli-99", Stream: "main", Seq: 1, At: logT0, Class: transcript.HumanText, Cwd: "/work/alpha", Snippet: "never stored"},
		{Root: transcriptStubSession, Stream: "main", Seq: 2, At: logT0.Add(time.Second), Class: transcript.ToolCall, Tool: "Bash",
			Cwd: "/work/alpha", Snippet: "Bash ls"},
		{Root: transcriptStubSession, Stream: "subagent:a1", Seq: 3, Class: transcript.AgentPrompt, Snippet: "the parent's prompt"},
	}
	if logStubRepoCwds != nil {
		all = nil
		for i, cwd := range logStubRepoCwds {
			all = append(all, transcript.IndexHit{Root: transcriptStubSession, Stream: "main", Seq: int64(i + 1), At: logT0,
				Class: transcript.HumanText, Cwd: cwd, Snippet: "zircon at " + cwd})
		}
	}
	var out []transcript.IndexHit
	for _, h := range all {
		if (q.Session == "" || h.Root == q.Session) && strings.HasPrefix(h.Cwd, q.Cwd) &&
			(len(q.CwdUnder) == 0 || transcriptwire.CwdUnderAny(h.Cwd, q.CwdUnder)) {
			out = append(out, h)
		}
	}
	if q.Query == "truncated" {
		trunc.Hits, trunc.MatchesExact = out, true
		return trunc, nil
	}
	return transcript.IndexPage{Hits: out, Partial: q.Query == "partial"}, nil
}

func (logStubIndex) Sessions(_ context.Context, q transcript.IndexList) ([]transcript.IndexSession, error) {
	if q.Offset > 0 {
		return nil, nil
	}
	all := []transcript.IndexSession{
		{Root: "s-cli-99", Runtime: "claude", FirstPrompt: "never stored"},
		{Root: transcriptStubSession, Runtime: "claude", Host: "host-a", Cwd: "/work/alpha", FirstAt: logT0, LastAt: logT0.Add(time.Hour),
			FirstPrompt: "please look at the synthetic\nledger " + strings.Repeat("and more ", 20)},
	}
	if logStubRepoCwds != nil {
		all = nil
		// A short prompt per row (`prompt <n>`, n from 1): a list row cuts the prompt at 80 characters,
		// and a temporary directory's path is longer than that.
		for i, cwd := range logStubRepoCwds {
			all = append(all, transcript.IndexSession{Root: transcriptStubSession, Runtime: "claude", Cwd: cwd, FirstAt: logT0,
				LastAt: logT0, FirstPrompt: "prompt " + strconv.Itoa(i+1)})
		}
	}
	var out []transcript.IndexSession
	for _, r := range all {
		if strings.HasPrefix(r.Cwd, q.Cwd) && (len(q.CwdUnder) == 0 || transcriptwire.CwdUnderAny(r.Cwd, q.CwdUnder)) {
			out = append(out, r)
		}
	}
	// The listener's filtered list (per record): ONE row per session, its first passing directory.
	if logStubRepoCwds != nil && (q.Cwd != "" || len(q.CwdUnder) > 0) && len(out) > 1 {
		out = out[:1]
	}
	return out, nil
}

// logStubRepoCwds, when set, replaces the stub's hits and rows with one per directory, all of the
// stored session — so a repo-scope test chooses which working directories the index holds.
var logStubRepoCwds []string

// TestTheLogVerbPrintsTheContractFormat — each action's output, byte for byte: a search hit per block
// (`<session> #<seq>  <ts>  <role>/<kind>[:tool]  cwd=<cwd>`, `  stream=` outside `main`, the snippet
// indented and on one line), `no matches` for an empty search, a list row per session with its prompt
// cut to 80 characters, and `read` as `#<seq>  <record>` — and the session the index names but the
// archive does not hold (`s-cli-99`) appears nowhere. RED before Phase 1: `log` was an unknown
// subcommand (exit 2).
func TestTheLogVerbPrintsTheContractFormat(t *testing.T) {
	stub, _ := transcriptHost(t)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"log", "search", "zircon"}, "" +
			"s-cli-01 #1  2000-01-02T03:04:05Z  user/text  cwd=/work/alpha\n" +
			"    a synthetic **request** with a newline\n" +
			"s-cli-01 #2  2000-01-02T03:04:06Z  assistant/tool-call:Bash  cwd=/work/alpha\n" +
			"    Bash ls\n" +
			"s-cli-01 #3  -  agent/prompt  cwd=-  stream=subagent:a1\n" +
			"    the parent's prompt\n"},
		{[]string{"log", "search", "nothing"}, "no matches\n"},
		// A TRUNCATED answer (the candidate cap applied) says how much was left unranked — exact count
		// here — after its hits; and after "no matches" too, with a lower bound.
		{[]string{"log", "search", "truncated", "--limit", "1"}, "" +
			"s-cli-01 #1  2000-01-02T03:04:05Z  user/text  cwd=/work/alpha\n" +
			"    a synthetic **request** with a newline\n" +
			"(more hits: narrow the query or raise --limit)\n" +
			"(truncated: ranked the 1000 most recent of 5000 matches, 2000-01-02T03:04:05Z .. 2000-01-02T04:04:05Z; " +
			"add terms, or use --since/--until to reach older matches)\n"},
		{[]string{"log", "search", "truncated-hidden"}, "no matches\n" +
			"(truncated: ranked the 1000 most recent of at least 5000 matches, 2000-01-02T03:04:05Z .. 2000-01-02T04:04:05Z; " +
			"add terms, or use --since/--until to reach older matches)\n"},
		// A PARTIAL answer (the all-time step ran out of time) says so after its hits.
		{[]string{"log", "search", "partial"}, "" +
			"s-cli-01 #1  2000-01-02T03:04:05Z  user/text  cwd=/work/alpha\n" +
			"    a synthetic **request** with a newline\n" +
			"s-cli-01 #2  2000-01-02T03:04:06Z  assistant/tool-call:Bash  cwd=/work/alpha\n" +
			"    Bash ls\n" +
			"s-cli-01 #3  -  agent/prompt  cwd=-  stream=subagent:a1\n" +
			"    the parent's prompt\n" +
			"(partial: matches older than the last 7 days were not searched in time; narrow with --since/--until)\n"},
		// A TRANSLATED answer (the query held grep syntax, searched as its translation) says what it
		// searched, after its hits — and after "no matches" too. A plain query (every row above) prints
		// no such line.
		{[]string{"log", "search", `zircon\|ledger`, "--limit", "1"}, "" +
			"s-cli-01 #1  2000-01-02T03:04:05Z  user/text  cwd=/work/alpha\n" +
			"    a synthetic **request** with a newline\n" +
			"(more hits: narrow the query or raise --limit)\n" +
			"(searched as: zircon OR ledger — regex syntax is not supported; this is full-text search)\n"},
		{[]string{"log", "search", `^nothing$`}, "no matches\n" +
			"(searched as: nothing — regex syntax is not supported; this is full-text search)\n"},
		{[]string{"log", "search", "zircon", "--limit", "1"}, "" +
			"s-cli-01 #1  2000-01-02T03:04:05Z  user/text  cwd=/work/alpha\n" +
			"    a synthetic **request** with a newline\n" +
			"(more hits: narrow the query or raise --limit)\n"},
		{[]string{"log", "list"}, "s-cli-01  2000-01-02T03:04:05Z  2000-01-02T04:04:05Z  /work/alpha  " +
			"please look at the synthetic ledger and more and more and more and more and more…\n"},
		{[]string{"log", "read", "s-cli-01", "--from", "2", "--to", "3"}, "#2  " + transcriptStubRecords[1] + "\n#3  " + transcriptStubRecords[2] + "\n"},
		{[]string{"log", "read", "s-cli-01", "--around", "2", "--context", "1"},
			"#1  " + transcriptStubRecords[0] + "\n#2  " + transcriptStubRecords[1] + "\n#3  " + transcriptStubRecords[2] + "\n"},
		{[]string{"log", "read", "s-cli-01", "--from", "9"}, "no records in that range\n"},
	} {
		// The FORMAT is what this test pins, over every session the stub holds: list and search widen
		// with --all-repos (the default repo scope has its own tests), and say so on stderr.
		argv, wantErr := tc.argv, ""
		if tc.argv[1] != "read" {
			argv, wantErr = append(slices.Clone(tc.argv), "--all-repos"), "cairn: sessions=all-repos\n"
		}
		code, out, stderr := runCLI(t, argv...)
		if code != ExitOK || out != tc.want || stderr != wantErr {
			t.Errorf("%v: exit %d\nstdout %q\nwant   %q\nstderr %q", argv, code, out, tc.want, stderr)
		}
	}
	_ = stub
}

// TestTheLogVerbSendsItsFlagsAsTheRoutesParameters — what reaches the listener: the search operand as
// `q`, each filter as its parameter, and `read` as the records route with `view=raw` and the window
// `--around` makes.
func TestTheLogVerbSendsItsFlagsAsTheRoutesParameters(t *testing.T) {
	stub, _ := transcriptHost(t)
	last := func() url.Values {
		t.Helper()
		stub.mu.Lock()
		defer stub.mu.Unlock()
		u, err := url.Parse(stub.requests[len(stub.requests)-1])
		if err != nil {
			t.Fatal(err)
		}
		return u.Query()
	}
	runCLI(t, "log", "search", "zircon ledger", "--since", "2000-01-01", "--until", "2000-01-03", "--cwd", "/work", "--session",
		transcriptStubSession, "--limit", "7")
	if q := last(); q.Get("q") != "zircon ledger" || q.Get("since") != "2000-01-01" || q.Get("until") != "2000-01-03" ||
		q.Get("cwd") != "/work" || q.Get("session") != transcriptStubSession || q.Get("limit") != "7" {
		t.Errorf("the search sent %v", q)
	}
	runCLI(t, "log", "read", transcriptStubSession, "--around", "1", "--stream", "subagent:a1")
	if q := last(); q.Get("view") != "raw" || q.Get("from_seq") != "1" || q.Get("to_seq") != "4" || q.Get("stream") != "subagent:a1" {
		t.Errorf("read --around 1 sent %v, want view=raw from_seq=1 (clamped) to_seq=4 (the default context of 3)", q)
	}
}

// TestTheLogVerbsExitsAreTheReadBucket — `transcript`'s exits, no new code: usage refusals the client
// decides are 2 with NO request made; the listener's 400 is 2; the one miss and an instance that does
// not serve search are 3, each saying which.
func TestTheLogVerbsExitsAreTheReadBucket(t *testing.T) {
	stub, _ := transcriptHost(t)
	for name, tc := range map[string]struct {
		argv     []string
		code     int
		reaches  bool
		inStderr string
	}{
		"no action":                      {[]string{"log"}, ExitUsage, false, ""},
		"an unknown action":              {[]string{"log", "grep", "x"}, ExitUsage, false, "one action"},
		"list with an operand":           {[]string{"log", "list", "x"}, ExitUsage, false, "takes no operand"},
		"search with no query":           {[]string{"log", "search"}, ExitUsage, false, "QUERY is required"},
		"read with no session":           {[]string{"log", "read", "--from", "1"}, ExitUsage, false, "not a session id"},
		"read, a session that is no id":  {[]string{"log", "read", "../x", "--from", "1"}, ExitUsage, false, "not a session id"},
		"read with no window":            {[]string{"log", "read", "s-cli-01"}, ExitUsage, false, "exactly one of --from"},
		"read with both windows":         {[]string{"log", "read", "s-cli-01", "--from", "1", "--around", "2"}, ExitUsage, false, "exactly one of --from"},
		"--context with --from":          {[]string{"log", "read", "s-cli-01", "--from", "1", "--context", "2"}, ExitUsage, false, "--context goes with --around"},
		"--to with --around":             {[]string{"log", "read", "s-cli-01", "--around", "2", "--to", "4"}, ExitUsage, false, "--to goes with --from"},
		"--to before --from":             {[]string{"log", "read", "s-cli-01", "--from", "3", "--to", "2"}, ExitUsage, false, "not before --from"},
		"--context past the cap":         {[]string{"log", "read", "s-cli-01", "--around", "2", "--context", "51"}, ExitUsage, false, "from 0 to 50"},
		"a flag read takes, on list":     {[]string{"log", "list", "--from", "1"}, ExitUsage, false, "does not take --from"},
		"a flag search takes, on read":   {[]string{"log", "read", "s-cli-01", "--from", "1", "--cwd", "/x"}, ExitUsage, false, "does not take --cwd"},
		"three positionals":              {[]string{"log", "search", "a", "b"}, ExitUsage, false, ""},
		"the listener's 400":             {[]string{"log", "search", "zircon", "--limit", "99", "--all-repos"}, ExitUsage, true, "limit"},
		"a session never stored":         {[]string{"log", "search", "zircon", "--session", "s-cli-99", "--all-repos"}, ExitUnreachableNoCache, true, "not-found"},
		"read of a session never stored": {[]string{"log", "read", "s-cli-99", "--from", "1"}, ExitUnreachableNoCache, true, "not-found"},
	} {
		before := stub.count()
		code, out, stderr := runCLI(t, tc.argv...)
		if code != tc.code || !strings.Contains(stderr, tc.inStderr) || out != "" {
			t.Errorf("%s: exit %d (want %d)\nstdout %q\nstderr %q (want it to name %q)", name, code, tc.code, out, stderr, tc.inStderr)
		}
		if reached := stub.count() > before; reached != tc.reaches {
			t.Errorf("%s: reached the listener = %v, want %v", name, reached, tc.reaches)
		}
	}
	stub.mu.Lock()
	stub.logStore = nil
	stub.mu.Unlock()
	code, _, stderr := runCLI(t, "log", "search", "zircon", "--all-repos")
	if code != ExitUnreachableNoCache || !strings.Contains(stderr, "does not serve transcript search") {
		t.Errorf("a listener without search: exit %d, stderr %q", code, stderr)
	}
}

// TestALogReadCutsAnOversizedRecord — a page always carries its first record WHOLE (up to 4 MiB), so
// the verb cuts each record it prints to [logLineBytes] on a character boundary, says so, and names the
// command that prints it whole.
func TestALogReadCutsAnOversizedRecord(t *testing.T) {
	big := `{"text":"` + "x" + strings.Repeat("é", logLineBytes) + `"}`
	body := `{"session":"s-cli-01","stream":"main","view":"raw","records":[{"seq":4,"src":"3","rec":` + big +
		`}],"next_seq":5,"done":false,"seq_to":9}`
	var out bytes.Buffer
	if err := renderLog(&out, "read", []byte(body)); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 || len(lines[0]) > logLineBytes+400 || !strings.Contains(lines[0], "[cut: the record is") ||
		!strings.Contains(lines[0], "--from-seq 4 --to-seq 4 --view raw") || lines[1] != "(more: cairn log read s-cli-01 --from 5)" {
		t.Fatalf("the cut record prints %d line(s), the first %d bytes:\n%.200s…\n%s", len(lines), len(lines[0]), lines[0], lines[len(lines)-1])
	}
	if !strings.HasPrefix(lines[0], "#4  {\"text\":\"x") || strings.ContainsRune(lines[0], '�') || !utf8ValidString(lines[0]) {
		t.Errorf("the cut line is not a clean prefix of the record")
	}
}

func utf8ValidString(s string) bool { return strings.ToValidUTF8(s, "�") == s }

// The listener's spellings this verb renders are its own wire's: a renamed field would print empty.
var _ = transcriptwire.LogHit{}

// TestARefusedTranslatedSearchSaysWhatItSearchedBeforeTheError — when the listener refuses a TRANSLATED
// query (here: too broad), the verb prints the `searched as` line BEFORE the refusal, so the caller sees
// that what was refused is not what it wrote; a refused plain query prints no such line.
func TestARefusedTranslatedSearchSaysWhatItSearchedBeforeTheError(t *testing.T) {
	transcriptHost(t)
	code, out, stderr := runCLI(t, "log", "search", "too broad$", "--all-repos")
	lines := strings.Split(strings.TrimPrefix(stderr, "cairn: sessions=all-repos\n"), "\n")
	if code != ExitUsage || out != "" || len(lines) < 2 ||
		lines[0] != "(searched as: too broad — regex syntax is not supported; this is full-text search)" ||
		!strings.HasPrefix(lines[1], "cairn: log: the listener refused the request") {
		t.Errorf("a refused translated search: exit %d, stdout %q\nstderr %q", code, out, stderr)
	}
	code, _, stderr = runCLI(t, "log", "search", "too broad", "--all-repos")
	if code != ExitUsage || strings.Contains(stderr, "searched as") || !strings.HasPrefix(stderr, "cairn: sessions=all-repos\ncairn: log: the listener refused") {
		t.Errorf("a refused plain search: exit %d, stderr %q", code, stderr)
	}
}
