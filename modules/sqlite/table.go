package sqlite

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unsafe"
)

// nowSQL is SQLite's clock in the form a time is stored: UTC text to the millisecond.
const nowSQL = `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`

// Table is a declared table that rows of T are inserted into and updated in, with SQL built from
// T's fields. Make one with NewTable at package level; its zero value is not usable.
type Table[T any] struct {
	where    string
	name     string    // as given: "users"
	ref      string    // quoted: "users"
	database *Database // the database it is for; nil is the default
	rt       *rowType
	keys     []int    // the key fields, in declaration order
	defs     []int    // the fields tagged default, in declaration order
	sqls     sync.Map // kind and mask -> SQL
	plans    planCache
}

// NewTable declares the table name, which rows of T are written to, at package level so Pool.Check
// compares it with the database before the first request:
//
//	type User struct {
//		ID        int64     `db:",default"` // the key: a field ID, or the fields tagged key
//		Email     string
//		CreatedAt time.Time `db:",default"` // left out while zero, so the column's default applies
//		UpdatedAt time.Time `db:",updated"` // never written from the field: the database's clock
//	}
//
//	var users = sqlite.NewTable[User]("users")
//
// A table writes what it reads, so Pool.Check refuses a []byte field on a TEXT column, a float on
// an INTEGER one and a json.RawMessage on a BLOB one, which a STRICT column does not store.
//
// Every exported field of T is a column, named as in a query. The key is the fields tagged
// db:",key", or else the field whose column is id; Update finds the row by it. A field tagged
// db:",default" is left out of Insert and Update while it holds its zero value, so the column's
// default applies on an insert (an INTEGER PRIMARY KEY's is the next rowid) and the stored value
// stays on an update; Pool.Check refuses the tag on a column that has no default.
//
// A field tagged db:",updated" is never written from the field: Insert leaves it to the column's
// default, and Update sets it to SQLite's clock, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), so the
// row Update returns holds the new time. SQLite's RETURNING does not see what a trigger changed,
// which is why Update sets it itself where modules/pg leaves it to the trigger; a declared
// Statement that updates the row is covered by an AFTER UPDATE trigger, which Pool.Check
// requires with the column's default, and its message gives the SQL of the trigger.
//
// NewTable panics, naming the line, for a name that is not a lower-case SQL name, a T that cannot
// be a row (as NewQuery), and a T with no key. The option sqlite.On binds it to a database other
// than the default (see Database).
func NewTable[T any](name string, opts ...DeclOption) *Table[T] {
	where := callerWhere() + " sqlite.NewTable[" + typeName[T]() + "](" + strconv.Quote(name) + ")"
	db := databaseOpt("sqlite.NewTable["+typeName[T]()+"]", opts)
	if !isIdent(name) {
		panic(fmt.Errorf("%s: the table name %q is not a lower-case SQL name (letters, digits and _): give the name the table has, in lower case", where, name))
	}
	t := &Table[T]{where: where, name: name, ref: quote(name), database: db}
	t.rt = rowTypeFor[T](where)
	if t.rt.scalar {
		panic(fmt.Errorf("%s: %s is one value, not a row: give a struct whose exported fields are the table's columns", where, t.rt.t))
	}
	for i, f := range t.rt.fields {
		if f.key {
			t.keys = append(t.keys, i)
		}
		if f.def {
			t.defs = append(t.defs, i)
		}
	}
	if len(t.keys) == 0 {
		if i, ok := t.rt.byCol["id"]; ok {
			t.keys = []int{i}
		}
	}
	if len(t.keys) == 0 {
		panic(fmt.Errorf("%s: %s has no key, so Update cannot find its row: name the key field ID, or tag the key fields db:\",key\"", where, t.rt.t))
	}
	if len(t.defs) > 64 {
		panic(fmt.Errorf("%s: %s has %d fields tagged default, more than 64", where, t.rt.t, len(t.defs)))
	}
	register(t)
	return t
}

func (t *Table[T]) declaredAt() string     { return t.where }
func (t *Table[T]) forDatabase() *Database { return t.database }

func (t *Table[T]) statements() []stmt {
	s := []stmt{{sql: t.insertSQL(0), rt: t.rt, table: &tableFacts{ref: t.ref, name: t.name, rt: t.rt, keys: t.keyColumns()}}}
	if u := t.updateSQL(0); u != "" { // empty when every field but the key is tagged updated
		s = append(s, stmt{sql: u, rt: t.rt})
	}
	return append(s, stmt{sql: t.deleteSQL()})
}

func (t *Table[T]) keyColumns() []string {
	cols := make([]string, len(t.keys))
	for n, i := range t.keys {
		cols[n] = t.rt.fields[i].column
	}
	return cols
}

// mask has a bit set for each default field left out because it is zero.
func (t *Table[T]) mask(row reflect.Value) uint64 {
	var m uint64
	for b, i := range t.defs {
		if row.FieldByIndex(t.rt.fields[i].index).IsZero() {
			m |= 1 << b
		}
	}
	return m
}

func (t *Table[T]) skipped(m uint64, i int) bool {
	if t.rt.fields[i].upd {
		return true // the database sets it
	}
	for b, d := range t.defs {
		if d == i {
			return m&(1<<b) != 0
		}
	}
	return false
}

// sqlKey is one SQL text of a Table: the verb and the mask of the default fields left out. They are
// two fields, not one number, since the mask uses all 64 bits.
type sqlKey struct {
	kind byte
	mask uint64
}

func (t *Table[T]) cached(kind byte, m uint64, build func() string) string {
	key := sqlKey{kind, m}
	if s, ok := t.sqls.Load(key); ok {
		return s.(string)
	}
	s := build()
	t.sqls.Store(key, s)
	verb := ".Insert"
	switch kind {
	case 'u':
		verb = ".Update"
	case 'd':
		verb = ".Delete"
	}
	noteSite(s, t.where+verb)
	return s
}

func (t *Table[T]) insertSQL(m uint64) string {
	return t.cached('i', m, func() string {
		var cols, vals []string
		for i, f := range t.rt.fields {
			if t.skipped(m, i) {
				continue
			}
			cols = append(cols, quote(f.column))
			vals = append(vals, "$"+strconv.Itoa(len(vals)+1))
		}
		if len(cols) == 0 {
			return "INSERT INTO " + t.ref + " DEFAULT VALUES RETURNING " + t.rt.columns("")
		}
		return "INSERT INTO " + t.ref + " (" + strings.Join(cols, ", ") + ") VALUES (" + strings.Join(vals, ", ") + ") RETURNING " + t.rt.columns("")
	})
}

func (t *Table[T]) updateSQL(m uint64) string {
	return t.cached('u', m, func() string {
		var sets, where, stamps []string
		n := 0
		for i, f := range t.rt.fields {
			if f.upd {
				stamps = append(stamps, quote(f.column)+" = "+nowSQL)
				continue
			}
			if f.key || t.isKey(i) || t.skipped(m, i) {
				continue
			}
			n++
			sets = append(sets, quote(f.column)+" = $"+strconv.Itoa(n))
		}
		for _, i := range t.keys {
			n++
			where = append(where, quote(t.rt.fields[i].column)+" = $"+strconv.Itoa(n))
		}
		if len(sets) == 0 {
			return ""
		}
		return "UPDATE " + t.ref + " SET " + strings.Join(append(sets, stamps...), ", ") + " WHERE " + strings.Join(where, " AND ") + " RETURNING " + t.rt.columns("")
	})
}

func (t *Table[T]) deleteSQL() string {
	return t.cached('d', 0, func() string {
		where := make([]string, len(t.keys))
		for n, i := range t.keys {
			where[n] = quote(t.rt.fields[i].column) + " = $" + strconv.Itoa(n+1)
		}
		return "DELETE FROM " + t.ref + " WHERE " + strings.Join(where, " AND ")
	})
}

func (t *Table[T]) isKey(i int) bool {
	for _, k := range t.keys {
		if k == i {
			return true
		}
	}
	return false
}

// Insert writes v as a new row and returns the row as the database stored it (RETURNING every
// column of T), so a key, a default and what the database set come back. A field tagged default is
// left out while zero, and one tagged updated always; a bites.Opt that is absent is NULL. A
// time.Time is stored as UTC text truncated to the millisecond, so the row returned holds the
// time as stored, which can differ from v's by less than a millisecond and in its location. A
// broken constraint is a *ConstraintError: a duplicate a 409, a missing referred row a 422.
func (t *Table[T]) Insert(ctx context.Context, db DB, v T) (T, error) {
	row := reflect.ValueOf(&v).Elem()
	m := t.mask(row)
	var a []any
	for i := range t.rt.fields {
		if !t.skipped(m, i) {
			a = append(a, t.rt.fields[i].value(row))
		}
	}
	return t.write(ctx, db, t.insertSQL(m), a, "Insert")
}

// Update writes every field of v but the key to the row v's key finds, sets each field tagged
// updated to SQLite's clock, and returns the row as the database stored it. A key that finds more
// than one row (a db:",key" column with no unique constraint) is an error: the rows stay changed
// outside a transaction, and sqlite.WithTx rolls them back. A field tagged
// default is left out while zero, so the stored value stays. No row of that key is an error that
// errors.Is ErrNotFound and answers 404. A T whose fields are all key, updated, or default and
// zero, has nothing to write and is an error.
//
// Update writes every column it names, not only the ones the caller changed: the last write wins on
// all of them, so a v read earlier and written now undoes what another request changed in between,
// with no error. A change that depends on what the row holds reads it and writes it in one
// sqlite.WithTx, whose BEGIN takes the database's write lock, so no other write comes between:
//
//	err := sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
//		acct, err := findAccount.One(ctx, tx, id)
//		if err != nil {
//			return err
//		}
//		acct.Balance -= amount
//		_, err = accounts.Update(ctx, tx, acct)
//		return err
//	})
func (t *Table[T]) Update(ctx context.Context, db DB, v T) (T, error) {
	row := reflect.ValueOf(&v).Elem()
	m := t.mask(row)
	sql := t.updateSQL(m)
	if sql == "" {
		var zero T
		return zero, fmt.Errorf("sqlite: %s: Update has no column to write: every field of %s is the key, tagged updated, or tagged default and zero", t.where, t.rt.t)
	}
	var a []any
	for i := range t.rt.fields {
		if !t.isKey(i) && !t.skipped(m, i) {
			a = append(a, t.rt.fields[i].value(row))
		}
	}
	for _, i := range t.keys {
		a = append(a, t.rt.fields[i].value(row))
	}
	return t.write(ctx, db, sql, a, "Update")
}

// Delete removes the row whose key is key and returns nil. No row of that key is an error that
// errors.Is ErrNotFound and answers 404, so a handler that returns it answers a second DELETE of
// the same row as the first did not. key is the value of the key field, or one value for each key
// field in the order the fields are declared when the key is several (db:",key" on each); a
// wrong number of values is an error that names the key fields. A row that other rows still refer
// to is a *ConstraintError that answers 409. Delete takes no condition beyond the key: a delete of
// many rows is a declared Statement.
func (t *Table[T]) Delete(ctx context.Context, db DB, key ...any) error {
	where := t.where + ".Delete"
	if db == nil {
		return fmt.Errorf("sqlite: %s: the DB is nil: give the pool, or the transaction of sqlite.WithTx", where)
	}
	if len(key) != len(t.keys) {
		return fmt.Errorf("sqlite: %s: %d key value(s) given and %s has %d key column(s) (%s): give one value for each, in that order", where, len(key), t.rt.t, len(t.keys), strings.Join(t.keyColumns(), ", "))
	}
	if rawDB(db) {
		return rawDBError(t.where)
	}
	if got, wrong := wrongPool(t.database, db); wrong {
		return poolError(t.where, t.database, got)
	}
	r, err := db.ExecContext(ctx, t.deleteSQL(), key...)
	if err != nil {
		return translate(err, where, "DELETE")
	}
	n, err := r.RowsAffected()
	if err != nil {
		return translate(err, where, "DELETE")
	}
	if n == 0 {
		return fmt.Errorf("sqlite: %s: %w", where, ErrNotFound)
	}
	return nil
}

func (t *Table[T]) write(ctx context.Context, db DB, sql string, a []any, verb string) (T, error) {
	var zero T
	where := t.where + "." + verb
	upper := strings.ToUpper(verb)
	if db == nil {
		return zero, fmt.Errorf("sqlite: %s: the DB is nil: give the pool, or the transaction of sqlite.WithTx", where)
	}
	if rawDB(db) {
		return zero, rawDBError(t.where)
	}
	if got, wrong := wrongPool(t.database, db); wrong {
		return zero, poolError(t.where, t.database, got)
	}
	rows, err := db.QueryContext(ctx, sql, a...)
	if err != nil {
		return zero, translate(err, where, upper)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return zero, translate(err, where, upper)
		}
		return zero, fmt.Errorf("sqlite: %s: %w", where, ErrNotFound)
	}
	cols, err := rows.Columns()
	if err != nil {
		return zero, translate(err, where, upper)
	}
	p, err := t.plans.get(t.rt, cols, 0, where)
	if err != nil {
		return zero, err
	}
	s := getScanner(t.rt, p, where)
	defer putScanner(s)
	var out T
	if err := s.scan(rows, unsafe.Pointer(&out), nil); err != nil {
		return zero, err
	}
	// Insert writes one row by construction, and asking it for a second would cost it an
	// allocation (ADR 0122); Update finds its row by a key that may not be unique.
	if verb == "Update" && rows.Next() {
		return zero, fmt.Errorf("sqlite: %s: the key of %s found more than one row, and Update changes one: make the key column unique in a migration, or write the statement that changes many rows with sqlite.NewStatement; inside sqlite.WithTx this error rolls the change back", where, t.name)
	}
	if err := rows.Close(); err != nil {
		return zero, translate(err, where, upper)
	}
	if err := rows.Err(); err != nil {
		return zero, translate(err, where, upper)
	}
	return out, nil
}

// tableFacts is what Pool.Check compares with the table itself.
type tableFacts struct {
	ref, name string
	rt        *rowType
	keys      []string
}
