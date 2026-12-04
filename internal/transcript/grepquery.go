package transcript

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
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
// [regexSyntax] set below, matched against the text OUTSIDE double quotes only — each entry chosen so
// that it never fires on web-search syntax or on ordinary punctuation (`ledger.md`, `cairn-ui`, `c++`,
// `why?`, `(note)`, `[WARN]`, `[pre-commit]`, `$HOME`, `C:\Users`). A one-letter `-x` is NOT in the set:
// treated as grep's flag it inverted `-v` (an exclusion silently dropped), and untranslated it is a
// harmless exclusion.
//
// 🔴 A QUOTED PHRASE IS NEVER TRANSLATED. It is the caller's exact phrase, kept verbatim even when it
// holds `|` or `.*`, and never unquoted.
//
// 🔴 A TRANSLATION NEVER REMOVES OR ORPHANS AN EXCLUSION. A `-` word or `-(group)` holding regex syntax
// keeps its `-` on every word it yields — `-(a|b)` → `-a -b`, `-\bstaging` → `-staging` — and one whose
// meaning that cannot state exactly (`-(a b)`, `-a.*b`, `-.*`) is REFUSED ([ErrUntranslatable]) rather
// than searched as something else.
//
// 🔴 IDEMPOTENT BY CONSTRUCTION: outside quoted phrases a translation emits no `\ | ^ $ ( ) [ ] { } * + ?`
// except inside an exclusion token that held no regex syntax, so it never matches [regexSyntax] again
// and a second translation is a no-op.

const (
	classRange = `[a-zA-Z0-9]-[a-zA-Z0-9]`
	classAtom  = classRange + `|_|\\[wdsWDS]`
)

// regexSyntax is THE definition of "the query contains regex syntax": any one match outside quotes.
var regexSyntax = []*regexp.Regexp{
	regexp.MustCompile(`\\[bBsSwWdD.]`),            // a regex escape: \b \B \s \S \w \W \d \D \.
	regexp.MustCompile(`\|`),                       // alternation, bare or \|
	regexp.MustCompile(`\.[*+?{]`),                 // a wildcard: .* .+ .? .{2}
	regexp.MustCompile(`(?:^|[\s(|])\^[\w.(\[\\]`), // ^ anchoring a word's start
	regexp.MustCompile(`\w\$(?:[\s)|]|$)`),         // $ anchoring a word's end
	regexp.MustCompile(`\[\^|\[(?:` + classAtom + `)*` + classRange + `(?:` + classAtom + `)*\]|\][*+?{]`), // a class: negated, of single-character ranges, or quantified
	regexp.MustCompile(`\(\?|\)[*+?{]`),    // an inline flag (?i), a quantified group
	regexp.MustCompile(`\{\d+(?:,\d*)?\}`), // a counted repeat {2} {2,5}
}

// regexMeta is what [unregex] never emits.
const regexMeta = `\|^$()[]{}*+?`

// ErrUntranslatable is a grep-style query holding an exclusion whose meaning web-search syntax cannot
// state exactly. Suggest is the nearest query that can be searched.
type ErrUntranslatable struct{ Suggest string }

func (e *ErrUntranslatable) Error() string {
	return "regex syntax is not supported; did you mean: " + e.Suggest
}

// ContainsRegexSyntax reports whether `q`, outside its quoted phrases, holds any of [regexSyntax].
func ContainsRegexSyntax(q string) bool {
	for _, seg := range quoteSegments(q) {
		if !seg.quoted && bareRegex(seg.text) {
			return true
		}
	}
	return false
}

func bareRegex(s string) bool {
	for _, re := range regexSyntax {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// TranslateGrepQuery is `q` with its grep/regex forms rewritten as web-search syntax, and whether it
// was rewritten. A query with no regex syntax is returned unchanged with false. Pure and
// deterministic. The result can be empty (`.*` names no word): the caller decides what that means.
// An exclusion it cannot translate exactly is an [*ErrUntranslatable].
//
//   - `a\|b`, `a|b` → `a OR b`;
//   - `.*` `.+` `.?`, `^` `$`, `\b` `\s` `\w` `\d`, `[...]` classes, `(` `)`, `{n,m}`, `*` `+` `?` →
//     a word boundary (the literal words either side are kept); `\.` → `.`;
//   - `(?i)` dropped;
//   - `-word` holding regex syntax → `-` on the one word it yields; `-(a|b)` → `-a -b`;
//   - a quoted phrase is kept verbatim.
func TranslateGrepQuery(q string) (string, bool, error) {
	if !ContainsRegexSyntax(q) {
		return q, false, nil
	}
	var toks []string
	refused := false
	segs := quoteSegments(q)
	for i, seg := range segs {
		if seg.quoted {
			toks = append(toks, seg.raw)
			continue
		}
		// `-"a phrase"`: the `-` belongs to the phrase, so it travels with it rather than being orphaned.
		if t := seg.text; i+1 < len(segs) && strings.HasSuffix(t, "-") && endsWordStart(t[:len(t)-1]) {
			seg.text, segs[i+1].raw = t[:len(t)-1], "-"+segs[i+1].raw
		}
		got, ok := translateBare(seg.text)
		refused = refused || !ok
		toks = append(toks, got...)
	}
	out := strings.Join(tidy(toks), " ")
	if refused {
		return "", true, &ErrUntranslatable{Suggest: out}
	}
	return out, true, nil
}

// endsWordStart is whether the next character after `s` starts a word: `s` is empty or ends in space.
func endsWordStart(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return s == "" || unicode.IsSpace(r)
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

// translateBare translates one bare segment: its exclusions first (each keeps its `-`, or the segment
// is refused — false — with the nearest searchable tokens), everything between them by [unregex].
func translateBare(s string) ([]string, bool) {
	var toks []string
	ok := true
	rs := []rune(s)
	start := 0
	flush := func(end int) {
		toks = append(toks, strings.Fields(unregex(string(rs[start:end])))...)
	}
	for i := 0; i < len(rs); i++ {
		if rs[i] != '-' || (i > 0 && !unicode.IsSpace(rs[i-1])) || i+1 >= len(rs) || unicode.IsSpace(rs[i+1]) {
			continue
		}
		flush(i)
		end := exclusionEnd(rs, i)
		raw := string(rs[i:end])
		if !bareRegex(raw) {
			toks = append(toks, raw) // a plain exclusion, as written
		} else {
			words, exact := excludedWords(rs[i+1 : end])
			ok = ok && exact
			for _, w := range words {
				toks = append(toks, "-"+w)
			}
		}
		i, start = end-1, end
	}
	flush(len(rs))
	return toks, ok
}

// exclusionEnd is where the exclusion starting at rs[i] (a `-`) ends: a `-(` group through its
// matching `)` and whatever is glued to it, otherwise the run up to the next space.
func exclusionEnd(rs []rune, i int) int {
	j := i + 1
	if rs[j] == '(' {
		depth, k := 0, j
		for ; k < len(rs); k++ {
			if rs[k] == '(' {
				depth++
			} else if rs[k] == ')' {
				if depth--; depth == 0 {
					break
				}
			}
		}
		if k < len(rs) {
			j = k + 1 // through the matching `)`; an unclosed group is an ordinary word
		}
	}
	for j < len(rs) && !unicode.IsSpace(rs[j]) {
		j++
	}
	return j
}

// excludedWords is the words an exclusion's body `body` (after its `-`) excludes, and whether
// excluding each of them is EXACTLY what the body meant: one word (`-foo.*`), or a group that is an
// alternation of single words (`-(a|b)`, which is `-a -b`). Anything else is not exact.
func excludedWords(body []rune) ([]string, bool) {
	inner, group := body, false
	if len(body) >= 2 && body[0] == '(' && body[len(body)-1] == ')' {
		inner, group = body[1:len(body)-1], true
	}
	toks := tidy(strings.Fields(unregex(string(inner))))
	// `tidy` leaves no leading, trailing or doubled OR, so "every other token is OR" (an alternation) is
	// exactly "n tokens hold n - n/2 words".
	var words []string
	plain := true
	for _, t := range toks {
		if strings.EqualFold(t, "or") {
			continue
		}
		if strings.HasPrefix(t, "-") {
			plain = false // an exclusion inside an exclusion: no exact reading
		}
		if w := strings.TrimLeft(t, "-"); w != "" {
			words = append(words, w)
		}
	}
	alternation := len(words) > 0 && len(words) == len(toks)-len(toks)/2
	exact := plain && alternation && (len(toks) == 1 || group)
	return words, exact
}

var inlineFlags = regexp.MustCompile(`\(\?[A-Za-z-]*[:)]?`)
var countedRep = regexp.MustCompile(`^\{\d*(?:,\d*)?\}`)

// unregex rewrites one bare stretch: alternation to ` OR `, every other operator to a space, `\.` to
// a dot.
func unregex(s string) string {
	s = inlineFlags.ReplaceAllString(s, " ")
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs) && rs[i+1] == '|':
			i++
			b.WriteString(" OR ")
		case r == '\\' && i+1 < len(rs) && rs[i+1] == '.':
			i++
			b.WriteByte('.')
		case r == '\\' && i+1 < len(rs) && strings.ContainsRune("bBsSwWdD", rs[i+1]):
			i++
			b.WriteByte(' ')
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
			// A class is dropped whole; one spanning a space is no class, so its words (and any `-`) stay.
			if j := indexRune(rs[i+1:], ']'); j >= 0 && !strings.ContainsFunc(string(rs[i+1:i+1+j]), unicode.IsSpace) {
				i += j + 1
			}
			b.WriteByte(' ')
		case r == '{':
			if m := countedRep.FindString(string(rs[i:])); m != "" {
				i += len([]rune(m)) - 1
			}
			b.WriteByte(' ')
		case strings.ContainsRune(regexMeta, r):
			b.WriteByte(' ') // ^ $ ( ) * + ? and a backslash that is no regex escape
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

// tidy drops tokens naming no word (never one holding a `-` or a quote), and leaves `OR` only BETWEEN
// two terms.
func tidy(toks []string) []string {
	var out []string
	isOr := func(t string) bool { return strings.EqualFold(t, "or") }
	for _, t := range toks {
		switch {
		case isOr(t):
			if len(out) == 0 || isOr(out[len(out)-1]) {
				continue
			}
			t = "OR"
		case !strings.ContainsAny(t, `-"`) && !strings.ContainsFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }):
			continue
		}
		out = append(out, t)
	}
	for len(out) > 0 && isOr(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	return out
}
