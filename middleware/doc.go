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

// cutScheme returns what follows the auth scheme in an Authorization value, matched without
// regard to case and followed by at least one space (RFC 9110 11.4).
func cutScheme(v, scheme string) (string, bool) {
	n := len(scheme)
	if len(v) <= n || v[n] != ' ' || !strings.EqualFold(v[:n], scheme) {
		return "", false
	}
	return strings.TrimLeft(v[n:], " "), true
}
