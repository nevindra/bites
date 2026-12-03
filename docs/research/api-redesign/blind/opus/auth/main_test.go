//go:build ignore

package main

import (
	"bytes"
	"context"
	"testing"

	"bites.dev/bites/bitetest"
	"bites.dev/pg"
	"bites.dev/pg/pgtest"
)

var testKey = bytes.Repeat([]byte{7}, 32)

func TestTheAppStarts(t *testing.T) {
	db, err := pg.Open("postgres://unused", pg.Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	if err := newApp(db, testKey).Check(); err != nil {
		t.Fatal(err)
	}
}

func TestAccounts(t *testing.T) {
	db := pgtest.New(t, pg.Options{Migrations: migrations})
	ann := bitetest.New(t, newApp(db, testKey)) // keeps cookies and sends Sec-Fetch-Site: same-origin
	bob := ann.NewClient()

	creds := map[string]any{"email": "Ann@example.com", "password": "correct horse battery"}

	t.Run("a sign up is a 201 that also signs in", func(t *testing.T) {
		var u User
		ann.Post("/signup", creds).Expect(t, 201).JSON(t, &u)
		if u.Email != "ann@example.com" {
			t.Errorf("email is %q, want it lower-cased", u.Email)
		}
		ann.Get("/me").Expect(t, 200)
	})

	t.Run("a second sign up with the same email is a 409", func(t *testing.T) {
		bob.Post("/signup", map[string]any{"email": "ann@EXAMPLE.com", "password": "another long password"}).Expect(t, 409)
	})

	t.Run("a short password is a 400 naming body.password", func(t *testing.T) {
		bob.Post("/signup", map[string]any{"email": "bob@example.com", "password": "short"}).
			Expect(t, 400).Problem(t).WantField(t, "body.password")
	})

	t.Run("after log out /me is a 401", func(t *testing.T) {
		ann.Post("/logout", nil).Expect(t, 204)
		ann.Get("/me").Expect(t, 401)
	})

	t.Run("a wrong password is a 401 and the right one signs in", func(t *testing.T) {
		ann.Post("/login", map[string]any{"email": "ann@example.com", "password": "wrong password here"}).Expect(t, 401)
		ann.Post("/login", creds).Expect(t, 200)
		ann.Get("/me").Expect(t, 200)
	})

	t.Run("a cross-site post is a 403", func(t *testing.T) {
		ann.WithHeader("Sec-Fetch-Site", "cross-site").Post("/logout", nil).Expect(t, 403)
		ann.Get("/me").Expect(t, 200)
	})

	t.Run("the admin area is a 403 for a user who is not an admin", func(t *testing.T) {
		ann.Get("/admin/users").Expect(t, 403)
		bob.Get("/admin/users").Expect(t, 401)
	})

	t.Run("the admin area answers an admin", func(t *testing.T) {
		if _, err := db.Exec(context.Background(), `UPDATE users SET is_admin = true WHERE email = 'ann@example.com'`); err != nil {
			t.Fatal(err)
		}
		var users []User
		ann.Get("/admin/users").Expect(t, 200).JSON(t, &users)
		if len(users) != 1 {
			t.Errorf("users are %+v", users)
		}
	})

	t.Run("the sixth login for one email in 15 minutes is a 429", func(t *testing.T) {
		wrong := map[string]any{"email": "carol@example.com", "password": "not the password"}
		for range 5 {
			bob.Post("/login", wrong).Expect(t, 401)
		}
		res := bob.Post("/login", wrong).Expect(t, 429)
		if res.Header.Get("Retry-After") == "" {
			t.Error("a 429 has no Retry-After")
		}
	})
}
