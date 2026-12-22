package pg

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// MaxKeys is the most keys one Keyed.Load takes. The keys of a load are the rows of a page, which
// FeedQuery and PageQuery bound at 100, so a load past this is a list read without a page, which
// Load refuses rather than send an array the size of a table.
const MaxKeys = 10000

// Keyed is a declared statement that reads the rows of many keys at once, such as the lines of
// every order of a page, so a list and the rows each item holds are two statements, never one for
// the list and one more for each item (the N+1). Make one with NewKeyed at package level; its zero
// value is not usable.
type Keyed[K comparable, T any] struct {
	decl
	rt    *rowType
	key   field
	plans planCache
}

// NewKeyed declares a statement whose rows fill T and are grouped by the key column, at package
// level so Pool.Check prepares it before the first request:
//
//	var linesOf = pg.NewKeyed[int64, Line](`SELECT id, order_id, sku, qty FROM lines WHERE order_id = ANY($1) ORDER BY id`, "order_id")
//
//	page, err := ordersOf.Fetch(ctx, h.db, in.FeedQuery, user)
//	ids := make([]int64, len(page.Items))
//	for i, o := range page.Items {
//		ids[i] = o.ID
//	}
//	lines, err := linesOf.Load(ctx, h.db, ids) // lines[o.ID] is the lines of o, in the SQL's order
//
// $1 is the keys, an array: the SQL reads the rows of every key with = ANY($1), and further
// placeholders ($2 ...) are the arguments Load is given after the keys. key is the column of T
// whose value says which key a row belongs to; its field must be of type K and never NULL. The
// same declaration reads the one row of each key (the author of every post: FROM users WHERE id =
// ANY($1), key "id"). Pool.Check prepares the SQL and holds $1 to an array of K's column type, as
// it holds any declaration's columns to T. NewKeyed panics, naming the line, for what NewQuery
// panics for, SQL without $1, a T that is one value, a key T has no field for, and a key field
// that is not of type K or may be NULL. The option pg.On binds it to a database other than the
// default (see Database).
func NewKeyed[K comparable, T any](sql string, key string, opts ...DeclOption) *Keyed[K, T] {
	kind := "pg.NewKeyed[" + typeName[K]() + ", " + typeName[T]() + "]"
	q := &Keyed[K, T]{decl: newDecl(kind, sql, databaseOpt(kind, opts))}
	q.rt = rowTypeFor[T](q.where)
	if q.facts.params < 1 {
		panic(fmt.Errorf("%s: the SQL has no $1: read the rows of every key with WHERE %s = ANY($1), where $1 is the keys Load is given", q.where, key))
	}
	if q.rt.scalar {
		panic(fmt.Errorf("%s: %s is one value, not a row: the rows are grouped by a column of theirs, so T is a struct with a field for the key column %q", q.where, q.rt.t, key))
	}
	i, ok := q.rt.byCol[key]
	if !ok {
		panic(fmt.Errorf("%s: the key column %q is not a column of %s: name the column whose value says which key a row belongs to, and select it", q.where, key, q.rt.t))
	}
	q.key = q.rt.fields[i]
	k := reflect.TypeFor[K]()
	switch {
	case q.key.opt || q.key.typ.Kind() == reflect.Pointer:
		panic(fmt.Errorf("%s: the key column %q is %s (%s), which may be NULL, and a row with no key belongs to no key: make the field %s, and select the column NOT NULL", q.where, key, q.key.goName, q.key.typ, k))
	case q.key.typ != k:
		panic(fmt.Errorf("%s: the key column %q is %s (%s), and the keys are %s: make the field %s, or declare pg.NewKeyed[%s, %s]", q.where, key, q.key.goName, q.key.typ, k, k, q.key.typ, q.rt.t))
	}
	register(q)
	return q
}

func (q *Keyed[K, T]) declaredAt() string { return q.where }
func (q *Keyed[K, T]) statements() []stmt {
	return []stmt{{sql: q.sql, rt: q.rt, keys: reflect.TypeFor[K]()}}
}

// Load runs the statement once for every key and returns the rows of each key, in the order the
// SQL gives them: every key asked is in the map, with an empty slice, never nil, when it has no
// row, so out[k] is read without a check. No key sends nothing and returns an empty map. A key
// given twice is sent once. A time.Time key is matched as Postgres stores it in the key column, to
// the microsecond (the instant in a timestamptz, the wall clock of the key's own zone in a
// timestamp, the day of it in a date), and the map is keyed by the values given, so keys that are
// one stored value (two zones, a difference below a microsecond) each get its rows. A string key of
// a uuid or a char(n) column is matched the same way, so a uuid in upper case or without hyphens
// finds its rows. The arguments
// after keys fill $2, $3 ... as for Query.All. More keys
// than MaxKeys is an error before anything is sent, and a row whose key was not asked is an error
// naming the declaration (a WHERE that does not hold the key column to $1 reads other keys' rows).
func (q *Keyed[K, T]) Load(ctx context.Context, db DB, keys []K, args ...any) (map[K][]T, error) {
	if err := q.before(db, 1+len(args)); err != nil {
		return nil, err
	}
	if len(keys) > MaxKeys {
		return nil, fmt.Errorf("pg: %s: given %d keys, more than the %d one load takes: read the parents a page at a time (pg.FeedQuery bounds a page at 100), and load the rows of each page", q.named(), len(keys), MaxKeys)
	}
	out := make(map[K][]T, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	send := make([]K, 0, len(keys))
	for _, k := range keys {
		if _, seen := out[k]; !seen {
			out[k] = []T{}
			send = append(send, k)
		}
	}
	// A time comes back in another form than it was given (another location, no monotonic reading,
	// microseconds), so a row is matched to the keys by what the key column stores, which its type
	// says: column is that type's OID.
	var column uint32
	var see func([]pgconn.FieldDescription)
	isTime, isText := q.key.typ == timeType, q.key.typ.Kind() == reflect.String
	if isTime || isText {
		see = func(fds []pgconn.FieldDescription) {
			for _, fd := range fds {
				if fd.Name == q.key.column {
					column = fd.DataTypeOID
				}
			}
		}
	}
	rows, err := readAllSeeing[T](ctx, db, &q.decl, q.rt, &q.plans, q.sql, append([]any{encodeArg(send)}, pgArgs(args)...), 0, nil, see)
	if err != nil {
		return nil, err
	}
	var stored map[time.Time][]K // the keys given that are one stored value; nil for keys that are not times
	if isTime && len(rows) > 0 {
		stored = make(map[time.Time][]K, len(send))
		for _, k := range send {
			at := storedTime(column, any(k).(time.Time))
			stored[at] = append(stored[at], k)
		}
	}
	// A uuid and a char(n) also come back in another form than a key may be given in.
	var fold func(string) string
	var folded map[string][]K // the keys given that are one stored value
	if isText && len(rows) > 0 {
		switch column {
		case pgtype.UUIDOID:
			fold = canonicalUUID
		case pgtype.BPCharOID:
			fold = unpadded
		}
	}
	if fold != nil {
		folded = make(map[string][]K, len(send))
		for _, k := range send {
			at := fold(reflect.ValueOf(k).String())
			folded[at] = append(folded[at], k)
		}
	}
	for i := range rows {
		if folded != nil {
			asked := folded[fold(reflect.ValueOf(&rows[i]).Elem().FieldByIndex(q.key.index).String())]
			for _, k := range asked {
				out[k] = append(out[k], rows[i])
			}
			if asked != nil {
				continue
			}
		}
		// The field's address, not its value, so reading the key boxes nothing.
		k := *reflect.ValueOf(&rows[i]).Elem().FieldByIndex(q.key.index).Addr().Interface().(*K)
		if stored == nil {
			if list, asked := out[k]; asked {
				out[k] = append(list, rows[i])
				continue
			}
		} else if asked := stored[storedTime(column, any(k).(time.Time))]; asked != nil {
			for _, k := range asked {
				out[k] = append(out[k], rows[i])
			}
			continue
		}
		return nil, fmt.Errorf("pg: %s: read a row whose %s is %v, which was not among the keys: hold the key column to the keys in the WHERE (%s = ANY($1))", q.named(), q.key.column, k, q.key.column)
	}
	return out, nil
}

// canonicalUUID is s as Postgres prints a uuid: lower case, with hyphens. A string that is none
// is left as it is.
func canonicalUUID(s string) string {
	u, err := uuid.Parse(s)
	if err != nil {
		return s
	}
	return u.String()
}

// unpadded is s without the spaces a char(n) pads it with, which its comparison ignores.
func unpadded(s string) string { return strings.TrimRight(s, " ") }

// storedTime is what a column of the type with the OID column keeps of t, in the form two equal
// values compare equal: to the microsecond (pgx truncates a finer time), the instant for a
// timestamptz, and, since pgx drops the zone and sends the digits, the wall clock for a timestamp
// and the day for a date.
func storedTime(column uint32, t time.Time) time.Time {
	switch column {
	case pgtype.TimestampOID:
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC).Truncate(time.Microsecond)
	case pgtype.DateOID:
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	return t.UTC().Truncate(time.Microsecond)
}
