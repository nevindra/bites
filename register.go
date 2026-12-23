package bites

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/place"
	"github.com/nevindra/bites/internal/router"
)

// RouteOption changes one route (ADR 0024, ADR 0048): it is given last to a route method. Options
// apply in order from the app's limits inward: the scopes' (the app's and its Routers'), then the
// route's own, so the route's wins. Options shared by several routes are kept in a []RouteOption
// and passed to each with opts....
type RouteOption func(*routeConfig)

type routeConfig struct {
	maxBody        int64
	bodyTimeout    time.Duration
	unknown        bool
	unknownQuery   uint8 // queryInherit, queryReject or queryAccept
	maxBodySet     bool  // MaxBody was given by an option: an Upload route requires it (ADR 0044)
	maxBodyDerived bool  // MaxBody was derived from the route's multipart Form (ADR 0044)
	bodyTimeoutSet bool
	maxParts       int           // MaxParts; zero is the default
	decoders       []Decoder     // Decompress or Options.Decompression: the codings a request body may arrive in
	decodersSet    bool          // Decompress was given by an option, not seeded from the app
	maxInFlight    int           // MaxInFlight; zero is unlimited
	inflight       *atomic.Int64 // the route's counter, made at Registration when maxInFlight is set
	mw             []Middleware  // Use, in the order the options apply: outermost first
	ownFrom, ownTo int           // mw[ownFrom:ownTo] is what the route's own options gave
	each           []eachHook    // UseEach, in the order the options apply: outermost first (ADR 0048)
	provs          []provEntry   // the Provider in force for each type, nearest scope last applied (ADR 0023)
	maxMessage     int           // MaxMessage; the WebSocket message limit (ADR 0046)
	origin         *originPolicy // AllowOrigins and AllowAnyOrigin, or the app's; nil allows the route's own host only
	originKind     uint8         // originInherited, originListed or originAny
	depth          int           // the scope the options now applying belong to: the app's is 0
	givenAt        [optKinds]int // the depth of the innermost scope that gave each option, 0 for none
	routerDefaults bool          // true only on the scratch routeConfig inside Router.Defaults
	timeoutSet     bool          // Timeout was given: its middleware is in mw
	timeout        time.Duration // the duration of that Timeout
	timeoutMWIdx   int           // index of Timeout's middleware in mw
	mounted        bool          // stdhttp.Handle: no Limits.HandlerTimeout (a Timeout still applies), a Body on any method, RouteInfo.Mounted
	summary        string        // Summary, for the API document (ADR 0020)
	description    string        // Description
	operationID    string        // OperationID; empty to make one from the method and path
	tags           []string      // Tag, outermost group first, without repeats
	returns        []returnType  // Returns: what an interface-typed return may hold (ADR 0013)
	undocumented   bool          // Undocumented: the route is left out of the API document (ADR 0069)
	deprecated     bool          // Deprecated: the operation is marked deprecated, and RouteInfo says so
	errorStatuses  []int         // ErrorStatuses: the error statuses the handler returns, for the API document
	typedErrors    []typedError  // ErrorStatus: the error statuses with the type of their members, for the API document
	errorBodies    []errorBody   // ErrorBody: the error bodies a protocol fixes, for the API document
	mediaType      string        // MediaType: the media type of a Bytes, File or Stream answer, for the API document
	sendsHeaders   []sentHeader  // SendsHeader: the headers a success answer carries, for the API document
	signer         any           // seal.SignedURL: the signer that checks the route's URL (ADR 0101)
	signerOptional bool          // the SignedURL is one alternative of an AnyOf: a request may pass without a signature
	policies       []policyEntry // Policy, outermost scope first: each must allow (ADR 0102)
	public         string        // where the innermost Public was given; "" when none was (ADR 0102)
	publicDepth    int           // the scope that gave that Public
	bad            string        // the first option whose value cannot work, as a sentence; empty when none
}

// optKind names an option of which a route keeps the scope that gave it, to tell what its own
// call gave from what a Router's Defaults gave it. An option that Defaults refuses (Summary,
// Description, OperationID, Returns) has none: a route that has it gave it itself.
type optKind uint8

const (
	optTag optKind = iota
	optDeprecated
	optUndocumented
	optErrorStatuses
	optMediaType
	optSendsHeader
	optMaxBody
	optBodyTimeout
	optMaxParts
	optMaxInFlight
	optDecompress
	optAcceptUnknownMembers
	optUnknownQuery
	optTimeout
	optMaxMessage
	optOrigins // AllowOrigins and AllowAnyOrigin
	optKinds   // how many there are
)

// gave records that the scope now applying its options gave k.
func (c *routeConfig) gave(k optKind) { c.givenAt[k] = c.depth }

// own reports whether the route's own call gave one of kinds. It is asked once every option is
// applied: the route's own are the last, so their scope is the innermost.
func (c *routeConfig) own(kinds ...optKind) bool {
	return slices.ContainsFunc(kinds, func(k optKind) bool { return c.givenAt[k] == c.depth })
}

// checkUndocumented refuses operation-documenting options given alongside Undocumented (ADR 0069).
func (c *routeConfig) checkUndocumented() error {
	if !c.undocumented {
		return nil
	}
	if c.summary != "" || c.description != "" || c.operationID != "" {
		return refusalf("Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other")
	}
	if name := c.answerOption(c.givenAt[optUndocumented]); name != "" {
		return refusalf("%s states answers in the API document, which Undocumented leaves this route out of: give one or the other", name)
	}
	return nil
}

// answerOption names the first option that states answers in the API document (ErrorStatuses,
// ErrorStatus, ErrorBody, MediaType, SendsHeader) given by a scope at depth floor or inside it, or
// "" when none was. floor is the scope that gave Undocumented, or the route's own for a route that
// is never in the document: what a Router's Defaults gave from further out is skipped, as its Tags
// are.
func (c *routeConfig) answerOption(floor int) string {
	switch {
	case len(c.errorStatuses) > 0 && c.givenAt[optErrorStatuses] >= floor:
		return "ErrorStatuses"
	case slices.ContainsFunc(c.typedErrors, func(te typedError) bool { return te.depth >= floor }):
		return "ErrorStatus"
	case slices.ContainsFunc(c.errorBodies, func(eb errorBody) bool { return eb.depth >= floor }):
		return "ErrorBody"
	case c.mediaType != "" && c.givenAt[optMediaType] >= floor:
		return "MediaType"
	case len(c.sendsHeaders) > 0 && c.givenAt[optSendsHeader] >= floor:
		return "SendsHeader"
	}
	return ""
}

// refuse records the first bad option; Registration turns it into a panic.
func (c *routeConfig) refuse(format string, args ...any) {
	if c.bad == "" {
		c.bad = fmt.Sprintf(format, args...)
	}
}

// MaxBody sets the most bytes of request body this route reads;
// over it is a 413. It must be positive. Given to a route that reads no body (its Input has no
// Body or Form, and no idempotency middleware reads one) it is refused by Check.
func MaxBody(n int64) RouteOption {
	return func(c *routeConfig) {
		if n <= 0 {
			c.refuse("MaxBody(%d) is not a limit: it must be a positive number of bytes", n)
			return
		}
		c.maxBody, c.maxBodySet = n, true
		c.gave(optMaxBody)
	}
}

// BodyTimeout sets how long this route waits for its body; over
// it is a 408. It must be positive. Given to a route that reads no body it is refused by Check.
func BodyTimeout(d time.Duration) RouteOption {
	return func(c *routeConfig) {
		if d <= 0 {
			c.refuse("BodyTimeout(%v) is not a limit: it must be a positive duration", d)
			return
		}
		c.bodyTimeout, c.bodyTimeoutSet = d, true
		c.gave(optBodyTimeout)
	}
}

// MaxInFlight bounds the uploads of this route running
// at once (ADR 0024, ADR 0044). The counter is checked after the head and before 100 Continue,
// and a request over it is answered 503 with Retry-After and the connection closed, so the client
// never sends the body. n must be positive. There is no default, because one would turn away
// legitimate traffic; the start-up log says "unlimited" for an Upload route without it. The same
// option given to several routes is a limit for each. Given to a route with no Upload, no
// BodyReader and no multipart Form it is refused by Check; one from Router.Defaults is skipped.
func MaxInFlight(n int) RouteOption {
	return func(c *routeConfig) {
		if n <= 0 {
			c.refuse("MaxInFlight(%d) is not a limit: it must be a positive number of uploads", n)
			return
		}
		c.maxInFlight = n
		c.gave(optMaxInFlight)
	}
}

// MaxParts sets the most parts one upload on this route may have; more is a 413 (ADR 0044). The
// default is 128. n must be positive. Given to a route with no Upload and no multipart Form it is
// refused by Check; one from Router.Defaults is skipped.
func MaxParts(n int) RouteOption {
	return func(c *routeConfig) {
		if n <= 0 {
			c.refuse("MaxParts(%d) is not a limit: it must be a positive number of parts", n)
			return
		}
		c.maxParts = n
		c.gave(optMaxParts)
	}
}

// AcceptUnknownMembers lets a JSON body carry members the Body type does not have; by default
// each is a 400 naming it (ADR 0015). It does the same for an XML Body, a Form and the messages
// of a WebSocket. Given to a route that decodes none of these it is refused by Check.
func AcceptUnknownMembers() RouteOption {
	return func(c *routeConfig) {
		c.unknown = true
		c.gave(optAcceptUnknownMembers)
	}
}

// The three states of routeConfig.unknownQuery: the app's Options.AcceptUnknownQueryKeys decides
// unless the route says otherwise.
const (
	queryInherit uint8 = iota
	queryReject
	queryAccept
)

// RejectUnknownQueryKeys makes a request to this route a 400
// when its query holds a key that no field of the Input names with a query tag, located
// query.<key> (ADR 0042). That is what every route does unless Options.AcceptUnknownQueryKeys says
// otherwise, so this option is for a route or a Group inside an app that accepts them. A route whose
// Input has no query field is held to it too: it takes no query at all. The last of it and
// AcceptUnknownQueryKeys given to a route wins. A Static route reads no query, so either one given
// to it is refused by Check.
func RejectUnknownQueryKeys() RouteOption {
	return func(c *routeConfig) {
		c.unknownQuery = queryReject
		c.gave(optUnknownQuery)
	}
}

// AcceptUnknownQueryKeys lets this route ignore query keys that no field of its Input names with a
// query tag, where every route otherwise answers a 400 for one (ADR 0042). It is for the route that
// must tolerate parameters it did not ask for, such as a tracking parameter or a cache-busting one;
// Options.AcceptUnknownQueryKeys does the same for every route.
func AcceptUnknownQueryKeys() RouteOption {
	return func(c *routeConfig) {
		c.unknownQuery = queryAccept
		c.gave(optUnknownQuery)
	}
}

// Use adds middleware to one route (ADR 0048); Router.Use adds it to every route of a Router. The
// app's middleware wraps the Routers', which wraps the route's. A nil middleware is refused, and
// so are one whose MiddlewareInfo says AppOnly (CORS) and one whose MiddlewareInfo cannot be kept.
func Use(mw ...Middleware) RouteOption {
	return func(c *routeConfig) {
		for i, m := range mw {
			d, err := checkMiddleware(m, i+1)
			if err != nil {
				c.refuse("Use: %s", err.Error())
				return
			}
			if why := d.misplaced(false); why != "" {
				c.refuse("Use: middleware %d is %s", i+1, why)
				return
			}
		}
		c.mw = append(c.mw, mw...)
	}
}

// RouteInfo is what the function given to UseEach is told about one route at Registration
// (ADR 0048): the route's identity, copied, and what Requires reads, with nothing of the
// framework's that a function could change.
type RouteInfo struct {
	// Method is the route's method: "GET" for a WebSocket route and for a Static one.
	Method string
	// Pattern is the route's pattern with its groups' prefixes, as it was registered:
	// "/orders/{id}". A Static route's is its prefix and "/{path...}".
	Pattern string
	// OperationID is the operationId the API document gives the route: the one given with
	// OperationID, or the one made from the method and path (ADR 0020). It is empty for a route
	// the document leaves out: a Static route, an Undocumented one (every stdhttp.Handle route),
	// and one whose method the document has no name for. A WebSocket route has the id of its
	// handshake's get.
	OperationID string
	// Tags are the tags of the route, the outermost Router's first, as Tag gave them.
	Tags []string
	// Deprecated is true for a route given Deprecated, itself (ADR 0020). It is
	// true for a route the API document leaves out too, so a function that adds the Deprecation
	// and Sunset headers sees every deprecated route. False is the zero value: not deprecated.
	Deprecated bool
	// WebSocket is true for a route made with WebSocket.
	WebSocket bool
	// Static is true for a route made with Static.
	Static bool
	// Mounted is true for a route made with stdhttp.Handle, a plain net/http handler: one route
	// for each method it serves, each with no OperationID. A function that refuses what it does
	// not know exempts these by this field, or the app does not start. False is the zero value:
	// the route was not made with stdhttp.Handle.
	Mounted bool
	// Builtin names the route when the app registered it for itself: BuiltinOpenAPI for the API
	// document OpenAPI serves and observe.BuiltinMetrics for the page observe.ServeMetrics serves; it is "" for every
	// route the application wrote. Method is "GET" and Pattern the path given, and there is no
	// OperationID. A function that refuses what it does not know refuses these too, so a guard
	// exempts them by name or the app does not start.
	Builtin string
	// requires is the policies in force on the route, which Requires reads.
	requires []*policyDef
}

// Requires reports whether p itself is in force on the route: given to Require by its Router, by a
// Router that one was made from, or by the app (App.Require). It compares the Policy value, not a
// name or the function it was made from, so the application keeps the Policy in a variable and
// gives that variable both to Require and to whatever asks:
//
//	var superadmin = bites.Allow(isSuperadmin)
//
//	admin := app.Require(superadmin).Group("/admin")
//	app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
//		if superadminOnly[r.OperationID] && !r.Requires(superadmin) {
//			return nil, errors.New("add the route to a Router from app.Require(superadmin)")
//		}
//		return nil, nil
//	})
//
// Each call of Allow, Authenticated, APIKey, BearerToken, seal.SignedURL or AnyOf makes another
// Policy. A second bites.Allow(isSuperadmin) is required by no route, so a guard that asks for it
// refuses every route it asks about, and the app does not start. An AnyOf in force answers true
// for that AnyOf value and false for each policy it was given, since none of them is required by
// itself. A public route answers false for every Policy, as a zero RouteInfo does. It panics for
// the zero Policy.
func (r RouteInfo) Requires(p Policy) bool {
	if p.def == nil {
		where := callerWhere()
		panic(refusePolicy("RouteInfo.Requires", where, "the policy is the zero Policy, which no route requires: keep the Policy that bites.Allow or another constructor made in a variable, and give that one to Require and to Requires"))
	}
	return slices.Contains(r.requires, p.def)
}

// requires is the Policy of each policy in force on the route, for RouteInfo.Requires.
func (c *routeConfig) requires() []*policyDef {
	var out []*policyDef
	for _, p := range c.policies {
		out = append(out, p.def)
	}
	return out
}

// routeUse is what Registration knows a route does with what an option bounds or states. An
// option the route's own call gave that changes none of it is refused (ADR 0048).
type routeUse struct {
	static, socket bool
	method         string
	input          bool // the Input has a Body or a Form
	body           bool // the request body is read: by the Input, or by a middleware
	parts          bool // the body is multipart: an Upload, or a Form with a file
	uploads        bool // the body is an upload: parts, or a BodyReader
	members        bool // something decoded has members: a Body, a Form or a Socket message
}

// typedUse is the routeUse of a typed route of method whose Input is in and whose middleware is mw.
func typedUse(method string, in *inputPlan, mw []Middleware) routeUse {
	u := routeUse{method: method}
	if b := in.body; b != nil {
		u.input = true
		u.parts = b.kind == bodyUpload || b.kind == bodyMultipart
		u.uploads = u.parts || b.kind == bodyReader
		u.members = b.kind != bodyBytes && b.kind != bodyUpload && b.kind != bodyReader
	}
	u.body = u.input || readsBody(mw, method)
	return u
}

// readsBody reports whether a middleware in mw reads the request body of a method request, as
// bites/idempotency reads that of a POST or PATCH to fingerprint it.
func readsBody(mw []Middleware, method string) bool {
	return slices.ContainsFunc(mw, func(m Middleware) bool {
		d := infoOf(m)
		return d.readsBody && (d.methods == nil || slices.Contains(d.methods, method))
	})
}

// unused refuses each option the route's own call gave that changes nothing on this route, nil when
// there is none. What a Router's Defaults gave is skipped, not refused. A route the app registers
// for itself has builtinRefuses, and a route the API document leaves out by Undocumented has
// checkUndocumented.
func (c *routeConfig) unused(u routeUse) error {
	var bad mistakes
	refuse := func(given bool, format string, args ...any) {
		if given {
			bad.add(refusalf(format, args...))
		}
	}
	noBody := "this route reads none: its Input has no Body or Form field"
	switch {
	case u.static:
		noBody = "a Static route reads none: it serves files"
	case u.socket:
		noBody = "a WebSocket handshake has none"
	}
	const toABody = "or give it to a route whose Input has a Body or Form field"
	if !u.body {
		hint := ""
		if u.socket {
			hint = " (MaxMessage bounds a message of the Socket)"
		}
		refuse(c.own(optMaxBody), "MaxBody bounds a request body, but %s. Drop MaxBody, %s%s", noBody, toABody, hint)
		refuse(c.own(optBodyTimeout), "BodyTimeout bounds the wait for a request body, but %s. Drop BodyTimeout, %s", noBody, toABody)
	}
	if !u.input {
		why := noBody
		if u.body {
			why = "this route's Input has no Body or Form field, and a middleware reads the body as it was sent"
		}
		refuse(c.own(optDecompress), "Decompress decodes the request body the Input reads, but %s. Drop Decompress, %s", why, toABody)
	}
	if !u.parts {
		refuse(c.own(optMaxParts), "MaxParts bounds the parts of a multipart body, but this route receives none: only an Upload Body and a Form with a file are multipart. Drop MaxParts, or give it to such a route")
	}
	if !u.uploads {
		refuse(c.own(optMaxInFlight), "MaxInFlight bounds the uploads running at once, but this route receives none: only an Upload Body, a BodyReader Body and a Form with a file are uploads. Drop MaxInFlight, or give it to such a route (limit.NewConcurrency bounds the requests of any route)")
	}
	if !u.members {
		refuse(c.own(optAcceptUnknownMembers), "AcceptUnknownMembers lets a body or a message carry members its type does not have, but nothing this route decodes has members: a JSON or XML Body, a Raw[T], a Form and a WebSocket message that is not []byte do. Drop AcceptUnknownMembers, or give it to such a route")
	}
	if u.static {
		name := "AcceptUnknownQueryKeys"
		if c.unknownQuery == queryReject {
			name = "RejectUnknownQueryKeys"
		}
		refuse(c.own(optUnknownQuery), "%s is about the query keys an Input names, but a Static route has no Input and reads no query. Drop %s, or give it to a typed or WebSocket route", name, name)
		refuse(c.own(optUndocumented), "Undocumented leaves a route out of the API document, which never holds a Static route. Drop Undocumented")
	}
	if !u.socket {
		refuse(c.own(optMaxMessage), "MaxMessage bounds a message of a WebSocket, but this route is not one. Drop MaxMessage, or give it to a route made with WebSocket")
		name := "AllowOrigins"
		if c.originKind == originAny {
			name = "AllowAnyOrigin"
		}
		refuse(c.own(optOrigins), "%s says which sites may open a WebSocket, but this route is not one. Drop %s, or give it to a route made with WebSocket; to let another site call an HTTP route, give the app middleware.CORS", name, name)
	}
	if !docMethods[u.method] {
		// Undocumented has refused these already on a route that has it.
		why := fmt.Sprintf("the API document, which has no %s operation and leaves this route out", u.method)
		fix := "or use a method it has: GET, PUT, POST, DELETE, OPTIONS, HEAD, PATCH or TRACE"
		for _, o := range []struct {
			name  string
			given bool
		}{{"Summary", c.summary != ""}, {"Description", c.description != ""}, {"OperationID", c.operationID != ""}} {
			refuse(o.given, "%s describes an operation of %s. Drop %s, %s", o.name, why, o.name, fix)
		}
		if name := c.answerOption(c.depth); name != "" {
			refuse(true, "%s states answers in %s. Drop %s, %s", name, why, name, fix)
		}
	}
	return bad.err()
}

// The values of RouteInfo.Builtin. A guard compares with these rather than with the literal, so a
// misspelling does not compile.
const (
	BuiltinOpenAPI = "openapi" // the API document OpenAPI serves
)

// eachHook is one UseEach and the line that gave it.
type eachHook struct {
	build func(RouteInfo) (Middleware, error)
	where string
}

func useEachOption(build func(RouteInfo) (Middleware, error), where string) RouteOption {
	return func(c *routeConfig) {
		if build == nil {
			c.refuse("UseEach: the function is nil")
			return
		}
		c.each = append(c.each, eachHook{build, where})
	}
}

// UseEach is the option spelling of App.UseEach and Router.UseEach (ADR 0048): build is called
// once for each route it reaches, at Registration, with the route's RouteInfo. The Middleware it
// returns runs inside every Use middleware of the route, next to the handler; a nil Middleware
// means none for this route; an error refuses the route, which Check returns. A nil
// function is refused. build runs with the Registration lock held, so it must not register
// anything.
func UseEach(build func(r RouteInfo) (Middleware, error)) RouteOption {
	return useEachOption(build, callerWhere())
}

// addEach calls the UseEach functions of cfg for a route, in order, and appends what they return
// to the route's middleware. The Registration lock is held.
func (c *routeConfig) addEach(info RouteInfo, label, where string) *RegistrationError {
	for _, h := range c.each {
		m, err := h.build(info)
		if err != nil {
			return &RegistrationError{msg: label + ": the function given to UseEach (at " + h.where + ") refused the route: " + err.Error() + "\n\tregistered at " + where}
		}
		if isNilMiddleware(m) {
			continue // none for this route
		}
		d, err := checkMiddleware(m, 1)
		if err != nil {
			return &RegistrationError{msg: label + ": the function given to UseEach (at " + h.where + ") returned a middleware that is refused: " + err.Error() + "\n\tregistered at " + where}
		}
		if why := d.misplaced(false); why != "" {
			return &RegistrationError{msg: label + ": the function given to UseEach (at " + h.where + ") returned " + why + "\n\tregistered at " + where}
		}
		c.mw = append(c.mw, m)
	}
	c.each = nil
	return nil
}

// noteRoute keeps the RouteInfo of a route for App.Routes. It is the one RouteInfo a route has:
// the same value is then given to the UseEach functions, so the list and UseEach cannot disagree.
// The Registration lock is held. The list is published with its length fixed: an element below
// that length is never written again, and a later append writes past it or into a new array, so
// Routes reads it without the lock.
func (a *App) noteRoute(info RouteInfo) {
	info.Tags = slices.Clone(info.Tags)
	a.routes = append(a.routes, info)
	list := a.routes[:len(a.routes):len(a.routes)]
	a.routeList.Store(&list)
}

// Routes returns every route of the app, in the order it was added, each as UseEach is told about
// it (ADR 0048): the typed routes (those mounted with stdhttp.Handle among them), WebSocket and
// Static routes, and the routes OpenAPI and ServeMetrics add, with Builtin set. The paths of
// Options.Health are answered before routing and are not routes, so they are not listed. An app
// with no route returns an empty slice. It runs Check first when nothing has, and panics with its
// RegistrationErrors when the routes have mistakes. The slice is new on every call and each Tags
// is a copy, so changing what it returns changes nothing in the app. It may be called from any
// goroutine, before or while serving. Called from a function given to UseEach, which Check runs,
// it returns the routes compiled so far, the one being compiled last; a concurrent call from
// another goroutine waits for Check to finish and returns the complete list.
func (a *App) Routes() []RouteInfo {
	if a.inEach.Load() == 0 || !calledFromUseEach() {
		a.mustCheck() // waits for a Check running on another goroutine
	}
	var list []RouteInfo
	if p := a.routeList.Load(); p != nil {
		list = *p
	}
	out := make([]RouteInfo, len(list))
	for i, r := range list {
		r.Tags = slices.Clone(r.Tags)
		out[i] = r
	}
	return out
}

// eachBuiltin applies the options of its scopes and its own to a route the app registered for
// itself (OpenAPI, ServeMetrics): the UseEach functions, so a default-deny function sees it
// (ADR 0048), and the Router's policies (ADR 0102). opts is the scoped list Check gives. rt.serve
// is set. The Registration lock is held.
func (a *App) eachBuiltin(rt *route, builtin, path, label, where string, opts []RouteOption) *RegistrationError {
	cfg := routeConfig{maxBody: a.limits.MaxBody, bodyTimeout: a.limits.BodyTimeout}
	if err := applyOptions(&cfg, opts); err != nil {
		return registrationFailure(label, err, where)
	}
	if name := cfg.builtinRefuses(); name != "" {
		return registrationFailure(label, refusalf("%s is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Use and UseEach", name), where)
	}
	// What is left of those options came from a Router's Defaults and is skipped. A Timeout is a
	// middleware of its own, so it is taken back out.
	if cfg.timeoutSet {
		cfg.mw = slices.Delete(cfg.mw, cfg.timeoutMWIdx, cfg.timeoutMWIdx+1)
	}
	info := RouteInfo{Method: "GET", Pattern: path, Builtin: builtin, requires: cfg.requires()}
	a.noteRoute(info)
	if len(cfg.each) > 0 {
		if err := cfg.addEach(info, label, where); err != nil {
			return err
		}
	}
	if err := a.bindMiddleware(cfg.mw, where); err != nil {
		return registrationFailure(label, err, where)
	}
	if err := cfg.statesPolicy(howBuiltin); err != nil {
		return registrationFailure(label, err, where)
	}
	a.useOn(rt, cfg.mw)
	rt.chain = len(cfg.mw) > 0
	if err := a.guard(rt, &cfg, label, false, patternParams(path)); err != nil {
		return registrationFailure(label, err, where)
	}
	return nil
}

// builtinRefuses names the first option the route's own call gave a built-in route that has no
// effect there, or "" when there is none. What a Router's Defaults gave it is skipped, not
// refused: the application did not give it to this route. A SignedURL is a policy, so it is no
// default and is refused from any scope.
func (c *routeConfig) builtinRefuses() string {
	switch {
	case c.summary != "" || c.description != "" || c.operationID != "" || c.own(optTag, optDeprecated, optUndocumented):
		return "an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented)"
	case len(c.returns) > 0:
		return "an option that states answers (Returns)"
	case c.answerOption(c.depth) != "":
		return "an option that states answers (" + c.answerOption(c.depth) + ")"
	case c.own(optMaxBody, optBodyTimeout, optMaxParts, optMaxInFlight, optDecompress, optAcceptUnknownMembers, optUnknownQuery):
		return "an option about the request's body or query"
	case c.own(optTimeout):
		return "Timeout"
	case c.own(optMaxMessage, optOrigins):
		return "a WebSocket option (MaxMessage, AllowOrigins, AllowAnyOrigin)"
	case c.signer != nil:
		return "SignedURL"
	}
	return ""
}

// routeOperationID is the operationId of a route as describeRoute makes it (ADR 0020), or "" for
// a route the document leaves out: Undocumented, or a method it has no name for.
func routeOperationID(cfg *routeConfig, method, full string) string {
	if cfg.undocumented || !docMethods[method] {
		return ""
	}
	if cfg.operationID != "" {
		return cfg.operationID
	}
	template, _ := docPath(full)
	return operationID(method, template)
}

// applyOptions applies opts to c in order and reports the first that cannot work.
func applyOptions(c *routeConfig, opts []RouteOption) error {
	for _, o := range opts {
		if o == nil {
			return refusalf("an option is nil")
		}
		o(c)
		if c.bad != "" {
			return refusalf("%s", c.bad)
		}
	}
	return nil
}

// typedRoute is one route after Registration: the handler and the plans of its Input and Output.
type typedRoute[In, Out any] struct {
	h   func(context.Context, In) (Out, error)
	in  *inputPlan
	out *outPlan
	cfg routeConfig

	validate func(*In) error // the Input's Validate (validatorOf); nil when it has none
	wire     *wireRoute      // the route's wire table, which an InvalidAt location is checked against

	// stated is the error statuses the route's API document lists, nil for a route left out of it:
	// a status a handler returns outside it is warned of once (undeclared).
	stated   map[int]struct{}
	warnedMu sync.Mutex
	warned   map[int]struct{}
}

// register is the whole of Registration of a typed route (ADR 0007), run by Check: add the
// pattern to the table (which refuses a conflicting one), read the Input and Output types, keep a
// closure that holds the plans, and fill plan, the Route the route method returned.
func register[In, Out any](a *App, prefix, method, pattern string, h func(context.Context, In) (Out, error), opts []RouteOption, where string, plan *routePlan) error {
	full := prefix + pattern
	label := method + " " + full
	fail := func(err error) *RegistrationError { return registrationFailure(label, err, where) }
	a.mu.Lock()
	defer a.mu.Unlock()
	rt, rerr := a.addRoute(method, full, label, where)
	if rerr != nil {
		return rerr
	}
	cfg := routeConfig{maxBody: a.limits.MaxBody, bodyTimeout: a.limits.BodyTimeout, decoders: a.decoders}
	if err := applyOptions(&cfg, opts); err != nil {
		return fail(err)
	}
	cfg.ownTo = len(cfg.mw) // before UseEach adds its own
	if err := cfg.checkUndocumented(); err != nil {
		return fail(err)
	}
	info := RouteInfo{Method: method, Pattern: full, OperationID: routeOperationID(&cfg, method, full), Tags: slices.Clone(cfg.tags), Deprecated: cfg.deprecated, Mounted: cfg.mounted, requires: cfg.requires()}
	a.noteRoute(info)
	if len(cfg.each) > 0 {
		if err := cfg.addEach(info, label, where); err != nil {
			return err
		}
	}
	if !cfg.undocumented {
		if err := a.checkShape(method, full, where); err != nil {
			return fail(err)
		}
	}
	c := &compiler{a: a, method: method, params: patternParams(full), nPrefix: len(patternParams(prefix)), cfg: cfg, browserOpened: eventStream(reflect.TypeFor[Out]())}
	in, inErr := c.compileInput(reflect.TypeFor[In]())
	// The answer is read whether or not the Input is refused, so that one Check lists the mistakes
	// of both (ADR 0007).
	outT := reflect.TypeFor[Out]()
	var out *outPlan
	var err error
	if isOneOf(outT) {
		out, err = a.compileOneOf(outT, method)
	} else {
		out, err = a.compileOutput(outT)
	}
	if inErr != nil {
		var bad mistakes
		bad.add(inErr)
		bad.addNew(err)
		return refused(label, bad.err(), where)
	}
	// A multipart Form derives the route's MaxBody from its files and fields (ADR 0044).
	cfg.maxBody, cfg.maxBodyDerived = c.cfg.maxBody, c.cfg.maxBodyDerived
	if in.body != nil {
		switch in.body.kind {
		case bodyUpload, bodyMultipart, bodyReader:
			a.planUpload(label, &cfg, in.body.kind == bodyMultipart)
		default:
			a.planBody(label, &cfg)
		}
	}
	if err != nil {
		return refused(label, err, where)
	}
	if err := a.compileReturns(out, outT, cfg.returns, method); err != nil {
		return refused(label, err, where)
	}
	out.nameRoute(label)
	if !cfg.undocumented {
		if err := cfg.keepErrorBodies(outT, out); err != nil {
			return fail(err)
		}
	}
	if out.wk >= wrapStream && method == "HEAD" {
		return fail(refusalf("a HEAD route cannot return a stream: its answer has no body to stream"))
	}
	if out.wk >= wrapStream && cfg.timeoutSet {
		return fail(refusalf("Timeout bounds how long the handler takes to return, and a Stream or Events runs after the handler has returned, outside the deadline, so the option would bound only the time to start the stream: end the stream on its context or a timer of its own, and set Limits.HandlerTimeout to bound producing it; a Timeout given to a Group goes on each route that is not a stream"))
	}
	if err := cfg.unused(typedUse(method, in, cfg.mw)); err != nil {
		return refused(label, err, where)
	}
	var stated map[int]struct{}
	wr := &wireRoute{method: method, pattern: full, where: where, inT: reflect.TypeFor[In](), outT: outT, in: in, out: out, unknown: cfg.unknown}
	a.wires = append(a.wires, wr)
	if !cfg.undocumented {
		op, err := a.describeRoute(method, full, where, reflect.TypeFor[In](), in, outT, out, &cfg, c.provDefs, c.provSecs)
		if err != nil {
			return fail(err)
		}
		if op != nil {
			rt.doc = op
			a.docs = append(a.docs, op)
			stated = statedStatuses(op)
		}
	}
	a.methods[method] = true
	a.defaultHandlerTimeout(rt, &cfg, in)
	tr := &typedRoute[In, Out]{h: h, in: in, out: out, cfg: cfg, wire: wr, stated: stated}
	tr.validate = validatorOf[In](in)
	rt.serve, rt.steps = tr.serve, in.provs
	rt.maxBody, rt.bodyTimeout = cfg.maxBody, cfg.bodyTimeout
	if err := checkOnRoute(&cfg, a.deadlineOf(&cfg, in), method, in, out, c.provDefs); err != nil {
		return fail(err)
	}
	if err := a.bindMiddleware(cfg.mw, where); err != nil {
		return fail(err)
	}
	if err := a.checkCrossSiteSession(method, cfg.mw, c.provDefs); err != nil {
		return fail(err)
	}
	if err := a.checkSignedHosts(&cfg); err != nil {
		return fail(err)
	}
	// Checked last, so a route with another mistake is refused for that one first (ADR 0102).
	if err := cfg.statesPolicy(howRoute); err != nil {
		return fail(err)
	}
	a.useOn(rt, cfg.mw)
	// A Provider, a policy and a Request field receive the request view, which the chain builds; a
	// route with any takes the chain's path even with no middleware.
	rt.chain = len(cfg.mw) > 0 || len(in.provs) > 0 || in.reqOffs != nil
	*plan = *newRoutePlan(method, full, where, in, reflect.TypeFor[In](), cfg.signer)
	plan.signerOptional = cfg.signerOptional
	plan.opID, plan.requires = info.OperationID, info.requires
	return nil
}

// serve is the hot path of a typed route: run its Providers, decode the Input in place, call the
// handler, write the answer. The Input and the Output stay on this frame; nothing in it is pooled
// (ADR 0008). req is the chain's request view, nil on a route with no middleware, Provider,
// policy or Request field.
func (rt *typedRoute[In, Out]) serve(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request) {
	var in In
	// Through &in itself, never noescapeP: the compiler cannot tell that in changed behind a
	// hidden pointer, and the race detector's build then handed on the zero value.
	if rt.in.reqOffs != nil {
		rt.in.fillRequest(unsafe.Pointer(&in), req)
	}
	if steps := rt.in.provs; steps != nil {
		f := provFrame{a: a, ex: ex, ps: ps, ctx: ctx, req: req, in: noescapeP(unsafe.Pointer(&in)), steps: steps, tail: rt}
		noescape(&f).runFrom(0)
		return
	}
	inp := noescapeP(unsafe.Pointer(&in))
	if !rt.in.decode(a, ex, ps, inp, &rt.cfg) {
		return
	}
	rt.call(a, ex, ctx, *(*In)(inp))
}

// afterProviders is the rest of serve once the last Provider has filled its fields.
func (rt *typedRoute[In, Out]) afterProviders(f *provFrame) {
	rt.body(f.a, f.ex, f.ps, f.ctx, (*In)(f.in))
}

func (rt *typedRoute[In, Out]) body(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, in *In) {
	if !rt.in.decode(a, ex, ps, unsafe.Pointer(in), &rt.cfg) {
		return
	}
	rt.call(a, ex, ctx, *in)
}

// call runs Validate and the handler on a decoded Input, and writes the answer.
func (rt *typedRoute[In, Out]) call(a *App, ex *engine.Exchange, ctx context.Context, in In) {
	if rt.validate != nil {
		if err := rt.validate((*In)(noescapeP(unsafe.Pointer(&in)))); err != nil {
			rt.wire.checkLocations(a, err)
			a.answerInvalid(ex, err)
			return
		}
	}
	out, err := rt.h(ctx, in)
	if rt.in.ifMatch != nil && err == nil {
		rt.in.warnUnchecked(a, ex, noescapeP(unsafe.Pointer(&in)))
	}
	if err != nil {
		// A stream returned with the error is dropped; its Done still runs (ADR 0030).
		if rt.out.dynamic {
			rt.out.discardDynamic(a, any(out))
		} else if rt.out.wk >= wrapStream || rt.out.alts != nil {
			rt.out.discardStream(a, noescapeP(unsafe.Pointer(&out)))
		}
		rt.wire.checkLocations(a, err)
		a.answerError(ex, err)
		rt.warnUndeclared(a, ex)
		return
	}
	if rt.out.dynamic {
		rt.out.writeDynamic(a, ex, any(out), ctx)
		return
	}
	rt.out.write(a, ex, noescapeP(unsafe.Pointer(&out)), ctx)
}

// addRoute adds a route to the table and returns it with its pattern (ADR 0051), refusing a path
// Options.Health answers (ADR 0052) and whatever the router refuses. The Registration lock is held.
func (a *App) addRoute(method, full, label, where string) (*route, *RegistrationError) {
	if err := a.healthConflict(label, full, where); err != nil {
		return nil, err
	}
	rt := newRoute(full)
	if err := a.router.Add(method, full, rt, where); err != nil {
		return nil, &RegistrationError{msg: err.Error()}
	}
	return rt, nil
}

// statedStatuses is the error statuses an operation's API document lists, by number: its
// responses, the answers its middleware declared, and the "default" every route has is not one.
func statedStatuses(rd *routeDoc) map[int]struct{} {
	set := map[int]struct{}{}
	if rs, ok := rd.op["responses"].(map[string]any); ok {
		for k := range rs {
			if n, err := strconv.Atoi(k); err == nil {
				set[n] = struct{}{}
			}
		}
	}
	for _, an := range rd.answers {
		set[an.status] = struct{}{}
	}
	return set
}

// warnUndeclared logs, once for each status of the route, that a handler's error was answered with
// a status the route's API document does not list, so the document says less than the server
// does: a client generated from it has no type for the answer (design review 2026-12-06 item 59).
// It reads the status off the answer answerError wrote, so it is the one the client gets whether
// the error carried it or Options.ErrorMapper gave it, and neither is asked a second time. A
// client that left has no answer. A 500 is the answer to a bug and is never listed; a route left
// out of the document has nothing to drift from.
func (rt *typedRoute[In, Out]) warnUndeclared(a *App, ex *engine.Exchange) {
	if rt.stated == nil {
		return
	}
	status := ex.Pending().Status()
	if status < 400 || status > 599 || status == 500 {
		return
	}
	if _, ok := rt.stated[status]; ok {
		return
	}
	rt.warnedMu.Lock()
	_, seen := rt.warned[status]
	if !seen {
		if rt.warned == nil {
			rt.warned = map[int]struct{}{}
		}
		rt.warned[status] = struct{}{}
	}
	rt.warnedMu.Unlock()
	if seen {
		return
	}
	h := ex.Head()
	a.log.Warn("bites: a handler returned an error status the route's API document does not list: state it with ErrorStatuses, or ErrorStatus[T] when it has members",
		"status", status, "method", string(h.Method), "route", rt.wire.pattern)
}

// RegistrationError is the panic value of a route that cannot work (ADR 0007). Its text is the
// route, the reason, and where the route was registered:
//
//	GET /users/{id}: the pattern has {id}, but GetUser.Path has no field for it
//		registered at main.go:14
//
// It is an error so that a test can recover it and read the text with errors.As; it is not
// recovered by the framework, because a program with a refused route is meant to stop (ADR 0028).
type RegistrationError struct{ msg string }

// Error is the message: the route or the call, the mistake and what to change, with the file and
// line where there is one.
func (e *RegistrationError) Error() string { return e.msg }

// NewRegistrationError returns a *RegistrationError with message msg, for a module that reports a
// Registration mistake with the same error type as the core (ADR 0007).
func NewRegistrationError(msg string) *RegistrationError { return &RegistrationError{msg: msg} }

// refusal is a reason a route was refused, before the route and where are known. Building it
// with refusalf keeps the compile functions free of the label.
type refusal struct {
	reason string
	at     fieldKey // the field it is a mistake of, when it is one
}

func (r *refusal) Error() string { return r.reason }

func refusalf(format string, args ...any) error {
	return &refusal{reason: fmt.Sprintf(format, args...)}
}

// registrationFailure builds the panic value: label ("GET /users/{id}"), reason, where.
func registrationFailure(label string, reason error, where string) *RegistrationError {
	return &RegistrationError{msg: label + ": " + reason.Error() + "\n\tregistered at " + where}
}

// pkgDir is this package's source directory, read once when the package is initialised; it is
// how callerWhere tells the framework's own frames from the application's.
var pkgDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}()

// firstPartyDirs are the directories of the first-party packages whose frames are the
// framework's too: the middleware that refuse through internal/coreapi, and stdhttp, whose Handle
// adds a route, so a conflict names the application's call to Handle.
var firstPartyDirs = []string{
	filepath.Join(pkgDir, "idempotency"), filepath.Join(pkgDir, "stdhttp"), filepath.Join(pkgDir, "session"), filepath.Join(pkgDir, "seal"),
	filepath.Join(pkgDir, "middleware"), filepath.Join(pkgDir, "job"), filepath.Join(pkgDir, "observe"),
}

// frameworkFile reports whether file is one of the framework's own non-test files.
func frameworkFile(file string) bool {
	if strings.HasSuffix(file, "_test.go") {
		return false
	}
	dir := filepath.Dir(file)
	return dir == pkgDir || slices.Contains(firstPartyDirs, dir)
}

var pcWhereCache sync.Map // uintptr -> string ("" means framework file)

func whereForPC(pc uintptr) string {
	if v, ok := pcWhereCache.Load(pc); ok {
		return v.(string)
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	var res string
	for {
		f, more := frames.Next()
		if f.File != "" && !frameworkFile(f.File) {
			res = place.Of(f.File, f.Line)
			break
		}
		if !more {
			break
		}
	}
	pcWhereCache.Store(pc, res)
	return res
}

// callerWhere is "dir/file.go:line" of the first frame outside this package's own non-test files
// and those of the first-party middleware packages: the application's call to Get, Group or
// idempotency.New, however many generic wrappers sit between.
func callerWhere() string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	for _, pc := range pcs[:n] {
		if w := whereForPC(pc); w != "" {
			return w
		}
	}
	return "unknown"
}

// noescape hides p from escape analysis. The framework fills an Input that lives on the stack of
// a generic function, through decoders it holds as function values; the compiler cannot see that
// none of them keeps the pointer and would move the Input to the heap, which is an allocation a
// request (ADR 0003). The lie is true: every decoder reached through a noescape pointer writes
// to it for the length of the call and keeps nothing. The one place a user's method could keep a
// receiver, UnmarshalText, is given a fresh value instead (internal/wire). The same device is in
// internal/jsoncodec.
//
// It is never inlined. Inlined, the conversion to uintptr is an ordinary value the compiler may
// compute once and keep across a call, in a slot the runtime does not treat as a pointer; when
// the goroutine's stack is moved during that call, the pointer made back from it still names the
// old stack, and writes through it are lost. A list in a JSON body nested two objects deep came
// back as a nil slice and a 500 for about two requests in three on a fresh connection (found in
// milestone 2 step 8; the test is in input_test.go). As a call, the conversion and its reverse
// happen inside this function with no call between them, where the stack cannot move, and the
// argument is a pointer the runtime adjusts.
//
//go:noinline
func noescape[T any](p *T) *T {
	x := uintptr(unsafe.Pointer(p))
	return (*T)(*(*unsafe.Pointer)(unsafe.Pointer(&x)))
}

// noescapeP is noescape for an unsafe.Pointer, never inlined for the same reason.
//
//go:noinline
func noescapeP(p unsafe.Pointer) unsafe.Pointer {
	x := uintptr(p)
	return *(*unsafe.Pointer)(unsafe.Pointer(&x))
}
