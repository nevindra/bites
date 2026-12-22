package pg

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nevindra/bites"
)

// checked is what Check says of the declarations declare makes, and of no other.
func checked(t *testing.T, db DB, declare func()) error {
	t.Helper()
	var err error
	withOnly(t, nil, func() {
		declare()
		err = checkDecls(ctx, db)
	})
	return err
}

// execAll runs the DDL of a test in its transaction.
func execAll(t *testing.T, db DB, ddl string) {
	t.Helper()
	if _, err := db.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
}

const nullTables = `
CREATE TYPE nn_text AS (a int);
CREATE DOMAIN filled AS text NOT NULL;
CREATE TABLE people (
	id     bigint PRIMARY KEY,
	bio    text,
	email  text,
	author bigint,
	used   timestamptz,
	meta   jsonb,
	tags   text[],
	nick   filled,
	name   text NOT NULL DEFAULT '',
	shout  text GENERATED ALWAYS AS (upper(name)) STORED
);
CREATE TABLE badges (id bigint PRIMARY KEY, owner bigint NOT NULL, label text);
CREATE VIEW people_view AS SELECT id, bio FROM people;`

type plainBio struct {
	ID  int64
	Bio string
}

type plainEmail struct {
	ID    int64
	Email string
}

type plainAuthor struct {
	ID     int64
	Author int64
}

type plainUsed struct {
	ID   int64
	Used time.Time
}

// A nullable column read into a plain field works until the first row that holds NULL, which is a
// 500 in production. Check knows the column allows it.
func TestCheckRefusesANullableColumnReadIntoAFieldThatTakesNoNULL(t *testing.T) {
	db := begin(t)
	execAll(t, db, nullTables)
	for name, c := range map[string]struct {
		declare func()
		want    []string
	}{
		"a query": {
			func() { NewQuery[plainBio](`SELECT id, bio FROM people WHERE id = $1`) },
			[]string{`the column "bio" is people.bio, which may be NULL`, "plainBio.Bio (string)", "bites.Opt[string]", "pointer", "coalesce(", "bio IS NOT NULL", "ALTER TABLE people ALTER COLUMN bio SET NOT NULL"},
		},
		"one column": {
			func() { NewQuery[string](`SELECT bio FROM people WHERE id = $1`) },
			[]string{`the column "bio" is people.bio, which may be NULL`, "a struct with one bites.Opt field", "coalesce("},
		},
		"an optional filter lets the NULLs through": {
			func() {
				NewQuery[plainEmail](`SELECT id, email FROM people WHERE ($1::text IS NULL OR email = $1)`)
			},
			[]string{`the column "email" is people.email, which may be NULL`},
		},
		"a WHERE that keeps only the NULLs": {
			func() { NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio IS NULL`) },
			[]string{`which may be NULL`},
		},
		"a comparison that lets NULL through": {
			func() { NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio IS DISTINCT FROM 'x'`) },
			[]string{`which may be NULL`},
		},
		"another table's column of that name": {
			func() {
				NewQuery[plainBio](`SELECT p.id, p.bio FROM people p JOIN badges b ON b.owner = p.id WHERE b.label IS NOT NULL`)
			},
			[]string{`which may be NULL`},
		},
		"the ON of a LEFT JOIN filters nothing of its left side": {
			func() {
				NewQuery[plainAuthor](`SELECT p.id, p.author FROM people p LEFT JOIN badges b ON b.owner = p.author`)
			},
			[]string{`the column "author" is people.author, which may be NULL`},
		},
		"an aggregate's FILTER filters no row": {
			func() {
				NewQuery[struct {
					ID  int64
					Bio string
					N   int64
				}](`SELECT id, bio, (SELECT count(*) FILTER (WHERE bio IS NOT NULL) FROM people) AS n FROM people`)
			},
			[]string{`which may be NULL`},
		},
		"an update that writes another column": {
			func() { NewQuery[plainBio](`UPDATE people SET email = $2 WHERE id = $1 RETURNING id, bio`) },
			[]string{`which may be NULL`},
		},
		"a keyed load": {
			func() {
				NewKeyed[int64, plainBio](`SELECT id, bio FROM people WHERE id = ANY($1)`, "id")
			},
			[]string{`which may be NULL`},
		},
	} {
		err := checked(t, db, c.declare)
		t.Run(name, func(t *testing.T) { mustContain(t, err, c.want...) })
	}

	// A table: the same T is written and read, and the refusal is said once.
	err := checked(t, db, func() { NewTable[plainPerson]("people") })
	mustContain(t, err, `the column "bio" is people.bio, which may be NULL`, "plainPerson.Bio (string)")
	if n := strings.Count(err.Error(), "people.bio"); n != 1 {
		t.Errorf("the column is named %d times: %v", n, err)
	}
}

type plainPerson struct {
	ID  int64
	Bio string
}

type nullReady struct {
	ID    int64
	Bio   bites.Opt[string]
	Email *string
	Meta  map[string]any
	Tags  []string
	Used  sql.NullTime
	Note  pgtype.Text `db:"note"`
	Raw   json.RawMessage
}

// Check refuses only what it can tell will fail: it says nothing of an expression, of a view, of a
// column a condition of the statement may keep the NULLs out of, or of one the statement writes.
func TestCheckAcceptsANullableColumnThatCannotOrMayNotReachAPlainFieldAsNULL(t *testing.T) {
	db := begin(t)
	execAll(t, db, nullTables)
	err := checked(t, db, func() {
		NewQuery[nullReady](`SELECT id, bio, email, meta, tags, used, bio AS note, meta AS raw FROM people`)
		NewQuery[plainBio](`SELECT id, coalesce(bio, '') AS bio FROM people`)
		NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio IS NOT NULL`)
		NewQuery[plainBio](`SELECT p.id, p.bio FROM people AS p WHERE p."bio" IS NOT NULL AND p.id = $1`)
		NewQuery[plainEmail](`SELECT id, email FROM people WHERE email = $1`)
		NewQuery[plainEmail](`SELECT id, email FROM people WHERE email = $1 OR email = $2`)
		NewQuery[plainEmail](`SELECT id, email FROM people WHERE lower(email) = lower($1)`)
		NewQuery[plainEmail](`SELECT id, email FROM people WHERE email LIKE $1`)
		NewQuery[plainAuthor](`SELECT id, author FROM people WHERE author = ANY($1)`)
		NewQuery[plainAuthor](`SELECT id, author FROM people WHERE author BETWEEN $1 AND $2`)
		NewQuery[plainAuthor](`SELECT p.id, p.author FROM people p JOIN badges b ON b.owner = p.author`)
		NewQuery[plainAuthor](`SELECT t.id, t.author FROM (SELECT id, author FROM people WHERE author IS NOT NULL) AS t`)
		NewQuery[plainAuthor](`WITH a AS (SELECT id, author FROM people WHERE author IS NOT NULL) SELECT id, author FROM a`)
		NewQuery[plainAuthor](`WITH a AS (SELECT id, author FROM people) SELECT a.id, a.author FROM a WHERE a.author > 0`)
		NewQuery[plainAuthor](`SELECT t.id, t.author FROM (SELECT id, author FROM people) AS t WHERE t.author IS NOT NULL`)
		NewQuery[plainBio](`SELECT id, bio FROM people_view`)
		NewQuery[plainBio](`SELECT id, upper(bio) AS bio FROM people`)
		NewQuery[plainBio](`INSERT INTO people (id, bio) VALUES ($1, $2) RETURNING id, bio`)
		NewQuery[plainBio](`UPDATE people SET bio = $2 WHERE id = $1 RETURNING id, bio`)
		NewQuery[plainUsed](`UPDATE people SET used = now() WHERE id = $1 AND used IS NULL RETURNING id, used`)
		NewQuery[struct {
			ID    int64
			Nick  string
			Name  string
			Shout string
		}](`SELECT id, nick, name, shout FROM people`)
		NewKeyed[int64, plainAuthor](`SELECT id, author FROM people WHERE author = ANY($1)`, "author")
		NewFeed[plainAuthor](`SELECT id, author FROM people WHERE author IS NOT NULL`, Asc("author", "id"))
		NewPage[plainAuthor](`SELECT id, author FROM people WHERE author IS NOT NULL`, Asc("author", "id"))
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A Page's order column cannot be an Opt or a pointer, so those are not among the ways out.
func TestCheckRefusesAPageOrderedByANullableColumnWithoutAdvisingAnOpt(t *testing.T) {
	db := begin(t)
	execAll(t, db, nullTables)
	err := checked(t, db, func() { NewPage[plainAuthor](`SELECT id, author FROM people`, Asc("author", "id")) })
	mustContain(t, err, `the column "author" is people.author, which may be NULL`, "coalesce(", "author IS NOT NULL")
	if strings.Contains(err.Error(), "bites.Opt") {
		t.Errorf("an order column cannot be a bites.Opt: %v", err)
	}
}

type scored struct {
	ID    int64
	Score float64
}

type narrow struct {
	ID    int64
	Score float32
}

type exact struct {
	ID    int64
	Score pgtype.Numeric
}

// A cursor holds the Go value of the order's column. A float64 is not what a numeric holds (the
// average 4.3333333333333333 reads as 4.333333333333333), so the next page starts before the last
// row, for ever, or after rows that tie, which are lost.
func TestCheckRefusesAFeedOrderedByAColumnItsFloatFieldCannotHold(t *testing.T) {
	db := begin(t)
	execAll(t, db, `
CREATE TABLE products (id bigint PRIMARY KEY, price numeric(12,2) NOT NULL, weight numeric NOT NULL, wide numeric(30,10) NOT NULL, ratio double precision NOT NULL);
CREATE TABLE reviews (product_id bigint NOT NULL, stars int NOT NULL);
INSERT INTO products SELECT g, g, g, g, g FROM generate_series(1, 6) g;
INSERT INTO reviews SELECT p, s FROM generate_series(1, 6) p, (VALUES (4), (4), (5)) v(s)`)
	const avg = `SELECT p.id, coalesce(avg(r.stars), 0) AS score FROM products p JOIN reviews r ON r.product_id = p.id GROUP BY p.id`
	for name, declare := range map[string]func(){
		"an average":               func() { NewFeed[scored](avg, Asc("score", "id")) },
		"an unbounded numeric":     func() { NewFeed[scored](`SELECT id, weight AS score FROM products`, Desc("score", "id")) },
		"more digits than a float": func() { NewFeed[scored](`SELECT id, wide AS score FROM products`, Asc("score", "id")) },
		"a float32 of a numeric":   func() { NewFeed[narrow](`SELECT id, price AS score FROM products`, Asc("score", "id")) },
	} {
		err := checked(t, db, declare)
		t.Run(name, func(t *testing.T) {
			mustContain(t, err, `the order's column "score"`, "cannot hold", "::float8", "pgtype.Numeric")
		})
	}

	err := checked(t, db, func() { NewFeed[narrow](`SELECT id, ratio AS score FROM products`, Asc("score", "id")) })
	mustContain(t, err, `the order's column "score" is float8`, "cannot hold", "make the field a float64")

	var floats *Feed[scored]
	var numerics *Feed[exact]
	err = checked(t, db, func() {
		floats = NewFeed[scored](`SELECT p.id, coalesce(avg(r.stars), 0)::float8 AS score FROM products p JOIN reviews r ON r.product_id = p.id GROUP BY p.id`, Asc("score", "id"))
		numerics = NewFeed[exact](avg, Desc("score", "id"))
		NewFeed[scored](`SELECT id, price AS score FROM products`, Asc("score", "id"))
		NewFeed[scored](`SELECT id, ratio AS score FROM products`, Asc("score", "id"))
		NewFeed[scored](`SELECT id, weight::numeric(15, 4) AS score FROM products WHERE weight IS NOT NULL`, Asc("id"))
	})
	if err != nil {
		t.Fatal(err)
	}
	walk := func(page func(FeedQuery) ([]int64, bites.Opt[Cursor], error)) (ids []int64, pages int) {
		q := FeedQuery{Limit: 2}
		for {
			got, next, err := page(q)
			if err != nil {
				t.Fatal(err)
			}
			ids, pages = append(ids, got...), pages+1
			c, ok := next.Get()
			if !ok || pages > 10 {
				return ids, pages
			}
			q.After = bites.Some(c)
		}
	}
	ids, pages := walk(func(q FeedQuery) ([]int64, bites.Opt[Cursor], error) {
		p, err := floats.Fetch(ctx, db, q)
		var ids []int64
		for _, r := range p.Items {
			ids = append(ids, r.ID)
		}
		return ids, p.Next, err
	})
	if len(ids) != 6 || pages != 3 {
		t.Errorf("a float8 average: ids %v in %d pages, want 6 in 3", ids, pages)
	}
	ids, pages = walk(func(q FeedQuery) ([]int64, bites.Opt[Cursor], error) {
		p, err := numerics.Fetch(ctx, db, q)
		var ids []int64
		for _, r := range p.Items {
			ids = append(ids, r.ID)
		}
		return ids, p.Next, err
	})
	if len(ids) != 6 || pages != 3 {
		t.Errorf("a pgtype.Numeric average: ids %v in %d pages, want 6 in 3", ids, pages)
	}
}

type keyedByK struct {
	ID int64
	K  string
}

type ranked struct {
	ID int64
	N  int64
}

// A row whose order expression is NULL is never paged past, and nothing says so.
func TestCheckRefusesAFeedOrderedByAnExpressionThatMayBeNull(t *testing.T) {
	db := begin(t)
	execAll(t, db, `CREATE TABLE words (id bigint PRIMARY KEY, a text, b text NOT NULL)`)
	for name, sql := range map[string]string{
		"a function":        `SELECT id, lower(a) AS k FROM words`,
		"inside a subquery": `SELECT * FROM (SELECT id, lower(a) AS k FROM words) AS t`,
		"an operator":       `SELECT id, a || b AS k FROM words`,
		"a scalar subquery": `SELECT id, (SELECT max(b) FROM words) k FROM words`,
		"a CASE":            `SELECT id, CASE WHEN b <> '' THEN a END AS k FROM words`,
	} {
		err := checked(t, db, func() { NewFeed[keyedByK](sql, Asc("k", "id")) })
		t.Run(name, func(t *testing.T) {
			mustContain(t, err, `the order's column "k" is an expression`, "coalesce(", "k IS NOT NULL")
		})
	}
	err := checked(t, db, func() {
		NewFeed[keyedByK](`SELECT id, coalesce(lower(a), '') AS k FROM words`, Asc("k", "id"))
		NewFeed[keyedByK](`SELECT * FROM (SELECT id, lower(a) AS k FROM words) AS t WHERE k IS NOT NULL`, Asc("k", "id"))
		NewFeed[keyedByK](`SELECT id, 'x' AS k FROM words`, Asc("k", "id"))
		NewFeed[keyedByK](`SELECT id, b AS k FROM words`, Asc("k", "id"))
		NewFeed[keyedByK](`SELECT id, b AS k FROM words UNION ALL SELECT id, b FROM words`, Asc("k", "id"))
		NewFeed[keyedByK](`SELECT g.id, g.k FROM (VALUES (1::bigint, 'a')) AS g(id, k)`, Asc("k", "id"))
		NewFeed[ranked](`SELECT id, count(*) AS n FROM words GROUP BY id`, Desc("n", "id"))
		NewFeed[ranked](`SELECT id, count(*) OVER () AS n FROM words`, Desc("n", "id"))
	})
	if err != nil {
		t.Fatal(err)
	}
}

type paged struct {
	ID int64
	At time.Time
}

// "p.at IS NOT NULL" says nothing of c.at, and the rows a LEFT JOIN leaves without a c are lost.
func TestCheckReadsTheTableOfAnISNOTNULLAndNotOnlyItsColumnsName(t *testing.T) {
	db := begin(t)
	execAll(t, db, `
CREATE TABLE zp (id bigint PRIMARY KEY, at timestamptz NOT NULL);
CREATE TABLE zc (id bigint PRIMARY KEY, parent bigint NOT NULL, at timestamptz NOT NULL)`)
	for name, sql := range map[string]string{
		"another table's column":     `SELECT p.id, c.at FROM zp p LEFT JOIN zc c ON c.parent = p.id WHERE p.at IS NOT NULL AND p.id IS NOT NULL`,
		"the table's name":           `SELECT zp.id, zc.at FROM zp LEFT JOIN zc ON zc.parent = zp.id WHERE zp.at IS NOT NULL AND zp.id IS NOT NULL`,
		"the other side of itself":   `SELECT a.id, b.at FROM zp a LEFT JOIN zp b ON b.id = a.id + 1 WHERE a.at IS NOT NULL AND a.id IS NOT NULL`,
		"another column as its name": `SELECT p.id, c.at AS seen FROM zp p LEFT JOIN zc c ON c.parent = p.id WHERE p.at IS NOT NULL AND p.id IS NOT NULL`,
	} {
		col := "at"
		if strings.Contains(sql, "AS seen") {
			sql, col = strings.Replace(sql, "AS seen", "AS stamp", 1), "stamp"
		}
		err := checked(t, db, func() {
			if col == "at" {
				NewFeed[paged](sql, Asc("at", "id"))
				return
			}
			NewFeed[struct {
				ID    int64
				Stamp time.Time
			}](sql, Asc("stamp", "id"))
		})
		t.Run(name, func(t *testing.T) { mustContain(t, err, `the order's column "`+col+`"`, "outer join", "IS NOT NULL") })
	}
	err := checked(t, db, func() {
		NewFeed[paged](`SELECT p.id, c.at FROM zp p LEFT JOIN zc c ON c.parent = p.id WHERE c.at IS NOT NULL AND p.id IS NOT NULL`, Asc("at", "id"))
		NewFeed[paged](`SELECT zp.id, zc.at FROM public.zp LEFT JOIN zc ON zc.parent = zp.id WHERE zc.at IS NOT NULL AND zp.id IS NOT NULL`, Desc("at", "id"))
		NewFeed[paged](`SELECT a.id, b.at FROM zp a LEFT JOIN zp b ON b.id = a.id + 1 WHERE b.at IS NOT NULL AND a.id IS NOT NULL`, Asc("at", "id"))
		NewFeed[paged](`SELECT * FROM (SELECT p.id, c.at FROM zp p LEFT JOIN zc c ON c.parent = p.id) AS t WHERE t.at IS NOT NULL AND t.id IS NOT NULL`, Asc("at", "id"))
	})
	if err != nil && !strings.Contains(err.Error(), `relation "public.zp" does not exist`) {
		t.Fatal(err)
	}
}

type moodRow struct {
	ID int64
	M  int
}

type moodText string

type scannedMood struct{ s string }

func (m *scannedMood) Scan(src any) error { m.s, _ = src.(string); return nil }

// pgx plans a type it does not know by the Go type, so an enum read into an int passes its planner
// and fails on the first row with strconv.ParseInt.
func TestCheckRefusesAnEnumReadIntoAFieldThatIsNotReadFromText(t *testing.T) {
	db := begin(t)
	execAll(t, db, `
CREATE TYPE mood AS ENUM ('ok', 'bad');
CREATE TABLE feelings (id bigint PRIMARY KEY, m mood NOT NULL, ms mood[] NOT NULL);
INSERT INTO feelings VALUES (1, 'ok', '{ok,bad}')`)
	for name, declare := range map[string]func(){
		"an int":     func() { NewQuery[moodRow](`SELECT id, m FROM feelings`) },
		"one column": func() { NewQuery[int64](`SELECT m FROM feelings`) },
		"a bool": func() {
			NewQuery[struct{ M bool }](`SELECT m FROM feelings`)
		},
		"ints of an array": func() {
			NewQuery[struct{ Ms []int }](`SELECT ms FROM feelings`)
		},
	} {
		err := checked(t, db, declare)
		t.Run(name, func(t *testing.T) { mustContain(t, err, "cannot be read into") })
	}
	var text *Query[struct {
		M    moodText
		M2   string
		M3   bites.Opt[string]
		M4   *moodText
		M5   []byte
		M6   scannedMood
		M7   any
		Ms   []string
		Id64 int64 `db:"id"`
	}]
	err := checked(t, db, func() {
		text = NewQuery[struct {
			M    moodText
			M2   string
			M3   bites.Opt[string]
			M4   *moodText
			M5   []byte
			M6   scannedMood
			M7   any
			Ms   []string
			Id64 int64 `db:"id"`
		}](`SELECT m, m AS m2, m AS m3, m AS m4, m AS m5, m AS m6, m AS m7, ms, id FROM feelings`)
	})
	if err != nil {
		t.Fatal(err)
	}
	// What Check accepts, a row reads.
	if _, err := text.All(ctx, db); err != nil {
		t.Fatal(err)
	}
}

func TestCheckSaysAMistakeOfOneDeclarationOnce(t *testing.T) {
	db := begin(t)
	err := checked(t, db, func() {
		NewTable[plainPerson]("nowhere")
		NewFeed[plainPerson](`SELECT id, bio FROM nowhere_either`, Asc("id"))
	})
	for _, name := range []string{`relation "nowhere" does not exist`, `relation "nowhere_either" does not exist`} {
		if n := strings.Count(err.Error(), name); n != 1 {
			t.Errorf("%s is said %d times: %v", name, n, err)
		}
	}
}

// A CHECK can tie one column's NULL to another's, which the statement's condition is then about.
func TestCheckSaysNothingOfAColumnACHECKTiesToOneTheSQLFilters(t *testing.T) {
	db := begin(t)
	execAll(t, db, `CREATE TABLE stops (id bigint PRIMARY KEY, at timestamptz, bio text, CHECK ((at IS NULL) = (bio IS NULL)), CHECK (length(bio) > 0))`)
	if err := checked(t, db, func() { NewQuery[plainBio](`SELECT id, bio FROM stops WHERE at IS NOT NULL`) }); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`SELECT id, bio FROM stops`, `SELECT id, bio FROM stops WHERE at IS NULL`, `SELECT id, bio FROM stops WHERE id > 0`} {
		err := checked(t, db, func() { NewQuery[plainBio](sql) })
		mustContain(t, err, `the column "bio" is stops.bio, which may be NULL`)
	}
}
