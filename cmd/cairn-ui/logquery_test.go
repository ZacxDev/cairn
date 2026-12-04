package main

import (
	"context"
	"errors"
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
	g := newLogQueryGate("user:usr_gate", func(context.Context) (*pgstore.LogQuerier, error) {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts > 20 {
			reason = "the role has not replicated"
		}
		return nil, errors.New(reason)
	}, func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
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
