package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/transcript"
)

// TestTheIsolationCheckRefusesOnlyTheSameServer — the query connection must reach an ISOLATED server: the
// main database's own server refuses (naming the override); its PHYSICAL STANDBY — the same
// `system_identifier`, in recovery — is accepted, as is another cluster; and the override accepts the
// shared server. A standby is SIMULATED here by its identity pair (the Postgres tier has no standby).
func TestTheIsolationCheckRefusesOnlyTheSameServer(t *testing.T) {
	primary := pgstore.ServerIdentity{SystemID: "7300000000000000001"}
	standby := pgstore.ServerIdentity{SystemID: primary.SystemID, InRecovery: true}
	other := pgstore.ServerIdentity{SystemID: "7300000000000000002"}
	if err := isolationRefusal(primary, primary, false); err == nil || !strings.Contains(err.Error(), "-"+flagLogQueryAllowShared) {
		t.Errorf("the main server itself: %v, want a refusal naming -%s", err, flagLogQueryAllowShared)
	}
	for name, q := range map[string]pgstore.ServerIdentity{"its standby": standby, "another cluster": other} {
		if err := isolationRefusal(primary, q, false); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	if err := isolationRefusal(primary, primary, true); err != nil {
		t.Errorf("the override refused: %v", err)
	}
}

// TestTheGateAnswersUnavailableAndLogsOncePerChange — a gate whose role cannot be verified answers
// `transcript.QueryUnavailable` carrying the reason (the route's 503), keeps retrying on its backoff, and
// logs ONE line per change of state — not one per attempt. (Coming UP needs a real role: the Postgres
// tier's `TestTheSQLRouteComesUpByItselfOnceItsRoleIsProvisioned`.)
func TestTheGateAnswersUnavailableAndLogsOncePerChange(t *testing.T) {
	defer func(a, b time.Duration) { logQueryRetryInitial, logQueryRetryCap = a, b }(logQueryRetryInitial, logQueryRetryCap)
	logQueryRetryInitial, logQueryRetryCap = time.Millisecond, 2*time.Millisecond
	var mu sync.Mutex
	var lines []string
	attempts := 0
	reason := "the standby is down"
	g := newLogQueryGate("user:usr_gate", func(context.Context) (logQueryConn, error) {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts > 20 {
			reason = "the role has not replicated"
		}
		return nil, errors.New(reason)
	}, func(context.Context, logQueryConn) error { return nil }, func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.run(ctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		mu.Lock()
		n := attempts
		mu.Unlock()
		if n > 40 {
			break
		}
	}
	cancel()
	<-done
	_, err := g.Query(context.Background(), "SELECT 1", 1, 1)
	var down *transcript.QueryUnavailable
	if !errors.As(err, &down) || down.Reason != "the role has not replicated" {
		t.Errorf("Query answered %v, want QueryUnavailable with the latest reason", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts <= 40 || len(lines) != 2 || !strings.Contains(lines[0], "UNAVAILABLE") || !strings.Contains(lines[0], "the standby is down") ||
		!strings.Contains(lines[1], "the role has not replicated") {
		t.Errorf("%d attempts logged %d line(s) %q; want many attempts and exactly one line per change of reason", attempts, len(lines), lines)
	}
}

// fakeQueryConn is a serving querier with no server behind it.
type fakeQueryConn struct {
	mu     sync.Mutex
	closed bool
	// query, when set, replaces the default answer; identity likewise.
	query    func(context.Context) (transcript.QueryAnswer, error)
	identity func(context.Context) (pgstore.ServerIdentity, error)
}

func (f *fakeQueryConn) Query(ctx context.Context, _ string, _, _ int) (transcript.QueryAnswer, error) {
	if f.query != nil {
		return f.query(ctx)
	}
	return transcript.QueryAnswer{Rows: nil}, nil
}
func (f *fakeQueryConn) Identity(ctx context.Context) (pgstore.ServerIdentity, error) {
	if f.identity != nil {
		return f.identity(ctx)
	}
	return pgstore.ServerIdentity{SystemID: "7300000000000000003", InRecovery: true}, nil
}
func (f *fakeQueryConn) Close() error { f.mu.Lock(); f.closed = true; f.mu.Unlock(); return nil }
func (f *fakeQueryConn) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// TestAServingGateReChecksOnItsIntervalAndClosesOnAFailure — #328 audit round 1, finding 3: the role and
// isolation checks ran only when the gate OPENED, so a GRANT or a failover after that was not noticed until
// a connection failed. A serving gate now re-runs its check every [logQueryRecheckEvery] — pinned here as
// the literal 60 s — on a clock this test drives: no tick, no check; a passing check keeps it serving; the
// first failing one closes it (503 naming the re-check and the check's own reason), closes the querier and
// logs UNAVAILABLE.
func TestAServingGateReChecksOnItsIntervalAndClosesOnAFailure(t *testing.T) {
	defer func(a, b time.Duration) { logQueryRetryInitial, logQueryRetryCap = a, b }(logQueryRetryInitial, logQueryRetryCap)
	logQueryRetryInitial, logQueryRetryCap = time.Hour, time.Hour // no re-open while this test asserts
	var mu sync.Mutex
	var lines []string
	var asked []time.Duration
	checks := 0
	var checkErr error
	conn := &fakeQueryConn{}
	tick := make(chan time.Time)
	g := newLogQueryGate("user:usr_gate",
		func(context.Context) (logQueryConn, error) { return conn, nil },
		func(context.Context, logQueryConn) error { mu.Lock(); defer mu.Unlock(); checks++; return checkErr },
		func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	g.after = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		asked = append(asked, d)
		mu.Unlock()
		if d == time.Hour {
			return nil // the backoff: never fires here
		}
		return tick
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if cond() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	serving := func() bool { _, err := g.Query(context.Background(), "SELECT 1", 1, 1); return err == nil }
	sendTick := func() {
		t.Helper()
		select {
		case tick <- time.Now():
		case <-time.After(5 * time.Second):
			t.Fatalf("the serving gate never waited on its re-check clock")
		}
	}
	nChecks := func() int { mu.Lock(); defer mu.Unlock(); return checks }
	waitFor("the gate to serve", serving)
	if n := nChecks(); n != 0 {
		t.Fatalf("%d re-check(s) before any tick", n)
	}
	sendTick()
	waitFor("the first re-check", func() bool { return nChecks() == 1 })
	if !serving() || conn.isClosed() {
		t.Fatalf("a PASSING re-check closed the gate")
	}
	mu.Lock()
	checkErr = errors.New("no privilege on any relation but SELECT on the two views")
	mu.Unlock()
	sendTick()
	waitFor("the failing re-check to close the gate", func() bool { return !serving() })
	_, err := g.Query(context.Background(), "SELECT 1", 1, 1)
	var down *transcript.QueryUnavailable
	if !errors.As(err, &down) || !strings.Contains(down.Reason, "re-verification while serving failed") ||
		!strings.Contains(down.Reason, "no privilege on any relation") {
		t.Errorf("after a failing re-check Query answered %v, want QueryUnavailable naming the re-check and its reason", err)
	}
	if !conn.isClosed() {
		t.Errorf("the querier that failed its re-check was not closed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 2 || !strings.Contains(lines[0], "AVAILABLE") || !strings.Contains(lines[1], "UNAVAILABLE") {
		t.Errorf("logged %q, want one AVAILABLE then one UNAVAILABLE line", lines)
	}
	for _, d := range asked {
		if d != time.Hour && d != 60*time.Second {
			t.Errorf("the serving gate asked its clock for %s, want the 60 s re-check", d)
		}
	}
}

// TestAQueryThatOutlivesItsQuerierDoesNotSpeakForTheGate — #328 audit round 2: a statement in flight on a
// querier that a failing re-check has just CLOSED fails ("sql: database is closed"). That failure must not
// overwrite the re-check's reason, and must not leave a stale wake (which made the next querier reconnect
// for nothing). POSITIVE CONTROL: the same failure on the querier that IS serving does close the gate and
// wake the loop — so the compare is what decides, not a dropped failure path.
func TestAQueryThatOutlivesItsQuerierDoesNotSpeakForTheGate(t *testing.T) {
	defer func(a, b time.Duration) { logQueryRetryInitial, logQueryRetryCap = a, b }(logQueryRetryInitial, logQueryRetryCap)
	logQueryRetryInitial, logQueryRetryCap = time.Hour, time.Hour
	release, entered := make(chan struct{}), make(chan struct{}, 1)
	conn := &fakeQueryConn{}
	conn.query = func(context.Context) (transcript.QueryAnswer, error) {
		entered <- struct{}{}
		<-release
		return transcript.QueryAnswer{}, errors.New("sql: database is closed")
	}
	tick := make(chan time.Time)
	g := newLogQueryGate("user:usr_gate", func(context.Context) (logQueryConn, error) { return conn, nil },
		func(context.Context, logQueryConn) error { return errors.New("no privilege on any relation") }, func(string) {})
	g.after = func(d time.Duration) <-chan time.Time {
		if d == time.Hour {
			return nil
		}
		return tick
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		g.mu.Lock()
		up := g.q != nil
		g.mu.Unlock()
		if up {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the gate never served")
		}
	}
	queried := make(chan error, 1)
	go func() { _, err := g.Query(context.Background(), "SELECT 1", 1, 1); queried <- err }()
	<-entered
	select {
	case tick <- time.Now():
	case <-time.After(5 * time.Second):
		t.Fatal("the serving gate never waited on its re-check clock")
	}
	for deadline := time.Now().Add(5 * time.Second); !conn.isClosed(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the failing re-check never closed the querier")
		}
	}
	close(release)
	<-queried
	if r := g.state(); !strings.Contains(r, "re-verification while serving failed") {
		t.Errorf("a query on the CLOSED querier overwrote the gate's reason: %q", r)
	}
	if n := len(g.failed); n != 0 {
		t.Errorf("a query on the CLOSED querier left %d stale wake(s)", n)
	}
	// POSITIVE CONTROL, on a gate whose serving querier is the one that fails.
	live := &fakeQueryConn{query: func(context.Context) (transcript.QueryAnswer, error) {
		return transcript.QueryAnswer{}, errors.New("connection reset")
	}}
	g2 := newLogQueryGate("user:usr_gate", nil, nil, func(string) {})
	g2.set(live, "served")
	if _, err := g2.Query(context.Background(), "SELECT 1", 1, 1); err == nil || !strings.Contains(g2.state(), "connection reset") || len(g2.failed) != 1 {
		t.Errorf("POSITIVE CONTROL: the SERVING querier's failure: err %v, reason %q, wakes %d; want closed, reason, one wake",
			err, g2.state(), len(g2.failed))
	}
}

// TestTheAvailableLabelIsBounded — #328 audit round 2: the AVAILABLE line's server read (`queryWhere`) ran
// on the loop's unbounded context, so a connect that hung there stalled the gate until TCP gave up. It is
// bounded by [logQueryLabelTimeout] now: a querier whose identity read never answers still comes up,
// labelled "unidentified", within that bound.
func TestTheAvailableLabelIsBounded(t *testing.T) {
	defer func(d time.Duration) { logQueryLabelTimeout = d }(logQueryLabelTimeout)
	logQueryLabelTimeout = 20 * time.Millisecond
	conn := &fakeQueryConn{identity: func(ctx context.Context) (pgstore.ServerIdentity, error) {
		<-ctx.Done()
		return pgstore.ServerIdentity{}, ctx.Err()
	}}
	var mu sync.Mutex
	var lines []string
	g := newLogQueryGate("user:usr_gate", func(context.Context) (logQueryConn, error) { return conn, nil },
		func(context.Context, logQueryConn) error { return nil }, func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	g.after = func(time.Duration) <-chan time.Time { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		mu.Lock()
		got := slices.Clone(lines)
		mu.Unlock()
		if len(got) == 1 && strings.Contains(got[0], "AVAILABLE") && strings.Contains(got[0], "on an unidentified server") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a hanging identity read: logged %q after 3 s, want the AVAILABLE line labelled unidentified", got)
		}
	}
}
