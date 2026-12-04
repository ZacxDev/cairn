package transcript

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ZacxDev/cairn/internal/transcriptwire"
	"github.com/ZacxDev/cairn/internal/write"
)

// 🔴 THE L2 SEARCH ANSWERS — `cairn log list` and `cairn log search` (Phase 1 of
// `claudedocs/plan-cairn-v1-event-log.md`, §3.2–§3.3). `cairn log read` is not here: it is the records
// route ([Store.Answer]), so a window around a hit is exactly the bytes a page serves.
//
// 🔴 AUTHORIZATION IS THE QUERY LAYER'S, IN TWO STAGES, AND THE SECOND IS THE VERDICT.
//
//   - A PREFILTER in the index: only rows of sessions the caller UPLOADED ([Viewer.uploaderKey], the
//     owner arm's own spelling). It is a performance step and a ranking guard (below), never the
//     authority.
//   - The RE-CHECK: every session a hit or a row names is passed through [Store.View] — the one
//     predicate every content surface asks — before anything about it leaves, and a session it
//     refuses contributes NOTHING: no hit, no count, no "more". So a row that outlived its session in
//     the index, or a session a deletion is removing right now, is not served.
//
// ⚠ THE PREFILTER IS NARROWER THAN [Store.View], DELIBERATELY: it is the single-user owner arm alone,
// so a principal who reads somebody else's session through the SCOPE arm can open it (`transcript`,
// `log read`) and cannot search it. That is the safe direction; Phase 4 of the plan adds the scope arm
// with the materialised trailer walk it needs.
//
// 🔴 RANKING READS NO HIDDEN ROW. The index scores a unit from that unit and the query alone (Postgres
// `ts_rank`, never a corpus statistic), and the owner prefilter runs BEFORE the limit — so neither the
// order of a caller's hits nor which of them fit the page depends on rows the caller cannot see.
//
// 🔴 ONE MISS. A `session` the caller cannot open — never stored, refused, deleted — is
// [UnseenBody], byte for byte the read routes' miss; an empty result for a query is an empty list.
//
// 🔴 ENABLED ONLY ON A SINGLE-USER INSTANCE WITH AN INDEX ([Store.LogEnabled]). Elsewhere the client
// listener answers the routes as a path that is no route.

// The answers' bounds.
const (
	// DefaultSearchHits and MaxSearchHits bound a search's hits; DefaultListSessions and
	// MaxListSessions a list's rows.
	DefaultSearchHits   = 20
	MaxSearchHits       = 50
	DefaultListSessions = 50
	MaxListSessions     = 200
	// SnippetBytes bounds one hit's snippet.
	SnippetBytes = 300
	// MaxQueryBytes bounds a search query; MaxCwdBytes a `cwd` prefix.
	MaxQueryBytes = 256
	MaxCwdBytes   = 1024
	// searchPages bounds how many index pages one answer reads when the re-check refuses rows, so
	// the work stays bounded whatever the index holds.
	searchPages = 8
	// searchTimeout bounds one answer's index work.
	searchTimeout = 10 * time.Second
)

// WithIndex is a copy of `s` that answers the search routes from `ix`. Nil stays nil.
func (s *Store) WithIndex(ix Index) *Store {
	if s == nil {
		return nil
	}
	c := *s
	c.index = ix
	return &c
}

// LogEnabled is THE GATE: the search routes exist only on a store with an archive, an index, and the
// SINGLE-USER read policy. `internal/clientapi` asks it before dispatching, and [Store.AnswerLog] asks
// it again.
func (s *Store) LogEnabled() bool {
	return s != nil && s.archive != nil && s.index != nil && s.policy.SingleUser
}

// LogQuery is one list or search request.
type LogQuery struct {
	// Query is the search text (search only), read by Postgres's `websearch_to_tsquery` — never
	// spliced into SQL. It is what was SEARCHED: a grep-style query arrives here translated.
	Query string
	// TranslatedFrom is the query as the caller wrote it when [TranslateGrepQuery] rewrote it, else "".
	TranslatedFrom string
	// Session keeps one session; Cwd keeps RECORDS whose working directory starts with it.
	Session, Cwd string
	// CwdUnder keeps RECORDS whose working directory is, or lies below, one of its directories
	// ([transcriptwire.CwdUnderAny]); empty keeps every directory. Both filters are per record
	// ([IndexUnit.Cwd]): a search's hits by their own record's directory, a list's sessions by whether
	// any of their records is kept.
	CwdUnder []string
	// Since is inclusive and Until EXCLUSIVE; a date-only `until` is the END of that day.
	Since, Until time.Time
	Limit        int
}

// parseWhen reads a `since`/`until` value: a date (`2000-01-02`) or an RFC 3339 time. A date `until`
// is the day's END (exclusive bound at the next midnight UTC), so `--until 2000-01-02` includes that day.
func parseWhen(param, v string, end bool) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if end {
			t = t.AddDate(0, 0, 1)
		}
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, &QueryError{param, "must be a date (YYYY-MM-DD) or an RFC 3339 time"}
}

// ParseLogQuery reads one search-route request — decided from the query alone, before any session
// is asked about.
func ParseLogQuery(route string, q url.Values) (LogQuery, error) {
	var lq LogQuery
	var err error
	if route == transcriptwire.RouteLogSearch {
		lq.Query = strings.TrimSpace(q.Get(transcriptwire.ParamQuery))
		if lq.Query == "" {
			return lq, &QueryError{transcriptwire.ParamQuery, "is required"}
		}
		if len(lq.Query) > MaxQueryBytes {
			return lq, &QueryError{transcriptwire.ParamQuery, fmt.Sprintf("is longer than %d bytes", MaxQueryBytes)}
		}
		as, ok, err := TranslateGrepQuery(lq.Query)
		switch {
		case err != nil:
			return lq, &QueryError{transcriptwire.ParamQuery, err.Error()}
		case ok && as == "":
			return lq, &QueryError{transcriptwire.ParamQuery, "names no word once its regex syntax is removed (" +
				transcriptwire.TranslationHint + ")"}
		case ok && len(as) > MaxQueryBytes:
			return lq, &QueryError{transcriptwire.ParamQuery, fmt.Sprintf("is longer than %d bytes once its regex syntax "+
				"is translated (%s)", MaxQueryBytes, transcriptwire.TranslationHint)}
		case ok:
			lq.Query, lq.TranslatedFrom = as, lq.Query
		}
	}
	lq.Session = q.Get(ParamSession)
	if len(lq.Session) > maxFilterBytes {
		return lq, &QueryError{ParamSession, "is too long"}
	}
	lq.Cwd = q.Get(transcriptwire.ParamCwd)
	if len(lq.Cwd) > MaxCwdBytes {
		return lq, &QueryError{transcriptwire.ParamCwd, fmt.Sprintf("is longer than %d bytes", MaxCwdBytes)}
	}
	if under := q[transcriptwire.ParamCwdUnder]; len(under) > 0 {
		if len(under) > transcriptwire.MaxCwdUnder {
			return lq, &QueryError{transcriptwire.ParamCwdUnder, fmt.Sprintf("is given more than %d times", transcriptwire.MaxCwdUnder)}
		}
		for _, d := range under {
			if !strings.HasPrefix(d, "/") || len(d) > MaxCwdBytes {
				return lq, &QueryError{transcriptwire.ParamCwdUnder, fmt.Sprintf("must be an absolute path of at most %d bytes", MaxCwdBytes)}
			}
		}
		lq.CwdUnder = under
	}
	if lq.Since, err = parseWhen(transcriptwire.ParamSince, q.Get(transcriptwire.ParamSince), false); err != nil {
		return lq, err
	}
	if lq.Until, err = parseWhen(transcriptwire.ParamUntil, q.Get(transcriptwire.ParamUntil), true); err != nil {
		return lq, err
	}
	if !lq.Since.IsZero() && !lq.Until.IsZero() && !lq.Until.After(lq.Since) {
		return lq, &QueryError{transcriptwire.ParamUntil, "is not after since"}
	}
	def, most := DefaultListSessions, MaxListSessions
	if route == transcriptwire.RouteLogSearch {
		def, most = DefaultSearchHits, MaxSearchHits
	}
	lq.Limit = def
	if v := q.Get(transcriptwire.ParamLimit); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > most {
			return lq, &QueryError{transcriptwire.ParamLimit, fmt.Sprintf("must be an integer from 1 to %d", most)}
		}
		lq.Limit = n
	}
	return lq, nil
}

// RoleKind is what a hit line prints for a class: who spoke (`user`, `agent`, `assistant`, `tool`) and
// what it was (`text`, `prompt`, `tool-call`, `tool-result`).
func RoleKind(c Class) (role, kind string) {
	switch c {
	case HumanText:
		return "user", "text"
	case AgentPrompt:
		return "agent", "prompt"
	case AssistantText:
		return "assistant", "text"
	case ToolCall:
		return "assistant", "tool-call"
	case ToolResult:
		return "tool", "tool-result"
	}
	return "", string(c)
}

func wireTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// errUnseen is "a session the request named that the caller cannot open" — answered as [UnseenBody].
var errUnseen = errors.New("transcript: unseen")

// visibility is ONE request's re-check: each root asked of [Store.View] once.
type visibility struct {
	s       *Store
	viewer  Viewer
	verdict map[string]bool
}

func (v *visibility) sees(root string) (bool, error) {
	if ok, asked := v.verdict[root]; asked {
		return ok, nil
	}
	view, err := v.s.View(v.viewer, root)
	if err != nil {
		return false, err
	}
	v.verdict[root] = view != nil
	return view != nil, nil
}

// named is the re-check of a `session` the request NAMED: [errUnseen] for an id that is no session
// id, and for one the caller cannot open.
func (v *visibility) named(session string) error {
	if session == "" {
		return nil
	}
	if !write.SessionComponent.MatchString(session) {
		return errUnseen
	}
	ok, err := v.sees(session)
	if err != nil {
		return err
	}
	if !ok {
		return errUnseen
	}
	return nil
}

// Search is the search route's answer for `viewer`: hits over the sessions it uploaded, each one's
// session re-checked through [Store.View], best first, at most `lq.Limit`.
func (s *Store) Search(ctx context.Context, viewer Viewer, lq LogQuery) (transcriptwire.LogSearchBody, error) {
	out := transcriptwire.LogSearchBody{Hits: []transcriptwire.LogHit{}}
	if !s.LogEnabled() {
		return out, errUnseen
	}
	vis := &visibility{s: s, viewer: viewer, verdict: map[string]bool{}}
	if err := vis.named(lq.Session); err != nil {
		return out, err
	}
	if lq.TranslatedFrom != "" {
		out.Translated = translation(lq)
	}
	page := lq.Limit + 1
	var hits []IndexHit
	for i := 0; i < searchPages && len(hits) <= lq.Limit; i++ {
		res, err := s.index.Search(ctx, IndexSearch{Owner: viewer.uploaderKey(), Query: lq.Query, Session: lq.Session,
			Cwd: lq.Cwd, CwdUnder: lq.CwdUnder, Since: lq.Since, Until: lq.Until, Limit: page, Offset: i * page})
		if err != nil {
			return out, err
		}
		rows := res.Hits
		out.Partial = out.Partial || res.Partial
		if i == 0 && res.Truncated {
			out.Truncated = &transcriptwire.LogTruncation{Matches: res.Matches, MatchesExact: res.MatchesExact,
				Ranked: res.Ranked, OldestAt: wireTime(res.Oldest), NewestAt: wireTime(res.Newest),
				Hint: transcriptwire.TruncationHint}
		}
		for _, r := range rows {
			ok, err := vis.sees(r.Root)
			if err != nil {
				return out, err
			}
			if ok {
				hits = append(hits, r)
			}
		}
		if len(rows) < page {
			break
		}
	}
	if len(hits) > lq.Limit {
		hits, out.More = hits[:lq.Limit], true
	}
	for _, h := range hits {
		role, kind := RoleKind(h.Class)
		snippet, _ := excerpt(h.Snippet, SnippetBytes)
		out.Hits = append(out.Hits, transcriptwire.LogHit{Session: h.Root, Stream: h.Stream, Seq: h.Seq, At: wireTime(h.At),
			Class: string(h.Class), Role: role, Kind: kind, Tool: h.Tool, Cwd: h.Cwd, Snippet: snippet, TextBytes: h.TextBytes})
	}
	return out, nil
}

// ListSessions is the list route's answer for `viewer`: the sessions it uploaded, each re-checked
// through [Store.View], newest first, at most `lq.Limit`.
func (s *Store) ListSessions(ctx context.Context, viewer Viewer, lq LogQuery) (transcriptwire.LogListBody, error) {
	out := transcriptwire.LogListBody{Sessions: []transcriptwire.LogSession{}}
	if !s.LogEnabled() {
		return out, errUnseen
	}
	vis := &visibility{s: s, viewer: viewer, verdict: map[string]bool{}}
	if err := vis.named(lq.Session); err != nil {
		return out, err
	}
	page := lq.Limit + 1
	var rows []IndexSession
	for i := 0; i < searchPages && len(rows) <= lq.Limit; i++ {
		got, err := s.index.Sessions(ctx, IndexList{Owner: viewer.uploaderKey(), Session: lq.Session, Cwd: lq.Cwd,
			CwdUnder: lq.CwdUnder, Since: lq.Since, Until: lq.Until, Limit: page, Offset: i * page})
		if err != nil {
			return out, err
		}
		for _, r := range got {
			ok, err := vis.sees(r.Root)
			if err != nil {
				return out, err
			}
			if ok {
				rows = append(rows, r)
			}
		}
		if len(got) < page {
			break
		}
	}
	if len(rows) > lq.Limit {
		rows, out.More = rows[:lq.Limit], true
	}
	for _, r := range rows {
		prompt, _ := excerpt(r.FirstPrompt, PromptBytes)
		out.Sessions = append(out.Sessions, transcriptwire.LogSession{Session: r.Root, Runtime: r.Runtime, Host: r.Host,
			Cwd: r.Cwd, FirstAt: wireTime(r.FirstAt), LastAt: wireTime(r.LastAt), FirstPrompt: prompt})
	}
	return out, nil
}

// queryRefused is the 400 for a query the index refused. A TRANSLATED query's refusal still carries
// `translated`: the caller must see that what was refused is not what it wrote.
func queryRefused(lq LogQuery, why error) (int, []byte, error) {
	body := map[string]any{"error": "bad-request", "detail": transcriptwire.ParamQuery + ": " + why.Error()}
	if lq.TranslatedFrom != "" {
		body["translated"] = translation(lq)
	}
	return http.StatusBadRequest, append(marshal(body), '\n'), nil
}

// translation is what a translated query's answer carries.
func translation(lq LogQuery) *transcriptwire.LogTranslation {
	return &transcriptwire.LogTranslation{From: lq.TranslatedFrom, SearchedAs: lq.Query, Hint: transcriptwire.TranslationHint}
}

// AnswerLog serves one search route — [transcriptwire.RouteLogList] or [transcriptwire.RouteLogSearch] —
// for `viewer`: the HTTP status and the body, and, for a 500, the error a listener logs.
//
// The order is [Store.Answer]'s: the gate, the route, the parameters (400 naming one, decided from the
// query alone), then the re-check — and every miss after that is [UnseenBody].
func (s *Store) AnswerLog(ctx context.Context, viewer Viewer, route string, q url.Values) (int, []byte, error) {
	if !s.LogEnabled() {
		return http.StatusNotFound, []byte(UnseenBody), nil
	}
	if route != transcriptwire.RouteLogList && route != transcriptwire.RouteLogSearch {
		return http.StatusNotFound, []byte(UnseenBody), nil
	}
	lq, err := ParseLogQuery(route, q)
	if err != nil {
		return badRequest(err)
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	var body any
	if route == transcriptwire.RouteLogSearch {
		body, err = s.Search(ctx, viewer, lq)
	} else {
		body, err = s.ListSessions(ctx, viewer, lq)
	}
	switch {
	case errors.Is(err, errUnseen):
		return http.StatusNotFound, []byte(UnseenBody), nil
	case errors.Is(err, ErrQueryUnsearchable):
		return queryRefused(lq, ErrQueryUnsearchable)
	case errors.Is(err, ErrQueryTooBroad):
		return queryRefused(lq, ErrQueryTooBroad)
	case err != nil:
		return http.StatusInternalServerError, []byte(`{"error":"internal"}` + "\n"), err
	}
	return http.StatusOK, append(marshal(body), '\n'), nil
}
