//go:build ignore

package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

func TestTheAppRegistersAndMeWithNoSessionIsA401(t *testing.T) {
	c := bitetest.New(t, newApp(Deps{SessionKey: bitetest.Key(), Origins: []string{"http://localhost:3000"}}))
	c.Get("/me").Expect(401)
}

func TestSigningUpInAndOut(t *testing.T) {
	db := pgtest.Open(t)
	sessions, limits := pgsession.New(db), pgratelimit.New(db)
	pgtest.Migrate(t, db, migrations, sessions.Migrations(), limits.Migrations())
	c := bitetest.New(t, newApp(Deps{DB: db, Sessions: sessions, Limits: limits, SessionKey: bitetest.Key(),
		Origins: []string{"http://localhost:3000"}}))
	email := fmt.Sprintf("t%d@example.com", time.Now().UnixNano())
	creds := map[string]string{"email": email, "password": "a long enough password"}

	c.Post("/signup", creds).Expect(201)
	c.Post("/signup", creds).Expect(409)
	c.Post("/logout", nil).Expect(204)
	c.Post("/login", map[string]string{"email": email, "password": "the wrong password"}).Expect(401)
	c.Post("/login", creds).Expect(200)
	if me := bitetest.JSON[User](c.Get("/me").Expect(200)); me.Email != email {
		t.Fatalf("me: %+v", me)
	}
	c.Get("/admin/stats").Expect(403)
	c.Post("/logout", nil).Expect(204)
	c.Get("/me").Expect(401)
}
