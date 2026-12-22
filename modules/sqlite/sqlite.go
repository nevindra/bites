// Package sqlite reads and writes SQLite from a bites application with SQL written by hand and
// checked against the database before the first request (ADR 0122), in the names and shapes of
// modules/pg, so what an agent learned on one is right on the other. It runs on
// modernc.org/sqlite (SQLite compiled to Go, no cgo) through database/sql.
//
// The database of an application is a Pool, a Component the app starts and stops: Open makes it
// on a file, app.Manage runs the migrations through it and checks the database and every
// declaration in its Check before the app serves, and a test makes one with sqlitetest.Open:
//
//	db := sqlite.Open(cfg.DatabasePath, sqlite.Options{}) // "data/app.db"
//	app.Manage(db, migrations)                           // migrations is a migrate.FS set
//
// Every statement is a package-level declaration, so Pool.Check can prepare each one against the
// database at start and in a test, and SQLite itself reports a misspelled table or column:
//
//	var findUser = sqlite.NewQuery[User](`SELECT id, email, created_at FROM users WHERE id = $1`)
//	var users = sqlite.NewTable[User]("users")
//
//	u, err := findUser.One(ctx, h.db, id)    // no row: errors.Is(err, sqlite.ErrNotFound), a 404
//	u, err = users.Insert(ctx, h.db, u)      // a duplicate email: a *sqlite.ConstraintError, a 409
//
// The columns of a result fill the exported fields of T by name: a field's column is its name in
// snake_case (CreatedAt is created_at), or the name in its db tag. A column T has no field for, a
// field no column fills and a value that cannot be read into its field are errors that name the
// declaration, the column and the field, never skipped. A field that may be NULL is a bites.Opt.
//
// What differs from modules/pg is said on the name it touches, and is a refusal where it can be:
//
//   - SQLite has no row lock: FOR UPDATE is refused when declared, and a write is made in sqlite.WithTx,
//     which holds the database's one write lock from its BEGIN.
//   - A time is stored as text, in UTC, to the millisecond (2026-12-06T03:11:12.123Z), the form
//     strftime('%Y-%m-%dT%H:%M:%fZ','now') writes, so a time column is TEXT and sorts as time.
//   - A uuid.UUID, a bites.Date and any type with a text form are stored as their text.
//   - NewKeyed reads its keys as a JSON array with json_each($1), not = ANY($1).
//   - Pool.Check holds every table to STRICT, since SQLite otherwise stores 'abc' in an INTEGER
//     column.
//
// A list is a Feed or a Page, and the rows each item of it holds are read for the whole list in
// one statement with NewKeyed, never with a statement per item. sqlitetest.Check holds every Feed
// to an index that serves its order (CheckIndexes).
//
// An error of SQLite that the client caused is answered by the app with its status, through the
// core's error mechanism (ADR 0049): a missing row 404, a unique violation 409, a foreign key 422
// (409 when the statement was a DELETE), a database busy with another writer past the busy
// timeout 503 with Retry-After. Any other error is a 500 whose log names the declaration.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/nevindra/bites"
	msqlite "modernc.org/sqlite"
)

// DB is where a statement runs: a *sqlite.Pool or a Tx, with database/sql's own
// signatures (a raw *sql.DB has them too and is refused by every declaration), so the module is a layer over the driver the application runs and nothing is
// converted back from it. A handler's struct holds a DB (ADR 0014), so a test gives it the
// transaction of sqlitetest.Begin and production the pool. A DB that is a *sql.Tx is a
// transaction to sqlite: sqlite.WithTx makes a savepoint in it.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ErrNotFound is what One, Table.Update and Table.Delete answer when no row was found, wrapped
// with the declaration that found none: errors.Is(err, sqlite.ErrNotFound). Returned from a
// handler it is a 404 problem+json whose detail is "not found"; the SQL never reaches the client.
// A handler that wants its own words answers bites.NotFound("no such user") when errors.Is(err,
// sqlite.ErrNotFound).
var ErrNotFound error = notFound{}

type notFound struct{}

func (notFound) Error() string                 { return "sqlite: no row was found" }
func (notFound) HTTPError() *bites.StatusError { return bites.NotFound("not found") }

// ErrContention is what a statement or a transaction answers when SQLite gave up on it because
// another connection held the lock it needed past Options.BusyTimeout: SQLITE_BUSY or
// SQLITE_LOCKED, with any of their extended codes, or the pool's own writer not free within that
// time, with no code of SQLite's under it. With every read-write transaction begun IMMEDIATE this
// is a write that waited for its turn or at BEGIN for another writer, so nothing of it was done,
// and running it again may succeed. sqlite does not run it again by itself: returned from a handler it is a 503
// problem+json with Retry-After: 1, so the client retries the whole request.
// errors.Is(err, sqlite.ErrContention) finds it.
var ErrContention error = contention{}

type contention struct{}

func (contention) Error() string {
	return "sqlite: the database was locked by another connection for longer than the busy timeout"
}

// contentionError is a contention with the error of SQLite that said so and the 503 it answers.
type contentionError struct {
	where string
	err   error // SQLite's (*msqlite.Error), or errWriterHeld
	st    *bites.StatusError
}

func (e *contentionError) Error() string {
	at := ""
	if e.where != "" {
		at = e.where + ": "
	}
	return "sqlite: " + at + "the database was locked by another connection for longer than the busy timeout (Options.BusyTimeout), run it again: " + e.err.Error()
}
func (e *contentionError) Unwrap() []error      { return []error{e.err, e.st} }
func (e *contentionError) Is(target error) bool { return target == ErrContention }

// ConstraintKind is the kind of a constraint a statement broke.
type ConstraintKind string

// The kinds of a ConstraintError, with the answer of each when a handler returns it. SQLite has no
// exclusion constraint, so the kinds are modules/pg's but its KindExclusion.
const (
	// KindUnique is a unique or primary key violation (SQLite's 2067, 1555 and 2579): 409.
	KindUnique ConstraintKind = "unique"
	// KindForeignKey is a row that refers to a row that does not exist (787 on a statement that is
	// not a DELETE): 422.
	KindForeignKey ConstraintKind = "foreign_key"
	// KindReferenced is a row deleted while other rows still refer to it (787 on a DELETE): 409.
	KindReferenced ConstraintKind = "referenced"
	// KindNotNull is a NULL written to a NOT NULL column (1299): 500, since the code sent it.
	KindNotNull ConstraintKind = "not_null"
	// KindCheck is a CHECK constraint violation (275): 500, since the code sent it; a rule a client
	// can break is validated in the Input first.
	KindCheck ConstraintKind = "check"
)

// Violation is the data a 409 or 422 for a broken constraint carries as problem+json members:
// {"constraint": "", "columns": ["email"]}. SQLite names the columns of a unique violation and
// nothing of a foreign key, and never a constraint's name, so Constraint is empty unless the
// error says it (a named CHECK). The values of the columns are never sent, since they may be
// private. A route that writes states it with bites.ErrorStatus[sqlite.Violation](409) and
// (422), so the API document describes the members.
type Violation struct {
	// Constraint is the name of the constraint when SQLite says it: empty for a unique and a
	// foreign key violation.
	Constraint string
	// Columns are the columns of the constraint, from SQLite's message; empty for a foreign key,
	// whose message names none.
	Columns []string
}

// ConstraintError is a statement that broke a constraint, found with errors.As:
//
//	var ce *sqlite.ConstraintError
//	if errors.As(err, &ce) && ce.Kind == sqlite.KindUnique && slices.Equal(ce.Columns, []string{"email"}) {
//		return bites.InvalidAt("body.email", "is already registered")
//	}
//
// Returned as it is from a handler, a KindUnique or KindReferenced is a 409, a KindForeignKey a
// 422, each a problem+json with the members of Violation; a KindNotNull or a KindCheck is a 500
// logged with the constraint, since the code sent a value its own schema refuses.
//
// SQLite's messages say less than Postgres's: a unique violation names its table and columns
// (UNIQUE constraint failed: users.email) and no constraint; a foreign key violation names
// nothing (FOREIGN KEY constraint failed), so Table, Constraint and Columns are empty and its
// kind is told by the statement's verb: on a DELETE it is KindReferenced, otherwise
// KindForeignKey, a commit's deferred foreign key included.
type ConstraintError struct {
	// Kind is which kind of constraint was broken.
	Kind ConstraintKind
	// Table is the table the constraint is on, when SQLite's message names it: a unique and a NOT
	// NULL violation do; a foreign key and a CHECK do not.
	Table string
	// Constraint is the constraint's name when SQLite's message gives it (a CHECK's name, or its
	// expression when unnamed); for a KindNotNull, the column's. Empty for a unique and a foreign
	// key violation.
	Constraint string
	// Columns are the columns of the constraint (see Violation.Columns).
	Columns []string
	where   string
	err     *msqlite.Error
	st      *bites.StatusError // nil for KindNotNull and KindCheck
}

func (e *ConstraintError) Error() string {
	cols := ""
	if len(e.Columns) > 0 {
		cols = " (" + strings.Join(e.Columns, ", ") + ")"
	}
	on := ""
	if e.Table != "" {
		on = " on " + e.Table
	}
	of := ""
	if e.Constraint != "" {
		of = " of " + e.Constraint
	}
	return fmt.Sprintf("sqlite: %s: %s violation%s%s%s: %s", e.where, e.Kind, of, on, cols, e.err.Error())
}

// Unwrap gives the error of SQLite and, for a kind a client caused, the status error the answer is
// made from.
func (e *ConstraintError) Unwrap() []error {
	if e.st == nil {
		return []error{e.err}
	}
	return []error{e.err, e.st}
}

// SQLite's result codes this package reads (https://sqlite.org/rescode.html).
const (
	codeBusy       = 5
	codeLocked     = 6
	codeReadOnly   = 8
	codeCheck      = 275
	codeForeignKey = 787
	codeNotNull    = 1299
	codePrimaryKey = 1555
	codeUnique     = 2067
	codeRowID      = 2579
)

// translate turns an error of a statement into what sqlite answers: a ConstraintError, a
// contention, or the error wrapped with the declaration that ran it. verb is the statement's, which
// tells a foreign key violation's two kinds apart.
func translate(err error, where, verb string) error {
	if err == nil {
		return nil
	}
	var ce *ConstraintError
	var ct *contentionError
	if errors.As(err, &ct) && ct.where == "" { // writerBusy, which names no statement
		return &contentionError{where: where, err: ct.err, st: ct.st}
	}
	if errors.As(err, &ce) || errors.As(err, &ct) {
		return err
	}
	var se *msqlite.Error
	if !errors.As(err, &se) {
		return fmt.Errorf("sqlite: %s: %w", where, err)
	}
	code := se.Code()
	switch code & 0xff {
	case codeBusy, codeLocked:
		return &contentionError{where: where, err: se, st: busyStatus()}
	case codeReadOnly:
		return fmt.Errorf("sqlite: %s: %w; a transaction begun with sqlite.TxOptions{ReadOnly: true} refuses every write, so give the zero sqlite.TxOptions to write (a database file the process cannot write answers the same)", where, err)
	}
	msg := sqliteMessage(se)
	e := &ConstraintError{where: where, err: se}
	switch code {
	case codeUnique, codePrimaryKey, codeRowID:
		e.Kind = KindUnique
		e.Table, e.Columns = failedColumns(msg)
		e.st = bites.Conflict("a record with these values already exists").WithMembers(Violation{e.Constraint, e.Columns})
	case codeForeignKey:
		if verb == "DELETE" {
			e.Kind = KindReferenced
			e.st = bites.Conflict("other records still refer to this one").WithMembers(Violation{e.Constraint, e.Columns})
		} else {
			e.Kind = KindForeignKey
			e.st = bites.UnprocessableEntity("refers to a record that does not exist").WithMembers(Violation{e.Constraint, e.Columns})
		}
	case codeNotNull:
		e.Kind = KindNotNull
		e.Table, e.Columns = failedColumns(msg)
		if len(e.Columns) == 1 {
			e.Constraint = e.Columns[0]
		}
	case codeCheck:
		e.Kind = KindCheck
		if _, after, ok := strings.Cut(msg, "constraint failed: "); ok {
			e.Constraint = after
		}
	default:
		return fmt.Errorf("sqlite: %s: %w", where, err)
	}
	return e
}

// sqliteMessage is SQLite's own message of an error, without modernc's prefix ("constraint failed:
// ") and its code in parentheses.
func sqliteMessage(se *msqlite.Error) string {
	msg := se.Error()
	if i := strings.LastIndex(msg, " ("); i > 0 && strings.HasSuffix(msg, ")") {
		msg = msg[:i]
	}
	for _, p := range []string{"constraint failed: ", "SQL logic error: "} {
		if rest, ok := strings.CutPrefix(msg, p); ok {
			msg = rest
		}
	}
	return msg
}

// failedColumns reads the table and the columns from "UNIQUE constraint failed: users.org_id,
// users.email" and "NOT NULL constraint failed: users.email".
func failedColumns(msg string) (table string, cols []string) {
	_, list, ok := strings.Cut(msg, "constraint failed: ")
	if !ok {
		return "", nil
	}
	for part := range strings.SplitSeq(list, ",") {
		t, c, ok := strings.Cut(strings.TrimSpace(part), ".")
		if !ok {
			continue
		}
		table = t
		cols = append(cols, c)
	}
	return table, cols
}
