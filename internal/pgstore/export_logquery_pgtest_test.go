//go:build pgtest

// This file exports the SQL route's executor LAYERS into the package, for the escape battery
// (`logquery_pgtest_test.go`). Package `pgstore` for the reason `export_pgtest_test.go` gives: production
// has no way to build a weakened executor, because no shipped file can name one.
package pgstore

import (
	"context"
	"database/sql"
	"time"
)

// LogQueryGuardsForTest names the executor's own layers ([queryGuards]).
type LogQueryGuardsForTest struct {
	Wrap, Prepared, ReadOnly, Rollback, Timeout bool
}

// AllLogQueryGuardsForTest is what production runs.
var AllLogQueryGuardsForTest = LogQueryGuardsForTest{Wrap: allGuards.wrap, Prepared: allGuards.prepared,
	ReadOnly: allGuards.readOnly, Rollback: allGuards.rollback, Timeout: allGuards.timeout}

// LogQuerierForTest is a [LogQuerier] over ANY pool with the layers `g` — the weakened executor. It does
// NOT verify the role: a weakened role is the point.
func LogQuerierForTest(pool *sql.DB, owner string, g LogQueryGuardsForTest) *LogQuerier {
	return &LogQuerier{db: pool, owner: owner, guards: queryGuards{wrap: g.Wrap, prepared: g.Prepared, readOnly: g.ReadOnly,
		rollback: g.Rollback, timeout: g.Timeout}}
}

// SetLogQueryTimeoutForTest shortens the per-transaction statement timeout; the returned func restores it.
func SetLogQueryTimeoutForTest(d time.Duration) func() {
	old := logQueryTimeout
	logQueryTimeout = d
	return func() { logQueryTimeout = old }
}

// SetLogQueryScanCostLimitForTest sets the limit [OpenLogQuery] gives a querier; the returned func restores it.
func SetLogQueryScanCostLimitForTest(limit float64) func() {
	old := logQueryScanCostLimit
	logQueryScanCostLimit = limit
	return func() { logQueryScanCostLimit = old }
}

// LogQueryLeakproofFunctionsForTest is the list provisioning marks LEAKPROOF.
func LogQueryLeakproofFunctionsForTest() []string {
	return append([]string(nil), logQueryLeakproofFunctions...)
}

// LogQueryDeniedFunctionsForTest is the deny list.
func LogQueryDeniedFunctionsForTest() []string {
	return append([]string(nil), logQueryDeniedFunctions...)
}

// LogQueryPool is the querier's pool, so a test can read the production pool's settings back.
func (q *LogQuerier) LogQueryPool() *sql.DB { return q.db }

// OpenWithoutMigratingForTest is a [DB] over `dsn` with no schema applied — a login that may not be
// able to apply it, which is the point of the test that uses it.
func OpenWithoutMigratingForTest(ctx context.Context, dsn string) (*DB, error) {
	pool, err := sql.Open(DriverName, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.PingContext(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{sql: pool}, nil
}

// GuardsForTest is the querier's executor layers.
func (q *LogQuerier) GuardsForTest() LogQueryGuardsForTest {
	return LogQueryGuardsForTest{Wrap: q.guards.wrap, Prepared: q.guards.prepared, ReadOnly: q.guards.readOnly,
		Rollback: q.guards.rollback, Timeout: q.guards.timeout}
}
