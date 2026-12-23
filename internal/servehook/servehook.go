// Package servehook is the one door the framework's own packages and tests have into an App:
// bitetest starts one through it (ADR 0027) and stdhttp takes what a mount needs (ADR 0019).
// bites sets the functions when it is imported. It is internal so that no application can start
// an App by a way other than ListenAndServe, Serve and bitetest.New.
package servehook

import (
	"context"
	"net"
)

// Start does now what Serve does first: it runs the app's Check, returning its RegistrationErrors,
// freezes the routes and builds the server. It returns the function that serves ln until Shutdown
// or Close, which the caller runs on a goroutine of its own. It also runs the app's Components'
// start (ADR 0079) and returns the error of a failed one, with the listener closed and no serve
// function. An app that has stopped is bites.ErrServerClosed, with the listener closed. app is a
// *bites.App; the type is hidden here because this package cannot import it.
var Start func(app any, ln net.Listener) (serve func() error, err error)

// Started reports whether app already has its server: a second Start serves another listener of
// the same server, and closing the app closes both.
var Started func(app any) bool

// Shutdown drains app within ctx and stops its Components, as the end of the context given to
// Serve does (ADR 0029). It returns once the drain and the stops are over.
var Shutdown func(app any, ctx context.Context) error

// Close stops app at once: every connection is closed and its Components are stopped with a
// context already done.
var Close func(app any) error

// Clock is the clock app measures its deadlines on, a bites.Clock.
var Clock func(app any) any

// NotReady names the Components of app whose Ready answers false, in Manage order: what /readyz
// answers 503 for. bitetest.New waits until it is empty, as a deployment sends no traffic before
// /readyz answers 200 (ADR 0079).
var NotReady func(app any) []string

// ByHand says that app is started by a test that makes its tables by hand (pgtest.Migrate) and has
// no database pool to give Manage, so Check does not hold a store the app uses to being Managed:
// bitetest.New calls it before Start. A deployment's start and `check` still do.
var ByHand func(app any)

// Mounted is a route option (a bites.RouteOption) that marks a route as a mounted http.Handler,
// which stdhttp.Handle puts on every route it registers (ADR 0019). Three things follow, none of
// which a typed route may have:
//
//   - The route is exempt from the app's Limits.HandlerTimeout, which a typed route gets when it
//     states no Timeout: a typed handler's 30 s would cut pprof's default CPU profile and a long
//     reverse-proxy call. An explicit Timeout on the route still applies.
//   - Its Body is read on every method, GET, HEAD and DELETE included, where Registration refuses
//     a Body on those: an application's old handler gets what its client sent.
//   - Its RouteInfo has Mounted set.
var Mounted func() any

// HeadLength returns stream, a bites.Stream that answers a HEAD request, with the Content-Length n in
// place of none: what a mounted http.Handler said the body of the GET has (ADR 0019). It is for a
// HEAD only, where the Stream's Write does not run. n is not negative.
var HeadLength func(stream any, n int64) any

// ReadLimit is a number of bytes about to be read.
type ReadLimit int64

// LimitedReader is implemented by the reader a FileOpen's open returns when it can use knowing where
// its reader will stop: the File path calls LimitRead after the Seek to the start of the answer and
// before the first Read. storage's S3 reader asks its store for that range alone. Its parameter's type
// is here so that no reader of an application implements it by accident.
type LimitedReader interface{ LimitRead(n ReadLimit) }

// Document is the API document of app as bitetest holds answers to it (ADR 0126): the one
// OpenAPI serves, or, for an app that never calls it, the one that would be served. It returns an
// error when the set of types has no document. It builds it once per call, so a caller keeps it.
var Document func(app any) ([]byte, error)

// Operation is the path template, as the document writes it, of the route of app that answers
// method and path, and whether a route does. path is a request target's path, without its query.
var Operation func(app any, method, path string) (template string, ok bool)

// ContractOp returns the in-memory components root and the resolved OpenAPI operation for the
// route of app answering method and path, without marshaling or parsing the whole document.
// ok is false when no documented route answers method and path.
var ContractOp func(app any, method, path string) (root map[string]any, op map[string]any, ok bool, err error)

// DecodeContent decodes a response body compressed with coding (such as "br" or "zstd") using
// app's configured decoders or encoders that also implement Decode. ok is false when app knows no
// decoder for coding.
var DecodeContent func(app any, coding string, body []byte) (decoded []byte, ok bool, err error)
