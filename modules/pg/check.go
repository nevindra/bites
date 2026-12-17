package pg

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
)

// checkDecls prepares every declared query, statement, feed, page and table against the database
// db reaches, and returns one error listing every one that does not fit, each with the line that
// declared it, or nil when all fit (the words of Pool.Check). Only the declarations of the database
// db reaches are prepared (see Database). Pool.Check and pgtest.Check are its
// two callers. Each declaration is prepared in a transaction (a savepoint when db is one) that is
// rolled back.
func checkDecls(ctx context.Context, db DB) error {
	if db == nil {
		return errors.New("pg: checking the declarations: the DB is nil: give the pool")
	}
	mine, _ := databaseOf(db) // a DB that does not say is the default database's
	registry.mu.Lock()
	var list []declared
	for _, d := range registry.list {
		if d.forDatabase() == mine {
			list = append(list, d)
		}
	}
	registry.mu.Unlock()
	var problems []string
	broken := 0
	for _, d := range list {
		var mine []string
		for _, s := range d.statements() {
			ps, err := checkStmt(ctx, db, s)
			if err != nil {
				return fmt.Errorf("pg: checking %s: %w", d.declaredAt(), err)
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
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		sub.Rollback(c)
	}()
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
	if s.keys != nil && len(desc.ParamOIDs) > 0 {
		if p := checkKeys(tm, desc.ParamOIDs[0], s.keys); p != "" {
			problems = append(problems, p)
		}
	}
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
		if !canScanType(tm, fields[0].DataTypeOID, s.rt.t, s.rt.text) {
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
		if !canScanField(tm, f.DataTypeOID, fi) {
			problems = append(problems, fmt.Sprintf("the column %q is %s and cannot be read into %s (%s): change the field's type, or cast the column in the SQL", f.Name, typeName0(tm, f.DataTypeOID), fi.goName, fi.typ))
		}
	}
	if s.table != nil {
		problems = append(problems, checkTable(ctx, sub, tm, s.table, desc.ParamOIDs)...)
	}
	for _, c := range s.order {
		for _, f := range fields {
			if f.Name != c || f.TableOID == 0 {
				continue // an expression or a compound query: its NULLs cannot be told
			}
			p, err := checkOrderColumn(ctx, sub, s.sql, c, f.TableOID, f.TableAttributeNumber)
			if err != nil {
				return nil, err
			}
			if p != "" {
				problems = append(problems, p)
			}
		}
	}
	return problems, nil
}

// checkOrderColumn refuses a Feed's order column that its table allows to be NULL: the next page
// starts where (columns) > (the last row's), which is not true of a row with a NULL, so such a row
// is skipped with no word. A view and a foreign table say nothing of their columns, and a SQL that
// holds "column IS NOT NULL" keeps the NULLs out itself.
func checkOrderColumn(ctx context.Context, tx pgx.Tx, sql, column string, table uint32, att uint16) (string, error) {
	var notNull bool
	var kind, name, attname string
	err := tx.QueryRow(ctx, `SELECT a.attnotnull OR t.typnotnull, c.relkind::text, c.oid::regclass::text, a.attname::text
		FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid
		WHERE a.attrelid = $1 AND a.attnum = $2`, table, int16(att)).Scan(&notNull, &kind, &name, &attname)
	if err != nil {
		return "", fmt.Errorf("reading the order's column %q: %w", column, err)
	}
	if notNull || kind != "r" && kind != "p" || saysNotNull(sql, attname) || saysNotNull(sql, column) {
		return "", nil
	}
	return fmt.Sprintf("the order's column %q is %s.%s, which may be NULL, and a row with NULL there is never paged past: make it NOT NULL in a migration (ALTER TABLE %s ALTER COLUMN %s SET NOT NULL), add %s IS NOT NULL to the WHERE, or order by a NOT NULL column", column, name, attname, name, attname, attname), nil
}

// saysNotNull reports whether sql holds "column IS NOT NULL", the column quoted or not.
func saysNotNull(sql, column string) bool {
	return regexp.MustCompile(`(?i)(^|[^a-z0-9_$])"?` + regexp.QuoteMeta(column) + `"?\s+is\s+not\s+null\b`).MatchString(sql)
}

// checkKeys holds the $1 of a Keyed to an array whose element is the keys' type, so Load's keys
// are sent as one array and matched with = ANY($1).
func checkKeys(tm *pgtype.Map, oid uint32, k reflect.Type) string {
	name := typeName0(tm, oid)
	if !strings.HasPrefix(name, "_") {
		return fmt.Sprintf("$1 is %s, one value, and Load sends the keys as an array: write the condition as key_column = ANY($1)", name)
	}
	if !canEncode(tm, oid, reflect.MakeSlice(reflect.SliceOf(k), 1, 1).Interface()) {
		return fmt.Sprintf("$1 is an array of %s, and the keys are %s, which cannot be written to it: make K the Go type of the key column, or cast $1 in the SQL", strings.TrimPrefix(name, "_"), k)
	}
	return ""
}

// checkTable holds a table's fields to its columns: the types of the insert's parameters, the
// NOT NULL columns with no default T lacks, and the default tags on columns with no default.
func checkTable(ctx context.Context, tx pgx.Tx, tm *pgtype.Map, t *tableFacts, params []uint32) []string {
	var problems []string
	var written []field // the insert's parameters: every field but the updated ones
	for _, f := range t.rt.fields {
		if !f.upd {
			written = append(written, f)
		}
	}
	for i, oid := range params {
		if i >= len(written) {
			break
		}
		f := written[i]
		if !canEncodeField(tm, oid, f) {
			problems = append(problems, fmt.Sprintf("%s (%s) cannot be written to the column %q, which is %s: change the field's type", f.goName, f.typ, f.column, typeName0(tm, oid)))
		}
	}
	rows, err := tx.Query(ctx, `SELECT attname, attnotnull, (atthasdef OR attidentity <> '' OR attgenerated <> ''), attidentity = 'a', attgenerated <> '' FROM pg_attribute WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped ORDER BY attnum`, t.ref)
	if err != nil {
		return append(problems, "reading its columns: "+err.Error())
	}
	defer rows.Close()
	generatedCols := map[string]bool{}
	for rows.Next() {
		var name string
		var notNull, hasDefault, always, generated bool
		if err := rows.Scan(&name, &notNull, &hasDefault, &always, &generated); err != nil {
			return append(problems, "reading its columns: "+err.Error())
		}
		if generated {
			generatedCols[name] = true
		}
		i, ok := t.rt.byCol[name]
		switch {
		case !ok && notNull && !hasDefault:
			problems = append(problems, fmt.Sprintf("the column %q of %s is NOT NULL with no default, and %s has no field for it, so Insert cannot write a row: add the field", name, t.name, t.rt.t))
		case ok && generated && !t.rt.fields[i].upd:
			problems = append(problems, fmt.Sprintf("the column %q of %s is GENERATED ALWAYS, which refuses a written value, and %s is not tagged updated: tag the field db:\",updated\" so Insert and Update leave it to Postgres and read it back", name, t.name, t.rt.fields[i].goName))
		case ok && always && !t.rt.fields[i].def:
			hint := `db:",default"`
			if t.rt.fields[i].key {
				hint = `db:",key,default"`
			}
			problems = append(problems, fmt.Sprintf("the column %q of %s is GENERATED ALWAYS AS IDENTITY, which refuses a value, and %s is not tagged default, so Insert would write it and Postgres would refuse the row: tag the field %s", name, t.name, t.rt.fields[i].goName, hint))
		case ok && t.rt.fields[i].def && !hasDefault:
			problems = append(problems, fmt.Sprintf("%s is tagged default, and the column %q of %s has no default, so a zero %s would be written as NULL: give the column a DEFAULT in a migration, or drop the tag", t.rt.fields[i].goName, name, t.name, t.rt.fields[i].goName))
		case ok && t.rt.fields[i].upd && !generated && !hasDefault:
			problems = append(problems, fmt.Sprintf("%s is tagged updated, and the column %q of %s has no default, so Insert, which never writes it, would leave it NULL: give the column DEFAULT now() in a migration", t.rt.fields[i].goName, name, t.name))
		}
	}
	if err := rows.Err(); err != nil {
		problems = append(problems, "reading its columns: "+err.Error())
	}
	rows.Close()
	for _, f := range t.rt.fields {
		if f.upd && !generatedCols[f.column] {
			problems = append(problems, checkUpdatedTrigger(ctx, tx, t, f)...)
		}
	}
	return problems
}

// checkUpdatedTrigger holds a field tagged updated to a trigger that sets its column: an enabled
// BEFORE UPDATE row trigger on the table, with no column list (UPDATE OF) and no WHEN, so it fires
// on every update, whose function names the column as a word. The function is not run, so a trigger
// that names the column and does not set it passes; one that is missing, disabled, AFTER, per
// statement, limited to some updates, or that sets another column is refused.
func checkUpdatedTrigger(ctx context.Context, tx pgx.Tx, t *tableFacts, f field) []string {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_trigger tg JOIN pg_proc p ON p.oid = tg.tgfoid
		WHERE tg.tgrelid = $1::regclass AND NOT tg.tgisinternal AND tg.tgenabled <> 'D'
		AND tg.tgtype & 1 = 1 AND tg.tgtype & 2 = 2 AND tg.tgtype & 16 = 16
		AND cardinality(tg.tgattr::int2[]) = 0 AND tg.tgqual IS NULL
		AND p.prosrc ~* ('\m' || $2 || '\M')`, t.ref, f.column).Scan(&n)
	if err != nil {
		return []string{"reading its triggers: " + err.Error()}
	}
	if n > 0 {
		return nil
	}
	table := t.name
	if _, name, ok := strings.Cut(t.name, "."); ok {
		table = name
	}
	return []string{fmt.Sprintf("%s is tagged updated, and %s has no BEFORE UPDATE row trigger that sets the column %q, so an update would leave it as it was: add one in a migration, CREATE FUNCTION set_%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.%s := now(); RETURN NEW; END $$; CREATE TRIGGER %s_%s BEFORE UPDATE ON %s FOR EACH ROW EXECUTE FUNCTION set_%s();", f.goName, t.name, f.column, f.column, f.column, table, f.column, t.name, f.column)}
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

func isTextOID(tm *pgtype.Map, oid uint32, isDate bool) bool {
	if isDate && oid == pgtype.DateOID {
		return true
	}
	switch oid {
	case pgtype.TextOID, pgtype.VarcharOID, pgtype.BPCharOID, pgtype.NameOID:
		return true
	}
	if _, known := tm.TypeForOID(oid); !known {
		return canScan(tm, oid, new(string))
	}
	return false
}

func canScanType(tm *pgtype.Map, oid uint32, t reflect.Type, text bool) bool {
	if text {
		return isTextOID(tm, oid, t == dateType)
	}
	return canScan(tm, oid, reflect.New(t).Interface())
}

func canScanField(tm *pgtype.Map, oid uint32, f field) bool {
	if f.text {
		elem := f.typ
		if f.opt {
			elem = f.optElem
		} else if f.ptr {
			elem = f.ptrElem
		}
		return canScanType(tm, oid, elem, true)
	}
	return canScan(tm, oid, scanTarget(f))
}

func canEncode(tm *pgtype.Map, oid uint32, v any) bool {
	return tm.PlanEncode(oid, pgtype.BinaryFormatCode, v) != nil || tm.PlanEncode(oid, pgtype.TextFormatCode, v) != nil
}

func canEncodeField(tm *pgtype.Map, oid uint32, f field) bool {
	t := f.typ
	if f.opt {
		t = f.optElem
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if isTextMarshaler(t) {
		return isTextOID(tm, oid, t == dateType)
	}
	return canEncode(tm, oid, encodeSample(f))
}

// failed reports pgx's plan for a scan it cannot do. pgx does not export the type, so it is known
// by its name; TestCheckListsEveryDeclarationThatDoesNotFitWithTheLineThatDeclaredIt holds this to the pgx
// version the module requires.
func failed(p pgtype.ScanPlan) bool {
	return p == nil || reflect.TypeOf(p).String() == "*pgtype.scanPlanFail"
}

func init() {
	checkhook.Isolate = func(pool any) {
		if p, ok := pool.(*Pool); ok {
			pools.mu.Lock()
			p.test = true
			pools.mu.Unlock()
		}
	}
	checkhook.Target = func(db any) bites.Migrator {
		if p := poolOf(db); p != nil && p.database != nil {
			return p
		}
		return nil // not a nil *Pool in the interface
	}
	checkhook.Decls = func(ctx context.Context, db any) error {
		d, ok := db.(DB)
		if !ok {
			return fmt.Errorf("pg: checking the declarations: %T is not a pg.DB: give the pool or the transaction of pgtest.Begin", db)
		}
		return checkDecls(ctx, d)
	}
}

// poolOf is the Pool db is, observed or not, and nil for any other DB.
func poolOf(db any) *Pool {
	switch v := db.(type) {
	case *Pool:
		return v
	case *obsDB:
		return poolOf(v.DB)
	case *obsPool:
		return poolOf(v.DB)
	}
	return nil
}
