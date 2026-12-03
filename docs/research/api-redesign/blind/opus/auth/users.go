//go:build ignore

package main

import "bites.dev/pg"

type User struct {
	ID      int64  `json:"id"`
	Email   string `json:"email"`
	IsAdmin bool   `json:"is_admin"`
}

// Account is a User with what only the server sees.
type Account struct {
	User
	PasswordHash string `json:"-" db:"password_hash"`
}

var (
	insertUser = pg.NewQuery[User](`
		INSERT INTO users (email, password_hash) VALUES ($1, $2)
		RETURNING id, email, is_admin`)

	findUser = pg.NewQuery[User](`
		SELECT id, email, is_admin FROM users WHERE id = $1`)

	findAccount = pg.NewQuery[Account](`
		SELECT id, email, is_admin, password_hash FROM users WHERE email = $1`)

	listUsers = pg.NewQuery[User](`
		SELECT id, email, is_admin FROM users ORDER BY id`)

	setPasswordHash = pg.NewExec(`UPDATE users SET password_hash = $2 WHERE id = $1`)
)
