package pg

import "testing"

func TestAFeedOrPageWhoseSQLOrdersOrLimitsItselfIsRefusedNamingWhatToChange(t *testing.T) {
	const cols = `SELECT id, user_id, total, note, created_at FROM orders`
	panics := func(name string, fn func(), want ...string) {
		t.Helper()
		defer func() {
			t.Helper()
			err, ok := recover().(error)
			if !ok {
				t.Errorf("%s: no panic", name)
				return
			}
			mustContain(t, err, want...)
		}()
		fn()
	}
	panics("ORDER BY", func() { NewFeed[OrderRow](cols+` ORDER BY total`, Asc("id")) },
		"tail_test.go:", "pg.NewFeed[pg.OrderRow]", "its own ORDER BY", "pg.Asc or pg.Desc")
	panics("LIMIT", func() { NewPage[OrderRow](cols+" WHERE total > 0\n\tlimit 10", Asc("id")) },
		"pg.NewPage[pg.OrderRow]", "its own LIMIT", "in a subquery")
	panics("OFFSET", func() { NewFeed[OrderRow](cols+` OFFSET 5`, Asc("id")) }, "its own OFFSET")
	panics("FETCH FIRST", func() { NewPage[OrderRow](cols+` FETCH FIRST 5 ROWS ONLY`, Asc("id")) }, "its own FETCH")
}

func TestOrderByAndLimitInASubqueryALiteralOrAColumnLabelAreNotTheStatementsTail(t *testing.T) {
	for name, sql := range map[string]string{
		"a subquery":       `SELECT * FROM (SELECT id FROM orders ORDER BY total LIMIT 10) AS t -- ORDER BY`,
		"a window":         `SELECT id, row_number() OVER (ORDER BY total) AS n FROM orders`,
		"a literal":        `SELECT id, 'order by limit' AS a, $q$ offset $q$ AS b FROM orders`,
		"column labels":    `SELECT id AS limit, t.offset FROM orders AS t`,
		"a WITH clause":    `WITH t AS (SELECT id FROM orders ORDER BY id LIMIT 1) SELECT id FROM t`,
		"a CTE and filter": `SELECT id FROM orders WHERE id IN (SELECT id FROM orders FETCH FIRST 1 ROW ONLY)`,
	} {
		if got := readSQL(sql).tail; got != "" {
			t.Errorf("%s: tail = %q", name, got)
		}
	}
}
