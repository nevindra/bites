//go:build ignore

package main

import (
	"bites.dev/bites"
	"bites.dev/bites/config"
	"bites.dev/bites/sign"
	"bites.dev/bites/storage"
)

func newApp(store storage.Store, token config.Secret, signKey config.Key, opts ...bites.Option) *bites.App {
	app := bites.New(append(opts, bites.WithGzip())...)
	app.Manage(store)

	im := &Images{store: store, signer: sign.New(signKey)}
	bearer := bites.Bearer(token.Reveal())

	// Bearer-only routes.
	private := app.Group("/images", bearer)
	bites.Post(private, "", im.upload)
	bites.Get(private, "/{key}/link", im.link)

	// One download route, two ways in: the token, or a link signed by us.
	im.show = bites.Get(app, "/files/{key}", im.download,
		bites.Any(bearer, bites.SignedBy(im.signer)))
	return app
}
