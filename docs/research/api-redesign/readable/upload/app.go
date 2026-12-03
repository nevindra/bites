//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

type Settings struct {
	StorageDir string       `env:"STORAGE_DIR"`
	Token      bites.Secret `env:"TOKEN"`
	SignKey    bites.Key    `env:"SIGN_KEY"`
	Listen     string       `env:"LISTEN" default:":8080"`
}

// newApp registers every route. A missing storage directory fails the store's Check at start.
func newApp(s Settings) *bites.App {
	f := &Files{store: storage.NewLocal(s.StorageDir), signer: bites.NewSigner(s.SignKey)}
	app := bites.New(bites.Options{Compression: &bites.Compression{}})
	app.Manage(f.store)

	token := bites.BearerToken(s.Token)
	withToken := app.Require(token)
	withToken.Post("/files", f.Upload)
	withToken.Get("/files/{key}/link", f.Link)
	// One route for both callers: a valid signed link opens it, a bad one is a 403, and with no
	// signature the token decides.
	f.show = app.Require(bites.AnyOf(bites.SignedURL(f.signer), token)).Get("/files/{key}", f.Download)
	return app
}
