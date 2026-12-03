package transcript

import (
	"regexp"
	"strings"
	"unicode"
)

// 🔴 GREP-STYLE QUERIES ARE TRANSLATED, AND THE ANSWER SAYS SO ("translate and tell").
//
// `log search` is Postgres `websearch_to_tsquery`: per-word full-text search with stemming, whose only
// operators are "a phrase", `or` and `-excluded`. Agents nevertheless write grep: `deploy\|fail`,
// `deploy.*fail`, `^error`. Every one of those characters is punctuation to the parser, so the query
// silently became something else — `deploy\|fail` is `'deploy' & 'fail'` (BOTH words, where the agent
// asked for EITHER) — and the answer was an empty list that reads as "nothing happened". Measured over
// an evaluation's searches: those containing `\|` or `.*` returned no matches far more often than
// plain-word ones.
//
// So [TranslateGrepQuery] rewrites the common grep forms into the web-search syntax they meant, and
// [Store.Search] carries what was searched in the answer (`transcriptwire.LogTranslation`) so the
// caller is TOLD rather than silently corrected.
//
// 🔴 IT RUNS SERVER-SIDE, IN [ParseLogQuery], AND NOWHERE ELSE. That is where every search request is
// read, whichever client sent it: the Go CLI, an older CLI that predates this, or anything speaking
// the client listener's HTTP. A client-side copy would help only the clients that carry it, and two
// copies of a predicate drift in the direction nobody tests.
//
// 🔴 A QUERY WITH NO REGEX SYNTAX PASSES THROUGH BYTE FOR BYTE. "Regex syntax" is exactly the
// [regexSyntax] set below — each entry chosen so that it never fires on web-search syntax ("a
// phrase", `or`, `-excluded`) or on ordinary punctuation (`ledger.md`, `cairn-ui`, `c++`, `why?`,
// `(note)`, `[WARN]`, `$HOME`). A one-letter `-x` IS in the set: it is grep's flag (`-i`, `-E`, `-w`)
// far more often than an exclusion, and excluding a one-letter "word" matches nothing anyway.
//
// 🔴 IDEMPOTENT BY CONSTRUCTION: the output of a translation never contains a character of
// [regexMeta] outside a quoted phrase that was itself free of regex syntax, nor a one-letter flag
// token, so it never matches [regexSyntax] again and a second translation is a no-op.

// regexSyntax is THE definition of "the query contains regex syntax": any one match.
var regexSyntax = []*regexp.Regexp{
	regexp.MustCompile(`\\`),                                  // any backslash escape: \| \. \b \s \w \d
	regexp.MustCompile(`\|`),                                  // alternation
	regexp.MustCompile(`\.[*+?{]`),                            // a wildcard: .* .+ .? .{2}
	regexp.MustCompile(`(?:^|\s)"?\^[\w.(\[]`),                // ^ anchoring a word's start
	regexp.MustCompile(`\w\$"?(?:\s|$)`),                      // $ anchoring a word's end
	regexp.MustCompile(`\[\^|\[[^\]]*\w-\w[^\]]*\]|\][*+?{]`), // a class: negated, a range, or quantified
	regexp.MustCompile(`\(\?|\)[*+?{]`),                       // an inline flag (?i), a quantified group
	regexp.MustCompile(`\{\d+(?:,\d*)?\}`),                    // a counted repeat {2} {2,5}
	regexp.MustCompile(`(?:^|\s)-[A-Za-z](?:\s|$)`),           // a one-letter grep flag: -i -E -w
}

// regexMeta is what a translation never emits outside a preserved phrase.
const regexMeta = `\|^$()[]{}*+?`

// ContainsRegexSyntax reports whether `q` holds any of [regexSyntax].
func ContainsRegexSyntax(q string) bool {
	for _, re := range regexSyntax {
		if re.MatchString(q) {
			return true
		}
	}
	return false
}

// TranslateGrepQuery is `q` with its grep/regex forms rewritten as web-search syntax, and whether it
// was rewritten. A query with no regex syntax is returned unchanged with false. Pure and
// deterministic. The result can be empty (`.*` names no word): the caller decides what that means.
//
//   - `a\|b`, `a|b` → `a OR b`;
//   - `.*` `.+` `.?`, `^` `$`, `\b` `\s+` `\w` `\d`, `[...]` classes, `(` `)`, `{n,m}`, `*` `+` `?` →
//     a word boundary (the literal words either side are kept);
//   - escaped punctuation `\.` `\-` → itself;
//   - `(?i)` and one-letter flags (`-i`, `-E`) → dropped;
//   - a quoted phrase holding regex syntax is translated as if unquoted; a quoted phrase without any
//     is kept verbatim.
func TranslateGrepQuery(q string) (string, bool) {
	if !ContainsRegexSyntax(q) {
		return q, false
	}
	var toks []string
	for _, seg := range quoteSegments(q) {
		if seg.quoted && !ContainsRegexSyntax(seg.text) {
			toks = append(toks, seg.raw)
			continue
		}
		toks = append(toks, strings.Fields(unregex(seg.text))...)
	}
	return strings.Join(tidy(toks), " "), true
}

type segment struct {
	text   string // the content, quotes removed
	raw    string // as written, quotes included
	quoted bool
}

// quoteSegments splits `q` at double quotes: bare text and quoted phrases (an unterminated quote runs
// to the end, as the web-search parser reads it).
func quoteSegments(q string) []segment {
	var out []segment
	for q != "" {
		i := strings.IndexByte(q, '"')
		if i < 0 {
			out = append(out, segment{text: q, raw: q})
			break
		}
		if i > 0 {
			out = append(out, segment{text: q[:i], raw: q[:i]})
		}
		rest := q[i+1:]
		j := strings.IndexByte(rest, '"')
		if j < 0 {
			out = append(out, segment{text: rest, raw: q[i:], quoted: true})
			break
		}
		out = append(out, segment{text: rest[:j], raw: q[i : i+j+2], quoted: true})
		q = rest[j+1:]
	}
	return out
}

var (
	inlineFlags = regexp.MustCompile(`\(\?[A-Za-z-]*[:)]?`)
	countedRep  = regexp.MustCompile(`^\{\d*(?:,\d*)?\}`)
)

// unregex rewrites one bare segment: alternation to ` OR `, every other operator to a space, escaped
// punctuation to itself.
func unregex(s string) string {
	s = inlineFlags.ReplaceAllString(s, " ")
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\':
			if i+1 >= len(rs) {
				b.WriteByte(' ')
				continue
			}
			i++
			n := rs[i]
			switch {
			case n == '|':
				b.WriteString(" OR ")
			case n == '"' || unicode.IsLetter(n) || unicode.IsDigit(n) || strings.ContainsRune(regexMeta, n):
				b.WriteByte(' ') // \b \s \w \d \1, an escaped operator, an escaped quote: a boundary
			default:
				b.WriteRune(n) // \. \- \/ \: — the literal punctuation
			}
		case r == '|':
			b.WriteString(" OR ")
		case r == '.' && i+1 < len(rs) && strings.ContainsRune("*+?{", rs[i+1]):
			b.WriteByte(' ')
			i++
			if rs[i] == '{' {
				if m := countedRep.FindString(string(rs[i:])); m != "" {
					i += len([]rune(m)) - 1
				}
			}
		case r == '[':
			if j := indexRune(rs[i+1:], ']'); j >= 0 {
				i += j + 1
			}
			b.WriteByte(' ')
		case r == '{':
			if m := countedRep.FindString(string(rs[i:])); m != "" {
				i += len([]rune(m)) - 1
			}
			b.WriteByte(' ')
		case strings.ContainsRune(regexMeta, r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func indexRune(rs []rune, r rune) int {
	for i, c := range rs {
		if c == r {
			return i
		}
	}
	return -1
}

var oneLetterFlag = regexp.MustCompile(`^-[A-Za-z]$`)

// tidy drops one-letter flags and tokens naming no word, and leaves `OR` only BETWEEN two terms.
func tidy(toks []string) []string {
	var out []string
	isOr := func(t string) bool { return strings.EqualFold(t, "or") }
	for _, t := range toks {
		switch {
		case oneLetterFlag.MatchString(t):
			continue
		case isOr(t):
			if len(out) == 0 || isOr(out[len(out)-1]) {
				continue
			}
			t = "OR"
		case !strings.HasPrefix(t, `"`) && !strings.ContainsFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }):
			continue
		}
		out = append(out, t)
	}
	for len(out) > 0 && isOr(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	return out
}
