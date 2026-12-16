package bites

import (
	"net/netip"
	"slices"
	"strings"
)

// badOrigin says why s is not a full origin, or "" when it is: http or https, then a host name
// of letters, digits, '-', '_' and dots (or an IPv6 address in brackets), then an optional port.
// It allocates nothing for a lower-case origin that is one, so a middleware asks it on a request.
func badOrigin(s string) string {
	rest, ok := strings.CutPrefix(strings.ToLower(s), "https://")
	if !ok {
		rest, ok = strings.CutPrefix(strings.ToLower(s), "http://")
	}
	switch {
	case s == "null":
		return `"null" is what any sandboxed page sends, so it cannot be listed`
	case !ok:
		return "it must start with http:// or https://"
	case rest == "":
		return "the host is missing"
	case strings.ContainsAny(rest, "*"):
		return "a * is allowed only as the whole leftmost label of the host (https://*.example.com)"
	case strings.ContainsAny(rest, "/?#@ \t"):
		return "it must be scheme://host[:port], with no path, no trailing slash, no query and no user"
	}
	var port string
	hasPort := false
	if rest[0] == '[' {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "the [ of an IPv6 address has no ]: write it as https://[::1]:8080"
		}
		if a, err := netip.ParseAddr(rest[1:end]); err != nil || !a.Is6() || a.Zone() != "" {
			return "between [ and ] there must be an IPv6 address with no zone, such as https://[::1]"
		}
		if after := rest[end+1:]; after != "" {
			if after[0] != ':' {
				return "only :port may follow the ] of an IPv6 address"
			}
			port, hasPort = after[1:], true
		}
	} else {
		host := rest
		if i := strings.IndexByte(rest, ':'); i >= 0 {
			host, port, hasPort = rest[:i], rest[i+1:], true
		}
		switch {
		case strings.IndexByte(port, ':') >= 0:
			return "it has more than one colon: write an IPv6 address in brackets, as https://[::1]:8080"
		case host == "":
			return "the host is missing"
		}
		checkHost := strings.TrimSuffix(host, ".")
		if checkHost == "" {
			return "the host has an empty label: write a host such as https://app.example.com without leading, trailing or consecutive dots"
		}
		empty := true
		for i := 0; i < len(checkHost); i++ {
			c := checkHost[i]
			switch {
			case c == '.':
				if empty {
					return "the host has an empty label: write a host such as https://app.example.com without leading, trailing or consecutive dots"
				}
				empty = true
			case hostLabelByte(c):
				empty = false
			default:
				return "the host has a character a host name never carries: write letters, digits, '-', '_' and dots (an internationalised name in its xn-- form)"
			}
		}
		if empty {
			return "the host has an empty label: write a host such as https://app.example.com without leading, trailing or consecutive dots"
		}
	}
	if hasPort && !validPort(port) {
		return "the port is not a number from 1 to 65535"
	}
	return ""
}

// hostLabelByte reports whether c may be in a label of a host name.
func hostLabelByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_'
}

// checkCrossSiteSession refuses a route that changes state and reads a session whose cookie is
// SameSite=None, with no CSRF among the app's middleware or the route's (ADR 0057): the browser
// sends that cookie on a form another site submits, so nothing else stands between the user's
// session and a forged request. A Lax or Strict cookie is not sent on one, and a safe method
// changes nothing. provs are the Providers the route runs.
func (a *App) checkCrossSiteSession(method string, mw []Middleware, provs []*providerDef) error {
	if !a.crossSite || safeMethod(method) {
		return nil
	}
	reads := slices.ContainsFunc(provs, func(d *providerDef) bool {
		return d.extras != nil && strings.HasPrefix(d.extras.Owner, "NewSessions[")
	})
	if !reads {
		return nil
	}
	isCSRF := func(m Middleware) bool { d := infoOf(m); return d.Name == "CSRF" && d.writesOnly }
	if slices.ContainsFunc(a.mw, isCSRF) || slices.ContainsFunc(mw, isCSRF) {
		return nil
	}
	return refusalf("the route reads a session whose cookie is SameSite=None, which a browser sends on a request another site makes, and no CSRF middleware is on the app or the route: give app.Use(middleware.CSRF(middleware.CSRFOptions{Origins: ...})) with the origins of your front end, or use the zero SameSite (Lax), which that request does not carry")
}

// checkNarrowed refuses a WebSocket route whose own AllowOrigins, or its group's, names an origin
// the app's list does not (ADR 0046): a nearer list narrows the app's, never widens it.
// AllowAnyOrigin is not a list and stays what it says.
func (a *App) checkNarrowed(cfg *routeConfig) error {
	if a.origin == nil || a.origin.any || cfg.originKind != originListed || cfg.originDepth < 0 {
		return nil
	}
	for _, org := range cfg.origin.list {
		if !slices.Contains(a.origin.list, org) {
			return refusalf("AllowOrigins(%q) is not in the app's list (Options.Origins at %s): add it there, or give the app no list and list origins per route", org, a.originWhere)
		}
	}
	return nil
}
