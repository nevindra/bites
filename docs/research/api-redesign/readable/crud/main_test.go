//go:build ignore

package main

import (
	"strconv"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

const key = "secret"

func TestTheAppRegistersAndRefusesARequestWithoutTheKey(t *testing.T) {
	c := bitetest.New(t, newApp(nil, bites.NewSecret(key)))
	c.Get("/notes").Expect(401)
	c.WithHeader("X-API-Key", "wrong").Get("/notes/1").Expect(401)
}

func TestANoteIsCreatedReadPatchedListedAndDeleted(t *testing.T) {
	db := pgtest.Open(t) // a fresh schema of BITES_PG_URL, dropped at cleanup; skipped without it
	pgtest.Migrate(t, db, migrations)
	c := bitetest.New(t, newApp(db, bites.NewSecret(key))).WithHeader("X-API-Key", key)

	c.Post("/notes", map[string]string{"title": "", "body": ""}).ExpectInvalid("body.title")
	r := c.Post("/notes", map[string]string{"title": "milk", "body": "two"}).Expect(201)
	path := "/notes/" + strconv.FormatInt(bitetest.JSON[Note](r).ID, 10)
	r.ExpectHeader("Location", path)

	if got := bitetest.JSON[Note](c.Get(path).Expect(200)); got.Title != "milk" || got.Body != "two" {
		t.Errorf("read %+v", got)
	}
	if got := bitetest.JSON[Note](c.Patch(path, map[string]string{"body": "three"}).Expect(200)); got.Title != "milk" || got.Body != "three" {
		t.Errorf("patch %+v", got)
	}
	if page := bitetest.JSON[pg.FeedPage[Note]](c.Get("/notes?limit=1").Expect(200)); len(page.Items) == 0 || page.Items[0].Title != "milk" {
		t.Errorf("list %+v", page)
	}
	c.Delete(path).Expect(204)
	c.Get(path).Expect(404)
}
