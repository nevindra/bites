package bitetest

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/sessionhook"
)

// maxRedirects is how many redirects Request.Follow follows before the test fails.
const maxRedirects = 10

// Cookie is a cookie a Client keeps, as a browser would: what a Set-Cookie of the app set, or
// what ActingAs put there.
type Cookie struct {
	// Name and Value are the cookie's.
	Name, Value string
	// Domain is the host the cookie is for: the host that set it, or its Domain attribute.
	Domain string
	// HostOnly is true when the cookie went only to Domain itself, with no Domain attribute.
	HostOnly bool
	// Path is the Path attribute, or the directory of the request that set it.
	Path string
	// Expires is when the Client drops the cookie, on the app's clock; the zero time for a cookie
	// with neither Max-Age nor Expires, which the Client keeps for as long as it lives.
	Expires time.Time
	// Secure and HttpOnly are the attributes of the same names. A Client behaves as a browser at
	// https://test, so a Secure cookie is stored and sent; it does not hide an HttpOnly one.
	Secure, HttpOnly bool
}

// Client is a browser of a Server: it keeps the cookies the app sets and sends them back with
// the next request, as a browser does, and can follow redirects (Request.Follow). Make one with
// Server.Client, or with ActingAs for a client that is already signed in. Clients of one Server
// are separate browsers: each has its own cookies, so two users in one test are two Clients.
// A Client may be used from several goroutines.
type Client struct {
	// Header holds header fields sent with every request of the Client, such as the
	// "Sec-Fetch-Site: same-origin" a browser's own page sends and a CSRF check reads. A field the
	// Request's Header has too is not sent twice: the Request's wins. Nil sends none.
	Header map[string][]string

	srv *Server
	mu  sync.Mutex
	jar []jarEntry
	seq int
}

type jarEntry struct {
	c   Cookie
	seq int // creation order, which breaks a tie between cookies of one path length
}

// Client returns a Client of s with no cookies. The Server's own Do keeps nothing between
// requests; a test that needs a session, a CSRF cookie or a redirect followed uses a Client, and
// its Do takes the same Request.
func (s *Server) Client() *Client { return &Client{srv: s} }

// ActingAs returns a Client that is signed in as value, with no sign-in request: it puts in the
// Client the cookie that sessions gives a browser after a handler Saves value, made by that same
// Save and sealed with sessions' own keys, and kept in sessions' own Store when it has one. The
// app then loads it as it loads any session, so its Providers, Policies and middleware all run:
// ActingAs skips the sign-in and nothing after it. value is what the sign-in handler saves (a
// Login{UserID: 7}); whatever the app's Provider looks up from it (the user's row) must exist,
// or the request is refused as it would be for a user who was deleted.
//
// sessions must be the Sessions the app loads (the one given to Provide), or one made with the
// same Keys, Cookie name and Store, since the cookie opens only with those: a Client made with
// other Sessions is a signed-out browser, and its requests are answered as for one. The cookie
// is as old as the app's clock says: advance the Clock past MaxAge and it has expired.
//
// ActingAs runs only inside a test binary and panics anywhere else, and the framework has no
// switch that lets a request in without a credential: this makes a real one. A route that reads
// a Bearer token or an API key is acted as by sending a token the app's own code minted, in
// Request.Header or Client.Header.
func ActingAs[T any](srv *Server, sessions *bites.Sessions[T], value T) *Client {
	srv.tb.Helper()
	if !testing.Testing() {
		panic("bitetest.ActingAs runs only inside a test binary")
	}
	if sessions == nil {
		srv.tb.Fatalf("bitetest.ActingAs: sessions is nil: give the *bites.Sessions the app loads, the one it passes to Provide")
	}
	issued, err := sessionhook.Issue(srv.app, sessions, value)
	if err != nil {
		srv.tb.Fatalf("bitetest.ActingAs: the session cookie was not made: %v", err)
	}
	ck := issued.(bites.SetCookie)
	c := srv.Client()
	now := clockOf(srv.app).Now()
	e := Cookie{Name: ck.Name, Value: ck.Value, Domain: hostOf(nil), HostOnly: ck.Domain == "", Path: ck.Path, Secure: !ck.NotSecure, HttpOnly: !ck.NotHttpOnly}
	if ck.Domain != "" {
		e.Domain = ck.Domain
	}
	if e.Path == "" {
		e.Path = "/"
	}
	switch {
	case ck.MaxAge > 0:
		e.Expires = now.Add(ck.MaxAge)
	case !ck.Expires.IsZero():
		e.Expires = ck.Expires
	}
	c.put(e)
	return c
}

// Do sends r as Server.Do does, with the cookies the Client holds for it added, and keeps what
// the answer sets. A "Cookie" field of r's own Header is sent as given, and the Client's cookies
// of other names are added to it. With r.Follow it then follows the redirects. Cookies are sent
// by the rules of a browser at https://test: the host (a Header "Host" of r changes it), the
// Path, Expires and Max-Age on the app's clock, the longest Path first.
func (c *Client) Do(r Request) Response {
	tb := c.srv.tb
	tb.Helper()
	follow := r.Follow
	r.Follow = false
	var chain []Response
	for hop := 0; ; hop++ {
		cur := r
		cur.Header = c.headers(r)
		resp := c.srv.Do(cur)
		c.keep(r, resp)
		if !follow || !isRedirect(resp.Status) {
			resp.Redirects = chain
			return resp
		}
		if hop == maxRedirects {
			tb.Fatalf("bitetest: more than %d redirects: %s\nthe app redirects in a loop, or the chain is too long to be a page; "+
				"send the Request without Follow to read each Location", maxRedirects, trail(chain, resp))
		}
		chain = append(chain, resp)
		r = c.nextRequest(r, resp)
	}
}

// trail is the redirects of a chain as "302 /a, 302 /b".
func trail(chain []Response, last Response) string {
	var b strings.Builder
	for i, r := range append(append([]Response(nil), chain...), last) {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%d %s", r.Status, r.Get("Location"))
	}
	return b.String()
}

func isRedirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// nextRequest is the request a redirect asks for. A redirect with no Location, or to another
// host, fails the test.
func (c *Client) nextRequest(r Request, resp Response) Request {
	tb := c.srv.tb
	tb.Helper()
	loc := resp.Get("Location")
	if loc == "" {
		tb.Fatalf("bitetest: the %d answer to %s %s has no Location header, so there is nowhere to follow it: "+
			"a redirect names where to go; a handler returns one with bites.Redirect, bites.RedirectPermanent or bites.SeeOther", resp.Status, r.Method, r.Target)
	}
	host := hostHeader(r.Header)
	base, err := url.ParseRequestURI(r.Target)
	if err != nil {
		tb.Fatalf("bitetest: the Target %q is not a path: %v", r.Target, err)
	}
	base.Scheme, base.Host = "https", host
	ref, err := url.Parse(loc)
	if err != nil {
		tb.Fatalf("bitetest: the Location %q of the %d answer to %s %s is not a URL: %v", loc, resp.Status, r.Method, r.Target, err)
	}
	to := base.ResolveReference(ref)
	if !strings.EqualFold(to.Host, host) {
		tb.Fatalf("bitetest: the %d answer to %s %s redirects to %s, which is not the host %s this Server answers for, so it cannot be followed: "+
			"send the Request without Follow and check its Location", resp.Status, r.Method, r.Target, to.Host, host)
	}
	next := r
	next.Target = to.RequestURI()
	toGet := resp.Status == 303 && r.Method != "HEAD" || (resp.Status == 301 || resp.Status == 302) && r.Method == "POST"
	if toGet {
		next.Method = "GET"
		next.Body, next.JSON, next.Form, next.Files = nil, nil, nil, nil
		h := make(map[string][]string, len(r.Header))
		for k, v := range r.Header {
			switch strings.ToLower(k) {
			case "content-type", "content-length", "transfer-encoding":
			default:
				h[k] = v
			}
		}
		next.Header = h
	}
	return next
}

// headers is r's Header with the Client's own fields and the cookies the jar holds for r added.
func (c *Client) headers(r Request) map[string][]string {
	h := make(map[string][]string, len(r.Header)+len(c.Header)+1)
	for k, v := range r.Header {
		h[k] = v
	}
	for k, v := range c.Header {
		if !hasHeader(h, k) {
			h[k] = v
		}
	}
	given := map[string]bool{}
	var pairs []string
	for k, lines := range h {
		if !strings.EqualFold(k, "Cookie") {
			continue
		}
		for _, line := range lines {
			for _, p := range strings.Split(line, ";") {
				if p = strings.TrimSpace(p); p != "" {
					pairs = append(pairs, p)
					name, _, _ := strings.Cut(p, "=")
					given[name] = true
				}
			}
		}
		delete(h, k)
	}
	now := clockOf(c.srv.app).Now()
	path, _, _ := strings.Cut(r.Target, "?")
	for _, e := range c.matching(hostHeader(r.Header), path, now) {
		if !given[e.Name] {
			pairs = append(pairs, e.Name+"="+e.Value)
		}
	}
	if len(pairs) > 0 {
		h["Cookie"] = []string{strings.Join(pairs, "; ")}
	}
	return h
}

// matching are the cookies a browser would send to host and path, longest path first.
func (c *Client) matching(host, path string, now time.Time) []Cookie {
	c.mu.Lock()
	defer c.mu.Unlock()
	live := c.jar[:0]
	var hit []jarEntry
	for _, e := range c.jar {
		if !e.c.Expires.IsZero() && !e.c.Expires.After(now) {
			continue // expired: dropped
		}
		live = append(live, e)
		if domainMatches(e.c, host) && pathMatches(e.c.Path, path) {
			hit = append(hit, e)
		}
	}
	c.jar = live
	sort.SliceStable(hit, func(i, j int) bool {
		if len(hit[i].c.Path) != len(hit[j].c.Path) {
			return len(hit[i].c.Path) > len(hit[j].c.Path)
		}
		return hit[i].seq < hit[j].seq
	})
	out := make([]Cookie, len(hit))
	for i, e := range hit {
		out[i] = e.c
	}
	return out
}

func domainMatches(c Cookie, host string) bool {
	if strings.EqualFold(host, c.Domain) {
		return true
	}
	return !c.HostOnly && strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(c.Domain))
}

// pathMatches is the path-match of RFC 6265: cookie path cp covers request path p.
func pathMatches(cp, p string) bool {
	if p == cp {
		return true
	}
	if !strings.HasPrefix(p, cp) {
		return false
	}
	return strings.HasSuffix(cp, "/") || p[len(cp)] == '/'
}

// put adds e, replacing the cookie of the same name, domain and path, which keeps its place.
func (c *Client) put(e Cookie) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, old := range c.jar {
		if old.c.Name == e.Name && strings.EqualFold(old.c.Domain, e.Domain) && old.c.Path == e.Path {
			c.jar[i].c = e
			return
		}
	}
	c.seq++
	c.jar = append(c.jar, jarEntry{c: e, seq: c.seq})
}

func (c *Client) remove(name, domain, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, old := range c.jar {
		if old.c.Name == name && strings.EqualFold(old.c.Domain, domain) && old.c.Path == path {
			c.jar = append(c.jar[:i], c.jar[i+1:]...)
			return
		}
	}
}

// keep stores the cookies resp set, as a browser that asked for r would.
func (c *Client) keep(r Request, resp Response) {
	tb := c.srv.tb
	tb.Helper()
	host := hostOf(r.Header)
	reqPath, _, _ := strings.Cut(r.Target, "?")
	now := clockOf(c.srv.app).Now()
	for _, line := range resp.Header["set-cookie"] {
		e, drop, err := parseSetCookie(line, host, reqPath, now)
		if err != nil {
			tb.Fatalf("bitetest: the answer to %s %s sets a cookie a browser would not keep: %v\nSet-Cookie: %s", r.Method, r.Target, err, line)
		}
		if drop {
			c.remove(e.Name, e.Domain, e.Path)
			continue
		}
		c.put(e)
	}
}

// Cookies returns the cookies the Client holds now, those that have not expired on the app's
// clock, in the order they were first set. It is how a test asserts on what the app set (a
// cookie that should be gone after a sign-out, a Secure or HttpOnly attribute).
func (c *Client) Cookies() []Cookie {
	now := clockOf(c.srv.app).Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Cookie
	for _, e := range c.jar {
		if e.c.Expires.IsZero() || e.c.Expires.After(now) {
			out = append(out, e.c)
		}
	}
	return out
}

// Cookie returns the cookie called name, and whether the Client holds one. When two have the name
// (set for different paths) it is the one set first; use Cookies to see both.
func (c *Client) Cookie(name string) (Cookie, bool) {
	for _, e := range c.Cookies() {
		if e.Name == name {
			return e, true
		}
	}
	return Cookie{}, false
}

// hostHeader is the Host a Request is sent with: its Header's, or "test".
func hostHeader(h map[string][]string) string {
	for k, v := range h {
		if strings.EqualFold(k, "Host") && len(v) > 0 {
			return v[0]
		}
	}
	return "test"
}

// hostOf is the host of a request without its port: what a cookie is matched on.
func hostOf(h map[string][]string) string {
	host := hostHeader(h)
	if i := strings.LastIndexByte(host, ':'); i > 0 && !strings.Contains(host[i:], "]") {
		host = host[:i]
	}
	return host
}

// httpDates are the layouts a browser reads an Expires in.
var httpDates = []string{
	"Mon, 02 Jan 2006 15:04:05 GMT",
	"Monday, 02-Jan-06 15:04:05 GMT",
	"Mon, 02-Jan-2006 15:04:05 GMT",
	"Mon, 2 Jan 2006 15:04:05 GMT",
}

// parseSetCookie reads one Set-Cookie of an answer to a request for reqPath on host. drop says the
// cookie deletes: Max-Age at or under zero, or an Expires already past. An error is a cookie a
// browser would refuse, in words that say what to change.
func parseSetCookie(line, host, reqPath string, now time.Time) (e Cookie, drop bool, err error) {
	parts := strings.Split(line, ";")
	name, value, ok := strings.Cut(strings.TrimSpace(parts[0]), "=")
	name, value = strings.TrimSpace(name), strings.Trim(strings.TrimSpace(value), `"`)
	if !ok || name == "" {
		return e, false, fmt.Errorf("it has no name=value pair, so a browser ignores it")
	}
	e = Cookie{Name: name, Value: value, Domain: host, HostOnly: true}
	var domainAttr string
	var maxAge *int
	var expires time.Time
	for _, p := range parts[1:] {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "path":
			if strings.HasPrefix(v, "/") {
				e.Path = v
			}
		case "domain":
			domainAttr = strings.ToLower(strings.TrimPrefix(v, "."))
		case "secure":
			e.Secure = true
		case "httponly":
			e.HttpOnly = true
		case "max-age":
			n, perr := strconv.Atoi(v)
			if perr != nil {
				return e, false, fmt.Errorf("Max-Age=%q is not a whole number of seconds, so a browser ignores the attribute and keeps the cookie for the session", v)
			}
			maxAge = &n
		case "expires":
			var perr error
			for _, layout := range httpDates {
				if expires, perr = time.Parse(layout, v); perr == nil {
					break
				}
			}
			if perr != nil {
				return e, false, fmt.Errorf("Expires=%q is not a date a browser reads (Mon, 02 Jan 2006 15:04:05 GMT), so it ignores the attribute", v)
			}
		}
	}
	if e.Path == "" {
		e.Path = "/"
		if i := strings.LastIndexByte(reqPath, '/'); i > 0 {
			e.Path = reqPath[:i]
		}
	}
	if domainAttr != "" {
		if host != domainAttr && !strings.HasSuffix(host, "."+domainAttr) {
			return e, false, fmt.Errorf("Domain=%s does not cover the host %s that was asked, so a browser refuses the cookie: drop Domain, or set one that is the host or a parent of it", domainAttr, host)
		}
		e.Domain, e.HostOnly = domainAttr, false
	}
	switch {
	case strings.HasPrefix(name, "__Host-"):
		if !e.Secure || e.Path != "/" || domainAttr != "" {
			return e, false, fmt.Errorf("a __Host- cookie needs Secure, Path=/ and no Domain, or a browser refuses it")
		}
	case strings.HasPrefix(name, "__Secure-"):
		if !e.Secure {
			return e, false, fmt.Errorf("a __Secure- cookie needs Secure, or a browser refuses it")
		}
	}
	switch {
	case maxAge != nil:
		if *maxAge <= 0 {
			return e, true, nil
		}
		e.Expires = now.Add(time.Duration(*maxAge) * time.Second)
	case !expires.IsZero():
		if !expires.After(now) {
			return e, true, nil
		}
		e.Expires = expires
	}
	return e, false, nil
}
