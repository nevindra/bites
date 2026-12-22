package main

import (
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
)

// newApp builds the app without serving it, so a test checks it (ADR 0007) and drives it over
// memory (ADR 0027). The pool and the broker are given, so a test passes a pool of its own and an
// in-memory broker.
func newApp(s Settings, db pg.DB, broker realtime.Broker) *bites.App {
	metrics := observe.NewMetrics()
	o := bites.Options{
		// The access log and the metrics are Observers: they see the real status of every request,
		// a stream or a panic included, after the last byte (ADR 0051).
		Observers: []bites.Observer{observe.AccessLog(), metrics},
		// A request with a traceparent joins its trace; one without begins one, so each log line
		// has a trace id.
		TraceContext: bites.TraceContext{Begin: true},
		// /livez says the process is not wedged, /readyz says it wants traffic (the default
		// paths). Readiness is the AND of the Components', the broker's LISTEN connection among
		// them, and it goes 503 as the drain starts. After that the app keeps serving for
		// ShutdownDelay with /readyz failing, so a balancer stops sending traffic before the
		// listeners close.
		ShutdownDelay: s.ShutdownDelay,
		ShutdownGrace: s.ShutdownTimeout + s.ShutdownDelay,
	}
	if len(s.TrustedProxies) > 0 {
		// Without this, every client's address is the balancer's, and the rate limit below would
		// count all clients as one.
		o.TrustedProxies = bites.TrustedProxies{Prefixes: s.TrustedProxies}
	}
	app := bites.New(o)
	app.Use(
		middleware.RequestID(),
		middleware.SecurityHeaders(),
		limit.NewRate(limit.RateOptions{Name: "chat", Limit: s.RateLimit, Period: time.Minute, Burst: max(s.RateLimit/6, 1)}),
	)

	// The Provider of the caller: an Input with a User field is refused with a 401 before its
	// handler runs.
	app.Provide(toyTokens)

	// Every route states who may call it (ADR 0102): reading is open to anyone, and writing or
	// joining a room needs a signed-in caller.
	chat := newChat(db, broker, s.Prefix())
	public := app.Public()
	members := app.Require(bites.Authenticated[User]())
	members.Post("/rooms", chat.CreateRoom, bites.Summary("Create a room"), bites.Tag("rooms"), bites.ErrorStatuses(409))
	public.Get("/rooms", chat.ListRooms, bites.Summary("List rooms, a page at a time"), bites.Tag("rooms"))
	members.Post("/rooms/{id}/messages", chat.PostMessage, bites.Summary("Post a message"), bites.Tag("messages"))
	chat.history = public.Get("/rooms/{id}/messages", chat.History, bites.Summary("Read a room's history, newest first"), bites.Tag("messages"))
	members.WebSocket("/rooms/{id}/ws", chat.Join)
	public.Get("/rooms/{id}/events", chat.Watch, bites.Summary("Watch a room's messages as Server-Sent Events"), bites.Tag("messages"))

	// The metrics and the API document are open here; a deployment that must hide its metrics
	// serves them on a Router from app.Require, or from a second app on an internal listener.
	observe.ServeMetrics(public, "/metrics", metrics)
	info := bites.Info{
		Title:       "Chat",
		Version:     "1.0.0",
		Description: "The bites example: a JSON API over Postgres, and a WebSocket and an event stream per room fed through a Broker over LISTEN/NOTIFY. The auth is a toy.",
	}
	if u := s.PublicURL.Or(""); u != "" {
		// The document is fixed bytes, the same for every request, so where the API is served is
		// configuration, not something read from a request (ADR 0025).
		info.Servers = []bites.Server{{URL: u}}
	}
	public.OpenAPI("/openapi.json", info)
	return app
}
