package bites

import (
	"encoding/base64"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"github.com/nevindra/bites/internal/contract"
	"github.com/nevindra/bites/internal/wire"
)

// Credentials (ADR 0054). A credential is a type a Provider or a policy asks for in its
// dependencies: BearerCredential, BasicCredential, or APIKeyCredential on a field that names the
// header or the cookie it is read from. The framework reads the credential out of the request and
// answers a missing or malformed one; the application's Provider decides whether the credential
// is good, and what value it stands for. The API document states the scheme on every route that
// asks for one, with its 401.

// ErrNoCredential is wrapped by the error of a Provider or a policy whose request carries no
// credential of the kind it reads: the 401 of a BearerCredential, a BasicCredential or an
// APIKeyCredential that is absent, of APIKey and BearerToken, of seal.SignedURL, and of the Provider of
// T that session.Sessions registers when the session holds no T. Find it with errors.Is. Each of those 401s
// carries the code "unauthorized", as does one a credential's Provider returns with no code of its
// own; a code the Provider gave is kept.
//
// It is what makes "absent" different from "bad". A field Opt[T] of an Input or a bundle is absent
// when the Provider of T answers an error that wraps it, and AnyOf passes to its next policy on
// it; any other error, a credential that is present and not good among them, is the answer at
// once. A Provider of the application's that finds no credential says so with
//
//	return User{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
//
// which answers 401 as Unauthorized does and is found as absent by whoever asks for the User. When
// that Provider asks for a credential, its 401 gets the challenge of an absent one.
var ErrNoCredential = errors.New("bites: the request carries no credential")

// BearerCredential is the token of an Authorization: Bearer header (RFC 6750), read by the
// framework for a Provider or a policy that asks for it in its dependencies:
//
//	app.Provide(func(ctx context.Context, tok bites.BearerCredential) (User, error) { ... })
//
// The scheme is matched without regard to case and the token must be a b64token. A request with no
// Authorization header, or one of another scheme, is a 401 that wraps ErrNoCredential and carries
// WWW-Authenticate: Bearer realm="api"; a malformed one (no token, a character a token cannot have,
// the header twice) is a 400 with error="invalid_request". The Provider that asked for it returns
// an error for a token that is not good: a 401 it returns gets the challenge with
// error="invalid_token", a *StatusError of another status is the answer as it is, and any other
// error is a 500, so an outage never tells every client its token is wrong. A JWT is verified by
// the Provider: the framework parses no token. The token is a substring of the request's own
// copy of the head (ADR 0022); never log it. A Provider that asks for it documents an http bearer
// scheme on the routes that use it. The zero value is an empty token, which no request produces.
type BearerCredential string

// BasicCredential is the user-id and password of an Authorization: Basic header (RFC 7617), read
// by the framework for a Provider or a policy that asks for it in its dependencies. A request with
// none is a 401 that wraps ErrNoCredential and carries WWW-Authenticate: Basic realm="api",
// charset="UTF-8"; credentials that are not base64, have no colon or are not UTF-8 are a 400. The
// Provider compares the password: compare a hash with crypto/subtle.ConstantTimeCompare, never
// with ==. The decoded strings are in the request's slab, never in a pooled buffer (ADR 0008), and
// are never logged. Basic auth sends the password with every request, so serve it only over TLS.
type BasicCredential struct {
	// User is the user-id, which has no colon.
	User string
	// Password is the password, which may have colons.
	Password string
}

// APIKeyCredential is the value of a header or a cookie that a Provider's or a policy's
// dependencies name with a tag, read by the framework:
//
//	app.Provide(func(ctx context.Context, d struct {
//		Key bites.APIKeyCredential `header:"X-API-Key"`
//	}) (Client, error) { ... })
//
// A request without the header or the cookie, or with it empty, is a 401 that wraps
// ErrNoCredential (with WWW-Authenticate: APIKey realm="api", header="X-API-Key" for a header,
// since RFC 9110 asks a 401 for a challenge and no scheme for API keys is registered); the header
// twice, or a key with a space or a control character, is a 400. A key in the query is not read:
// a query is written in access logs and browser histories, and neither is one in the path. A key is looked up by the Provider,
// best by a hash of it (SHA-256 of a long random key), so the stored keys are not secrets and
// nothing compares a secret byte by byte. The tag is required: a field of this type with none is
// refused.
type APIKeyCredential string

// codeUnauthorized is the "code" of every 401 the framework makes itself: a credential that is
// absent, one that is not valid, a session that ended. A client branches on it, and the Provider
// of an application writes it with WithCode("unauthorized") to answer the same.
const codeUnauthorized = "unauthorized"

const (
	defaultRealm        = "api"
	defaultAPIKeyHeader = "X-API-Key"
)

// credKind says which credential a credSpec reads.
type credKind uint8

const (
	credBearer credKind = iota + 1
	credBasic
	credAPIKey
)

// credSpec is a credential a dependency reads from the request: its kind, and for an API key the
// header or cookie it is in.
type credSpec struct {
	kind     credKind
	in, name string // an API key: "header" or "cookie", and the header's or the cookie's name
	opt      bool   // the field is an Opt of the credential

	cached atomic.Pointer[challengeSet] // the challenges for the realm last asked for
}

func (s *credSpec) fillIn(opt bool) { s.opt = opt }

// apiKeySpec is the credSpec of an APIKeyCredential field with the given source tag.
func apiKeySpec(verb, field string, src sourceTag) (*credSpec, error) {
	s := &credSpec{kind: credAPIKey, name: src.name}
	switch src.kind {
	case secHeader:
		s.in = "header"
		if strings.EqualFold(s.name, "Authorization") || strings.EqualFold(s.name, "Cookie") {
			return nil, refusalf("%s: the dependency %s reads the header %s, whose value is not a bare key: ask for BearerCredential for a token in Authorization, or name a header of the key's own (X-API-Key)", verb, field, s.name)
		}
	case secCookie:
		s.in = "cookie"
	}
	if src.comma {
		return nil, refusalf("%s: the dependency %s is an APIKeyCredential, which holds one value: drop ,comma", verb, field)
	}
	return s, nil
}

// credential is where a request carries one kind of credential, as the API document states it
// (ADR 0069): an HTTP auth scheme in Authorization, or an API key in a header or a cookie.
type credential struct {
	typ          string // "http" or "apiKey"
	scheme       string // http: the auth scheme, in lower case
	in, name     string // apiKey: "header" or "cookie", and the header's or the cookie's name
	bearerFormat string
	description  string
}

// credential is the document's entry for the credential s reads.
func (s *credSpec) credential() *credential {
	switch s.kind {
	case credBearer:
		return &credential{typ: "http", scheme: "bearer"}
	case credBasic:
		return &credential{typ: "http", scheme: "basic"}
	}
	return &credential{typ: "apiKey", in: s.in, name: s.name}
}

// schemeCredential is the credential a Provider's ProviderExtras.Scheme states.
func schemeCredential(s *contract.Scheme) *credential {
	if s.Type == "http" {
		return &credential{typ: "http", scheme: s.HTTPScheme, description: s.Description}
	}
	return &credential{typ: "apiKey", in: s.In, name: s.Name, description: s.Description}
}

// place names where the credential is sent: two alternatives of AnyOf with one place would never
// both run.
func (c *credential) place() string {
	switch c.typ {
	case "http":
		return "the " + c.scheme + " scheme of Authorization"
	case "apiKey":
		if c.in == "cookie" {
			return "the cookie " + c.name
		}
		return "the header " + strings.ToLower(c.name)
	}
	return "a client certificate"
}

// object is the credential's entry in components.securitySchemes.
func (c *credential) object() map[string]any {
	o := map[string]any{"type": c.typ}
	switch c.typ {
	case "http":
		o["scheme"] = c.scheme
		if c.bearerFormat != "" {
			o["bearerFormat"] = c.bearerFormat
		}
	case "apiKey":
		o["in"], o["name"] = c.in, c.name
	}
	if c.description != "" {
		o["description"] = c.description
	}
	return o
}

// authDoc is the credentials a route asks for, as the API document states them: each alternative
// is a set of credentials that together let a request through, and an alternative with none is "no
// credential needed". The alternatives of a route are the product of what each thing it runs
// asks for, and the union of what an AnyOf or an Opt offers.
type authDoc struct {
	alts []authAlt
}

// authAlt is one way through: every credential in it is sent.
type authAlt struct {
	creds []*credential
}

// noAuth asks for nothing: the identity of times and the alternative an Opt adds.
func noAuth() authDoc { return authDoc{alts: []authAlt{{}}} }

func oneCred(c *credential) authDoc { return authDoc{alts: []authAlt{{creds: []*credential{c}}}} }

// times is the credentials of both d and o: every alternative of d with every one of o.
func (d authDoc) times(o authDoc) authDoc {
	var out authDoc
	for _, a := range d.alts {
		for _, b := range o.alts {
			out.alts = append(out.alts, authAlt{creds: append(slices.Clone(a.creds), b.creds...)})
		}
	}
	return out
}

// or is the credentials of d or of o: the alternatives of both.
func (d authDoc) or(o authDoc) authDoc {
	return authDoc{alts: append(slices.Clone(d.alts), o.alts...)}
}

// secured reports whether any alternative names a credential.
func (d authDoc) secured() bool {
	for _, a := range d.alts {
		if len(a.creds) > 0 {
			return true
		}
	}
	return false
}

// addAuthDoc states, for the API document, the credentials the route asks for through its Input's
// Providers and its policies: one entry that carries the whole requirement, which the document's
// security reads like a Provider's. It adds nothing for a route that asks for no credential.
func (c *compiler) addAuthDoc(fields []providedField, order []*providerDef, slot map[reflect.Type]int) {
	type memoKey struct {
		def      *providerDef
		inPolicy bool
	}
	memo := map[memoKey]authDoc{}
	var ofDef func(def *providerDef, inPolicy bool) authDoc
	ofDeps := func(deps []depField, inPolicy bool) authDoc {
		d := noAuth()
		for _, dep := range deps {
			var x authDoc
			switch {
			case dep.req:
				continue
			case dep.cred != nil:
				x = oneCred(dep.cred.credential())
			default:
				x = ofDef(c.providerOf(dep.t), inPolicy)
			}
			if dep.opt {
				x = x.or(noAuth())
			}
			d = d.times(x)
		}
		return d
	}
	ofDef = func(def *providerDef, inPolicy bool) authDoc {
		key := memoKey{def: def, inPolicy: inPolicy}
		if d, ok := memo[key]; ok {
			return d
		}
		d := ofDeps(def.deps, inPolicy)
		if def.scheme != nil {
			d = d.times(oneCred(def.scheme))
		} else if inPolicy && def.policyScheme != nil {
			d = d.times(oneCred(def.policyScheme))
		}
		memo[key] = d
		return d
	}
	total := noAuth()
	for _, f := range fields {
		t, isOpt := optElem(f.t)
		x := ofDef(c.providerOf(t), false)
		if isOpt {
			x = x.or(noAuth())
		}
		total = total.times(x)
	}
	for _, p := range c.cfg.policies {
		var pd authDoc
		for i, leaf := range p.def.leaves() {
			ld := ofDeps(leaf.deps, true)
			if leaf.cred != nil {
				ld = ld.times(oneCred(leaf.cred))
			}
			if i == 0 {
				pd = ld
			} else {
				pd = pd.or(ld)
			}
		}
		total = total.times(pd)
	}
	if total.secured() {
		c.provDefs = append(slices.Clone(c.provDefs), &providerDef{auth: &total})
	}
}

// optElem is the element of an Opt type, and whether t is one.
func optElem(t reflect.Type) (reflect.Type, bool) {
	if k, e, _, _ := wire.PresenceOf(t); k == wire.Optional {
		return e, true
	}
	return t, false
}

// realm is the realm of the WWW-Authenticate challenge: Options.AuthRealm, or the title of the
// app's API document, or "api". It is a quoted string, so a title is cleaned of what a quoted
// string cannot carry.
func (a *App) realm() string {
	r := a.authRealm
	if r == "" && a.docInfo != nil {
		r = a.docInfo.Title
	}
	if r == "" {
		return defaultRealm
	}
	return strings.Map(func(c rune) rune {
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return '_'
		}
		return c
	}, r)
}

// checkRealm refuses a realm a quoted string cannot carry. It is the check Options.AuthRealm
// makes in New, and returns the sentence of the refusal or "".
func checkRealm(r string) string {
	for i := 0; i < len(r); i++ {
		if c := r[i]; c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return "the realm " + `"` + r + `"` + " has a character a quoted realm cannot carry: use printable ASCII without a double quote or a backslash"
		}
	}
	return ""
}

// credentialError is the 401 of an absent credential: a *StatusError for the answer and
// ErrNoCredential for whoever asks whether the credential was absent.
type credentialError struct {
	se   *StatusError
	errs []error // se and ErrNoCredential, made once: Unwrap is called by every errors.Is
}

func newCredentialError(se *StatusError) *credentialError {
	return &credentialError{se: se, errs: []error{se, ErrNoCredential}}
}

func (e *credentialError) Error() string   { return e.se.Error() }
func (e *credentialError) Unwrap() []error { return e.errs }

// restatedError is an error whose 401 the framework completed with a challenge or a code. The
// answer is the completed *StatusError, found first; the error as it was returned stays in the
// chain, so errors.Is still finds ErrNoCredential and whatever else it wraps.
type restatedError struct{ errs [2]error }

func restated(se *StatusError, cause error) error {
	return &restatedError{errs: [2]error{se, cause}}
}

func (e *restatedError) Error() string   { return e.errs[1].Error() }
func (e *restatedError) Unwrap() []error { return e.errs[:] }

// absent is the 401 of a request that carries no credential of the kind, with the challenge when
// there is one.
func absent(detail, challenge string) error {
	se := &StatusError{Status: 401, Message: detail, code: codeUnauthorized}
	if challenge != "" {
		se = se.WithHeader("WWW-Authenticate", challenge)
	}
	return newCredentialError(se)
}

// malformed is the 400 for a credential that cannot be read.
func malformedCredential(detail, challenge string) error {
	se := &StatusError{Status: 400, Message: detail}
	if challenge != "" {
		se = se.WithHeader("WWW-Authenticate", challenge)
	}
	return se
}

func (e *StatusError) hasHeader(name string) bool {
	for _, h := range e.headers {
		if foldEq(h.name, name) {
			return true
		}
	}
	return false
}

// challenge is the WWW-Authenticate value of a request with no credential of this kind; invalid
// is the value for a credential that was not good, and bad the value for one that cannot be read.
//
// The three strings are made once for a realm and kept, so a request that reads its credential
// well, which asks for them, allocates nothing.
func (s *credSpec) challengeSetFor(a *App) *challengeSet {
	realm := a.realm()
	if c := s.cached.Load(); c != nil && c.realm == realm {
		return c
	}
	q := `realm="` + realm + `"`
	c := &challengeSet{realm: realm}
	switch {
	case s.kind == credBearer:
		c.absent, c.invalid, c.bad = "Bearer "+q, "Bearer "+q+`, error="invalid_token"`, "Bearer "+q+`, error="invalid_request"`
	case s.kind == credBasic:
		c.absent = "Basic " + q + `, charset="UTF-8"`
		c.invalid = c.absent
	case s.in == "cookie":
	default:
		c.absent = "APIKey " + q + `, header="` + s.name + `"`
		c.invalid = c.absent
	}
	c.absentErr = absent(s.absentDetail(), c.absent)
	s.cached.Store(c)
	return c
}

func (s *credSpec) challenge(a *App) (absentValue, invalid, bad string) {
	c := s.challengeSetFor(a)
	return c.absent, c.invalid, c.bad
}

// challengeSet is the challenges of one credential for one realm, and the error of its absence,
// which is the same for every request that lacks it: made once, it costs a request nothing.
type challengeSet struct {
	realm, absent, invalid, bad string
	absentErr                   error
}

// absentDetail is what the 401 of a request without the credential says.
func (s *credSpec) absentDetail() string {
	switch s.kind {
	case credBearer:
		return "a Bearer token is required"
	case credBasic:
		return "Basic credentials are required"
	}
	return "an API key is required"
}

// absentError is the 401 that wraps ErrNoCredential for a request without the credential, with the
// challenge of the app's realm. It is shared, so nothing may change it.
func (s *credSpec) absentError(a *App) error {
	return s.challengeSetFor(a).absentErr
}

// invalidated gives a 401 a Provider returned for a credential that was not good the challenge of
// the credential it asked for, as RFC 9110 asks, unless the Provider gave one of its own, and the
// code "unauthorized" unless the Provider gave a code of its own. An error that wraps
// ErrNoCredential gets the challenge of an absent credential, with no error="invalid_token"
// (RFC 6750 3.1), and stays one that wraps it.
func (s *credSpec) invalidated(a *App, err error) error {
	se := findStatus(err)
	if se == nil || se.Status != 401 {
		return err
	}
	out := se
	if out.code == "" {
		out = out.WithCode(codeUnauthorized)
	}
	if !out.hasHeader("WWW-Authenticate") {
		absentValue, value, _ := s.challenge(a)
		if errors.Is(err, ErrNoCredential) {
			value = absentValue
		}
		if value != "" {
			out = out.WithHeader("WWW-Authenticate", value)
		}
	}
	if out == se {
		return err
	}
	return restated(out, err)
}

// fill reads the credential from req into dst, a BearerCredential, a BasicCredential or an
// APIKeyCredential, or the Opt of one.
func (s *credSpec) fill(a *App, req Request, dst unsafe.Pointer) error {
	_, _, bad := s.challenge(a)
	switch s.kind {
	case credBearer:
		v, n := req.uniqueHeader("Authorization")
		if n > 1 {
			return malformedCredential("the request has more than one Authorization header", bad)
		}
		rest, ok := cutScheme(v, "Bearer")
		if !ok {
			return s.absentError(a)
		}
		if !isB64Token(rest) {
			return malformedCredential("the Bearer token is malformed", bad)
		}
		if s.opt {
			*(*Opt[BearerCredential])(dst) = Some(BearerCredential(rest))
		} else {
			*(*BearerCredential)(dst) = BearerCredential(rest)
		}
	case credBasic:
		v, n := req.uniqueHeader("Authorization")
		if n > 1 {
			return malformedCredential("the request has more than one Authorization header", bad)
		}
		rest, ok := cutScheme(v, "Basic")
		if !ok {
			return s.absentError(a)
		}
		cred, ok := req.decodeBasic(rest)
		if !ok {
			return malformedCredential("the Basic credentials are malformed", bad)
		}
		user, pass, ok := strings.Cut(cred, ":")
		if !ok {
			return malformedCredential("the Basic credentials are malformed", bad)
		}
		bc := BasicCredential{User: user, Password: pass}
		if s.opt {
			*(*Opt[BasicCredential])(dst) = Some(bc)
		} else {
			*(*BasicCredential)(dst) = bc
		}
	default:
		var v string
		if s.in == "cookie" {
			v, _ = req.Cookie(s.name)
		} else {
			var n int
			v, n = req.uniqueHeader(s.name)
			if n > 1 {
				return malformedCredential("the request has more than one "+s.name+" header", bad)
			}
		}
		if v == "" {
			return s.absentError(a)
		}
		for i := 0; i < len(v); i++ {
			if v[i] <= ' ' || v[i] == 0x7f {
				return malformedCredential("the API key is malformed", bad)
			}
		}
		if s.opt {
			*(*Opt[APIKeyCredential])(dst) = Some(APIKeyCredential(v))
		} else {
			*(*APIKeyCredential)(dst) = APIKeyCredential(v)
		}
	}
	return nil
}

// uniqueHeader is the value of the first line of the header called name and how many lines of
// it the request has.
func (r Request) uniqueHeader(name string) (string, int) {
	var first string
	n := 0
	for k, v := range r.Headers() {
		if foldEq(k, name) {
			if n == 0 {
				first = v
			}
			n++
		}
	}
	return first, n
}

// cutScheme returns what follows the auth scheme in an Authorization value, matched without
// regard to case and followed by at least one space (RFC 9110 11.4), or by nothing: the scheme
// alone is a credential with no token, which is malformed and not absent.
func cutScheme(v, scheme string) (string, bool) {
	n := len(scheme)
	if len(v) < n || !foldEq(v[:n], scheme) || (len(v) > n && v[n] != ' ') {
		return "", false
	}
	return strings.TrimLeft(v[n:], " "), true
}

// isB64Token reports whether s is a b64token (RFC 6750 2.1): letters, digits and "-._~+/", then
// any number of "=".
func isB64Token(s string) bool {
	i := 0
	for ; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~+/", c) >= 0) {
			break
		}
	}
	if i == 0 {
		return false
	}
	for ; i < len(s); i++ {
		if s[i] != '=' {
			return false
		}
	}
	return true
}

// decodeBasic decodes the token68 of Basic credentials into the request's slab, so the strings
// made over it are the request's own and never pooled memory (ADR 0008).
func (r Request) decodeBasic(s string) (string, bool) {
	if len(s) > 4096 {
		return "", false
	}
	n := base64.StdEncoding.DecodedLen(len(s))
	if n == 0 {
		return "", false
	}
	run := r.lock()
	if run == nil {
		return "", false
	}
	var b []byte
	if run.guard != nil {
		b = make([]byte, n) // a Guard's request has no slab; this copy is its own
	} else {
		b = run.ex.Slab().Reserve(n)
	}
	run.mu.Unlock()
	m, err := base64.StdEncoding.Decode(b, unsafe.Slice(unsafe.StringData(s), len(s))) // read, never written
	if err != nil || !utf8.Valid(b[:m]) {
		return "", false
	}
	if m == 0 {
		return "", false
	}
	return unsafe.String(&b[0], m), true
}
