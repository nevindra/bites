package pg

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// Check prepares every declared query, statement, feed, page and table against the database db
// reaches, and returns one error listing every one that does not fit, each with the line that
// declared it, or nil when all fit:
//
//	pg: 2 of 31 declarations do not fit the database:
//		users.go:12 pg.NewQuery[app.User]: column "emial" does not exist (SQLSTATE 42703)
//		users.go:20 pg.NewTable[app.User]("users"): the column "age" is text and cannot be read into User.Age (int)
//
// Preparing is Postgres's own parse and describe (no row is read or written), so an unknown table
// or column, a syntax error and a parameter whose type cannot be worked out are reported in its
// words. Each result is then compared with its T: a column T has no field for, a field no column
// fills, and a column whose type cannot be read into its field. A table's insert and update are
// prepared too, its fields' types held to its columns', and its columns read from pg_attribute: a
// NOT NULL column with no default that T has no field for (an Insert would fail), and a field
// tagged default whose column has none. A declaration that answers rows must be a NewQuery and one
// that answers none a NewStatement.
//
// Call it in main before the app starts, and in a test with pgtest.Check, so `go test` fails
// before a deploy does. It returns at once with the error of a database it cannot reach. Each
// declaration is prepared in a transaction (a savepoint when db is one) that is rolled back. A
// declaration made after Check ran is still usable; it is checked by the next Check.
func Check(ctx context.Context, db DB) error {
	if db == nil {
		return errors.New("pg.Check: the DB is nil: give the pool")
	}
	registry.mu.Lock()
	list := append([]declared(nil), registry.list...)
	registry.mu.Unlock()
	var problems []string
	broken := 0
	for _, d := range list {
		var mine []string
		for _, s := range d.statements() {
			ps, err := checkStmt(ctx, db, s)
			if err != nil {
				return fmt.Errorf("pg.Check: %s: %w", d.declaredAt(), err)
			}
			for _, p := range ps {
				mine = append(mine, d.declaredAt()+": "+p)
			}
		}
		if len(mine) > 0 {
			broken++
			problems = append(problems, mine...)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("pg: %d of %d declarations do not fit the database:\n\t%s", broken, len(list), strings.Join(problems, "\n\t"))
}

// checkStmt prepares one statement and compares what Postgres describes with its row type. The
// error is a database pg cannot work with; problems are what does not fit.
func checkStmt(ctx context.Context, db DB, s stmt) (problems []string, err error) {
	sub, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer sub.Rollback(context.WithoutCancel(ctx))
	conn := sub.Conn()
	desc, err := conn.PgConn().Prepare(ctx, "", s.sql, nil)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			msg := pe.Message + " (SQLSTATE " + pe.Code + ")"
			if pe.Hint != "" {
				msg += "; " + pe.Hint
			}
			return []string{msg}, nil
		}
		return nil, err
	}
	tm := conn.TypeMap()
	switch {
	case s.rt == nil && len(desc.Fields) > 0:
		return []string{fmt.Sprintf("answers rows (%s): a statement that answers rows is declared with pg.NewQuery[T], whose One and All read them", fieldNames(desc.Fields))}, nil
	case s.rt != nil && len(desc.Fields) == 0:
		return []string{"answers no rows: declare it with pg.NewStatement, whose Exec says how many rows it changed"}, nil
	case s.rt == nil:
		return nil, nil
	}
	fields := desc.Fields[:len(desc.Fields)-s.extra]
	if s.rt.scalar {
		if len(fields) != 1 {
			return []string{fmt.Sprintf("answers %d columns (%s) and reads them into %s, which holds one: select one column, or declare it with a struct whose fields are the columns", len(fields), fieldNames(fields), s.rt.t)}, nil
		}
		if !canScan(tm, fields[0].DataTypeOID, reflect.New(s.rt.t).Interface()) {
			problems = append(problems, fmt.Sprintf("the column %q is %s and cannot be read into %s: change the type, or cast the column in the SQL", fields[0].Name, typeName0(tm, fields[0].DataTypeOID), s.rt.t))
		}
		return problems, nil
	}
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = f.Name
	}
	if msg := matchColumns(s.rt, cols); msg != "" {
		problems = append(problems, strings.Split(msg, "; ")...)
	}
	for _, f := range fields {
		i, ok := s.rt.byCol[f.Name]
		if !ok {
			continue
		}
		fi := s.rt.fields[i]
		if !canScan(tm, f.DataTypeOID, scanTarget(fi)) {
			problems = append(problems, fmt.Sprintf("the column %q is %s and cannot be read into %s (%s): change the field's type, or cast the column in the SQL", f.Name, typeName0(tm, f.DataTypeOID), fi.goName, fi.typ))
		}
	}
	if s.table != nil {
		problems = append(problems, checkTable(ctx, sub, tm, s.table, desc.ParamOIDs)...)
	}
	return problems, nil
}

// checkTable holds a table's fields to its columns: the types of the insert's parameters, the
// NOT NULL columns with no default T lacks, and the default tags on columns with no default.
func checkTable(ctx context.Context, tx pgx.Tx, tm *pgtype.Map, t *tableFacts, params []uint32) []string {
	var problems []string
	for i, oid := range params {
		if i >= len(t.rt.fields) {
			break
		}
		f := t.rt.fields[i]
		if !canEncode(tm, oid, encodeSample(f)) {
			problems = append(problems, fmt.Sprintf("%s (%s) cannot be written to the column %q, which is %s: change the field's type", f.goName, f.typ, f.column, typeName0(tm, oid)))
		}
	}
	rows, err := tx.Query(ctx, `SELECT attname, attnotnull, (atthasdef OR attidentity <> '' OR attgenerated <> '') FROM pg_attribute WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped ORDER BY attnum`, t.ref)
	if err != nil {
		return append(problems, "reading its columns: "+err.Error())
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var notNull, hasDefault bool
		if err := rows.Scan(&name, &notNull, &hasDefault); err != nil {
			return append(problems, "reading its columns: "+err.Error())
		}
		i, ok := t.rt.byCol[name]
		switch {
		case !ok && notNull && !hasDefault:
			problems = append(problems, fmt.Sprintf("the column %q of %s is NOT NULL with no default, and %s has no field for it, so Insert cannot write a row: add the field", name, t.name, t.rt.t))
		case ok && t.rt.fields[i].def && !hasDefault:
			problems = append(problems, fmt.Sprintf("%s is tagged default, and the column %q of %s has no default, so a zero %s would be written as NULL: give the column a DEFAULT in a migration, or drop the tag", t.rt.fields[i].goName, name, t.name, t.rt.fields[i].goName))
		}
	}
	if err := rows.Err(); err != nil {
		problems = append(problems, "reading its columns: "+err.Error())
	}
	return problems
}

func fieldNames(fds []pgconn.FieldDescription) string {
	n := make([]string, len(fds))
	for i, f := range fds {
		n[i] = f.Name
	}
	return strings.Join(n, ", ")
}

func typeName0(tm *pgtype.Map, oid uint32) string {
	if t, ok := tm.TypeForOID(oid); ok {
		return t.Name
	}
	return "the type of OID " + strconv.FormatUint(uint64(oid), 10)
}

// scanTarget is what a row's field is read through: a pointer to it, or a **E for an Opt.
func scanTarget(f field) any {
	if f.opt {
		return reflect.New(reflect.PointerTo(f.optElem)).Interface()
	}
	return reflect.New(f.typ).Interface()
}

// encodeSample is a value of the field's type, to ask pgx whether it can write it.
func encodeSample(f field) any {
	t := f.typ
	if f.opt {
		t = f.optElem
	}
	if t.Kind() == reflect.Pointer {
		return reflect.New(t.Elem()).Interface()
	}
	return reflect.New(t).Elem().Interface()
}

// canScan asks pgx whether a column of oid can be read into target, in the format pgx will ask for.
func canScan(tm *pgtype.Map, oid uint32, target any) bool {
	return !failed(tm.PlanScan(oid, tm.FormatCodeForOID(oid), target))
}

func canEncode(tm *pgtype.Map, oid uint32, v any) bool {
	return tm.PlanEncode(oid, pgtype.BinaryFormatCode, v) != nil || tm.PlanEncode(oid, pgtype.TextFormatCode, v) != nil
}

// failed reports pgx's plan for a scan it cannot do. pgx does not export the type, so it is known
// by its name; TestCheckListsEveryDeclarationThatDoesNotFitWithTheLineThatDeclaredIt holds this to the pgx
// version the module requires.
func failed(p pgtype.ScanPlan) bool {
	return p == nil || reflect.TypeOf(p).String() == "*pgtype.scanPlanFail"
}
