package pg

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// decl is what every declaration has: where it was declared, its SQL and what reading it told.
type decl struct {
	where    string // "users.go:12 pg.NewQuery[app.User]"
	sql      string
	facts    sqlFacts
	database *Database // the database it is for; nil is the default
}

// stmt is one statement Pool.Check prepares for a declaration.
type stmt struct {
	sql      string
	rt       *rowType     // the row its result fills; nil for a statement that answers no rows
	extra    int          // trailing columns read apart (Page's total)
	table    *tableFacts  // a Table's insert, whose table Check also reads
	keys     reflect.Type // a Keyed's K, whose slice $1 must take; nil for any other
	order    []string     // a Feed's order columns, which the table must hold NOT NULL
	orderSQL string       // the unwrapped Feed SQL, for outer-join / WHERE IS NOT NULL checks
	sorted   []string     // a Page's order columns, which cannot be an Opt or a pointer
}

// declared is a declaration Pool.Check knows.
type declared interface {
	declaredAt() string
	statements() []stmt
	forDatabase() *Database
}

var registry struct {
	mu   sync.Mutex
	list []declared
}

func register(d declared) {
	registry.mu.Lock()
	registry.list = append(registry.list, d)
	registry.mu.Unlock()
	for _, s := range d.statements() {
		noteSite(s.sql, d.declaredAt())
	}
}

var pkgDir = func() string {
	_, f, _, _ := runtime.Caller(0)
	return filepath.Dir(f)
}()

// callerWhere is the file and line of the first caller outside this package: the declaration.
func callerWhere() string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.File != "" && !(filepath.Dir(f.File) == pkgDir && !strings.HasSuffix(f.File, "_test.go")) {
			return fmt.Sprintf("%s:%d", filepath.Base(f.File), f.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// newDecl reads a declaration's SQL, panicking with where it was declared at a mistake of the text.
func newDecl(kind, sql string, db *Database) decl {
	d := decl{where: callerWhere() + " " + kind, sql: sql, facts: readSQL(sql), database: db}
	if strings.TrimSpace(sql) == "" {
		panic(fmt.Errorf("%s: the SQL is empty: write the statement", d.where))
	}
	if d.facts.problem != "" {
		panic(fmt.Errorf("%s: %s in the SQL (%s): close it", d.where, d.facts.problem, short(sql)))
	}
	return d
}

func typeName[T any]() string { return reflect.TypeFor[T]().String() }

// rowTypeFor describes T for a declaration, panicking with where it was declared when T cannot be
// a row.
func rowTypeFor[T any](where string) *rowType {
	rt, err := rowTypeOf(reflect.TypeFor[T]())
	if err != nil {
		panic(fmt.Errorf("%s: %v", where, err))
	}
	return rt
}

// named is where a call's error says it came from: the declaration and its first line.
func (d *decl) named() string { return d.where + " (" + short(d.sql) + ")" }

// before checks a call before it is sent: the number of arguments against the placeholders of the
// SQL, and a row lock against a DB that is not a transaction.
func (d *decl) before(db DB, n int) error {
	if db == nil {
		return fmt.Errorf("pg: %s: the DB is nil: give the pool, or the transaction of pg.WithTx", d.named())
	}
	if got, wrong := wrongPool(d.database, db); wrong {
		return poolError(d.named(), d.database, got)
	}
	if n != d.facts.params {
		return fmt.Errorf("pg: %s: the SQL takes %d arguments ($1 to $%d) and was given %d: give one argument for each placeholder", d.named(), d.facts.params, d.facts.params, n)
	}
	if d.facts.lock != "" {
		if _, ok := db.(pgx.Tx); !ok {
			return fmt.Errorf("pg: %s: the SQL takes a row lock (%s), and a lock outside a transaction is released when the statement ends, so it protects nothing: run it inside pg.WithTx and do the write in the same function", d.named(), d.facts.lock)
		}
	}
	return nil
}

// Query is a declared statement whose rows are read into T. Make one with NewQuery at package
// level; its zero value is not usable.
type Query[T any] struct {
	decl
	rt    *rowType
	plans planCache
}

// NewQuery declares a statement whose rows fill T, at package level so Pool.Check prepares it before
// the first request:
//
//	var findUser = pg.NewQuery[User](`SELECT id, email FROM users WHERE id = $1`)
//
// T is a struct whose exported fields are the columns (see the package doc), or one scalar type
// (int64, string, time.Time, a type pgx reads) for a statement of one column. Placeholders are $1,
// $2 ... and each call gives one argument for each. NewQuery panics, naming the line that declared
// it, for empty SQL, an unterminated literal, quoted name, comment or dollar-quoted string, and a
// T that cannot be a row (a pointer, an interface, a struct with no exported field, two fields of
// one column, a db tag that is not a lower-case name or has an unknown option). The option pg.On
// binds it to a database other than the default (see Database).
func NewQuery[T any](sql string, opts ...DeclOption) *Query[T] {
	kind := "pg.NewQuery[" + typeName[T]() + "]"
	q := &Query[T]{decl: newDecl(kind, sql, databaseOpt(kind, opts))}
	q.rt = rowTypeFor[T](q.where)
	register(q)
	return q
}

func (q *Query[T]) declaredAt() string { return q.where }
func (q *Query[T]) statements() []stmt { return []stmt{{sql: q.sql, rt: q.rt}} }

// All runs the statement and returns every row; no row is an empty slice, not an error. The
// arguments fill $1, $2 ..., and a bites.Opt is NULL when absent. It returns an error before
// sending when the number of arguments is not the number of placeholders, and when the SQL takes
// a row lock (FOR UPDATE ...) and db is not a transaction.
func (q *Query[T]) All(ctx context.Context, db DB, args ...any) ([]T, error) {
	if err := q.before(db, len(args)); err != nil {
		return nil, err
	}
	return readAll[T](ctx, db, &q.decl, q.rt, &q.plans, q.sql, pgArgs(args), 0, nil)
}

// One runs the statement and returns its one row. No row is an error that errors.Is ErrNotFound
// and answers 404; more than one row is an error (a statement that should find one found several:
// a missing condition), never the first row. The arguments are as for All.
func (q *Query[T]) One(ctx context.Context, db DB, args ...any) (T, error) {
	var zero T
	if err := q.before(db, len(args)); err != nil {
		return zero, err
	}
	rows, err := db.Query(ctx, q.sql, pgArgs(args)...)
	if err != nil {
		return zero, translate(ended(ctx, err), q.named(), q.sql)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return zero, translate(ended(ctx, err), q.named(), q.sql)
		}
		return zero, fmt.Errorf("pg: %s: %w", q.named(), ErrNotFound)
	}
	p, err := q.plans.get(q.rt, rows.FieldDescriptions(), 0, q.named())
	if err != nil {
		return zero, err
	}
	s := getScanner(q.rt, p, q.named())
	defer putScanner(s)
	var out T
	var scalarDst any
	if q.rt.scalar {
		scalarDst = &out
	}
	if err := s.scan(rows, unsafe.Pointer(&out), scalarDst); err != nil {
		return zero, err
	}
	if rows.Next() {
		return zero, fmt.Errorf("pg: %s: found more than one row where One reads one: add the condition that makes the row unique, or read the rows with All", q.named())
	}
	if err := rows.Err(); err != nil {
		return zero, translate(ended(ctx, err), q.named(), q.sql)
	}
	return out, nil
}

// pgArgs turns the arguments into what pgx encodes (see args).
func pgArgs(in []any) []any { return args(in) }

// readAll runs sql, checked by the caller, and appends every row to a slice of T. extra is 1 for
// a Page, whose last column is its total, read into *total.
func readAll[T any](ctx context.Context, db DB, d *decl, rt *rowType, plans *planCache, sql string, sendArgs []any, extra int, total *int64) ([]T, error) {
	return readAllSeeing[T](ctx, db, d, rt, plans, sql, sendArgs, extra, total, nil)
}

// readAllSeeing is readAll that also gives see, when it is not nil, the columns of a result that
// has a row.
func readAllSeeing[T any](ctx context.Context, db DB, d *decl, rt *rowType, plans *planCache, sql string, sendArgs []any, extra int, total *int64, see func([]pgconn.FieldDescription)) ([]T, error) {
	rows, err := db.Query(ctx, sql, sendArgs...)
	if err != nil {
		return nil, translate(ended(ctx, err), d.named(), sql)
	}
	defer rows.Close()
	out := []T{}
	var zero T
	var s *scanner
	defer func() { putScanner(s) }()
	for rows.Next() {
		if s == nil {
			p, err := plans.get(rt, rows.FieldDescriptions(), extra, d.named())
			if err != nil {
				return nil, err
			}
			s = getScanner(rt, p, d.named())
			if see != nil {
				see(rows.FieldDescriptions())
			}
		}
		out = append(out, zero)
		elem := &out[len(out)-1]
		var scalarDst any
		if rt.scalar {
			scalarDst = elem
		}
		if err := s.scan(rows, unsafe.Pointer(elem), scalarDst); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, translate(ended(ctx, err), d.named(), sql)
	}
	if s != nil && total != nil {
		*total = s.total
	}
	return out, nil
}

// Statement is a declared statement that answers no rows: an INSERT, UPDATE or DELETE without
// RETURNING, a call. Make one with NewStatement at package level; its zero value is not usable.
type Statement struct {
	decl
}

// NewStatement declares a statement that answers no rows, at package level so Pool.Check prepares
// it before the first request:
//
//	var deleteUser = pg.NewStatement(`DELETE FROM users WHERE id = $1`)
//
// A statement that answers rows (a SELECT, a RETURNING) is declared with NewQuery, and Pool.Check
// says so. NewStatement panics, naming the line, for empty SQL and an unterminated literal, quoted
// name, comment or dollar-quoted string. The option pg.On binds it to a database other than the
// default (see Database).
func NewStatement(sql string, opts ...DeclOption) *Statement {
	s := &Statement{decl: newDecl("pg.NewStatement", sql, databaseOpt("pg.NewStatement", opts))}
	register(s)
	return s
}

func (s *Statement) declaredAt() string { return s.where }
func (s *Statement) statements() []stmt { return []stmt{{sql: s.sql}} }

// Exec runs the statement and returns the number of rows it changed. No row changed is 0 and no
// error: for a statement that must change one row, which is what a DELETE or UPDATE of one row by
// its key is, use ExecOne. The arguments are as for Query.All.
func (s *Statement) Exec(ctx context.Context, db DB, args ...any) (int64, error) {
	if err := s.before(db, len(args)); err != nil {
		return 0, err
	}
	tag, err := db.Exec(ctx, s.sql, pgArgs(args)...)
	if err != nil {
		return 0, translate(ended(ctx, err), s.named(), s.sql)
	}
	return tag.RowsAffected(), nil
}

// ExecOne runs the statement, which must change exactly one row, and returns ErrNotFound (a 404)
// when it changed none, so a handler that deletes or updates a row by its key answers 404 for a row
// that is not there without counting rows itself:
//
//	if err := deleteUser.ExecOne(ctx, h.db, in.ID); err != nil {
//		return bites.NoContent{}, err
//	}
//
// A statement that changed more than one row is an error naming the declaration and the count, and
// the rows stay changed: inside pg.WithTx the error rolls the transaction back, outside one it cannot,
// so a statement whose WHERE may match many rows is run in pg.WithTx or narrowed to a key. The
// arguments are as for Query.All.
func (s *Statement) ExecOne(ctx context.Context, db DB, args ...any) error {
	n, err := s.Exec(ctx, db, args...)
	if err != nil {
		return err
	}
	switch {
	case n == 0:
		return fmt.Errorf("pg: %s: no row was changed: %w", s.named(), ErrNotFound)
	case n > 1:
		return fmt.Errorf("pg: %s: changed %d rows, and ExecOne is for a statement that changes one: narrow its WHERE to a key, or use Exec when many rows are meant; inside pg.WithTx this error rolls the change back", s.named(), n)
	}
	return nil
}
