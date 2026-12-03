//go:build ignore

package main

import (
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/password"
	"github.com/nevindra/bites/modules/pg"
)

// Deps is what the app is built from: main gives it the pool and the stores, a test its own.
type Deps struct {
	DB       pg.DB
	Sessions *bites.Sessions[Login]
	Limits   bites.RateLimitStore
	Origins  []string // the origins of the pages that call the API with the session cookie
}

// newApp registers every route; main serves it and the test builds it.
func newApp(d Deps) *bites.App {
	auth := &Auth{
		db:        d.DB,
		passwords: &password.Hasher{},
		// T5: the limiter's Name is the only name; the core mixes it into the store's keys.
		perEmail: bites.NewRateLimiter(bites.RateLimitOptions{Name: "login-email", Limit: 5, Period: time.Minute, Store: d.Limits}),
	}
	// T6: app-wide options at construction. RequestID is on by default (T22).
	// T9: Sessions.Auth registers the session Provider and the User Provider with the session's own
	// cookie scheme, so the cookie name is written once.
	app := bites.New(
		bites.SecurityHeaders(),
		bites.CSRF(bites.CSRFOptions{Origins: d.Origins}),
		d.Sessions.Auth(auth.User),
	)
	app.Post("/signup", auth.SignUp, bites.Public(), bites.ErrorStatus[pg.Violation](409))
	app.Post("/login", auth.LogIn, bites.Public(), bites.ErrorStatuses(429))
	app.Post("/logout", auth.LogOut, bites.Requires[User]()) // T7
	app.Get("/me", auth.Me, bites.Requires[User]())
	app.Get("/admin/stats", auth.Stats, bites.Policy(isAdmin))
	app.OpenAPI("/openapi.json", bites.Info{Title: "auth", Version: "0.1.0"}, bites.Public())
	return app
}
