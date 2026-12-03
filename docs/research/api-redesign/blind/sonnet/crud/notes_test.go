//go:build ignore

package main

import (
	"testing"

	"bites.dev/bites/bitetest"
	"bites.dev/bites/pg/pgtest"
)

const key = "test-key"

// pgtest.New skips the test, saying so, when BITES_PG_URL is not set. Each
// test gets its own schema with the migrations applied.
func start(t *testing.T) *bitetest.Client {
	db := pgtest.New(t, migrations, "migrations")
	c := bitetest.New(t, newApp(db, key))
	c.Header("X-API-Key", key)
	return c
}

func TestARequestWithoutTheKeyIs401(t *testing.T) {
	c := start(t)
	c.Header("X-API-Key", "")
	c.Get("/notes").Problem(401)
}

func TestCreatingANoteAnswers201WithALocation(t *testing.T) {
	c := start(t)
	res := c.Post("/notes", map[string]any{"title": "milk", "body": "2 litres"}).Expect(201)
	note := bitetest.Body[Note](res)
	if res.Header("Location") != "/notes/1" || note.Title != "milk" {
		t.Fatalf("location %q note %+v", res.Header("Location"), note)
	}
}

func TestAnUnknownMemberOrAnEmptyTitleIsA400NamingTheField(t *testing.T) {
	c := start(t)
	c.Post("/notes", map[string]any{"title": ""}).Problem(400).HasLocation("body.title")
	c.Post("/notes", map[string]any{"title": "a", "colour": "red"}).Problem(400).HasLocation("body.colour")
}

func TestAMissingNoteIsA404(t *testing.T) {
	c := start(t)
	c.Get("/notes/99").Problem(404)
	c.Delete("/notes/99").Problem(404)
}

func TestPatchChangesOnlyTheFieldsSent(t *testing.T) {
	c := start(t)
	c.Post("/notes", map[string]any{"title": "milk", "body": "2 litres"}).Expect(201)
	got := bitetest.Body[Note](c.Patch("/notes/1", map[string]any{"title": "oat milk"}).Expect(200))
	if got.Title != "oat milk" || got.Body != "2 litres" {
		t.Fatalf("note = %+v", got)
	}
}

func TestListPagesByCursor(t *testing.T) {
	c := start(t)
	for range 5 {
		c.Post("/notes", map[string]any{"title": "n"}).Expect(201)
	}
	first := bitetest.Body[NotePage](c.Get("/notes?limit=2").Expect(200))
	if len(first.Items) != 2 || !first.Next.Set {
		t.Fatalf("first page = %+v", first)
	}
	last := bitetest.Body[NotePage](c.Get("/notes?limit=2&after=4").Expect(200))
	if len(last.Items) != 1 || last.Next.Set {
		t.Fatalf("last page = %+v", last)
	}
}

func TestALimitOver100IsA400NamingQueryLimit(t *testing.T) {
	c := start(t)
	c.Get("/notes?limit=101").Problem(400).HasLocation("query.limit")
}

func TestDeleteAnswers204ThenTheNoteIsGone(t *testing.T) {
	c := start(t)
	c.Post("/notes", map[string]any{"title": "x"}).Expect(201)
	c.Delete("/notes/1").Expect(204)
	c.Get("/notes/1").Problem(404)
}
