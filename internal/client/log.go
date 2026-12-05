package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ZacxDev/cairn/internal/store"
	"github.com/ZacxDev/cairn/internal/transcriptwire"
	"github.com/ZacxDev/cairn/internal/write"
)

// THE `log` VERB — L2 search over the stored session transcripts (Phase 1 of
// `claudedocs/plan-cairn-v1-event-log.md`), Go-only and declared (the `log` row of
// `tests/testlib/capability_ledger.LEDGER`, `flake.nix`'s `want-all-verbs.txt`).
//
//	cairn log list   [--since DATE] [--until DATE] [--cwd PREFIX | --all-repos] [--limit N] [--session ID]
//	cairn log search QUERY [--since DATE] [--until DATE] [--cwd PREFIX | --all-repos] [--session ID] [--limit N]
//	cairn log read   SESSION --from SEQ [--to SEQ] [--stream S]
//	cairn log read   SESSION --around SEQ [--context N] [--stream S]
//	cairn log query  SQL [--limit N] [--json]   (Phase 2: `logquery.go`)
//
// 🔴 THE OUTPUT FORMAT IS A CONTRACT: an eval harness parses it. A search hit is one line,
// `<session> #<seq>  <ts>  <role>/<kind>[:tool]  cwd=<cwd>` (plus `  stream=<s>` for a hit outside the
// main stream, whose `#<seq>` counts in that stream), then its snippet indented four spaces; an empty
// search prints `no matches` and exits 0. A list row is `<session>  <first ts>  <last ts>  <cwd>
// <first prompt>`. `read` prints `#<seq>  <record JSON>` per record. Change none of it casually.
//
// 🔴 BOUNDED EVERYWHERE: the listener caps hits (50), rows (200), snippets (300 B), prompts (512 B)
// and a page of records (64 KiB); this verb ALSO cuts every line it prints ([logLineBytes] for a
// record, [logPromptChars] for a list's prompt), because a page always carries its first record whole
// and one record can be megabytes.
//
// 🔴 IT TALKS TO `cairn-ui`'S CLIENT LISTENER with the agent's own credential, `transcript`'s way and
// through its routing (`--scope`/`--repo` pick the instance). `read` IS the `transcript records`
// route (`view=raw`), so a window around a hit is the stored bytes.
//
// 🔴 `list` AND `search` COVER THE CURRENT REPO'S SESSIONS BY DEFAULT (operator decision). One instance
// holds every repo's transcripts, client work included, and whatever a search prints lands in the
// calling session's own transcript — which is captured too. So the default is the sessions whose cwd
// is, or lies below, a worktree of the repo `--repo` (default: the working directory) is in, sent as
// one `cwd_under` per worktree ([RepoWorktrees] says why not a prefix). `--cwd PREFIX` replaces it;
// `--all-repos` removes it; the two together are a usage error. Outside a git repo with neither, the
// verb REFUSES (exit 2) rather than search everything. `read SESSION` names its session and is
// unscoped. Which sessions were covered is the stderr line `cairn: sessions=…` ([logScope]).
// 🔴 THE SCOPE IS PER RECORD (operator decision): a search keeps the hits whose OWN record's cwd is in
// scope, and a list the sessions with ANY record in scope, each row showing an in-scope directory and
// that directory's first prompt. A session launched in repo A that then worked in repo B answers A's
// records to A and B's to B — never B's to A because A was where it started.
// The scoped request is a POST with a form body (hundreds of worktrees overflow a proxied request
// line); a listener older than that answers 405, which is 3. A hit or row outside the scope anyway is
// refused unprinted (5).
//
// Exits — `transcript`'s: 0 served (an empty answer included); 2 usage, and the
// listener's 400; 3 nothing was read — unreachable, unconfigured, the credential refused, the one
// `not-found` (a session this credential cannot read, or none such: ONE answer), an instance that
// does not serve search, or one too old for the repo filter (405); 5 any other answer, a hit or row
// outside the repo filter included; 11 unrouted. ONE code is `query`'s own: 12, a statement the
// listener's EXPLAIN pre-flight refused before running it (`logquery.go`).

// logActions is the closed action set.
var logActions = []string{"list", "search", "read", "query"}

// logOnlyFlags is every flag only `log` takes, kept by name in [Options.LogParams].
var logOnlyFlags = map[string]bool{
	"--since": true, "--until": true, "--cwd": true, "--to": true, "--around": true, "--context": true,
}

// logActionFlags is which flags each action takes; another action's flag is refused at exit 2.
var logActionFlags = map[string][]string{
	"list":   {"--since", "--until", "--cwd", "--all-repos", "--limit", "--session"},
	"search": {"--since", "--until", "--cwd", "--all-repos", "--limit", "--session"},
	"read":   {"--from", "--to", "--around", "--context", "--stream"},
	"query":  {"--limit", "--json"},
}

// logCommonFlags is what every action takes.
var logCommonFlags = []string{"--scope", "--repo", "--timeout"}

// The verb's own output bounds.
const (
	// logLineBytes bounds one printed record of `read`.
	logLineBytes = 16 << 10
	// logPromptChars bounds a list row's first prompt.
	logPromptChars = 80
	// DefaultLogContext and MaxLogContext bound `read --around`'s window on each side.
	DefaultLogContext = 3
	MaxLogContext     = 50
)

func logVerbFlags() []string {
	out := slices.Clone(logCommonFlags)
	for _, a := range logActions {
		for _, f := range logActionFlags[a] {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

var logNotes = logQuerySyntax + "\n" +
	"\n" +
	"SCOPE — per RECORD. By default search shows only hits whose own record ran in THIS repo: its cwd is,\n" +
	"or is below, a worktree of the git repo --repo names (default: the working directory); list shows the\n" +
	"sessions with any record there (with that directory and its first prompt). --cwd PREFIX keeps records\n" +
	"whose cwd starts with PREFIX instead; --all-repos keeps every record (not with --cwd).\n" +
	"Outside a git repo, give one of them. stderr says what was covered:\n" +
	"  cairn: sessions=repo:<main worktree> worktrees=<N> | sessions=cwd:<PREFIX> | sessions=all-repos\n" +
	"\n" +
	"Actions (the first positional):\n" +
	"  list            your stored sessions, newest first: id, first and last time, cwd, first prompt\n" +
	"  search QUERY    full-text search over what was said and done (user and assistant text, tool calls and\n" +
	"                  bounded tool results; never thinking), in the QUERY syntax above. One hit per block,\n" +
	"                  best first — the best among the 1000 MOST RECENT matches, not of all time (narrow with\n" +
	"                  --since/--until to reach older ones):\n" +
	"                    <session> #<seq>  <ts>  <role>/<kind>[:tool]  cwd=<cwd>\n" +
	"                        <snippet>\n" +
	"  read SESSION    the stored records verbatim: --from SEQ [--to SEQ], or --around SEQ [--context N]\n" +
	"                  (default " + strconv.Itoa(DefaultLogContext) + ", at most " + strconv.Itoa(MaxLogContext) + "); --stream for a hit outside `main`\n" +
	"\n" +
	"  query SQL       ONE read-only SELECT over your sessions (below); a table, or the answer's JSON with --json\n" +
	"\n" +
	"DATE is YYYY-MM-DD (an --until date includes that day) or an RFC 3339 time.\n" +
	"It asks cairn-ui's client listener ($CAIRN_UI_URL) with your own credential ($CAIRN_UI_TOKEN). Search\n" +
	"exists only on a single-user instance (cairn-ui -transcript-single-user with a database).\n" +
	"\n" + logQueryNotes

// logQuerySyntax is the first thing `cairn log --help` says after the verb's line, because an agent
// reads it before writing a QUERY: what the syntax IS, and that grep's is not it.
const logQuerySyntax = "QUERY SYNTAX — full-text search, NOT regex or grep: per-word, with English stemming (`deploys`\n" +
	"matches `deploy`). Words (every one must match), \"an exact phrase\", a OR b, -excluded. `\\|` `.*` `^` `$`\n" +
	"`[a-z]` `\\b` `(?i)` are not operators: outside quotes, a query using them is searched as its translation\n" +
	"into words (an exclusion keeps its -) and the answer prints `(searched as: …)`; a quoted phrase is never changed."

// Log is the verb.
func Log(env Env, opts Options) (int, error) {
	action := opts.Action
	if !slices.Contains(logActions, action) {
		fmt.Fprintf(env.Stderr, "cairn: log takes one action, %s — got %s\n", strings.Join(logActions, ", "), store.PyRepr(action))
		return ExitUsage, nil
	}
	allowed := append(slices.Clone(logCommonFlags), logActionFlags[action]...)
	for _, flag := range opts.LogFlagsGiven {
		if !slices.Contains(allowed, flag) {
			fmt.Fprintf(env.Stderr, "cairn: log %s does not take %s (takes: %s)\n", action, flag, strings.Join(allowed, ", "))
			return ExitUsage, nil
		}
	}
	// `--json` is a boolean, so it never reaches LogFlagsGiven: only `query` takes it.
	if opts.JSON && action != "query" {
		fmt.Fprintf(env.Stderr, "cairn: log %s does not take --json (takes: %s)\n", action, strings.Join(allowed, ", "))
		return ExitUsage, nil
	}
	if bad := UnboundedTimeoutReason(opts.Timeout); bad != "" {
		fmt.Fprintln(env.Stderr, "cairn: log: "+bad)
		return ExitUsage, nil
	}
	path, scope, code := logRequestPath(env, action, opts)
	if code != ExitOK {
		return code, nil
	}

	alias, label, cfg, err := transcriptRoute("log", opts)
	if err != nil {
		var usage *usageError
		if errors.As(err, &usage) {
			fmt.Fprintln(env.Stderr, usage.message)
			return ExitUsage, nil
		}
		if isRoutingError(err) {
			return 0, err
		}
		var missing *UIConfigMissing
		if errors.As(err, &missing) {
			fmt.Fprintln(env.Stderr, "🔴 cairn: log: nothing was read — "+missing.Error())
			return ExitUnreachableNoCache, nil
		}
		return 0, err
	}
	if label != "" {
		fmt.Fprintf(env.Stderr, "cairn: instance=%s\n", label)
	}
	if scope.line != "" {
		fmt.Fprintln(env.Stderr, scope.line)
	}
	// The repo scope travels as a POST form: one `cwd_under` per worktree is tens of KiB on a repo
	// with hundreds of worktrees, past what a proxy in front of the listener takes in a request line.
	method, form := http.MethodGet, ""
	if len(scope.under) > 0 {
		path, form, _ = strings.Cut(path, "?")
		method = http.MethodPost
	}
	a := transcriptDo(cfg, method, path, form, transcriptTimeout(opts.Timeout))
	if action == "query" {
		return logQueryAnswer(env, cfg, a, opts.JSON, alias), nil
	}
	switch {
	case a.err != nil && a.status == 0:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log: nothing was read — %s unreachable: %v\n", cfg.URL, a.err)
		return ExitUnreachableNoCache, nil
	case a.err != nil:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log: %s answered HTTP %d and the body could not be read: %v\n", cfg.URL, a.status, a.err)
		return ExitCorrupt, nil
	case a.status == http.StatusOK:
		if code, why := scope.breach(a.body); code != ExitOK {
			fmt.Fprintf(env.Stderr, "🔴 cairn: log: nothing was printed — %s %s\n", cfg.URL, why)
			return code, nil
		}
		var out bytes.Buffer
		if err := renderLog(&out, action, a.body); err != nil {
			fmt.Fprintf(env.Stderr, "🔴 cairn: log: %s answered a body this client cannot read: %v\n", cfg.URL, err)
			return ExitCorrupt, nil
		}
		_, _ = env.Stdout.Write(out.Bytes())
		env.recordRead(alias, LedgerAllScopes)
		return ExitOK, nil
	case a.notFound():
		fmt.Fprintln(env.Stderr, "cairn: log: not-found — no session of that id that this credential can read (one that does "+
			"not exist and one you cannot read are the same answer), or no such stream")
		return ExitUnreachableNoCache, nil
	case a.status == http.StatusNotFound:
		// A 404 that is not the JSON miss is the listener's "no such route": a multi-user instance, one
		// with no database, or a listener older than search.
		fmt.Fprintf(env.Stderr, "🔴 cairn: log: nothing was read — %s does not serve transcript search (it needs cairn-ui "+
			"-transcript-single-user with a database, and a build that has it)\n", cfg.URL)
		return ExitUnreachableNoCache, nil
	case a.status == http.StatusBadRequest:
		// A refused TRANSLATED query says what was searched first: what the index refused is not what
		// was written.
		var refused struct {
			Translated *transcriptwire.LogTranslation `json:"translated"`
		}
		if json.Unmarshal(a.body, &refused) == nil {
			fmt.Fprint(env.Stderr, translationNote(refused.Translated))
		}
		fmt.Fprintf(env.Stderr, "cairn: log: the listener refused the request%s\n", oneLineSuffix(a.body))
		return ExitUsage, nil
	case a.status == http.StatusMethodNotAllowed && method == http.MethodPost:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log: nothing was read — %s does not take the repo filter (a cairn-ui older than "+
			"this client); upgrade it, or pass --cwd PREFIX or --all-repos\n", cfg.URL)
		return ExitUnreachableNoCache, nil
	case a.status == http.StatusUnauthorized:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log: nothing was read — %s refused the credential in %s (HTTP 401; or this "+
			"host is locked out by earlier failures, up to 15 min)\n", cfg.URL, EnvUIToken)
		return ExitUnreachableNoCache, nil
	}
	fmt.Fprintf(env.Stderr, "🔴 cairn: log: %s answered HTTP %d%s\n", cfg.URL, a.status, oneLineSuffix(a.body))
	return ExitCorrupt, nil
}

// logScope is which sessions a `list` or `search` covers: `under` is the repo's worktree directories
// sent as `cwd_under` (the default; empty for `--cwd` and `--all-repos`), `line` what stderr says.
// The zero value is `read`'s: no line, nothing to check.
type logScope struct {
	under []string
	line  string
}

// resolveLogScope decides a list's or search's [logScope] from the command line and the working tree,
// or the usage sentence refusing it.
func resolveLogScope(opts Options) (logScope, string) {
	prefix, hasCwd := opts.LogParams["--cwd"]
	switch {
	case opts.AllRepos && hasCwd:
		return logScope{}, "--all-repos and --cwd are two different scopes; give one (--cwd PREFIX covers one " +
			"directory prefix, --all-repos every repo's sessions)"
	case opts.AllRepos:
		return logScope{line: "cairn: sessions=all-repos"}, ""
	case hasCwd:
		return logScope{line: "cairn: sessions=cwd:" + prefix}, ""
	}
	dirs, err := RepoWorktrees(opts.Repo)
	if err != nil {
		where := opts.Repo
		if abs, aerr := filepath.Abs(where); aerr == nil {
			where = abs
		}
		return logScope{}, fmt.Sprintf("list and search cover the current git repo's records by default, and %s "+
			"is not in one (%v). Pass --cwd PREFIX for the records under one directory, or --all-repos for "+
			"every repo's records", store.PyRepr(where), err)
	}
	// A worktree inside another (`<repo>/.claude/worktrees/x`) is already covered by it: only the
	// outermost directories are sent, which keeps a repo with hundreds of nested worktrees small.
	var under []string
	for _, d := range dirs {
		covered := slices.Contains(under, d)
		for _, o := range dirs {
			covered = covered || (o != d && transcriptwire.CwdUnderAny(d, []string{o}))
		}
		if !covered {
			under = append(under, d)
		}
	}
	if len(under) > transcriptwire.MaxCwdUnder {
		return logScope{}, fmt.Sprintf("the repo has %d worktrees, more than the %d one request can name; pass "+
			"--cwd PREFIX or --all-repos", len(under), transcriptwire.MaxCwdUnder)
	}
	return logScope{under: under, line: fmt.Sprintf("cairn: sessions=repo:%s worktrees=%d", dirs[0], len(dirs))}, ""
}

// breach checks a served list or search answer against the repo scope it asked for, BEFORE anything
// is printed: (ExitOK, "") when it holds or none was asked; 5 when a hit's record, or a list row,
// names a directory outside it. Exact, because the listener filters per record and a list row carries
// one of the session's IN-SCOPE directories. (A listener too old to filter answers the scoped POST
// 405 — see [Log] — so there is no echo to check.)
func (s logScope) breach(body []byte) (int, string) {
	if len(s.under) == 0 {
		return ExitOK, ""
	}
	var b struct {
		Hits []struct {
			Cwd string `json:"cwd"`
		} `json:"hits"`
		Sessions []struct {
			Cwd string `json:"cwd"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return ExitCorrupt, "answered a body this client cannot read: " + err.Error()
	}
	for _, h := range b.Hits {
		if !transcriptwire.CwdUnderAny(h.Cwd, s.under) {
			return ExitCorrupt, "answered a hit outside the repo filter (cwd=" + orDash(h.Cwd) + ")"
		}
	}
	for _, r := range b.Sessions {
		if !transcriptwire.CwdUnderAny(r.Cwd, s.under) {
			return ExitCorrupt, "answered a session outside the repo filter (cwd=" + orDash(r.Cwd) + ")"
		}
	}
	return ExitOK, ""
}

// logRequestPath is the listener path one action asks and, for list and search, the sessions it
// covers — decided from the command line and the working tree — or a usage exit, already explained on
// stderr.
func logRequestPath(env Env, action string, opts Options) (string, logScope, int) {
	path, scope, why := logRequest(action, opts)
	if why != "" {
		fmt.Fprintln(env.Stderr, "cairn: log "+action+": "+why)
		return "", logScope{}, ExitUsage
	}
	return path, scope, ExitOK
}

func logRequest(action string, opts Options) (string, logScope, string) {
	usage := func(format string, a ...any) (string, logScope, string) {
		return "", logScope{}, fmt.Sprintf(format, a...)
	}
	if action == "read" {
		session := opts.Query
		if !write.SessionComponent.MatchString(session) {
			return usage("SESSION %s is not a session id (%s)", store.PyRepr(session), write.SessionComponent.String())
		}
		num := func(raw string, least int) (int64, bool) {
			n, err := strconv.ParseInt(raw, 10, 64)
			return n, err == nil && n >= int64(least)
		}
		var from, to int64
		_, hasAround := opts.LogParams["--around"]
		_, hasTo := opts.LogParams["--to"]
		_, hasContext := opts.LogParams["--context"]
		switch {
		case opts.HasFrom == hasAround:
			return usage("give exactly one of --from SEQ or --around SEQ")
		case opts.HasFrom:
			var ok bool
			if from, ok = num(opts.From, 1); !ok {
				return usage("--from must be a positive integer")
			}
			if hasContext {
				return usage("--context goes with --around, not --from")
			}
			if hasTo {
				if to, ok = num(opts.LogParams["--to"], 1); !ok || to < from {
					return usage("--to must be a positive integer, not before --from")
				}
			}
		default:
			if hasTo {
				return usage("--to goes with --from, not --around")
			}
			around, ok := num(opts.LogParams["--around"], 1)
			if !ok {
				return usage("--around must be a positive integer")
			}
			context := int64(DefaultLogContext)
			if hasContext {
				if context, ok = num(opts.LogParams["--context"], 0); !ok || context > MaxLogContext {
					return usage("--context must be an integer from 0 to %d", MaxLogContext)
				}
			}
			from, to = max(around-context, 1), around+context
		}
		q := url.Values{transcriptwire.ParamSession: {session}, transcriptwire.ParamView: {transcriptwire.ViewRaw},
			transcriptwire.ParamFromSeq: {strconv.FormatInt(from, 10)}}
		if to > 0 {
			q.Set(transcriptwire.ParamToSeq, strconv.FormatInt(to, 10))
		}
		if stream := opts.TranscriptParams[transcriptwire.ParamStream]; len(stream) > 0 {
			q.Set(transcriptwire.ParamStream, stream[0])
		}
		return transcriptwire.ClientPathPrefix + transcriptwire.RouteRecords + "?" + q.Encode(), logScope{}, ""
	}

	if action == "query" {
		// UNSCOPED: `log query` is SQL over every session of the caller (a separate decision).
		path, why := logQueryPath(opts)
		return path, logScope{}, why
	}
	q := url.Values{}
	switch action {
	case "search":
		if strings.TrimSpace(opts.Query) == "" {
			return usage("QUERY is required (cairn log search QUERY)")
		}
		q.Set(transcriptwire.ParamQuery, opts.Query)
	case "list":
		if opts.Query != "" {
			return usage("takes no operand (got %s)", store.PyRepr(opts.Query))
		}
	}
	for flag, param := range map[string]string{"--since": transcriptwire.ParamSince, "--until": transcriptwire.ParamUntil,
		"--cwd": transcriptwire.ParamCwd} {
		if v, ok := opts.LogParams[flag]; ok {
			q.Set(param, v)
		}
	}
	if opts.Session != "" {
		q.Set(transcriptwire.ParamSession, opts.Session)
	}
	if opts.Limit != nil {
		q.Set(transcriptwire.ParamLimit, strconv.Itoa(*opts.Limit))
	}
	scope, why := resolveLogScope(opts)
	if why != "" {
		return usage("%s", why)
	}
	for _, dir := range scope.under {
		q.Add(transcriptwire.ParamCwdUnder, dir)
	}
	return transcriptwire.LogPathPrefix + action + "?" + q.Encode(), scope, ""
}

// oneLineOf is `s` with every run of whitespace one space, cut to `n` characters with `…`.
func oneLineOf(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// renderLog turns one answer into the verb's lines.
func renderLog(out *bytes.Buffer, action string, body []byte) error {
	switch action {
	case "search":
		var b transcriptwire.LogSearchBody
		if err := json.Unmarshal(body, &b); err != nil {
			return err
		}
		if len(b.Hits) == 0 {
			out.WriteString("no matches\n")
			if b.Partial {
				out.WriteString(logPartialNote)
			}
			out.WriteString(truncationNote(b.Truncated))
			out.WriteString(translationNote(b.Translated))
			return nil
		}
		for _, h := range b.Hits {
			what := h.Role + "/" + h.Kind
			if h.Tool != "" {
				what += ":" + h.Tool
			}
			fmt.Fprintf(out, "%s #%d  %s  %s  cwd=%s", h.Session, h.Seq, orDash(h.At), what, orDash(h.Cwd))
			if h.Stream != "" && h.Stream != "main" {
				fmt.Fprintf(out, "  stream=%s", h.Stream)
			}
			fmt.Fprintf(out, "\n    %s\n", oneLineOf(h.Snippet, transcriptSnippetChars))
		}
		if b.More {
			out.WriteString("(more hits: narrow the query or raise --limit)\n")
		}
		if b.Partial {
			out.WriteString(logPartialNote)
		}
		out.WriteString(truncationNote(b.Truncated))
		out.WriteString(translationNote(b.Translated))
	case "list":
		var b transcriptwire.LogListBody
		if err := json.Unmarshal(body, &b); err != nil {
			return err
		}
		if len(b.Sessions) == 0 {
			out.WriteString("no sessions\n")
			return nil
		}
		for _, s := range b.Sessions {
			fmt.Fprintf(out, "%s  %s  %s  %s  %s\n", s.Session, orDash(s.FirstAt), orDash(s.LastAt), orDash(s.Cwd),
				oneLineOf(s.FirstPrompt, logPromptChars))
		}
		if b.More {
			out.WriteString("(more sessions: narrow with --since/--until/--cwd or raise --limit)\n")
		}
	case "read":
		var p struct {
			Session string `json:"session"`
			Stream  string `json:"stream"`
			Records []struct {
				Seq int64           `json:"seq"`
				Rec json.RawMessage `json:"rec"`
			} `json:"records"`
			NextSeq int64 `json:"next_seq"`
			Done    bool  `json:"done"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return err
		}
		for _, r := range p.Records {
			rec := string(r.Rec)
			if len(rec) > logLineBytes {
				cut := logLineBytes
				for cut > 0 && !utf8.RuneStart(rec[cut]) {
					cut--
				}
				rec = fmt.Sprintf("%s… [cut: the record is %d bytes; `cairn transcript records --session %s --stream %s "+
					"--from-seq %d --to-seq %d --view raw` prints it whole]", rec[:cut], len(r.Rec), p.Session, p.Stream, r.Seq, r.Seq)
			}
			fmt.Fprintf(out, "#%d  %s\n", r.Seq, rec)
		}
		if len(p.Records) == 0 {
			out.WriteString("no records in that range\n")
		}
		if !p.Done {
			more := fmt.Sprintf("cairn log read %s --from %d", p.Session, p.NextSeq)
			if p.Stream != "" && p.Stream != "main" {
				more += " --stream " + p.Stream
			}
			fmt.Fprintf(out, "(more: %s)\n", more)
		}
	}
	return nil
}

// logPartialNote is what a PARTIAL search answer adds: older matches were not read in time.
const logPartialNote = "(partial: matches older than the last 7 days were not searched in time; narrow with --since/--until)\n"

// truncationNote is the line a TRUNCATED search adds (the candidate cap applied): how many it ranked
// of how many matches — "at least" when the count is a lower bound — over what span, and what to do.
// "" when the search was not truncated.
func truncationNote(tr *transcriptwire.LogTruncation) string {
	if tr == nil {
		return ""
	}
	of := fmt.Sprintf("%d", tr.Matches)
	if !tr.MatchesExact {
		of = "at least " + of
	}
	return fmt.Sprintf("(truncated: ranked the %d most recent of %s matches, %s .. %s; %s)\n",
		tr.Ranked, of, orDash(tr.OldestAt), orDash(tr.NewestAt), tr.Hint)
}

// translationNote is the line a TRANSLATED search adds (the query held regex/grep syntax): what was
// searched instead, and why. "" when the query was searched as written.
func translationNote(tr *transcriptwire.LogTranslation) string {
	if tr == nil {
		return ""
	}
	return fmt.Sprintf("(searched as: %s — %s)\n", tr.SearchedAs, tr.Hint)
}

// transcriptSnippetChars bounds a hit's printed snippet (the listener already cuts it to 300 bytes).
const transcriptSnippetChars = 300
