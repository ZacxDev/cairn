package pgstore

import (
	"context"
	"database/sql"
	"fmt"
)

// Migration is one ordered, irreversible schema step.
//
// 🔴 A LIST RATHER THAN `CREATE TABLE IF NOT EXISTS` EVERYWHERE, AND THE DIFFERENCE IS
// THE SECOND CHANGE RATHER THAN THE FIRST. Idempotent `IF NOT EXISTS` statements are
// indistinguishable from a version ledger while there is exactly one of them; they stop
// being equivalent the moment a column has to be ADDED, because "if not exists" has no
// reading for a table that exists in the wrong shape. Starting with the ledger costs a
// table now and is the only way the second migration is a routine edit.
//
// ⚠ NO `Down`. A rollback that drops a table holding live sessions signs everybody out
// and a table holding invites voids every outstanding one; a rollback that does nothing
// is the honest answer, and a `Down` field nobody could safely call would read as a
// capability this package has.
type Migration struct {
	// Version is the ledger key, strictly increasing and never reused.
	Version int
	// Name is for the operator reading `schema_migrations`, never for control flow.
	Name string
	// Statements run in ONE transaction with the ledger insert, so a partially applied
	// migration cannot be recorded as applied.
	Statements []string
}

// migrations is the whole ordered schema history.
//
// 🔴 APPEND ONLY, AND NEVER EDIT AN APPLIED ROW. Editing version 1 changes what a fresh
// database gets while every existing one keeps what version 1 used to say, which is two
// schemas answering to one version number — the divergence is silent and shows up as a
// query failing on one deployment and not another.
var migrations = []Migration{
	{
		Version: 1,
		Name:    "sessions-and-invites",
		Statements: []string{
			// 🔴 `digest` IS THE PRIMARY KEY AND THE ID IS NOWHERE IN THIS TABLE. See the
			// package doc: a session table holding ids is a set of bearer credentials.
			//
			// ⚠ `kind` AND `principal` ARE A REFERENCE, NOT A SNAPSHOT OF AUTHORITY —
			// `identity.Session`'s own comment records why, and it is the reason there is
			// no verbs column here: authority is re-resolved through `control.Resolve` on
			// every request, so a grant revoked while a session is open takes effect on
			// the next request. A column caching it would be a second, stale answer.
			`CREATE TABLE IF NOT EXISTS sessions (
				digest     TEXT        PRIMARY KEY,
				kind       TEXT        NOT NULL,
				principal  TEXT        NOT NULL,
				issued_at  TIMESTAMPTZ NOT NULL,
				expires_at TIMESTAMPTZ NOT NULL
			)`,
			// The prune path deletes by expiry; without this it is a sequential scan of
			// every live session on every write.
			`CREATE INDEX IF NOT EXISTS sessions_expires_at_idx ON sessions (expires_at)`,

			// 🔴 AN INVITE IS A BEARER CAPABILITY, SO THE SAME RULE: the digest is the
			// key and the token is not stored. Anyone who can read this table can see
			// that an invite EXISTS and what it confers, and cannot redeem it.
			//
			// 🔴 `redeemed_at` IS NULLABLE AND THE ROW IS NEVER DELETED ON REDEMPTION.
			// A redeemed invite must stay readable: it is the only record on this side
			// of the system saying which invite produced which membership, and the
			// `member-set` record the redemption writes to the control journal carries
			// the inviter as its actor but not the invite's id. Deleting the row would
			// also make a replayed link indistinguishable from an unknown one, and
			// those are different answers to a person who clicked twice.
			`CREATE TABLE IF NOT EXISTS invites (
				digest      TEXT        PRIMARY KEY,
				project_id  TEXT        NOT NULL,
				role        TEXT        NOT NULL,
				inviter     TEXT        NOT NULL,
				created_at  TIMESTAMPTZ NOT NULL,
				expires_at  TIMESTAMPTZ NOT NULL,
				revoked_at  TIMESTAMPTZ,
				redeemed_at TIMESTAMPTZ,
				redeemed_by TEXT
			)`,
			// The mint page lists a project's outstanding invites.
			`CREATE INDEX IF NOT EXISTS invites_project_id_idx ON invites (project_id)`,
		},
	},
	{
		// 🔴 THE TEAM LINK: A SIBLING OF `invites`, NOT AN `ALTER` OF IT. See
		// `internal/invite/teamlink.go` for why widening the one-project, single-use table
		// would change what every guard over it means. Version 1's statements are not
		// touched — the APPEND ONLY rule above.
		Version: 2,
		Name:    "team-links",
		Statements: []string{
			// 🔴 DIGEST-KEYED, TOKEN-FREE: `invites`' rule. `redemptions` IS THE COUNT THE
			// ATOMIC SINGLE-USE GUARD READS, and the CHECK constraint is that guard stated a
			// second time BY THE DATABASE: a single-use row can never record a second
			// redemption even if the conditional `UPDATE` in `RedeemLink` were edited wrong.
			`CREATE TABLE IF NOT EXISTS team_links (
				digest      TEXT        PRIMARY KEY,
				role        TEXT        NOT NULL,
				inviter     TEXT        NOT NULL,
				reusable    BOOLEAN     NOT NULL,
				created_at  TIMESTAMPTZ NOT NULL,
				expires_at  TIMESTAMPTZ NOT NULL,
				revoked_at  TIMESTAMPTZ,
				redemptions INTEGER     NOT NULL DEFAULT 0,
				CONSTRAINT team_links_redemptions_nonnegative CHECK (redemptions >= 0),
				CONSTRAINT team_links_single_use CHECK (reusable OR redemptions <= 1)
			)`,
			// The Team page lists the caller's own links.
			`CREATE INDEX IF NOT EXISTS team_links_inviter_idx ON team_links (inviter)`,
			// One row per target. The kind is CHECKed so a target the consumer cannot
			// interpret can never be stored — it would be a target a redemption skips.
			`CREATE TABLE IF NOT EXISTS team_link_targets (
				digest    TEXT NOT NULL REFERENCES team_links (digest),
				kind      TEXT NOT NULL CHECK (kind IN ('project', 'scope')),
				target_id TEXT NOT NULL,
				PRIMARY KEY (digest, kind, target_id)
			)`,
			// 🔴 THE PER-REDEMPTION AUDIT RECORD. One row per redemption, keyed by the
			// count it produced, so a reusable link's every join — and every principal it
			// CREATED — is a row an operator can read.
			`CREATE TABLE IF NOT EXISTS team_link_redemptions (
				digest      TEXT        NOT NULL REFERENCES team_links (digest),
				seq         INTEGER     NOT NULL,
				redeemed_by TEXT        NOT NULL,
				redeemed_at TIMESTAMPTZ NOT NULL,
				provisioned BOOLEAN     NOT NULL,
				-- 🔴 FALSE until the authority write the row stands for succeeded;
				-- see invite.LinkRedemption.Confirmed. (Version 2 had never been applied
				-- outside a test when this column was added, so it is edited in place
				-- rather than appended as version 3.)
				confirmed   BOOLEAN     NOT NULL DEFAULT FALSE,
				PRIMARY KEY (digest, seq)
			)`,
		},
	},
	{
		// 🔴 SCOPE MAIL ("memos"), S1 of `claudedocs/plan-cairn-scope-mail.md`, decision 2.
		// A NEW version, never an edit of 1 or 2 — version 2's one in-place edit was licensed
		// only because it had never been applied outside a test, and version 3 gets no such
		// exemption once it ships. ⚠ It makes a `cairn-ui` ROLLBACK refuse to start until the
		// recipe on `refuseFromTheFuture` is run.
		Version: 3,
		Name:    "memos",
		Statements: []string{
			// 🔴 NO `DEFAULT now()` ON ANY TIMESTAMP. Every time is written from the store's
			// injectable clock (`DB.now`), so expiry, retention and the cursor window are
			// testable without sleeping — and `now()` in SQL is the TRANSACTION START, the very
			// trap the client's cursor margin has to cover (decision 6).
			//
			// The two CHECKs state decision 10's retraction rule a second time, BY THE DATABASE:
			// a retracted row holds no subject or body, and a live one holds both — so an
			// `UPDATE` in `Retract` edited to keep the text fails rather than storing it.
			`CREATE TABLE IF NOT EXISTS memos (
				id                     BIGSERIAL   PRIMARY KEY,
				scope_name             TEXT        NOT NULL,
				sender_kind            TEXT        NOT NULL,
				sender_id              TEXT        NOT NULL,
				sender_credential_id   TEXT,
				sender_display_at_send TEXT        NOT NULL,
				subject                TEXT,
				body                   TEXT,
				created_at             TIMESTAMPTZ NOT NULL,
				expires_at             TIMESTAMPTZ NOT NULL,
				retracted_at           TIMESTAMPTZ,
				CONSTRAINT memos_retracted_holds_no_text CHECK (retracted_at IS NULL OR (subject IS NULL AND body IS NULL)),
				CONSTRAINT memos_live_holds_its_text CHECK (retracted_at IS NOT NULL OR (subject IS NOT NULL AND body IS NOT NULL))
			)`,
			// Delivery and the quota read a scope by time.
			`CREATE INDEX IF NOT EXISTS memos_scope_created_idx ON memos (scope_name, created_at)`,
			// The retention prune deletes by expiry on every send.
			`CREATE INDEX IF NOT EXISTS memos_expires_at_idx ON memos (expires_at)`,
			// 🔴 THE AUDIT, AND IT HAS NO FOREIGN KEY TO `memos`, DELIBERATELY: pruning a memo
			// row must neither CASCADE into its events nor be BLOCKED by them (a `NO ACTION` key
			// would block it). Append-only is a BEHAVIOUR, tested as one — prune, then count the
			// events (`TestPruneDeletesTheRowAndKeepsItsEvents`) — not a grep.
			`CREATE TABLE IF NOT EXISTS memo_events (
				memo_id             BIGINT      NOT NULL,
				seq                 INTEGER     NOT NULL,
				kind                TEXT        NOT NULL CHECK (kind IN ('sent', 'retracted')),
				actor_kind          TEXT        NOT NULL,
				actor_id            TEXT        NOT NULL,
				actor_credential_id TEXT,
				actor_display       TEXT        NOT NULL,
				at                  TIMESTAMPTZ NOT NULL,
				PRIMARY KEY (memo_id, seq)
			)`,
		},
	},
	{
		// 🔴 THE L2 SQL ROUTE'S VIEWS (`log_sessions`, `log_units`, `logquery.go`) DEPEND ON THESE
		// TABLES' COLUMNS and are NOT a migration (the operator mode creates them): a later migration that
		// drops or retypes a column they read fails until they are dropped, and must say so — drop them
		// first, then re-run `cairn-ui -provision-log-query-role`, which drops and recreates them.
		//
		// 🔴 THE L2 TRANSCRIPT INDEX (Phase 1 of `claudedocs/plan-cairn-v1-event-log.md`, §3.1):
		// [TranscriptIndex]'s three tables. DERIVED from the transcript archive and rebuildable from it
		// — the indexer's backfill is the live path from each stream's cursor — so a rollback that
		// drops them loses nothing the archive does not hold. Rollback recipe: [refuseFromTheFuture].
		Version: 4,
		Name:    "transcript-index",
		Statements: []string{
			// One row per indexed SESSION. `owner` is the uploader as the archive's `meta.json` spells
			// it (`<kind>:<id>`) and is what the owner prefilter selects by; the content verdict is
			// still `transcript.Store.View`, asked of every session a hit names.
			`CREATE TABLE IF NOT EXISTS transcript_sessions (
				root         TEXT        PRIMARY KEY,
				owner        TEXT        NOT NULL,
				host         TEXT        NOT NULL,
				runtime      TEXT        NOT NULL,
				cwd          TEXT        NOT NULL DEFAULT '',
				first_prompt TEXT        NOT NULL DEFAULT '',
				first_at     TIMESTAMPTZ,
				last_at      TIMESTAMPTZ
			)`,
			`CREATE INDEX IF NOT EXISTS transcript_sessions_owner_last_idx ON transcript_sessions (owner, last_at DESC)`,
			// One row per indexed UNIT (the ONE classifier's unit, not a record).
			//
			// 🔴 THE CLASS CHECK IS OPERATOR DECISION Q3 STATED A SECOND TIME, BY THE DATABASE:
			// `thinking`, `bookkeeping`, `duplicate`, `runtime`, `binary`, `child-link` and `unknown`
			// cannot be stored at all, so an indexer edited to index thinking fails its write rather
			// than making it searchable.
			//
			// 🔴 ONE TEXT-SEARCH CONFIGURATION, `english`, AND A SECOND WAS MEASURED AND DROPPED. The
			// plan proposed `english` + `simple`; on a stratified random sample of a real archive (150
			// sessions, 0.40 GB gz) the pair cost 2.75x the archive's gz bytes — about 28 GB for a
			// 10 GB archive — and `english` alone was 0.57 of that with the SAME top-10 hit sets on
			// every one of 15 sampled queries (`simple` alone agreed on 5 of 15). Both share one
			// parser, so an identifier tokenises the same way; what `english` gives up is a
			// stopword-only query. Generated, so no writer can store a vector that disagrees with its
			// text. (Version 4 had never been applied outside a test when this was edited.)
			`CREATE TABLE IF NOT EXISTS transcript_units (
				root       TEXT        NOT NULL REFERENCES transcript_sessions (root) ON DELETE CASCADE,
				stream     TEXT        NOT NULL,
				ukey       TEXT        NOT NULL,
				unit       INTEGER     NOT NULL,
				seq        BIGINT      NOT NULL,
				at         TIMESTAMPTZ,
				class      TEXT        NOT NULL CHECK (class IN ('human-text', 'agent-prompt', 'assistant-text', 'tool-call', 'tool-result')),
				tool_name  TEXT        NOT NULL DEFAULT '',
				call_id    TEXT        NOT NULL DEFAULT '',
				text       TEXT        NOT NULL,
				text_bytes INTEGER     NOT NULL,
				tsv_en     TSVECTOR    GENERATED ALWAYS AS (to_tsvector('english'::regconfig, text)) STORED,
				PRIMARY KEY (root, stream, ukey, unit)
			)`,
			`CREATE INDEX IF NOT EXISTS transcript_units_tsv_en_idx ON transcript_units USING GIN (tsv_en)`,
			`CREATE INDEX IF NOT EXISTS transcript_units_root_at_idx ON transcript_units (root, at)`,
			// A Claude Code tool RESULT names only its call's id; the write resolves the call's name
			// through this.
			`CREATE INDEX IF NOT EXISTS transcript_units_call_idx ON transcript_units (root, stream, call_id) WHERE call_id <> ''`,
			// How far each stream is indexed. Written in the SAME transaction as the units, so a crash
			// re-indexes a suffix rather than leaving a gap.
			`CREATE TABLE IF NOT EXISTS transcript_index_cursors (
				root    TEXT   NOT NULL REFERENCES transcript_sessions (root) ON DELETE CASCADE,
				stream  TEXT   NOT NULL,
				through BIGINT NOT NULL,
				PRIMARY KEY (root, stream)
			)`,
		},
	},
	{
		// 🔴 THE REPO SCOPE IS PER RECORD (operator decision on cairn#329): `cairn log`'s `cwd_under` and
		// `cwd` filter a search's hits by the HIT RECORD's own directory, and a list's sessions by whether
		// ANY of their records is in scope. Version 4 kept one cwd per session — the first seen — so a
		// session launched in one repo that then worked in another answered the second repo's records to
		// the first.
		//
		// 🔴 IT IS A LIVE REBUILD, NOT A DOWNTIME ONE. `ADD COLUMN … DEFAULT ''` is a catalogue change
		// (no table rewrite), and the last statement ZEROES every stream's cursor, so the indexer's
		// startup backfill re-reads every stored stream and REPLACES each unit's rows by key with rows
		// that carry their directory — the same idempotent path a crash takes. Until a root is re-read,
		// its units carry `cwd = ''`, which NO directory filter keeps: the scoped search FAILS CLOSED
		// (answers less) and `--all-repos` answers everything as before. Progress, on the primary:
		//   SELECT count(*) FILTER (WHERE cwd = '') AS pending, count(*) AS units FROM transcript_units;
		// `pending` falls to the units whose records name no directory at all. The views of the L2 SQL
		// route (`log_units`) name their columns, so the added one does not disturb them.
		// Rollback recipe: [refuseFromTheFuture].
		Version: 5,
		Name:    "transcript-index-record-cwd",
		Statements: []string{
			`ALTER TABLE transcript_units ADD COLUMN IF NOT EXISTS cwd TEXT NOT NULL DEFAULT ''`,
			// One row per (session, directory) its records name: what a filtered list reads, so a list
			// never scans units. A handful of rows per session.
			`CREATE TABLE IF NOT EXISTS transcript_session_cwds (
				root         TEXT        NOT NULL REFERENCES transcript_sessions (root) ON DELETE CASCADE,
				cwd          TEXT        NOT NULL,
				first_prompt TEXT        NOT NULL DEFAULT '',
				first_at     TIMESTAMPTZ,
				last_at      TIMESTAMPTZ,
				PRIMARY KEY (root, cwd)
			)`,
			// The directory in force at each cursor, so a pass resumes the carried cwd without re-reading
			// the records before it. (Version 5 had never been applied outside a test when this was added.)
			`ALTER TABLE transcript_index_cursors ADD COLUMN IF NOT EXISTS cwd TEXT NOT NULL DEFAULT ''`,
			`UPDATE transcript_index_cursors SET through = 0, cwd = ''`,
		},
	},
}

// advisoryLockKey is the `pg_advisory_lock` key the migration runner serialises on.
//
// 🔴 TWO REPLICAS STARTING TOGETHER IS THE ORDINARY CASE, NOT AN EXOTIC ONE — it is
// what a rolling deploy DOES — and two concurrent `CREATE TABLE IF NOT EXISTS` runs
// race on the ledger insert, not on the DDL. Without the lock the loser's transaction
// aborts on the primary key and the pod exits at startup, which reads as "the database
// is broken" on exactly the deploy that introduced a second replica.
//
// ⚠ THE VALUE IS ARBITRARY AND ONLY HAS TO BE STABLE. It is namespaced by nothing —
// advisory locks are per-database — so a second application sharing this database and
// picking the same number would serialise against us. That is a reason to give cairn
// its own database, which the deployment does.
const advisoryLockKey int64 = 0x6361_69726e_3031 // "cairn01" as hex-ish digits

// Migrate applies every migration this build knows that the database has not recorded.
//
// 🔴 IT APPLIES RATHER THAN VERIFIES, AND THE ALTERNATIVE WAS WEIGHED. A build that
// only CHECKED the schema would need something else to apply it — a job, a manual step —
// and the failure mode of that shape is a pod that will not start until a human
// remembers. Applying at startup means the schema is a property of the BINARY, which is
// the same reasoning that makes the version the git revision everywhere else here.
//
// 🔴 IT REFUSES A DATABASE FROM THE FUTURE. A `schema_migrations` row this build does
// not know was written by a newer build; carrying on would run a program against a
// schema it has never seen, and the failure would be a query error somewhere later
// rather than at startup. This is the same ruling `control.Event.validate`'s `default:`
// arm takes for a journal record from a newer build, and for the same reason: the
// damage from proceeding is unbounded and unlocated.
func (d *DB) Migrate(ctx context.Context) error {
	return d.migrateThrough(ctx, migrations[len(migrations)-1].Version)
}

// migrateThrough is [DB.Migrate] stopped after `through`. It exists for the UP-PATH test,
// which has to build a database at an OLD version and then migrate it, because a schema
// that only ever meets fresh databases has never been measured against the deployments
// that already exist. Production calls [DB.Migrate], which is this at the newest version.
func (d *DB) migrateThrough(ctx context.Context, through int) error {
	// 🔴 THE LOCK IS TAKEN **BEFORE** THE LEDGER IS CREATED, AND THE OTHER ORDER WAS A
	// MEASURED RACE. `CREATE TABLE IF NOT EXISTS` is NOT atomic against a concurrent
	// creator in PostgreSQL: both sessions find the table absent, both insert into the
	// catalog, and the loser gets `23505 duplicate key value violates unique constraint
	// "pg_type_typname_nsp_index"`. Measured on 18.6 before this change — 8 concurrent
	// starts against each of 5 fresh databases, **11 of 40 refused**, varying 0/8 to 6/8 by
	// round — with `pgstore: creating the migration ledger:` as the refusal. That is exactly
	// the outcome `advisoryLockKey`'s own comment says the lock exists to prevent ("the pod
	// exits at startup, which reads as 'the database is broken'"), happening one statement
	// ABOVE the lock.
	//
	// ⚠ THE LOCK NEEDS NO TABLE, which is what makes this order available at all:
	// `pg_advisory_lock` is session state in the server, not a row, so it can be taken
	// against a database with no schema whatsoever.
	//
	// 🔴 AND IT IS `ExecContext`, NOT `Exec`. The bare `Exec` took no context, so
	// `cmd/cairn-ui`'s `dbConnectTimeout` did not bound it — a server that accepted the
	// ping and then stopped answering hung startup forever, on the one statement the
	// timeout's own comment claims to cover ("⚠ IT COVERS THE MIGRATION TOO"). Every
	// statement in this function takes `ctx` now, so that sentence is true.
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pgstore: taking a connection for the migration lock: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockKey); err != nil {
		return fmt.Errorf("pgstore: taking the migration lock: %w", err)
	}
	defer conn.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, advisoryLockKey)

	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version     INTEGER     PRIMARY KEY,
		name        TEXT        NOT NULL,
		applied_at  TIMESTAMPTZ NOT NULL
	)`); err != nil {
		return fmt.Errorf("pgstore: creating the migration ledger: %w", err)
	}

	applied, err := d.appliedVersions(ctx, conn)
	if err != nil {
		return err
	}

	if err := refuseFromTheFuture(applied, knownVersions()); err != nil {
		return err
	}

	for _, m := range migrations {
		if applied[m.Version] || m.Version > through {
			continue
		}
		if err := d.applyOne(ctx, conn, m); err != nil {
			return err
		}
	}
	return nil
}

// refuseFromTheFuture is the startup refusal of a database migrated by a NEWER build, as ONE
// predicate over (applied, known) — so the rollback recipe's test can ask what an OLDER build
// (one that knows fewer versions) would decide, through the same code.
//
// # 🔴 THE ROLLBACK RECIPE, BECAUSE MIGRATION 2 MAKES THIS REFUSAL REACHABLE ON A ROLLBACK
//
// A build that knows only version 1, started against a database this build migrated to 2,
// REFUSES TO START — and on `cairn-ui` that takes sign-in down. Rolling back across version 2
// therefore needs one statement, run against the database BEFORE the old image starts:
//
//	DELETE FROM schema_migrations WHERE version = 2;
//
// The old build then finds only versions it knows and starts; it never reads the three
// `team_*` tables, so they can stay (their rows — links and their redemption log — survive).
// Re-upgrading is safe: every version-2 statement is `IF NOT EXISTS`, so the newer build
// re-applies version 2 over the tables that are still there and records it again.
// `TestTheRollbackRecipeLetsAnOlderBuildStartAndReUpgrades` measures all three steps.
//
// ⚠ A team link minted before the rollback is NOT redeemable while the old build runs: it
// does not know the tables exist, so the join path answers "not redeemable" for its token.
//
// 🔴 VERSION 3 (MEMOS) HAS THE SAME RECIPE, ONE NUMBER UP — a build that knows 1 and 2 refuses
// a database at 3. Before starting it:
//
//	DELETE FROM schema_migrations WHERE version = 3;
//
// `memos` and `memo_events` stay and are ignored by the older build; re-upgrading re-applies
// version 3's `IF NOT EXISTS` statements over them. Memos sent before the rollback are not
// served while the older build runs (it has no memo code at all), and they keep expiring.
// `TestTheMemoRollbackRecipeLetsAnOlderBuildStartAndReUpgrades` measures the three steps.
// ⚠ Rolling back PAST version 2 as well (to a build that knows only 1) needs BOTH statements,
// 3 first: an older build refuses ANY version it does not know.
//
// 🔴 VERSION 4 (THE TRANSCRIPT INDEX), THE SAME RECIPE ONE NUMBER UP:
//
//	DELETE FROM schema_migrations WHERE version = 4;
//
// The three `transcript_*` tables stay and the older build ignores them. They are DERIVED, so they
// may also be dropped — 🔴 the L2 SQL route's two VIEWS first, which depend on them and make the
// `DROP TABLE` fail while they exist (`DROP VIEW IF EXISTS log_units, log_sessions; DROP TABLE
// transcript_session_cwds, transcript_index_cursors, transcript_units, transcript_sessions` — version
// 5's `transcript_session_cwds` too, whose foreign key otherwise fails the drop; `cairn-ui
// -provision-log-query-role` recreates the views after a re-upgrade):
// re-upgrading re-creates them and the indexer's backfill refills them from the archive. ⚠ While the
// older build runs, a session deleted from the archive keeps its rows (that build has no cascade
// hook); the newer build's backfill forgets every root the archive no longer holds before it
// indexes anything.
//
// 🔴 VERSION 5 (PER-RECORD CWD), ONE NUMBER UP AGAIN — and rolling back past 4 needs 5's FIRST:
//
//	DELETE FROM schema_migrations WHERE version = 5;
//
// The older build ignores `transcript_units.cwd` (its inserts name their columns, so new rows take
// the default empty string) and `transcript_session_cwds`; its search is per SESSION again. Re-upgrading
// re-applies version 5, which zeroes the cursors once more, so the backfill re-reads everything and
// the rows the older build wrote get their directory.
func refuseFromTheFuture(applied map[int]bool, known []int) error {
	isKnown := map[int]bool{}
	for _, v := range known {
		isKnown[v] = true
	}
	for v := range applied {
		if !isKnown[v] {
			return fmt.Errorf(
				"pgstore: this database has schema version %d applied and this build knows only %v — "+
					"it was migrated by a NEWER build. Refusing to start rather than run against a schema "+
					"this binary has never seen: the failures that produces are query errors at request time, "+
					"in places nobody is looking, instead of one refusal here",
				v, known)
		}
	}
	return nil
}

func knownVersions() []int {
	out := make([]int, 0, len(migrations))
	for _, m := range migrations {
		out = append(out, m.Version)
	}
	return out
}

func (d *DB) appliedVersions(ctx context.Context, conn *sql.Conn) (map[int]bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("pgstore: reading the migration ledger: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("pgstore: reading the migration ledger: %w", err)
		}
		out[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgstore: reading the migration ledger: %w", err)
	}
	return out, nil
}

// applyOne runs one migration's statements AND its ledger insert in a single
// transaction, so "applied" and "recorded as applied" cannot come apart.
func (d *DB) applyOne(ctx context.Context, conn *sql.Conn, m Migration) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pgstore: migration %d (%s): %w", m.Version, m.Name, err)
	}
	defer tx.Rollback()

	for i, stmt := range m.Statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("pgstore: migration %d (%s) statement %d: %w", m.Version, m.Name, i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES ($1, $2, $3)`,
		m.Version, m.Name, d.now()); err != nil {
		return fmt.Errorf("pgstore: migration %d (%s) ledger insert: %w", m.Version, m.Name, err)
	}
	return tx.Commit()
}
