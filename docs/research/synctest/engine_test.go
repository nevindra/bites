package synctest_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type empty struct{}
type user struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// No bites.WithClock: the engine reads the machine's clock, which inside a bubble is the fake one.
func TestEngineInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		app := bites.New()
		app.Public()
		app.Get("/u", func(context.Context, empty) (user, error) { return user{1, "ada"}, nil })
		app.Get("/slow", func(ctx context.Context, _ empty) (user, error) {
			select {
			case <-time.After(10 * time.Second):
				return user{2, "late"}, nil
			case <-ctx.Done():
				return user{}, context.Cause(ctx)
			}
		}, bites.Use(bites.Timeout(2*time.Second)))
		srv := bitetest.Start(t, app)

		if r := srv.Do(bitetest.Request{Method: "GET", Target: "/u"}); r.Status != 200 {
			t.Fatalf("GET /u: %d %s", r.Status, r.Text())
		}
		r := srv.Do(bitetest.Request{Method: "GET", Target: "/slow"})
		el := time.Since(start)
		t.Logf("GET /slow: %d after %v of fake time", r.Status, el)
		if r.Status != 503 || el < 2*time.Second || el > 3*time.Second {
			t.Fatalf("want 503 at 2s, got %d at %v: %s", r.Status, el, r.Text())
		}
	})
}

// The App (routes, Registration) is built OUTSIDE the bubble, the common helper shape, and only
// Start and the requests are inside it.
func TestAppBuiltOutsideStartedInsideABubble(t *testing.T) {
	app := bites.New()
	app.Public()
	app.Get("/slow", func(ctx context.Context, _ empty) (user, error) {
		select {
		case <-time.After(10 * time.Second):
			return user{}, nil
		case <-ctx.Done():
			return user{}, context.Cause(ctx)
		}
	}, bites.Use(bites.Timeout(2*time.Second)))
	synctest.Test(t, func(t *testing.T) {
		srv := bitetest.Start(t, app)
		start := time.Now()
		r := srv.Do(bitetest.Request{Method: "GET", Target: "/slow"})
		if r.Status != 503 || time.Since(start) != 2*time.Second {
			t.Fatalf("%d after %v", r.Status, time.Since(start))
		}
	})
}
