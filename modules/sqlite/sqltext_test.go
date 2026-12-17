package sqlite

import (
	"strings"
	"testing"
)

func TestReadSQLFindsPlaceholdersLocksAndTheVerbOnlyOutsideLiteralsQuotedNamesAndComments(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		sql      string
		params   int
		lock     string
		verb     string
		jsonEach bool
		problem  string
	}{
		{`SELECT $1, $2`, 2, "", "SELECT", false, ""},
		{`SELECT '$3', "$4", ` + "`$5`" + `, [$6], $1 -- $7`, 1, "", "SELECT", false, ""},
		{`SELECT /* $9 */ $2 /* ? :x */`, 2, "", "SELECT", false, ""},
		{`SELECT 'it''s $4 ?', a$1 FROM t`, 0, "", "SELECT", false, ""},
		{`SELECT * FROM t WHERE id = $1 FOR UPDATE`, 1, "FOR UPDATE", "SELECT", false, ""},
		{`SELECT * FROM t for no key update skip locked`, 0, "FOR NO KEY UPDATE", "SELECT", false, ""},
		{`SELECT 'for update' -- FOR UPDATE`, 0, "", "SELECT", false, ""},
		{`WITH x AS (SELECT 1 FROM t) DELETE FROM t WHERE id IN (SELECT * FROM x)`, 0, "", "DELETE", false, ""},
		{`with recursive r(n) as (select 1) insert into t select n from r`, 0, "", "INSERT", false, ""},
		{`SELECT id FROM t WHERE id IN (SELECT value FROM json_each($1))`, 1, "", "SELECT", true, ""},
		{`SELECT id FROM t JOIN JSON_EACH ( $1 ) k ON k.value = t.id`, 1, "", "SELECT", true, ""},
		{`SELECT id FROM t WHERE id IN (SELECT value FROM json_each($1, '$.a'))`, 1, "", "SELECT", false, ""},
		{`SELECT id FROM t WHERE id IN (SELECT value FROM my_json_each($1))`, 1, "", "SELECT", false, ""},
		{`SELECT 1;`, 0, "", "SELECT", false, ""},
		{`SELECT 1; -- done`, 0, "", "SELECT", false, ""},
		{`SELECT 1; SELECT 2`, 0, "", "SELECT", false, "a second statement after the ;"},
		{`SELECT * FROM t WHERE id = ?`, 0, "", "SELECT", false, "the placeholder ?"},
		{`SELECT * FROM t WHERE id = ?1`, 0, "", "SELECT", false, "the placeholder ?1"},
		{`SELECT * FROM t WHERE id = :id`, 0, "", "SELECT", false, "the placeholder :id"},
		{`SELECT * FROM t WHERE id = @id`, 0, "", "SELECT", false, "the placeholder @id"},
		{`SELECT * FROM t WHERE id = $id`, 0, "", "SELECT", false, "a named placeholder $id"},
		{`SELECT $0`, 0, "", "SELECT", false, "the placeholder $0"},
		{`SELECT $1::text`, 1, "", "SELECT", false, "a Postgres cast ::text"},
		{`SELECT 'open`, 0, "", "SELECT", false, "a string literal ' is never closed"},
		{`SELECT "open`, 0, "", "SELECT", false, `a quoted name " is never closed`},
		{`SELECT [open`, 0, "", "SELECT", false, "a quoted name [ is never closed"},
		{`SELECT /* open`, 0, "", "SELECT", false, "a /* comment is never closed"},
	} {
		f := readSQL(c.sql)
		if f.params != c.params || f.lock != c.lock || (c.problem == "" && f.verb != c.verb) || f.jsonEach != c.jsonEach || (c.problem == "") != (f.problem == "") || (c.problem != "" && !strings.Contains(f.problem, c.problem)) {
			t.Errorf("readSQL(%q) = %+v; want params %d, lock %q, verb %q, json_each %v, problem %q", c.sql, f, c.params, c.lock, c.verb, c.jsonEach, c.problem)
		}
	}
}

type twoOfOneColumn struct {
	UserID int64
	User   int64 `db:"user_id"`
}

type noKey struct{ Email string }

type updatedKey struct {
	ID int64 `db:",key,updated"`
}

type badTag struct {
	ID int64 `db:"Id"`
}

type badOption struct {
	ID int64 `db:",auto"`
}

type unexported struct{ id int64 }

func TestDeclarationsThatCannotWorkPanicNamingTheLineAndTheFix(t *testing.T) {
	for _, c := range []struct {
		name string
		fn   func()
		want []string
	}{
		{"empty SQL", func() { NewQuery[User](" ") }, []string{"sqltext_test.go:", "the SQL is empty"}},
		{"an open literal", func() { NewStatement(`UPDATE t SET a = 'x`) }, []string{"sqlite.NewStatement", "is never closed"}},
		{"a row lock", func() { NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1 FOR UPDATE`) }, []string{"sqltext_test.go:", "takes a row lock (FOR UPDATE), which SQLite does not have", "inside sqlite.WithTx"}},
		{"a ? placeholder", func() { NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = ?`) }, []string{"the placeholder ?", "write $1, $2"}},
		{"a second statement", func() { NewStatement(`DELETE FROM a; DELETE FROM b`) }, []string{"a second statement"}},
		{"a pointer", func() { NewQuery[*User](`SELECT 1`) }, []string{"*sqlite.User is a pointer", "bites.Opt"}},
		{"no exported field", func() { NewQuery[unexported](`SELECT 1`) }, []string{"has no exported field"}},
		{"two fields of one column", func() { NewQuery[twoOfOneColumn](`SELECT 1`) }, []string{`are both the column "user_id"`}},
		{"a tag in capitals", func() { NewQuery[badTag](`SELECT 1`) }, []string{`column "Id" is not a lower-case SQL name`}},
		{"an unknown option", func() { NewQuery[badOption](`SELECT 1`) }, []string{`option "auto" is not one sqlite knows`}},
		{"key and updated", func() { NewTable[updatedKey]("t") }, []string{"tagged updated with key or default"}},
		{"a table name in capitals", func() { NewTable[User]("Users") }, []string{`the table name "Users" is not a lower-case SQL name`}},
		{"a table with no key", func() { NewTable[noKey]("t") }, []string{"has no key", `db:",key"`}},
		{"a scalar table", func() { NewTable[int64]("t") }, []string{"is one value, not a row"}},
		{"an order with no column", func() { NewFeed[OrderRow](`SELECT * FROM orders`, Desc()) }, []string{"the order has no column"}},
		{"an order column not in T", func() { NewFeed[OrderRow](`SELECT * FROM orders`, Asc("placed_at")) }, []string{`the order's column "placed_at" is not a column of sqlite.Order`}},
		{"an order column that may be NULL", func() { NewPage[OrderRow](`SELECT * FROM orders`, Asc("note", "id")) }, []string{`"note" is OrderRow.Note, which may be NULL`}},
		{"a Keyed without json_each", func() { NewKeyed[int64, Line](`SELECT id, order_id, sku FROM lines WHERE order_id = $1`, "order_id") }, []string{"does not read json_each($1)", "WHERE order_id IN (SELECT value FROM json_each($1))"}},
	} {
		withOnly(t, nil, func() { mustPanic(t, c.name, c.fn, c.want...) })
	}
}

func TestANumberedNamedPlaceholderAndADollarNameAreRefused(t *testing.T) {
	for sql, want := range map[string]string{
		`SELECT :1`:          "the placeholder :1",
		`SELECT @1`:          "the placeholder @1",
		`SELECT $1foo`:       "a named placeholder $1foo",
		`SELECT $1, $2 + $3`: "",
	} {
		if got := readSQL(sql).problem; (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: problem %q; want %q", sql, got, want)
		}
	}
}

func TestReadSQLAllowsLimitAndOrderByAsColumnLabels(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]string{
		`SELECT id, t.limit, x AS limit FROM t`:   "",
		`SELECT id, t.order, x AS by FROM t`:      "",
		`SELECT id FROM t LIMIT 10`:               "LIMIT",
		`SELECT id FROM t ORDER BY id`:            "ORDER BY",
		`SELECT id FROM t ORDER BY id LIMIT 10`:   "LIMIT",
		`SELECT id, t.limit FROM t ORDER BY id`:   "ORDER BY",
	} {
		if got := readSQL(sql).tail; got != want {
			t.Errorf("readSQL(%q).tail = %q; want %q", sql, got, want)
		}
	}
}
