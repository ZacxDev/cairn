package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/control"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcript/transcripttest"
)

// TestTheReadSideCarriesTheSingleUserFlag: the Store `main` builds for both listeners decides under
// `-transcript-single-user` — the owner's narrowed credential reads an owner-only (`V = {*}`) session
// with the flag and is refused it without, and another principal's narrowed credential is refused
// either way. RED if `transcriptReadSide` drops the flag on the floor.
func TestTheReadSideCarriesTheSingleUserFlag(t *testing.T) {
	a := transcripttest.Open(t)
	owner := control.Principal{Kind: control.KindUser, ID: "usr_fixture_owner", Display: "fixture owner"}
	other := control.Principal{Kind: control.KindUser, ID: "usr_fixture_other", Display: "fixture owner"}
	names := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_su0002",` +
		`"name":"Bash","input":{"command":"cairn recall"}}]}}`
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-star-01", Owner: string(owner.Kind) + ":" + string(owner.ID)},
		"main", []string{names})
	readOnly := control.NewVerbSet(control.VerbRead)
	narrowed := control.Narrow(control.Authorization{}, nil, &readOnly)
	if !narrowed.Narrowed() {
		t.Fatal("INSTRUMENT CONTROL: the agent credential is not narrowed")
	}
	if meta, err := a.ReadMeta("s-star-01"); err != nil || meta == nil || !strings.Contains(strings.Join(meta.LedgerScopes(), ","), transcript.Star) {
		t.Fatalf("INSTRUMENT CONTROL: s-star-01 does not carry `*` in its read half (%v)", err)
	}
	storeRoot := t.TempDir()
	for _, tc := range []struct {
		singleUser bool
		who        control.Principal
		want       bool
		clause     string
	}{
		{true, owner, true, ", transcript reads SINGLE-USER (-transcript-single-user: the owner's narrowed credentials read every owned session)"},
		{false, owner, false, ""},
		{true, other, false, ", transcript reads SINGLE-USER (-transcript-single-user: the owner's narrowed credentials read every owned session)"},
	} {
		s, clause := transcriptReadSide(a, storeRoot, tc.singleUser, nil)
		if clause != tc.clause {
			t.Errorf("singleUser=%v: clause %q, want %q", tc.singleUser, clause, tc.clause)
		}
		view, err := s.View(transcript.Viewer{Principal: tc.who, Auth: narrowed}, "s-star-01")
		if err != nil {
			t.Fatal(err)
		}
		if got := view != nil; got != tc.want {
			t.Errorf("singleUser=%v: %s's narrowed credential reads s-star-01 = %v, want %v", tc.singleUser, tc.who.ID, got, tc.want)
		}
	}
}

// TestTheBinaryAnnouncesSingleUserReadsOnlyWhenSet drives `main`: the startup line names the
// single-user read policy with `-transcript-single-user`, and says nothing of it without.
func TestTheBinaryAnnouncesSingleUserReadsOnlyWhenSet(t *testing.T) {
	_, journal := seededJournal(t, credentialLive)
	tokens := workerTokenFile(t)
	const clause = "transcript reads SINGLE-USER (-transcript-single-user"

	off := startPresenceChild(t, journal, workerArgs(t, tokens)...)
	off.serving(t)
	off.workerAddr(t)
	if strings.Contains(off.out.String(), clause) {
		t.Fatalf("a child without -transcript-single-user announces single-user reads:\n%s", off.out.String())
	}
	on := startPresenceChild(t, journal, workerArgs(t, tokens, "-transcript-single-user")...)
	on.serving(t)
	on.workerAddr(t)
	if !strings.Contains(on.out.String(), clause) {
		t.Fatalf("a child with -transcript-single-user does not announce it:\n%s", on.out.String())
	}
}

// nopIndex is a `transcript.Index` that holds nothing: enough to watch the wiring decide.
type nopIndex struct{}

func (nopIndex) Cursors(context.Context, string) (map[string]int64, error) { return nil, nil }
func (nopIndex) Apply(context.Context, transcript.IndexBatch) error        { return nil }
func (nopIndex) Forget(context.Context, string) error                      { return nil }
func (nopIndex) Roots(context.Context) ([]string, error)                   { return nil, nil }
func (nopIndex) Search(context.Context, transcript.IndexSearch) (transcript.IndexPage, error) {
	return transcript.IndexPage{}, nil
}
func (nopIndex) Sessions(context.Context, transcript.IndexList) ([]transcript.IndexSession, error) {
	return nil, nil
}

// TestTheReadSideServesSearchOnlySingleUserWithAnIndex — the L2 search gate as `main` builds it: the
// store serves search (`LogEnabled`) and the startup line says so ONLY with `-transcript-single-user`
// AND an index (a database); every other combination serves none and says nothing of search.
func TestTheReadSideServesSearchOnlySingleUserWithAnIndex(t *testing.T) {
	a := transcripttest.Open(t)
	const on = "transcript SEARCH on"
	for _, tc := range []struct {
		singleUser bool
		index      transcript.Index
		want       bool
	}{
		{true, nopIndex{}, true},
		{false, nopIndex{}, false},
		{true, nil, false},
		{false, nil, false},
	} {
		s, clause := transcriptReadSide(a, t.TempDir(), tc.singleUser, tc.index)
		if s.LogEnabled() != tc.want || strings.Contains(clause, on) != tc.want {
			t.Errorf("singleUser=%v index=%v: LogEnabled=%v clause %q, want search %v", tc.singleUser, tc.index != nil,
				s.LogEnabled(), clause, tc.want)
		}
	}
}

// TestTheArchiveOpensWithNoIndexWithoutATypedNil — without a database there is no indexer, and the
// archive must then hold NO `archive.Derived` at all: a nil `*transcript.Indexer` in the interface is
// non-nil, and the first upload would call a method on it. RED with the `index != nil` guard removed
// from `openTranscriptArchive` (measured: the append panics).
func TestTheArchiveOpensWithNoIndexWithoutATypedNil(t *testing.T) {
	a, err := openTranscriptArchive(workerPlan{dir: t.TempDir(), retention: time.Hour, quota: 1 << 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	transcripttest.Append(t, a, transcripttest.Session{Root: "s-nil-01", Owner: "user:usr_fixture_owner"}, "main",
		[]string{`{"type":"user","message":{"role":"user","content":"synthetic"}}`})
	if ok, err := a.Delete("s-nil-01", "owner-delete", nil); !ok || err != nil {
		t.Fatalf("a deletion with no index: %v %v", ok, err)
	}
}
