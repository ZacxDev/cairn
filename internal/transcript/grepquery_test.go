package transcript

import (
	"net/url"
	"strings"
	"testing"
)

// THE GREP TRANSLATOR ([TranslateGrepQuery]): literal expectations, never derived from the code.

// TestTheGrepFormsTranslateToWebSearchSyntax — each common grep form, as written by an agent, and the
// web-search query it is searched as. Every row is also translated a SECOND time and must come back
// unchanged (idempotence), and its output must no longer read as regex syntax.
func TestTheGrepFormsTranslateToWebSearchSyntax(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		// alternation, escaped and bare
		{`deploy\|fail`, `deploy OR fail`},
		{`deploy|fail`, `deploy OR fail`},
		{`deploy\|fail\|rollback`, `deploy OR fail OR rollback`},
		{`deploy | fail`, `deploy OR fail`},
		{`|deploy||fail|`, `deploy OR fail`},
		// wildcards
		{`deploy.*fail`, `deploy fail`},
		{`deploy.+fail`, `deploy fail`},
		{`colou.?r`, `colou r`},
		{`zircon.{2,5}ledger`, `zircon ledger`},
		// anchors and boundaries
		{`^error`, `error`},
		{`timeout$`, `timeout`},
		{`\bledger\b`, `ledger`},
		{`zircon\s+ledger`, `zircon ledger`},
		{`zircon\s*ledger`, `zircon ledger`},
		{`port \d+`, `port`},
		{`\w+ledger`, `ledger`},
		// classes and groups
		{`[a-z]+ledger`, `ledger`},
		{`err[^o]r`, `err r`},
		{`(deploy|rollback) failed`, `deploy OR rollback failed`},
		{`(?:deploy|rollback)`, `deploy OR rollback`},
		{`(ab)+c`, `ab c`},
		// escaped punctuation is the literal character
		{`ledger\.md`, `ledger.md`},
		{`cairn\-ui\|cairn\-capture`, `cairn-ui OR cairn-capture`},
		{`a\(b\)`, `a b`},
		// flags dropped
		{`(?i)zircon`, `zircon`},
		{`-i zircon`, `zircon`},
		{`zircon -E`, `zircon`},
		{`-i deploy\|fail`, `deploy OR fail`},
		// a whole quoted regex is treated as unquoted
		{`"deploy\|fail"`, `deploy OR fail`},
		{`"deploy.*fail"`, `deploy fail`},
		{`"^error`, `error`},
		// a plain phrase and an exclusion beside a regex are kept as written
		{`"exact phrase" deploy\|fail`, `"exact phrase" deploy OR fail`},
		{`deploy\|fail -test`, `deploy OR fail -test`},
		{`deploy\|fail or rollback`, `deploy OR fail OR rollback`},
		// nothing left
		{`.*`, ``},
		{`^error$`, `error`},
		{`\|`, ``},
	} {
		got, ok := TranslateGrepQuery(tc.in)
		if !ok || got != tc.want {
			t.Errorf("TranslateGrepQuery(%q) = %q, %v; want %q, true", tc.in, got, ok, tc.want)
			continue
		}
		if again, ok := TranslateGrepQuery(got); ok || again != got {
			t.Errorf("not idempotent: %q → %q → %q (translated again: %v)", tc.in, got, again, ok)
		}
	}
}

// TestAPlainQueryPassesThroughUnchanged — web-search syntax and ordinary punctuation are NOT regex
// syntax: the query comes back byte for byte, untranslated. Each row sits next to a rule in
// [regexSyntax] on its NEGATIVE side.
func TestAPlainQueryPassesThroughUnchanged(t *testing.T) {
	for _, q := range []string{
		`zircon`,
		`zircon ledger`,
		`"exact phrase"`,
		`"exact phrase" zircon`,
		`zircon -ledger`,
		`zircon or ledger`,
		`zircon OR ledger`,
		`-zircon`,
		`"unterminated phrase`,
		`ledger.md`,           // a dot, not a wildcard
		`v1.2.3`,              // dots
		`cairn-ui`,            // a hyphen inside a word
		`c++`,                 // + not after a dot, a bracket or a paren
		`why does it fail?`,   // a question mark
		`glob*`,               // a lone star
		`see (the note)`,      // a plain group
		`[WARN] zircon`,       // a bracket with no range, negation or quantifier
		`$HOME`,               // $ not ending a word
		`x ^ y`,               // ^ not starting a word
		`-ab`,                 // a two-letter exclusion is an exclusion
		`{"type":"user"}`,     // braces with no count
		`O'Brien`,             // an apostrophe
		`a/b:c@d#e`,           // other punctuation
		`  padded   spaces  `, // whitespace is the parser's business
	} {
		if ContainsRegexSyntax(q) {
			t.Errorf("ContainsRegexSyntax(%q) = true, want false", q)
		}
		if got, ok := TranslateGrepQuery(q); ok || got != q {
			t.Errorf("TranslateGrepQuery(%q) = %q, %v; want it unchanged, false", q, got, ok)
		}
	}
}

// TestTheRegexSyntaxBoundaryHoldsInBothDirections — for EVERY rule of [regexSyntax], a minimal query
// on its positive side (it alone fires) and one on its negative side (nothing fires). A rule deleted
// from the set turns its positive row red; a rule widened past its boundary turns its negative row red.
func TestTheRegexSyntaxBoundaryHoldsInBothDirections(t *testing.T) {
	rows := []struct {
		yes, no string
	}{
		{`a\b`, `a/b`},          // a backslash escape
		{`a|b`, `a b`},          // alternation
		{`a.*b`, `a.b`},         // a wildcard
		{`^error`, `x ^ error`}, // ^ at a word's start
		{`fail$ x`, `$fail x`},  // $ at a word's end
		{`[a-z]x`, `[az]x`},     // a class with a range
		{`(?i)x`, `(i)x`},       // an inline flag
		{`a{2,3}`, `a{b}`},      // a counted repeat
		{`-i x`, `-ix x`},       // a one-letter flag
	}
	if len(rows) != len(regexSyntax) {
		t.Fatalf("INSTRUMENT CONTROL: %d boundary rows for %d rules — every rule needs its pair", len(rows), len(regexSyntax))
	}
	for i, r := range rows {
		if !regexSyntax[i].MatchString(r.yes) || !ContainsRegexSyntax(r.yes) {
			t.Errorf("rule %d (%s) does not fire on %q", i, regexSyntax[i], r.yes)
		}
		if ContainsRegexSyntax(r.no) {
			t.Errorf("%q (the negative side of rule %d, %s) reads as regex syntax", r.no, i, regexSyntax[i])
		}
	}
}

// FuzzTranslateGrepQueryIsIdempotent — over any input: a translation's output never reads as regex
// syntax, so translating it again is a no-op; and an untranslated query is returned byte for byte.
func FuzzTranslateGrepQueryIsIdempotent(f *testing.F) {
	for _, s := range []string{`deploy\|fail`, `"a.*b" "c"`, `(?i)^x$`, `[a-z]{2}\.\-i`, `"x ^"y`, `\"-i\"`,
		`a\.\*b`, `-\i`, `"\|" "plain"`, `cost$"`, `\-i x|y`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		got, ok := TranslateGrepQuery(q)
		if !ok {
			if got != q {
				t.Fatalf("untranslated %q came back as %q", q, got)
			}
			return
		}
		if ContainsRegexSyntax(got) {
			t.Fatalf("%q translated to %q, which still reads as regex syntax", q, got)
		}
		if again, ok := TranslateGrepQuery(got); ok || again != got {
			t.Fatalf("not idempotent: %q → %q → %q", q, got, again)
		}
	})
}

// TestParseLogQueryTranslatesAndKeepsWhatWasWritten — the parser is where the translation is applied:
// a grep-style `q` is searched as its translation with the original kept, a plain one is kept as
// written with nothing recorded, and one that names no word once translated is a 400 naming `q`.
func TestParseLogQueryTranslatesAndKeepsWhatWasWritten(t *testing.T) {
	lq, err := ParseLogQuery("search", url.Values{"q": {`  deploy\|fail  `}})
	if err != nil || lq.Query != "deploy OR fail" || lq.TranslatedFrom != `deploy\|fail` {
		t.Errorf("a grep query parses as Query %q TranslatedFrom %q (%v), want %q and %q", lq.Query, lq.TranslatedFrom, err,
			"deploy OR fail", `deploy\|fail`)
	}
	lq, err = ParseLogQuery("search", url.Values{"q": {`"exact phrase" -term or zircon`}})
	if err != nil || lq.Query != `"exact phrase" -term or zircon` || lq.TranslatedFrom != "" {
		t.Errorf("a plain query parses as Query %q TranslatedFrom %q (%v), want it as written and nothing recorded",
			lq.Query, lq.TranslatedFrom, err)
	}
	_, err = ParseLogQuery("search", url.Values{"q": {`.*`}})
	var qe *QueryError
	if err == nil || !errorsAs(err, &qe) || qe.Param != "q" || !strings.Contains(qe.Error(), "names no word") {
		t.Errorf("a query that is only regex syntax parses with %v, want a refusal naming q", err)
	}
}

// TestATranslatedSearchSaysWhatItSearched — the answer carries `translated` (`translated_from`,
// `searched_as`, `hint`) when, and only when, the query was rewritten, and the translated query is the
// one the index answered: `zircon.*ledger` as written is one token that the stored text does not hold.
func TestATranslatedSearchSaysWhatItSearched(t *testing.T) {
	_, _, s := deletionWorld(t, nil)
	code, body := searchAnswer(t, s, url.Values{"q": {`zircon.*ledger`}, "session": {"s-idx-kept"}})
	want := `"translated":{"translated_from":"zircon.*ledger","searched_as":"zircon ledger","hint":"regex syntax is not supported; this is full-text search"}`
	if code != 200 || !strings.Contains(body, want) || !strings.Contains(body, `"session":"s-idx-kept"`) {
		t.Errorf("a grep query answered %d %s\nwant a hit and %s", code, body, want)
	}
	code, body = searchAnswer(t, s, url.Values{"q": {"zircon ledger"}, "session": {"s-idx-kept"}})
	if code != 200 || strings.Contains(body, `"translated"`) || !strings.Contains(body, `"session":"s-idx-kept"`) {
		t.Errorf("a plain query answered %d %s — want a hit and no translated field", code, body)
	}
}
