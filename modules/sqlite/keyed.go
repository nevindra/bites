package sqlite

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"time"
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
	bound bool // K is written as it is bound (a time, a driver.Valuer, a type with a text form), not as encoding/json writes it
	plans planCache
}

// NewKeyed declares a statement whose rows fill T and are grouped by the key column, at package
// level so Pool.Check prepares it before the first request:
//
//	var linesOf = sqlite.NewKeyed[int64, Line](`SELECT id, order_id, sku, qty FROM lines
//		WHERE order_id IN (SELECT value FROM json_each($1)) ORDER BY id`, "order_id")
//
//	page, err := ordersOf.Fetch(ctx, h.db, in.FeedQuery, user)
//	ids := make([]int64, len(page.Items))
//	for i, o := range page.Items {
//		ids[i] = o.ID
//	}
//	lines, err := linesOf.Load(ctx, h.db, ids) // lines[o.ID] is the lines of o, in the SQL's order
//
// $1 is the keys, bound as one JSON array, since SQLite has no array and no = ANY: the SQL reads
// the rows of every key with IN (SELECT value FROM json_each($1)), and further placeholders
// ($2 ...) are the arguments Load is given after the keys. A key is written to the array as it
// is stored: a number for an integer, a string for a string, and the text a time, a uuid.UUID or
// a bites.ULID is bound as. key is the column of T whose value says which key a row
// belongs to; its field must be of type K and never NULL. The same declaration reads the one row
// of each key (the author of every post: FROM users WHERE id IN (SELECT value FROM
// json_each($1)), key "id"). NewKeyed panics, naming the line, for what NewQuery panics for, SQL
// that does not read json_each($1), a T that is one value, a key T has no field for, and a key
// field that is not of type K or may be NULL. The option sqlite.On binds it to a database other
// than the default (see Database).
func NewKeyed[K comparable, T any](sql string, key string, opts ...DeclOption) *Keyed[K, T] {
	kind := "sqlite.NewKeyed[" + typeName[K]() + ", " + typeName[T]() + "]"
	q := &Keyed[K, T]{decl: newDecl(kind, sql, databaseOpt(kind, opts))}
	q.rt = rowTypeFor[T](q.where)
	if !q.facts.jsonEach {
		panic(fmt.Errorf("%s: the SQL does not read json_each($1): Load binds the keys as one JSON array, so read the rows of every key with WHERE %s IN (SELECT value FROM json_each($1))", q.where, key))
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
		panic(fmt.Errorf("%s: the key column %q is %s (%s), and the keys are %s: make the field %s, or declare sqlite.NewKeyed[%s, %s]", q.where, key, q.key.goName, q.key.typ, k, k, q.key.typ, q.rt.t))
	}
	q.bound = k == timeType || k.Implements(valuerType) || k.Implements(marshalType)
	register(q)
	return q
}

// keyValue is a key as it is bound and stored: what CheckNamedValue binds it as, or what its
// driver.Valuer says (bites.ULID is stored as the text of a uuid).
func keyValue(k any) (any, error) {
	v, ok, err := bindValue(k)
	if err != nil || ok {
		return v, err
	}
	if vr, isValuer := k.(driver.Valuer); isValuer {
		return vr.Value()
	}
	return k, nil
}

func (q *Keyed[K, T]) declaredAt() string { return q.where }
func (q *Keyed[K, T]) statements() []stmt {
	return []stmt{{sql: q.sql, rt: q.rt}}
}

// Load runs the statement once for every key and returns the rows of each key, in the order the
// SQL gives them: every key asked is in the map, with an empty slice, never nil, when it has no
// row, so out[k] is read without a check. No key sends nothing and returns an empty map. A key
// given twice is sent once. A time.Time key is matched as a time is stored, in UTC to the
// millisecond, and the map is keyed by the values given, so two keys that are one stored instant
// (two zones, a difference below a millisecond) each get its rows. The arguments after keys fill $2, $3 ... as for Query.All. More keys
// than MaxKeys is an error before anything is sent, and a row whose key was not asked is an error
// naming the declaration (a WHERE that does not hold the key column to $1 reads other keys' rows).
func (q *Keyed[K, T]) Load(ctx context.Context, db DB, keys []K, args ...any) (map[K][]T, error) {
	if err := q.before(db, 1+len(args)); err != nil {
		return nil, err
	}
	if len(keys) > MaxKeys {
		return nil, fmt.Errorf("sqlite: %s: given %d keys, more than the %d one load takes: read the parents a page at a time (sqlite.FeedQuery bounds a page at 100), and load the rows of each page", q.named(), len(keys), MaxKeys)
	}
	out := make(map[K][]T, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	send := make([]K, 0, len(keys))
	// A time is stored in one form and compares in another, so a row is matched to the keys given
	// by the stored form; nil for keys that are not times.
	var instants map[string][]K
	if q.key.typ == timeType {
		instants = make(map[string][]K, len(keys))
	}
	for _, k := range keys {
		if _, seen := out[k]; seen {
			continue
		}
		out[k] = []T{}
		if instants != nil {
			at := writeTime(any(k).(time.Time))
			instants[at] = append(instants[at], k)
			if len(instants[at]) > 1 {
				continue
			}
		}
		send = append(send, k)
	}
	var array []byte
	var err error
	if q.bound {
		vals := make([]any, len(send))
		for i, k := range send {
			if vals[i], err = keyValue(k); err != nil {
				return nil, fmt.Errorf("sqlite: %s: the key %v cannot be bound: %w", q.named(), k, err)
			}
		}
		array, err = json.Marshal(vals)
	} else {
		array, err = json.Marshal(send)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: %s: the keys cannot be written as a JSON array: %w", q.named(), err)
	}
	rows, err := readAll[T](ctx, db, &q.decl, q.rt, &q.plans, q.sql, append([]any{string(array)}, args...), 0, nil, nil)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		// The field's address, not its value, so reading the key boxes nothing.
		k := *reflect.ValueOf(&rows[i]).Elem().FieldByIndex(q.key.index).Addr().Interface().(*K)
		if instants == nil {
			if list, asked := out[k]; asked {
				out[k] = append(list, rows[i])
				continue
			}
		} else if asked := instants[writeTime(any(k).(time.Time))]; asked != nil {
			for _, k := range asked {
				out[k] = append(out[k], rows[i])
			}
			continue
		}
		return nil, fmt.Errorf("sqlite: %s: read a row whose %s is %v, which was not among the keys: hold the key column to the keys in the WHERE (%s IN (SELECT value FROM json_each($1)))", q.named(), q.key.column, k, q.key.column)
	}
	return out, nil
}
