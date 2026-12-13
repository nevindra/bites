package migrate

import "testing"

func TestTheNameAndTableOfAConcurrentIndexAreReadFromItsStatementAndNotFromCommentsOrLiterals(t *testing.T) {
	for _, c := range []struct{ sql, name, table string }{
		{"-- bites:no-transaction\nCREATE INDEX CONCURRENTLY IF NOT EXISTS a_n_idx ON a (n)", "a_n_idx", "a"},
		{`create unique index concurrently A_N_Idx on only app.a (n)`, "a_n_idx", "app.a"},
		{`/* CREATE INDEX CONCURRENTLY other ON b */ CREATE INDEX CONCURRENTLY "A ""b""" ON "App" . "T" (n)`, `A "b"`, `"App"."T"`},
		{"CREATE INDEX CONCURRENTLY ON a (n)", "", ""},
		{"CREATE INDEX a_n_idx ON a (n)", "", ""},
		{"-- CREATE INDEX CONCURRENTLY a_n_idx ON a (n)\nSELECT 1", "", ""},
		{"SELECT 'CREATE INDEX CONCURRENTLY a_n_idx ON a (n)'", "", ""},
		{"", "", ""},
	} {
		name, table, ok := concurrentIndex(c.sql)
		if ok != (c.name != "") || ok && (name != c.name || table != c.table) {
			t.Errorf("%q: (%q, %q, %v); want (%q, %q)", c.sql, name, table, ok, c.name, c.table)
		}
	}
}
