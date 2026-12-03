//go:build ignore

package main

import (
	"context"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/config"
)

// Settings are read from STORAGE_DIR, TOKEN, SIGN_KEY and LISTEN, or their flags.
type Settings struct {
	StorageDir string
	Token      bites.Secret
	SignKey    bites.Key
	Listen     string
}

func (Settings) Defaults() map[string]string { return map[string]string{"Listen": ":8080"} }

func build(ctx context.Context, p bites.Process) (*bites.App, error) {
	s, err := config.Load[Settings](p)
	if err != nil {
		return nil, err
	}
	app := newApp(s)
	app.Add(bites.Listen(s.Listen))
	return app, nil
}

func main() { bites.Main(build) }
