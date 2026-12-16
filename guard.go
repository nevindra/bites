package bites

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"unsafe"
)

// Guards (ADR 0121). A Policy runs on the steps of an HTTP route, against the engine's exchange; a
// Guard is the same Policy compiled for a request that did not come through an HTTP route, such
// as a gRPC call that modules/grpcbites serves on its own listener. App.Guard records it, App.Check
// compiles it with the app's Providers exactly as it compiles a route's policies, and Guard.Check
// runs those steps against a view of the request made from a GuardRequest, so a Provider that
// reads a Bearer token decides a gRPC call the way it decides an HTTP request: auth has one
// spelling. A Guard decides allow or deny only: the values its Providers made are not handed on.

// Guard is a Policy, or several, compiled at Registration (App.Check) to check a request that did
// not come through an HTTP route, such as a gRPC call (ADR 0121). Make one with App.Guard. The
// zero Guard checks nothing: its Check panics, as a Guard whose app has not been checked does.
type Guard struct {
	d *guardDef
}

// guardSlot is one Provider value a Guard's policies resolve, for Guard.Resolve.
type guardSlot struct {
	slot    int
	copyT   func(dst, src unsafe.Pointer)
	copyOpt func(dst, src unsafe.Pointer)
}

// guardCompiled is the compiled plan of one Guard, stored atomically once Check succeeds.
type guardCompiled struct {
	steps []provStep
	slots map[reflect.Type]guardSlot
	avail []string
}

// guardDef is one Guard: its policies, the app, where it was made, and the steps Check compiled.
type guardDef struct {
	a        *App
	pols     []Policy
	where    string                        // the first policy's line, which a refusal names
	compiled atomic.Pointer[guardCompiled] // set by App.Check once the Guard compiled
	failed   atomic.Pointer[string]        // set by App.Check when it refused the Guard
}

// GuardRequest is what a Guard's policies and their Providers see of a request that did not come
// through an HTTP route (ADR 0121). They read it through the Request view, as on an HTTP route:
// Method, Path, Header, Cookie, Headers and Host read the fields below, RemoteAddr and ClientAddr
// read Peer, Scheme reads TLS, VerifiedChains reads VerifiedChains, RawQuery is always "", and
// SetTrace does nothing (AddLogAttrs and SetRequestID keep their values for the call).
type GuardRequest struct {
	// Method is what Request.Method answers; modules/grpcbites gives "POST", the method of every
	// gRPC call. Empty is answered as "POST".
	Method string
	// Path is what Request.Path answers; modules/grpcbites gives the full method name,
	// "/package.Service/Method".
	Path string
	// Header holds the request's headers, a name to its values, matched by Request.Header without
	// regard to case. A name that is not an HTTP token, and a value with a control character other
	// than a tab (CR, LF, NUL and DEL among them, as an HTTP request refuses them), make Check
	// return a 400 GuardError naming it, never a guess: drop such entries before (gRPC's binary
	// "-bin" metadata and its ":authority", which modules/grpcbites gives as Host). Nil is no
	// header.
	Header Header
	// Peer is the address of the connection the request came on, what RemoteAddr answers and
	// what ClientAddr starts from (it reads X-Forwarded-For only when Peer is one of
	// Options.TrustedProxies). The zero AddrPort is a peer the transport did not report.
	Peer netip.AddrPort
	// TLS says the connection was TLS the app terminated: Scheme answers "https".
	TLS bool
	// VerifiedChains is the client certificate of an mTLS connection as crypto/tls verified it,
	// what Request.VerifiedChains answers; nil on a connection without one. Give only chains
	// crypto/tls verified, never the certificates a client merely sent.
	VerifiedChains [][]*x509.Certificate
}

// GuardError is what Guard.Check returns when the request is not allowed (ADR 0121): the answer an
// HTTP route with the same policies would have given, resolved as the framework resolves a
// handler's error (a StatusError or HasStatus in the chain, then Options.ErrorMapper, else a 500),
// for a transport to translate into its own status.
type GuardError struct {
	// Status is the HTTP status of the answer: 401 for a credential absent or not good, 403 for a
	// caller who is known and not allowed, 400 for a malformed credential or a GuardRequest that
	// cannot be read, 429 from a policy that limits, 500 for an error that has no status.
	Status int
	// Message is the detail the client may read, the StatusError's Message; "" for a 500, whose
	// cause is only in Err.
	Message string
	// Code is the machine-readable code the StatusError carries (WithCode), or "".
	Code string
	// Fields are the located input errors (InvalidAt) the error held, which make Status 400; nil
	// when it held none.
	Fields []FieldError
	// Policy names the policy that said no and the line it was made on, as the access log's
	// "policy" attribute does on an HTTP route; "" when a Provider the policies need failed first.
	Policy string
	// Err is the error the policy or the Provider returned, for the server log; never for the
	// client.
	Err error
}

func (e *GuardError) Error() string {
	msg := e.Message
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("bites: guard: %d: %s", e.Status, msg)
}

// Unwrap is Err, so errors.Is(err, bites.ErrNoCredential) tells an absent credential.
func (e *GuardError) Unwrap() error { return e.Err }

// Guard returns a Guard that checks p and every policy in more, in order, each of which must
// allow, against a request that did not come through an HTTP route (ADR 0121). It is how a module
// that serves another protocol, modules/grpcbites, runs the app's policies: the same Policy values
// a Router is given, with the Providers given to the app (App.Provide; a Router's own Providers
// and middleware do not reach it).
//
// The Guard is compiled when App.Check runs, which refuses what a Guard cannot evaluate, naming
// the policy's line: a SignedURL (a Guard's request has no query), a policy or a Provider that
// reads a header, cookie or query field of its bundle (read the value with Request.Header in the
// function, or ask for a credential type), a Provider whose value changes the answer after the
// handler (a Session), and a provided type no app Provider covers. A zero Policy panics, naming
// its position, and so does a call after Check.
func (a *App) Guard(p Policy, more ...Policy) Guard {
	where := callerWhere()
	a.refuseLate("Guard", where)
	all := append([]Policy{p}, more...)
	for i, q := range all {
		if q.def == nil {
			panic(&RegistrationError{msg: fmt.Sprintf("Guard: policy %d is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey or bites.BearerToken\n\tregistered at %s", i+1, where)})
		}
	}
	d := &guardDef{a: a, pols: all, where: where}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: "app: Guard is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	a.guards = append(a.guards, d)
	return Guard{d: d}
}

// checkGuards is Check's part for the Guards: each is compiled with the app's Providers, as a
// route of a Router with no Providers of its own would be.
func (a *App) checkGuards() []*RegistrationError {
	a.mu.Lock()
	guards := a.guards
	a.mu.Unlock()
	var errs []*RegistrationError
	for _, d := range guards {
		comp, err := a.compileGuard(d)
		if err != nil {
			msg := err.Error()
			d.failed.Store(&msg)
			errs = append(errs, &RegistrationError{msg: "Guard: " + msg + "\n\tregistered at " + d.where})
			continue
		}
		d.compiled.Store(comp)
	}
	return errs
}

func (a *App) compileGuard(d *guardDef) (*guardCompiled, error) {
	opts := append([]RouteOption(nil), a.provOpts...)
	opts = append(opts, enterScope)
	for _, p := range d.pols {
		opts = append(opts, policyOption(p.def, 0))
	}
	var cfg routeConfig
	if err := applyOptions(&cfg, opts); err != nil {
		return nil, err
	}
	for _, p := range cfg.policies {
		for _, leaf := range p.def.leaves() {
			if leaf.signer != nil {
				return nil, refusalf("%s is a SignedURL, which reads the query a Guard's request does not have, so it could never allow one: check the caller with BearerToken, APIKey or a Provider of a credential", leaf.label)
			}
			if len(leaf.text) > 0 {
				return nil, refusalf("%s reads the %s field %s of its bundle, which a Guard cannot decode: ask for Request and read it with req.Header, or ask for a credential type (BearerCredential, APIKeyCredential)", leaf.label, secNames[leaf.text[0].src.kind], leaf.text[0].f.Name)
			}
		}
	}
	c := &compiler{a: a, method: "POST", inName: "the Guard", cfg: cfg}
	steps, err := c.planProviders(nil)
	if err != nil {
		return nil, err
	}
	slots := make(map[reflect.Type]guardSlot, len(c.provDefs))
	avail := make([]string, 0, len(c.provDefs))
	for i, def := range c.provDefs {
		if def.t == nil {
			continue
		}
		if len(def.text) > 0 {
			return nil, refusalf("%s (at %s) reads the %s field %s of its bundle, which a Guard cannot decode: ask for Request and read it with req.Header, or ask for a credential type (BearerCredential, APIKeyCredential)", def.verb(), def.where, secNames[def.text[0].src.kind], def.text[0].f.Name)
		}
		if def.extras != nil && def.extras.After != nil {
			return nil, refusalf("%s (at %s) is needed by the Guard and changes the answer after the handler (a cookie), which a request that did not come through an HTTP route cannot carry: check the caller with a credential (BearerToken, APIKey, a Provider of a BearerCredential)", def.verb(), def.where)
		}
		slots[def.t] = guardSlot{slot: i, copyT: def.copyT, copyOpt: def.copyOpt}
		avail = append(avail, typeLabel(def.t))
	}
	slices.Sort(avail)
	return &guardCompiled{steps: steps, slots: slots, avail: avail}, nil
}

// guardConn is what a Guard's request knows of its connection, which an HTTP request reads from
// the engine's exchange: the peer, TLS and the client's verified chains.
type guardConn struct {
	peer   netip.AddrPort
	tls    bool
	chains [][]*x509.Certificate
}

// guardOutcome is what the steps of a Guard's check leave: the request was allowed, or the error
// that refused it and the policy that returned it.
type guardOutcome struct {
	allowed bool
	err     error
	policy  string
}

// guardAllow is the tail of a Guard's steps: every policy allowed.
type guardAllow struct {
	dst  unsafe.Pointer
	slot int
	copy func(dst, src unsafe.Pointer)
}

func (g guardAllow) afterProviders(f *provFrame) {
	f.guard.allowed = true
	if g.dst != nil && f.slots[g.slot] != nil {
		g.copy(g.dst, f.slots[g.slot])
	}
}

func (g Guard) mustCompiled(verb string) (*guardDef, *guardCompiled) {
	d := g.d
	if d == nil {
		panic("bites: " + verb + " on the zero Guard, which checks nothing: make one with app.Guard(policy)")
	}
	comp := d.compiled.Load()
	if comp == nil {
		if msg := d.failed.Load(); msg != nil {
			panic("bites: " + verb + " on a Guard that app.Check refused (" + *msg + "): fix the refusal; an app whose Check fails must not serve")
		}
		panic("bites: " + verb + " before app.Check: the Guard is compiled by app.Check, which ListenAndServe, Serve and bitetest.New call; call it first (registered at " + d.where + ")")
	}
	return d, comp
}

// Check runs the Guard's policies, and the app's Providers they need, against r, and returns nil
// when every policy allows, or a *GuardError with the answer an HTTP route would have given
// (ADR 0121). ctx is the context the policies and Providers receive; when it holds no app, the
// app's logger and clock are added, so Logger(ctx) and Now(ctx) work in them.
//
// It panics for the zero Guard, before App.Check has run, and when App.Check refused this Guard:
// each is a program that would otherwise let every request through or none, and the panic says
// what to change. A Request a policy keeps past Check answers as one kept past its request does.
func (g Guard) Check(ctx context.Context, r GuardRequest) error {
	d, comp := g.mustCompiled("Guard.Check")
	return g.run(d, comp, ctx, r, guardAllow{})
}

// Resolve runs the Guard's policies, and the app's Providers they need, against r and returns the
// value of type T that the Guard's Providers resolved, so a caller (such as a gRPC handler) does
// not verify the credential a second time (ADR 0121). T must be a type provided to one of the
// Guard's policies (such as User for Authenticated[User]() or Allow(isAdmin)), or Opt[T] when the
// Guard uses AnyOf and another alternative may allow without resolving T. It panics when T is not
// a type this Guard's policies resolve, or when the Guard is zero, unchecked or refused.
func (g Guard) Resolve[T any](ctx context.Context, r GuardRequest) (T, error) {
	var zero T
	d, comp := g.mustCompiled("Guard.Resolve")
	t := reflect.TypeFor[T]()
	elem, isOpt := optElem(t)
	gs, ok := comp.slots[elem]
	if !ok {
		avail := "none"
		if len(comp.avail) > 0 {
			avail = strings.Join(comp.avail, ", ")
		}
		panic(fmt.Sprintf("bites: Guard.Resolve[%s]: the Guard's policies do not provide %s (available: %s): include a policy that depends on %s, such as bites.Authenticated[%s]()", typeLabel(t), typeLabel(elem), avail, typeLabel(elem), typeLabel(elem)))
	}
	cp := gs.copyT
	if isOpt {
		cp = gs.copyOpt
	}
	var val T
	if err := g.run(d, comp, ctx, r, guardAllow{dst: unsafe.Pointer(&val), slot: gs.slot, copy: cp}); err != nil {
		return zero, err
	}
	return val, nil
}

func (g Guard) run(d *guardDef, comp *guardCompiled, ctx context.Context, r GuardRequest, tail guardAllow) error {
	a := d.a
	headers, err := validateGuardHeaders(r.Header)
	if err != nil {
		return &GuardError{Status: 400, Message: err.Error(), Err: BadRequest("%s", err.Error())}
	}
	if serviceApp(ctx) == nil && ctxClock(ctx) == nil {
		ctx = context.WithValue(ctx, serviceAppKey{}, &a.info)
	}
	method := r.Method
	if method == "" {
		method = "POST"
	}
	// The run is the pooled one an HTTP request's middleware use, never seen by the policies: the
	// Request they get is a value whose generation ends with the call (ADR 0008).
	run := a.runs.Get().(*chainRun)
	run.guard = &guardConn{peer: r.Peer, tls: r.TLS, chains: r.VerifiedChains}
	req := Request{run: run, gen: run.gen.Load(), method: method, path: r.Path, guardHeaders: headers}
	var out guardOutcome
	func() {
		// Released even when a policy panics: a Request kept past the call is answered as one
		// whose request has ended.
		defer func() {
			run.guard = nil
			run.release()
		}()
		f := provFrame{a: a, ctx: ctx, req: &req, steps: comp.steps, tail: tail, guard: &out}
		f.runFrom(0)
	}()
	if out.allowed && out.err == nil {
		return nil
	}
	if out.err == nil {
		// A step stopped without an error: only a bundle's sections do that, and Check refuses them.
		out.err = InternalServerError("the guard stopped without an answer")
	}
	return a.guardError(out.err, out.policy)
}

// guardError resolves err as answerError does: located field errors, then the StatusError in its
// chain, then the app's error mappers, else a 500 whose cause is logged.
func (a *App) guardError(err error, policy string) *GuardError {
	ge := &GuardError{Policy: policy, Err: err}
	st := getState()
	n, lost := collectFieldErrors(&st.errs, err)
	if n > 0 && !lost {
		for _, fe := range st.errs.List {
			ge.Fields = append(ge.Fields, FieldError{Location: fe.Location, Message: fe.Message, Rule: fe.Rule})
		}
		putState(st)
		ge.Status, ge.Message = 400, "the request is not valid"
		return ge
	}
	putState(st)
	se := findStatus(err)
	if se == nil {
		se = a.mapError(err)
	}
	if se == nil || se.Status < 400 || se.Status > 599 {
		a.log.Error("bites: guard error", "err", err, "policy", policy)
		ge.Status = 500
		return ge
	}
	ge.Status, ge.Message, ge.Code = se.Status, se.Message, se.code
	if se.Status == 500 {
		ge.Message = "" // InternalServerError's text is for the log, as on an HTTP route
	}
	if se.Status >= 500 {
		a.log.Error("bites: guard error", "err", err, "status", se.Status, "policy", policy)
	}
	return ge
}

// validateGuardHeaders validates h and returns its pairs directly without re-serializing them
// into HTTP/1.1 wire lines. A name that is not a token, or a value with a control character other
// than a tab, is refused.
func validateGuardHeaders(h Header) ([]headerPair, error) {
	if len(h) == 0 {
		return nil, nil
	}
	n := 0
	for _, vs := range h {
		n += len(vs)
	}
	pairs := make([]headerPair, 0, n)
	for name, vs := range h {
		if !isToken(name) {
			return nil, fmt.Errorf("the header name %q is not an HTTP token", name)
		}
		for _, v := range vs {
			if hasControl(v) {
				return nil, fmt.Errorf("the header %s has a value with a control character: only a tab is allowed", name)
			}
			pairs = append(pairs, headerPair{name: name, value: v})
		}
	}
	return pairs, nil
}

// hasControl reports whether v has a control character other than a tab, what a header value of
// an HTTP request never carries (internal/h1).
func hasControl(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return true
		}
	}
	return false
}
