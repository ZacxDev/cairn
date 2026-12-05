package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ZacxDev/cairn/internal/transcriptwire"
)

// `cairn log query SQL [--limit N] [--json]` — the L2 SQL route (Phase 2 of
// `claudedocs/plan-cairn-v1-event-log.md`): ONE read-only SELECT over two views of the caller's own
// sessions, run by `cairn-ui` as a dedicated SELECT-only role. A file of its own so the `log` verb's
// other actions (`log.go`) are untouched by it.
//
// 🔴 THE OUTPUT: a table (a header, a rule, one line per row, every cell on one line and cut to
// [logQueryCellChars], `NULL` for null) then `(<n> row(s))` and, when a cap cut the answer, which one.
// With `--json` the listener's answer is printed VERBATIM — `{"schema":1,"columns":[…],"rows":[…]}` — so
// a consumer branches on `schema` rather than on this client's rendering.
//
// Exits are `log`'s: 0 served; 2 usage, and a statement the database refused (the 400 carries its
// SQLSTATE); 12 a statement refused BEFORE it ran because its plan would scan every stored unit (the 400
// `query-too-broad`, whose message is printed verbatim); 3 nothing was read (unreachable, the credential refused, an instance without the route, a
// credential that is not the instance owner's, or the route UNAVAILABLE — its 503); 5 any other answer.

// logQueryCellChars bounds one printed cell of the table.
const logQueryCellChars = 60

// logQueryNotes is what `cairn log --help` says about `query`: the views and their columns (spelled
// once, in `transcriptwire.LogQueryViews`, and read back out of the database by the Postgres tier), and
// what the statement may do.
var logQueryNotes = func() string {
	var b strings.Builder
	b.WriteString("SQL — `log query` runs ONE read-only SELECT (or VALUES/TABLE/WITH … SELECT) over these views, which hold\n" +
		"only YOUR sessions:\n")
	for _, v := range transcriptwire.LogQueryViews {
		fmt.Fprintf(&b, "  %s — %s:\n   ", v.Name, v.About)
		width := 3
		for i, c := range v.Columns {
			cell := " " + c.Name + " " + c.Type
			if i < len(v.Columns)-1 {
				cell += ","
			}
			if width+len(cell) > 100 {
				b.WriteString("\n   ")
				width = 3
			}
			b.WriteString(cell)
			width += len(cell)
		}
		b.WriteString("\n")
	}
	b.WriteString("No other table is readable (the system catalogs every role sees are), nothing can be written, and no setting\n" +
		"can be changed. One statement only (a trailing ; is fine); it is cut at 5 s and at --limit rows (default " + strconv.Itoa(transcriptwire.LogQueryDefaultRows) +
		", at most " + strconv.Itoa(transcriptwire.LogQueryMaxRows) + ") or 1 MiB of rows.\n" +
		"`text` is the indexed copy of a unit (bounded), `text_bytes` its full size; `class` is human-text, agent-prompt,\n" +
		"assistant-text, tool-call or tool-result. SQL is for structure: counts per tool, per day, per session, time ranges.\n" +
		"WORDS: `tsv_en @@ websearch_to_tsquery('english', 'your words')` uses the text index; LIKE/ILIKE/~ on text and\n" +
		"to_tsvector(text) cannot, and read every unit. On a large archive a statement whose plan reads every unit is\n" +
		"REFUSED BEFORE IT RUNS (exit 12, the message names the remedy): bound it by time (WHERE at >= now() - interval\n" +
		"'7 days'), by session (WHERE session = '…'), or use tsv_en @@. Ranked word search with context: `log search`.\n" +
		"It exists only on a single-user instance whose cairn-ui has a query role ($CAIRN_UI_LOG_QUERY_DSN).")
	return b.String()
}()

// logQueryPath is the SQL route's path for `log query SQL`, decided from the command line alone.
func logQueryPath(opts Options) (string, string) {
	if strings.TrimSpace(opts.Query) == "" {
		return "", "SQL is required (cairn log query \"SELECT …\")"
	}
	q := url.Values{transcriptwire.ParamSQL: {opts.Query}}
	if opts.Limit != nil {
		q.Set(transcriptwire.ParamLimit, strconv.Itoa(*opts.Limit))
	}
	return transcriptwire.LogPathPrefix + transcriptwire.RouteLogQuery + "?" + q.Encode(), ""
}

// logQueryAnswer turns the listener's answer into output and an exit code.
func logQueryAnswer(env Env, cfg UIConfig, a memoAnswer, asJSON bool, alias string) int {
	switch {
	case a.err != nil && a.status == 0:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log query: nothing was read — %s unreachable: %v\n", cfg.URL, a.err)
		return ExitUnreachableNoCache
	case a.err != nil:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log query: %s answered HTTP %d and the body could not be read: %v\n", cfg.URL, a.status, a.err)
		return ExitCorrupt
	case a.status == http.StatusOK:
		var body transcriptwire.LogQueryBody
		if err := json.Unmarshal(a.body, &body); err != nil || body.Schema != transcriptwire.LogQuerySchema {
			fmt.Fprintf(env.Stderr, "🔴 cairn: log query: %s answered a body this client cannot read (schema %d, want %d): %v\n",
				cfg.URL, body.Schema, transcriptwire.LogQuerySchema, err)
			return ExitCorrupt
		}
		if asJSON {
			_, _ = env.Stdout.Write(a.body)
		} else {
			var out bytes.Buffer
			renderLogQuery(&out, body)
			_, _ = env.Stdout.Write(out.Bytes())
		}
		env.recordRead(alias, LedgerAllScopes)
		return ExitOK
	case a.notFound():
		fmt.Fprintln(env.Stderr, "cairn: log query: not-found — this credential is not the instance owner's, and the SQL "+
			"route reads only the owner's sessions")
		return ExitUnreachableNoCache
	case a.status == http.StatusNotFound:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log query: nothing was read — %s does not serve the SQL route (it needs cairn-ui "+
			"-transcript-single-user with a database and a query role, $CAIRN_UI_LOG_QUERY_DSN, and a build that has it)\n", cfg.URL)
		return ExitUnreachableNoCache
	case a.status == http.StatusBadRequest:
		var refused struct {
			Error  string `json:"error"`
			Detail string `json:"detail"`
		}
		decoded := json.Unmarshal(a.body, &refused) == nil
		if decoded && refused.Error == transcriptwire.ErrorQueryTooBroad && refused.Detail != "" {
			// The listener's message VERBATIM: it names the remedy, and error text steers a caller better
			// than help text does (the reason the pre-flight exists).
			fmt.Fprintf(env.Stderr, "cairn: log query: refused before it ran — %s\n", refused.Detail)
			return ExitQueryTooBroad
		}
		if decoded && refused.Detail != "" {
			fmt.Fprintf(env.Stderr, "cairn: log query: refused — %s\n", refused.Detail)
		} else {
			fmt.Fprintf(env.Stderr, "cairn: log query: the listener refused the request%s\n", oneLineSuffix(a.body))
		}
		return ExitUsage
	case a.status == http.StatusServiceUnavailable:
		var down struct {
			Error  string `json:"error"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(a.body, &down) == nil && down.Error == "sql-unavailable" {
			fmt.Fprintf(env.Stderr, "🔴 cairn: log query: nothing was read — the SQL route on %s is UNAVAILABLE right now "+
				"(it re-checks by itself; search still works): %s\n", cfg.URL, down.Reason)
			return ExitUnreachableNoCache
		}
	case a.status == http.StatusUnauthorized:
		fmt.Fprintf(env.Stderr, "🔴 cairn: log query: nothing was read — %s refused the credential in %s (HTTP 401; or this "+
			"host is locked out by earlier failures, up to 15 min)\n", cfg.URL, EnvUIToken)
		return ExitUnreachableNoCache
	}
	fmt.Fprintf(env.Stderr, "🔴 cairn: log query: %s answered HTTP %d%s\n", cfg.URL, a.status, oneLineSuffix(a.body))
	return ExitCorrupt
}

// logQueryCell is one value as the table prints it: a JSON string unquoted, null as NULL, anything else
// as its JSON text — on one line, cut to [logQueryCellChars].
func logQueryCell(v transcriptwire.RawJSON) string {
	raw := strings.TrimSpace(string(v))
	if raw == "" || raw == "null" {
		return "NULL"
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		raw = s
	}
	return oneLineOf(raw, logQueryCellChars)
}

// renderLogQuery prints an answer as a table.
func renderLogQuery(out *bytes.Buffer, body transcriptwire.LogQueryBody) {
	width := make([]int, len(body.Columns))
	cells := make([][]string, len(body.Rows))
	for i, c := range body.Columns {
		width[i] = utf8.RuneCountInString(c.Name)
	}
	for r, row := range body.Rows {
		cells[r] = make([]string, len(body.Columns))
		for i := range body.Columns {
			if i < len(row) {
				cells[r][i] = logQueryCell(row[i])
			}
			width[i] = max(width[i], utf8.RuneCountInString(cells[r][i]))
		}
	}
	line := func(vals []string) {
		for i, v := range vals {
			if i == len(vals)-1 {
				out.WriteString(v)
				break
			}
			out.WriteString(v + strings.Repeat(" ", width[i]-utf8.RuneCountInString(v)) + "  ")
		}
		out.WriteString("\n")
	}
	if len(body.Columns) > 0 {
		names := make([]string, len(body.Columns))
		rules := make([]string, len(body.Columns))
		for i, c := range body.Columns {
			names[i], rules[i] = c.Name, strings.Repeat("-", width[i])
		}
		line(names)
		line(rules)
	}
	for _, row := range cells {
		line(row)
	}
	noun := "rows"
	if len(body.Rows) == 1 {
		noun = "row"
	}
	fmt.Fprintf(out, "(%d %s)\n", len(body.Rows), noun)
	if tr := body.Truncated; tr != nil {
		switch tr.By {
		case transcriptwire.TruncatedByRows:
			fmt.Fprintf(out, "(truncated: the statement produced more than the %d-row cap; raise --limit (at most %d) or narrow it)\n", tr.RowCap,
				transcriptwire.LogQueryMaxRows)
		case transcriptwire.TruncatedByBytes:
			fmt.Fprintf(out, "(truncated: the rows reached the answer's %d-byte cap; select fewer or narrower columns, or aggregate)\n", tr.ByteCap)
		default:
			fmt.Fprintf(out, "(truncated: %s)\n", tr.By)
		}
	}
}
