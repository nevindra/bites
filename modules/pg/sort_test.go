package pg

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type UserSort struct{}

func (UserSort) SortBy() SortBy {
	return SortBy{Unique: "id", Columns: []string{"name", "created_at"}}
}

type NumberedSort struct{}

func (NumberedSort) SortBy() SortBy {
	return SortBy{Unique: "id", Columns: []string{"name", "id"}}
}

const userCols = `SELECT id, email, name, age, created_at FROM users WHERE email LIKE $1`

var (
	sortedUsers = NewSortedFeed[User, UserSort](userCols)
	pagedUsers  = NewSortedPage[User, NumberedSort](userCols)
)

type sortedQuery struct {
	Sort  Sort[UserSort]    `query:"sort" default:"-name"`
	After bites.Opt[Cursor] `query:"after" validate:"min=1,max=1024" pattern:"^[A-Za-z0-9_-]+$"`
	Limit Limit             `query:"limit" validate:"min=1,max=200" default:"2"`
}

type pagedQuery struct {
	Sort   Sort[NumberedSort] `query:"sort" default:"name"`
	Offset Offset             `query:"offset" validate:"min=0,max=10000" default:"0"`
	Limit  Limit              `query:"limit" validate:"min=1,max=200" default:"2"`
}

func sortApp(db DB) *bites.App {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/users", func(ctx context.Context, in struct{ sortedQuery }) (FeedPage[User], error) {
		return sortedUsers.Fetch(ctx, db, in.Sort, in.After, in.Limit, "sorted-%")
	})
	app.Public().Get("/paged", func(ctx context.Context, in struct{ pagedQuery }) (OffsetPage[User], error) {
		return pagedUsers.Fetch(ctx, db, in.Sort, in.Offset, in.Limit, "sorted-%")
	})
	return app
}

// sortedFixture inserts five users, three of them sharing a name, so a tie has to be broken.
func sortedFixture(t *testing.T) (DB, []User) {
	db := begin(t)
	var all []User
	for i, name := range []string{"cara", "ana", "bo", "ana", "ana"} {
		all = append(all, mustInsertUser(t, db, fmt.Sprintf("sorted-%d@x", i), name))
	}
	return db, all
}

func emails(us []User) string {
	var s []string
	for _, u := range us {
		s = append(s, strings.TrimSuffix(strings.TrimPrefix(u.Email, "sorted-"), "@x")+u.Name[:1])
	}
	return strings.Join(s, " ")
}

// readAllPages follows the cursors of one sort to the end.
func readAllPages(t *testing.T, srv *bitetest.Server, sort string) []User {
	t.Helper()
	var out []User
	target := "/users?limit=2&sort=" + sort
	for page := 0; ; page++ {
		var got FeedPage[User]
		r := srv.Do(bitetest.Request{Method: "GET", Target: target})
		if r.Status != 200 || r.JSON(&got) != nil {
			t.Fatalf("sort=%s page %d: %d %s", sort, page, r.Status, r.Text())
		}
		out = append(out, got.Items...)
		c, ok := got.Next.Get()
		if !ok {
			return out
		}
		if page > 5 {
			t.Fatal("the list never ended")
		}
		target = "/users?limit=2&sort=" + sort + "&after=" + string(c)
	}
}

func TestASortedFeedPagesInTheOrderTheClientChoseAndTheUniqueColumnBreaksTies(t *testing.T) {
	needsRuleTags(t)
	t.Parallel()
	db, _ := sortedFixture(t)
	srv := bitetest.Start(t, sortApp(db))
	for sort, want := range map[string]string{
		"name":  "1a 3a 4a 2b 0c", // ana x3 in id order, then bo, then cara
		"-name": "0c 2b 4a 3a 1a", // cara, bo, then ana x3 with the id descending too
		// created_at is the same for every row of one transaction, so these are all ties
		"created_at":  "0c 1a 2b 3a 4a",
		"-created_at": "4a 3a 2b 1a 0c",
	} {
		// the emails are "0".."4" and the first letter of the name: 0c is user 0, named cara
		got := readAllPages(t, srv, sort)
		if len(got) != 5 || emails(got) != want {
			t.Errorf("sort=%s read %q; want %q, each of the five rows once", sort, emails(got), want)
		}
	}
}

func TestASortFromTheDefaultsIsUsedWhenNoneIsSentAndABadOneIsA400NamingQuerySortAndTheValues(t *testing.T) {
	needsRuleTags(t)
	t.Parallel()
	db, _ := sortedFixture(t)
	srv := bitetest.Start(t, sortApp(db))
	var got FeedPage[User]
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/users"}); r.Status != 200 || r.JSON(&got) != nil || emails(got.Items) != "0c 2b" {
		t.Fatalf("no sort: %d %s; want the default -name, cara and bo first", r.Status, r.Text())
	}
	for _, bad := range []string{"email", "password", "name;drop", "-", "NAME", "name,-id"} {
		r := srv.Do(bitetest.Request{Method: "GET", Target: "/users?sort=" + bad})
		if r.Status != 400 || !strings.Contains(r.Text(), "query.sort") || !strings.Contains(r.Text(), "-created_at") {
			t.Errorf("sort=%s: %d %s; want a 400 naming query.sort and the values allowed", bad, r.Status, r.Text())
		}
	}
}

func TestACursorOfOneSortSentWithAnotherIsA400AndNeverAWrongPage(t *testing.T) {
	needsRuleTags(t)
	t.Parallel()
	db, _ := sortedFixture(t)
	srv := bitetest.Start(t, sortApp(db))
	var got FeedPage[User]
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users?sort=name"})
	if r.Status != 200 || r.JSON(&got) != nil {
		t.Fatalf("first page: %d %s", r.Status, r.Text())
	}
	c, ok := got.Next.Get()
	if !ok {
		t.Fatal("no next cursor")
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/users?sort=-name&after=" + string(c)})
	if r.Status != 400 {
		t.Fatalf("a cursor of sort=name with sort=-name: %d %s; want a 400", r.Status, r.Text())
	}
}

func TestASortedPageSortsByTheChosenColumnAndCountsTheTotal(t *testing.T) {
	needsRuleTags(t)
	t.Parallel()
	db, _ := sortedFixture(t)
	srv := bitetest.Start(t, sortApp(db))
	var got OffsetPage[User]
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/paged?sort=-id&limit=2&offset=1"})
	if r.Status != 200 || r.JSON(&got) != nil || emails(got.Items) != "3a 2b" || got.Total != 5 || got.Offset != 1 {
		t.Fatalf("sort=-id offset=1: %d %s; want 3a 2b of 5", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/paged"}); r.Status != 200 || r.JSON(&got) != nil || emails(got.Items) != "1a 3a" {
		t.Fatalf("no sort: %d %s; want the default name with ties by id", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/paged?sort=age"}); r.Status != 400 || !strings.Contains(r.Text(), "query.sort") {
		t.Fatalf("sort=age: %d %s; want a 400 naming query.sort", r.Status, r.Text())
	}
}

func TestFetchWithAnEmptyOrAnUnlistedSortSaysWhatToChange(t *testing.T) {
	t.Parallel()
	db := begin(t)
	_, err := sortedUsers.Fetch(ctx, db, "", bites.Opt[Cursor]{}, 2, "x%")
	mustContain(t, err, "the sort is empty", `default:"name"`)
	_, err = sortedUsers.Fetch(ctx, db, "age", bites.Opt[Cursor]{}, 2, "x%")
	mustContain(t, err, `the sort "age" is not in the allow-list (name, -name, created_at, -created_at)`, "Sort field must be a pg.Sort")
	if se := statusOf(err); se == nil || se.Status != 400 {
		t.Fatalf("status of an unlisted sort = %v; want a 400", se)
	}
	_, err = pagedUsers.Fetch(ctx, db, "age", 0, 2, "x%")
	mustContain(t, err, "not in the allow-list")
}

func TestTheSortsAreEachColumnAscendingThenDescendingInTheOrderGiven(t *testing.T) {
	t.Parallel()
	if got := fmt.Sprint(Sort[UserSort]("").Values()); got != "[name -name created_at -created_at]" {
		t.Fatalf("Values = %s", got)
	}
	if got := fmt.Sprint(Sort[NumberedSort]("").Values()); got != "[name -name id -id]" {
		t.Fatalf("Values = %s", got)
	}
	v := Sort[UserSort]("").Values()
	v[0] = "changed"
	if Sort[UserSort]("").Values()[0] != "name" {
		t.Fatal("Values gave a slice a caller could use to change the next answer")
	}
}

type noColumnSort struct{}

func (noColumnSort) SortBy() SortBy { return SortBy{Unique: "id"} }

type unknownColumnSort struct{}

func (unknownColumnSort) SortBy() SortBy { return SortBy{Unique: "id", Columns: []string{"nickname"}} }

type unknownUniqueSort struct{}

func (unknownUniqueSort) SortBy() SortBy { return SortBy{Unique: "uuid", Columns: []string{"name"}} }

type emptyUniqueSort struct{}

func (emptyUniqueSort) SortBy() SortBy { return SortBy{Columns: []string{"name"}} }

type twiceSort struct{}

func (twiceSort) SortBy() SortBy { return SortBy{Unique: "id", Columns: []string{"name", "name"}} }

type minusSort struct{}

func (minusSort) SortBy() SortBy { return SortBy{Unique: "id", Columns: []string{"-name"}} }

type nullableSort struct{}

func (nullableSort) SortBy() SortBy { return SortBy{Unique: "id", Columns: []string{"age"}} }

func TestSortedDeclarationsThatCannotWorkPanicNamingTheLineTheColumnAndTheFix(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		fn   func()
		want []string
	}{
		{"no column", func() { NewSortedFeed[User, noColumnSort](userCols) }, []string{"sort_test.go:", "no column may be sorted by", "pg.SortBy{Unique:"}},
		{"a column T has no field for", func() { NewSortedFeed[User, unknownColumnSort](userCols) }, []string{`the column "nickname" is not a column of pg.User`}},
		{"a unique column T has no field for", func() { NewSortedPage[User, unknownUniqueSort](userCols) }, []string{`the column "uuid" is not a column of pg.User`}},
		{"an empty unique column", func() { NewSortedFeed[User, emptyUniqueSort](userCols) }, []string{"a column of SortBy is empty", "SortBy.Unique"}},
		{"a column listed twice", func() { NewSortedFeed[User, twiceSort](userCols) }, []string{`the column "name" is listed twice`}},
		{"a column with a minus sign", func() { NewSortedFeed[User, minusSort](userCols) }, []string{"begins with a minus sign"}},
		{"a column that may be NULL", func() { NewSortedFeed[User, nullableSort](userCols) }, []string{`"age" is User.Age, which may be NULL`, `sort age`}},
		{"a scalar T", func() { NewSortedPage[int64, NumberedSort](`SELECT id FROM users`) }, []string{"is one value, not a row"}},
		{"SQL that cannot be wrapped", func() { NewSortedFeed[User, UserSort](`SELECT 'open`) }, []string{"sort_test.go:", "is never closed"}},
	} {
		func() {
			defer func() {
				p := recover()
				if p == nil {
					t.Errorf("%s: no panic", c.name)
					return
				}
				for _, w := range c.want {
					if !strings.Contains(fmt.Sprint(p), w) {
						t.Errorf("%s: the panic %q does not contain %q", c.name, fmt.Sprint(p), w)
					}
				}
			}()
			c.fn()
		}()
	}
}

// A filter a client chooses is the declared SQL's own optional condition, which the guide shows
// and needs nothing of this module: an Opt is NULL when absent, a slice is a list.
var filteredUsers = NewQuery[User](`SELECT id, email, name, age, created_at FROM users
	WHERE email LIKE 'filter-%' AND ($1::text IS NULL OR name = $1) AND ($2::int IS NULL OR age >= $2) AND ($3::text[] IS NULL OR name = ANY($3)) ORDER BY id`)

func TestAnOptionalFilterInTheDeclaredSQLNeedsNothingMoreThanAnOptArgument(t *testing.T) {
	t.Parallel()
	db := begin(t)
	for i, c := range []struct {
		name string
		age  int
	}{{"fa", 20}, {"fb", 30}, {"fc", 40}} {
		if _, err := users.Insert(ctx, db, User{Email: fmt.Sprintf("filter-%d@x", i), Name: c.name, Age: bites.Some(c.age)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name      string
		by        bites.Opt[string]
		minAge    bites.Opt[int]
		anyOf     bites.Opt[[]string]
		wantNames string
	}{
		{"no filter", bites.Opt[string]{}, bites.Opt[int]{}, bites.Opt[[]string]{}, "fa fb fc"},
		{"a name", bites.Some("fb"), bites.Opt[int]{}, bites.Opt[[]string]{}, "fb"},
		{"an age at least", bites.Opt[string]{}, bites.Some(30), bites.Opt[[]string]{}, "fb fc"},
		{"a list", bites.Opt[string]{}, bites.Opt[int]{}, bites.Some([]string{"fa", "fc"}), "fa fc"},
		{"two together", bites.Some("fc"), bites.Some(30), bites.Opt[[]string]{}, "fc"},
	} {
		got, err := filteredUsers.All(ctx, db, c.by, c.minAge, c.anyOf)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var names []string
		for _, u := range got {
			names = append(names, u.Name)
		}
		if strings.Join(names, " ") != c.wantNames {
			t.Errorf("%s: read %v; want %s", c.name, names, c.wantNames)
		}
	}
}

// needsRuleTags skips a test whose Input reads a rule tag while the core still refuses every
// rule tag (the stub of wave 0), probing through the exported API, since a module imports only
// the exported core (ADR 0070).
func needsRuleTags(t *testing.T) {
	t.Helper()
	msg := func() (m string) {
		defer func() {
			if r := recover(); r != nil {
				m = fmt.Sprint(r)
			}
		}()
		a := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

		a.Public().Get("/probe", func(context.Context, struct {
			N int `query:"n" validate:"min=1"`
		}) (string, error) {
			return "", nil
		})
		return ""
	}()
	if strings.Contains(msg, "not read yet") {
		t.Skip("needs wave 1A's rule tags: the core still refuses them")
	}
}
