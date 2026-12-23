package bites_test

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/seal"
	"github.com/nevindra/bites/stdhttp"
)

// routeKind is one kind of route, which adds itself to r with opts, and the options that change
// nothing on it: those its own call may not give it, which a Router's Defaults may.
type routeKind struct {
	name    string
	add     func(r *bites.Router, opts ...bites.RouteOption)
	refused []string
	// notSkipped are the options refused from Router.Defaults too, for a reason of their own.
	notSkipped []string
}

func answerBytes[In any](context.Context, In) (bites.Bytes, error) { return bites.Bytes{}, nil }

// typedKind is a typed route of method whose Input is In.
func typedKind[In any](method string, own ...bites.RouteOption) func(*bites.Router, ...bites.RouteOption) {
	return func(r *bites.Router, opts ...bites.RouteOption) {
		r.Handle(method, "/x", answerBytes[In], append(slices.Clone(own), opts...)...)
	}
}

// socketKind is a WebSocket route whose messages from the client are Msg.
func socketKind[Msg any]() func(*bites.Router, ...bites.RouteOption) {
	return func(r *bites.Router, opts ...bites.RouteOption) {
		r.WebSocket("/x", wsHandler[Empty, wsOut, Msg], opts...)
	}
}

func routeKinds() []routeKind {
	var (
		body    = []string{"MaxBody", "BodyTimeout", "Decompress", "MaxParts", "MaxInFlight", "AcceptUnknownMembers"}
		sockets = []string{"MaxMessage", "AllowOrigins", "AllowAnyOrigin"}
		answers = []string{"ErrorStatuses", "ErrorStatus", "MediaType", "SendsHeader"}
		query   = []string{"RejectUnknownQueryKeys", "AcceptUnknownQueryKeys"}
		parts   = []string{"MaxParts", "MaxInFlight"}
	)
	join := func(lists ...[]string) []string { return slices.Concat(lists...) }
	streamed := []string{"Decompress"}
	return []routeKind{
		{name: "a GET with no body", add: typedKind[Empty]("GET"), refused: join(body, sockets)},
		{name: "a POST with no body", add: typedKind[Empty]("POST"), refused: join(body, sockets)},
		{name: "a POST whose body idempotency reads", add: typedKind[Empty]("POST", bites.Use(idempotency.New(idempotency.Options{}))),
			refused: join([]string{"Decompress", "AcceptUnknownMembers"}, parts, sockets)},
		{name: "a JSON body", add: typedKind[struct{ Body struct{ A int } }]("POST"), refused: join(parts, sockets)},
		{name: "an XML body", add: typedKind[struct {
			Body struct {
				XMLName xml.Name `xml:"a"`
				B       string   `xml:"b"`
			}
		}]("POST"), refused: join(parts, sockets)},
		{name: "a Raw body", add: typedKind[struct{ Body bites.Raw[struct{ A int }] }]("POST"), refused: join(parts, sockets)},
		{name: "a byte body", add: typedKind[struct{ Body []byte }]("POST"), refused: join([]string{"AcceptUnknownMembers"}, parts, sockets)},
		{name: "a urlencoded Form", add: typedKind[struct{ Form struct{ A string } }]("POST"), refused: join(parts, sockets)},
		{name: "a multipart Form", add: typedKind[struct {
			Form struct {
				F bites.FormFile `validate:"maxsize=1KiB"`
			}
		}]("POST"), refused: join(streamed, sockets), notSkipped: streamed},
		{name: "an Upload", add: typedKind[struct{ Body bites.Upload }]("POST", bites.MaxBody(1<<20)),
			refused: join(streamed, []string{"AcceptUnknownMembers"}, sockets), notSkipped: streamed},
		{name: "a BodyReader", add: typedKind[struct{ Body bites.BodyReader }]("PUT", bites.MaxBody(1<<20)),
			refused: join(streamed, []string{"AcceptUnknownMembers", "MaxParts"}, sockets), notSkipped: streamed},
		{name: "a stream", add: func(r *bites.Router, opts ...bites.RouteOption) {
			r.Get("/x", func(context.Context, Empty) (bites.Stream, error) { return bites.Stream{}, nil }, opts...)
		}, refused: join(body, sockets, []string{"Timeout"}), notSkipped: []string{"Timeout"}},
		{name: "a method the document has no name for", add: typedKind[Empty]("PURGE"), refused: join(body, sockets, answers)},
		{name: "a WebSocket", add: socketKind[wsMsg](),
			refused: []string{"MaxBody", "BodyTimeout", "Decompress", "MaxParts", "MaxInFlight", "MediaType", "SendsHeader"}},
		{name: "a WebSocket that takes bytes", add: socketKind[[]byte](), refused: join(body, []string{"MediaType", "SendsHeader"})},
		{name: "a socket the client only listens on", add: socketKind[struct{}](),
			refused: []string{"MaxBody", "BodyTimeout", "Decompress", "MaxParts", "MaxInFlight", "MediaType", "SendsHeader"}},
		{name: "a Static route", add: func(r *bites.Router, opts ...bites.RouteOption) {
			r.Static("/x", bites.Static{FS: fstest.MapFS{"a.txt": {Data: []byte("a")}}}, opts...)
		}, refused: join(body, sockets, answers, query, []string{"Undocumented"})},
		{name: "a mounted handler", add: func(r *bites.Router, opts ...bites.RouteOption) {
			stdhttp.Handle(r, "GET /x", http.NotFoundHandler(), opts...)
		}, refused: join(parts, []string{"AcceptUnknownMembers"}, sockets, answers)},
	}
}

func TestAnOptionThatChangesNothingOnARouteIsRefusedFromItsOwnCallAndSkippedFromDefaults(t *testing.T) {
	options := defaultsOfNoUse()
	options["MaxBody"] = bites.MaxBody(1 << 24) // room for every multipart Form of the table
	for _, k := range routeKinds() {
		for name, opt := range options {
			t.Run(k.name+" "+name, func(t *testing.T) {
				own := bites.New(bites.Options{Clock: bitetest.NewClock()})
				k.add(own.Public(), opt)
				err := own.Check()
				switch refused := slices.Contains(k.refused, name); {
				case refused && err == nil:
					t.Error("given to the route: accepted")
				case refused && !strings.Contains(err.Error(), name):
					t.Errorf("given to the route: the refusal does not name %s: %v", name, err)
				case !refused && err != nil:
					t.Errorf("given to the route: %v", err)
				}

				if slices.Contains(k.notSkipped, name) {
					return
				}
				inherited := bites.New(bites.Options{Clock: bitetest.NewClock()})
				r := inherited.Public()
				r.Defaults(opt)
				k.add(r)
				if err := inherited.Check(); err != nil {
					t.Errorf("from Router.Defaults: %v", err)
				}
			})
		}
	}
}

func TestEveryOptionThatChangesNothingOnARouteIsListedByOneCheck(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Get("/x", answerBytes[Empty], bites.MaxBody(10), bites.MaxMessage(10))
	err := app.Check()
	if err == nil {
		t.Fatal("accepted")
	}
	for _, w := range []string{"2 mistakes", "1. GET /x: MaxBody bounds", "2. GET /x: MaxMessage bounds"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the refusal lacks %q:\n%v", w, err)
		}
	}
}

func TestMaxBodyBoundsTheBodyIdempotencyReadsOnARouteWhoseInputHasNone(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Post("/x", answerBytes[Empty], bites.MaxBody(4), bites.Use(idempotency.New(idempotency.Options{})))
	c := bitetest.New(t, app)
	c.WithHeader("Idempotency-Key", "k").Do(bitetest.Request{Method: "POST", Target: "/x", Body: []byte("12345")}).Expect(413)
}

func TestRouteInfoRequiresThePoliciesOfItsRoutersOnEveryKindOfRouteAndNoOther(t *testing.T) {
	outer, inner, never := bites.Allow(allowAll), bites.Allow(allowAll), bites.Allow(allowAll)
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	var each []bites.RouteInfo
	app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
		each = append(each, r)
		return nil, nil
	})
	r := app.Require(outer).Group("/g").Require(inner)
	typed := r.Get("/typed", answerBytes[Empty])
	socket := r.WebSocket("/ws", wsHandler[Empty, wsOut, wsMsg])
	r.Static("/static", bites.Static{FS: fstest.MapFS{}})
	stdhttp.Handle(r, "GET /mounted", http.NotFoundHandler())
	r.OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	observe.ServeMetrics(r, "/metrics", observe.NewMetrics())
	open := app.Public().Get("/open", answerBytes[Empty])

	check := func(what string, info bites.RouteInfo, required bool) {
		t.Helper()
		if got := info.Requires(outer); got != required {
			t.Errorf("%s: Requires(the outer Router's policy) = %v, want %v", what, got, required)
		}
		if got := info.Requires(inner); got != required {
			t.Errorf("%s: Requires(the Router's own policy) = %v, want %v", what, got, required)
		}
		if info.Requires(never) {
			t.Errorf("%s: requires a Policy no Router was given, though it is made from the same function", what)
		}
	}
	// A Route knows its policies from its call, before Check has run.
	check("Route.Info before Check", typed.Info(), true)
	checked(app)
	check("Route.Info of a typed route", typed.Info(), true)
	check("Route.Info of a WebSocket route", socket.Info(), true)
	check("Route.Info of a public route", open.Info(), false)
	routes := app.Routes()
	if len(routes) != 7 || len(each) != 7 {
		t.Fatalf("%d routes and %d UseEach calls, want 7 of each", len(routes), len(each))
	}
	for i, info := range routes {
		check("Routes "+info.Pattern, info, info.Pattern != "/open")
		check("UseEach "+info.Pattern, each[i], info.Pattern != "/open")
	}
}

func TestRouteInfoRequiresAPolicyOfEveryKindByItsValueAndAnAnyOfOnlyAsAWhole(t *testing.T) {
	type caller struct{}
	signer := seal.NewSigner(keyOf(1))
	token, other := bites.BearerToken(bites.NewSecret("t")), bites.BearerToken(bites.NewSecret("t"))
	key := bites.APIKey("X-API-Key", bites.NewSecret("k"))
	signed := seal.SignedURL(signer)
	signedIn := bites.Authenticated[caller]()
	either := bites.AnyOf(signed, token)
	all := map[string]bites.Policy{"BearerToken": token, "a second BearerToken": other, "APIKey": key, "SignedURL": signed, "Authenticated": signedIn, "AnyOf": either}

	for name, p := range all {
		app := bites.New(bites.Options{Hosts: []string{"test"}})
		app.Provide(func(context.Context, struct{}) (caller, error) { return caller{}, nil })
		route := app.Public().Require(p).Get("/x", answerBytes[Empty])
		checked(app)
		for asked, q := range all {
			if got := route.Info().Requires(q); got != (asked == name) {
				t.Errorf("a route that requires %s: Requires(%s) = %v", name, asked, got)
			}
			if got := app.Routes()[0].Requires(q); got != (asked == name) {
				t.Errorf("Routes of a route that requires %s: Requires(%s) = %v", name, asked, got)
			}
		}
	}
}

func TestAPermissionGuardRefusesToStartARouteThatIsNotBehindThePolicyItsRowNames(t *testing.T) {
	superadmin := bites.Allow(allowAll)
	superadminOnly := map[string]bool{"users.delete": true}
	build := func(router func(*bites.App) *bites.Router) error {
		app := bites.New(bites.Options{})
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
			if superadminOnly[r.OperationID] && !r.Requires(superadmin) {
				return nil, errors.New("users.delete is a superadmin's")
			}
			return nil, nil
		})
		router(app).Delete("/users", answerBytes[Empty], bites.OperationID("users.delete"))
		return app.Check()
	}
	err := build(func(a *bites.App) *bites.Router { return a.Require(bites.Allow(allowAll)) })
	if err == nil || !strings.Contains(err.Error(), "users.delete is a superadmin's") {
		t.Errorf("on the wrong Router: %v", err)
	}
	if err := build(func(a *bites.App) *bites.Router { return a.Require(superadmin) }); err != nil {
		t.Errorf("on the Router that requires it: %v", err)
	}
}
