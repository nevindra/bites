package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgmigrate"
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

// start serves the app on the database url names. pg.Open does not connect, so with no database
// the app still registers and answers what needs none.
func start(t *testing.T, url string) *bitetest.Server {
	t.Helper()
	ctx := context.Background()
	pool, err := pg.Open(ctx, url, pg.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sessions := pgsession.New(pgsession.Options{Pool: pool})
	limits := pgratelimit.New(pgratelimit.Options{Pool: pool, Name: "login-email"})
	if url != "postgres://localhost/registration-only" {
		if err := pgmigrate.Run(ctx, pool, migrations(), sessions.Migrations(), limits.Migrations()); err != nil {
			t.Fatal(err)
		}
	}
	return bitetest.Start(t, newApp(Deps{
		DB: pool, SessionKey: bytes.Repeat([]byte{1}, 32), Sessions: sessions, EmailLimits: limits,
		Origins: []string{"http://localhost:3000"},
	}))
}

func TestTheAppRegistersAndMeWithNoSessionIsA401(t *testing.T) {
	t.Parallel()
	srv := start(t, "postgres://localhost/registration-only")
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me"}); r.Status != 401 {
		t.Fatalf("me with no session: %d %s", r.Status, r.Text())
	}
}

func TestSigningUpInAndOut(t *testing.T) {
	t.Parallel()
	url := os.Getenv("BITES_PG_URL")
	if url == "" {
		t.Skip("BITES_PG_URL is not set: set it to a Postgres URL to run the sign-up, login and logout flow")
	}
	b := start(t, url).Client()
	b.Header = map[string][]string{"Sec-Fetch-Site": {"same-origin"}} // what a page's own fetch sends
	email := fmt.Sprintf("t%d@example.com", time.Now().UnixNano())
	creds := map[string]string{"email": email, "password": "a long enough password"}
	do := func(method, target string, body any) bitetest.Response {
		return b.Do(bitetest.Request{Method: method, Target: target, JSON: body})
	}

	if r := do("POST", "/signup", creds); r.Status != 201 {
		t.Fatalf("signup: %d %s", r.Status, r.Text())
	}
	if r := do("POST", "/signup", creds); r.Status != 409 {
		t.Fatalf("signup again: %d %s", r.Status, r.Text())
	}
	do("POST", "/logout", nil)
	if r := do("POST", "/login", map[string]string{"email": email, "password": "the wrong password"}); r.Status != 401 {
		t.Fatalf("login with a wrong password: %d %s", r.Status, r.Text())
	}
	if r := do("POST", "/login", creds); r.Status != 200 {
		t.Fatalf("login: %d %s", r.Status, r.Text())
	}
	if r := do("GET", "/me", nil); r.Status != 200 || bitetest.JSON[User](t, r).Email != email {
		t.Fatalf("me: %d %s", r.Status, r.Text())
	}
	if r := do("GET", "/admin/stats", nil); r.Status != 403 {
		t.Fatalf("stats for a user who is not an admin: %d %s", r.Status, r.Text())
	}
	if r := do("POST", "/logout", nil); r.Status != 204 {
		t.Fatalf("logout: %d %s", r.Status, r.Text())
	}
	if r := do("GET", "/me", nil); r.Status != 401 {
		t.Fatalf("me after logout: %d %s", r.Status, r.Text())
	}
}
