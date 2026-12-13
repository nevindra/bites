// The bites server of the harness: the Input struct is the contract, and validation (a path
// id that is an integer, a required integer page, an optional bool expand, a JSON body with
// every field present and no unknown one) comes from the types alone.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"flag"
	"io"
	"log/slog"
	"math/big"
	"os"
	"strconv"
	"time"

	"github.com/nevindra/bites"

	"github.com/nevindra/bites/bench/common"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

type postIn struct {
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
	Page   int             `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

type getIn struct {
	ID int64 `path:"id"`
}

var useTLS = flag.Bool("tls", false, "serve TLS with a self-signed ecdsa P-256 certificate made at start-up; default off")

func selfSigned() *tls.Config {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "bench.test"}, DNSNames: []string{"bench.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

// routeMiddleware is BITES_MW middleware on every route (docs/research/middleware-core at 4d6702c): each
// reads a header and the path and adds a response header, which is what most real ones do.
// Unset or 0 it is none, the route of milestone 1. BITES_MWKIND=bare makes each a pass-through.
func routeMiddleware() []bites.RouteOption {
	n, _ := strconv.Atoi(os.Getenv("BITES_MW"))
	bare := os.Getenv("BITES_MWKIND") == "bare" // pass through: only the cost of the chain
	if n <= 0 {
		return nil
	}
	mw := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		if bare {
			return next.Call(ctx), nil
		}
		_ = req.Header("authorization")
		_ = req.Path()
		res := next.Call(ctx)
		res.AddHeader("X-Served-By", "bench")
		return res, nil
	})
	ms := make([]bites.Middleware, n)
	for i := range ms {
		ms[i] = mw
	}
	return []bites.RouteOption{bites.Use(ms...)}
}

// The BITES_VARIANT routes (docs/research/m2-request-path at 4d6702c): the same two requests through what
// milestone 2 steps 6 to 8 and 7 added to the request path. Unset, the routes of milestone 1.
//
//	prov   the Input asks for a Caller, whose Provider needs a Session, whose Provider reads a header
//	valid  constraint types in every field of both Inputs, and a Validate that returns nil
//	mw4    the four first-party middleware: CORS, RequestID and AccessLog (text, discarded) on the
//	       app, Timeout(5s) on each route
//	cors, rid, log, timeout   one of the four alone, placed as in mw4

type session struct{ Token string }

type caller struct {
	ID   int64
	Name string
}

func sessionOf(_ context.Context, req bites.Request) (session, error) {
	return session{Token: req.Header("authorization")}, nil
}

func callerOf(_ context.Context, d struct{ S session }) (caller, error) {
	return caller{ID: 1, Name: d.S.Token}, nil
}

type provPostIn struct {
	Caller caller
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
	Page   int             `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

type provGetIn struct {
	Caller caller
	ID     int64 `path:"id"`
}

type email string

type validPostIn struct {
	ID     int64           `path:"id" validate:"min=1"`
	Expand bites.Opt[bool] `query:"expand"`
	Page   int             `query:"page" validate:"min=1"`
	Body   struct {
		Name  string `validate:"min=1"`
		Email email  `validate:"min=3,max=254"`
		Age   int    `validate:"min=1"`
	}
}

func (validPostIn) Validate() error { return nil }

type validGetIn struct {
	ID int64 `path:"id" validate:"min=1"`
}

func (validGetIn) Validate() error { return nil }

func main() {
	flag.Parse()
	common.StartStats()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	o := bites.Options{Logger: quiet}
	if v := os.Getenv("BITES_VARIANT"); v == "mw4" || v == "log" {
		// AccessLog is an Observer (ADR 0051), given at New rather than with Use.
		o.Observers = []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: quiet})}
	}
	app := bites.New(o)
	public := app.Public()

	mw := routeMiddleware()
	switch os.Getenv("BITES_VARIANT") {
	case "prov":
		app.Provide(sessionOf)
		app.Provide(callerOf)
		public.Post("/users/{id}", func(_ context.Context, in provPostIn) (common.Created, error) {
			return common.Created{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
		}, mw...)
		public.Get("/users/{id}", func(_ context.Context, in provGetIn) (common.User, error) {
			return common.User{ID: in.ID, Name: "ada", Email: "ada@example.dev", Age: 36}, nil
		}, mw...)
	case "valid":
		public.Post("/users/{id}", func(_ context.Context, in validPostIn) (common.Created, error) {
			return common.Created{ID: int64(in.ID), Name: string(in.Body.Name), Email: string(in.Body.Email), Age: int(in.Body.Age), Page: int(in.Page)}, nil
		}, mw...)
		public.Get("/users/{id}", func(_ context.Context, in validGetIn) (common.User, error) {
			return common.User{ID: int64(in.ID), Name: "ada", Email: "ada@example.dev", Age: 36}, nil
		}, mw...)
	case "mw4", "cors", "rid", "log", "timeout":
		v := os.Getenv("BITES_VARIANT")
		if v == "mw4" || v == "cors" {
			app.Use(middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}}))
		}
		if v == "mw4" || v == "rid" {
			app.Use(middleware.RequestID())
		}
		if v == "mw4" || v == "timeout" {
			mw = append(mw, bites.Timeout(5*time.Second))
		}
		fallthrough
	default:
		public.Post("/users/{id}", func(_ context.Context, in postIn) (common.Created, error) {
			return common.Created{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
		}, mw...)
		public.Get("/users/{id}", func(_ context.Context, in getIn) (common.User, error) {
			return common.User{ID: in.ID, Name: "ada", Email: "ada@example.dev", Age: 36}, nil
		}, mw...)
	}
	// GET /block: a handler that waits 10 ms (the block experiment).
	public.Get("/block", func(_ context.Context, _ struct{}) (common.Blocked, error) {
		time.Sleep(common.BlockDelay)
		return common.Blocked{OK: true}, nil
	})
	var opts []bites.ListenOption
	if *useTLS {
		opts = append(opts, bites.TLS(selfSigned()))
	}
	if err := app.ListenAndServe(context.Background(), *common.Addr, opts...); err != nil {
		panic(err)
	}
}
