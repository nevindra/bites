// Package pg reads and writes Postgres from a bites application with SQL written by hand and
// checked against the database before the first request (ADR 0099). It depends on
// github.com/jackc/pgx/v5.
//
// The database of an application is a Pool, a Component the app starts and stops: Open makes it,
// app.Manage runs the migrations through it and checks the database and every declaration in its
// Check before the app serves, and a test makes one with pgtest.Open:
//
//	db := pg.Open(cfg.DatabaseURL, pg.Options{}) // cfg.DatabaseURL is a bites.Secret
//	app.Manage(db, migrations)                   // migrations is a migrate.FS set
//
// Every statement is a package-level declaration, so Pool.Check can prepare each one against the
// live database at start and in a test, and Postgres itself reports a misspelled table or column:
//
//	var findUser = pg.NewQuery[User](`SELECT id, email, created_at FROM users WHERE id = $1`)
//	var users = pg.NewTable[User]("users")
//
//	u, err := findUser.One(ctx, h.db, id)    // no row: errors.Is(err, pg.ErrNotFound), a 404
//	u, err = users.Insert(ctx, h.db, u)      // a duplicate email: a *pg.ConstraintError, a 409
//
// The columns of a result fill the exported fields of T by name: a field's column is its name in
// snake_case (CreatedAt is created_at), or the name in its db tag. A column T has no field for, a
// field no column fills and a value that cannot be read into its field are errors that name the
// declaration, the column and the field, never skipped. A field that may be NULL is a bites.Opt.
// Describe says what a statement answers, with a struct that reads its rows, before it is declared.
//
// A list is a Feed or a Page, and the rows each item of it holds are read for the whole list in
// one statement with NewKeyed, never with a statement per item. pgtest.Check holds every Feed to an
// index that serves its order (CheckIndexes).
//
// An error of Postgres that the client caused is answered by the app with its status, through the
// core's error mechanism (ADR 0049): a missing row 404, a unique or exclusion violation 409, a
// foreign key 422 (409 when the row is still referenced), a serialization failure, a deadlock or a
// lock not available 503 with Retry-After. Any other error is a 500 whose log names the
// declaration.
package pg

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
)

// DB is where a statement runs: a *pg.Pool, a Tx (every pgx.Tx is one) or a *pgx.Conn. A handler's struct holds
// a DB (ADR 0014), so a test gives it the transaction of pgtest.Begin and production the pool.
//
// Exec, Query and QueryRow take SQL as a string at the call. They are what the declarations
// (NewQuery, NewStatement, NewTable, NewFeed, NewPage, NewKeyed) and the modules that keep tables
// run through, and a handler does not call them: a statement written there is not prepared by
// Check, is not read into a struct by name, and its 23505 is a 500 and not a 409, since only the
// declarations translate errors (ADR 0099). A statement a handler needs is declared at package
// level. The rule has this one exception, for the code that has no declaration to make: a
// migration tool, a test fixture, a module.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ErrNotFound is what One, Table.Update and Table.Delete answer when no row was found, wrapped with the
// declaration that found none: errors.Is(err, pg.ErrNotFound). Returned from a handler it is a 404
// problem+json whose detail is "not found"; the SQL never reaches the client. A handler that wants
// its own words answers bites.NotFound("no such user") when errors.Is(err, pg.ErrNotFound).
var ErrNotFound error = notFound{}

type notFound struct{}

func (notFound) Error() string                 { return "pg: no row was found" }
func (notFound) HTTPError() *bites.StatusError { return bites.NotFound("not found") }

// ErrContention is what a statement or a transaction answers when Postgres gave up on it because
// of other transactions: a serialization failure (40001), a deadlock (40P01) or a lock that NOWAIT
// could not take (55P03). The transaction was rolled back and running it again may succeed. pg
// does not run it again by itself: returned from a handler it is a 503 problem+json with
// Retry-After: 1, so the client retries the whole request. errors.Is(err, pg.ErrContention) finds
// it, for a handler that would rather run pg.WithTx again itself.
var ErrContention error = contention{}

type contention struct{}

func (contention) Error() string {
	return "pg: the database gave up on the statement because of other transactions"
}

// contentionError is a contention with the error of Postgres that said so and the 503 it answers.
type contentionError struct {
	where string
	pg    *pgconn.PgError
	st    *bites.StatusError
}

func (e *contentionError) Error() string {
	return "pg: " + e.where + ": the database gave up on it because of other transactions, run it again: " + e.pg.Error()
}
func (e *contentionError) Unwrap() []error      { return []error{e.pg, e.st} }
func (e *contentionError) Is(target error) bool { return target == ErrContention }

// ErrStatementTimeout is what a statement answers when the server cancelled it for running longer
// than statement_timeout (SQLSTATE 57014, Options.StatementTimeout, 30 seconds by default). Returned
// from a handler it is a 503 problem+json, so the client sees an outage of the database's answer and
// not a bug of the code; the error names the declaration that ran, which is what to look at (a
// missing index, a query that reads too much). errors.Is(err, pg.ErrStatementTimeout) finds it. A
// statement cancelled because the caller's context ended is not this error: it is the context's.
var ErrStatementTimeout = errors.New("pg: the statement ran longer than statement_timeout")

type timeoutError struct {
	where string
	pg    *pgconn.PgError
	st    *bites.StatusError
}

func (e *timeoutError) Error() string {
	return "pg: " + e.where + ": the server cancelled the statement because it ran longer than statement_timeout (Options.StatementTimeout, 30 seconds unless set, or the URL's): give the statement an index or a narrower condition, or raise the limit for this pool: " + e.pg.Error()
}
func (e *timeoutError) Unwrap() []error      { return []error{e.pg, e.st} }
func (e *timeoutError) Is(target error) bool { return target == ErrStatementTimeout }

// ConstraintKind is the kind of a constraint a statement broke.
type ConstraintKind string

// The kinds of a ConstraintError, with the answer of each when a handler returns it.
const (
	// KindUnique is a unique or primary key violation (23505): 409.
	KindUnique ConstraintKind = "unique"
	// KindExclusion is an exclusion constraint violation (23P01): 409.
	KindExclusion ConstraintKind = "exclusion"
	// KindForeignKey is a row that refers to a row that does not exist (23503 on an insert or update of
	// the referring row): 422.
	KindForeignKey ConstraintKind = "foreign_key"
	// KindReferenced is a row deleted or changed while other rows still refer to it (23503 on the
	// referred row): 409.
	KindReferenced ConstraintKind = "referenced"
	// KindNotNull is a NULL written to a NOT NULL column (23502): 500, since the code sent it.
	KindNotNull ConstraintKind = "not_null"
	// KindCheck is a CHECK constraint violation (23514): 500, since the code sent it; a rule a client
	// can break is validated in the Input first.
	KindCheck ConstraintKind = "check"
)

// Violation is the data a 409 or 422 for a broken constraint carries as problem+json members:
// {"constraint": "users_email_key", "columns": ["email"]}. The values of the columns are never
// sent, since they may be private. A route that writes states it with
// bites.ErrorStatus[pg.Violation](409) and (422), so the API document describes the members.
type Violation struct {
	// Constraint is the name of the constraint, as the schema names it.
	Constraint string
	// Columns are the columns of the constraint, from Postgres's detail; empty when the detail
	// does not name them (an expression index, or a role not allowed to see the detail).
	Columns []string
}

// ConstraintError is a statement that broke a constraint, found with errors.As:
//
//	var ce *pg.ConstraintError
//	if errors.As(err, &ce) && ce.Constraint == "users_email_key" {
//		return bites.InvalidAt("body.email", "is already registered")
//	}
//
// Returned as it is from a handler, a KindUnique, KindExclusion or KindReferenced is a 409, a KindForeignKey a
// 422, each a problem+json with the members of Violation; a KindNotNull or a KindCheck is a 500 logged
// with the constraint, since the code sent a value its own schema refuses.
type ConstraintError struct {
	// Kind is which kind of constraint was broken.
	Kind ConstraintKind
	// Table is the table the constraint is on.
	Table string
	// Constraint is the constraint's name; for a KindNotNull, the column's.
	Constraint string
	// Columns are the columns of the constraint (see Violation.Columns).
	Columns []string
	where   string
	pg      *pgconn.PgError
	st      *bites.StatusError // nil for KindNotNull and KindCheck
}

func (e *ConstraintError) Error() string {
	cols := ""
	if len(e.Columns) > 0 {
		cols = " (" + strings.Join(e.Columns, ", ") + ")"
	}
	return fmt.Sprintf("pg: %s: %s violation of %s on %s%s: %s", e.where, e.Kind, e.Constraint, e.Table, cols, e.pg.Message)
}

// Unwrap gives the error of Postgres and, for a kind a client caused, the status error the answer
// is made from.
func (e *ConstraintError) Unwrap() []error {
	if e.st == nil {
		return []error{e.pg}
	}
	return []error{e.pg, e.st}
}

// valueError is a value a column cannot take, which the client that sent it can correct: a 400.
type valueError struct {
	where string
	pg    *pgconn.PgError
	st    *bites.StatusError
}

func (e *valueError) Error() string { return fmt.Sprintf("pg: %s: %s", e.where, e.pg) }

// Unwrap gives the error of Postgres and the status error the answer is made from.
func (e *valueError) Unwrap() []error { return []error{e.pg, e.st} }

// translate turns an error of a statement into what pg answers: a ConstraintError, a contention, a
// statement timeout, a value the column cannot take, or the error wrapped with the declaration that ran it. sql, when given, is the
// statement that failed, which tells a foreign key violation of the referring row from one of the
// referred row.
func translate(err error, where string, sql ...string) error {
	if err == nil {
		return nil
	}
	var ce *ConstraintError
	var ct *contentionError
	var te *timeoutError
	var ve *valueError
	if errors.As(err, &ce) || errors.As(err, &ct) || errors.As(err, &te) || errors.As(err, &ve) {
		return err
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return fmt.Errorf("pg: %s: %w", where, err)
	}
	switch pe.Code {
	case "40001", "40P01", "55P03":
		return &contentionError{where: where, pg: pe, st: bites.ServiceUnavailable("the database was busy with other changes; send the request again").WithHeader("Retry-After", "1")}
	case "57014":
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			// The caller's context ended and pgx cancelled the statement: the caller's error, not a timeout.
			return fmt.Errorf("pg: %s: %w", where, err)
		}
		return &timeoutError{where: where, pg: pe, st: bites.ServiceUnavailable("the database took too long to answer and gave up on the request")}
	case "22021", "22P05", "22001": // a NUL in a text or a jsonb, and a text longer than its column
		return &valueError{where: where, pg: pe, st: bites.BadRequest("a value sent holds a character, or has a length, that the database cannot take")}
	case "23505", "23P01", "23503", "23502", "23514":
	default:
		return fmt.Errorf("pg: %s: %w", where, err)
	}
	e := &ConstraintError{Table: pe.TableName, Constraint: pe.ConstraintName, Columns: detailColumns(pe.Detail), where: where, pg: pe}
	switch pe.Code {
	case "23505":
		e.Kind = KindUnique
		e.st = bites.Conflict("a record with these values already exists").WithMembers(Violation{e.Constraint, e.Columns})
	case "23P01":
		e.Kind = KindExclusion
		e.st = bites.Conflict("conflicts with an existing record").WithMembers(Violation{e.Constraint, e.Columns})
	case "23503":
		if referenced(pe, sql...) {
			e.Kind = KindReferenced
			e.st = bites.Conflict("other records still refer to this one").WithMembers(Violation{e.Constraint, e.Columns})
		} else {
			e.Kind = KindForeignKey
			e.st = bites.UnprocessableEntity("refers to a record that does not exist").WithMembers(Violation{e.Constraint, e.Columns})
		}
	case "23502":
		e.Kind = KindNotNull
		e.Constraint = pe.ColumnName
		e.Columns = []string{pe.ColumnName}
	case "23514":
		e.Kind = KindCheck
	}
	return e
}

// ended adds the context's error to err when the server cancelled the statement (57014) after the
// caller's context had ended: a context watcher that sends a cancel request answers with the
// server's error alone, which translate would take for statement_timeout.
func ended(ctx context.Context, err error) error {
	var pe *pgconn.PgError
	if ctx.Err() == nil || !errors.As(err, &pe) || pe.Code != "57014" || errors.Is(err, ctx.Err()) {
		return err
	}
	return fmt.Errorf("%w: %w", ctx.Err(), err)
}

// referenced says whether a foreign key violation (23503) is on the referred row, a delete or an
// update that leaves rows pointing at it, and not on the referring row. It is read from the kind of
// statement and its table, never from the text of Postgres's message, which lc_messages translates:
// an INSERT writes the referring row, a DELETE the referred one, and an UPDATE the referred one when
// its table is not the table that owns the constraint (pe.TableName). Only what the statement cannot
// say (an unknown statement, an UPDATE of the constraint's own table, which a self-reference makes
// ambiguous) falls back to the English text of the detail.
func referenced(pe *pgconn.PgError, sql ...string) bool {
	if len(sql) > 0 {
		kind, table := statementOf(sql[0])
		switch {
		case kind == "insert":
			return false
		case kind == "delete":
			return true
		case kind == "update" && table != "" && pe.TableName != "" && !strings.EqualFold(table, pe.TableName):
			return true
		}
	}
	return strings.Contains(pe.Detail, "still referenced")
}

var statementRe = regexp.MustCompile(`(?is)^\s*(insert\s+into|update|delete\s+from)\s+(?:only\s+)?((?:"[^"]+"|\w+)(?:\.(?:"[^"]+"|\w+))?)`)

// statementOf is the kind ("insert", "update", "delete", or "" for another) of a statement and its
// table without schema or quotes, past leading comments and a WITH clause. A WITH clause that
// writes too is "", since the violation may be its.
func statementOf(sql string) (kind, table string) {
	at := readSQL(sql).main
	if at < 0 {
		return "", ""
	}
	m := statementRe.FindStringSubmatch(sql[at:])
	if m == nil {
		return "", ""
	}
	kind = strings.ToLower(strings.Fields(m[1])[0])
	table = m[2]
	if i := strings.LastIndex(table, "."); i >= 0 {
		table = table[i+1:]
	}
	return kind, strings.Trim(table, `"`)
}

// detailColumns reads the columns from a detail of the form `Key (a, b)=(...) already exists.`: the
// first parenthesis up to )=( , whatever the language of the words before it. The values after the
// = are never kept.
func detailColumns(detail string) []string {
	open := strings.IndexByte(detail, '(')
	if open < 0 {
		return nil
	}
	rest := detail[open+1:]
	end := strings.Index(rest, ")=(")
	if end < 0 {
		return nil
	}
	var cols []string
	depth, start := 0, 0
	s := rest[:end]
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				cols = append(cols, strings.Trim(strings.TrimSpace(s[start:i]), `"`))
				start = i + 1
			}
		}
	}
	return append(cols, strings.Trim(strings.TrimSpace(s[start:]), `"`))
}
