package sqlite

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

func TestAFeedPagesInKeysetOrderAndItsLastPageHasNoNext(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "feed@x", "F")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		// two orders share each time, so the id decides between them
		if _, err := orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: int64(i), CreatedAt: base.Add(time.Duration(i/2) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	var seen []int64
	q := FeedQuery{Limit: 2}
	for page := 0; ; page++ {
		got, err := ordersOf.Fetch(ctx, db, q, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range got.Items {
			seen = append(seen, o.Total)
		}
		c, ok := got.Next.Get()
		if !ok {
			break
		}
		if page > 5 {
			t.Fatal("the feed never ended")
		}
		q.After = bites.Some(c)
	}
	if fmt.Sprint(seen) != "[4 3 2 1 0]" {
		t.Fatalf("read %v; want [4 3 2 1 0], newest first with the id deciding a tie", seen)
	}
}

func TestATamperedCursorIsA400AndNeverA500(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "tamper@x", "T")
	for range 3 {
		orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: 1})
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/users/{id}/orders", func(ctx context.Context, in struct {
		ID int64 `path:"id"`
		FeedQuery
	}) (FeedPage[OrderRow], error) {
		return ordersOf.Fetch(ctx, db, in.FeedQuery, in.ID)
	})
	srv := bitetest.New(t, app)
	base := "/users/" + strconv.FormatInt(u.ID, 10) + "/orders?limit=1"
	first := srv.Get(base).Expect(200).JSON[FeedPage[OrderRow]]()
	if !first.Next.IsSet() {
		t.Fatalf("first page: %+v; want a next cursor", first)
	}
	other := foreignCursor(t)
	for _, bad := range []string{"not*base64", "bm90IGpzb24", "WyJ4Il0", other, strings.Repeat("A", 2000)} {
		r := srv.Get(base + "&after=" + bad)
		if r.Status != 400 {
			t.Errorf("after=%s: %d %s; want a 400", bad, r.Status, r.Text())
		}
	}
	// Altered inside the base64url alphabet, so the FeedQuery tag lets it through to Fetch, which
	// names the parameter all the same.
	for _, bad := range []string{"not_base64url_json", "bm90IGpzb24", "WyJ4Il0", other, string(first.Next.Or("")) + "A", "A" + string(first.Next.Or(""))[1:]} {
		srv.Get(base + "&after=" + bad).Expect(400).ExpectInvalid("query.after")
	}
	r := srv.Get(base + "&after=bad*")
	if !strings.Contains(r.Text(), "query.after") {
		t.Errorf("a cursor that is not base64url does not name the parameter: %s", r.Text())
	}
	r = srv.Get("/users/1/orders?limit=101")
	if r.Status != 400 || !strings.Contains(r.Text(), "query.limit") {
		t.Errorf("limit=101: %d %s; want a 400 naming query.limit", r.Status, r.Text())
	}
}

func TestFeedQueryAndPageQueryStateTheirRulesAsTagsWhetherEmbeddedOrUsedAsTheInput(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "tags@x", "T")
	for i := range 3 {
		orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: int64(i)})
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/embedded", func(ctx context.Context, in struct {
		ID int64 `query:"id"`
		FeedQuery
	}) (FeedPage[OrderRow], error) {
		return ordersOf.Fetch(ctx, db, in.FeedQuery, in.ID)
	})
	app.Public().Get("/input", func(ctx context.Context, in FeedQuery) (FeedPage[OrderRow], error) {
		return ordersOf.Fetch(ctx, db, in, u.ID)
	})
	app.Public().Get("/offset", func(ctx context.Context, in PageQuery) (OffsetPage[OrderRow], error) {
		return ordersByID.Fetch(ctx, db, in, u.ID)
	})
	srv := bitetest.New(t, app)
	id := "id=" + strconv.FormatInt(u.ID, 10)
	if got := srv.Get("/embedded?" + id).Expect(200).JSON[FeedPage[OrderRow]](); len(got.Items) != 3 || got.Next.IsSet() {
		t.Errorf("no limit sent: %+v; want the default 50, so all 3 rows and no next page", got)
	}
	for _, target := range []string{"/embedded?" + id + "&limit=101", "/embedded?" + id + "&limit=0"} {
		srv.Get(target).Expect(400).ExpectInvalid("query.limit")
	}
	srv.Get("/embedded?" + id + "&after=bad*").Expect(400).ExpectInvalid("query.after")
	if got := srv.Get("/input?limit=2").Expect(200).JSON[FeedPage[OrderRow]](); len(got.Items) != 2 || !got.Next.IsSet() {
		t.Errorf("FeedQuery as the Input, limit 2: %+v; want 2 rows and a next cursor", got)
	}
	srv.Get("/input?limit=101").Expect(400).ExpectInvalid("query.limit")
	if got := srv.Get("/offset?limit=2&offset=1").Expect(200).JSON[OffsetPage[OrderRow]](); len(got.Items) != 2 || got.Total != 3 || got.Offset != 1 {
		t.Errorf("offset 1 limit 2: %+v; want 2 rows of 3", got)
	}
	srv.Get("/offset?offset=10001").Expect(400).ExpectInvalid("query.offset")
	srv.Get("/offset?limit=101").Expect(400).ExpectInvalid("query.limit")
	if got := srv.Get("/offset").Expect(200).JSON[OffsetPage[OrderRow]](); len(got.Items) != 3 || got.Offset != 0 {
		t.Errorf("nothing sent: %+v; want offset 0 and the default limit 50", got)
	}
}

func TestFetchRefusesAQueryBuiltByHandWithoutALimitSayingWhichStructToGive(t *testing.T) {
	t.Parallel()
	db := open(t)
	_, err := ordersOf.Fetch(ctx, db, FeedQuery{}, int64(1))
	mustContain(t, err, "sqlite.NewFeed[sqlite.OrderRow]", "the limit 0 is outside 1 to 100", "sqlite.FeedQuery the request decoded")
	_, err = ordersOf.Fetch(ctx, db, FeedQuery{Limit: 101}, int64(1))
	mustContain(t, err, "the limit 101 is outside 1 to 100")
	_, err = ordersByID.Fetch(ctx, db, PageQuery{}, int64(1))
	mustContain(t, err, "sqlite.NewPage[sqlite.OrderRow]", "the limit 0 or the offset 0 is outside its range", "sqlite.PageQuery the request decoded")
	_, err = ordersByID.Fetch(ctx, db, PageQuery{Limit: 10, Offset: 10001}, int64(1))
	mustContain(t, err, "the offset 10001")
	_, err = ordersByID.Fetch(ctx, db, PageQuery{Limit: 10, Offset: -1}, int64(1))
	mustContain(t, err, "the offset -1")
}

// foreignCursor is a cursor of the right shape made by another list: its tag is not ordersOf's.
func foreignCursor(t *testing.T) string {
	f := NewFeed[OrderRow](`SELECT id, user_id, total, note, created_at FROM orders`, Desc("created_at", "id"))
	c, err := f.encode(OrderRow{ID: 1, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	return string(c)
}

func TestAPageCountsTheTotalInTheSameStatementAndPastTheLastRow(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "page@x", "P")
	for i := range 5 {
		orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: int64(i)})
	}
	p, err := ordersByID.Fetch(ctx, db, PageQuery{Offset: 2, Limit: 2}, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 5 || p.Offset != 2 || len(p.Items) != 2 || p.Items[0].Total != 2 {
		t.Fatalf("page = %+v; want rows 2 and 3 of 5", p)
	}
	past, err := ordersByID.Fetch(ctx, db, PageQuery{Offset: 50, Limit: 2}, u.ID)
	if err != nil || past.Total != 5 || len(past.Items) != 0 || past.Items == nil {
		t.Fatalf("past the end = %+v, %v; want no rows and the total 5", past, err)
	}
}

// ADR 0122: the Feed's wrapping is flattened by SQLite, so the index on (user_id, created_at, id)
// serves the first page and the page after a cursor, read backwards for Desc, with no sort.
func TestTheFeedsWrappedQueryIsServedByTheIndexWithoutASort(t *testing.T) {
	t.Parallel()
	db := open(t)
	for _, sql := range []string{ordersOf.first, ordersOf.after} {
		rows, err := db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+sql, make([]any, readSQL(sql).params)...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int64
			var detail string
			rows.Scan(&id, &parent, &unused, &detail)
			plan = append(plan, detail)
		}
		rows.Close()
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, "orders_user_created") || strings.Contains(text, "TEMP B-TREE") {
			t.Fatalf("the plan of %s does not read the index in order:\n%s", sql, text)
		}
	}
}

type nullOrderRow struct {
	ID int64
	N  sql.NullInt64
}

func TestANullInACursorIsA400AndANullInTheLastRowOfAPageIsNoCursor(t *testing.T) {
	t.Parallel()
	db := open(t)
	b, err := json.Marshal([]any{ordersOf.tag, nil, 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ordersOf.Fetch(ctx, db, FeedQuery{Limit: 1, After: bites.Some(Cursor(base64.RawURLEncoding.EncodeToString(b)))}, int64(1))
	mustContain(t, err, "query.after", `the cursor's value for "created_at"`)

	if _, err := db.ExecContext(ctx, `CREATE TABLE null_order (id INTEGER PRIMARY KEY, n INTEGER) STRICT; INSERT INTO null_order VALUES (1, NULL), (2, 1)`); err != nil {
		t.Fatal(err)
	}
	var feed *Feed[nullOrderRow]
	withOnly(t, nil, func() { feed = NewFeed[nullOrderRow](`SELECT id, n FROM null_order`, Asc("n", "id")) })
	got, err := feed.Fetch(ctx, db, FeedQuery{Limit: 1})
	mustContain(t, err, `the order's column "n" is NULL in the last row of the page`, "NOT NULL")
	if got.Next.IsSet() {
		t.Errorf("a cursor was given: %+v", got)
	}
}

func TestAFeedAndAPageRefuseSQLWithAnOrderByOrALimitOfItsOwn(t *testing.T) {
	const cols = `SELECT id, user_id, total, note, created_at FROM orders`
	withOnly(t, nil, func() {
		mustPanic(t, "ORDER BY", func() { NewFeed[OrderRow](cols+` ORDER BY total`, Asc("id")) },
			"page_test.go:", "sqlite.NewFeed[sqlite.OrderRow]", "its own ORDER BY", "sqlite.Asc or sqlite.Desc")
		mustPanic(t, "LIMIT", func() { NewPage[OrderRow](cols+" WHERE total > 0\n\tlimit 10", Asc("id")) },
			"sqlite.NewPage[sqlite.OrderRow]", "its own LIMIT", "in a subquery")
		// Inside parentheses and comments it is another query's order.
		NewFeed[OrderRow](`SELECT * FROM (`+cols+` ORDER BY total LIMIT 10) -- ORDER BY`, Asc("id"))
		NewFeed[OrderRow](cols+` WHERE total IN (SELECT total FROM orders ORDER BY total LIMIT 1)`, Asc("id"))
	})
}

// pageAll follows next until it is absent, failing the test if it goes past most rows.
func pageAll[T any](t *testing.T, f *Feed[T], db DB, limit, most int) (rows []T, pages int, err error) {
	t.Helper()
	q := FeedQuery{Limit: limit}
	for {
		got, err := f.Fetch(ctx, db, q)
		if err != nil {
			return rows, pages, err
		}
		pages++
		rows = append(rows, got.Items...)
		c, ok := got.Next.Get()
		if !ok {
			return rows, pages, nil
		}
		if len(rows) >= most {
			t.Fatalf("the feed goes on after %d rows, of %d", len(rows), most)
		}
		q.After = bites.Some(c)
	}
}

var stampedFeed = NewFeed[stampedEvent](`SELECT id, created_at FROM stamped`, Desc("created_at", "id"))

func TestAFeedOverATimeDefaultedInTheStoredFormPagesToItsEnd(t *testing.T) {
	t.Parallel()
	db := stampedDB(t, "(strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))")
	for range 6 {
		if _, err := db.ExecContext(ctx, `INSERT INTO stamped DEFAULT VALUES`); err != nil {
			t.Fatal(err)
		}
	}
	rows, pages, err := pageAll(t, stampedFeed, db, 2, 6)
	if err != nil || pages != 3 || len(rows) != 6 {
		t.Fatalf("%d rows in %d pages, %v; want 6 in 3", len(rows), pages, err)
	}
}

func TestAFeedRefusesToPageAfterATimeThatIsNotStoredInTheStoredForm(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"SQLite's own":      "2026-12-22 10:00:00",
		"no milliseconds":   "2026-12-22T10:00:00Z",
		"an offset":         "2026-12-22T17:00:00.000+07:00",
		"finer than stored": "2026-12-22T10:00:00.000001Z",
	} {
		db := stampedDB(t, "")
		for range 6 {
			if _, err := db.ExecContext(ctx, `INSERT INTO stamped (created_at) VALUES ($1)`, value); err != nil {
				t.Fatal(err)
			}
		}
		rows, _, err := pageAll(t, stampedFeed, db, 2, 6)
		mustContain(t, err, "page_test.go:", `the order's column "created_at"`, fmt.Sprintf("%q", value))
		if len(rows) != 0 {
			t.Errorf("%s: %d rows were answered with the refusal", name, len(rows))
		}
		// The last page has no cursor, so nothing can repeat and the rows are answered.
		got, err := stampedFeed.Fetch(ctx, db, FeedQuery{Limit: 6})
		if err != nil || len(got.Items) != 6 {
			t.Errorf("%s: the last page: %d rows, %v; want 6", name, len(got.Items), err)
		}
	}
}
