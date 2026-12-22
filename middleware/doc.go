// Package middleware is the web middleware an app gives to Use: CORS, CSRF, the security headers
// and the request id (ADR 0032, ADR 0053, ADR 0057, ADR 0124). Each returns a bites.Middleware.
//
//	app.Use(middleware.RequestID(), middleware.SecurityHeaders())
package middleware

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

// What this package needs of the core, fetched typed once (internal/coreapi).
var (
	reqAPI         = coreapi.GetReq[bites.App, bites.Request]()
	appAPI         = coreapi.GetApp[bites.App]()
	respAPI        = coreapi.GetResp[bites.Response]()
	headersOf      = reqAPI.Headers
	appOrigins     = reqAPI.AppOrigins
	appOriginList  = appAPI.OriginList
	addFaultHeader = reqAPI.AddFaultHeader
	reserve        = reqAPI.Reserve
	headBlock      = respAPI.HeadBlock
)

// refuse panics with a *bites.RegistrationError for a middleware given a configuration that cannot
// work (ADR 0007). fn is the constructor ("CORS"), and the message ends with the line the
// application called it from.
func refuse(fn, format string, args ...any) {
	coreapi.Fail(fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + coreapi.Where())
}

// carries reports whether the answer has a header called name already: one a middleware inside
// this one added, or one the handler wrote into the head (a Bytes' Header). It reads and allocates
// nothing, for a middleware that adds a default only where nobody chose a value.
func carries(res *bites.Response, name string) bool {
	if _, ok := res.Header(name); ok {
		return true
	}
	head := headBlock(*res)
	for len(head) > 0 {
		i := bytes.IndexByte(head, '\n')
		line := head
		if i >= 0 {
			line, head = head[:i], head[i+1:]
		} else {
			head = nil
		}
		if len(line) > len(name) && line[len(name)] == ':' && strings.EqualFold(string(line[:len(name)]), name) {
			return true
		}
	}
	return false
}

// declare is what a middleware of this package declares beyond bites.MiddlewareInfo.
type declare = coreapi.Declaration

// singleHeader returns the value of header name when it appears at most once, or ("", true) when
// the request carries more than one line of that name. Allocates nothing.
func singleHeader(req bites.Request, name string) (val string, dup bool) {
	found := false
	for k, v := range req.Headers() {
		if strings.EqualFold(k, name) {
			if found {
				return "", true
			}
			val, found = v, true
		}
	}
	return val, false
}

// cacheMayKeep reports whether the answer's Cache-Control lets a cache that serves several people
// keep it: public, immutable, or a max-age or s-maxage above 0, with neither private nor no-store.
// It reads what middleware added and what the handler wrote into the head, as one list.
func cacheMayKeep(res *bites.Response) bool {
	keep, never := false, false
	read := func(list string) {
		for list != "" {
			var item string
			item, list, _ = strings.Cut(list, ",")
			name, value, _ := strings.Cut(item, "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "public", "immutable":
				keep = true
			case "max-age", "s-maxage":
				if strings.Trim(value, "0\" \t") != "" {
					keep = true
				}
			case "no-store":
				never = true
			case "private":
				never = never || value == "" // private="Name" keeps back only the header it names
			}
		}
	}
	for _, v := range res.HeaderValues("Cache-Control") {
		read(v)
	}
	head := headBlock(*res)
	const key = "cache-control"
	for len(head) > 0 {
		var line []byte
		line, head, _ = bytes.Cut(head, []byte{'\n'})
		if len(line) > len(key) && line[len(key)] == ':' && strings.EqualFold(string(line[:len(key)]), key) {
			read(strings.TrimSpace(string(line[len(key)+1:])))
		}
	}
	return keep && !never
}

// cutScheme returns what follows the auth scheme in an Authorization value, matched without
// regard to case and followed by at least one space (RFC 9110 11.4).
func cutScheme(v, scheme string) (string, bool) {
	n := len(scheme)
	if len(v) <= n || v[n] != ' ' || !strings.EqualFold(v[:n], scheme) {
		return "", false
	}
	return strings.TrimLeft(v[n:], " "), true
}
