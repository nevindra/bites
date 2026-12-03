// Command auth is a cookie-session sign-in API on Postgres.
package main

import (
	"context"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgmigrate"
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

// Settings are read from flags (-listen), then APP_* variables, then the defaults.
type Settings struct {
	Listen      string
	DatabaseURL config.Secret
	// SessionKey seals the session cookies: 64 hexadecimal characters, openssl rand -hex 32.
	SessionKey config.Secret
	// Origins are the origins of the pages that call the API with the session cookie.
	Origins []string
}

func (Settings) Defaults() map[string]string {
	return map[string]string{"Listen": ":8080", "Origins": "http://localhost:3000"}
}

//go:embed migrations/*.sql
var files embed.FS

func migrations() migrate.Set {
	sub, err := fs.Sub(files, "migrations")
	if err != nil {
		panic(err)
	}
	return migrate.FS("auth", sub)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	s, err := config.Load[Settings](config.Env("APP", os.Environ()), config.Flags(os.Args[1:]))
	if err != nil {
		return err
	}
	key, err := hex.DecodeString(s.SessionKey.Reveal())
	if err != nil || len(key) != 32 {
		return fmt.Errorf("session_key: expected 64 hexadecimal characters; make one with openssl rand -hex 32")
	}
	pool, err := pg.Open(ctx, s.DatabaseURL.Reveal(), pg.Options{})
	if err != nil {
		return err
	}
	sessions := pgsession.New(pgsession.Options{Pool: pool})
	limits := pgratelimit.New(pgratelimit.Options{Pool: pool, Name: "login-email"})
	if err := pgmigrate.Run(ctx, pool, migrations(), sessions.Migrations(), limits.Migrations()); err != nil {
		return err
	}
	if err := pg.Check(ctx, pool); err != nil {
		return err
	}
	app := newApp(Deps{DB: pool, SessionKey: key, Sessions: sessions, EmailLimits: limits, Origins: s.Origins})
	// Services start in this order and stop in reverse, so the pool closes last.
	app.Service(pg.Service(pool))
	app.Service(sessions.Service())
	app.Service(limits.Service())
	return app.Run(ctx, 25*time.Second, func() error { return app.Listen(s.Listen) })
}
