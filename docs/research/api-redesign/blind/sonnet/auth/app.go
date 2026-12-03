//go:build ignore

package main

import (
	"time"

	"bites.dev/bites"
	"bites.dev/bites/config"
	"bites.dev/bites/limit"
	"bites.dev/bites/pg"
	"bites.dev/bites/session"
)

func newApp(db *pg.DB, key config.Key, opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Manage(db)

	a := &Auth{
		db:      db,
		limiter: limit.New("login-email", limit.Rate{Count: 5, Per: time.Minute}, limit.PG(db)),
	}
	sessions := session.New[Login](session.PG(db), session.Options{
		Key:    key,
		MaxAge: 7 * 24 * time.Hour,
	})
	// Providers, in any order: the app resolves who asks for what at Build.
	bites.Provide(app, sessions.Provider)
	bites.Provide(app, a.currentUser)

	public := app.Group("", bites.Public())
	bites.Post(public, "/signup", a.signUp)
	bites.Post(public, "/login", a.logIn)

	signedIn := app.Group("", bites.Need[User]())
	bites.Post(signedIn, "/logout", a.logOut)
	bites.Get(signedIn, "/me", a.whoAmI)

	admin := app.Group("/admin", bites.Require(isAdmin))
	bites.Get(admin, "/users", a.listUsers)
	return app
}
