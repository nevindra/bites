package main

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgmigrate"
)

const key = "secret"

func send(srv *bitetest.Server, method, target string, body any) bitetest.Response {
	return srv.Do(bitetest.Request{Method: method, Target: target, JSON: body,
		Header: map[string][]string{"X-API-Key": {key}}})
}

func TestTheAppRegistersAndRefusesARequestWithoutAKey(t *testing.T) {
	srv := bitetest.Start(t, newApp(nil, key))
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/notes"}); r.Status != 401 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/notes/1", Header: map[string][]string{"X-API-Key": {"wrong"}}})
	if r.Status != 401 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

// freshSchema opens a pool whose search_path is a schema made afresh for this test, so the
// migrations run from nothing and the database's own tables are left alone.
func freshSchema(t *testing.T, ctx context.Context, dbURL string) *pgxpool.Pool {
	t.Helper()
	admin, err := pg.Open(ctx, dbURL, pg.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS crud_test CASCADE; CREATE SCHEMA crud_test"); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", "crud_test")
	u.RawQuery = q.Encode()
	pool, err := pg.Open(ctx, u.String(), pg.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestANoteIsCreatedReadPatchedListedAndDeleted(t *testing.T) {
	url := os.Getenv("BITES_PG_URL")
	if url == "" {
		t.Skip("BITES_PG_URL is not set: set it to a Postgres URL to run the CRUD flow")
	}
	ctx := context.Background()
	pool := freshSchema(t, ctx, url)
	if err := pgmigrate.Run(ctx, pool, migrations()); err != nil {
		t.Fatal(err)
	}
	pgtest.Check(t, pool)
	srv := bitetest.Start(t, newApp(pgtest.Begin(t, pool), key))

	r := send(srv, "POST", "/notes", CreateNote{}.Body)
	if r.Status != 400 {
		t.Fatalf("an empty title: %d %s", r.Status, r.Text())
	}
	r = send(srv, "POST", "/notes", map[string]string{"title": "milk", "body": "two"})
	if r.Status != 201 {
		t.Fatalf("create: %d %s", r.Status, r.Text())
	}
	path := "/notes/" + strconv.FormatInt(bitetest.JSON[Note](t, r).ID, 10)
	if got := r.Get("Location"); got != path {
		t.Errorf("Location %q, want %q", got, path)
	}
	if got := bitetest.JSON[Note](t, send(srv, "GET", path, nil)); got.Title != "milk" || got.Body != "two" {
		t.Errorf("read %+v", got)
	}
	r = send(srv, "PATCH", path, map[string]string{"body": "three"})
	if got := bitetest.JSON[Note](t, r); got.Title != "milk" || got.Body != "three" {
		t.Errorf("patch: %d %s", r.Status, r.Text())
	}
	page := bitetest.JSON[pg.Items[Note]](t, send(srv, "GET", "/notes?limit=1", nil))
	if len(page.Items) == 0 || page.Items[0].Title != "milk" {
		t.Errorf("list: %+v", page)
	}
	if r := send(srv, "DELETE", path, nil); r.Status != 204 {
		t.Errorf("delete: %d %s", r.Status, r.Text())
	}
	if r := send(srv, "GET", path, nil); r.Status != 404 {
		t.Errorf("a deleted note: %d %s", r.Status, r.Text())
	}
}
