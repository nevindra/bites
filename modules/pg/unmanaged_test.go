// The first-party stores and brokers of this module, given to their takers and not to app.Manage
// (ADR 0079). Nothing here connects: the addresses are closed ports.
package pg_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/pg"
	pgcache "github.com/nevindra/bites/modules/pg/cache"
	pgidempotency "github.com/nevindra/bites/modules/pg/idempotency"
	"github.com/nevindra/bites/modules/pg/notify"
	pgratelimit "github.com/nevindra/bites/modules/pg/ratelimit"
	pgsession "github.com/nevindra/bites/modules/pg/session"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
)

type user struct{ ID string }

func (u user) SessionOwner() string { return u.ID }

func keys() []bites.Key { return []bites.Key{bites.Key(bytes.Repeat([]byte{1}, 32))} }

func nothing(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }

func sessionsOn(app *bites.App, s session.SessionStore) {
	session.NewSessions[user](app, session.SessionOptions{Keys: keys(), Store: s})
}

// socketsOn gives b to the sessions of app as the Broker of their SocketOwners. The session store
// is a wrapper of no lifetime method, so only the broker is asked for.
func socketsOn(app *bites.App, b realtime.Broker) {
	session.NewSessions[user](app, session.SessionOptions{Keys: keys(), Store: struct{ session.SessionStore }{},
		Sockets: realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{})})
}

func rateOn(app *bites.App, s limit.Store) {
	app.Public().Get("/r", nothing, bites.Use(limit.NewRate(limit.RateOptions{Name: "api", Limit: 5, Period: time.Minute, Store: s, OnStoreError: limit.FailClosed})))
}

func idempotencyOn(app *bites.App, s idempotency.Store) {
	app.Public().Post("/i", nothing, bites.Use(idempotency.New(idempotency.Options{Store: s})))
}

func TestAStoreOrBrokerThatWasNotGivenToManageIsRefused(t *testing.T) {
	closed := bites.NewSecret("postgres://u:p@127.0.0.1:1/db")
	db := pg.Open(closed, pg.Options{})
	t.Cleanup(func() { db.Close() })
	for _, tc := range []struct {
		name string
		take func(app *bites.App) bites.Component
	}{
		{"the session store", func(app *bites.App) bites.Component { s := pgsession.New(db); sessionsOn(app, s); return s }},
		{"the limit store", func(app *bites.App) bites.Component { s := pgratelimit.New(db); rateOn(app, s); return s }},
		{"the idempotency store", func(app *bites.App) bites.Component { s := pgidempotency.New(db); idempotencyOn(app, s); return s }},
		{"the broker", func(app *bites.App) bites.Component {
			b := notify.New(notify.Options{URL: closed})
			socketsOn(app, b)
			return b
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := bites.New()
			c := tc.take(app)
			err := app.Check()
			if err == nil || !strings.Contains(err.Error(), c.ComponentName()+" was never given to app.Manage") {
				t.Fatalf("want %s refused, got: %v", c.ComponentName(), err)
			}
			managed := bites.New()
			managed.Manage(db, tc.take(managed))
			if err := managed.Check(); err != nil {
				t.Errorf("given to Manage, it is still refused: %v", err)
			}
		})
	}
}

// A cache has no route Check could read its Store from, so the first use with a context of the
// app says it.
func TestTheStoreOfACacheThatWasNotGivenToManageIsWarnedAboutOnce(t *testing.T) {
	closed := bites.NewSecret("postgres://u:p@127.0.0.1:1/db")
	db := pg.Open(closed, pg.Options{})
	t.Cleanup(func() { db.Close() })
	var log syncBuffer
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&log, nil))})
	store := pgcache.New(db)
	c := cache.New(cache.Options{Store: store, Log: slog.New(slog.DiscardHandler)})
	ran := make(chan struct{})
	app.Manage(bites.Service{Name: "probe", Start: func(ctx context.Context) error {
		c.Get[int](ctx, "a") // the address is closed: the error is not what is looked at
		c.Get[int](ctx, "a")
		close(ran)
		return nil
	}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, ln) }()
	select {
	case <-ran:
	case err := <-served:
		t.Fatalf("Serve ended before the probe ran: %v", err)
	}
	stop()
	<-served
	want := "component=" + store.ComponentName()
	if out := log.String(); strings.Count(out, "never given to app.Manage") != 1 || !strings.Contains(out, want) {
		t.Fatalf("want one warning naming %s:\n%s", want, out)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
