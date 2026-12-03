//go:build ignore

package main

import (
	"fmt"
	"testing"

	"bites.dev/bites/bitetest"
	"bites.dev/pg"
	"bites.dev/pg/pgtest"
)

const key = "test-key"

// Check runs every Registration check without a database: an Input field the
// framework cannot decode, a rule that does not fit its field, a route with
// no policy, all fail here.
func TestTheAppStarts(t *testing.T) {
	db, err := pg.Open("postgres://unused", pg.Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	if err := newApp(db, key).Check(); err != nil {
		t.Fatal(err)
	}
}

func TestNotes(t *testing.T) {
	db := pgtest.New(t, pg.Options{Migrations: migrations}) // a fresh schema, skipped without TEST_DATABASE_URL
	c := bitetest.New(t, newApp(db, key)).WithHeader("X-API-Key", key)

	var created Note

	t.Run("a note is created with a Location", func(t *testing.T) {
		res := c.Post("/notes", map[string]any{"title": "first", "body": "hello"}).Expect(t, 201)
		res.JSON(t, &created)
		if want := fmt.Sprintf("/notes/%d", created.ID); res.Header.Get("Location") != want {
			t.Errorf("Location is %q, want %q", res.Header.Get("Location"), want)
		}
	})

	t.Run("a note is read back", func(t *testing.T) {
		var got Note
		c.Get(fmt.Sprintf("/notes/%d", created.ID)).Expect(t, 200).JSON(t, &got)
		if got.Title != "first" {
			t.Errorf("title is %q", got.Title)
		}
	})

	t.Run("a patch with only a body keeps the title", func(t *testing.T) {
		var got Note
		c.Patch(fmt.Sprintf("/notes/%d", created.ID), map[string]any{"body": "changed"}).Expect(t, 200).JSON(t, &got)
		if got.Title != "first" || got.Body != "changed" {
			t.Errorf("note is %+v", got)
		}
	})

	t.Run("an empty title in a patch is a 400 naming body.title", func(t *testing.T) {
		c.Patch(fmt.Sprintf("/notes/%d", created.ID), map[string]any{"title": ""}).
			Expect(t, 400).Problem(t).WantField(t, "body.title")
	})

	t.Run("an unknown member is a 400 naming it", func(t *testing.T) {
		c.Post("/notes", map[string]any{"title": "x", "colour": "red"}).
			Expect(t, 400).Problem(t).WantField(t, "body.colour")
	})

	t.Run("the list pages with a cursor", func(t *testing.T) {
		for i := range 3 {
			c.Post("/notes", map[string]any{"title": fmt.Sprint("n", i)}).Expect(t, 201)
		}
		var first NotePage
		c.Get("/notes?limit=2").Expect(t, 200).JSON(t, &first)
		next, ok := first.NextCursor.Get()
		if len(first.Items) != 2 || !ok {
			t.Fatalf("first page is %+v", first)
		}
		var second NotePage
		c.Get(fmt.Sprintf("/notes?limit=2&cursor=%d", next)).Expect(t, 200).JSON(t, &second)
		if len(second.Items) != 2 || second.Items[0].ID >= next {
			t.Errorf("second page is %+v", second)
		}
	})

	t.Run("a limit over 100 is a 400 naming query.limit", func(t *testing.T) {
		c.Get("/notes?limit=101").Expect(t, 400).Problem(t).WantField(t, "query.limit")
	})

	t.Run("a deleted note is gone", func(t *testing.T) {
		c.Delete(fmt.Sprintf("/notes/%d", created.ID)).Expect(t, 204)
		c.Get(fmt.Sprintf("/notes/%d", created.ID)).Expect(t, 404)
		c.Delete(fmt.Sprintf("/notes/%d", created.ID)).Expect(t, 404)
	})

	t.Run("a request without the key is a 401", func(t *testing.T) {
		c.WithHeader("X-API-Key", "").Get("/notes").Expect(t, 401)
		c.WithHeader("X-API-Key", "wrong").Get("/notes").Expect(t, 401)
	})
}
