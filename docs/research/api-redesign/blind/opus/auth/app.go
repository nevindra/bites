//go:build ignore

package main

import (
	"context"
	"time"

	"bites.dev/bites"
	"bites.dev/limit"
	"bites.dev/limit/pglimit"
	"bites.dev/pg"
	"bites.dev/sessions"
	"bites.dev/sessions/pgsessions"
)

// Login is what the session cookie stands for.
type Login struct {
	UserID int64
}

var (
	signedIn = bites.Allow("signed-in", func(ctx context.Context, u User) bool { return true })
	isAdmin  = bites.Allow("admin", func(ctx context.Context, u User) bool { return u.IsAdmin })
)

func newApp(db *pg.DB, sessionKey []byte) *bites.App {
	app := bites.New()
	app.Service(db)

	// A cross-site POST, PATCH or DELETE is a 403 before any handler runs.
	app.Use(bites.CrossOriginProtection())

	a := &Auth{
		db: db,
		sessions: sessions.New[Login](pgsessions.New(db), sessions.Options{
			Cookie: "__Host-session",
			Key:    sessionKey,
			MaxAge: 30 * 24 * time.Hour,
		}),
		loginLimit: limit.New(pglimit.New(db), limit.Options{
			Name: "login-email",
			Max:  5,
			Per:  15 * time.Minute,
		}),
	}

	// Any Input field of type *sessions.Session[Login] or User, and any policy
	// asking for a User, is filled by these. A type nothing provides is refused
	// at start-up.
	bites.Provide(app, a.sessions.Load)
	bites.ProvideFrom(app, a.currentUser)

	pub := app.Public()
	bites.Post(pub, "/signup", a.signup, bites.Returns(409))
	bites.Post(pub, "/login", a.login, bites.Returns(401, 429))

	user := app.Require(signedIn)
	bites.Post(user, "/logout", a.logout)
	bites.Get(user, "/me", a.me)

	admin := app.Require(isAdmin).Group("/admin")
	bites.Get(admin, "/users", a.listUsers)

	return app
}
