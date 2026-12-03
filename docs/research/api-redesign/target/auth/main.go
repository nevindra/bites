//go:build ignore

// Command auth is a cookie-session sign-in API on Postgres.
package main

import (
	"context"
	"embed"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

// Settings are read from LISTEN, DATABASE_URL, SESSION_KEY and ORIGINS, or their flags.
type Settings struct {
	Listen      string
	DatabaseURL bites.Secret
	SessionKey  bites.Key // T17: 32 bytes, from 64 hex characters (openssl rand -hex 32); checked by Load
	Origins     []string
}

func (Settings) Defaults() map[string]string {
	return map[string]string{"Listen": ":8080", "Origins": "http://localhost:3000"}
}

//go:embed migrations/*.sql
var files embed.FS

func build(ctx context.Context, p bites.Process) (*bites.App, error) {
	s, err := config.Load[Settings](p)
	if err != nil {
		return nil, err
	}
	db := pg.Open(s.DatabaseURL, pg.Options{})
	sessions, limits := pgsession.New(db), pgratelimit.New(db) // T4: one required DB, no Options
	app := newApp(Deps{
		DB:       db,
		Sessions: bites.NewSessions[Login](bites.SessionOptions{Keys: []bites.Key{s.SessionKey}, Store: sessions, MaxAge: 30 * 24 * time.Hour}),
		Limits:   limits,
		Origins:  s.Origins,
	})
	// T2: the stores bring their tables and their sweeps; nothing is wired by hand or ordered.
	app.Add(db, sessions, limits, migrate.Dir("auth", files, "migrations"), bites.Listen(s.Listen))
	return app, nil
}

func main() { bites.Main(build) }
