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
		{`^error$`, `error`},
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
		// \. is a literal dot; a backslash that is no regex escape is a boundary once the query translates
		{`ledger\.md`, `ledger.md`},
		{`cairn-ui\|cairn-capture`, `cairn-ui OR cairn-capture`},
		{`C:\Users|zircon`, `C: Users OR zircon`},
		// flags: (?i) dropped; a one-letter -x is an exclusion like any other and is KEPT
		{`(?i)zircon`, `zircon`},
		{`-i deploy\|fail`, `-i deploy OR fail`},
		{`-v error|warn`, `-v error OR warn`},
		// a quoted phrase is NEVER translated, even beside a regex
		{`"exact phrase" deploy\|fail`, `"exact phrase" deploy OR fail`},
		{`"a.*b" x|y`, `"a.*b" x OR y`},
		{`deploy\|fail -test`, `deploy OR fail -test`},
		{`deploy\|fail or rollback`, `deploy OR fail OR rollback`},
		// an exclusion holding regex syntax keeps its - on every word it yields
		{`deploy -(staging|canary)`, `deploy -staging -canary`},
		{`deploy -(staging | canary)`, `deploy -staging -canary`},
		{`deploy -\bstaging`, `deploy -staging`},
		{`deploy -staging.*`, `deploy -staging`},
		{`foo|baz -"bar.*"`, `foo OR baz -"bar.*"`},
		// nothing left
		{`.*`, ``},
		{`\|`, ``},
	} {
		got, ok, err := TranslateGrepQuery(tc.in)
		if !ok || err != nil || got != tc.want {
			t.Errorf("TranslateGrepQuery(%q) = %q, %v, %v; want %q, true, nil", tc.in, got, ok, err, tc.want)
			continue
		}
		if again, ok, err := TranslateGrepQuery(got); ok || err != nil || again != got {
			t.Errorf("not idempotent: %q → %q → %q (translated again: %v, %v)", tc.in, got, again, ok, err)
		}
	}
}

// TestAnExclusionItCannotStateExactlyIsRefused — a `-` word or group whose meaning web-search syntax
// cannot state (NOT a conjunction, a quantified group, an exclusion of nothing) is refused with the
// nearest searchable query, never searched as something that drops or orphans the `-`.
func TestAnExclusionItCannotStateExactlyIsRefused(t *testing.T) {
	for in, suggest := range map[string]string{
		`deploy -(staging.*canary)`: `deploy -staging -canary`,
		`deploy -staging.*canary`:   `deploy -staging -canary`,
		`deploy -(staging|canary)+`: `deploy -staging -canary`,
		`deploy -.*`:                `deploy`,
		`deploy -(staging|-canary)`: `deploy -staging -canary`,
	} {
		got, ok, err := TranslateGrepQuery(in)
		var ue *ErrUntranslatable
		if !ok || got != "" || !errorsAs(err, &ue) || ue.Suggest != suggest {
			t.Errorf("TranslateGrepQuery(%q) = %q, %v, %v; want a refusal suggesting %q", in, got, ok, err, suggest)
			continue
		}
		if want := "regex syntax is not supported; did you mean: " + suggest; err.Error() != want {
			t.Errorf("%q refused as %q, want %q", in, err.Error(), want)
		}
	}
}

// TestAPlainQueryPassesThroughUnchanged — web-search syntax, quoted phrases and ordinary punctuation
// are NOT regex syntax: the query comes back byte for byte, untranslated.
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
		`ledger.md`,
		`v1.2.3`,
		`cairn-ui`,
		`c++`,
		`why does it fail?`,
		`glob*`,
		`see (the note)`,
		`[WARN] zircon`,
		`$HOME`,
		`x ^ y`,
		`-ab`,
		`{"type":"user"}`,
		`O'Brien`,
		`a/b:c@d#e`,
		`  padded   spaces  `,
		// a quoted phrase is never translated, whatever it holds
		`"deploy|fail"`,
		`"deploy\|fail"`,
		`"deploy.*fail"`,
		`"^error$"`,
		`"a|b" "c.*d"`,
		`foo -"bar.*"`,
		// brackets that are no regex class
		`[cairn-ui]`,
		`[pre-commit]`,
		`[2024-01-02 03:04]`,
		// backslashes that are no regex escape
		`C:\Users\zach\file`,
		`"C:\Program Files"`,
		`\frac`,
		// one-letter exclusions are exclusions
		`-i x`,
		`-v error`,
	} {
		if ContainsRegexSyntax(q) {
			t.Errorf("ContainsRegexSyntax(%q) = true, want false", q)
		}
		if got, ok, err := TranslateGrepQuery(q); ok || err != nil || got != q {
			t.Errorf("TranslateGrepQuery(%q) = %q, %v, %v; want it unchanged, false, nil", q, got, ok, err)
		}
	}
}

// TestTheRegexSyntaxBoundaryHoldsInBothDirections — for EVERY rule of [regexSyntax], a minimal query
// on its positive side (it fires) and one on its negative side (nothing fires). A rule deleted from
// the set turns its positive row red; a rule widened past its boundary turns its negative row red.
func TestTheRegexSyntaxBoundaryHoldsInBothDirections(t *testing.T) {
	rows := []struct {
		yes, no string
	}{
		{`a\bb`, `\frac`},         // a regex escape
		{`a|b`, `"a|b"`},          // alternation (outside quotes)
		{`a.*b`, `a.b`},           // a wildcard
		{`^error`, `x ^ error`},   // ^ at a word's start
		{`fail$ x`, `$fail x`},    // $ at a word's end
		{`[a-z]x`, `[cairn-ui]x`}, // a class of ranges
		{`(?i)x`, `(i)x`},         // an inline flag
		{`a{2,3}`, `a{b}`},        // a counted repeat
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

// exclusions counts the whitespace-separated fields of `q` that start with `-`.
func exclusions(q string) int {
	n := 0
	for _, f := range strings.Fields(q) {
		if strings.HasPrefix(f, "-") {
			n++
		}
	}
	return n
}

// FuzzTranslateGrepQueryIsIdempotent — over any input: a translation's output never reads as regex
// syntax, so translating it again is a no-op; an untranslated query is returned byte for byte; and a
// translation never has fewer `-` fields than its input (no exclusion dropped or merged away).
func FuzzTranslateGrepQueryIsIdempotent(f *testing.F) {
	for _, s := range []string{`deploy\|fail`, `"a.*b" "c"`, `(?i)^x$`, `[a-z]{2}\.\-i`, `"x ^"y`, `\"-i\"`,
		`a\.\*b`, `-\i`, `"\|" "plain"`, `cost$"`, `\-i x|y`, `foo -"bar.*"`, `deploy -(staging|canary)`,
		`-v error|x`, `x|y [a -z]`, `(a -b)|c`, `x| - "q"`, `-(a b`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		got, ok, err := TranslateGrepQuery(q)
		switch {
		case !ok:
			if got != q || err != nil {
				t.Fatalf("untranslated %q came back as %q (%v)", q, got, err)
			}
			return
		case err != nil:
			return
		}
		if ContainsRegexSyntax(got) {
			t.Fatalf("%q translated to %q, which still reads as regex syntax", q, got)
		}
		if exclusions(got) < exclusions(q) {
			t.Fatalf("%q translated to %q: %d exclusion(s) became %d", q, got, exclusions(q), exclusions(got))
		}
		if again, ok, err := TranslateGrepQuery(got); ok || err != nil || again != got {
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

// TestAGrepQueryTheParserCannotSearchIsA400 — an untranslatable exclusion is refused with the hint and
// the nearest query, and a translation longer than [MaxQueryBytes] is refused as well (the bound holds
// on what is SEARCHED, not only on what was sent). POSITIVE CONTROL: a translation at the bound passes.
func TestAGrepQueryTheParserCannotSearchIsA400(t *testing.T) {
	var qe *QueryError
	_, err := ParseLogQuery("search", url.Values{"q": {`deploy -(staging.*canary)`}})
	if !errorsAs(err, &qe) || qe.Param != "q" ||
		qe.Why != "regex syntax is not supported; did you mean: deploy -staging -canary" {
		t.Errorf("an untranslatable exclusion parses with %v, want a refusal naming q with the hint", err)
	}
	long := strings.Repeat("a|", 100) + "a" // 201 bytes sent; 601 once translated
	_, err = ParseLogQuery("search", url.Values{"q": {long}})
	if !errorsAs(err, &qe) || qe.Param != "q" || !strings.Contains(qe.Why, "once its regex syntax is translated") {
		t.Errorf("a %d-byte query translating past %d bytes parses with %v, want a refusal naming q", len(long), MaxQueryBytes, err)
	}
	fits := strings.Repeat("abcdefgh ", 27) + "z$" // 245 bytes, 243 once translated
	if lq, err := ParseLogQuery("search", url.Values{"q": {fits}}); err != nil || len(lq.Query) > MaxQueryBytes || lq.TranslatedFrom == "" {
		t.Errorf("POSITIVE CONTROL: a translation within the bound parses as %d bytes (%v)", len(lq.Query), err)
	}
}

// TestARefusedTranslatedQueryStillSaysWhatItSearched — when the index refuses the TRANSLATED query
// (nothing to look for, too broad), the 400 still carries `translated`; a refused plain query does not.
func TestARefusedTranslatedQueryStillSaysWhatItSearched(t *testing.T) {
	_, _, s := deletionWorld(t, nil)
	code, body := searchAnswer(t, s, url.Values{"q": {`too broad$`}})
	want := `"translated":{"translated_from":"too broad$","searched_as":"too broad","hint":"regex syntax is not supported; this is full-text search"}`
	if code != 400 || !strings.Contains(body, want) || !strings.Contains(body, `"detail":"q: is too broad to search in time`) {
		t.Errorf("a refused translated query answered %d %s\nwant 400 with %s", code, body, want)
	}
	code, body = searchAnswer(t, s, url.Values{"q": {`too broad`}})
	if code != 400 || strings.Contains(body, `"translated"`) || !strings.Contains(body, `"detail":"q: is too broad to search in time`) {
		t.Errorf("a refused plain query answered %d %s — want 400 and no translated field", code, body)
	}
}
