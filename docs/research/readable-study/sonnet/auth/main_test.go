package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var testConfig = Config{Key: bitetest.Key(), Origins: []string{"http://localhost:3000"}}

func TestMeWithoutASessionIs401AndNeedsNoDatabase(t *testing.T) {
	// A pool that is never managed opens no connection.
	db := pg.Open(bites.NewSecret("postgres://nobody@127.0.0.1:1/none"), pg.Options{})
	app := bites.New()
	build(app, db, testConfig)
	c := bitetest.New(t, app)

	c.Get("/me").Expect(401).ExpectHeader("X-Content-Type-Options", "nosniff")
	c.Get("/admin/stats").Expect(401)
	c.Post("/logout", nil).Expect(401)
	if doc := c.Get("/openapi.json").Expect(200).Text(); !strings.Contains(doc, "__Host-session") {
		t.Fatalf("the API document does not say how a caller signs in: %s", doc)
	}
}

func TestSignUpSignInAndAdmin(t *testing.T) {
	db := pgtest.Open(t)
	c := bitetest.New(t, newApp(db, testConfig))
	creds := func(email, pw string) map[string]string { return map[string]string{"email": email, "password": pw} }

	signup := c.Post("/signup", creds("  Ada@Example.COM ", "correct horse battery")).Expect(201)
	signup.ExpectHeader("Location", "/me")
	if u := bitetest.JSON[User](signup); u.Email != "ada@example.com" || u.ID == 0 || u.IsAdmin {
		t.Fatalf("signed up user = %+v", u)
	}
	if got := bitetest.JSON[User](c.Get("/me").Expect(200)); got.Email != "ada@example.com" {
		t.Fatalf("me = %+v", got)
	}
	if body := c.Get("/me").Text(); !strings.Contains(body, `"id":`) || !strings.Contains(body, `"email":"ada@example.com"`) || !strings.Contains(body, `"is_admin":false`) {
		t.Fatalf("the wire names of a user are not id, email and is_admin: %s", body)
	}
	if body := signup.Text(); strings.Contains(body, "password") || strings.Contains(body, "argon2") {
		t.Fatalf("the answer carries a password or its hash: %s", body)
	}

	c.Post("/signup", creds("ADA@example.com", "another long password")).Expect(409)
	c.Post("/signup", creds("not-an-address", "correct horse battery")).ExpectInvalid("body.email")
	c.Post("/signup", creds("b@example.com", "short")).ExpectInvalid("body.password")

	c.Post("/logout", nil).Expect(204)
	c.Fresh().Post("/login", creds("ada@example.com", "wrong password here")).Expect(401)

	login := c.Post("/login", creds("ada@example.com", "correct horse battery")).Expect(200)
	if u := bitetest.JSON[User](login); u.Email != "ada@example.com" {
		t.Fatalf("login = %+v", u)
	}
	if got := bitetest.JSON[User](c.Get("/me").Expect(200)); got.Email != "ada@example.com" {
		t.Fatalf("me = %+v", got)
	}
	c.Get("/admin/stats").Expect(403)

	// An operator sets the flag in the database.
	if _, err := db.Exec(context.Background(), `UPDATE users SET is_admin = true WHERE email = 'ada@example.com'`); err != nil {
		t.Fatal(err)
	}
	if body := c.Get("/admin/stats").Expect(200).Text(); body != `{"users":1}` {
		t.Fatalf("stats = %s", body)
	}
	if _, err := db.Exec(context.Background(), `UPDATE users SET is_admin = false WHERE email = 'ada@example.com'`); err != nil {
		t.Fatal(err)
	}

	// A request a browser sends from another origin is refused; from an allowed one it is not.
	cookie, ok := c.Cookie("__Host-session")
	if !ok {
		t.Fatal("no session cookie")
	}
	c.WithHeader("Sec-Fetch-Site", "cross-site").WithHeader("Origin", "https://evil.example").Post("/logout", nil).Expect(403)
	c.Get("/me").Expect(200)

	c.WithHeader("Sec-Fetch-Site", "cross-site").WithHeader("Origin", "http://localhost:3000").Post("/logout", nil).Expect(204)
	c.Get("/me").Expect(401)

	// A copy of the cookie opens nothing after the logout.
	old := c.Fresh().WithHeader("Cookie", "__Host-session="+cookie.Value)
	old.Get("/me").Expect(401)
}

func TestSixthLoginAttemptInAMinuteIs429(t *testing.T) {
	c := bitetest.New(t, newApp(pgtest.Open(t), testConfig))
	body := map[string]string{"email": "nobody@example.com", "password": "whatever it is"}
	for i := 0; i < 5; i++ {
		c.Post("/login", body).Expect(401)
	}
	c.Post("/login", body).Expect(429)
}
