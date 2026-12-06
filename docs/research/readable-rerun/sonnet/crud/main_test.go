package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

const testKey = "test-key"

func TestTheAppRegistersWithNoDatabaseAndWantsTheKey(t *testing.T) {
	app := newApp(nil, bites.NewSecret(testKey))
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	c := bitetest.New(t, app)
	c.Get("/notes").Expect(401)
	c.WithHeader("X-API-Key", "wrong").Get("/notes").Expect(401)
}

func TestNotesAreCreatedReadPatchedListedAndDeleted(t *testing.T) {
	db := pgtest.Open(t)
	pgtest.Migrate(t, db, migrate.FS("app", migrations, "migrations"))
	c := bitetest.New(t, newApp(db, bites.NewSecret(testKey))).WithHeader("X-API-Key", testKey)

	c.Post("/notes", map[string]any{"title": "", "body": "x"}).Expect(400).ExpectInvalid("body.title")

	created := c.Post("/notes", map[string]any{"title": "first", "body": "one"}).Expect(201)
	loc := created.Get("location")
	n := bitetest.JSON[Note](created)
	if n.Title != "first" || n.Body != "one" || n.CreatedAt.IsZero() {
		t.Fatalf("created note = %+v", n)
	}
	if got := bitetest.JSON[Note](c.Get(loc).Expect(200)); got.ID != n.ID {
		t.Fatalf("Location %s read back %+v, want id %d", loc, got, n.ID)
	}

	patched := bitetest.JSON[Note](c.Patch(loc, map[string]any{"body": "changed"}).Expect(200))
	if patched.Title != "first" || patched.Body != "changed" {
		t.Fatalf("patched = %+v", patched)
	}
	c.Patch(loc, map[string]any{"title": ""}).Expect(400).ExpectInvalid("body.title")

	c.Post("/notes", map[string]any{"title": "second", "body": ""}).Expect(201)
	page := bitetest.JSON[struct {
		Items []Note `json:"items"`
		Next  string `json:"next"`
	}](c.Get("/notes?limit=1").Expect(200))
	if len(page.Items) != 1 || page.Items[0].Title != "second" || page.Next == "" {
		t.Fatalf("first page = %+v", page)
	}
	last := bitetest.JSON[struct {
		Items []Note `json:"items"`
		Next  string `json:"next"`
	}](c.Get("/notes?limit=1&after=" + page.Next).Expect(200))
	if len(last.Items) != 1 || last.Items[0].Title != "first" || last.Next != "" {
		t.Fatalf("last page = %+v", last)
	}
	c.Get("/notes?limit=0").Expect(400).ExpectInvalid("query.limit")
	c.Get("/notes?limit=101").Expect(400).ExpectInvalid("query.limit")
	c.Get("/notes?limit=1&after=" + strings.Repeat("A", 10)).Expect(400).ExpectInvalid("query.after")

	c.Delete(loc).Expect(204)
	c.Get(loc).Expect(404)
	c.Patch(loc, map[string]any{"body": "x"}).Expect(404)
}

func TestEveryDeclarationFitsTheDatabase(t *testing.T) {
	db := pgtest.Open(t)
	pgtest.Migrate(t, db, migrate.FS("app", migrations, "migrations"))
	_ = bitetest.New(t, newApp(db, bites.NewSecret(testKey)))
	pgtest.Check(t, db)
}
