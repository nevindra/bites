package main

import (
	"testing"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var origins = []string{"http://localhost:3000"}

func TestTheAppBuildsWithNoDatabaseAndMeWithNoSessionIs401(t *testing.T) {
	c := bitetest.New(t, newApp(Config{SessionKey: bitetest.Key(), Origins: origins, Clock: bitetest.NewClock()}))
	c.Get("/me").Expect(401)
}

func TestSignUpLogOutLogInAndTheAdminRoute(t *testing.T) {
	pool := pgtest.Open(t) // a fresh schema; skipped, saying so, without BITES_PG_URL
	c := bitetest.New(t, newApp(Config{Pool: pool, SessionKey: bitetest.Key(), Origins: origins, Clock: bitetest.NewClock()}))

	creds := map[string]any{"email": "ada@example.com", "password": "correct horse battery"}
	created := bitetest.JSON[User](c.Post("/signup", creds).Expect(201).ExpectHeader("Location", "/me"))
	if created.Email != "ada@example.com" || created.IsAdmin {
		t.Fatalf("signed up as %+v", created)
	}

	c.Fresh().Post("/signup", map[string]any{"email": "ADA@Example.com", "password": "another long password"}).Expect(409)

	c.Post("/logout", nil).Expect(204)
	c.Post("/login", map[string]any{"email": "ada@example.com", "password": "wrong password here"}).Expect(401)
	c.Post("/login", creds).Expect(200)

	me := bitetest.JSON[User](c.Get("/me").Expect(200))
	if me.Email != "ada@example.com" {
		t.Fatalf("/me = %+v", me)
	}
	c.Get("/admin/stats").Expect(403)

	c.Post("/logout", nil).Expect(204)
	c.Get("/me").Expect(401)
}
