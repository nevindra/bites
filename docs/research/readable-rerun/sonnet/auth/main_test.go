package main

import (
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var origins = []string{"http://localhost:3000"}

func TestMeWithNoSessionIsA401WithNoDatabase(t *testing.T) {
	db := pg.Open(bites.NewSecret("postgres://nobody@127.0.0.1:1/none"), pg.Options{})
	app := newApp(db, newStores(db), bitetest.Key(), origins)
	c := bitetest.New(t, app)
	c.Get("/me").Expect(401)
}

func TestSignUpSignInAndOutFlow(t *testing.T) {
	db := pgtest.Open(t)
	st := newStores(db)
	pgtest.Migrate(t, db, st.sets()...)
	c := bitetest.New(t, newApp(db, st, bitetest.Key(), origins))

	creds := func(email, password string) map[string]any {
		return map[string]any{"email": email, "password": password}
	}
	signed := c.Post("/signup", creds(" Ada@Example.com ", "correct horse battery")).Expect(201)
	signed.ExpectHeader("location", "/me")
	if u := bitetest.JSON[User](signed); u.Email != "ada@example.com" || u.IsAdmin {
		t.Fatalf("signed up as %+v", u)
	}
	c.Post("/signup", creds("ADA@example.com", "correct horse battery")).Expect(409)
	c.Post("/signup", creds("bob@example.com", "short")).Expect(400).ExpectInvalid("body.password")
	c.Post("/logout", nil).Expect(204)
	c.Post("/login", creds("ada@example.com", "not the password")).Expect(401)
	c.Post("/login", creds("nobody@example.com", "not the password")).Expect(401)
	c.Post("/login", creds("ada@example.com", "correct horse battery")).Expect(200)
	if u := bitetest.JSON[User](c.Get("/me").Expect(200)); u.Email != "ada@example.com" {
		t.Fatalf("me = %+v", u)
	}
	c.Get("/admin/stats").Expect(403)
	old, _ := c.Cookie("__Host-session")
	c.Post("/logout", nil).Expect(204)
	c.Get("/me").Expect(401)

	// a copy of the cookie opens nothing after the logout
	c.Fresh().Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{
		"Cookie": {"__Host-session=" + old.Value}}}).Expect(401)
}

func TestAnAdminReadsTheCountAndAnOutsiderIsRefused(t *testing.T) {
	db := pgtest.Open(t)
	st := newStores(db)
	pgtest.Migrate(t, db, st.sets()...)
	c := bitetest.New(t, newApp(db, st, bitetest.Key(), origins))
	c.Get("/admin/stats").Expect(401)
	c.Post("/signup", map[string]any{"email": "root@example.com", "password": "correct horse battery"}).Expect(201)
	if _, err := db.Exec(t.Context(), `UPDATE users SET is_admin = true`); err != nil {
		t.Fatal(err)
	}
	got := bitetest.JSON[Stats](c.Get("/admin/stats").Expect(200))
	if got.Users != 1 {
		t.Fatalf("stats = %+v", got)
	}
}

func TestTheSixthLoginInAMinuteIsA429(t *testing.T) {
	db := pgtest.Open(t)
	st := newStores(db)
	pgtest.Migrate(t, db, st.sets()...)
	c := bitetest.New(t, newApp(db, st, bitetest.Key(), origins))
	for range 5 {
		c.Post("/login", map[string]any{"email": "x@example.com", "password": "wrong password!"}).Expect(401)
	}
	c.Post("/login", map[string]any{"email": "x@example.com", "password": "wrong password!"}).Expect(429)
}

func TestACrossSiteWriteIsRefusedAndHeadersAreSent(t *testing.T) {
	db := pg.Open(bites.NewSecret("postgres://nobody@127.0.0.1:1/none"), pg.Options{})
	c := bitetest.New(t, newApp(db, newStores(db), bitetest.Key(), origins))
	body := map[string]any{"email": "a@example.com", "password": "correct horse battery"}
	c.Do(bitetest.Request{Method: "POST", Target: "/logout", JSON: body, Header: map[string][]string{
		"Cookie": {"x=1"}, "Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}}).Expect(403)
	c.Get("/openapi.json").Expect(200).ExpectHeader("x-content-type-options", "nosniff")
}
