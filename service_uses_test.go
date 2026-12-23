package bites_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
)

// checkedSessions is a session store with a Check, as redis/session has.
type checkedSessions struct{ *memStore }

func (checkedSessions) ComponentName() string       { return "fake/checked-sessions" }
func (checkedSessions) Check(context.Context) error { return nil }

// closedSessions is a session store that has something to close.
type closedSessions struct{ *memStore }

func (closedSessions) ComponentName() string { return "fake/closed-sessions" }
func (closedSessions) Close() error          { return nil }

// sweptSessions is a session store that deletes expired rows while the app serves.
type sweptSessions struct{ *memStore }

func (sweptSessions) ComponentName() string     { return "fake/swept-sessions" }
func (sweptSessions) Run(context.Context) error { return nil }

// checkedBuckets is a limit.Store with a Check.
type checkedBuckets struct{ name string }

func (checkedBuckets) ComponentName() string       { return "fake/buckets" }
func (checkedBuckets) Check(context.Context) error { return nil }
func (checkedBuckets) Take(context.Context, limit.Take) (limit.Decision, error) {
	return limit.Decision{Allowed: true}, nil
}
func (checkedBuckets) Reset(context.Context, string, string) error { return nil }

// checkedKeys is an idempotency.Store with a Check.
type checkedKeys struct{ name string }

func (checkedKeys) ComponentName() string       { return "fake/keys" }
func (checkedKeys) Check(context.Context) error { return nil }
func (checkedKeys) Claim(context.Context, idempotency.Claim) (idempotency.Entry, error) {
	return idempotency.Entry{State: idempotency.Claimed}, nil
}
func (checkedKeys) Complete(context.Context, idempotency.Completion) error   { return nil }
func (checkedKeys) Release(context.Context, string, idempotency.Token) error { return nil }

// runningBroker is a Broker with a Run, as the brokers with a connection have.
type runningBroker struct{ *realtime.LocalBroker }

func (runningBroker) ComponentName() string { return "fake/broker" }
func (runningBroker) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// keyedSessions is a value-type store that cannot be compared with ==, since it holds a map.
type keyedSessions struct {
	*memStore
	tags map[string]string
}

func (keyedSessions) ComponentName() string       { return "fake/keyed-sessions" }
func (keyedSessions) Check(context.Context) error { return nil }

func perMinute(store limit.Store) *limit.Rate {
	return limit.NewRate(limit.RateOptions{Name: "api", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
}

func takeNothing(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }

// Every taker that knows its app holds what it was given to app.Manage (ADR 0079). take gives a
// value to a taker of app and returns it, so the second half of the test can Manage it.
func TestAComponentTheAppUsesAndWasNotGivenIsRefusedNamingWhatIsLost(t *testing.T) {
	sessions := func(app *bites.App, s session.SessionStore) {
		session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: s})
	}
	for _, tc := range []struct {
		name string
		take func(app *bites.App) bites.Component
		want []string
	}{
		{"a session store with a Check", func(app *bites.App) bites.Component {
			s := checkedSessions{newMemStore()}
			sessions(app, s)
			return s
		}, []string{"app: NewSessions[Cart]: Store: fake/checked-sessions was never given to app.Manage", "its Check is not made at start", "app.Manage(store)"}},
		{"a session store with a Close", func(app *bites.App) bites.Component {
			s := closedSessions{newMemStore()}
			sessions(app, s)
			return s
		}, []string{"fake/closed-sessions", "it is not closed at shutdown"}},
		{"a session store with a Run", func(app *bites.App) bites.Component {
			s := sweptSessions{newMemStore()}
			sessions(app, s)
			return s
		}, []string{"fake/swept-sessions", "its Run is never called"}},
		{"the Store of a Rate given to a route", func(app *bites.App) bites.Component {
			s := checkedBuckets{"a"}
			app.Public().Get("/x", takeNothing, bites.Use(perMinute(s)))
			return s
		}, []string{"app: limit.NewRate \"api\": Store: fake/buckets was never given to app.Manage", "app.Manage(store)"}},
		{"the Store of a Rate given to app.Use", func(app *bites.App) bites.Component {
			s := checkedBuckets{"a"}
			app.Use(perMinute(s))
			return s
		}, []string{"fake/buckets", "its Check is not made at start"}},
		{"the Store of idempotency.New", func(app *bites.App) bites.Component {
			s := checkedKeys{"a"}
			app.Public().Post("/x", takeNothing, bites.Use(idempotency.New(idempotency.Options{Store: s})))
			return s
		}, []string{"app: idempotency.New: Store: fake/keys was never given to app.Manage", "app.Manage(store)"}},
		{"the Broker of the SocketOwners of the sessions", func(app *bites.App) bites.Component {
			b := runningBroker{realtime.NewLocalBroker()}
			store := &memStoreManaged{newMemStore()}
			app.Manage(store)
			session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: store,
				Sockets: realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{})})
			return b
		}, []string{"Sockets: Broker: fake/broker was never given to app.Manage", "it never runs", "app.Manage(broker)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := bites.New()
			tc.take(app)
			err := app.Check()
			if err == nil {
				t.Fatal("Check is nil: the value was taken and never given to Manage")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the refusal does not say %q:\n%v", w, err)
				}
			}
			managed := bites.New()
			managed.Manage(tc.take(managed))
			if err := managed.Check(); err != nil {
				t.Errorf("given to Manage, it is still refused: %v", err)
			}
		})
	}
}

// memStoreManaged is a managed store of sessions, for a test about something else.
type memStoreManaged struct{ *memStore }

func (*memStoreManaged) ComponentName() string       { return "fake/managed" }
func (*memStoreManaged) Check(context.Context) error { return nil }

func TestOneRefusalIsMadeForAValueSeveralRoutesTake(t *testing.T) {
	app := bites.New()
	store := checkedBuckets{"a"}
	l := perMinute(store)
	app.Public().Get("/a", takeNothing, bites.Use(l))
	app.Public().Get("/b", takeNothing, bites.Use(l))
	app.Public().Get("/c", takeNothing, bites.Use(limit.NewRate(limit.RateOptions{Name: "other", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})))
	err := app.Check()
	if err == nil || strings.Count(err.Error(), "never given to app.Manage") != 1 {
		t.Fatalf("want one refusal, got: %v", err)
	}
}

func TestAWrapperThatEmbedsOnlyTheInterfaceIsHowAnotherAppsStoreIsTaken(t *testing.T) {
	app := bites.New()
	app.Use(perMinute(struct{ limit.Store }{checkedBuckets{"a"}}))
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestAStoreThatCannotBeComparedIsManagedByItsName(t *testing.T) {
	app := bites.New()
	store := keyedSessions{memStore: newMemStore(), tags: map[string]string{}}
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	app.Manage(store)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestBitetestNewDoesNotAskForAComponentTheAppUses(t *testing.T) {
	app := bites.New()
	app.Public().Get("/x", takeNothing, bites.Use(perMinute(checkedBuckets{"a"})))
	bitetest.New(t, app).Get("/x").Expect(204)
}

// The look at a store with no app at Registration (cache.New, a Topics, Rate.Allow) is on a path a
// handler takes on every request, so it never allocates: not while there is no app to look at,
// and not once it has looked.
func TestTheFirstUseLookNeverAllocates(t *testing.T) {
	store := checkedBuckets{"a"}
	var v any = store
	var none coreapi.FirstUse
	if n := testing.AllocsPerRun(100, func() { none.Check(context.Background(), v, "cache.New: Store") }); n != 0 {
		t.Errorf("with a context of no app: %v allocations", n)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	var looked float64
	app.Manage(bites.Service{Name: "probe", Start: func(ctx context.Context) error {
		var f coreapi.FirstUse
		f.Check(ctx, v, "cache.New: Store")
		looked = testing.AllocsPerRun(100, func() { f.Check(ctx, v, "cache.New: Store") })
		return nil
	}})
	bitetest.New(t, app)
	if looked != 0 {
		t.Errorf("once it has looked: %v allocations", looked)
	}
}
