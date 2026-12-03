//go:build ignore

package main

import (
	"testing"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/bitetest"
	"bites.dev/bites/config"
	"bites.dev/bites/pg"
	"bites.dev/bites/pg/pgtest"
)

var testKey = config.TestKey() // 32 random bytes, never all zeros

func start(t *testing.T, opts ...bites.Option) (*bitetest.Client, *pg.DB) {
	db := pgtest.New(t, migrations, "migrations")
	return bitetest.New(t, newApp(db, testKey, opts...)), db
}

func creds(email, pw string) map[string]string {
	return map[string]string{"email": email, "password": pw}
}

func TestSignUpStartsASession(t *testing.T) {
	c, _ := start(t)
	c.Post("/signup", creds("Ada@Example.com", "correct horse")).Expect(201)
	got := bitetest.Body[Me](c.Get("/me").Expect(200)) // the client keeps the cookie
	if got.Email != "ada@example.com" || got.IsAdmin {
		t.Fatalf("me = %+v", got)
	}
}

func TestADuplicateEmailIs409IgnoringCase(t *testing.T) {
	c, _ := start(t)
	c.Post("/signup", creds("ada@example.com", "correct horse")).Expect(201)
	c.Post("/signup", creds("ADA@example.com", "another one!")).Problem(409)
}

func TestAShortPasswordIsA400NamingBodyPassword(t *testing.T) {
	c, _ := start(t)
	c.Post("/signup", creds("ada@example.com", "short")).Problem(400).HasLocation("body.password")
}

func TestLoginWithAWrongPasswordIs401AndAnUnknownEmailLooksTheSame(t *testing.T) {
	c, _ := start(t)
	c.Post("/signup", creds("ada@example.com", "correct horse")).Expect(201)
	a := c.Post("/login", creds("ada@example.com", "wrong password")).Problem(401)
	b := c.Post("/login", creds("nobody@example.com", "wrong password")).Problem(401)
	if a.Detail != b.Detail {
		t.Fatalf("details differ: %q and %q", a.Detail, b.Detail)
	}
}

func TestLogoutEndsTheSession(t *testing.T) {
	c, _ := start(t)
	c.Post("/signup", creds("ada@example.com", "correct horse")).Expect(201)
	c.Post("/logout", nil).Expect(204)
	c.Get("/me").Problem(401)
}

func TestMeWithoutASessionIs401(t *testing.T) {
	c, _ := start(t)
	c.Get("/me").Problem(401)
}

func TestTheSixthLoginAttemptInAMinuteIs429ThenTheWindowPasses(t *testing.T) {
	clk := bitetest.NewClock(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC))
	c, _ := start(t, bites.WithClock(clk))
	c.Post("/signup", creds("ada@example.com", "correct horse")).Expect(201)
	for range 5 {
		c.Post("/login", creds("ada@example.com", "wrong password")).Expect(401)
	}
	res := c.Post("/login", creds("ada@example.com", "wrong password"))
	res.Problem(429)
	if res.Header("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	clk.Advance(time.Minute)
	c.Post("/login", creds("ada@example.com", "correct horse")).Expect(200)
}

func TestACrossSiteRequestWithTheCookieIs403(t *testing.T) {
	c, _ := start(t)
	c.Post("/signup", creds("ada@example.com", "correct horse")).Expect(201)
	c.Post("/logout", nil, bitetest.Header("Sec-Fetch-Site", "cross-site")).Problem(403)
	c.Get("/me").Expect(200) // still signed in: the forged logout did nothing
}

func TestTheAdminListNeedsAnAdmin(t *testing.T) {
	c, db := start(t)
	c.Get("/admin/users").Problem(401)
	c.Post("/signup", creds("ada@example.com", "correct horse")).Expect(201)
	c.Get("/admin/users").Problem(403)
	if _, err := db.Exec(t.Context(), `UPDATE users SET is_admin = true`); err != nil {
		t.Fatal(err)
	}
	if got := bitetest.Body[[]Me](c.Get("/admin/users").Expect(200)); len(got) != 1 {
		t.Fatalf("users = %+v", got)
	}
}
