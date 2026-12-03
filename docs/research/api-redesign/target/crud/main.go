//go:build ignore

// Command crud is a notes service on Postgres.
package main

import (
	"context"
	"embed"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
)

// Settings are read from DATABASE_URL, API_KEY and LISTEN, or -database-url, -api-key, -listen.
type Settings struct {
	DatabaseURL bites.Secret
	APIKey      bites.Secret
	Listen      string
}

func (Settings) Defaults() map[string]string { return map[string]string{"Listen": ":8080"} }

//go:embed migrations/*.sql
var files embed.FS

func build(ctx context.Context, p bites.Process) (*bites.App, error) {
	s, err := config.Load[Settings](p) // T17: the process's environment, no prefix, and its flags
	if err != nil {
		return nil, err
	}
	db := pg.Open(s.DatabaseURL, pg.Options{}) // T3: a Component; a bad URL is reported by its Check at start
	app := newApp(db, s.APIKey)
	// T2: the app starts db, runs every migration set through it, checks the declared statements,
	// starts the listener, and stops them in reverse.
	app.Add(db, migrate.Dir("notes", files, "migrations"), bites.Listen(s.Listen))
	return app, nil
}

func main() { bites.Main(build) }
