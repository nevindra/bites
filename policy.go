package bites

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
)

// Policies (ADR 0102). Every route states the policies that decide who may call it, or that
// anyone may: a route is added to a Router, and a Router comes only from App.Public or
// App.Require, so a route that states neither does not compile. A policy is a function like a
// Provider that returns no value: its dependencies are resolved from the route's Providers, so the
// User a policy reads is the one the handler gets, and the policies run after the Providers they
// need and before the Input is decoded. The policies of every Router a route's Router was made
// from and its own all run, outermost first, and each must allow; a Router can be closed further
// with Require, never opened.
//
// A Policy is made by Allow, Authenticated, APIKey, BearerToken, seal.SignedURL or AnyOf, and by
// nothing else: the zero Policy checks nothing and is refused.

// policyDef is one Policy: what it needs, what it runs, the credential it states in the API
// document, and where it was given.
type policyDef struct {
	dt     reflect.Type
	deps   []depField
	text   []textDep
	node   provNode
	run    policyRunner // what checks one request; the alternatives of an AnyOf have their own
	alts   []*policyDef // an AnyOf: its alternatives, in order, each a policy with no alternatives
	cred   *credential  // the credential the policy states in the API document, or nil
	signer any          // a seal.SignedURL: the signer whose links it checks
	label  string       // the function's name or the constructor, and where it was given: the "policy" attribute of a denial
	where  string
}

func (d *policyDef) verb() string { return "Policy (at " + d.where + ")" }

// policyEntry is a policy in force on a route, and the depth of the scope that gave it.
type policyEntry struct {
	def   *policyDef
	depth int
	seq   int64 // the order of the Require call that gave it among the app's Registration calls; 0 for a Guard's
}

// policyRunner checks one request for one policy: nil allows, an error is the answer, and
// errAnswered says the answer is already written. st holds the policy's dependencies.
type policyRunner interface {
	check(f *provFrame, st *provStep) error
}

// Allow makes the Policy of fn, given to App.Require or Router.Require (ADR 0102).
//
// fn receives what it needs as D, exactly as a Provider does: a provided type, Request, a
// credential type, or an unnamed struct of several, whose fields the route's Providers fill before
// fn runs:
//
//	func isAdmin(ctx context.Context, u User) error { ... }
//	app.Require(bites.Allow(isAdmin))
//
// A nil error allows the request; an error is the answer, and nothing after it runs (the Input is
// not decoded, the handler is not called). Return bites.Forbidden for a caller who is known and
// not allowed; a caller who is not signed in is answered 401 by the Provider the policy depends
// on. A policy never reads the path itself: a check about the object the path names (an Org of
// /orgs/{org}) asks for the type a Provider of that Router made from it, as in Group and Provide,
// so every route under the Router is decided the same way. A check that needs a resource only one
// route loads (the owner of a post) is not a policy: the handler returns Forbidden once it has
// loaded the post. A nil fn, and a D that is not one of the forms a dependency takes, panic here.
func Allow[D any](fn func(ctx context.Context, d D) error) Policy {
	where := callerWhere()
	def, err := newPolicy(fn, where)
	if err != nil {
		panic(policyFailure("Allow", err, where))
	}
	return Policy{opt: policyOption(def), where: where}
}

// Authenticated makes the Policy that allows a request when the Provider of T answers, and answers
// what the Provider answers when it does not: the 401 of a credential that is absent or not good
// (ADR 0102). It states "signed in" without a function of its own:
//
//	signedIn := app.Require(bites.Authenticated[User]())
//
// The Provider of T runs before the policy, so the User the route's handler asks for is the one
// that was checked. T is one provided type; a type nothing provides is refused when the app is
// checked. It panics when T is not a provided type, since such a policy would let through a
// request with no good credential: an Opt (absent is not refused), Request, a credential type
// (nothing verifies it) and an unnamed struct, struct{} and a bundle of several among them
// (give Require one Authenticated for each type).
func Authenticated[T any]() Policy {
	where := callerWhere()
	if why := notAuthenticated(reflect.TypeFor[T]()); why != "" {
		panic(refusePolicy("Authenticated", where, "%s", why))
	}
	fn := func(context.Context, T) error { return nil }
	def, err := newPolicy(fn, where)
	if err != nil {
		panic(policyFailure("Authenticated", err, where))
	}
	def.label = "bites.Authenticated[" + typeLabel(reflect.TypeFor[T]()) + "] (at " + where + ")"
	return Policy{opt: policyOption(def), where: where}
}

// notAuthenticated says why Authenticated[T] cannot be made for t, or "" when it can. Each of
// these is a dependency that no Provider has to answer well for, so a policy of it would allow a
// caller who proved nothing (ADR 0102).
func notAuthenticated(t reflect.Type) string {
	const name = "name the type a Provider makes of the caller, as bites.Authenticated[User]()"
	switch kind, elem, _, _ := wire.PresenceOf(t); {
	case kind == wire.Optional && (elem == requestType || elem == bearerType || elem == basicType || elem == apiKeyType):
		return notAuthenticated(elem)
	case kind == wire.Optional:
		return fmt.Sprintf("T is Opt[%s], which is absent, not refused, without a credential, so every request would pass: write bites.Authenticated[%s]()", typeLabel(elem), typeLabel(elem))
	case kind != wire.None:
		return fmt.Sprintf("T is %s, which no Provider makes: %s", typeLabel(t), name)
	case t == requestType || (t.Kind() == reflect.Pointer && t.Elem() == requestType):
		return "T is Request, the request view, which is always there, so every request would pass: " + name + ", or check the request in bites.Allow"
	case t == bearerType || t == basicType || t == apiKeyType:
		return fmt.Sprintf("T is %s, which is read from the request and verified by nobody, so any value would pass: %s, or compare a shared secret with bites.BearerToken or bites.APIKey", typeLabel(t), name)
	case t.Kind() == reflect.Struct && t.Name() == "" && t.NumField() == 0:
		return "T is struct {}, which needs nothing, so every request would pass: " + name + ", or use app.Public() if anyone may call the routes"
	case t.Kind() == reflect.Struct && t.Name() == "":
		return "T is an unnamed struct, which is a bundle and not a provided type: give Require one policy for each type, as app.Require(bites.Authenticated[User](), bites.Authenticated[Tenant]()), or write the check with bites.Allow"
	}
	return ""
}

// newPolicy checks what can be checked about fn without a route: that it exists and that its
// dependencies are one of the forms a dependency takes.
func newPolicy[D any](fn func(context.Context, D) error, where string) (*policyDef, error) {
	if fn == nil {
		return nil, refusalf("the policy is nil: give the function that decides who may call the route, or use app.Public() if anyone may")
	}
	def := &policyDef{where: where, dt: reflect.TypeFor[D]()}
	deps, text, err := readDeps("Allow", "policy", def.dt, nil, false)
	if err != nil {
		return nil, err
	}
	def.deps, def.text = deps, text
	def.label = funcName(fn) + " (at " + where + ")"
	node := &policyNode[D]{fn: fn, def: def}
	def.node, def.run = node, node
	return def, nil
}

// funcName is the name of fn's code with its import path dropped, "main.isAdmin" or
// "users.Routes.func1": what an agent reading a log searches the source for.
func funcName(fn any) string {
	f := runtime.FuncForPC(reflect.ValueOf(fn).Pointer())
	if f == nil {
		return "policy"
	}
	name := f.Name()
	return name[strings.LastIndexByte(name, '/')+1:]
}

// policyOption is the RouteOption of a Policy: applied in order from the outermost scope inward,
// it adds the policy to the route's list, refusing it in a scope that states Public.
func policyOption(def *policyDef) RouteOption {
	return func(c *routeConfig) {
		if c.public != "" && c.publicDepth == c.depth {
			c.refuse("Policy: this scope also states Public (at %s); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean", c.public)
			return
		}
		if s, optional := def.signerOf(); s != nil {
			if c.signer != nil && c.signer != s {
				c.refuse("SignedURL: a route is checked by one Signer, and another SignedURL (a Router above may have given one) names a different one: keep one, and give its Signer the old key as a second key to rotate")
				return
			}
			if c.signer == nil {
				c.signerOptional = optional
			} else {
				c.signerOptional = c.signerOptional && optional
			}
			c.signer = s
		}
		c.policies = append(c.policies[:len(c.policies):len(c.policies)], policyEntry{def: def, depth: c.depth})
	}
}

// definition is the policyDef of p, read back from the option it makes: the one place a Policy
// is opened, by AnyOf.
func (p Policy) definition() *policyDef {
	var c routeConfig
	if p.opt != nil {
		p.opt(&c)
	}
	if len(c.policies) != 1 {
		return nil
	}
	return c.policies[0].def
}

// signerOf is the Signer a SignedURL among the policy's alternatives checks, and whether a request
// may pass without its signature (it is one alternative of an AnyOf).
func (d *policyDef) signerOf() (any, bool) {
	if d.alts == nil {
		return d.signer, false
	}
	for _, a := range d.alts {
		if a.signer != nil {
			return a.signer, true
		}
	}
	return nil, false
}

// publicOption is the RouteOption of App.Public. Nothing can put a policy around it, since only
// App.Public makes one and a Router has no Public, so it cannot be refused.
func publicOption(where string) RouteOption {
	return func(c *routeConfig) {
		c.public, c.publicDepth = where, c.depth
	}
}

// statesPolicy is the refusal of a route that states neither a Policy nor Public (ADR 0102). how
// says where the declaration goes for this kind of route.
func (c *routeConfig) statesPolicy(how string) error {
	if len(c.policies) > 0 || c.public != "" {
		return nil
	}
	return refusalf("the route states no policy: %s", how)
}

// The text of the refusal for each kind of route.
const (
	howRoute   = "add it to a Router from app.Require(policy) to say who may call it, or from app.Public() if anyone may"
	howBuiltin = howRoute
)

// policyNode runs one policy, made by Allow, as a step of the route's Providers (provide.go): its
// dependencies come from the steps before it, and its error is the answer.
type policyNode[D any] struct {
	fn  func(context.Context, D) error
	def *policyDef
}

func (p *policyNode[D]) check(f *provFrame, st *provStep) error {
	var d D
	dp := noescapeP(unsafe.Pointer(&d))
	if (st.header != nil || st.cookie != nil || st.query != nil) && !decodeProviderSections(f, st, dp) {
		return errAnswered
	}
	if err := f.fillDeps(st, dp); err != nil {
		return err
	}
	return p.fn(f.ctx, *(*D)(dp))
}

func (p *policyNode[D]) run(f *provFrame, k int) { runPolicy(f, k, p, p.def.label) }

// runPolicy is the step of a single policy: check, answer a refusal, or go on.
func runPolicy(f *provFrame, k int, r policyRunner, label string) {
	if err := r.check(f, &f.steps[k]); err != nil {
		if err != errAnswered {
			// Which policy said no is told to the access log, not to the client (ADR 0102).
			f.req.AddLogAttrs(slog.String("policy", label))
			f.answer(err, label)
		}
		return
	}
	f.next(k)
}

// requestPolicy is a policy the framework makes that reads the request view only: APIKey,
// BearerToken, seal.SignedURL.
type requestPolicy struct {
	fn  func(f *provFrame, req Request) error
	def *policyDef
}

func (p *requestPolicy) check(f *provFrame, st *provStep) error { return p.fn(f, *f.req) }
func (p *requestPolicy) run(f *provFrame, k int)                { runPolicy(f, k, p, p.def.label) }

func newRequestPolicy(label, where string, cred *credential, signer any, fn func(f *provFrame, req Request) error) Policy {
	def := &policyDef{where: where, dt: requestType, deps: []depField{{t: requestType, req: true}}, cred: cred, signer: signer, label: label + " (at " + where + ")"}
	node := &requestPolicy{fn: fn, def: def}
	def.node, def.run = node, node
	return Policy{opt: policyOption(def), where: where}
}

// APIKey makes the Policy that allows a request whose header called header holds key, and answers
// 401 otherwise (ADR 0054). It is for a shared secret between the app and one caller, a job runner
// or a partner; keys that belong to many callers are looked up by a Provider that asks for an
// APIKeyCredential.
//
//	keyed := app.Require(bites.APIKey("X-API-Key", settings.APIKey))
//
// The key is compared in constant time, over hashes of both, so the comparison reveals nothing of
// the key's length or content. A request without the header is a 401 that wraps ErrNoCredential,
// with WWW-Authenticate: APIKey realm="api", header="X-API-Key"; one with a different key is a 401
// with the same challenge; the header twice is a 400. A key in the query is not read. The API
// document states an apiKey scheme on the route. To rotate a key without downtime, give the new
// key and the old one, bites.APIKey("X-API-Key", next, previous), and drop the old one once the
// caller sends the new: a request is allowed when its key equals any of them, and every one is
// compared, so the time taken does not say which. It panics when a key is empty (an unset
// setting, which would otherwise be a key anyone could guess), when a key has a byte no header
// value carries (a control character such as a newline, or a space or tab at its start or end),
// since no request could match it, and when header is not a header name or is Authorization or
// Cookie (use BearerToken for a token in Authorization). A space or tab inside a key is carried.
func APIKey(header string, key Secret, more ...Secret) Policy {
	where := callerWhere()
	switch {
	case !isToken(header):
		panic(refusePolicy("APIKey", where, "the header %q is not an HTTP header name: write a name such as X-API-Key", header))
	case strings.EqualFold(header, "Authorization") || strings.EqualFold(header, "Cookie"):
		panic(refusePolicy("APIKey", where, "the header is %s, whose value is not a bare key: use bites.BearerToken for a token in Authorization, or a header of the key's own (X-API-Key)", header))
	}
	want := hashSecrets("APIKey", where, "key", key, more)
	for i, s := range append([]Secret{key}, more...) {
		if !isHeaderValue(s.Reveal()) {
			panic(refusePolicy("APIKey", where, "the key%s has a character no header value can carry, so no request could match it: a control character, or a space or tab at its start or end; look for a trailing newline in the environment variable or secret file it is read from", whichSecret(i)))
		}
	}
	spec := &credSpec{kind: credAPIKey, in: "header", name: header}
	return newRequestPolicy("bites.APIKey", where, spec.credential(), nil, func(f *provFrame, req Request) error {
		v, n := req.uniqueHeader(header)
		switch {
		case n > 1:
			_, _, bad := spec.challenge(f.a)
			return malformedCredential("the request has more than one "+header+" header", bad)
		case v == "":
			return spec.absentError(f.a)
		}
		// v is read, never written: viewed as bytes without the copy a conversion makes.
		got := sha256.Sum256(unsafe.Slice(unsafe.StringData(v), len(v)))
		if !matchesAny(got, want) {
			absentChallenge, _, _ := spec.challenge(f.a)
			return (&StatusError{Status: 401, Message: "the API key is not valid", code: codeUnauthorized}).withChallenge(absentChallenge)
		}
		return nil
	})
}

// hashSecrets is the SHA-256 of each secret of an APIKey or a BearerToken, which panics, naming
// where, for an empty one: an unset setting would be a secret anyone can send.
func hashSecrets(fn, where, noun string, first Secret, more []Secret) [][sha256.Size]byte {
	out := make([][sha256.Size]byte, 0, 1+len(more))
	for i, s := range append([]Secret{first}, more...) {
		if s.Reveal() == "" {
			panic(refusePolicy(fn, where, "the %s%s is empty, which would be a %s anyone can send (an unset setting): give the Secret the application keeps outside its source", noun, whichSecret(i), noun))
		}
		out = append(out, sha256.Sum256([]byte(s.Reveal())))
	}
	return out
}

// whichSecret names the i-th secret of a policy that takes several, and is empty for the first.
func whichSecret(i int) string {
	if i == 0 {
		return ""
	}
	return fmt.Sprintf(" (the %d of those given)", i+1)
}

// isHeaderValue reports whether a request header can hold s: the engine refuses a control byte
// other than a tab (RFC 9110 field-value) and takes the space and tab off both ends.
func isHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return s == strings.Trim(s, " \t")
}

// matchesAny reports whether got is one of want. Every hash is compared, so the time does not
// say which one matched.
func matchesAny(got [sha256.Size]byte, want [][sha256.Size]byte) bool {
	ok := 0
	for i := range want {
		ok |= subtle.ConstantTimeCompare(got[:], want[i][:])
	}
	return ok == 1
}

// BearerToken makes the Policy that allows a request whose Authorization header is Bearer token,
// and answers 401 otherwise (ADR 0054). It is for a shared secret between the app and one caller;
// a token that belongs to a user is a BearerCredential a Provider verifies.
//
//	withToken := app.Require(bites.BearerToken(settings.Token))
//
// The token is compared in constant time, over hashes. A request with no Bearer token is a 401 that
// wraps ErrNoCredential, with WWW-Authenticate: Bearer realm="api"; a different token is a 401 with
// error="invalid_token"; a malformed Authorization header is a 400. The API document states an
// http bearer scheme on the route. To rotate a token without downtime, give the new one and the
// old one, bites.BearerToken(next, previous), and drop the old one once the caller sends the new:
// a request is allowed when its token equals any of them. It panics when a token is empty, or has
// a character no Bearer token carries (a space, a quote, a trailing newline): no request could
// match it. A Bearer token is letters, digits and -._~+/ with any number of = at the end.
func BearerToken(token Secret, more ...Secret) Policy {
	where := callerWhere()
	want := hashSecrets("BearerToken", where, "token", token, more)
	for i, s := range append([]Secret{token}, more...) {
		if !isB64Token(s.Reveal()) {
			panic(refusePolicy("BearerToken", where, "the token%s has a character a Bearer token cannot carry, so no request could match it: a token is letters, digits and -._~+/ with = at the end; look for a space, a quote or a trailing newline in the setting, or encode the secret with base64", whichSecret(i)))
		}
	}
	spec := &credSpec{kind: credBearer}
	return newRequestPolicy("bites.BearerToken", where, spec.credential(), nil, func(f *provFrame, req Request) error {
		v, n := req.uniqueHeader("Authorization")
		if n > 1 {
			_, _, bad := spec.challenge(f.a)
			return malformedCredential("the request has more than one Authorization header", bad)
		}
		rest, ok := cutScheme(v, "Bearer")
		if !ok {
			return spec.absentError(f.a)
		}
		if !isB64Token(rest) {
			_, _, bad := spec.challenge(f.a)
			return malformedCredential("the Bearer token is malformed", bad)
		}
		got := sha256.Sum256(unsafe.Slice(unsafe.StringData(rest), len(rest)))
		if !matchesAny(got, want) {
			_, invalid, _ := spec.challenge(f.a)
			return (&StatusError{Status: 401, Message: "the Bearer token is not valid", code: codeUnauthorized}).withChallenge(invalid)
		}
		return nil
	})
}

// withChallenge is e with the WWW-Authenticate challenge, when there is one.
func (e *StatusError) withChallenge(challenge string) *StatusError {
	if challenge == "" {
		return e
	}
	return e.WithHeader("WWW-Authenticate", challenge)
}

// AnyOf makes the Policy that allows a request when one of its policies does, trying them in the
// order given (ADR 0102):
//
//	app.Require(bites.AnyOf(seal.SignedURL(signer), bites.BearerToken(token)))
//
// A policy whose credential is absent, an error that wraps ErrNoCredential, passes to the next. Any
// other refusal is the answer at once: a signature that is present and wrong is a 403 and never
// falls back to the token, and a token that is present and wrong is a 401. When every policy finds
// its credential absent, the answer is the first one's 401, which carries the challenges of the
// others. The Providers the policies need run before the AnyOf, and one that only an AnyOf needs
// is answered by the AnyOf: a failure of it that wraps ErrNoCredential passes to the next policy.
//
// The API document lists each policy's credential as an alternative of the route's security. It
// panics when fewer than two policies are given, a policy is the zero Policy, two policies read the
// same credential (the second would never run), or two name different Signers.
func AnyOf(p Policy, more ...Policy) Policy {
	where := callerWhere()
	if len(more) == 0 {
		panic(refusePolicy("AnyOf", where, "it chooses among two policies or more, and one is given: give a single policy to Require directly"))
	}
	var leaves []*policyDef
	for i, q := range append([]Policy{p}, more...) {
		d := q.definition()
		if d == nil {
			panic(refusePolicy("AnyOf", where, "policy %d is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey, bites.BearerToken or seal.SignedURL", i+1))
		}
		for _, leaf := range d.leaves() {
			for _, prev := range leaves {
				if leaf.cred != nil && prev.cred != nil && leaf.cred.place() == prev.cred.place() {
					panic(refusePolicy("AnyOf", where, "policy %d reads %s, as an earlier one does, so it would never run: keep one of the two", i+1, leaf.cred.place()))
				}
				if leaf.signer != nil && prev.signer != nil && leaf.signer != prev.signer {
					panic(refusePolicy("AnyOf", where, "policy %d is a SignedURL of another Signer than an earlier one: a route is checked by one Signer, so give it the old key as a second key to rotate", i+1))
				}
			}
			leaves = append(leaves, leaf)
		}
	}
	def := &policyDef{where: where, alts: leaves, label: "bites.AnyOf (at " + where + ")"}
	node := &anyOfNode{def: def}
	def.node = node
	return Policy{opt: policyOption(def), where: where}
}

// policyFailure is the panic value of a policy constructor whose function was refused: the
// message already names the constructor when readDeps wrote it.
func policyFailure(fn string, err error, where string) *RegistrationError {
	if strings.HasPrefix(err.Error(), fn+": ") {
		return &RegistrationError{msg: err.Error() + "\n\tregistered at " + where}
	}
	return registrationFailure(fn, err, where)
}

// refusePolicy is the panic value of a constructor of a Policy that was given what cannot work.
func refusePolicy(fn, where, format string, args ...any) *RegistrationError {
	return registrationFailure(fn, refusalf(format, args...), where)
}

// anyOfNode runs the alternatives of an AnyOf in order as one step: each alternative's own
// dependencies are in the step's alts.
type anyOfNode struct {
	def *policyDef
}

func (n *anyOfNode) run(f *provFrame, k int) {
	st := &f.steps[k]
	var first error
	var challenges []string
	for i, leaf := range n.def.alts {
		err := leaf.run.check(f, &st.alts[i])
		if err == nil {
			f.next(k)
			return
		}
		if err == errAnswered {
			return
		}
		if !errors.Is(err, ErrNoCredential) {
			f.req.AddLogAttrs(slog.String("policy", leaf.label))
			f.answer(err, leaf.label)
			return
		}
		if first == nil {
			first = err
		}
		if se := findStatus(err); se != nil {
			for _, h := range se.headers {
				if foldEq(h.name, "WWW-Authenticate") {
					challenges = append(challenges, h.value)
				}
			}
		}
	}
	f.req.AddLogAttrs(slog.String("policy", n.def.alts[0].label))
	f.answer(withChallenges(first, challenges), n.def.alts[0].label)
}

// withChallenges gives the 401 err every challenge in challenges it does not carry already,
// whatever the type of err: the framework's own, a Provider's wrapped one or a HasStatus.
func withChallenges(err error, challenges []string) error {
	se := findStatus(err)
	if se == nil || se.Status != 401 {
		return err
	}
	out := se
	for _, c := range challenges {
		have := false
		for _, h := range out.headers {
			if foldEq(h.name, "WWW-Authenticate") && h.value == c {
				have = true
			}
		}
		if !have {
			out = out.WithHeader("WWW-Authenticate", c)
		}
	}
	if out == se {
		return err
	}
	return restated(out, err)
}

// guardTail is the rest of a route that has no Input (Static, OpenAPI, ServeMetrics) once its
// policies have allowed the request.
type guardTail struct {
	serve func(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request)
}

func (t *guardTail) afterProviders(f *provFrame) { t.serve(f.a, f.ex, f.ps, f.ctx, f.req) }

// guard makes rt run the policies of cfg, and the Providers they need, before its serve, for a
// route with no Input. It is called with the Registration lock held, after rt.serve is set; a
// public route is left as it is and costs nothing more.
func (a *App) guard(rt *route, cfg *routeConfig, label string, browserOpened bool, params []string) error {
	c := &compiler{a: a, method: "GET", inName: label, params: params, cfg: *cfg, browserOpened: browserOpened}
	steps, err := c.planProviders(nil)
	if err != nil || steps == nil {
		return err
	}
	tail := &guardTail{serve: rt.serve}
	rt.serve = func(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request) {
		f := provFrame{a: a, ex: ex, ps: ps, ctx: ctx, req: req, steps: steps, tail: tail}
		steps[0].node.run(noescape(&f), 0)
	}
	rt.chain = true
	return nil
}
