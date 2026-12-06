package main

import (
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

const testKey = "test-api-key"

func TestTheAppRegistersWithNoDatabaseAndAMissingOrWrongKeyIs401(t *testing.T) {
	c := bitetest.New(t, newApp(Config{APIKey: bites.NewSecret(testKey)}))
	c.Get("/notes").Expect(401)
	c.WithHeader("X-API-Key", "not-the-key").Get("/notes").Expect(401)
}

func TestANoteIsCreatedReadPatchedListedAndDeleted(t *testing.T) {
	pool := pgtest.Open(t) // a fresh schema; skipped, saying so, without BITES_PG_URL
	c := bitetest.New(t, newApp(Config{Pool: pool, APIKey: bites.NewSecret(testKey)})).WithHeader("X-API-Key", testKey)
	pgtest.Check(t, pool) // every statement fits, and the feed has its index

	c.Post("/notes", map[string]any{"title": "", "body": "x"}).ExpectInvalid("body.title")

	res := c.Post("/notes", map[string]any{"title": "first", "body": "one"}).Expect(201)
	first := bitetest.JSON[Note](res)
	loc := res.Get("Location")
	if read := bitetest.JSON[Note](c.Get(loc).Expect(200)); read != first {
		t.Fatalf("GET %s = %+v, want %+v", loc, read, first)
	}

	patched := bitetest.JSON[Note](c.Patch(loc, map[string]any{"body": "changed"}).Expect(200))
	if patched.Title != "first" || patched.Body != "changed" {
		t.Fatalf("after a body-only patch: %+v", patched)
	}

	second := bitetest.JSON[Note](c.Post("/notes", map[string]any{"title": "second", "body": ""}).Expect(201))
	page := bitetest.JSON[pg.FeedPage[Note]](c.Get("/notes?limit=1").Expect(200))
	if len(page.Items) != 1 || page.Items[0].ID != second.ID {
		t.Fatalf("first page = %+v, want the newest note %d", page.Items, second.ID)
	}
	if _, ok := page.Next.Get(); !ok {
		t.Fatal("the first of two pages has no next cursor")
	}

	c.Delete(loc).Expect(204)
	c.Get(loc).Expect(404)
}
