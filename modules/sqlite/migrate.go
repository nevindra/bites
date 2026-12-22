package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"strings"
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
// longer than a statement may wait. See migrateStep for what a version runs under.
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
// On a pool the version runs on the writer with foreign keys off (withoutForeignKeys) and is held
// to them by PRAGMA foreign_key_check before it commits. On a transaction, which only a test
// gives, SQLite cannot turn them off, so they stay on.
func migrateStep(ctx context.Context, db DB, s migrate.Set) (done bool, err error) {
	base, wrap := unwrap(db)
	p, ok := base.(*Pool)
	if !ok {
		return applyStep(ctx, db, s, func(tx Tx) Tx { return tx }, nil)
	}
	err = p.withoutForeignKeys(ctx, func(c *sql.Conn) error {
		done, err = applyStep(ctx, c, s, wrap, func() error {
			return c.Raw(func(dc any) error { return dc.(*conn).checkForeignKeys(ctx) })
		})
		return err
	})
	return done, err
}

// withoutForeignKeys runs fn on the pool's writer connection, whose turn it holds, with foreign
// keys off, so that dropping a table a version rebuilds does not fire the ON DELETE of the tables
// that refer to it. SQLite ignores the pragma inside a transaction, so it is set here, before the
// version's BEGIN. They are turned on again however fn ends: an error, a panic or a ctx that
// ended. A connection on which that cannot be done is discarded, and the next one is opened with
// them on.
func (p *Pool) withoutForeignKeys(ctx context.Context, fn func(c *sql.Conn) error) error {
	turn, err := p.gate.take(ctx)
	if err != nil {
		return translate(err, "migrate", "BEGIN")
	}
	defer p.gate.done(turn)
	c, err := p.db.Conn(ctx)
	if err != nil {
		return translate(err, "migrate", "")
	}
	defer c.Close()
	defer c.Raw(func(dc any) error {
		if dc.(*conn).setForeignKeys(context.WithoutCancel(ctx), true) != nil {
			return driver.ErrBadConn
		}
		return nil
	})
	if err := c.Raw(func(dc any) error { return dc.(*conn).setForeignKeys(ctx, false) }); err != nil {
		return translate(err, "migrate", "")
	}
	return fn(c)
}

// applyStep is migrateStep's transaction on db. check, when it is not nil, runs after the
// version's SQL and refuses the commit.
func applyStep(ctx context.Context, db DB, s migrate.Set, wrap func(Tx) Tx, check func() error) (done bool, err error) {
	var applied int
	err = WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		tx = wrap(tx)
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
		if err := cmp.Or(m.Check(), refuseVersion(m.SQL)); err != nil {
			return fmt.Errorf("sqlite: migrate: set %q version %d was not run, and the versions before it stay applied: %w", s.Name, m.Version, err)
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("sqlite: migrate: set %q version %d failed and was rolled back, and the versions before it stay applied: %w", s.Name, m.Version, translate(err, "migration", ""))
		}
		if _, err := tx.ExecContext(ctx, qRecord, s.Name, m.Version, m.Checksum()); err != nil {
			return fmt.Errorf("sqlite: migrate: set %q version %d: recording it: %w", s.Name, m.Version, err)
		}
		if check != nil {
			if err := check(); err != nil {
				return fmt.Errorf("sqlite: migrate: set %q version %d failed and was rolled back, and the versions before it stay applied: %w", s.Name, m.Version, err)
			}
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

var foreignKeysPragma = regexp.MustCompile(`(?i)\bpragma\s+(?:[\w"\[\]` + "`" + `]+\s*\.\s*)?["\[` + "`" + `]?foreign_keys\b`)

// refuseVersion refuses the SQL of a version that asks for what the module does itself, which
// would otherwise be ignored without a word. It is asked of a version that is about to run, never
// of an applied one, whose SQL cannot change.
func refuseVersion(text string) error {
	code, comments := splitComments(text)
	if foreignKeysPragma.MatchString(code) {
		return errors.New("it holds PRAGMA foreign_keys, which SQLite ignores inside the version's transaction: remove the PRAGMA foreign_keys statement; Pool.Migrate turns foreign keys off while a version runs, refuses one that leaves a row referring to nothing (PRAGMA foreign_key_check) and turns them on again")
	}
	for _, c := range comments {
		if strings.HasPrefix(strings.TrimSpace(c), "bites:no-transaction") {
			return errors.New("it holds -- bites:no-transaction, which is a directive of pg/migrate: a version on SQLite always runs in one transaction, so remove the -- bites:no-transaction line")
		}
	}
	return nil
}

// splitComments is text with its comments and string literals blanked, and the text of its --
// comments. Quoted names are kept: they are code.
func splitComments(text string) (code string, comments []string) {
	var b strings.Builder
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case strings.HasPrefix(text[i:], "--"):
			n := until(text[i:], "\n")
			comments = append(comments, text[i+2:i+n])
			b.WriteByte(' ')
			i += n
		case strings.HasPrefix(text[i:], "/*"):
			b.WriteByte(' ')
			i += 2 + until(text[i+2:], "*/")
		case c == '\'':
			b.WriteByte(' ')
			i += 1 + until(text[i+1:], "'") // a doubled quote is two literals side by side
		case c == '"' || c == '`' || c == '[':
			end := string(c)
			if c == '[' {
				end = "]"
			}
			n := 1 + until(text[i+1:], end)
			b.WriteString(text[i : i+n])
			i += n
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), comments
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
