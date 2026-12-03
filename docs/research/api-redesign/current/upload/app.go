package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

// Caller is who the token says is calling; there is one token, so there is nothing to hold.
type Caller struct{}

// newApp registers every route. A mistake in the types panics here, so a test that calls it
// catches every refusal.
func newApp(cfg Config) (*bites.App, error) {
	signer := bites.NewSigner(cfg.SignKey)
	store, err := storage.NewLocal(cfg.StorageDir, storage.LocalOptions{Signer: signer, URL: "/dl"})
	if err != nil {
		return nil, err
	}
	f := &Files{store: store}

	app := bites.New(bites.WithGzip(bites.Gzip{}))
	app.Service(bites.Service{Name: "storage", Stop: func(context.Context) error { return store.Close() }})
	app.Provide(bites.BearerAuth(func(_ context.Context, token string) (Caller, error) {
		want, got := sha256.Sum256([]byte(cfg.Token)), sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
			return Caller{}, bites.ErrInvalidCredentials
		}
		return Caller{}, nil
	}))

	api := app.Group("/files", bites.Policy(signedIn))
	api.Post("", f.Upload, bites.MaxBody(6<<20))
	f.show = api.Get("/{key}", f.Download)
	api.Get("/{key}/link", f.Link)

	// The link is the credential: the signature, not the token, opens this route.
	app.Get("/dl/{key...}", f.Download, bites.SignedBy(signer), bites.Public())
	return app, nil
}

// signedIn lets through whoever BearerAuth let through: asking for a Caller is the check.
func signedIn(context.Context, bites.Request, struct{ Caller Caller }) error { return nil }
