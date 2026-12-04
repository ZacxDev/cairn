package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/ZacxDev/cairn/internal/identity"
	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/worker"
)

// THE L2 SQL ROUTE'S WIRING (Phase 2 of `claudedocs/plan-cairn-v1-event-log.md`): `cairn log query`.
//
// 🔴 ONE INPUT, AND THE ROUTE DOES NOT EXIST WITHOUT IT: a libpq connection string for a DEDICATED query
// role, `$CAIRN_UI_LOG_QUERY_DSN` (or `-log-query-dsn`; prefer the environment — a flag value is in argv).
// The role does not have to exist: on start this surface PROVISIONS it through its own database
// connection (`pgstore.ProvisionLogQueryRole` — the role, its password from this DSN, its two views and
// its owner binding, idempotently), then logs in AS it and refuses to serve unless the role is what
// provisioning made it (`pgstore.VerifyLogQueryRole`). Provisioning needs the main database role to be a
// superuser.
//
// 🔴 SINGLE-USER ONLY, AS A REFUSAL TO START, NOT A SILENT OFF: the DSN set on an instance whose search
// routes are not on (no `-transcript-single-user`, no database, no transcript store) refuses. Operator
// decision Q2: shared instances never get SQL in v1. The owner the role is bound to is `-worker-owner`,
// the instance's SOLE capture owner — the only uploader its transcripts can have.

const (
	flagLogQueryDSN = "log-query-dsn"
	// EnvUILogQueryDSN is the query role's connection string. Read RAW (`rawEnvNames`) for the blank
	// policy `CAIRN_UI_DB_DSN` has, and for its reason.
	EnvUILogQueryDSN = "CAIRN_UI_LOG_QUERY_DSN"
)

// logQueryDSNDefault is `-log-query-dsn`'s default: the variable, or a refusal when it is set to a value
// that reduces to nothing (read as unset, the route would silently not exist).
func logQueryDSNDefault(get func(string) string) (string, error) {
	raw := get(EnvUILogQueryDSN)
	if raw == "" {
		return "", nil
	}
	if identity.ValueReducesToNothing(raw) {
		return "", fmt.Errorf("%s is set to a value that reduces to nothing, so this surface would read it as "+
			"UNSET and serve no SQL route while the line you wrote said otherwise. Refusing to start; give it the "+
			"query role's connection string or delete the line", EnvUILogQueryDSN)
	}
	return raw, nil
}

// openLogQuery provisions and opens the query role, or refuses. (nil, "", nil) when no DSN is configured.
// The connection string is never echoed: it carries a password.
func openLogQuery(ctx context.Context, dsn string, db *pgstore.DB, reads *transcript.Store, owner worker.Owner) (*pgstore.LogQuerier, string, error) {
	if dsn == "" {
		return nil, "", nil
	}
	switch {
	case db == nil:
		return nil, "", fmt.Errorf("$%s is set but there is no database (-db-dsn): the SQL route reads the "+
			"transcript index in it", EnvUILogQueryDSN)
	case !reads.LogEnabled():
		return nil, "", fmt.Errorf("$%s is set but this instance does not serve transcript search — it needs "+
			"-%s with a worker listener and a database. Shared (multi-user) instances never get the SQL route "+
			"(operator decision Q2)", EnvUILogQueryDSN, flagSingleUser)
	}
	role, password, err := pgstore.LogQueryDSNCredentials(dsn)
	if err != nil {
		if errors.Is(err, pgstore.ErrLogQueryCredentials) {
			return nil, "", fmt.Errorf("$%s names no user or no password; provisioning sets the role's password "+
				"from it, so it needs both", EnvUILogQueryDSN)
		}
		return nil, "", fmt.Errorf("$%s: %v", EnvUILogQueryDSN, err)
	}
	if err := pgstore.ProvisionLogQueryRole(ctx, db, role, password, owner.String()); err != nil {
		return nil, "", fmt.Errorf("provisioning the query role named by $%s failed: %v", EnvUILogQueryDSN, err)
	}
	q, err := pgstore.OpenLogQuery(ctx, dsn, owner.String())
	if err != nil {
		return nil, "", fmt.Errorf("the query role named by $%s: %v", EnvUILogQueryDSN, err)
	}
	return q, fmt.Sprintf(", transcript SQL on (query role %q, bound to %s; single-user only)", role, owner), nil
}
