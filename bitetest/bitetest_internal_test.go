package bitetest

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// testing keeps a finished parallel test, with the cleanup functions it registered, until its parent
// ends; the recorder keeps its cleanups after running them the same way, so this is that case without
// a parallel test.
func TestTheCleanupStartRegistersLetsTheAppGoOnceItHasRun(t *testing.T) {
	rec := &recorder{TB: t}
	freed := make(chan struct{})
	func() {
		app := bites.New(bites.Options{Clock: NewClock()})

		app.Public().Get("/x", func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })
		runtime.AddCleanup(app, func(ch chan struct{}) { close(ch) }, freed)
		srv := New(rec, app)
		if r := srv.Do(Request{Method: "GET", Target: "/x"}); r.Status != 200 {
			t.Fatalf("%d", r.Status)
		}
	}()
	rec.finish()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		runtime.GC()
		select {
		case <-freed:
			runtime.KeepAlive(rec)
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the App is still reachable from the cleanup Start registered, after that cleanup ran")
		}
	}
}

func TestCloseCalledByTheTestAndAgainByTheCleanupStopsTheServerOnce(t *testing.T) {
	rec := &recorder{TB: t}
	app := bites.New(bites.Options{Clock: NewClock()})

	app.Public().Get("/x", func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })
	srv := New(rec, app)
	srv.Close()
	srv.Close()
	rec.finish()
}

func TestTwoClientsOverTheSameAPIShapeShareOneParsedContractDocument(t *testing.T) {
	type out struct{ Name string }
	makeApp := func(path string) *bites.App {
		app := bites.New(bites.Options{Clock: NewClock()})
		app.Public().Get(path, func(context.Context, struct{}) (out, error) { return out{Name: "a"}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "CacheTest", Version: "1"})
		return app
	}
	c1 := New(t, makeApp("/items"))
	c2 := New(t, makeApp("/items"))
	c3 := New(t, makeApp("/other"))

	c1.Get("/items").Expect(200)
	c2.Get("/items").Expect(200)
	c3.Get("/other").Expect(200)

	if c1.srv.doc == nil || c2.srv.doc == nil || c3.srv.doc == nil {
		t.Fatal("expected parsed contract documents")
	}
	if c1.srv.doc != c2.srv.doc {
		t.Fatal("two Clients with identical OpenAPI documents did not share one parsed *schemacheck.Document")
	}
	if c1.srv.doc == c3.srv.doc {
		t.Fatal("two Clients with different OpenAPI documents shared the same parsed *schemacheck.Document")
	}
}

func TestTheCleanupLetsTheAppGoEvenWhenAUserCleanupRetainsTheClient(t *testing.T) {
	rec := &recorder{TB: t}
	freed := make(chan struct{})
	var retained *Client
	func() {
		app := bites.New(bites.Options{Clock: NewClock()})
		app.Public().Get("/x", func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })
		runtime.AddCleanup(app, func(ch chan struct{}) { close(ch) }, freed)
		retained = New(rec, app)
		retained.Get("/x").Expect(200)
	}()
	rec.finish()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		runtime.GC()
		select {
		case <-freed:
			runtime.KeepAlive(retained)
			runtime.KeepAlive(rec)
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the App is still reachable from a retained Client after bitetest cleanup ran")
		}
	}
}
