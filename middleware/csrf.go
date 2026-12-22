package middleware

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

// CSRFOptions configures CSRF (ADR 0057).
type CSRFOptions struct {
	// Origins are the full origins whose pages may send a state-changing request
	// ("https://app.example.com"), the app's own included: the origin of the pages that hold its
	// forms and scripts. They are matched whole, without regard to the case of ASCII letters; there
	// is no pattern and no "*". The scheme's default port is refused, since a browser leaves it
	// out, and a host with a trailing dot is another origin, listed apart. They are compared with Origin, never with Host, which a proxy may
	// have rewritten (ADR 0025).
	//
	// Empty means the app's list: the origins given to Options.Origins, the same list its
	// WebSocket routes take, so a page that holds forms and sockets is named once (ADR 0057).
	// Empty with no such list on the app, or with Options.AnyOrigin, is refused when the
	// middleware is given to the app. The list is read when a request arrives, so it is the
	// app's whole list; a list given here is the middleware's own and is not compared with the
	// app's.
	Origins []string

	// Cookie is the name of the double-submit token's cookie: "__Host-csrf" when empty, "csrf"
	// with NotSecure.
	Cookie string

	// Header is the request header a script sends the token back in; "X-CSRF-Token" when empty.
	Header string

	// NotSecure drops the token cookie's Secure attribute (and so its __Host- prefix).
	NotSecure bool
}

// CSRF is the cross-site request forgery middleware of ADR 0057, for routes a browser
// authenticates with a cookie. It lets a state-changing request through only when a browser says
// it came from a listed origin, or, from a client that says nothing, when it carries the token:
//
//   - GET, HEAD, OPTIONS and TRACE pass: they must not change state. One that arrives without
//     the token cookie gets it on its answer, a random 32 bytes readable by the page's scripts.
//   - A request with an Authorization: Bearer header that carries a token passes, cookies or not:
//     no browser adds one on its own, so a script or a CLI whose cookie jar kept the token cookie
//     is not refused for it.
//   - A request with no Cookie header and no Basic credentials passes: it carries no ambient
//     credential a browser would add on its own, so a token-authenticated API (Bearer, API key)
//     behind the same middleware is untouched. The exception is a form's body (urlencoded,
//     multipart or text/plain), or no Content-Type at all (a no-cors fetch or a beacon with no
//     body), with no Authorization header, which a form cannot set, that the browser says came
//     from an origin not listed: it is
//     refused, since a page elsewhere could post the attacker's credentials to a sign-in form and
//     leave the browser signed in to the attacker's account (login CSRF). A client TLS certificate is ambient too and is not
//     seen here: a route authenticated by one is out of this middleware's reach.
//   - Sec-Fetch-Site same-origin or none passes; same-site or cross-site passes only when Origin
//     is listed.
//   - Without Sec-Fetch-Site, an Origin passes when it is listed, and is refused otherwise
//     ("null" included).
//   - With neither header (an old browser, a client that sends cookies but no Origin), the
//     request passes when the Header carries the value of the token cookie, compared in constant
//     time. A form cannot set a header, and a script on another origin can only with a CORS
//     preflight this app would have to allow.
//
// A refused request is a 403 problem+json and goes no further. It panics when no origin is
// given here or by the app (see CSRFOptions.Origins), an origin is not a full one or is "*", the
// cookie or header name is not a token, or the __Host- prefix is asked for with NotSecure; the
// first of these is refused when the middleware is given to the app, since only then is the
// app's list known. A request that passes allocates nothing; giving the
// token cookie allocates.
//
// A GET, HEAD, OPTIONS or TRACE without the token cookie gets it on its answer, unless the
// answer's Cache-Control lets a cache keep it (public, immutable, or a max-age or s-maxage above
// 0, with neither private nor no-store), as a Static file's does: a cache would hand one token to
// every visitor. So a page that gives the token leaves Cache-Control out, and is sent private,
// no-store, or says private itself.
func CSRF(o CSRFOptions) bites.Middleware {
	const fn = "CSRF"
	c := &csrf{origins: make(map[string]struct{}, len(o.Origins)), app: len(o.Origins) == 0}
	for i, org := range o.Origins {
		if org == "*" {
			refuse(fn, `Origins[%d] is "*", which would let every site send requests with the user's cookies: list the origins`, i)
		}
		if why := coreapi.BadOrigin(org); why != "" {
			refuse(fn, "Origins[%d] %q is not a full origin: %s", i, org, why)
		}
		c.origins[strings.ToLower(org)] = struct{}{}
	}
	c.cookie = o.Cookie
	if c.cookie == "" {
		c.cookie = "__Host-csrf"
		if o.NotSecure {
			c.cookie = "csrf"
		}
	}
	if !coreapi.ValidCookieName(c.cookie) {
		refuse(fn, "Cookie %q is not a cookie name: use an HTTP token", c.cookie)
	}
	if o.NotSecure && (strings.HasPrefix(c.cookie, "__Host-") || strings.HasPrefix(c.cookie, "__Secure-")) {
		refuse(fn, "Cookie %q has a prefix browsers accept only with Secure: drop the prefix or NotSecure", c.cookie)
	}
	c.header = o.Header
	if c.header == "" {
		c.header = "X-CSRF-Token"
	}
	if !coreapi.IsToken(c.header) {
		refuse(fn, "Header %q is not an HTTP header name", o.Header)
	}
	c.attrs = "; Path=/; SameSite=Strict"
	if !o.NotSecure {
		c.attrs += "; Secure"
	}
	return c
}

// Describe states the 403 CSRF answers to a state-changing method (ADR 0069) and, for a CSRF with
// no origins of its own, the check that the app has a list it can read when a request arrives
// (ADR 0057).
func (c *csrf) Describe() bites.MiddlewareInfo {
	return bites.MiddlewareInfo{Name: "CSRF", Answers: []int{403}}
}

// FirstParty declares that the 403 is only for methods that change state, and, for a CSRF with no
// origins of its own, the check that the app has a list.
func (c *csrf) FirstParty() declare {
	d := declare{WritesOnly: true}
	if c.app {
		d.Bind = bindCSRF
	}
	return d
}

// bindCSRF refuses a CSRF with no origins of its own on an app that has no list to give it.
func bindCSRF(app any) error {
	switch list, anyOrigin, set := appOriginList(app.(*bites.App)); {
	case !set || (!anyOrigin && len(list) == 0):
		return errors.New(`CSRF: Origins is empty and the app has no list to take them from: list the full origins of the pages that send forms and scripts to this app ("https://app.example.com"), its own included, in CSRFOptions.Origins, or once for the app, WebSocket routes too, with Options.Origins`)
	case anyOrigin:
		return errors.New("CSRF: Origins is empty and the app's list is Options.AnyOrigin, which would let every site send requests with the user's cookies: list the origins in CSRFOptions.Origins, or give the app Options.Origins instead")
	}
	return nil
}

type csrf struct {
	app     bool // Origins was empty: the origins are the app's, read when a request arrives
	origins map[string]struct{}
	cookie  string
	header  string
	attrs   string
}

const csrfTokenLen = 43 // base64url of 32 bytes, unpadded

// Serve is the CSRF middleware. A CSRF with no origins of its own reads the app's
// Options.Origins through the request (ADR 0057).
func (c *csrf) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	token, hasCookies := c.token(req)
	switch req.Method() {
	case "GET", "HEAD", "OPTIONS", "TRACE":
		res := next.Call(ctx)
		st := res.Status()
		if token == "" && st != 101 && st != 304 && !cacheMayKeep(&res) {
			res.AddHeader("Set-Cookie", c.cookie+"="+newCSRFToken()+c.attrs)
			if !carries(&res, "Cache-Control") {
				res.AddHeader("Cache-Control", "private, no-store") // a cache must not hand one browser's token to another
			}
		}
		return res, nil
	}
	if bearerCredentials(req) {
		// A Bearer token is never added by a browser: a form cannot set it, and a script on another
		// origin only after a CORS preflight this app would have to allow with credentials, so a
		// request that carries one is not forged, whatever cookies a client's jar sends beside it.
		return next.Call(ctx), nil
	}
	if !hasCookies && !ambientCredentials(req) {
		// No ambient credential, but a form a page elsewhere made the browser send can still sign
		// it in to the attacker's account (login CSRF): a form's body, or no Content-Type, from an
		// origin the browser says is not listed, is refused. A JSON client, and one that sends an
		// Authorization a form cannot set (a Bearer token), are untouched.
		if ct := req.Header("Content-Type"); (ct == "" || formBody(ct)) && req.Header("Authorization") == "" && c.foreign(req) {
			return bites.Response{}, bites.Forbidden("a form, or a request with no Content-Type, from a site this app does not list in its CSRF origins, sent with no cookie: a page elsewhere may be signing this browser in to another account (login CSRF)")
		}
		return next.Call(ctx), nil
	}
	origin, dupOrigin := singleHeader(req, "Origin")
	site, dupSite := singleHeader(req, "Sec-Fetch-Site")
	if dupOrigin || dupSite {
		return bites.Response{}, bites.Forbidden("the request carries duplicate Origin or Sec-Fetch-Site headers")
	}
	switch site {
	case "same-origin", "none":
		return next.Call(ctx), nil
	case "":
	default:
		if c.listed(req, origin) {
			return next.Call(ctx), nil
		}
		return bites.Response{}, bites.Forbidden("the request came from a site this app does not list in its CSRF origins")
	}
	if origin != "" {
		if c.listed(req, origin) {
			return next.Call(ctx), nil
		}
		return bites.Response{}, bites.Forbidden("the request came from an origin this app does not list in its CSRF origins")
	}
	sent := req.Header(c.header)
	if token == "" || len(sent) != len(token) || subtle.ConstantTimeCompare(bytesOf(sent), bytesOf(token)) != 1 {
		return bites.Response{}, bites.Forbidden("the request has no Origin, and its CSRF token is missing or does not match")
	}
	return next.Call(ctx), nil
}

// formBody reports whether ct is a body an HTML form, or a script on another origin without a
// CORS preflight, can send: the three content types of a simple request.
func formBody(ct string) bool {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	return strings.EqualFold(ct, "application/x-www-form-urlencoded") || strings.EqualFold(ct, "multipart/form-data") || strings.EqualFold(ct, "text/plain")
}

// foreign reports whether the browser says the request came from an origin c does not list:
// Sec-Fetch-Site same-site or cross-site with an unlisted Origin, or, without it, an unlisted
// Origin. A request with neither header says nothing and is not foreign.
func (c *csrf) foreign(req bites.Request) bool {
	origin, dupOrigin := singleHeader(req, "Origin")
	site, dupSite := singleHeader(req, "Sec-Fetch-Site")
	if dupOrigin || dupSite {
		return true
	}
	switch site {
	case "same-origin", "none":
		return false
	case "":
		return origin != "" && !c.listed(req, origin)
	}
	return !c.listed(req, origin)
}

// bearerCredentials reports whether the request carries a single Authorization: Bearer header with
// a syntactically valid non-empty RFC 6750 b64token, which no browser sends on its own.
func bearerCredentials(req bites.Request) bool {
	v, dup := singleHeader(req, "Authorization")
	if dup || v == "" {
		return false
	}
	token, ok := cutScheme(v, "Bearer")
	if !ok {
		return false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' || c == '+' || c == '/' || c == '=') {
			return false
		}
	}
	return true
}

// ambientCredentials reports whether the request carries HTTP auth credentials a browser caches
// and sends automatically like a cookie (Basic, Digest, Negotiate, NTLM).
func ambientCredentials(req bites.Request) bool {
	for name, val := range req.Headers() {
		if !strings.EqualFold(name, "Authorization") {
			continue
		}
		for _, scheme := range [...]string{"Basic", "Digest", "Negotiate", "NTLM"} {
			if _, ok := cutScheme(val, scheme); ok || strings.EqualFold(val, scheme) {
				return true
			}
		}
	}
	return false
}

func (c *csrf) listed(req bites.Request, origin string) bool {
	// Both lists are kept in lower case. The usual Origin is too, and then costs nothing to fold.
	for i := 0; i < len(origin); i++ {
		if 'A' <= origin[i] && origin[i] <= 'Z' {
			origin = lowerASCII(origin)
			break
		}
	}
	if c.app {
		return slices.Contains(appOrigins(req), origin)
	}
	_, ok := c.origins[origin]
	return ok
}

// lowerASCII is s with its ASCII letters in lower case and every other byte as it is, so no
// letter of another alphabet folds into a listed origin.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, ch := range b {
		if 'A' <= ch && ch <= 'Z' {
			b[i] = ch + 'a' - 'A'
		}
	}
	return string(b)
}

// token is the value of the token cookie, "" when there is none or it is not a token this
// middleware made, and whether the request has any non-empty Cookie header.
func (c *csrf) token(req bites.Request) (string, bool) {
	has := false
	for b := headersOf(req); b != ""; {
		var line string
		var ok bool
		if line, b, ok = coreapi.CutLine(b); !ok {
			break
		}
		for line != "" {
			var pair string
			pair, line, _ = strings.Cut(line, ";")
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			has = true
			name, value, ok := strings.Cut(pair, "=")
			if ok && name == c.cookie {
				if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
					value = value[1 : len(value)-1]
				}
				if len(value) == csrfTokenLen {
					return value, true
				}
			}
		}
	}
	return "", has
}

// bytesOf is the bytes of s, for a function that only reads them.
func bytesOf(s string) []byte { return unsafe.Slice(unsafe.StringData(s), len(s)) }

func newCSRFToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
