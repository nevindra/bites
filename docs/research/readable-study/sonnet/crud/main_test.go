package main

import (
	"net/url"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

const testKey = "test-key-123"

func TestRoutesNeedTheKeyAndNoDatabase(t *testing.T) {
	// A pool that is never managed opens no connection: the app registers with no database.
	pool := pg.Open(bites.NewSecret("postgres://nobody@127.0.0.1:1/none"), pg.Options{})
	app := bites.New()
	routes(app, pool, bites.NewSecret(testKey))
	c := bitetest.New(t, app)

	c.Get("/notes").Expect(401)
	c.Get("/notes/1").Expect(401)
	c.Post("/notes", map[string]any{"title": "x", "body": ""}).Expect(401)
	c.Delete("/notes/1").Expect(401)
	c.WithHeader("X-API-Key", "wrong").Get("/notes").Expect(401)
}

func TestNotesOnPostgres(t *testing.T) {
	// The whole service: the pool migrates and checks its declarations as it starts.
	c := bitetest.New(t, newApp(pgtest.Open(t), bites.NewSecret(testKey))).WithHeader("X-API-Key", testKey)

	c.Post("/notes", map[string]any{"title": "", "body": "b"}).ExpectInvalid("body.title")

	created := c.Post("/notes", map[string]any{"title": "first", "body": "one"}).Expect(201)
	first := bitetest.JSON[Note](created)
	loc := created.Get("Location")
	if loc == "" || first.ID == 0 || first.Title != "first" || first.CreatedAt.IsZero() {
		t.Fatalf("created = %+v, location %q", first, loc)
	}
	for _, key := range []string{`"id":`, `"title":`, `"body":`, `"created_at":`} {
		if !strings.Contains(created.Text(), key) {
			t.Fatalf("the answer has no %s: %s", key, created.Text())
		}
	}
	read := bitetest.JSON[Note](c.Get(loc).Expect(200))
	if read.ID != first.ID || read.Body != "one" {
		t.Fatalf("read = %+v", read)
	}

	second := bitetest.JSON[Note](c.Post("/notes", map[string]any{"title": "second", "body": ""}).Expect(201))

	// A body-only patch keeps the title; a title-only patch keeps the body.
	patched := bitetest.JSON[Note](c.Patch(loc, map[string]any{"body": "changed"}).Expect(200))
	if patched.Title != "first" || patched.Body != "changed" {
		t.Fatalf("patched = %+v", patched)
	}
	patched = bitetest.JSON[Note](c.Patch(loc, map[string]any{"title": "renamed"}).Expect(200))
	if patched.Title != "renamed" || patched.Body != "changed" {
		t.Fatalf("patched = %+v", patched)
	}
	c.Patch(loc, map[string]any{"title": ""}).ExpectInvalid("body.title")
	c.Patch("/notes/999999", map[string]any{"body": "x"}).Expect(404)

	// Newest first, a page at a time.
	page := bitetest.JSON[NoteList](c.Get("/notes?limit=1").Expect(200))
	if len(page.Items) != 1 || page.Items[0].ID != second.ID {
		t.Fatalf("first page = %+v", page)
	}
	next, ok := page.Next.Get()
	if !ok {
		t.Fatal("first page has no next")
	}
	page = bitetest.JSON[NoteList](c.Get("/notes?limit=1&after=" + url.QueryEscape(string(next))).Expect(200))
	if len(page.Items) != 1 || page.Items[0].ID != first.ID {
		t.Fatalf("second page = %+v", page)
	}
	if _, ok := page.Next.Get(); ok {
		t.Fatal("the last page has a next")
	}
	for _, key := range []string{`"items":`, `"next":`} {
		if !strings.Contains(c.Get("/notes?limit=1").Text(), key) {
			t.Fatalf("a page has no %s", key)
		}
	}
	c.Get("/notes?limit=0").ExpectInvalid("query.limit")
	c.Get("/notes?limit=101").ExpectInvalid("query.limit")
	// An altered cursor is a 400 naming query.after, whether or not it is still base64url.
	sealed := string(next)
	c.Get("/notes?limit=1&after=" + url.QueryEscape(sealed+"!")).ExpectInvalid("query.after")
	c.Get("/notes?limit=1&after=" + url.QueryEscape(alter(sealed, len(sealed)-6))).ExpectInvalid("query.after")
	c.Get("/notes?limit=1&after=" + url.QueryEscape(alter(sealed, 5))).ExpectInvalid("query.after")

	// Deleted, then not found.
	c.Delete(loc).Expect(204)
	c.Get(loc).Expect(404)
	c.Delete(loc).Expect(404)
}

// alter changes the character at i to another one of the base64url alphabet.
func alter(s string, i int) string {
	c := byte('A')
	if s[i] == c {
		c = 'B'
	}
	return s[:i] + string(c) + s[i+1:]
}
