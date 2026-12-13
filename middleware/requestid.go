package middleware

import (
	"context"
	"fmt"
	"math/rand/v2"
	"unsafe"

	"github.com/nevindra/bites/internal/reqctx"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/corehook"
)

// RequestIDOptions configures RequestID.
type RequestIDOptions struct {
	// Header is the name of the request and response header that carries the id; "X-Request-ID"
	// when empty. It must be an HTTP token.
	Header string
	// IgnoreIncoming, when true, never takes the id the client sent: every request gets a generated
	// id, and the header of the request is not read. The zero value, false, takes a well-formed
	// incoming id as it is (ADR 0032). Set it when the id becomes a key in storage, a lock or a
	// cache, where an id a client can choose is a way to collide with another request's; leave it
	// off behind a gateway whose id you want to keep.
	IgnoreIncoming bool
	// Generate makes the id of a request that has none to take (all of them with IgnoreIncoming).
	// Nil uses the built-in generator, 16 lower-case hex digits that are not a secret. The id it
	// returns must be well formed by the rule of an incoming id: 1 to 64 bytes, each a letter, a
	// digit or one of "-_.:". RequestID calls it once when it is made and panics if the result is not,
	// and a later call that returns one is a panic of the request, answered 500 and logged: an id
	// that could split a header or break a log line is never written. It runs on the request's
	// goroutine for every request that needs an id, so it must be safe for concurrent use and fast.
	Generate func() string
}

const (
	defaultRequestIDHeader = "X-Request-ID"
	maxRequestIDLen        = 64
	generatedIDLen         = 16
)

// RequestID is the request-ID middleware of ADR 0032. It gives the request an id with
// Request.SetRequestID, so every problem+json answer carries it as request_id (ADR 0012), and
// sets it as a header of the response.
//
// The id is the one the client sent in the header when it is well formed: 1 to 64 bytes, each a
// letter, a digit or one of "-_.:". That covers a UUID, a ULID, a hex trace id and the ids
// gateways and load balancers add, and it keeps out whatever could split a header, break a log
// line or make an answer large (an id is echoed in the response, in every error body and in the
// access log, so it is client-controlled text in three places). Anything else, an id that is too
// long or has other bytes, is not rejected: it is replaced, because a client's formatting error
// is no reason to fail its request.
//
// With RequestIDOptions.IgnoreIncoming no incoming id is taken, and with RequestIDOptions.Generate
// the generated id is the one that function returns (it must be well formed by the same rule).
//
// Without a usable incoming id it generates one: 16 lower-case hex digits of a random 64-bit
// value from math/rand/v2's per-thread ChaCha8 generator. That is unique enough to find one
// request in a log and is not a secret or a token; do not use it as one. The text is made in the
// request's slab, so a request with a generated id costs no allocation of its own: the slab of a
// request whose chain holds RequestID, directly or through Wrap, is sized with room for it at
// Registration. RequestID called from inside a middleware that does not keep its MiddlewareInfo (a
// MiddlewareFunc) is not seen there, and its generated id then costs one allocation. An incoming
// id is a substring of the copy of the head the Request already holds.
//
// It is declared First (MiddlewareInfo.Place): it is given to App.Use, as the first middleware the
// app is given, so that every answer written inside it, a preflight or a 404 included, carries the
// id. Given to a Router or a route, or after another middleware, it is refused at Registration,
// naming where it belongs. The 500 the engine writes after a panic carries the id too, in its
// body and in the same header, although the chain never returned.
//
// It panics when more than one options value is given, the header is not a token, or Generate
// returns an id that is not well formed when it is called once here. Its zero
// options are the ones to use: RequestID() reads and writes X-Request-ID.
func RequestID(opts ...RequestIDOptions) bites.Middleware {
	var o RequestIDOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		refuse("RequestID", "%d options values were given; give one RequestIDOptions", len(opts))
	}
	if o.Header == "" {
		o.Header = defaultRequestIDHeader
	}
	if !corehook.IsToken(o.Header) {
		refuse("RequestID", "Header %q is not an HTTP header name: use letters, digits and the symbols of RFC 9110 token, without spaces or colons", o.Header)
	}
	if o.Generate != nil {
		if id := o.Generate(); !validRequestID(id) {
			refuse("RequestID", "Generate returned %q, which is not a well-formed id: return 1 to 64 bytes, each a letter, a digit or one of \"-_.:\"", id)
		}
	}
	return &requestID{header: o.Header, ignore: o.IgnoreIncoming, gen: o.Generate}
}

// requestID is the RequestID middleware. It declares the room of the id it generates, so the slab
// of a request whose chain holds it is sized for that id at Registration (slabRoom).
type requestID struct {
	header string
	ignore bool          // IgnoreIncoming
	gen    func() string // Generate, nil for the built-in generator
}

// Describe states the room in the request's slab RequestID writes a generated id into.
func (m *requestID) Describe() bites.MiddlewareInfo {
	return bites.MiddlewareInfo{Name: "RequestID", Place: bites.First}
}

// FirstParty declares the room of a generated id, and why the middleware is First.
func (m *requestID) FirstParty() declare {
	room := generatedIDLen
	if m.gen != nil {
		room = 0 // the id is the caller's own string
	}
	return declare{Room: room, Why: "so that every answer, a 404 and a preflight included, carries the id"}
}

// Serve is the RequestID middleware.
func (m *requestID) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	var id string
	if !m.ignore {
		id = req.Header(m.header)
	}
	if !validRequestID(id) {
		if m.gen != nil {
			id = m.gen()
			if !validRequestID(id) {
				panic(fmt.Sprintf("bites: RequestID: Generate returned %q, which is not a well-formed id: return 1 to 64 bytes, each a letter, a digit or one of \"-_.:\"", id))
			}
		} else {
			id = newRequestID(req)
		}
	}
	req.SetRequestID(id)
	addFaultHeader(req, m.header, id) // the 500 after a panic carries it too
	res := next.Call(ctx)
	res.AddHeader(m.header, id)
	return res, nil
}

// validRequestID reports whether an incoming id may be taken as it is.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}

const hexDigits = "0123456789abcdef"

// newRequestID makes an id in the request's slab: the bytes are written once, before any string
// is made over them, and never again (the slab's own rule, internal/wire).
func newRequestID(r bites.Request) string {
	b := reserve(r, generatedIDLen)
	if b == nil {
		return ""
	}
	v := rand.Uint64()
	for i := generatedIDLen - 1; i >= 0; i-- {
		b[i] = hexDigits[v&15]
		v >>= 4
	}
	return unsafe.String(&b[0], len(b))
}

// RequestIDFrom returns the id a middleware gave the request ctx belongs to with
// Request.SetRequestID (the RequestID middleware does), or "" when there is none, when no
// middleware ran, and when ctx is not a request's context or derived from one. It is how a
// handler, which holds only its ctx, reads the id that the access log and every problem+json
// answer carry, as Request.RequestID is for a middleware or an Observer, which hold a Request.
//
// It works on a context the handler derived (WithTimeout, WithValue, WithCancel), allocates
// nothing, and answers with its own request's id on a context kept after the request ended,
// whatever ran since: the id is text in the request's own memory (ADR 0008).
func RequestIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if c := reqctx.Of(ctx); c != nil {
		return c.RequestID()
	}
	return ""
}
