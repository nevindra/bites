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
	"sync/atomic"
	"syscall"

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

	// The broker publishes on the store's pool and holds one more connection for LISTEN. The
	// instance reports itself not ready while that connection is down, so a balancer sends new
	// sockets to an instance that hears: listening is a Component whose Ready feeds /readyz.
	listening := new(listening)
	broker := pgnotify.New(pgnotify.Options{
		URL: cfg.DatabaseURL, Channel: "chat", Pool: store.pool, Log: log,
		OnState: listening.set,
	})
	defer broker.Close() // before store.Close, which closes the pool it publishes on
	hub := NewHub(log, broker)
	app := newApp(cfg, store, hub, log)
	app.Manage(listening)
	go broker.Run(stop)

	// ListenAndServe shuts the app down when stop ends, within the delay and the drain's own time.
	return app.ListenAndServe(stop, cfg.Addr)
}

// listening is whether the broker's LISTEN connection is up: a Component whose Ready makes /readyz
// answer 503 while it is down.
type listening struct{ up atomic.Bool }

func (l *listening) set(up bool) { l.up.Store(up) }

// Ready is true while the broker hears the other instances.
func (l *listening) Ready() bool { return l.up.Load() }
