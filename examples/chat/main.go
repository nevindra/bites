// Command chat is the reference workload of bites (ADR 0002) as a program: a JSON API over
// Postgres with long-lived WebSockets. A message posted by HTTP or by a socket is inserted and
// published to the room's topic, whose Broker (modules/pgnotify, Postgres LISTEN/NOTIFY) carries it
// to every instance, and each instance sends it to the sockets and event streams in the room. See
// README.md for how to run it.
package main

import (
	"context"
	"embed"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgnotify"
)

//go:embed migrations/*.sql
var files embed.FS

var migrations = migrate.FS("chat", files, "migrations")

func main() {
	// The framework installs no signal handler (ADR 0029): catching SIGTERM is the program's.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := config.Load[Settings](config.Process())
	if err != nil {
		log.Fatal(err)
	}
	db := pg.Open(s.DatabaseURL, pg.Options{})
	// The broker publishes on the pool and holds one more connection for LISTEN.
	broker := pgnotify.New(pgnotify.Options{URL: s.DatabaseURL, Channel: "chat", Pool: db})
	app := newApp(s, db, broker)
	// The app starts these in this order before it listens: the pool connects and the migrations
	// run through it, then the broker starts listening, and /readyz answers 503 while its
	// connection is down, so a balancer sends new sockets to an instance that hears. They stop in
	// reverse, after the drain.
	app.Manage(db, migrations, broker)
	if err := app.ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
