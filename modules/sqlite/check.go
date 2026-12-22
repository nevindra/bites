package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	msqlite "modernc.org/sqlite"
)

// column is one result column of a statement as SQLite describes it when it prepares it.
type column struct {
	name     string
	declType string // the declared type of the table's column; empty for an expression
	table    string // the table it comes from; empty for an expression
	origin   string // the table's column it comes from
}

// describe prepares sql on db's connection without running it and returns its result columns
// (none for a statement that answers no rows), or SQLite's refusal as problem.
func describe(ctx context.Context, db DB, sql string) (cols []column, problem string, err error) {
	rows, err := db.QueryContext(ctx, describePrefix+sql)
	if err != nil {
		var se *msqlite.Error
		if errors.As(err, &se) {
			return nil, sqliteMessage(se), nil
		}
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.declType, &c.table, &c.origin); err != nil {
			return nil, "", err
		}
		cols = append(cols, c)
	}
	return cols, "", rows.Err()
}

// checkDB refuses a DB Check cannot describe a statement through: the pool, a connection or a
// transaction of it, or one of them wrapped by Observe.
func checkDB(db DB, what string) error {
	if db == nil {
		return fmt.Errorf("sqlite: %s: the DB is nil: give the pool", what)
	}
	base, _ := unwrap(db)
	switch base.(type) {
	case *Pool, *sql.Tx, *poolTx, *sql.Conn:
		return nil
	}
	return fmt.Errorf("sqlite: %s: %T is not a DB of sqlite.Open: give the pool, or the transaction of sqlitetest.Begin", what, base)
}

// checkDecls prepares every declared query, statement, feed, page and table against the database
// db reaches, and returns one error listing every one that does not fit, each with the line that
// declared it, and every table that is not STRICT, or nil when all fit (the words of Pool.Check).
// Pool.Check and sqlitetest.Check are its two callers. Preparing runs nothing, so db may be the
// pool or a transaction.
func checkDecls(ctx context.Context, db DB) error {
	if err := checkDB(db, "checking the declarations"); err != nil {
		return err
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
	tables := tableCache{}
	var problems []string
	broken := 0
	for _, d := range list {
		var mine []string
		for _, s := range d.statements() {
			ps, err := checkStmt(ctx, db, tables, s)
			if err != nil {
				return fmt.Errorf("sqlite: checking %s: %w", d.declaredAt(), err)
			}
			for _, p := range ps {
				// A table's statements share its row type, so one mistake is found by each.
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
	loose, err := looseTables(ctx, db)
	if err != nil {
		return fmt.Errorf("sqlite: listing the tables: %w", err)
	}
	if len(problems) == 0 && len(loose) == 0 {
		return nil
	}
	var head []string
	if broken > 0 {
		head = append(head, fmt.Sprintf("%d of %d declarations do not fit the database", broken, len(list)))
	}
	if len(loose) > 0 {
		if len(loose) == 1 {
			head = append(head, "1 table is not STRICT")
		} else {
			head = append(head, fmt.Sprintf("%d tables are not STRICT", len(loose)))
		}
		for _, t := range loose {
			old, next := quoteName(t), quoteName(t+"_new")
			problems = append(problems, fmt.Sprintf("the table %q is not STRICT, so SQLite stores a value of any type in any of its columns ('abc' in an INTEGER column) and a field reads it wrong or fails at run time: make it STRICT in a new migration that rebuilds it (CREATE TABLE %s (...) STRICT; INSERT INTO %s SELECT * FROM %s; DROP TABLE %s; ALTER TABLE %s RENAME TO %s), with each column's type INTEGER, REAL, TEXT, BLOB or ANY, a time TEXT, and create its indexes and triggers again after it, since DROP TABLE removes them. Pool.Migrate runs a version with foreign keys off, so the rows that refer to the table stay", t, next, next, old, old, next, old))
		}
	}
	return fmt.Errorf("sqlite: %s:\n\t%s", strings.Join(head, ", and "), strings.Join(problems, "\n\t"))
}

// looseTables are the ordinary tables of the main schema that are not STRICT, SQLite's own
// (sqlite_*) left out, as are virtual tables and their shadow tables.
func looseTables(ctx context.Context, db DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table' AND "strict" = 0 AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// checkStmt prepares one statement and compares what SQLite describes with its row type. The
// error is a database sqlite cannot work with; problems are what does not fit.
func checkStmt(ctx context.Context, db DB, tables tableCache, s stmt) (problems []string, err error) {
	cols, problem, err := describe(ctx, db, s.sql)
	if err != nil {
		return nil, err
	}
	if problem != "" {
		return []string{problem}, nil
	}
	switch {
	case s.rt == nil && len(cols) > 0:
		return []string{fmt.Sprintf("answers rows (%s): a statement that answers rows is declared with sqlite.NewQuery[T], whose One and All read them", columnNames(cols))}, nil
	case s.rt != nil && len(cols) == 0:
		return []string{"answers no rows: declare it with sqlite.NewStatement, whose Exec says how many rows it changed"}, nil
	case s.rt == nil:
		return nil, nil
	}
	cols = cols[:len(cols)-s.extra]
	if s.rt.scalar {
		if len(cols) != 1 {
			return []string{fmt.Sprintf("answers %d columns (%s) and reads them into %s, which holds one: select one column, or declare it with a struct whose fields are the columns", len(cols), columnNames(cols), s.rt.t)}, nil
		}
		p, err := fitType(ctx, db, tables, cols[0], s.rt.t, s.rt.kind, s.rt.t.String())
		if err != nil {
			return nil, err
		}
		if p == "" && !takesNULL(s.rt.t, s.rt.kind, false) {
			if p, err = checkNULL(ctx, db, tables, parseStatement(s.sql), s, cols[0], nil); err != nil {
				return nil, err
			}
		}
		if p != "" {
			problems = append(problems, p)
		}
		return problems, nil
	}
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	if msg := matchColumns(s.rt, names); msg != "" {
		problems = append(problems, strings.Split(msg, "; ")...)
	}
	var text *statementText // read only when a field takes no NULL
	for _, c := range cols {
		i, ok := s.rt.byCol[c.name]
		if !ok {
			continue
		}
		f := s.rt.fields[i]
		t := f.typ
		if f.opt {
			t = f.optElem
		}
		p, err := fitType(ctx, db, tables, c, t, f.kind, f.goName+" ("+f.typ.String()+")")
		if err != nil {
			return nil, err
		}
		// The order's own check speaks of a Feed's order column.
		if p == "" && c.table != "" && !slices.Contains(s.order, c.name) && !takesNULL(f.typ, f.kind, f.opt) {
			if text == nil {
				text = parseStatement(s.sql)
			}
			if p, err = checkNULL(ctx, db, tables, text, s, c, &f); err != nil {
				return nil, err
			}
		}
		if p != "" {
			problems = append(problems, p)
		}
	}
	if s.table != nil {
		ps, err := checkTable(ctx, db, tables, s.table)
		if err != nil {
			return nil, err
		}
		problems = append(problems, ps...)
	}
	if len(s.order) > 0 {
		osql := s.orderSQL
		if osql == "" {
			osql = s.sql
		}
		facts, ordered := readSQL(osql), parseStatement(osql)
		for _, name := range s.order {
			for _, c := range cols {
				if c.name != name || c.table == "" {
					continue
				}
				p, err := checkOrderColumn(ctx, db, tables, ordered, facts, c)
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

func columnNames(cols []column) string {
	n := make([]string, len(cols))
	for i, c := range cols {
		n[i] = c.name
	}
	return strings.Join(n, ", ")
}

// class is what a value is stored as: SQLite's storage classes, which a STRICT column's type
// names, and the class of a Go type.
type class string

const (
	classInteger class = "INTEGER"
	classReal    class = "REAL"
	classText    class = "TEXT"
	classBlob    class = "BLOB"
	classAny     class = "" // ANY, an expression, a sql.Scanner: not checked
	classNone    class = "none"
)

// columnClass is the class a column's declared type stores: a STRICT table's INT, INTEGER, REAL,
// TEXT, BLOB and ANY, or the affinity SQLite gives a loose table's type name.
func columnClass(decl string) class {
	d := strings.ToUpper(decl)
	switch {
	case d == "" || d == "ANY":
		return classAny
	case strings.Contains(d, "INT"):
		return classInteger
	case strings.Contains(d, "CHAR"), strings.Contains(d, "CLOB"), strings.Contains(d, "TEXT"):
		return classText
	case strings.Contains(d, "BLOB"):
		return classBlob
	case strings.Contains(d, "REAL"), strings.Contains(d, "FLOA"), strings.Contains(d, "DOUB"):
		return classReal
	}
	return classAny // NUMERIC affinity: an integer or a real
}

// fieldClass is the class a Go value is read from: classNone for a type no column can be read into.
func fieldClass(t reflect.Type, kind destKind) class {
	if t.Kind() == reflect.Pointer {
		elem := t.Elem()
		if elem.Kind() == reflect.Pointer {
			return classNone
		}
		return fieldClass(elem, kindOf(elem))
	}
	if reflect.PointerTo(t).Implements(scannerType) {
		return classAny
	}
	switch kind {
	case destTime, destText, destJSON:
		return classText
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Bool:
		return classInteger
	case reflect.Float32, reflect.Float64:
		return classReal
	case reflect.String:
		return classText
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return classBlob
		}
	}
	return classNone
}

// checkOrderColumn refuses a Feed's order column that may be NULL in the query result: the next
// page starts where (columns) > (the last row's), which is not true of a row with a NULL, so such
// a row is skipped with no word. When the query has an outer join or grouping sets, a table's NOT
// NULL or PRIMARY KEY does not guarantee the result column is non-null unless the outer WHERE holds
// "column IS NOT NULL".
func checkOrderColumn(ctx context.Context, db DB, tables tableCache, text *statementText, facts sqlFacts, c column) (string, error) {
	cols, err := tables.columns(ctx, db, c.table)
	if err != nil {
		return "", fmt.Errorf("reading the order's column %q: %w", c.name, err)
	}
	for _, tc := range cols {
		if tc.name != c.origin {
			continue
		}
		ref, err := text.refOf(ctx, db, tables, c)
		if err != nil {
			return "", fmt.Errorf("reading the order's column %q: %w", c.name, err)
		}
		if text.saysNotNull(ref) {
			continue
		}
		notNull := tc.notNull || tc.pk > 0
		if notNull && !facts.outer && !facts.sets {
			continue
		}
		if notNull && (facts.outer || facts.sets) {
			why := "the SQL has an outer join"
			if !facts.outer {
				why = "the SQL groups by ROLLUP, CUBE or GROUPING SETS"
			}
			return fmt.Sprintf("the order's column %q is %s.%s, which may be NULL because %s, and a row with NULL there is never paged past: add %s IS NOT NULL to the WHERE, or order by a non-nullable column", c.name, c.table, c.origin, why, c.origin), nil
		}
		return fmt.Sprintf("the order's column %q is %s.%s, which may be NULL, and a row with NULL there is never paged past: make it NOT NULL in a migration (SQLite has no ALTER COLUMN, so rebuild the table), add %s IS NOT NULL to the WHERE, or order by a NOT NULL column", c.name, c.table, c.origin, c.origin), nil
	}
	return "", nil
}

// refOf is the result column c as the statement's conditions may name it: by its table's column,
// and by its result name when no table of the statement has a column of that name, which SQLite
// would read instead of the alias.
func (s *statementText) refOf(ctx context.Context, db DB, tables tableCache, c column) (columnRef, error) {
	ref := columnRef{column: strings.ToLower(c.origin), result: strings.ToLower(c.name), table: strings.ToLower(c.table), source: s.sourceOf(strings.ToLower(c.name))}
	if ref.result == ref.column {
		return ref, nil
	}
	for _, table := range s.tables {
		cols, err := tables.columns(ctx, db, table)
		if err != nil {
			return columnRef{}, err
		}
		if slices.ContainsFunc(cols, func(tc tableColumn) bool { return strings.EqualFold(tc.name, ref.result) }) {
			ref.result = ref.column
		}
	}
	return ref, nil
}

// takesNULL says whether a value of t, read as kind, can be given a NULL column: an Opt, a
// pointer, a json.RawMessage, a []byte or a sql.Scanner that takes nil, as database/sql reads it.
func takesNULL(t reflect.Type, kind destKind, opt bool) (ok bool) {
	switch {
	case opt || t.Kind() == reflect.Pointer || kind == destJSON:
		return true
	case kind != destPlain:
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false // a Scanner that panics on nil fails on the first NULL too
		}
	}()
	switch v := reflect.New(t).Interface().(type) {
	case *[]byte:
		return true
	case sql.Scanner:
		return v.Scan(nil) == nil
	}
	return false
}

// checkNULL refuses a column that its table allows to be NULL and that is read into a field that
// takes no NULL, when nothing in the statement can have kept the NULLs out: the first such row
// would be an error at run time. fi is nil for a row of one value. It says nothing where it cannot
// tell: an expression, a view, a virtual table, a generated column, a condition that names the
// column, or a statement that itself writes it.
func checkNULL(ctx context.Context, db DB, tables tableCache, text *statementText, s stmt, c column, fi *field) (string, error) {
	// SQLite's own tables (sqlite_schema) declare no NOT NULL, whatever their columns hold.
	if c.table == "" || strings.HasPrefix(c.table, "sqlite_") {
		return "", nil
	}
	cols, err := tables.columns(ctx, db, c.table)
	if err != nil {
		return "", fmt.Errorf("reading the column %q: %w", c.name, err)
	}
	i := slices.IndexFunc(cols, func(tc tableColumn) bool { return tc.name == c.origin })
	if i < 0 || cols[i].notNull || cols[i].pk > 0 || cols[i].hidden >= 2 {
		return "", nil
	}
	ref, err := text.refOf(ctx, db, tables, c)
	if err != nil {
		return "", fmt.Errorf("reading the column %q: %w", c.name, err)
	}
	if text.excludesNull(ref) || s.table == nil && text.writesColumn(ref.column) {
		return "", nil
	}
	// A CHECK may tie this column's NULL to that of one the statement filters.
	tied, err := checkedWith(ctx, db, c.table, ref.column, cols)
	if err != nil {
		return "", fmt.Errorf("reading the column %q: %w", c.name, err)
	}
	if slices.ContainsFunc(tied, func(other string) bool {
		return text.excludesNull(columnRef{column: other, result: other, table: ref.table})
	}) {
		return "", nil
	}
	other, err := readsOtherThanTables(ctx, db, text, ref.table)
	if err != nil || other {
		return "", err
	}
	var into, way string
	switch {
	case fi == nil:
		into = s.rt.t.String()
		way = fmt.Sprintf("read it into a struct with one bites.Opt field, select coalesce(%s, ...) AS %s", c.origin, c.name)
	case slices.Contains(s.sorted, c.name):
		into = fmt.Sprintf("%s (%s)", fi.goName, fi.typ)
		way = fmt.Sprintf("select coalesce(%s, ...) AS %s", c.origin, c.name)
	default:
		into = fmt.Sprintf("%s (%s)", fi.goName, fi.typ)
		way = fmt.Sprintf("make the field a bites.Opt[%s] or a pointer, select coalesce(%s, ...) AS %s", fi.typ, c.origin, c.name)
	}
	return fmt.Sprintf("the column %q is %s.%s, which may be NULL, and it is read into %s, which takes no NULL, so the first such row is an error: %s, add %s IS NOT NULL to the WHERE, or make the column NOT NULL in a migration (SQLite has no ALTER COLUMN, so rebuild the table)", c.name, c.table, c.origin, into, way, c.origin), nil
}

// checkedWith are the other columns of the CHECK constraints of table that name column, in lower
// case, read from the table's own CREATE TABLE.
func checkedWith(ctx context.Context, db DB, table, column string, cols []tableColumn) ([]string, error) {
	var ddl string
	if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = $1 COLLATE NOCASE`, table).Scan(&ddl); err != nil {
		return nil, err
	}
	s := parseStatement(ddl)
	var out []string
	for i, t := range s.toks {
		if !t.word("check") || !s.at(i+1).mark("(") {
			continue
		}
		var named []string
		for _, n := range s.toks[i+1 : s.match[i+1]] {
			if n.name() && slices.ContainsFunc(cols, func(tc tableColumn) bool { return strings.EqualFold(tc.name, n.text) }) {
				named = append(named, n.text)
			}
		}
		if slices.Contains(named, column) {
			out = append(out, slices.DeleteFunc(named, func(n string) bool { return n == column })...)
		}
	}
	return out, nil
}

// readsOtherThanTables says whether table is not an ordinary table, or the statement names a view:
// SQLite describes a view's column as the column of the table under it, and the view's own WHERE
// may keep its NULLs out.
func readsOtherThanTables(ctx context.Context, db DB, text *statementText, table string) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT lower(name), type FROM pragma_table_list WHERE type <> 'table'`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	other := map[string]string{}
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return false, err
		}
		other[name] = kind
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if other[table] != "" {
		return true, nil
	}
	return slices.ContainsFunc(text.toks, func(t sqlToken) bool { return t.name() && other[t.text] == "view" }), nil
}

// fitType says what is wrong with reading the column c into a value of t, or "": a type no column
// reads into, a column of a table whose declared type stores another class, or one read into a
// time whose default is not in the form a time is stored in. An expression's class is known only
// when a row is read.
func fitType(ctx context.Context, db DB, tables tableCache, c column, t reflect.Type, kind destKind, into string) (string, error) {
	fc := fieldClass(t, kind)
	if fc == classNone {
		return fmt.Sprintf("the column %q cannot be read into %s, which no column's value reads into: make the field an integer, a float, a string, []byte, time.Time, a type with a text form or a sql.Scanner", c.name, into), nil
	}
	if c.table == "" || fc == classAny {
		return "", nil
	}
	cc := columnClass(c.declType)
	switch {
	case cc == classAny, cc == fc:
	case fc == classReal && cc == classInteger:
	case fc == classBlob && cc == classText:
	case kind == destJSON && cc == classBlob:
	default:
		return fmt.Sprintf("the column %q is %s and cannot be read into %s: change the field's type, or cast the column in the SQL", c.name, strings.ToUpper(c.declType), into), nil
	}
	if kind == destTime {
		return timeDefault(ctx, db, tables, c, into)
	}
	return "", nil
}

// runDefault runs the text of a column's DEFAULT with a SELECT: "" when what it gives is NULL or a
// time in the stored form, else what it gives.
func runDefault(ctx context.Context, db DB, def string) (string, error) {
	var v any
	err := db.QueryRowContext(ctx, "SELECT ("+def+")").Scan(&v)
	var se *msqlite.Error
	switch {
	case errors.As(err, &se): // a bare word, which SQLite stores as that text
		return "the text " + def, nil
	case err != nil:
		return "", err
	case v == nil:
		return "", nil
	}
	if s, ok := v.(string); ok {
		if parsed, err := readTime(s); err == nil && writeTime(parsed) == s {
			return "", nil
		}
	}
	return fmt.Sprintf("%#v", v), nil
}

// timeDefault refuses the default of a column read into a time when the value it gives is not in
// the form a time is stored in (timeLayout): text order would not be time order, so a Feed would
// repeat or skip rows and a comparison with a bound time would be wrong. The default is run, with
// a SELECT, which tells CURRENT_TIMESTAMP, datetime('now'), a strftime of another format and a
// literal apart from the right one without reading their text.
func timeDefault(ctx context.Context, db DB, tables tableCache, c column, into string) (string, error) {
	cols, err := tables.columns(ctx, db, c.table)
	if err != nil {
		return "", fmt.Errorf("reading the columns of %s: %w", c.table, err)
	}
	i := slices.IndexFunc(cols, func(tc tableColumn) bool { return tc.name == c.origin })
	if i < 0 || !cols[i].dflt.Valid {
		return "", nil
	}
	def := cols[i].dflt.String
	// Run once in a Check: the statements of a table share the column, and a default that reads
	// the clock would give each its own value.
	if !cols[i].ran {
		if cols[i].gives, err = runDefault(ctx, db, def); err != nil {
			return "", fmt.Errorf("running the default of %s.%s: %w", c.table, c.origin, err)
		}
		cols[i].ran = true
	}
	gives := cols[i].gives
	if gives == "" {
		return "", nil
	}
	return fmt.Sprintf("the column %q of %s defaults to %s, which gives %s, and it is read into %s: a time is stored as %s so that text order is time order, and in another form a Feed repeats rows and a comparison with a bound time is wrong: give the column DEFAULT (%s) in a new migration that rebuilds the table (see Pool.Migrate), copying the rows there are with strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %s) for the column", c.origin, c.table, def, gives, into, timeLayout, nowSQL, c.origin), nil
}

// tableColumn is one column of a table, from PRAGMA table_xinfo.
type tableColumn struct {
	name     string
	declType string
	notNull  bool
	dflt     sql.NullString // the text of the column's DEFAULT
	ran      bool           // gives holds what runDefault answered for dflt
	gives    string
	pk       int
	hidden   int // 2 or 3: a generated column
}

// tableCache holds the columns of each table one Check has read.
type tableCache map[string][]tableColumn

func (tc tableCache) columns(ctx context.Context, db DB, table string) ([]tableColumn, error) {
	if cols, ok := tc[table]; ok {
		return cols, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value, pk, hidden FROM pragma_table_xinfo($1)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []tableColumn
	for rows.Next() {
		var c tableColumn
		if err := rows.Scan(&c.name, &c.declType, &c.notNull, &c.dflt, &c.pk, &c.hidden); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tc[table] = cols
	return cols, nil
}

// rowidAlias is the column that is the table's rowid (an INTEGER PRIMARY KEY of a rowid table),
// whose default is the next rowid; "" when there is none.
func rowidAlias(ctx context.Context, db DB, table string, cols []tableColumn) (string, error) {
	var pk []tableColumn
	for _, c := range cols {
		if c.pk > 0 {
			pk = append(pk, c)
		}
	}
	if len(pk) != 1 || !strings.EqualFold(pk[0].declType, "INTEGER") {
		return "", nil
	}
	var withoutRowid bool
	if err := db.QueryRowContext(ctx, `SELECT wr FROM pragma_table_list WHERE schema = 'main' AND name = $1 COLLATE NOCASE`, table).Scan(&withoutRowid); err != nil {
		return "", err
	}
	if withoutRowid {
		return "", nil
	}
	return pk[0].name, nil
}

// checkTable holds a table's fields to its columns: the NOT NULL columns with no default T lacks,
// the default tags on columns with no default, and the updated tags on columns with no default or
// no trigger.
func checkTable(ctx context.Context, db DB, tables tableCache, t *tableFacts) ([]string, error) {
	cols, err := tables.columns(ctx, db, t.name)
	if err != nil {
		return nil, fmt.Errorf("reading the columns of %s: %w", t.name, err)
	}
	alias, err := rowidAlias(ctx, db, t.name, cols)
	if err != nil {
		return nil, fmt.Errorf("reading the table %s: %w", t.name, err)
	}
	var problems []string
	for _, c := range cols {
		hasDefault := c.dflt.Valid || c.name == alias || c.hidden >= 2
		if i, ok := t.rt.byCol[c.name]; ok && !t.rt.fields[i].upd && c.hidden < 2 {
			if p := writeFit(t.name, c, t.rt.fields[i]); p != "" {
				problems = append(problems, p)
			}
		}
		i, ok := t.rt.byCol[c.name]
		switch {
		case !ok && c.notNull && !hasDefault:
			problems = append(problems, fmt.Sprintf("the column %q of %s is NOT NULL with no default, and %s has no field for it, so Insert cannot write a row: add the field", c.name, t.name, t.rt.t))
		case ok && t.rt.fields[i].def && !hasDefault:
			problems = append(problems, fmt.Sprintf("%s is tagged default, and the column %q of %s has no default, so a zero %s would be written as NULL: give the column a DEFAULT in a migration, or drop the tag", t.rt.fields[i].goName, c.name, t.name, t.rt.fields[i].goName))
		case ok && t.rt.fields[i].upd && c.hidden < 2 && !hasDefault:
			problems = append(problems, fmt.Sprintf("%s is tagged updated, and the column %q of %s has no default, so Insert, which never writes it, would leave it NULL: give the column DEFAULT (%s) in a migration", t.rt.fields[i].goName, c.name, t.name, nowSQL))
		case ok && t.rt.fields[i].upd && c.hidden < 2:
			p, err := checkUpdatedTrigger(ctx, db, t, t.rt.fields[i])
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

// writeFit is what a Table's writes add to fitType, which holds a column only to what a row reads
// it into: "", or why the STRICT column c refuses the value the field f is written as. A
// driver.Valuer and a type with a text form say their own form, so they are not held.
func writeFit(table string, c tableColumn, f field) string {
	t := f.typ
	if f.opt {
		t = f.optElem
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if pt := reflect.PointerTo(t); pt.Implements(valuerType) || pt.Implements(marshalType) {
		return ""
	}
	var as, change string
	switch cc := columnClass(c.declType); {
	case t == rawType && cc == classBlob:
		as, change = "TEXT", "make the column TEXT, or the field []byte"
	case t != rawType && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && cc == classText:
		as, change = "a BLOB", "make the field a string or a json.RawMessage, or the column BLOB"
	case (t.Kind() == reflect.Float32 || t.Kind() == reflect.Float64) && cc == classInteger:
		as, change = "a REAL", "make the field an int64, or the column REAL"
	default:
		return ""
	}
	// reflect spells byte as uint8.
	typ := strings.ReplaceAll(f.typ.String(), "[]uint8", "[]byte")
	return fmt.Sprintf("the column %q of %s is %s and %s (%s) is written as %s, which a STRICT column of another type refuses: %s", c.name, table, strings.ToUpper(c.declType), f.goName, typ, as, change)
}

// checkUpdatedTrigger holds a field tagged updated to a trigger that sets its column on an update
// Table.Update does not make: an UPDATE trigger of the table, on any column (not UPDATE OF), whose
// body names the column as a word. The body is not run, so a trigger that names the column and
// does not set it passes.
func checkUpdatedTrigger(ctx context.Context, db DB, t *tableFacts, f field) (string, error) {
	rows, err := db.QueryContext(ctx, `SELECT sql FROM sqlite_schema WHERE type = 'trigger' AND tbl_name = $1 COLLATE NOCASE`, t.name)
	if err != nil {
		return "", fmt.Errorf("reading the triggers of %s: %w", t.name, err)
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return "", err
		}
		if setsOnUpdate(text, f.column) {
			return "", nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	match := make([]string, len(t.keys))
	for i, k := range t.keys {
		match[i] = k + " = NEW." + k
	}
	return fmt.Sprintf("%s is tagged updated, and %s has no UPDATE trigger that sets the column %q, so a declared statement that updates a row would leave it as it was (Table.Update sets it itself): add one in a migration, CREATE TRIGGER %s_%s AFTER UPDATE ON %s FOR EACH ROW WHEN NEW.%s IS OLD.%s BEGIN UPDATE %s SET %s = %s WHERE %s; END;", f.goName, t.name, f.column, t.name, f.column, t.name, f.column, f.column, t.name, f.column, nowSQL, strings.Join(match, " AND ")), nil
}

var triggerBeginRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_$])(begin)(?:[^a-z0-9_$]|$)`)

// setsOnUpdate reports whether a trigger's SQL fires on every UPDATE of its table and names column
// in its body.
func setsOnUpdate(text, column string) bool {
	norm := strings.Join(strings.Fields(text), " ")
	loc := triggerBeginRe.FindStringSubmatchIndex(norm)
	if loc == nil {
		return false
	}
	head := " " + strings.ToUpper(norm[:loc[2]]) + " "
	if !strings.Contains(head, " UPDATE ON ") {
		return false // not an UPDATE trigger, or UPDATE OF some columns
	}
	body := strings.ToLower(norm[loc[3]:])
	for i := 0; ; {
		j := strings.Index(body[i:], column)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(column)
		if (j == 0 || !isWordByte(body[j-1])) && (end == len(body) || !isWordByte(body[end])) {
			return true
		}
		i = end
	}
}
