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
	"github.com/nevindra/bites/internal/corehook"
	"github.com/nevindra/bites/internal/mwhook"
)

// What this package needs of the core, asserted once (internal/corehook).
var (
	headersOf      = corehook.Headers.(func(bites.Request) string)
	appOrigins     = corehook.AppOrigins.(func(bites.Request) []string)
	appOriginList  = corehook.AppOriginList.(func(*bites.App) ([]string, bool, bool))
	addFaultHeader = corehook.AddFaultHeader.(func(bites.Request, string, string))
	reserve        = corehook.Reserve.(func(bites.Request, int) []byte)
	headBlock      = corehook.HeadBlock.(func(bites.Response) []byte)
)

// refuse panics with a *bites.RegistrationError for a middleware given a configuration that cannot
// work (ADR 0007). fn is the constructor ("CORS"), and the message ends with the line the
// application called it from.
func refuse(fn, format string, args ...any) {
	corehook.Fail(fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + corehook.Where())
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
type declare = mwhook.Declaration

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

// hasCacheDirective reports whether the answer carries a Cache-Control directive token (such as
// "public"), either added by middleware or written into the handler's head. Allocates nothing.
func hasCacheDirective(res *bites.Response, token string) bool {
	if v, ok := res.Header("Cache-Control"); ok && listHasToken(v, token) {
		return true
	}
	head := headBlock(*res)
	const key = "cache-control"
	for len(head) > 0 {
		i := bytes.IndexByte(head, '\n')
		line := head
		if i >= 0 {
			line, head = head[:i], head[i+1:]
		} else {
			head = nil
		}
		if len(line) > len(key) && line[len(key)] == ':' && strings.EqualFold(string(line[:len(key)]), key) {
			if listHasToken(string(line[len(key)+1:]), token) {
				return true
			}
		}
	}
	return false
}

func listHasToken(list, token string) bool {
	for list != "" {
		var item string
		item, list, _ = strings.Cut(list, ",")
		if eq := strings.IndexByte(item, '='); eq >= 0 {
			item = item[:eq]
		}
		if strings.EqualFold(strings.TrimSpace(item), token) {
			return true
		}
	}
	return false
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
