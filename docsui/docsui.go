// Package docsui serves an interactive page for an app's OpenAPI document, Scalar or Swagger UI,
// as a module apart from the core (ADR 0070, ADR 0071). The page is a few hundred bytes of HTML
// built once when the route is registered; the user interface itself is loaded by the browser
// from a CDN at a pinned version, so nothing is vendored and nothing is added to the core's
// binary.
//
//	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users", Version: "1"})
//	docsui.Mount(app.Public(), "/docs", docsui.Config{SpecURL: "/openapi.json", Title: "Users API"})
//
// The page has no inline script: Scalar reads its settings from data attributes and Swagger UI
// from a small script the module serves beside the page, so a Content-Security-Policy that names
// the CDN and 'self' is enough, and the page sets that policy itself.
package docsui

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"runtime"
	"strings"

	"github.com/nevindra/bites"
)

// UI is the interface that renders the document.
type UI uint8

const (
	// Swagger is Swagger UI. It is the zero value.
	Swagger UI = iota
	// Scalar is Scalar's API reference.
	Scalar
)

// The versions loaded when Config.Version is empty. They are exact, never a range, so the page a
// browser gets is the page that was tested; pin another with Config.Version. Neither was
// fetched when this module was written (its tests run offline): check the version on the CDN
// before relying on a default.
const (
	SwaggerVersion = "5.34.1"
	ScalarVersion  = "1.76.4"
)

// Config says what the page shows and where it loads the interface from.
type Config struct {
	// SpecURL is where the OpenAPI document is served, the path given to Router.OpenAPI. Required.
	// The browser asks for it as written, so behind a proxy that strips a prefix it must be
	// relative too: "openapi.json" from a page at /docs.
	SpecURL string
	// Title is the page title; "API reference" if empty.
	Title string
	// UI is Swagger (the default) or Scalar.
	UI UI
	// Version is the exact CDN version of the interface; the package's default for the UI if empty.
	Version string
	// CDN is the base of the CDN, "https://cdn.jsdelivr.net/npm" if empty. Set it to an https
	// mirror you control or a same-origin path starting with "/" (such as "/docs/assets") to serve
	// the assets yourself with no third party.
	CDN string
	// ScriptIntegrity and StyleIntegrity are Subresource Integrity values ("sha384-...") of the
	// script and the stylesheet at that version, added to the tags when set. Swagger UI has both;
	// Scalar has the script only.
	ScriptIntegrity, StyleIntegrity string
}

// Mount serves the page at GET path and, for Swagger UI, its script at GET path+"/init.js". It
// panics at the line that called it for a path that is not a plain absolute path, a missing or
// invalid SpecURL, a version or CDN that could break out of the page, and, like any route, for a
// path another route already has. Options are the route options of the typed routes, and like
// every route the page states who may read it by the Router it is given (ADR 0102): app.Public(),
// or app.Require(policy) to keep it private.
func Mount(r *bites.Router, path string, cfg Config, opts ...bites.RouteOption) {
	page, script := build(path, cfg, caller())
	headers := bites.Header{
		"Content-Security-Policy": {csp(cfg)},
		"X-Content-Type-Options":  {"nosniff"},
		"Referrer-Policy":         {"no-referrer"},
		"Cache-Control":           {"no-cache"},
	}
	// The page and its script are not operations of the API they document (ADR 0069). They take any
	// query key, since Swagger UI reads ?url= and a link may carry one to pass a cache; an option
	// of the caller's comes after and wins.
	opts = append(append([]bites.RouteOption{bites.AcceptUnknownQueryKeys()}, opts...), bites.Undocumented())
	// A pattern that ends in a slash matches all below it, so the page at "/" is "/{$}".
	pattern := path
	if path == "/" {
		pattern = "/{$}"
	}
	r.Get(pattern, func(context.Context, struct{}) (bites.Bytes, error) {
		return bites.Bytes{ContentType: "text/html; charset=utf-8", Body: page, Header: headers}, nil
	}, opts...)
	if script != nil {
		r.Get(strings.TrimSuffix(path, "/")+"/init.js", func(context.Context, struct{}) (bites.Bytes, error) {
			return bites.Bytes{ContentType: "text/javascript; charset=utf-8", Body: script, Header: headers}, nil
		}, opts...)
	}
}

func caller() string {
	_, file, line, _ := runtime.Caller(2)
	return fmt.Sprintf("%s:%d", file, line)
}

// Page returns the HTML of the page and, for Swagger UI, the script it loads, for the
// configuration; Mount serves exactly these. It is exported for a test or a static build of the
// documentation, and panics like Mount on a bad configuration.
func Page(path string, cfg Config) (page, script []byte) { return build(path, cfg, caller()) }

func build(path string, cfg Config, where string) (page, script []byte) {
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("docsui.Mount: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	switch {
	case !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}?#") || strings.HasSuffix(path, "/") && path != "/":
		fail("the path %q must start with a slash, end without one and have no wildcard, query or fragment", path)
	case cfg.SpecURL == "":
		fail("Config.SpecURL is empty: give the path App.OpenAPI serves the document at")
	case cfg.UI != Swagger && cfg.UI != Scalar:
		fail("Config.UI is %d, which is neither Swagger nor Scalar", cfg.UI)
	}
	switch u, err := url.Parse(cfg.SpecURL); {
	case err != nil || u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https":
		fail("Config.SpecURL %q is not a path or an http(s) URL", cfg.SpecURL)
	case u.Host != "" && u.Scheme == "":
		fail("Config.SpecURL %q has a host and no scheme, which the page's Content-Security-Policy cannot name: write https://%s%s, or a path for a document this app serves", cfg.SpecURL, u.Host, u.Path)
	case strings.ContainsAny(u.Host, "; ,"):
		fail("Config.SpecURL %q has a host with a semicolon, a comma or a space, which would change the page's Content-Security-Policy: write the host alone", cfg.SpecURL)
	}
	version := cfg.Version
	if version == "" {
		version = map[UI]string{Swagger: SwaggerVersion, Scalar: ScalarVersion}[cfg.UI]
	}
	if !safeToken(version) {
		fail("Config.Version %q must be an exact version of letters, digits, dots, dashes and plus signs", version)
	}
	var cdn string
	switch {
	case cfg.CDN == "":
		cdn = "https://cdn.jsdelivr.net/npm"
	case strings.HasPrefix(cfg.CDN, "/"):
		if u, err := url.Parse(cfg.CDN); err != nil || u.Scheme != "" || u.Host != "" ||
			strings.HasPrefix(cfg.CDN, "//") || strings.Contains(cfg.CDN, "//") ||
			strings.ContainsAny(cfg.CDN, "\\\"'<> \t\r\n?#") {
			fail("Config.CDN %q must be an https URL or a same-origin path starting with / (not //) with no query, fragment or whitespace", cfg.CDN)
		}
		cdn = strings.TrimRight(cfg.CDN, "/")
	default:
		cdn = strings.TrimRight(cfg.CDN, "/")
		if u, err := url.Parse(cdn); err != nil || u.Scheme != "https" || u.Host == "" || strings.ContainsAny(cdn, "\"'<> \t\r\n") {
			fail("Config.CDN %q must be an https URL or a same-origin path starting with /", cfg.CDN)
		}
	}
	for _, s := range []string{cfg.ScriptIntegrity, cfg.StyleIntegrity} {
		if s != "" && !strings.HasPrefix(s, "sha") || strings.ContainsAny(s, "\"'<> \t\r\n") {
			fail("an integrity value %q must look like sha384-...", s)
		}
	}
	title := cfg.Title
	if title == "" {
		title = "API reference"
	}
	integrity := func(v string) string {
		if v == "" {
			return ""
		}
		return ` integrity="` + html.EscapeString(v) + `" crossorigin="anonymous"`
	}
	var b strings.Builder
	b.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>")
	b.WriteString(html.EscapeString(title))
	b.WriteString("</title>\n")
	switch cfg.UI {
	case Swagger:
		pkg := cdn + "/swagger-ui-dist@" + version
		fmt.Fprintf(&b, "<link rel=\"stylesheet\" href=\"%s/swagger-ui.css\"%s>\n</head>\n<body>\n<div id=\"swagger-ui\"></div>\n", html.EscapeString(pkg), integrity(cfg.StyleIntegrity))
		// Relative to the page, so it holds behind a proxy that strips a prefix (ADR 0025) and
		// under a Router's own prefix: a browser resolves it against the page's last slash.
		src := "./init.js"
		if path != "/" {
			src = "./" + path[strings.LastIndexByte(path, '/')+1:] + "/init.js"
		}
		fmt.Fprintf(&b, "<script src=\"%s/swagger-ui-bundle.js\"%s></script>\n<script src=\"%s\"></script>\n", html.EscapeString(pkg), integrity(cfg.ScriptIntegrity), html.EscapeString(src))
		spec, _ := json.Marshal(cfg.SpecURL)
		script = fmt.Appendf(nil, "window.addEventListener('load', function () {\n  window.ui = SwaggerUIBundle({ url: %s, dom_id: '#swagger-ui', deepLinking: true });\n});\n", spec)
	case Scalar:
		fmt.Fprintf(&b, "</head>\n<body>\n<script id=\"api-reference\" data-url=\"%s\" src=\"%s/@scalar/api-reference@%s\"%s></script>\n", html.EscapeString(cfg.SpecURL), html.EscapeString(cdn), version, integrity(cfg.ScriptIntegrity))
	}
	b.WriteString("</body>\n</html>\n")
	return []byte(b.String()), script
}

func safeToken(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-' || c == '+') {
			return false
		}
	}
	return true
}

// csp is the policy of the page: nothing but itself and the CDN, no frames, no plugins. Both
// interfaces draw with inline styles, so style-src allows them; script-src never does. The
// document is fetched from the page's own origin or the origin SpecURL names.
func csp(cfg Config) string {
	var cdn string
	switch {
	case cfg.CDN == "":
		cdn = " https://cdn.jsdelivr.net"
	case strings.HasPrefix(cfg.CDN, "/"):
		// Same-origin assets are already allowed by 'self'.
	default:
		if u, err := url.Parse(cfg.CDN); err == nil {
			cdn = " " + u.Scheme + "://" + u.Host
		}
	}
	connect := "'self'"
	if u, err := url.Parse(cfg.SpecURL); err == nil && u.Host != "" {
		connect += " " + u.Scheme + "://" + u.Host
	}
	return "default-src 'none'; script-src 'self'" + cdn + "; style-src 'self' 'unsafe-inline'" + cdn +
		"; img-src 'self' data: https:; font-src 'self' data:" + cdn + "; connect-src " + connect +
		"; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
}
