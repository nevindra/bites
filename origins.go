package bites

import (
	"slices"
	"strconv"
	"strings"
)

// badOrigin says why s is not a full origin, or "" when it is.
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
	if i := strings.LastIndexByte(rest, ':'); i >= 0 && !strings.HasSuffix(rest, "]") {
		if p, err := strconv.Atoi(rest[i+1:]); err != nil || p < 1 || p > 65535 || i == 0 {
			return "the port is not a number from 1 to 65535"
		}
	}
	return ""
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
