package bites_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
)

// The rows of the refusal table of ADR 0007 for a route and its scope: the handler, the method and
// pattern, Routers and their policies, Static, ServeMetrics and the API document's route, what the
// document needs of a route, and what comes after Check. A route that states no policy, Public
// under a policy and Policy beside Public do not compile (testdata/compilefail). The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

// registerTwins registers two routes whose outputs are different types with one name and one
// package path, which no stable component name can tell apart.
func registerTwins(a *bites.App) {
	{
		type Twin struct{ A int }
		a.Public().Get("/a", func(context.Context, Empty) (Twin, error) { return Twin{}, nil })
	}
	{
		type Twin struct{ B int }
		a.Public().Get("/b", func(context.Context, Empty) (Twin, error) { return Twin{}, nil })
	}
}

func TestEveryMistakeInARouteOrItsScopeIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_route_test.go", []refusal{
		{"a nil handler", func(a *bites.App) { here(); a.Public().Get("/x", (func(context.Context, Empty) (Empty, error))(nil)) },
			"GET /x: the handler is nil", false},
		{"a typed route with no method", func(a *bites.App) { here(); a.Public().Handle("", "/x", ok[Empty]) },
			" /x: a typed route needs a method; a method-less pattern is for mounting a plain http.Handler", false},
		{"a method that is not a token", func(a *bites.App) { here(); a.Public().Handle("GE T", "/x", ok[Empty]) },
			`invalid method "GE T" registered at refusal_route_test.go:%d: a method is a token`, true},
		{"a pattern without a leading slash", func(a *bites.App) { here(); a.Public().Get("x", ok[Empty]) },
			`invalid pattern "x" registered at refusal_route_test.go:%d: must start with '/'`, true},
		{"a group route pattern without a leading slash", func(a *bites.App) { here(); a.Public().Group("/api").Get("users", ok[Empty]) },
			`GET /apiusers: the pattern "users" does not start with '/': write "/users" (or "" for the group's own path)`, false},
		{"two patterns that match the same requests", func(a *bites.App) {
			hereFirst()
			a.Public().Get("/dup", ok[Empty])
			here()
			a.Public().Get("/dup", ok[Empty])
		},
			`pattern "GET /dup" (registered at refusal_route_test.go:%d) conflicts with pattern "GET /dup" (registered at refusal_route_test.go:%d): they match the same requests`, true},
		{"a group prefix without a slash", func(a *bites.App) { here(); a.Public().Group("admin") },
			"group \"admin\": a group prefix starts with a slash and does not end with one; to give options to routes that share no prefix, keep them in a []bites.RouteOption and pass it to each route with opts...", false},
		{"a group prefix that takes the rest of the path", func(a *bites.App) { here(); a.Public().Group("/files/{path...}") },
			"group \"/files/{path...}\": a group prefix may hold {name}, one segment of the path, and not {name...} or {$}, which end a pattern: a route under the group could not follow them; put the catch-all in the route's own pattern", false},
		{"a group prefix that repeats a wildcard of the prefix it is made from", func(a *bites.App) { here(); a.Public().Group("/orgs/{org}").Group("/teams/{org}") },
			"group \"/orgs/{org}/teams/{org}\": the prefix repeats {org}, which an enclosing prefix already names: a name is one value of the path, so rename the inner one", false},
		{"a route pattern that repeats a wildcard of its group's prefix", func(a *bites.App) { here(); a.Public().Group("/orgs/{org}").Get("/members/{org}", ok[Empty]) },
			"GET /orgs/{org}/members/{org}: the pattern repeats {org}, which the prefix \"/orgs/{org}\" already names: every route under the group has it, so read it in the Input with a path:\"org\" field, or rename this wildcard", false},
		{"a route pattern that ends in a slash", func(a *bites.App) { here(); a.Public().Group("/users").Get("/", ok[Empty]) },
			"GET /users/: the pattern \"/\" ends in a slash, which matches every path below it, not only this one: write \"/{$}\" for the path itself (under a group, \"\" is the group's own path), or \"/{rest...}\" for the path and everything under it", false},
		{"a route MaxBody of zero", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.MaxBody(0)) },
			"GET /x: MaxBody(0) is not a limit: it must be a positive number of bytes", false},
		{"a route BodyTimeout below zero", func(a *bites.App) { here(); a.Public().Post("/x", ok[Empty], bites.BodyTimeout(-time.Second)) },
			"POST /x: BodyTimeout(-1s) is not a limit: it must be a positive duration", false},
		{"a route of a group with a nil option", func(a *bites.App) { here(); a.Public().Group("/g").Get("/x", ok[Empty], nil) },
			"GET /g/x: an option is nil", false},
		{"a zero Policy given to Require", func(a *bites.App) { here(); a.Require(bites.Policy{}) },
			"Require: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes", false},
		{"a zero Policy among more given to a Router's Require", func(a *bites.App) { here(); a.Public().Require(bites.Allow(allowAll), bites.Policy{}) },
			"Require: policy 2 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes", false},
		{"a nil policy function", func(a *bites.App) { here(); bites.Allow[struct{}](nil) },
			"Allow: the policy is nil: give the function that decides who may call the route, or use app.Public() if anyone may", false},
		{"a route on a nil Router", func(a *bites.App) { var r *bites.Router; here(); r.Get("/x", ok[Empty]) },
			"Router.Get: the Router is nil: get one from app.Public() or app.Require(policy)", false},
		{"a route added after Check", func(a *bites.App) {
			r := a.Public()
			_ = a.Check()
			here()
			r.Get("/late", ok[Empty])
		}, "route GET /late registered at refusal_route_test.go:%d after Check, which has compiled every route already: add every route before Check, ListenAndServe, Serve or bitetest.New", true},
		{"Use on a Router after Check", func(a *bites.App) {
			r := a.Public().Group("/g")
			_ = a.Check()
			here()
			r.Use(passthru)
		}, `group "/g": Use is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New`, false},
		{"app Provide after Check", func(a *bites.App) { _ = a.Check(); here(); a.Provide(provA) },
			"app: Provide is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a second Provider of one type on one Router", func(a *bites.App) { r := a.Public(); r.Provide(provA); here(); r.Provide(provA) },
			"router (made at refusal_route_test.go:%[1]d): Provide[PA]: this scope already has a Provider of PA (at refusal_route_test.go:%[1]d); a scope has one Provider for a type\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"MaxInFlight of zero", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[UploadIn], bites.MaxBody(1<<20), bites.MaxInFlight(0))
		},
			"POST /x: MaxInFlight(0) is not a limit: it must be a positive number of uploads", false},
		{"MaxParts of zero", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[UploadIn], bites.MaxBody(1<<20), bites.MaxParts(0))
		},
			"POST /x: MaxParts(0) is not a limit: it must be a positive number of parts", false},
		{"Static with both Root and FS", func(a *bites.App) {
			here()
			a.Public().Static("/s", bites.Static{Root: &os.Root{}, FS: fstest.MapFS{}})
		},
			"Static /s: give exactly one of Root and FS", false},
		{"Static with neither Root nor FS", func(a *bites.App) { here(); a.Public().Static("/s", bites.Static{}) },
			"Static /s: give exactly one of Root and FS", false},
		{"Static with a prefix that ends in a slash", func(a *bites.App) { here(); a.Public().Static("/s/", bites.Static{FS: fstest.MapFS{}}) },
			`Static /s/: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"Static with a wildcard in its prefix", func(a *bites.App) { here(); a.Public().Static("/{tenant}", bites.Static{FS: fstest.MapFS{}}) },
			`Static /{tenant}: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"a group Static with a prefix that has no slash", func(a *bites.App) {
			g := a.Public().Group("/g")
			here()
			g.Static("s", bites.Static{FS: fstest.MapFS{}})
		},
			`Static /gs: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"Static with an Index that has a slash", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}, Index: "pages/index.html"}))
		},
			`Static /s: Index "pages/index.html" is not a plain file name: give a name with no slash, such as index.html`, false},
		{"Static with a Fallback that does not exist", func(a *bites.App) {
			here()
			a.Public().Static("/", bites.Static{FS: fstest.MapFS{}, Fallback: "index.html"})
		},
			`Static /: Fallback "index.html" is not a regular file in the directory: a fallback that does not exist would answer every navigation with a 404`, false},
		{"Static with a Fallback that leaves the directory", func(a *bites.App) {
			a.Public().Static("/", at(bites.Static{FS: fstest.MapFS{}, Fallback: "../index.html"}))
		},
			`Static /: Fallback "../index.html" is not a file name inside the directory`, false},
		{"Static with a negative MaxAge", func(a *bites.App) {
			here()
			a.Public().Static("/s", bites.Static{FS: fstest.MapFS{}, MaxAge: -time.Second})
		},
			"Static /s: MaxAge(-1s) is not a cache lifetime: give whole seconds, or zero for no-cache", false},
		{"Static with a MaxAge under a second", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}, MaxAge: 500 * time.Millisecond}))
		},
			"Static /s: MaxAge(500ms) is not a cache lifetime: give whole seconds, or zero for no-cache", false},
		{"Static with a Summary", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.Summary("files"))
		},
			"Static /s: Summary, Description, OperationID and Returns describe an operation of the API document, which leaves static files out; Tag is accepted and ignored", false},
		{"Static whose route conflicts with another", func(a *bites.App) {
			func() { hereFirst(); a.Public().Static("/s", bites.Static{FS: fstest.MapFS{}}) }()
			func() { here(); a.Public().Static("/s", bites.Static{FS: fstest.MapFS{}}) }()
		}, `pattern "GET /s/{path...}" (registered at refusal_route_test.go:%[1]d) conflicts with pattern "GET /s/{path...}" (registered at refusal_route_test.go:%[2]d): they match the same requests`, true},
		{"ServeMetrics with a nil Metrics", func(a *bites.App) { here(); observe.ServeMetrics(a.Public(), "/metrics", nil) },
			"ServeMetrics /metrics: the Metrics is nil: make one with NewMetrics and give the same one to Options.Observers", false},
		{"ServeMetrics at a path with no slash", func(a *bites.App) { here(); observe.ServeMetrics(a.Public(), "metrics", observe.NewMetrics()) },
			"ServeMetrics metrics: the path must start with a slash and have no wildcard, query or fragment", false},
		{"ServeMetrics at a path a route already has", func(a *bites.App) {
			a.Public().Get(atFirst("/metrics"), ok[Empty])
			observe.ServeMetrics(a.Public(), at("/metrics"), observe.NewMetrics())
		},
			`pattern "GET /metrics" (registered at refusal_route_test.go:%[1]d) conflicts with pattern "GET /metrics" (registered at refusal_route_test.go:%[2]d): they match the same requests`, true},
		{"an option that describes an operation, given to the API document's route, is refused", func(a *bites.App) {
			here()
			a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"}, bites.Summary("the doc"))
		},
			"OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Use and UseEach", false},
		{"an empty Summary", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Summary(" ")) },
			"GET /x: Summary is empty", false},
		{"an empty Description", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Description("")) },
			"GET /x: Description is empty", false},
		{"a Summary on an Undocumented route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Summary("s"), bites.Undocumented()) },
			"GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"an OperationID on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.OperationID("x"), bites.Undocumented())
		},
			"GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"an OperationID a client generator cannot name a method by", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.OperationID("list users")) },
			`GET /x: OperationID "list users" is not an operationId a client generator can name a method by: start with a letter and use letters, digits, '_', '.' and '-'`, false},
		{"two OperationIDs a client generator makes one method of", func(a *bites.App) {
			a.Public().Get(atFirst("/a"), ok[Empty], bites.OperationID("listUsers"))
			a.Public().Get(at("/b"), ok[Empty], bites.OperationID("list_users"))
		},
			`GET /b: OperationID "list_users" names the same method of a generated client as the operationId "listUsers" of the route registered at refusal_route_test.go:%[2]d (given with OperationID): give each operation its own` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"two routes whose method and path make one operationId", func(a *bites.App) {
			a.Public().Get(atFirst("/x"), ok[Empty])
			a.Public().Get(at("/x/{$}"), ok[Empty])
		},
			`GET /x/{$}: the operationId made from the method and path, "getX", names the same method of a generated client as the operationId "getX" of the route registered at refusal_route_test.go:%[2]d (made from its method and path): give this route its own with OperationID` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"a Tag with no name", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Tag()) },
			"GET /x: Tag is given no name", false},
		{"a Tag with an empty name", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Tag("a", "")) },
			"GET /x: Tag is given an empty name", false},
		{"two paths that differ only in their wildcard names", func(a *bites.App) {
			a.Public().Get(atFirst("/u/{id}"), ok[GetUser])
			a.Public().Post(at("/u/{uid}"), ok[GetUser])
		},
			"POST /u/{uid}: the API document would hold /u/{uid} and /u/{id} as two paths, but OpenAPI treats paths that differ only in the names of their wildcards as one: use the same wildcard names in both (the other is registered at refusal_route_test.go:%[2]d)\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"OpenAPI called twice", func(a *bites.App) {
			a.Public().OpenAPI(atFirst("/d"), bites.Info{Title: "t", Version: "1"})
			a.Public().OpenAPI(at("/e"), bites.Info{Title: "t", Version: "1"})
		},
			"OpenAPI /e: the document is already served at /d (registered at refusal_route_test.go:%[2]d)\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"OpenAPI at a path with no slash", func(a *bites.App) { here(); a.Public().OpenAPI("d", bites.Info{Title: "t", Version: "1"}) },
			"OpenAPI d: the path must start with a slash and have no wildcard, query or fragment", false},
		{"OpenAPI with no title", func(a *bites.App) { here(); a.Public().OpenAPI("/d", bites.Info{Version: "1"}) },
			"OpenAPI /d: Info.Title is empty: OpenAPI requires a title", false},
		{"OpenAPI with no version", func(a *bites.App) { here(); a.Public().OpenAPI("/d", bites.Info{Title: "t"}) },
			"OpenAPI /d: Info.Version is empty: OpenAPI requires the version of the API (not of OpenAPI)", false},
		{"OpenAPI with a server of no URL", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{Description: "production"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "" is empty: give the URL the API is served at, such as https://api.example.com or /api`, false},
		{"OpenAPI with a server URL that ends with a slash", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://api.example.com/"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://api.example.com/" ends with a slash, and every path of the document begins with one, so a client would ask for //...: drop the trailing slash`, false},
		{"OpenAPI with a server URL of the root path", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "/" is "/", which OpenAPI reads when servers is absent: leave Servers out`, false},
		{"OpenAPI with a server variable", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://{region}.example.com"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://{region}.example.com" has a server variable, which is not supported: write the URL in full`, false},
		{"OpenAPI with a server URL with a query", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://api.example.com?v=1"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://api.example.com?v=1" has a query or a fragment: a server URL is scheme://host[:port][/path] or /path`, false},
		{"OpenAPI with a server URL that is not http or https", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "api.example.com/v1"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "api.example.com/v1" is neither an http or https URL nor a path that starts with a slash`, false},
		{"OpenAPI with a server URL with a userinfo", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://ada:pw@api.example.com"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://ada:pw@api.example.com" has a host that is not a host name, an IPv4 address or a bracketed IPv6 address with an optional port (a userinfo or a space is refused)`, false},
		{"OpenAPI with a server path that climbs out", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api/../admin"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "/api/../admin" has a path that is not an absolute path of RFC 3986 path characters with no empty, "." or ".." segment`, false},
		{"OpenAPI with a server URL given twice", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api"}, {URL: "/api", Description: "again"}}})
		},
			`OpenAPI /d: Info.Servers[1].URL "/api" is given twice (also Servers[0])`, false},
		{"a schema namer that gives two types one name", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Same" }})
			a.Public().Get("/a", outOf[docAdmin])
			a.Public().Get("/b", outOf[docMsg])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer gave github.com/nevindra/bites_test.docAdmin and github.com/nevindra/bites_test.docMsg the same name "Same", but each component needs its own`, false},
		{"a schema namer name with a character a component name cannot have", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Commitment List" }})
			a.Public().Get("/a", outOf[docAdmin])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer named github.com/nevindra/bites_test.docAdmin "Commitment List", but a component name may use only A-Z a-z 0-9 . - and _`, false},
		{"a schema namer name that another type has by default", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, n string) string {
				if n == "docAdmin" {
					return "docMsg"
				}
				return ""
			}})
			a.Public().Get("/a", outOf[docAdmin])
			a.Public().Get("/b", outOf[docMsg])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer named github.com/nevindra/bites_test.docAdmin "docMsg", which is the name github.com/nevindra/bites_test.docMsg has without it: name both or neither`, false},
		{"two types the document cannot name apart", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1"})
			registerTwins(a)
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: two different types are both named github.com.nevindra.bites_test.Twin in package "github.com/nevindra/bites_test", so they cannot get distinct component names; give one of them another name`, false},
	})
}

func TestTwoTypesGivenOneSchemaNameAreRefusedByCheckAndNotWhenTheAppStarts(t *testing.T) {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Public().OpenAPI("/d", bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Same" }})
	a.Public().Get("/a", outOf[docAdmin])
	a.Public().Get("/b", outOf[docMsg])
	err := a.Check()
	if err == nil || !strings.Contains(err.Error(), `OpenAPI /d: the API document cannot be built`) {
		t.Fatalf("Check returned %v, want the refusal of the document", err)
	}
}
