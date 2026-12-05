package pg

import (
	"slices"
	"strings"
	"testing"
)

func TestDescribeGivesTheColumnsTheirGoTypesTheParamsAndAStructThatReadsTheRows(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `
CREATE TABLE describe_orders (id bigserial PRIMARY KEY, user_id bigint NOT NULL, total numeric NOT NULL, note text, tags text[] NOT NULL DEFAULT '{}', meta jsonb, created_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	d, err := Describe(ctx, db, `SELECT id, user_id, total, note, tags, meta, created_at AS placed_at FROM describe_orders WHERE user_id = $1 AND created_at > $2`)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.Params, []string{"bigint", "timestamp with time zone"}) {
		t.Errorf("params: %v", d.Params)
	}
	want := []struct{ name, goType, nullable, column string }{
		{"id", "int64", "no", "id"},
		{"user_id", "int64", "no", "user_id"},
		{"total", "pgtype.Numeric", "no", "total"},
		{"note", "bites.Opt[string]", "yes", "note"},
		{"tags", "[]string", "no", "tags"},
		{"meta", "bites.Opt[json.RawMessage]", "yes", "meta"},
		{"placed_at", "time.Time", "no", "created_at"},
	}
	if len(d.Columns) != len(want) {
		t.Fatalf("columns: %+v", d.Columns)
	}
	for i, w := range want {
		c := d.Columns[i]
		if c.Name != w.name || c.GoType != w.goType || c.Nullable != w.nullable || c.Column != w.column || c.Table != schema+".describe_orders" {
			t.Errorf("column %d: %+v, want %+v", i, c, w)
		}
	}
	for _, line := range []string{"type Row struct {", "\tID       int64\n", "\tUserID   int64\n", "\tNote     bites.Opt[string]\n", "\tPlacedAt time.Time\n"} {
		if !strings.Contains(d.Struct, line) {
			t.Errorf("the struct lacks %q:\n%s", line, d.Struct)
		}
	}
	if len(d.Notes) != 0 {
		t.Errorf("a statement of named table columns needs no note: %v", d.Notes)
	}
}

func TestDescribeSuggestsTheUUIDTypeBitesNewIDMakesForAUUIDColumn(t *testing.T) {
	db := begin(t)
	d, err := Describe(ctx, db, `SELECT id, body FROM notes WHERE id = ANY($1)`)
	if err != nil {
		t.Fatal(err)
	}
	if c := d.Columns[0]; c.GoType != "uuid.UUID" || c.Nullable != "no" || !slices.Equal(d.Params, []string{"uuid[]"}) {
		t.Errorf("a uuid column: %+v, params %v", c, d.Params)
	}
}

func TestDescribeCallsAColumnAfterAnOuterJoinOrOfAnExpressionNullableAndSaysWhy(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `
CREATE TABLE describe_parents (id bigserial PRIMARY KEY);
CREATE TABLE describe_children (id bigserial PRIMARY KEY, parent_id bigint NOT NULL REFERENCES describe_parents, sku text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	d, err := Describe(ctx, db, `SELECT p.id, c.sku, count(*) AS n FROM describe_parents p LEFT JOIN describe_children c ON c.parent_id = p.id GROUP BY p.id, c.sku`)
	if err != nil {
		t.Fatal(err)
	}
	if c := d.Columns[1]; c.Name != "sku" || c.Nullable != "unknown" || c.GoType != "bites.Opt[string]" {
		t.Errorf("a NOT NULL column after a LEFT JOIN may be NULL: %+v", c)
	}
	if c := d.Columns[2]; c.Table != "" || c.Nullable != "unknown" || c.GoType != "bites.Opt[int64]" {
		t.Errorf("an expression's NULL is unknown: %+v", c)
	}
	notes := strings.Join(d.Notes, "\n")
	for _, want := range []string{`"sku" may or may not be NULL (the SQL has an outer join`, `"n" may or may not be NULL (it is an expression)`, "make it int64 if it never is"} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes lack %q:\n%s", want, notes)
		}
	}
}

func TestDescribeCallsAColumnGroupedByRollupNullableSinceItsSubtotalRowsHoldNULL(t *testing.T) {
	db := begin(t)
	d, err := Describe(ctx, db, `SELECT user_id, count(*) AS n FROM orders GROUP BY ROLLUP (user_id)`)
	if err != nil {
		t.Fatal(err)
	}
	if c := d.Columns[0]; c.Nullable != "unknown" || c.GoType != "bites.Opt[int64]" || !strings.Contains(strings.Join(d.Notes, "\n"), "subtotal rows hold NULL") {
		t.Errorf("a NOT NULL column under ROLLUP: %+v %v", c, d.Notes)
	}
}

func TestDescribeWritesNoStructForAColumnWithNoNameOrANameTwiceAndSaysToNameIt(t *testing.T) {
	db := begin(t)
	d, err := Describe(ctx, db, `SELECT 1, 2 AS a, 3 AS a`)
	if err != nil {
		t.Fatal(err)
	}
	if d.Struct != "" {
		t.Errorf("no struct can read these columns: %s", d.Struct)
	}
	notes := strings.Join(d.Notes, "\n")
	for _, want := range []string{`the column "?column?" has no name a field can take`, "AS total", `two columns are named "a"`} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes lack %q:\n%s", want, notes)
		}
	}
}

func TestDescribeReturnsPostgressWordsForAStatementItRefusesAndAStatementWithNoRowsHasNoColumns(t *testing.T) {
	db := begin(t)
	_, err := Describe(ctx, db, `SELECT id FROM describe_missing`)
	if err == nil || !strings.Contains(err.Error(), `Postgres refuses the statement: relation "describe_missing" does not exist (SQLSTATE 42P01)`) {
		t.Errorf("a misspelled table: %v", err)
	}
	if _, err := Describe(ctx, db, `SELECT 'x`); err == nil || !strings.Contains(err.Error(), "never closed") {
		t.Errorf("an unterminated literal: %v", err)
	}
	if _, err := Describe(ctx, nil, `SELECT 1`); err == nil || !strings.Contains(err.Error(), "the DB is nil") {
		t.Errorf("a nil DB: %v", err)
	}
	if _, err := db.Exec(ctx, `CREATE TABLE describe_log (msg text)`); err != nil {
		t.Fatal(err)
	}
	d, err := Describe(ctx, db, `INSERT INTO describe_log (msg) VALUES ($1)`)
	if err != nil {
		t.Fatal(err)
	}
	if d.Columns == nil || len(d.Columns) != 0 || d.Struct != "" || !slices.Equal(d.Params, []string{"text"}) {
		t.Errorf("a statement that answers no rows: %+v", d)
	}
}

func TestAFieldNameReadsBackAsItsColumnOrCarriesATag(t *testing.T) {
	for col, want := range map[string]string{"id": "ID", "user_id": "UserID", "created_at": "CreatedAt", "api_url": "APIURL", "_x": "X", "x2": "X2"} {
		if got := fieldName(col); got != want {
			t.Errorf("fieldName(%q) = %q, want %q", col, got, want)
		}
	}
	s := rowStruct([]DescribedColumn{{Name: "user_id", GoType: "int64"}, {Name: "_x", GoType: "string"}})
	if !strings.Contains(s, "\tUserID int64\n") || !strings.Contains(s, "\tX      string `db:\"_x\"`\n") {
		t.Errorf("struct:\n%s", s)
	}
}
