package bites_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

// The rows of the refusal table of ADR 0007 for middleware and where it is placed, UseEach, the
// first-party middleware, compression and decompression, observers, traces and metrics. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

// declared is a middleware of the application's that states a MiddlewareInfo (ADR 0022).
type declared struct{ d bites.MiddlewareInfo }

func (m declared) Serve(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
}

func (m declared) Describe() bites.MiddlewareInfo { return m.d }

// corsMW is a CORS middleware for the rows that give it where a preflight never reaches it.
var corsMW = middleware.CORS(middleware.CORSOptions{Origins: []string{"https://a.io"}})

func TestEveryMistakeInMiddlewareIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_middleware_test.go", []refusal{
		{"a nil app middleware", func(a *bites.App) { here(); a.Use(passthru, nil) },
			"app: Use: middleware 2 is nil", false},
		{"a nil group middleware", func(a *bites.App) { here(); a.Public().Group("/g").Use(nil) },
			`group "/g": Use: middleware 1 is nil`, false},
		{"a nil middleware among several given to a group's Use", func(a *bites.App) { here(); a.Public().Group("/g").Use(passthru, nil) },
			`group "/g": Use: middleware 2 is nil`, false},
		{"a nil middleware in a route's Use option", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(nil)) },
			"GET /x: Use: middleware 1 is nil", false},
		{"a nil middleware given to the Use of a nested group", func(a *bites.App) { here(); a.Public().Group("/g").Group("/n").Use(nil) },
			`group "/g/n": Use: middleware 1 is nil`, false},
		{"a UseEach function that refuses an app route", func(a *bites.App) {
			a.UseEach(at(refuseAll))
			a.Public().Get("/x", atFirst(ok[Empty]))
		}, "GET /x: the function given to UseEach (at refusal_middleware_test.go:%d) refused the route: no permission for getX\n\tregistered at refusal_middleware_test.go:%d", true},
		{"a UseEach function that refuses a route of a group", func(a *bites.App) {
			g := a.Public().Group("/g")
			g.UseEach(at(refuseAll))
			g.Post("/y", atFirst(ok[Empty]))
		}, "POST /g/y: the function given to UseEach (at refusal_middleware_test.go:%d) refused the route: no permission for postGY\n\tregistered at refusal_middleware_test.go:%d", true},
		{"a UseEach function given as an option that refuses a route", func(a *bites.App) {
			a.Public().Get("/z", ok[Empty], bites.OperationID("z.get"), bites.UseEach(at(refuseAll)))
		}, "GET /z: the function given to UseEach (at refusal_middleware_test.go:%[1]d) refused the route: no permission for z.get\n\tregistered at refusal_middleware_test.go:%[1]d", true},
		{"a UseEach function that refuses a WebSocket route", func(a *bites.App) {
			a.UseEach(at(refuseAll))
			a.Public().WebSocket("/ws", atFirst(wsOK))
		}, "WebSocket /ws: the function given to UseEach (at refusal_middleware_test.go:%d) refused the route: no permission for getWs\n\tregistered at refusal_middleware_test.go:%d", true},
		{"a nil UseEach function on the app", func(a *bites.App) { here(); a.UseEach(nil) },
			"app: UseEach: the function is nil", false},
		{"a nil UseEach function on a group", func(a *bites.App) { here(); a.Public().Group("/g").UseEach(nil) },
			`group "/g": UseEach: the function is nil`, false},
		{"a nil UseEach function as a route option", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.UseEach(nil)) },
			"GET /x: UseEach: the function is nil", false},
		{"a UseEach function that refuses the API document", func(a *bites.App) {
			here()
			a.UseEach(refuseAll)
			hereFirst()
			a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		}, "OpenAPI /openapi.json: the function given to UseEach (at refusal_middleware_test.go:%d) refused the route: no permission for \n\tregistered at refusal_middleware_test.go:%d", true},
		{"a UseEach function that refuses the metrics page", func(a *bites.App) {
			here()
			a.UseEach(refuseAll)
			hereFirst()
			observe.ServeMetrics(a.Public(), "/metrics", observe.NewMetrics())
		}, "ServeMetrics /metrics: the function given to UseEach (at refusal_middleware_test.go:%d) refused the route: no permission for \n\tregistered at refusal_middleware_test.go:%d", true},
		{"a negative MinSize in Options.Compression is refused naming the floor", func(*bites.App) { here(); bites.New(bites.Options{Compression: &bites.Compression{MinSize: -1}}) },
			"Options.Compression: Compression.MinSize is -1, which is below the floor of 1024 bytes: under about 1.2 KiB an answer fits one TCP segment, so compressing it saves bytes and no packets; give 1024 or more, or zero for the default of 1 KiB", false},
		{"a MinSize below 1 KiB in Options.Compression is refused naming the floor", func(*bites.App) { here(); bites.New(bites.Options{Compression: &bites.Compression{MinSize: 100}}) },
			"Options.Compression: Compression.MinSize is 100, which is below the floor of 1024 bytes: under about 1.2 KiB an answer fits one TCP segment, so compressing it saves bytes and no packets; give 1024 or more, or zero for the default of 1 KiB", false},
		{"a nil Encoder is refused naming its place", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{bites.GzipEncoder(), nil}})}[0]})
		},
			"Options.Compression: Encoders[1] is nil", false},
		{"an Encoder whose coding is not a lowercase token is refused", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("Br")}})}[0]})
		},
			`Options.Compression: Encoders[0] has the coding "Br", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`, false},
		{"an Encoder that calls itself identity is refused", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("identity")}})}[0]})
		},
			`Options.Compression: Encoders[0] has the coding "identity", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`, false},
		{"an Encoder that calls itself * is refused", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("*")}})}[0]})
		},
			`Options.Compression: Encoders[0] has the coding "*", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`, false},
		{"a coding listed twice is refused naming both places in the list", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("br"), bites.GzipEncoder(), coding("gzip")}})}[0]})
		},
			`Options.Compression: Encoders[2] has the coding "gzip", as Encoders[1] has: list each coding once, in the order the server prefers`, false},
		{"a nil Observer is refused naming its place in the list", func(*bites.App) {
			bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog()), nil}})
		},
			"Options.Observers: Observers[1] is nil", false},
		{"NewMetrics with two options values is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{}), observe.MetricsOptions{})
		},
			"NewMetrics: 2 options values were given; give one MetricsOptions", false},
		{"NewMetrics with an empty bucket list is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{Buckets: []time.Duration{}}))
		},
			"NewMetrics: Buckets is empty: give at least one upper bound, or nil for the default", false},
		{"NewMetrics with a bucket that is not positive is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{Buckets: []time.Duration{0}}))
		},
			"NewMetrics: Buckets[0] is 0s, which is not an upper bound: give positive durations in increasing order", false},
		{"NewMetrics with buckets out of order is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{Buckets: []time.Duration{time.Second, time.Second}}))
		},
			"NewMetrics: Buckets[1] is 1s, which is not above Buckets[0] (1s): give the bounds in increasing order, each once", false},
		{"NewMetrics with a negative MaxSeries is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{MaxSeries: -1}))
		},
			"NewMetrics: MaxSeries is -1, which is not a limit: give a positive number of series, or zero for the default of 10,000", false},
		{"CORS given to a route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(passthru, corsMW)) },
			`GET /x: Use: middleware 2 is CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api`, false},
		{"CORS given to a group's Use", func(a *bites.App) {
			g := a.Public().Group("/api")
			here()
			g.Use(corsMW)
		}, `group "/api": Use: middleware 1 is CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api`, false},
		{"CORS returned by a UseEach function", func(a *bites.App) {
			here()
			a.UseEach(func(bites.RouteInfo) (bites.Middleware, error) { return corsMW, nil })
			hereFirst()
			a.Public().Get("/x", ok[Empty])
		}, "GET /x: the function given to UseEach (at refusal_middleware_test.go:%d) returned CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api\n\tregistered at refusal_middleware_test.go:%d", true},
		{"CORS wrapped by Wrap and given to a group", func(a *bites.App) { here(); a.Public().Group("/api").Use(bites.Wrap(corsMW, passthru)) },
			`group "/api": Use: middleware 1 is CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api`, false},
		{"a middleware declared AppOnly given to a route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.Use(declared{bites.MiddlewareInfo{Name: "edge", Place: bites.AppOnly}}))
		}, "GET /x: Use: middleware 1 is edge, declared AppOnly: give it to App.Use", false},
		{"a middleware declared NotOnApp given to the app", func(a *bites.App) {
			here()
			a.Use(passthru, declared{bites.MiddlewareInfo{Name: "audit", Place: bites.NotOnApp}})
		}, "app: Use: middleware 2 is audit, declared NotOnApp: give it to a group or a route with Use", false},
		{"a MiddlewareInfo with answers and no Name", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.Use(declared{bites.MiddlewareInfo{Answers: []int{402}}}))
		}, `GET /x: Use: middleware 1 (bites_test.declared) declares something but has no MiddlewareInfo.Name: give the name a refusal calls it by, such as "audit"`, false},
		{"a MiddlewareInfo that answers a status that is not one", func(a *bites.App) {
			here()
			a.Public().Group("/x").Use(declared{bites.MiddlewareInfo{Name: "pay", Answers: []int{402, 42}}})
		}, `group "/x": Use: middleware 1 is pay, whose MiddlewareInfo.Answers[1] is 42, which is not a status: give statuses from 100 to 599`, false},
		{"a MiddlewareInfo with a Place that is not one", func(a *bites.App) {
			here()
			a.Use(declared{bites.MiddlewareInfo{Name: "edge", Place: bites.Placement(9)}})
		}, "app: Use: middleware 1 is edge, whose MiddlewareInfo.Place is Placement(9): give AnyScope, AppOnly, NotOnApp or First", false},
		{"a nil MiddlewareFunc given to a route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(bites.MiddlewareFunc(nil))) },
			"GET /x: Use: middleware 1 is nil", false},
		{"a middleware declared NotOnApp returned by a UseEach function is accepted, and one with no Name is refused", func(a *bites.App) {
			a.UseEach(func(bites.RouteInfo) (bites.Middleware, error) {
				return declared{bites.MiddlewareInfo{Name: "audit", Place: bites.NotOnApp}}, nil
			})
			here()
			a.UseEach(func(bites.RouteInfo) (bites.Middleware, error) {
				return declared{bites.MiddlewareInfo{Place: bites.AppOnly}}, nil
			})
			hereFirst()
			a.Public().Get("/x", ok[Empty])
		}, "GET /x: the function given to UseEach (at refusal_middleware_test.go:%d) returned a middleware that is refused: middleware 1 (bites_test.declared) declares something but has no MiddlewareInfo.Name: give the name a refusal calls it by, such as \"audit\"\n\tregistered at refusal_middleware_test.go:%d", true},
		{"Wrap of a nil middleware is refused at construction", func(*bites.App) { bites.Wrap(at[bites.Middleware](nil), passthru) },
			"Wrap: the inner middleware is nil: give the Middleware whose MiddlewareInfo the wrapper keeps", false},
		{"Wrap with a nil function is refused at construction", func(*bites.App) { bites.Wrap(at[bites.Middleware](passthru), nil) },
			"Wrap: the function is nil: give the function that runs in place of inner and calls inner.Serve", false},
		{"CORS Paths of /", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Paths: []string{"/"}}))
		},
			`CORS: Paths[0] is "/", which is every path: leave Paths empty for that`, false},
		{"CORS Paths that are not a prefix", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Paths: []string{"/api", "api/"}}))
		},
			`CORS: Paths[1] "api/" is not a path prefix: it starts with a slash, does not end with one and has no wildcard, query or fragment ("/api")`, false},
		{"CORS Paths given twice", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Paths: []string{"/api", "/api"}}))
		},
			`CORS: Paths[1] "/api" is given twice`, false},
		{"CORS with no origin is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{}))
		},
			`CORS: Origins is empty and AllowOrigin is nil: list the full origins that may call this API ("https://app.example.com") or a wildcard subdomain ("https://*.example.com"), set AllowOrigin to decide at run time, or use "*" for any origin`, false},
		{"CORS with * and another origin is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*", "https://a.io"}}))
		},
			`CORS: Origins has "*" together with 1 other origins: "*" already allows every origin, so list it alone`, false},
		{"CORS with * and credentials is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*"}, Credentials: true}))
		},
			`CORS: Origins is "*" with Credentials: a browser refuses a wildcard answer to a request with credentials, so list the full origins (https://app.example.com) or drop Credentials`, false},
		{"CORS with an origin that has no scheme is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"app.example.com"}}))
		},
			`CORS: Origins[0] "app.example.com" is not a full origin: it must start with http:// or https://`, false},
		{"CORS with an origin that has a trailing slash is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://ok.example", "https://app.example.com/"}}))
		},
			`CORS: Origins[1] "https://app.example.com/" is not a full origin: it must be scheme://host[:port], with no path, no trailing slash, no query and no user`, false},
		{"CORS with * and a wildcard subdomain is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://*.example.com", "*"}}))
		},
			`CORS: Origins has "*" together with the wildcard subdomain "https://*.example.com": "*" already allows every origin, so list it alone`, false},
		{"CORS with * and AllowOrigin is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*"}, AllowOrigin: func(string) bool { return true }}))
		},
			`CORS: Origins is "*" with AllowOrigin: "*" already allows every origin, so AllowOrigin would never be asked; drop one of them`, false},
		{"CORS with a * inside a label is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://app-*.example.com"}}))
		},
			`CORS: Origins[0] "https://app-*.example.com" has a * that is not the whole leftmost label: write a wildcard subdomain as https://*.example.com, and list any other host in full`, false},
		{"CORS with a * that is not the leftmost label is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://app.*.com"}}))
		},
			`CORS: Origins[0] "https://app.*.com" has a * that is not the whole leftmost label: write a wildcard subdomain as https://*.example.com, and list any other host in full`, false},
		{"CORS with a wildcard over a top-level domain is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://*.com"}}))
		},
			`CORS: Origins[0] "https://*.com" is a wildcard over fewer than two labels: a wildcard such as https://*.com would allow a whole top-level domain, so name a domain you control (https://*.example.com)`, false},
		{"CORS with a wildcard over localhost is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"http://*.localhost:5173"}}))
		},
			`CORS: Origins[0] "http://*.localhost:5173" is a wildcard over fewer than two labels: a wildcard such as https://*.com would allow a whole top-level domain, so name a domain you control (https://*.example.com)`, false},
		{"CORS with a wildcard that has no scheme is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*.example.com"}}))
		},
			`CORS: Origins[0] "*.example.com" is not a full origin: it must start with http:// or https://`, false},
		{"CORS with a wildcard that has a path is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://*.example.com/"}}))
		},
			`CORS: Origins[0] "https://*.example.com/" is not a full origin: it must be scheme://host[:port], with no path, no trailing slash, no query and no user`, false},
		{"CORS with the origin null is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"null"}}))
		},
			`CORS: Origins[0] "null" is not a full origin: "null" is what any sandboxed page sends, so it cannot be listed`, false},
		{"CORS with an origin whose port is not a number is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"http://localhost:http"}}))
		},
			`CORS: Origins[0] "http://localhost:http" is not a full origin: the port is not a number from 1 to 65535`, false},
		{"CORS with a method that is not a token is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"GET", "PU T"}}))
		},
			`CORS: Methods[1] "PU T" is not an HTTP method`, false},
		{"CORS with * and another method is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"*", "PUT"}}))
		},
			`CORS: Methods has "*" together with 1 other methods: "*" already allows every method, so list it alone`, false},
		{"CORS with a method in lower case is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"GET", "delete"}}))
		},
			`CORS: Methods[1] "delete" has lower-case letters, and a browser matches methods exactly: write "DELETE"`, false},
		{"CORS with * as a method and credentials is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"*"}, Credentials: true}))
		},
			`CORS: Methods[0] is "*" with Credentials: a browser reads "*" literally when credentials are sent, so name the methods`, false},
		{"CORS with * as a header and credentials is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Headers: []string{"*"}, Credentials: true}))
		},
			`CORS: Headers[0] is "*" with Credentials: a browser reads "*" literally when credentials are sent, so name the headers`, false},
		{"CORS with * and another header is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Headers: []string{"*", "X-A"}}))
		},
			`CORS: Headers has "*" together with 1 other headers: "*" already allows every header, so list it alone`, false},
		{"CORS with a header that is not a token is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Headers: []string{"Content Type"}}))
		},
			`CORS: Headers[0] "Content Type" is not an HTTP header name`, false},
		{"CORS with an exposed header that is not a token is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, ExposeHeaders: []string{"X:A"}}))
		},
			`CORS: ExposeHeaders[0] "X:A" is not an HTTP header name`, false},
		{"CORS with a negative max age is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, MaxAge: -time.Second}))
		},
			"CORS: MaxAge is -1s, which is not a whole number of seconds: give zero for the browser's default, or at least a second", false},
		{"CORS with a max age under a second is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, MaxAge: 500 * time.Millisecond}))
		},
			"CORS: MaxAge is 500ms, which is not a whole number of seconds: give zero for the browser's default, or at least a second", false},
		{"RequestID with a header that is not a token is refused at construction", func(*bites.App) {
			middleware.RequestID(at(middleware.RequestIDOptions{Header: "X Request"}))
		},
			`RequestID: Header "X Request" is not an HTTP header name: use letters, digits and the symbols of RFC 9110 token, without spaces or colons`, false},
		{"RequestID with two options values is refused at construction", func(*bites.App) {
			middleware.RequestID(at(middleware.RequestIDOptions{}), middleware.RequestIDOptions{})
		},
			"RequestID: 2 options values were given; give one RequestIDOptions", false},
		{"RequestID with a Generate that returns a malformed id is refused at construction", func(*bites.App) {
			middleware.RequestID(at(middleware.RequestIDOptions{Generate: func() string { return "a b" }}))
		},
			`RequestID: Generate returned "a b", which is not a well-formed id: return 1 to 64 bytes, each a letter, a digit or one of "-_.:"`, false},
		{"AccessLog with two options values is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{}), observe.AccessLogOptions{})
		},
			"AccessLog: 2 options values were given; give one AccessLogOptions", false},
		{"AccessLog with an empty Skip entry is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Skip: []string{"/metrics", ""}}))
		},
			`AccessLog: Skip[1] is empty: give the pattern of a route, such as "/metrics"`, false},
		{"AccessLog with a Skip entry without a leading slash is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Skip: []string{"metrics"}}))
		},
			`AccessLog: Skip[0] "metrics" does not start with a slash: give the route's pattern with its Router's prefix, such as "/metrics"`, false},
		{"AccessLog with a Skip entry given twice is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Skip: []string{"/metrics", "/livez2", "/metrics"}}))
		},
			`AccessLog: Skip[2] "/metrics" is given twice (also Skip[0]): give each route once`, false},
		{"AccessLog with a Skip entry that is no route's pattern is refused by Check, naming the nearest", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/metric"}}))}})
			observe.ServeMetrics(app.Public(), "/metrics", observe.NewMetrics())
			app.Public().Get("/users/{id}", ok[GetUser])
			checked(app)
		},
			`AccessLog: Skip "/metric" is not the pattern of any route, so it would skip nothing: did you mean "/metrics"? An entry is the route's pattern with its Router's prefix and no method, as Outcome.Route has it`, false},
		{"AccessLog with a Skip entry that is a path rather than a pattern is refused by Check, naming the pattern", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/v1/users/7"}}))}})
			app.Public().Group("/v1").Get("/users/{id}", ok[GetUser])
			checked(app)
		},
			`AccessLog: Skip "/v1/users/7" is not the pattern of any route, so it would skip nothing: did you mean "/v1/users/{id}"? An entry is the route's pattern with its Router's prefix and no method, as Outcome.Route has it`, false},
		{"AccessLog with a Skip entry in an app with no route is refused by Check", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/metrics"}}))}})
			checked(app)
		},
			`AccessLog: Skip "/metrics" is not the pattern of a route, and the app has no route: remove the entry`, false},
		{"AccessLog with a Skip entry that is a health path is refused by Check", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/readyz"}}))}})
			app.Public().Get("/x", ok[Empty])
			checked(app)
		},
			`AccessLog: Skip "/readyz" is the Ready path of Options.Health, whose probes are never observed or logged: remove the entry`, false},
		{"AccessLog with a header name that is not a token is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"User Agent"}}))
		},
			`AccessLog: Headers[0] "User Agent" is not an HTTP header name: use letters, digits and the symbols of RFC 9110 token, without spaces or colons`, false},
		{"AccessLog with a header given twice in another case is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"User-Agent", "user-agent"}}))
		},
			`AccessLog: Headers[1] "user-agent" is given twice (also Headers[0], as names are case-insensitive): give each header once`, false},
		{"AccessLog with more than eight headers is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"A", "B", "C", "D", "E", "F", "G", "H", "I"}}))
		},
			"AccessLog: 9 Headers were given, more than 8: each is an attribute of every record, so keep the few that say how a request came (User-Agent, a tenant or client header)", false},
		{"AccessLog with the Authorization header is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"User-Agent", "Authorization"}}))
		},
			`AccessLog: Headers[1] "Authorization" carries a credential, which a log must never hold: log who is calling with Request.AddLogAttrs in the Provider that knows it (a user's or a key's id), never the credential`, false},
		{"AccessLog with a header whose name holds a credential word is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"X-API-Key"}}))
		},
			`AccessLog: Headers[0] "X-API-Key" carries a credential, which a log must never hold: log who is calling with Request.AddLogAttrs in the Provider that knows it (a user's or a key's id), never the credential`, false},
		{"Timeout of zero given to a route is refused", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Timeout(0)) },
			"GET /x: Timeout(0s) is not a deadline: give a positive duration such as 2*time.Second", false},
		{"Timeout of a negative duration given to a route is refused", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Timeout(-time.Second)) },
			"GET /x: Timeout(-1s) is not a deadline: give a positive duration such as 2*time.Second", false},
		{"Timeout given twice to a route is refused", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.Timeout(time.Second), bites.Timeout(2*time.Second))
		},
			"GET /x: Timeout is given twice: a route has one deadline, so keep the one you want", false},
		{"Timeout given to a route that returns a Stream is refused", func(a *bites.App) {
			here()
			a.Public().Get("/x", streamOK, bites.Timeout(time.Second))
		},
			"GET /x: Timeout bounds how long the handler takes to return, and a Stream or Events runs after the handler has returned, outside the deadline, so the option would bound only the time to start the stream: end the stream on its context or a timer of its own, and set Limits.HandlerTimeout to bound producing it; a Timeout given to a Group goes on each route that is not a stream", false},
		{"RequestID given after another middleware in the same Use call", func(a *bites.App) { here(); a.Use(passthru, middleware.RequestID()) },
			"app: Use: middleware 2 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): it was given after a middleware of type bites.MiddlewareFunc: give RequestID as the first argument of the app's first Use call, before every other middleware", false},
		{"RequestID given in a later Use call than another middleware", func(a *bites.App) {
			a.Use(passthru)
			here()
			a.Use(middleware.RequestID())
		},
			"app: Use: middleware 1 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): it was given after a middleware of type bites.MiddlewareFunc: give RequestID as the first argument of the app's first Use call, before every other middleware", false},
		{"RequestID given to a Router's Use", func(a *bites.App) { here(); a.Public().Group("/g").Use(middleware.RequestID()) },
			`group "/g": Use: middleware 1 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): give it to App.Use, as the first middleware the app is given`, false},
		{"RequestID given to a route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(middleware.RequestID())) },
			"GET /x: Use: middleware 1 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): give it to App.Use, as the first middleware the app is given", false},
		{"SecurityHeaders with two options values is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{}), middleware.SecurityHeadersOptions{})
		},
			"SecurityHeaders: 2 options values were given; give one SecurityHeadersOptions", false},
		{"SecurityHeaders with a CSP that has no frame-ancestors is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CSP: "default-src 'self'"}))
		},
			`SecurityHeaders: CSP "default-src 'self'" has no frame-ancestors directive, so any site could frame these answers: add frame-ancestors 'none', 'self', or the origins that may frame them`, false},
		{"SecurityHeaders with a CSP that would split the header is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CSP: "default-src 'self';\r\nframe-ancestors 'none'"}))
		},
			"SecurityHeaders: CSP has the byte 0xd at 19, which a header value cannot carry", false},
		{"SecurityHeaders with a referrer policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{ReferrerPolicy: "none"}))
		},
			`SecurityHeaders: ReferrerPolicy "none" is not a referrer policy: use one of no-referrer, no-referrer-when-downgrade, origin, origin-when-cross-origin, same-origin, strict-origin, strict-origin-when-cross-origin, unsafe-url`, false},
		{"SecurityHeaders with a negative HSTS max-age is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSMaxAge: -time.Second}))
		},
			"SecurityHeaders: HSTSMaxAge is -1s, which is not a whole number of seconds: give zero for a year, or whole seconds", false},
		{"SecurityHeaders with an HSTS max-age that is not whole seconds is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSMaxAge: 1500 * time.Millisecond}))
		},
			"SecurityHeaders: HSTSMaxAge is 1.5s, which is not a whole number of seconds: give zero for a year, or whole seconds", false},
		{"SecurityHeaders with preload but not includeSubDomains is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSPreload: true}))
		},
			"SecurityHeaders: HSTSPreload needs HSTSIncludeSubdomains and an HSTSMaxAge of at least a year, or the preload list refuses the host", false},
		{"SecurityHeaders with preload and a max-age under a year is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSPreload: true, HSTSIncludeSubdomains: true, HSTSMaxAge: time.Hour}))
		},
			"SecurityHeaders: HSTSPreload needs HSTSIncludeSubdomains and an HSTSMaxAge of at least a year, or the preload list refuses the host", false},
		{"SecurityHeaders with NoHSTS and an HSTS field is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{NoHSTS: true, HSTSMaxAge: time.Hour}))
		},
			"SecurityHeaders: NoHSTS is given together with an HSTS field: keep one of the two", false},
		{"SecurityHeaders with a Permissions-Policy that is not name=value members is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{PermissionsPolicy: "geolocation"}))
		},
			`SecurityHeaders: PermissionsPolicy "geolocation" has a member that is not name=value: write feature=(allowlist) members separated by commas, as in "geolocation=(), camera=(), microphone=()"`, false},
		{"SecurityHeaders with a Permissions-Policy that leaves a parenthesis open is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{PermissionsPolicy: "camera=(self"}))
		},
			`SecurityHeaders: PermissionsPolicy "camera=(self" leaves a quote or parenthesis open: write feature=(allowlist) members separated by commas, as in "geolocation=(), camera=(), microphone=()"`, false},
		{"SecurityHeaders with NoPermissionsPolicy and a PermissionsPolicy is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{NoPermissionsPolicy: true, PermissionsPolicy: "camera=()"}))
		},
			"SecurityHeaders: NoPermissionsPolicy is given together with PermissionsPolicy: keep one of the two", false},
		{"SecurityHeaders with an opener policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CrossOriginOpenerPolicy: "same-site"}))
		},
			`SecurityHeaders: CrossOriginOpenerPolicy "same-site" is not one of same-origin, same-origin-allow-popups, unsafe-none`, false},
		{"SecurityHeaders with an embedder policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CrossOriginEmbedderPolicy: "require-cors"}))
		},
			`SecurityHeaders: CrossOriginEmbedderPolicy "require-cors" is not one of require-corp, credentialless, unsafe-none`, false},
		{"SecurityHeaders with a resource policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CrossOriginResourcePolicy: "none"}))
		},
			`SecurityHeaders: CrossOriginResourcePolicy "none" is not one of same-site, same-origin, cross-origin`, false},
		{"Options.Decompression with a nil Decoder", func(*bites.App) { here(); bites.New(bites.Options{Decompression: []bites.Decoder{nil}}) },
			"Options.Decompression: Decoders[0] is nil", false},
		{"Options.Decompression with a coding twice", func(*bites.App) {
			here()
			bites.New(bites.Options{Decompression: []bites.Decoder{bites.GzipDecoder(), bites.GzipDecoder()}})
		},
			`Options.Decompression: Decoders[1] has the coding "gzip", as Decoders[0] has: list each coding once`, false},
		{"Decompress with a nil Decoder", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyPtrFree], bites.Decompress(nil)) },
			"POST /x: Decompress: Decoders[0] is nil", false},
		{"Decompress on an Upload route", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[UploadBody], bites.Decompress(), bites.MaxBody(1<<20))
		},
			"POST /x: UploadBody.Body is read as a stream, which the framework does not decode, but the route is given Decompress: a compressed multipart Form, Upload or BodyReader body is not supported, so drop Decompress from this route (an app-wide Options.Decompression leaves such a route alone)", false},
		{"CSRF with no origin on an app with no list is refused when the app gets it", func(a *bites.App) { here(); a.Use(middleware.CSRF(middleware.CSRFOptions{})) },
			`app: Use: CSRF: Origins is empty and the app has no list to take them from: list the full origins of the pages that send forms and scripts to this app ("https://app.example.com"), its own included, in CSRFOptions.Origins, or once for the app, WebSocket routes too, with Options.Origins`, false},
		{"CSRF with no origin on a route of an app with no list is refused at the route", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[Empty], bites.Use(middleware.CSRF(middleware.CSRFOptions{})))
		},
			`POST /x: CSRF: Origins is empty and the app has no list to take them from: list the full origins of the pages that send forms and scripts to this app ("https://app.example.com"), its own included, in CSRFOptions.Origins, or once for the app, WebSocket routes too, with Options.Origins`, false},
		{"CSRF with no origin on an app that allows any origin is refused when the app gets it", func(*bites.App) {
			a := bites.New(bites.Options{AnyOrigin: true})

			a.Use(at(middleware.CSRF(middleware.CSRFOptions{})))
		},
			"app: Use: CSRF: Origins is empty and the app's list is Options.AnyOrigin, which would let every site send requests with the user's cookies: list the origins in CSRFOptions.Origins, or give the app Options.Origins instead", false},
		{"CSRF with the origin * is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"*"}}))
		},
			`CSRF: Origins[0] is "*", which would let every site send requests with the user's cookies: list the origins`, false},
		{"CSRF with an origin that is not a full origin is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io", "app.example.com"}}))
		},
			`CSRF: Origins[1] "app.example.com" is not a full origin: it must start with http:// or https://`, false},
		{"CSRF with a cookie name that is not a token is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io"}, Cookie: "my csrf"}))
		},
			`CSRF: Cookie "my csrf" is not a cookie name: use an HTTP token`, false},
		{"CSRF with a prefixed cookie and NotSecure is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io"}, Cookie: "__Host-x", NotSecure: true}))
		},
			`CSRF: Cookie "__Host-x" has a prefix browsers accept only with Secure: drop the prefix or NotSecure`, false},
		{"CSRF with a header that is not a token is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io"}, Header: "X CSRF"}))
		},
			`CSRF: Header "X CSRF" is not an HTTP header name`, false},
	})
}

// coding is an Encoder that only names a coding, for the refusals of WithCompression.
type coding string

func (c coding) Coding() string                { return string(c) }
func (c coding) Encode(dst, src []byte) []byte { return append(dst, src...) }

// Types whose JSONSchema method is wrong in each way a refusal names (ADR 0076).
type (
	BodyPtrFree struct{ Body struct{ A int } }
	UploadBody  struct{ Body bites.Upload }
)
