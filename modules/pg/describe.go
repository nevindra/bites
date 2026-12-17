package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"net/netip"
	"reflect"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nevindra/bites"
)

// Description is what Postgres says of a statement before it runs, as Describe returns it: the
// columns it answers, the types of its placeholders and a Go struct whose fields are its columns.
// It is for a tool or an agent writing a declaration (the generated application's describe
// command prints it as JSON, and bites mcp's sql_describe tool reads that), so the row type is
// written once and right instead of being found wrong by Pool.Check.
type Description struct {
	// Columns are the columns of the result in order; empty, never nil, for a statement that
	// answers no rows, which is declared with NewStatement.
	Columns []DescribedColumn `json:"columns"`
	// Params are the Postgres types of $1, $2 ... in order, as Postgres prints them ("bigint",
	// "text[]"); empty, never nil, for a statement with no placeholder.
	Params []string `json:"params"`
	// Struct is the Go source of a struct whose exported fields read the columns, named Row, with
	// a db tag on a field whose name in snake_case is not its column. Empty for a statement that
	// answers no rows, or when a column cannot be a field (see Notes).
	Struct string `json:"struct"`
	// Notes are what the statement needs before it can be declared, or what the Struct could not
	// know, each saying what to change: a column with no name, two columns of one name, a column
	// whose NULL is only guessed. Empty, never nil, when there is nothing to say.
	Notes []string `json:"notes"`
}

// DescribedColumn is one column of a Description.
type DescribedColumn struct {
	// Name is the column's name in the result, which is the field's column.
	Name string `json:"name"`
	// Type is the column's Postgres type as Postgres prints it ("bigint", "timestamp with time
	// zone").
	Type string `json:"type"`
	// GoType is the type of the field that reads it, as Go source: "int64", "time.Time",
	// "bites.Opt[string]". A column that may be NULL is a bites.Opt of the type.
	GoType string `json:"go_type"`
	// Nullable is "no" when the column is a NOT NULL column of a table and the SQL has no outer
	// join, "yes" when it is a column of a table that allows NULL, and "unknown" for an expression,
	// a column of a view, or any column of a statement with a LEFT, RIGHT or FULL join (after which
	// a NOT NULL column is NULL where no row joined) or grouped by ROLLUP, CUBE or GROUPING SETS
	// (whose subtotal rows hold NULL). "yes" and "unknown" are read into a bites.Opt.
	Nullable string `json:"nullable"`
	// Table is the table the column is read from, as schema.name; empty for an expression.
	Table string `json:"table"`
	// Column is the column of Table it is read from, which differs from Name under an AS; empty
	// for an expression.
	Column string `json:"column"`
}

// Describe asks Postgres what a statement answers, without running it: it prepares sql as Check
// does (Postgres's own parse and describe, in a transaction rolled back after it, so no row is
// read or written) and returns its columns, the types of its placeholders and a struct that reads
// its rows. A statement Postgres refuses (a misspelled table, a syntax error) is an error in
// Postgres's words. Describe declares nothing: it is for writing a declaration, which is then
// NewQuery[Row] with the same SQL, and Pool.Check holds that.
func Describe(ctx context.Context, db DB, sql string) (Description, error) {
	if db == nil {
		return Description{}, errors.New("pg: Describe: the DB is nil: give the pool")
	}
	if strings.TrimSpace(sql) == "" {
		return Description{}, errors.New("pg: Describe: the SQL is empty: give the statement to describe")
	}
	facts := readSQL(sql)
	if facts.problem != "" {
		return Description{}, fmt.Errorf("pg: Describe: %s in the SQL: close it", facts.problem)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Description{}, fmt.Errorf("pg: Describe: %w", err)
	}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		tx.Rollback(c)
	}()
	conn := tx.Conn()
	desc, err := conn.PgConn().Prepare(ctx, "", sql, nil)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			msg := pe.Message + " (SQLSTATE " + pe.Code + ")"
			if pe.Hint != "" {
				msg += "; " + pe.Hint
			}
			return Description{}, errors.New("pg: Describe: Postgres refuses the statement: " + msg)
		}
		return Description{}, fmt.Errorf("pg: Describe: %w", err)
	}
	d := Description{Columns: []DescribedColumn{}, Params: []string{}, Notes: []string{}}
	for _, oid := range desc.ParamOIDs {
		name, err := formatType(ctx, tx, oid)
		if err != nil {
			return Description{}, err
		}
		d.Params = append(d.Params, name)
	}
	tm := conn.TypeMap()
	seen := map[string]bool{}
	fieldsOK := true
	for _, f := range desc.Fields {
		c := DescribedColumn{Name: f.Name, Nullable: "unknown"}
		if c.Type, err = formatType(ctx, tx, f.DataTypeOID); err != nil {
			return Description{}, err
		}
		if f.TableOID != 0 {
			var schema, table, column string
			var kind string
			var notNull bool
			err := tx.QueryRow(ctx, `SELECT n.nspname, c.relname, c.relkind::text, a.attname, a.attnotnull
				FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE a.attrelid = $1 AND a.attnum = $2`, f.TableOID, int16(f.TableAttributeNumber)).Scan(&schema, &table, &kind, &column, &notNull)
			if err != nil {
				return Description{}, fmt.Errorf("pg: Describe: reading where the column %q comes from: %w", f.Name, err)
			}
			c.Table, c.Column = schema+"."+table, column
			switch {
			case kind != "r" && kind != "p": // a view or another relation: its NOT NULL says nothing
			case !notNull:
				c.Nullable = "yes"
			case !facts.outer && !facts.sets:
				c.Nullable = "no"
			}
		}
		goType, ok := goTypeFor(tm, f.DataTypeOID)
		if !ok {
			d.Notes = append(d.Notes, fmt.Sprintf("the column %q is %s, which pg has no Go type to suggest for: cast it in the SQL (%s::text) or give its field a type pgx reads", f.Name, c.Type, f.Name))
		}
		c.GoType = goType
		if c.Nullable != "no" {
			c.GoType = "bites.Opt[" + goType + "]"
		}
		switch {
		case !isIdent(f.Name) || f.Name != strings.ToLower(f.Name):
			fieldsOK = false
			d.Notes = append(d.Notes, fmt.Sprintf("the column %q has no name a field can take (an expression Postgres named for you, or a name with upper-case letters or symbols): name it with AS in lower case, such as AS total", f.Name))
		case seen[f.Name]:
			fieldsOK = false
			d.Notes = append(d.Notes, fmt.Sprintf("two columns are named %q, and a struct reads columns by name: name one of them otherwise with AS", f.Name))
		}
		seen[f.Name] = true
		if c.Nullable == "unknown" {
			why := "it is an expression"
			switch {
			case c.Table != "" && facts.outer:
				why = "the SQL has an outer join, after which a NOT NULL column is NULL where no row joined"
			case c.Table != "" && facts.sets:
				why = "the SQL groups by ROLLUP, CUBE or GROUPING SETS, whose subtotal rows hold NULL in the columns they total over"
			case c.Table != "":
				why = c.Table + " is a view, whose NOT NULL Postgres does not keep"
			}
			d.Notes = append(d.Notes, fmt.Sprintf("the column %q may or may not be NULL (%s), so its field is a bites.Opt; make it %s if it never is", f.Name, why, goType))
		}
		d.Columns = append(d.Columns, c)
	}
	if fieldsOK && len(d.Columns) > 0 {
		d.Struct = rowStruct(d.Columns)
	}
	return d, nil
}

// formatType is Postgres's own name of the type oid ("bigint", "text[]", an enum's name).
func formatType(ctx context.Context, db DB, oid uint32) (string, error) {
	var name string
	if err := db.QueryRow(ctx, `SELECT format_type($1, NULL)`, oid).Scan(&name); err != nil {
		return "", fmt.Errorf("pg: Describe: naming the type of OID %d: %w", oid, err)
	}
	return name, nil
}

// goTypes are the Go types suggested for a Postgres type, by pgx's name of it; each is held to
// pgx's scan planner before it is suggested, so a suggestion is a type the row can read.
var goTypes = map[string]struct {
	src string
	t   reflect.Type
}{
	"bool":        {"bool", reflect.TypeFor[bool]()},
	"int2":        {"int16", reflect.TypeFor[int16]()},
	"int4":        {"int32", reflect.TypeFor[int32]()},
	"int8":        {"int64", reflect.TypeFor[int64]()},
	"float4":      {"float32", reflect.TypeFor[float32]()},
	"float8":      {"float64", reflect.TypeFor[float64]()},
	"numeric":     {"pgtype.Numeric", reflect.TypeFor[pgtype.Numeric]()},
	"text":        {"string", reflect.TypeFor[string]()},
	"varchar":     {"string", reflect.TypeFor[string]()},
	"bpchar":      {"string", reflect.TypeFor[string]()},
	"name":        {"string", reflect.TypeFor[string]()},
	"uuid":        {"uuid.UUID", reflect.TypeFor[uuid.UUID]()}, // what bites.NewID makes; bites.ULID reads it too
	"timestamptz": {"time.Time", reflect.TypeFor[time.Time]()},
	"timestamp":   {"time.Time", reflect.TypeFor[time.Time]()},
	"date":        {"time.Time", reflect.TypeFor[time.Time]()},
	"interval":    {"time.Duration", reflect.TypeFor[time.Duration]()},
	"json":        {"json.RawMessage", reflect.TypeFor[json.RawMessage]()},
	"jsonb":       {"json.RawMessage", reflect.TypeFor[json.RawMessage]()},
	"bytea":       {"[]byte", reflect.TypeFor[[]byte]()},
	"inet":        {"netip.Prefix", reflect.TypeFor[netip.Prefix]()},
	"cidr":        {"netip.Prefix", reflect.TypeFor[netip.Prefix]()},
}

// goTypeFor is the Go type a column of oid is read into: the one of goTypes, a slice of it for an
// array, else string when pgx reads the type as text (an enum, a citext); false when none fits.
func goTypeFor(tm *pgtype.Map, oid uint32) (string, bool) {
	if pt, ok := tm.TypeForOID(oid); ok {
		name, slice := pt.Name, false
		if elem, isArray := strings.CutPrefix(name, "_"); isArray {
			name, slice = elem, true
		}
		if g, ok := goTypes[name]; ok {
			src, t := g.src, g.t
			if slice {
				src, t = "[]"+src, reflect.SliceOf(t)
			}
			if canScan(tm, oid, reflect.New(t).Interface()) {
				return src, true
			}
		}
	}
	if canScan(tm, oid, new(string)) {
		return "string", true
	}
	return "any", false
}

// rowStruct writes the struct that reads columns, a field per column named in CamelCase, with a
// db tag where the field's name in snake_case is not the column.
func rowStruct(cols []DescribedColumn) string {
	var b strings.Builder
	b.WriteString("type Row struct {\n")
	for _, c := range cols {
		name := fieldName(c.Name)
		fmt.Fprintf(&b, "\t%s %s", name, c.GoType)
		if bites.SnakeCase(name) != c.Name {
			fmt.Fprintf(&b, " `db:%q`", c.Name)
		}
		b.WriteString("\n")
	}
	b.WriteString("}")
	// gofmt's layout, so the struct is pasted as it will stay; the source is ours and always parses.
	if out, err := format.Source([]byte(b.String())); err == nil {
		return string(out)
	}
	return b.String()
}

// initialisms are the words a Go name writes in capitals, as the core's naming policy reads them.
var initialisms = map[string]string{"id": "ID", "url": "URL", "uri": "URI", "ip": "IP", "http": "HTTP", "api": "API", "json": "JSON", "sql": "SQL", "uuid": "UUID", "ulid": "ULID"}

// fieldName is a column's field: user_id is UserID, created_at CreatedAt.
func fieldName(column string) string {
	var b strings.Builder
	for _, w := range strings.Split(column, "_") {
		if w == "" {
			continue
		}
		if up, ok := initialisms[w]; ok {
			b.WriteString(up)
			continue
		}
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	if b.Len() == 0 || !isWordStart(b.String()[0]) || b.String()[0] == '_' {
		return "Col" + b.String()
	}
	return b.String()
}
