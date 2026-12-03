//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

// newApp registers every route. A mistake in the types panics here, so a test that calls it
// catches every refusal.
func newApp(s Settings) *bites.App {
	f := &Files{store: storage.NewLocal(s.StorageDir), signer: bites.NewSigner(s.SignKey)} // T14: a Component; a missing dir fails its Check at start
	app := bites.New(bites.WithCompression(bites.Compression{}), bites.KeyAuth(bites.Bearer(), s.Token))
	app.Add(f.store)             // T2: closed after the app drains
	app.Post("/files", f.Upload) // T13: MaxBody comes from the form's declared sizes
	// T14: a valid signature opens the route in place of the token; no signature leaves it to the
	// token, and a bad one is a 403. One route, not two.
	f.show = app.Get("/files/{key}", f.Download, bites.SignedBy(f.signer))
	app.Get("/files/{key}/link", f.Link)
	return app
}
