// Package transcriptwire is the agent read API's wire contract — its routes, query parameters,
// views and its one miss — spelled ONCE for both ends: `internal/transcript` answers it (on the
// browser surface and on the client listener) and `internal/client`'s `transcript` verb asks it
// (S8 of `claudedocs/plan-cairn-plugins.md`, decision 17).
//
// 🔴 A PACKAGE OF ITS OWN BECAUSE THE CLIENT SHOULD NOT LINK THE ARCHIVE. `internal/transcript` brings
// the transcript archive, the redactor and the scope derivation with it; the client needs none of
// them, only the spellings, and a client-side COPY of the spellings is two definitions that drift
// in the direction nobody tests — a parameter renamed on one side is silently ignored by the other.
// `internal/memowire` is the same split for the memo routes, for the same reason.
//
// It is stdlib-free. The three READ routes' answers are `internal/transcript`'s JSON shapes, which the
// client prints verbatim rather than decoding. The two SEARCH routes' answers are different: the
// client RENDERS them as lines, so their shapes ([LogSearchBody], [LogListBody]) are spelled here,
// once, for both ends.
package transcriptwire

// The three read routes, by the last segment of their path.
const (
	RouteSkeleton = "skeleton"
	RouteRecords  = "records"
	RouteTool     = "tool"
)

// ClientPathPrefix is where the client listener serves the read routes: `ClientPathPrefix + route`.
// The browser surface serves them under `/transcript/` (`internal/ui`'s ledger).
const ClientPathPrefix = "/client/v1/transcript/"

// The query parameters.
const (
	ParamSession  = "session"
	ParamStream   = "stream"
	ParamFromSeq  = "from_seq"
	ParamToSeq    = "to_seq"
	ParamClass    = "class"
	ParamRole     = "role"
	ParamTool     = "tool"
	ParamView     = "view"
	ParamMaxBytes = "max_bytes"
	ParamSeq      = "seq"
	ParamID       = "id"
	ParamRange    = "range"
)

// The two views of a records page. Conversation is the default.
const (
	ViewConversation = "conversation"
	ViewRaw          = "raw"
)

// ErrorNotFound is the `error` value of the read API's ONE miss — the client listener's own
// `not-found`, so an agent reads one miss whichever listener it asked.
const ErrorNotFound = "not-found"

// UnseenBody is that miss's whole body.
const UnseenBody = `{"error":"` + ErrorNotFound + `"}` + "\n"

// ---------------------------------------------------------------- the L2 search routes

// The two L2 SEARCH routes (Phase 1 of `claudedocs/plan-cairn-v1-event-log.md`), by the last segment
// of their path under [LogPathPrefix]. There is no `read` route: `cairn log read` is the records
// route above, so a window around a hit is the same bytes a page serves.
//
// 🔴 THEY EXIST ONLY WHERE `cairn-ui` RUNS `-transcript-single-user` WITH A DATABASE: elsewhere the
// client listener answers them exactly as it answers a path that is no route (`internal/clientapi`).
const (
	RouteLogList   = "list"
	RouteLogSearch = "search"
)

// LogPathPrefix is where the client listener serves the search routes: `LogPathPrefix + route`.
const LogPathPrefix = "/client/v1/log/"

// The search routes' query parameters. `session` is [ParamSession].
const (
	ParamQuery = "q"
	ParamSince = "since"
	ParamUntil = "until"
	ParamCwd   = "cwd"
	ParamLimit = "limit"
	// ParamCwdUnder is REPEATED: it keeps RECORDS whose working directory IS one of its values or
	// lies BELOW one (a path-component boundary, never a string prefix — `/w/repo` does not keep
	// `/w/repo-other`) — a search's hits by the hit record's own cwd, a list's sessions by whether ANY
	// of their records is kept. `cairn log`'s default repo scope sends one per worktree of the repo, as
	// a POST form ([MaxLogFormBytes]): hundreds of worktrees do not fit a proxied request line.
	// [ParamCwd] is per record the same way, as a string prefix.
	ParamCwdUnder = "cwd_under"
)

// MaxCwdUnder bounds how many [ParamCwdUnder] values one request may carry; MaxLogFormBytes bounds a
// POSTed search route's form-encoded body (`list` and `search` take the same parameters either way).
const (
	MaxCwdUnder     = 1024
	MaxLogFormBytes = 1 << 20
)

// CwdUnderAny is THE ONE spelling of the [ParamCwdUnder] match: `cwd` equals a directory of `dirs`
// (a trailing `/` on the directory ignored) or lies below one. An empty directory matches nothing;
// `/` matches every absolute path. `internal/pgstore` states the same rule in SQL, and its Postgres
// tier pins the two against each other's cases.
func CwdUnderAny(cwd string, dirs []string) bool {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		base := d
		for len(base) > 0 && base[len(base)-1] == '/' {
			base = base[:len(base)-1]
		}
		if cwd == d || cwd == base || (len(cwd) > len(base) && cwd[:len(base)] == base && cwd[len(base)] == '/') {
			return true
		}
	}
	return false
}

// LogHit is one search hit: one indexed unit of a session the caller may read.
type LogHit struct {
	Session string `json:"session"`
	Stream  string `json:"stream"`
	Seq     int64  `json:"seq"`
	// At is the unit's record time, RFC 3339 UTC; "" when the record carries none.
	At string `json:"at"`
	// Class is the classifier's class; Role and Kind are what a hit line prints (`user/text`,
	// `assistant/tool-call`, …); Tool names a call's or a result's tool.
	Class string `json:"class"`
	Role  string `json:"role"`
	Kind  string `json:"kind"`
	Tool  string `json:"tool,omitempty"`
	Cwd   string `json:"cwd"`
	// Snippet is a bounded excerpt around the match; TextBytes is the whole unit's size.
	Snippet   string `json:"snippet"`
	TextBytes int    `json:"text_bytes"`
}

// LogSearchBody is the search route's answer: the hits, best first. More is true when further hits
// exist past the limit.
type LogSearchBody struct {
	Hits []LogHit `json:"hits"`
	More bool     `json:"more"`
	// Partial is true when the search's time budget ran out before matches older than the recent
	// window were read: the hits are the best among the most recent matches only.
	Partial bool `json:"partial,omitempty"`
	// Truncated is set when the search matched more units than it ranked (the candidate cap) — a
	// different thing from Partial. Absent when every match was ranked.
	Truncated *LogTruncation `json:"truncated,omitempty"`
	// Translated is set when the query held regex/grep syntax and was searched as its web-search
	// translation instead. Absent when the query was searched as written.
	Translated *LogTranslation `json:"translated,omitempty"`
}

// TranslationHint is what a translated search tells its caller.
const TranslationHint = "regex syntax is not supported; this is full-text search"

// LogTranslation says what a grep-style query was searched as.
type LogTranslation struct {
	// From is the query as written; SearchedAs is what was searched.
	From       string `json:"translated_from"`
	SearchedAs string `json:"searched_as"`
	Hint       string `json:"hint"`
}

// TruncationHint is what a truncated search tells its caller to do.
const TruncationHint = "add terms, or use --since/--until to reach older matches"

// LogTruncation says how much a truncated search left unranked.
type LogTruncation struct {
	// Matches is how many units matched; when MatchesExact is false it is a LOWER BOUND (counted
	// inside the recent window only).
	Matches      int64 `json:"matches"`
	MatchesExact bool  `json:"matches_exact"`
	// Ranked is how many of the most recent matches were ranked; OldestAt and NewestAt bound them.
	Ranked   int64  `json:"ranked"`
	OldestAt string `json:"oldest_at"`
	NewestAt string `json:"newest_at"`
	Hint     string `json:"hint"`
}

// LogSession is one session a list names.
type LogSession struct {
	Session     string `json:"session"`
	Runtime     string `json:"runtime"`
	Host        string `json:"host"`
	Cwd         string `json:"cwd"`
	FirstAt     string `json:"first_at"`
	LastAt      string `json:"last_at"`
	FirstPrompt string `json:"first_prompt"`
}

// LogListBody is the list route's answer: sessions, newest first.
type LogListBody struct {
	Sessions []LogSession `json:"sessions"`
	More     bool         `json:"more"`
}

// ---------------------------------------------------------------- the L2 SQL route

// RouteLogQuery is the L2 SQL route (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`): ONE read-only
// SELECT over two owner-scoped views, `LogPathPrefix + RouteLogQuery`.
//
// 🔴 IT EXISTS ONLY WHERE THE SEARCH ROUTES DO AND, ON TOP OF THAT, WHERE `cairn-ui` WAS GIVEN A DSN FOR
// THE DEDICATED QUERY ROLE. A shared (multi-user) instance never serves it in v1 (operator decision
// Q2); the client listener answers it there exactly as it answers a path that is no route.
const RouteLogQuery = "query"

// ParamSQL is the query route's statement; [ParamLimit] is its row cap.
const ParamSQL = "sql"

// The query route's row cap: the default and the most a caller may ask for.
const (
	LogQueryDefaultRows = 100
	LogQueryMaxRows     = 1000
)

// ErrorQueryTooBroad is the `error` of the query route's 400 for a statement REFUSED BEFORE IT RAN by the
// EXPLAIN pre-flight (`internal/pgstore`'s [LogQueryScanCostLimit] rule): its plan sequentially scans the
// units table past the limit. Every other 400 says `bad-request`; the client tells the two apart by this
// value alone, and exits with a code of its own for it. The body's `detail` is the remedy, verbatim.
const ErrorQueryTooBroad = "query-too-broad"

// LogQuerySchema is the version of [LogQueryBody]. A consumer branches on it; a change to the body's
// shape that an old consumer would misread is a new number.
const LogQuerySchema = 1

// RawJSON is one JSON value carried verbatim — Postgres's own `to_json` rendering of a cell. A type
// of its own so this package stays import-free.
type RawJSON []byte

// MarshalJSON writes the value as it is; an empty value is `null`.
func (r RawJSON) MarshalJSON() ([]byte, error) {
	if len(r) == 0 {
		return []byte("null"), nil
	}
	return r, nil
}

// String is the value's JSON text, so a value prints as itself.
func (r RawJSON) String() string { return string(r) }

// UnmarshalJSON keeps the value's bytes.
func (r *RawJSON) UnmarshalJSON(b []byte) error {
	*r = append((*r)[:0], b...)
	return nil
}

// LogQueryColumn is one column of an answer: its name and its Postgres type name.
type LogQueryColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// LogQueryView is one view the SQL route reads.
type LogQueryView struct {
	Name    string
	About   string
	Columns []LogQueryColumn
}

// LogQueryViews is EVERY relation the SQL route's role may read, with its columns in order and their
// types as `information_schema` spells them — the client's help prints it, and the Postgres tier
// (`TestTheViewColumnsAreWhatTheHelpSays`) reads the same thing back out of the database, so the help
// cannot name a column the view lacks.
var LogQueryViews = []LogQueryView{
	{Name: "log_sessions", About: "one row per stored session of yours", Columns: []LogQueryColumn{
		{"session", "text"}, {"host", "text"}, {"runtime", "text"}, {"cwd", "text"}, {"first_prompt", "text"},
		{"first_at", "timestamp with time zone"}, {"last_at", "timestamp with time zone"}}},
	{Name: "log_units", About: "one row per indexed unit (what was said or done) of those sessions", Columns: []LogQueryColumn{
		{"session", "text"}, {"stream", "text"}, {"seq", "bigint"}, {"unit", "integer"},
		{"at", "timestamp with time zone"}, {"class", "text"}, {"tool_name", "text"}, {"call_id", "text"},
		{"text", "text"}, {"text_bytes", "integer"}, {"tsv_en", "tsvector"}}},
}

// The reasons an answer was cut short.
const (
	TruncatedByRows  = "rows"
	TruncatedByBytes = "bytes"
)

// LogQueryTruncation says an answer holds fewer rows than the statement produced, and which cap cut it.
type LogQueryTruncation struct {
	By       string `json:"by"`
	RowCap   int    `json:"row_cap"`
	ByteCap  int    `json:"byte_cap"`
	Returned int    `json:"returned"`
}

// LogQueryBody is the query route's answer: the columns, then each row's values in column order.
type LogQueryBody struct {
	Schema    int                 `json:"schema"`
	Columns   []LogQueryColumn    `json:"columns"`
	Rows      [][]RawJSON         `json:"rows"`
	Truncated *LogQueryTruncation `json:"truncated,omitempty"`
}
