package bites

import (
	"fmt"
	"strings"
)

// The first-party middleware of ADR 0032 are in packages of their own (CORS and RequestID in
// bites/middleware, AccessLog in bites/observe, ADR 0124); Timeout is a route option of this one.
// A package of this module reaches the app's logger, clock and the request's slab through
// internal/mwhook and internal/corehook, without widening the public API (ADR 0022).

// refuseMiddleware panics with a RegistrationError for a first-party middleware that was given a
// configuration that cannot work (ADR 0007). fn is the constructor ("CORS"), and the message
// ends with the line the application called the constructor from.
func refuseMiddleware(fn, format string, args ...any) {
	panic(&RegistrationError{msg: fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + callerWhere()})
}

// isToken reports whether s is an HTTP token (RFC 9110 5.6.2): a header name or a method.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}
