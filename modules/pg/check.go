package pg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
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
	tables := tableCache{}
	for _, d := range list {
		var mine []string
		for _, s := range d.statements() {
			ps, err := checkStmt(ctx, db, tables, s)
			if err != nil {
				return fmt.Errorf("pg: checking %s: %w", d.declaredAt(), err)
			}
			for _, p := range ps {
				// A declaration's statements share its row and its tables, so one mistake is found
				// by each.
				if line := d.declaredAt() + ": " + p; !slices.Contains(mine, line) {
					mine = append(mine, line)
				}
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
func checkStmt(ctx context.Context, db DB, tables tableCache, s stmt) (problems []string, err error) {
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
		if p := checkKeys(ctx, sub, tm, desc.ParamOIDs[0], s.keys); p != "" {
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
		} else if !takesNULL(tm, fields[0].DataTypeOID, field{typ: s.rt.t, text: s.rt.text}) {
			p, err := checkNULL(ctx, sub, tables, parseStatement(s.sql), s, fields[0], nil)
			if err != nil {
				return nil, err
			}
			if p != "" {
				problems = append(problems, p)
			}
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
	var text *statementText // read only when a field takes no NULL
	for _, f := range fields {
		i, ok := s.rt.byCol[f.Name]
		if !ok {
			continue
		}
		fi := s.rt.fields[i]
		if !canScanField(tm, f.DataTypeOID, fi) {
			problems = append(problems, fmt.Sprintf("the column %q is %s and cannot be read into %s (%s): change the field's type, or cast the column in the SQL", f.Name, typeName0(tm, f.DataTypeOID), fi.goName, fi.typ))
			continue
		}
		// The order's own check speaks of a Feed's order column.
		if f.TableOID == 0 || slices.Contains(s.order, f.Name) || takesNULL(tm, f.DataTypeOID, fi) {
			continue
		}
		if text == nil {
			text = parseStatement(s.sql)
		}
		p, err := checkNULL(ctx, sub, tables, text, s, f, &fi)
		if err != nil {
			return nil, err
		}
		if p != "" {
			problems = append(problems, p)
		}
	}
	if s.table != nil {
		problems = append(problems, checkTable(ctx, sub, tm, s.table, desc.ParamOIDs)...)
	}
	if len(s.order) > 0 {
		osql := s.orderSQL
		if osql == "" {
			osql = s.sql
		}
		facts, ordered := readSQL(osql), parseStatement(osql)
		for _, c := range s.order {
			for _, f := range fields {
				if f.Name != c {
					continue
				}
				if p := checkCursorValue(tm, f, s.rt.fields[s.rt.byCol[c]]); p != "" {
					problems = append(problems, p)
				}
				if f.TableOID == 0 {
					if p := checkOrderExpression(ordered, c); p != "" {
						problems = append(problems, p)
					}
					continue
				}
				p, err := checkOrderColumn(ctx, sub, tables, ordered, facts, c, f.TableOID, f.TableAttributeNumber)
				if err != nil {
					return nil, err
				}
				if p != "" {
					problems = append(problems, p)
				}
			}
		}
	}
	return problems, nil
}

// tableColumns is what Check reads of a table's columns from the catalog, and of the table.
type tableColumns struct {
	relkind string
	name    string // as a statement would name it, qualified when the search_path does not reach it
	relname string
	columns map[uint16]tableColumn
	checks  [][]uint16 // the columns of each CHECK constraint that names more than one
}

type tableColumn struct {
	name      string
	notNull   bool // the column or its domain is NOT NULL
	generated bool
}

// tableCache holds the tables one Check has read.
type tableCache map[uint32]*tableColumns

func (tc tableCache) get(ctx context.Context, tx pgx.Tx, table uint32) (*tableColumns, error) {
	if t, ok := tc[table]; ok {
		return t, nil
	}
	rows, err := tx.Query(ctx, `SELECT c.relkind::text, c.oid::regclass::text, c.relname::text, a.attnum, a.attname::text,
			a.attnotnull OR t.typnotnull, a.attgenerated <> ''
		FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid JOIN pg_type t ON t.oid = a.atttypid
		WHERE c.oid = $1 AND a.attnum > 0 AND NOT a.attisdropped`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	t := &tableColumns{columns: map[uint16]tableColumn{}}
	for rows.Next() {
		var att int16
		var c tableColumn
		if err := rows.Scan(&t.relkind, &t.name, &t.relname, &att, &c.name, &c.notNull, &c.generated); err != nil {
			return nil, err
		}
		t.columns[uint16(att)] = c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	checks, err := tx.Query(ctx, `SELECT conkey FROM pg_constraint WHERE conrelid = $1 AND contype = 'c' AND cardinality(conkey) > 1`, table)
	if err != nil {
		return nil, err
	}
	if t.checks, err = pgx.CollectRows(checks, func(row pgx.CollectableRow) (atts []uint16, err error) {
		var raw []int16
		err = row.Scan(&raw)
		for _, a := range raw {
			atts = append(atts, uint16(a))
		}
		return atts, err
	}); err != nil {
		return nil, err
	}
	tc[table] = t
	return t, nil
}

// takesNULL says whether a row's field can be given a NULL column: an Opt, a pointer, or a type
// pgx reads NULL into (a slice, a map, a json.RawMessage, a sql.Scanner that takes nil). It asks
// pgx's own scan plan, as the row is read.
func takesNULL(tm *pgtype.Map, oid uint32, f field) (ok bool) {
	if f.opt || f.ptr || f.typ.Kind() == reflect.Pointer {
		return true
	}
	if f.text {
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false // a Scanner that panics on nil fails on the first NULL too
		}
	}()
	target := reflect.New(f.typ).Interface()
	plan := tm.PlanScan(oid, tm.FormatCodeForOID(oid), target)
	return plan != nil && plan.Scan(nil, target) == nil
}

// checkNULL refuses a column that its table allows to be NULL and that is read into a field that
// takes no NULL, when nothing in the statement can have kept the NULLs out: the first such row
// would be an error at run time. fi is nil for a row of one value. It says nothing where it cannot
// tell: an expression, a view, a generated column, a condition that names the column, or a
// statement that itself writes it.
func checkNULL(ctx context.Context, tx pgx.Tx, tables tableCache, text *statementText, s stmt, f pgconn.FieldDescription, fi *field) (string, error) {
	if f.TableOID == 0 {
		return "", nil
	}
	t, err := tables.get(ctx, tx, f.TableOID)
	if err != nil {
		return "", fmt.Errorf("reading the column %q: %w", f.Name, err)
	}
	col, ok := t.columns[f.TableAttributeNumber]
	if !ok || t.relkind != "r" && t.relkind != "p" || col.notNull || col.generated {
		return "", nil
	}
	ref := columnRef{column: col.name, result: f.Name, table: t.relname, source: text.sourceOf(f.Name)}
	if text.excludesNull(ref) || s.table == nil && text.writesColumn(col.name) {
		return "", nil
	}
	// A CHECK may tie this column's NULL to that of one the statement filters.
	for _, atts := range t.checks {
		if !slices.Contains(atts, f.TableAttributeNumber) {
			continue
		}
		for _, att := range atts {
			other := t.columns[att].name
			if att != f.TableAttributeNumber && text.excludesNull(columnRef{column: other, result: other, table: t.relname}) {
				return "", nil
			}
		}
	}
	into, way := "", ""
	switch {
	case fi == nil:
		into = s.rt.t.String()
		way = fmt.Sprintf("read it into a struct with one bites.Opt field, select coalesce(%s, ...) AS %s", col.name, f.Name)
	case slices.Contains(s.sorted, f.Name):
		into = fmt.Sprintf("%s (%s)", fi.goName, fi.typ)
		way = fmt.Sprintf("select coalesce(%s, ...) AS %s", col.name, f.Name)
	default:
		into = fmt.Sprintf("%s (%s)", fi.goName, fi.typ)
		way = fmt.Sprintf("make the field a bites.Opt[%s] or a pointer, select coalesce(%s, ...) AS %s", fi.typ, col.name, f.Name)
	}
	return fmt.Sprintf("the column %q is %s.%s, which may be NULL, and it is read into %s, which takes no NULL, so the first such row is an error: %s, add %s IS NOT NULL to the WHERE, or make the column NOT NULL in a migration (ALTER TABLE %s ALTER COLUMN %s SET NOT NULL)", f.Name, t.name, col.name, into, way, col.name, t.name, col.name), nil
}

// checkCursorValue refuses a Feed's order column that its float field does not hold exactly. The
// cursor is made of the field's value and compared with the column's, so another value starts the
// next page before the last row, which repeats it for ever, or after rows that tie, which are lost.
func checkCursorValue(tm *pgtype.Map, f pgconn.FieldDescription, fi field) string {
	var digits int // the decimal digits the field holds exactly
	switch fi.typ.Kind() {
	case reflect.Float32:
		digits = 6
	case reflect.Float64:
		digits = 15
	default:
		return ""
	}
	switch {
	case f.DataTypeOID == pgtype.Float8OID && fi.typ.Kind() == reflect.Float32:
		return fmt.Sprintf("the order's column %q is float8 and is read into %s (%s), which cannot hold every value of it, so the cursor would hold another number than the last row's and a page would repeat rows or skip them: make the field a float64", f.Name, fi.goName, fi.typ)
	case f.DataTypeOID != pgtype.NumericOID:
		return ""
	}
	// A declared numeric(p, s) has the type modifier (p << 16 | s) + 4; -1 is any number of digits.
	if precision := (f.TypeModifier - 4) >> 16 & 0xffff; f.TypeModifier >= 4 && int(precision) <= digits {
		return ""
	}
	return fmt.Sprintf("the order's column %q is %s and is read into %s (%s), which cannot hold every value of it, so the cursor would hold another number than the last row's and a page would repeat rows or skip them: select it as %s::float8 (an aggregate as coalesce(..., 0)::float8 AS %s), make the field a pgtype.Numeric, or declare the column numeric(p, s) with p at most %d", f.Name, typeName0(tm, f.DataTypeOID), fi.goName, fi.typ, f.Name, f.Name, digits)
}

// checkOrderExpression refuses a Feed's order by an expression that may be NULL, since a row with
// NULL there is never paged past. A column of a compound query or of a function is left alone.
func checkOrderExpression(text *statementText, column string) string {
	if text.compound() || !text.nullableExpression(column) || text.saysNotNull(columnRef{column: column, result: column, visible: true}) {
		return ""
	}
	return fmt.Sprintf("the order's column %q is an expression, which may be NULL, and a row with NULL there is never paged past: select it as coalesce(..., <a value>) AS %s, or wrap the query and keep the NULLs out: SELECT * FROM (...) AS t WHERE %s IS NOT NULL", column, column, column)
}

// checkOrderColumn refuses a Feed's order column that may be NULL in the query result: the next
// page starts where (columns) > (the last row's), which is not true of a row with a NULL, so such
// a row is skipped with no word. A view and a foreign table say nothing of their columns. When the
// query has an outer join or grouping sets (ROLLUP, CUBE, GROUPING SETS), a table's NOT NULL does
// not guarantee the result column is non-null unless the outer WHERE holds "column IS NOT NULL".
func checkOrderColumn(ctx context.Context, tx pgx.Tx, tables tableCache, text *statementText, facts sqlFacts, column string, table uint32, att uint16) (string, error) {
	t, err := tables.get(ctx, tx, table)
	if err != nil {
		return "", fmt.Errorf("reading the order's column %q: %w", column, err)
	}
	if t.relkind != "r" && t.relkind != "p" {
		return "", nil
	}
	col := t.columns[att]
	name, attname := t.name, col.name
	if text.saysNotNull(columnRef{column: attname, result: column, table: t.relname, source: text.sourceOf(column)}) {
		return "", nil
	}
	if col.notNull && !facts.outer && !facts.sets {
		return "", nil
	}
	if col.notNull {
		why := "the SQL has an outer join"
		if !facts.outer {
			why = "the SQL groups by ROLLUP, CUBE or GROUPING SETS"
		}
		return fmt.Sprintf("the order's column %q is %s.%s, which may be NULL because %s, and a row with NULL there is never paged past: add %s IS NOT NULL to the WHERE, or order by a non-nullable column", column, name, attname, why, attname), nil
	}
	return fmt.Sprintf("the order's column %q is %s.%s, which may be NULL, and a row with NULL there is never paged past: make it NOT NULL in a migration (ALTER TABLE %s ALTER COLUMN %s SET NOT NULL), add %s IS NOT NULL to the WHERE, or order by a NOT NULL column", column, name, attname, name, attname, attname), nil
}

// checkKeys holds the $1 of a Keyed to an array whose element is the keys' type, so Load's keys
// are sent as one array and matched with = ANY($1). Custom ENUM and domain arrays that pgx's
// built-in TypeMap does not register are resolved through pg_type.
func checkKeys(ctx context.Context, tx pgx.Tx, tm *pgtype.Map, oid uint32, k reflect.Type) string {
	if pt, ok := tm.TypeForOID(oid); ok {
		if !strings.HasPrefix(pt.Name, "_") {
			return fmt.Sprintf("$1 is %s, one value, and Load sends the keys as an array: write the condition as key_column = ANY($1)", pt.Name)
		}
		if !canEncode(tm, oid, reflect.MakeSlice(reflect.SliceOf(k), 1, 1).Interface()) {
			return fmt.Sprintf("$1 is an array of %s, and the keys are %s, which cannot be written to it: make K the Go type of the key column, or cast $1 in the SQL", strings.TrimPrefix(pt.Name, "_"), k)
		}
		return ""
	}
	var typName, typCat, elemName, elemCat string
	var elemOID, elemBase uint32
	err := tx.QueryRow(ctx, `SELECT t.typname::text, t.typcategory::text, t.typelem,
		COALESCE(e.typname::text, ''), COALESCE(e.typcategory::text, ''), COALESCE(e.typbasetype, 0)
		FROM pg_type t LEFT JOIN pg_type e ON e.oid = t.typelem WHERE t.oid = $1`, oid).
		Scan(&typName, &typCat, &elemOID, &elemName, &elemCat, &elemBase)
	if err != nil {
		name := typeName0(tm, oid)
		return fmt.Sprintf("$1 is %s, one value, and Load sends the keys as an array: write the condition as key_column = ANY($1)", name)
	}
	if typCat != "A" || elemOID == 0 {
		return fmt.Sprintf("$1 is %s, one value, and Load sends the keys as an array: write the condition as key_column = ANY($1)", typName)
	}
	if elemCat == "E" {
		if k.Kind() == reflect.String || isTextMarshaler(k) || k.Implements(valuerType) {
			return ""
		}
		return fmt.Sprintf("$1 is an array of %s, and the keys are %s, which cannot be written to it: make K the Go type of the key column, or cast $1 in the SQL", elemName, k)
	}
	targetOID := elemOID
	if elemBase != 0 {
		targetOID = elemBase
	}
	sample := reflect.New(k).Elem().Interface()
	if canEncode(tm, targetOID, sample) || (isTextMarshaler(k) && isTextOID(tm, targetOID, k == dateType)) || k.Kind() == reflect.String && elemCat == "S" {
		return ""
	}
	return fmt.Sprintf("$1 is an array of %s, and the keys are %s, which cannot be written to it: make K the Go type of the key column, or cast $1 in the SQL", elemName, k)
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
// on every update, whose function body names the column as a word OR whose trigger arguments name
// the column (generic triggers such as moddatetime(updated_at) or PL/pgSQL TG_ARGV functions). The
// function is not run, so a trigger that names the column and does not set it passes; one that is
// missing, disabled, AFTER, per statement, limited to some updates, or that sets another column is
// refused.
func checkUpdatedTrigger(ctx context.Context, tx pgx.Tx, t *tableFacts, f field) []string {
	rows, err := tx.Query(ctx, `SELECT p.prosrc, tg.tgargs FROM pg_trigger tg JOIN pg_proc p ON p.oid = tg.tgfoid
		WHERE tg.tgrelid = $1::regclass AND NOT tg.tgisinternal AND tg.tgenabled <> 'D'
		AND tg.tgtype & 1 = 1 AND tg.tgtype & 2 = 2 AND tg.tgtype & 16 = 16
		AND cardinality(tg.tgattr::int2[]) = 0 AND tg.tgqual IS NULL`, t.ref)
	if err != nil {
		return []string{"reading its triggers: " + err.Error()}
	}
	defer rows.Close()
	colRe := regexp.MustCompile(`(?i)(?:^|[^a-z0-9_$])` + regexp.QuoteMeta(f.column) + `(?:[^a-z0-9_$]|$)`)
	matched := false
	for rows.Next() {
		var prosrc string
		var tgargs []byte
		if err := rows.Scan(&prosrc, &tgargs); err != nil {
			return []string{"reading its triggers: " + err.Error()}
		}
		if colRe.MatchString(prosrc) {
			matched = true
			break
		}
		for _, arg := range bytes.Split(tgargs, []byte{0}) {
			if len(arg) > 0 && strings.EqualFold(string(arg), f.column) {
				matched = true
				break
			}
		}
		if matched {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return []string{"reading its triggers: " + err.Error()}
	}
	if matched {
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
	return canScan(tm, oid, reflect.New(t).Interface()) && readsType(tm, oid, t, false)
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
	return canScan(tm, oid, scanTarget(f)) && readsType(tm, oid, f.typ, f.opt)
}

// readsType says whether a value of the type oid can be read into t. pgx plans a type it does not
// know (an enum, an extension's) by the Go type and reads its text, so an int or a bool passes the
// planner and fails on the first row: only what is read from text does.
func readsType(tm *pgtype.Map, oid uint32, t reflect.Type, opt bool) bool {
	if _, known := tm.TypeForOID(oid); known {
		return true
	}
	if opt {
		t = t.Field(0).Type
	}
	return readsText(t)
}

var textScannerType = reflect.TypeFor[pgtype.TextScanner]()

func readsText(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if p := reflect.PointerTo(t); p.Implements(scannerType) || p.Implements(unmarshalType) || p.Implements(textScannerType) {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Interface:
		return true
	case reflect.Slice:
		return t.Elem().Kind() == reflect.Uint8 || readsText(t.Elem())
	}
	return false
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
	checkhook.SendBatch = func(ctx context.Context, db any, b *pgx.Batch) (pgx.BatchResults, bool, error) {
		p, ok := db.(*Pool)
		if !ok {
			return nil, false, nil
		}
		c, err := p.conn(ctx)
		if err != nil {
			return nil, true, err
		}
		return &poolBatchResults{BatchResults: c.SendBatch(ctx, b), p: p, c: c}, true, nil
	}
}

type poolBatchResults struct {
	pgx.BatchResults
	p *Pool
	c *pgxpool.Conn
}

func (r *poolBatchResults) Close() error {
	err := r.BatchResults.Close()
	if r.c != nil {
		if conn := r.c.Conn().PgConn(); !conn.IsClosed() && !conn.IsBusy() && conn.TxStatus() != 'I' {
			_, _ = r.c.Exec(context.Background(), "ROLLBACK")
		}
		r.p.release(r.c)
		r.c = nil
	}
	return err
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
