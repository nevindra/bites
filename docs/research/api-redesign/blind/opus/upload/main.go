//go:build ignore

// files stores images on the local disk behind a bearer token, serves them
// with ranges, and hands out signed links that work without the token.
package main

import (
	"log"

	"bites.dev/bites"
	"bites.dev/config"
	"bites.dev/storage"
)

type Config struct {
	StorageDir string        `env:"STORAGE_DIR"`
	Token      config.Secret `env:"TOKEN"`
	SignKey    config.Key    `env:"SIGN_KEY"` // 32 bytes, as 64 hex characters
	Listen     string        `env:"LISTEN" default:":8080"`
}

func main() {
	var cfg Config
	if err := config.Load(&cfg); err != nil {
		log.Fatal(err)
	}

	store, err := storage.NewLocal(cfg.StorageDir)
	if err != nil {
		log.Fatal(err)
	}

	if err := newApp(store, cfg.Token.Value(), cfg.SignKey).Run(cfg.Listen); err != nil {
		log.Fatal(err)
	}
}

func newApp(store storage.Store, token string, signKey []byte) *bites.App {
	app := bites.New()
	app.Use(bites.Gzip())

	f := &Files{store: store, signer: bites.NewSigner(signKey)}

	api := app.Require(bites.BearerToken(token))
	bites.Post(api, "/files", f.upload)
	f.show = bites.Get(api, "/files/{key}", f.download)
	bites.Get(api, "/files/{key}/link", f.link)

	// The signer is the policy: a request is let through only when its
	// expires and signature query parameters sign its path.
	signed := app.Require(f.signer)
	f.signedDownload = bites.Get(signed, "/dl/{key}", f.download)

	return app
}
