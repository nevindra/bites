//go:build ignore

package main

import (
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/pg"
)

// Deps is what the app is built from: main gives it the pool and the stores, a test its own.
type Deps struct {
	DB         pg.DB
	Sessions   bites.SessionStore // nil keeps the session sealed in its cookie
	Limits     limit.Store        // nil counts in memory
	SessionKey bites.Key
	Origins    []string // the origins of the pages that call the API with the session cookie
}

// newApp registers every route; main serves it and the tests build it.
func newApp(d Deps) *bites.App {
	a := newAuth(d.DB, d.Limits)
	app := bites.New()
	app.Use(bites.SecurityHeaders(), bites.CSRF(bites.CSRFOptions{Origins: d.Origins}))
	// The sessions provide Session[Login] and Login, and document their cookie as the API's scheme.
	bites.NewSessions[Login](app, bites.SessionOptions{Keys: []bites.Key{d.SessionKey}, Store: d.Sessions, MaxAge: 30 * 24 * time.Hour})
	app.Provide(a.User)

	public := app.Public()
	public.Post("/signup", a.SignUp, bites.ErrorStatus[pg.Violation](409))
	public.Post("/login", a.LogIn, bites.ErrorStatuses(429))
	public.OpenAPI("/openapi.json", bites.Info{Title: "auth", Version: "0.1.0"})

	signedIn := app.Require(bites.Authenticated[User]())
	signedIn.Post("/logout", a.LogOut)
	signedIn.Get("/me", a.Me)
	signedIn.Require(bites.Allow(isAdmin)).Get("/admin/stats", a.Stats)
	return app
}
