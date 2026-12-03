//go:build ignore

package main

import (
	"strings"

	"github.com/nevindra/bites/modules/pg"
)

// User is the signed-in user as clients see it: never the password hash.
type User struct {
	ID      int64
	Email   string
	IsAdmin bool
}

// Account is a row of the users table, with the hash that only auth.go reads.
type Account struct {
	ID           int64 `db:",default"`
	Email        string
	PasswordHash string
	IsAdmin      bool `db:",default"`
}

func (a Account) User() User { return User{ID: a.ID, Email: a.Email, IsAdmin: a.IsAdmin} }

// Email is an email address; the framework checks its form.
type Email string

func (Email) Format() string         { return "email" }
func (Email) Length() (min, max int) { return 3, 254 }
func (e Email) normal() string       { return strings.ToLower(string(e)) }

// Password is 12 to 128 characters, so a long one is a 400 naming the field and never reaches the hasher.
type Password string

func (Password) Length() (min, max int) { return 12, 128 }

// Stats is what the admin sees.
type Stats struct{ Users int64 }

var (
	accounts       = pg.NewTable[Account]("users")
	accountByEmail = pg.NewQuery[Account](`SELECT id, email, password_hash, is_admin FROM users WHERE email = $1`)
	userByID       = pg.NewQuery[User](`SELECT id, email, is_admin FROM users WHERE id = $1`)
	setPassword    = pg.NewStatement(`UPDATE users SET password_hash = $2 WHERE id = $1`)
	userStats      = pg.NewQuery[Stats](`SELECT count(*) AS users FROM users`)
)
