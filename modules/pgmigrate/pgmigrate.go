// Package pgmigrate runs the migrations of bites on Postgres (ADR 0098): the Sets of the modules
// that keep tables (pgjobs, pgsession, pgratelimit) and the application's own, read with
// migrate.FS. Each version is applied in a transaction of its own, under an advisory lock, and
// recorded in migrate.Table with its checksum, so instances that start together apply it once and
// a migration changed after it was applied is refused.
//
// An application does not call it: it gives its sets to app.Manage beside the pg.Pool, whose
// Migrate runs them through Run at start, before any Check. Run is for a program that is not an
// app, such as a migration tool a deploy runs before the instances start:
//
//	//go:embed migrations/*.sql
//	var files embed.FS
//
//	err := pgmigrate.Run(ctx, pool, migrate.FS("app", files, "migrations"))
package pgmigrate

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/migrate"
)

// DB is what Run applies migrations through: the one method it calls, Begin, since each version is
// a transaction of its own under an advisory lock (taken with pg_advisory_xact_lock, so the lock
// ends with the transaction and no pooled connection has to be held). A *pg.Pool, a
// *pgxpool.Pool, a *pgx.Conn and a pg.DB all satisfy it, so no Acquire is needed. Run takes the DB as an argument: it has no
// Options.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// lockKey is the advisory lock every Run takes, whatever its Sets: migrations of one database are
// applied one at a time.
const lockKey = "bites/pgmigrate"

const (
	qLock  = `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`
	qTable = `CREATE TABLE IF NOT EXISTS ` + migrate.Table + ` (
	set_name   text NOT NULL,
	version    integer NOT NULL,
	checksum   text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (set_name, version)
)`
	qApplied = `SELECT version, checksum FROM ` + migrate.Table + ` WHERE set_name = $1 ORDER BY version`
	qRecord  = `INSERT INTO ` + migrate.Table + ` (set_name, version, checksum) VALUES ($1, $2, $3)`
)

// Run applies, set by set in the order given, every migration of sets that the database has not
// recorded, and returns once all are applied. Each version is one transaction: it takes the
// advisory lock, reads what is recorded, applies the next version's SQL and records it, so an
// instance that waited for another's lock finds the version applied and goes on; a version that
// fails rolls back alone, and the ones before it stay applied. Each applied version is logged on
// slog.Default at Info.
//
// It returns an error, and applies nothing, for a Set that migrate.Set.Check refuses and two Sets
// of one name; it stops with an error at a recorded migration whose checksum differs from the
// Set's (a migration changed after it was applied: add a version instead), and at a migration
// that fails, naming its set and version. A Set whose recorded version is higher than its own
// (an older instance during a rolling deploy) is logged at Info and left as it is. SQL that cannot
// run in a transaction (CREATE INDEX CONCURRENTLY) fails: it is not supported.
func Run(ctx context.Context, db DB, sets ...migrate.Set) error {
	seen := map[string]bool{}
	for _, s := range sets {
		if err := s.Check(); err != nil {
			return fmt.Errorf("pgmigrate: %w", err)
		}
		if seen[s.Name] {
			return fmt.Errorf("pgmigrate: two sets are named %q; each set's name is the key of its versions, so give each owner of tables a name of its own", s.Name)
		}
		seen[s.Name] = true
	}
	for _, s := range sets {
		for {
			done, err := step(ctx, db, s)
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
	}
	return nil
}

// step applies the next version of s, under the lock; done is true when there is none.
func step(ctx context.Context, db DB, s migrate.Set) (done bool, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("pgmigrate: set %q: %w", s.Name, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, qLock, lockKey); err != nil {
		return false, fmt.Errorf("pgmigrate: set %q: taking the lock: %w", s.Name, err)
	}
	if _, err := tx.Exec(ctx, qTable); err != nil {
		return false, fmt.Errorf("pgmigrate: creating %s: %w", migrate.Table, err)
	}
	at, err := applied(ctx, tx, s)
	if err != nil {
		return false, err
	}
	if at >= s.Version() {
		if at > s.Version() {
			slog.Default().Info("pgmigrate: the database is at a higher version of the set than this code (an older instance during a rolling deploy?), so nothing is applied", "set", s.Name, "database", at, "code", s.Version())
		}
		return true, tx.Commit(ctx)
	}
	m := s.Migrations[at]
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return false, fmt.Errorf("pgmigrate: set %q version %d failed and was rolled back, and the versions before it stay applied: %w", s.Name, m.Version, err)
	}
	if _, err := tx.Exec(ctx, qRecord, s.Name, m.Version, m.Checksum()); err != nil {
		return false, fmt.Errorf("pgmigrate: set %q version %d: recording it: %w", s.Name, m.Version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("pgmigrate: set %q version %d: %w", s.Name, m.Version, err)
	}
	slog.Default().Info("pgmigrate: applied", "set", s.Name, "version", m.Version)
	return m.Version == s.Version(), nil
}

// applied reads the versions of s the database has recorded, checks their checksums against s,
// and returns the highest.
func applied(ctx context.Context, tx pgx.Tx, s migrate.Set) (int, error) {
	rows, err := tx.Query(ctx, qApplied, s.Name)
	if err != nil {
		return 0, fmt.Errorf("pgmigrate: set %q: reading %s: %w", s.Name, migrate.Table, err)
	}
	defer rows.Close()
	at := 0
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return 0, fmt.Errorf("pgmigrate: set %q: %w", s.Name, err)
		}
		if v != at+1 {
			return 0, fmt.Errorf("pgmigrate: set %q: %s records version %d after version %d; a version was deleted from it by hand, so put its row back", s.Name, migrate.Table, v, at)
		}
		if v <= s.Version() && s.Migrations[v-1].Checksum() != sum {
			return 0, fmt.Errorf("pgmigrate: set %q: version %d was changed after it was applied (its checksum is %s in %s and %s in the code): a migration that was applied never changes, so bring its SQL back and add the change as version %d", s.Name, v, sum, migrate.Table, s.Migrations[v-1].Checksum(), s.Version()+1)
		}
		at = v
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("pgmigrate: set %q: %w", s.Name, err)
	}
	return at, nil
}
