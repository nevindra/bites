// Command chat is the reference workload of bites (ADR 0002) as a program: a JSON API over
// Postgres with long-lived WebSockets. A message posted by HTTP or by a socket is inserted and
// published to the room's topic, whose Broker (modules/pgnotify, Postgres LISTEN/NOTIFY) carries it
// to every instance, and each instance sends it to the sockets and event streams in the room. See README.md for how to run it.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pgnotify"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("chat: stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	// The framework installs no signal handler (ADR 0029): catching SIGTERM is the program's.
	stop, cancelSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancelSignals()

	store, err := OpenPostgres(stop, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()

	// The broker publishes on the store's pool and holds one more connection for LISTEN. It is a
	// Component: Manage runs it before the app listens, /readyz answers 503 while its connection is
	// down, so a balancer sends new sockets to an instance that hears, and Manage closes it after
	// the drain, before the deferred store.Close closes the pool it publishes on.
	broker := pgnotify.New(pgnotify.Options{
		URL: bites.NewSecret(cfg.DatabaseURL), Channel: "chat", Pool: store.pool, Log: log,
	})
	hub := NewHub(log, broker)
	app := newApp(cfg, store, hub, log)
	app.Manage(broker)

	// ListenAndServe shuts the app down when stop ends, within the delay and the drain's own time.
	return app.ListenAndServe(stop, cfg.Addr)
}
