package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
)

const (
	qMigrationsTable = `CREATE TABLE IF NOT EXISTS ` + migrate.Table + ` (
	set_name   TEXT NOT NULL,
	version    INTEGER NOT NULL,
	checksum   TEXT NOT NULL,
	applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	PRIMARY KEY (set_name, version)
) STRICT`
	qHasTable = `SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = $1`
	qApplied  = `SELECT version, checksum FROM ` + migrate.Table + ` WHERE set_name = $1 ORDER BY version`
	qRecord   = `INSERT INTO ` + migrate.Table + ` (set_name, version, checksum) VALUES ($1, $2, $3)`
)

// runMigrations applies, set by set in the order given, every migration of sets the database has
// not recorded (the rule of Pool.Migrate). A set with every version recorded is found so by a read
// (upToDate), with no write lock and nothing written. Each version is one sqlite.WithTx: IMMEDIATE on a pool, so
// a second process waits at its BEGIN and then finds the version applied; a savepoint when db is
// a transaction (sqlitetest.Migrate on the transaction of sqlitetest.Begin). A BEGIN that waited
// past the busy timeout is tried again until ctx ends, since another process's migration can take
// longer than a statement may wait.
func runMigrations(ctx context.Context, db DB, sets []migrate.Set) error {
	seen := map[string]bool{}
	for _, s := range sets {
		if err := s.Check(); err != nil {
			return fmt.Errorf("sqlite: migrate: %w", err)
		}
		if seen[s.Name] {
			return fmt.Errorf("sqlite: migrate: two sets are named %q; each set's name is the key of its versions, so give each owner of tables a name of its own", s.Name)
		}
		seen[s.Name] = true
	}
	ok, err := upToDate(ctx, db, sets)
	if err != nil || ok {
		return err
	}
	for _, s := range sets {
		for {
			done, err := migrateStep(ctx, db, s)
			if errors.Is(err, ErrContention) {
				select {
				case <-ctx.Done():
					return fmt.Errorf("sqlite: migrate: set %q: waiting for another process's migration: %w", s.Name, errors.Join(ctx.Err(), err))
				case <-time.After(50 * time.Millisecond):
					continue
				}
			}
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

// upToDate reports whether every version of every set is recorded, reading without the write lock,
// so a database that needs nothing is not waited for behind a writer and is not written to. Every
// set's recorded checksums are verified before returning, so a tampered migration or missing version
// in any set is reported immediately without taking a write lock or applying an earlier set.
func upToDate(ctx context.Context, db DB, sets []migrate.Set) (bool, error) {
	var tables int
	if err := db.QueryRowContext(ctx, qHasTable, migrate.Table).Scan(&tables); err != nil {
		if errors.Is(translate(err, "migrate", ""), ErrContention) {
			return false, nil
		}
		return false, fmt.Errorf("sqlite: migrate: looking for %s: %w", migrate.Table, err)
	}
	if tables == 0 {
		return false, nil
	}
	allUpToDate := true
	type newerSet struct {
		s  migrate.Set
		at int
	}
	var newer []newerSet
	for _, s := range sets {
		at, err := appliedVersion(ctx, db, s)
		if err != nil {
			if errors.Is(translate(err, "migrate", ""), ErrContention) {
				return false, nil
			}
			return false, err
		}
		if at < s.Version() {
			allUpToDate = false
			continue
		}
		if at > s.Version() {
			newer = append(newer, newerSet{s: s, at: at})
		}
	}
	if !allUpToDate {
		return false, nil
	}
	for _, n := range newer {
		noteNewer(ctx, n.s, n.at)
	}
	return true, nil
}

// noteNewer logs a database that is past what this code knows of the set.
func noteNewer(ctx context.Context, s migrate.Set, at int) {
	if at > s.Version() {
		bites.Logger(ctx).Info("sqlite: migrate: the database is at a higher version of the set than this code (an older binary?), so nothing is applied", "set", s.Name, "database", at, "code", s.Version())
	}
}

// migrateStep applies the next version of s in one transaction; done is true when there is none.
func migrateStep(ctx context.Context, db DB, s migrate.Set) (done bool, err error) {
	var applied int
	err = WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		if _, err := tx.ExecContext(ctx, qMigrationsTable); err != nil {
			return fmt.Errorf("sqlite: migrate: creating %s: %w", migrate.Table, err)
		}
		at, err := appliedVersion(ctx, tx, s)
		if err != nil {
			return err
		}
		if at >= s.Version() {
			noteNewer(ctx, s, at)
			done = true
			return nil
		}
		m := s.Migrations[at]
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("sqlite: migrate: set %q version %d failed and was rolled back, and the versions before it stay applied: %w", s.Name, m.Version, translate(err, "migration", ""))
		}
		if _, err := tx.ExecContext(ctx, qRecord, s.Name, m.Version, m.Checksum()); err != nil {
			return fmt.Errorf("sqlite: migrate: set %q version %d: recording it: %w", s.Name, m.Version, err)
		}
		applied = m.Version
		done = m.Version == s.Version()
		return nil
	})
	if err != nil {
		return false, err
	}
	if applied > 0 {
		bites.Logger(ctx).Info("sqlite: migrate: applied", "set", s.Name, "version", applied)
	}
	return done, nil
}

// appliedVersion reads the versions of s the database has recorded, checks their checksums against
// s, and returns the highest.
func appliedVersion(ctx context.Context, tx DB, s migrate.Set) (int, error) {
	rows, err := tx.QueryContext(ctx, qApplied, s.Name)
	if err != nil {
		return 0, fmt.Errorf("sqlite: migrate: set %q: reading %s: %w", s.Name, migrate.Table, err)
	}
	defer rows.Close()
	at := 0
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return 0, fmt.Errorf("sqlite: migrate: set %q: %w", s.Name, err)
		}
		if v != at+1 {
			return 0, fmt.Errorf("sqlite: migrate: set %q: %s records version %d after version %d; a version was deleted from it by hand, so put its row back", s.Name, migrate.Table, v, at)
		}
		if v <= s.Version() && !s.Migrations[v-1].Matches(sum) {
			return 0, fmt.Errorf("sqlite: migrate: set %q: version %d was changed after it was applied (its checksum is %s in %s and %s in the code): a migration that was applied never changes, so bring its SQL back and add the change as version %d", s.Name, v, sum, migrate.Table, s.Migrations[v-1].Checksum(), s.Version()+1)
		}
		at = v
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("sqlite: migrate: set %q: %w", s.Name, err)
	}
	return at, nil
}
