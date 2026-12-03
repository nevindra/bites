package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
)

// Deps is what the app is built from: main gives it the pool and the stores, a test its own.
type Deps struct {
	DB          pg.DB
	SessionKey  []byte
	Sessions    bites.SessionStore
	EmailLimits bites.RateLimitStore
	Origins     []string // the origins of the pages that call the API with the session cookie
	Clock       bites.Clock
}

// newApp registers every route; main serves it and the test builds it, so a Registration mistake
// fails go test.
func newApp(d Deps) *bites.App {
	opts := []bites.Option{bites.WithObserver(bites.AccessLog())}
	if d.Clock != nil {
		opts = append(opts, bites.WithClock(d.Clock))
	}
	app := bites.New(opts...)
	app.Use(bites.RequestID(), bites.SecurityHeaders(), bites.CSRF(bites.CSRFOptions{Origins: d.Origins}))

	auth := newAuth(d)
	app.Provide(auth.sessions.Load)
	app.Provide(bites.CustomAuth(bites.SecurityScheme{Type: "apiKey", In: "cookie", Name: "__Host-session"}, auth.User))

	app.Post("/signup", auth.SignUp, bites.Public(), bites.ErrorStatus[pg.Violation](409))
	app.Post("/login", auth.LogIn, bites.Public(), bites.ErrorStatuses(429))
	app.Post("/logout", auth.LogOut, bites.Policy(signedIn))
	app.Get("/me", auth.Me, bites.Policy(signedIn))

	admin := app.Group("/admin", bites.Policy(isAdmin))
	admin.Get("/stats", auth.Stats)

	app.OpenAPI("/openapi.json", bites.Info{Title: "auth", Version: "0.1.0"}, bites.Public())
	return app
}
