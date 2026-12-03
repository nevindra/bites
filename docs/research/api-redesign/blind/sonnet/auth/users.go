//go:build ignore

package main

import "bites.dev/bites/pg"

// Account is the row. PasswordHash has no wire name because it is never an
// output type.
type Account struct {
	ID           int64 `db:",generated"` // left to the database on insert
	Email        string
	PasswordHash string
	IsAdmin      bool `db:",generated"`
}

var (
	insertAccount = pg.Query[Account](`INSERT INTO users (email, password_hash) VALUES ($1, $2)
		RETURNING id, email, password_hash, is_admin`)
	accountByEmail = pg.Query[Account](`SELECT id, email, password_hash, is_admin FROM users WHERE email = $1`)
	accountByID    = pg.Query[Account](`SELECT id, email, password_hash, is_admin FROM users WHERE id = $1`)
	allAccounts    = pg.Query[Account](`SELECT id, email, password_hash, is_admin FROM users ORDER BY id`)
	rehash         = pg.Exec(`UPDATE users SET password_hash = $2 WHERE id = $1`)
)
