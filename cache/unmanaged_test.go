package cache_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/cache"
)

// lived is a Store with a Check, as redis/cache has.
type lived struct{ cache.Store }

func (*lived) ComponentName() string       { return "fake/cache" }
func (*lived) Check(context.Context) error { return nil }

// within serves app and runs use with the context of a Component's Start, which belongs to the
// app, then stops the app and returns what it logged.
func within(t *testing.T, app func(*bites.App), use func(ctx context.Context)) string {
	t.Helper()
	log := &syncBuffer{}
	a := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(log, nil))})
	app(a)
	ran := make(chan struct{})
	a.Manage(bites.Service{Name: "probe", Start: func(ctx context.Context) error {
		use(ctx)
		close(ran)
		return nil
	}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- a.Serve(ctx, ln) }()
	select {
	case <-ran:
	case err := <-served:
		t.Fatalf("Serve ended before the probe ran: %v", err)
	}
	stop()
	<-served
	return log.String()
}

func unmanagedWarnings(log string) int { return strings.Count(log, "never given to app.Manage") }

func TestACacheOnAStoreThatWasNotGivenToManageWarnsOnceAtItsFirstUseWithAContextOfTheApp(t *testing.T) {
	store := &lived{cache.NewMemory(cache.MemoryOptions{})}
	c := cache.New(cache.Options{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	c.Get[int](context.Background(), "a") // no app to look at yet: it looks again later
	log := within(t, func(*bites.App) {}, func(ctx context.Context) {
		c.Get[int](ctx, "a")
		c.Set(ctx, "a", 1, time.Minute)
		c.Get[int](ctx, "a")
	})
	if unmanagedWarnings(log) != 1 {
		t.Fatalf("want one warning:\n%s", log)
	}
	for _, w := range []string{"level=WARN", "its Check is not made at start", "app.Manage(store)", "component=fake/cache", `taken_by="cache.New: Store"`} {
		if !strings.Contains(log, w) {
			t.Errorf("the warning does not say %q:\n%s", w, log)
		}
	}
}

func TestEveryCallOfACacheThatTakesAContextLooksForTheStore(t *testing.T) {
	for name, call := range map[string]func(c *cache.Cache, ctx context.Context){
		"Get":       func(c *cache.Cache, ctx context.Context) { c.Get[int](ctx, "a") },
		"Set":       func(c *cache.Cache, ctx context.Context) { c.Set(ctx, "a", 1, time.Minute) },
		"Forget":    func(c *cache.Cache, ctx context.Context) { c.Forget(ctx, "a") },
		"Increment": func(c *cache.Cache, ctx context.Context) { c.Increment(ctx, "n", 1, time.Minute) },
		"Remember": func(c *cache.Cache, ctx context.Context) {
			c.Remember(ctx, "a", time.Minute, func(context.Context) (int, error) { return 1, nil })
		},
		"TryLock": func(c *cache.Cache, ctx context.Context) { c.TryLock(ctx, "a", time.Minute) },
		"Lock":    func(c *cache.Cache, ctx context.Context) { c.Lock(ctx, "b", time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			c := cache.New(cache.Options{Store: &lived{cache.NewMemory(cache.MemoryOptions{})}})
			if log := within(t, func(*bites.App) {}, func(ctx context.Context) { call(c, ctx) }); unmanagedWarnings(log) != 1 {
				t.Fatalf("want one warning:\n%s", log)
			}
		})
	}
}

func TestACacheOnAManagedStoreAMemoryOrUnderBitetestSaysNothing(t *testing.T) {
	store := &lived{cache.NewMemory(cache.MemoryOptions{})}
	managed := cache.New(cache.Options{Store: store})
	memory := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
	log := within(t, func(a *bites.App) { a.Manage(store) }, func(ctx context.Context) {
		managed.Get[int](ctx, "a")
		memory.Get[int](ctx, "a")
	})
	if unmanagedWarnings(log) != 0 {
		t.Fatalf("want no warning:\n%s", log)
	}

	tested := cache.New(cache.Options{Store: &lived{cache.NewMemory(cache.MemoryOptions{})}})
	under := &syncBuffer{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(under, nil))})
	app.Public().Get("/x", func(ctx context.Context, _ struct{}) (bites.NoContent, error) {
		_, _, err := tested.Get[int](ctx, "a")
		return bites.NoContent{}, err
	})
	bitetest.New(t, app).Get("/x").Expect(204)
	if unmanagedWarnings(under.String()) != 0 {
		t.Fatalf("bitetest makes its stores by hand:\n%s", under)
	}
}
