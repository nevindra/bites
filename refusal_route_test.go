package bites_test

import (
	"context"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for a route and its scope: the handler, the method and
// pattern, groups and their options, Static, ServeMetrics and the API document's route, what the
// document needs of a route, a route that states no policy, and what must come before a scope's
// first route. The harness (here, at, the runner and the shared fixtures) is refusal_test.go.

// registerTwins registers two routes whose outputs are different types with one name and one
// package path, which no stable component name can tell apart.
func registerTwins(a *bites.App) {
	{
		type Twin struct{ A int }
		a.Get("/a", func(context.Context, Empty) (Twin, error) { return Twin{}, nil })
	}
	{
		type Twin struct{ B int }
		a.Get("/b", func(context.Context, Empty) (Twin, error) { return Twin{}, nil })
	}
}

func TestEveryMistakeInARouteOrItsScopeIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_route_test.go", []refusal{
		{"a nil handler", func(a *bites.App) { here(); a.Get("/x", (func(context.Context, Empty) (Empty, error))(nil)) },
			"GET /x: the handler is nil", false},
		{"a typed route with no method", func(a *bites.App) { here(); a.Handle("", "/x", ok[Empty]) },
			" /x: a typed route needs a method; a method-less pattern is for mounting a plain http.Handler", false},
		{"a method that is not a token", func(a *bites.App) { here(); a.Handle("GE T", "/x", ok[Empty]) },
			`invalid method "GE T" registered at refusal_route_test.go:%d: a method is a token`, true},
		{"a pattern without a leading slash", func(a *bites.App) { here(); a.Get("x", ok[Empty]) },
			`invalid pattern "x" registered at refusal_route_test.go:%d: must start with '/'`, true},
		{"two patterns that match the same requests", func(a *bites.App) { hereFirst(); a.Get("/dup", ok[Empty]); here(); a.Get("/dup", ok[Empty]) },
			`pattern "GET /dup" (registered at refusal_route_test.go:%d) conflicts with pattern "GET /dup" (registered at refusal_route_test.go:%d): they match the same requests`, true},
		{"a group prefix without a slash", func(a *bites.App) { here(); a.Group("admin") },
			"group \"admin\": a group prefix starts with a slash, does not end with one, and has no wildcard; to give options to routes that share no prefix, bundle them once with bites.Options(...) and pass that to each route", false},
		{"a group MaxBody of zero", func(a *bites.App) { here(); a.Group("/g", bites.MaxBody(0)) },
			`group "/g": MaxBody(0) is not a limit: it must be a positive number of bytes`, false},
		{"a nested group MaxBody below zero", func(a *bites.App) { here(); a.Group("/g", bites.MaxBody(5)).Group("/n", bites.MaxBody(-1)) },
			`group "/g/n": MaxBody(-1) is not a limit: it must be a positive number of bytes`, false},
		{"a group BodyTimeout of zero", func(a *bites.App) { here(); a.Group("/g", bites.BodyTimeout(0)) },
			`group "/g": BodyTimeout(0s) is not a limit: it must be a positive duration`, false},
		{"a nil group option", func(a *bites.App) { here(); a.Group("/g", nil) },
			`group "/g": an option is nil`, false},
		{"a route MaxBody of zero", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.MaxBody(0)) },
			"GET /x: MaxBody(0) is not a limit: it must be a positive number of bytes", false},
		{"a route BodyTimeout below zero", func(a *bites.App) { here(); a.Post("/x", ok[Empty], bites.BodyTimeout(-time.Second)) },
			"POST /x: BodyTimeout(-1s) is not a limit: it must be a positive duration", false},
		{"a route of a group with a nil option", func(a *bites.App) { here(); a.Group("/g", bites.MaxBody(5)).Get("/x", ok[Empty], nil) },
			"GET /g/x: an option is nil", false},
		{"group Use after a route of the group", func(a *bites.App) {
			g := a.Group("/g")
			func() { here(); g.Get("/x", ok[Empty]) }()
			func() { hereFirst(); g.Use(passthru) }()
		}, `group "/g": Use is called after GET /g/x (at refusal_route_test.go:%d) was registered in this group, so it would not reach it: move Use above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"group Use after a child group", func(a *bites.App) {
			g := a.Group("/g")
			func() { here(); g.Group("/c") }()
			func() { hereFirst(); g.Use(passthru) }()
		}, `group "/g": Use is called after the group "/g/c" (at refusal_route_test.go:%d) was registered in this group, so it would not reach it: move Use above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"app UseEach after a route", func(a *bites.App) {
			func() { here(); a.Get("/x", ok[Empty]) }()
			func() { hereFirst(); a.UseEach(refuseAll) }()
		}, "app: UseEach is called after GET /x (at refusal_route_test.go:%d) was registered, so it would not reach it: move UseEach above it\n\tregistered at refusal_route_test.go:%d", true},
		{"app UseEach after a group", func(a *bites.App) {
			func() { here(); a.Group("/g") }()
			func() { hereFirst(); a.UseEach(refuseAll) }()
		}, `app: UseEach is called after the group "/g" (at refusal_route_test.go:%d) was registered, so it would not reach it: move UseEach above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"group UseEach after a route of the group", func(a *bites.App) {
			g := a.Group("/g")
			func() { here(); g.Get("/x", ok[Empty]) }()
			func() { hereFirst(); g.UseEach(refuseAll) }()
		}, `group "/g": UseEach is called after GET /g/x (at refusal_route_test.go:%d) was registered in this group, so it would not reach it: move UseEach above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"app UseEach after OpenAPI", func(a *bites.App) {
			func() { here(); a.OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"}) }()
			func() { hereFirst(); a.UseEach(refuseAll) }()
		}, "app: UseEach is called after OpenAPI /openapi.json (at refusal_route_test.go:%d) was registered, so it would not reach it: move UseEach above it\n\tregistered at refusal_route_test.go:%d", true},
		{"app UseEach after ServeMetrics", func(a *bites.App) {
			func() { here(); a.ServeMetrics("/metrics", bites.NewMetrics()) }()
			func() { hereFirst(); a.UseEach(refuseAll) }()
		}, "app: UseEach is called after ServeMetrics /metrics (at refusal_route_test.go:%d) was registered, so it would not reach it: move UseEach above it\n\tregistered at refusal_route_test.go:%d", true},
		{"group Provide after a route of the group", func(a *bites.App) {
			g := a.Group("/g")
			func() { here(); g.Get("/x", ok[Empty]) }()
			func() { hereFirst(); g.Provide(provA) }()
		}, `group "/g": Provide is called after GET /g/x (at refusal_route_test.go:%d) was registered in this group, so it would not reach it: move Provide above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"group Provide after a child group", func(a *bites.App) {
			g := a.Group("/g")
			func() { here(); g.Group("/c") }()
			func() { hereFirst(); g.Provide(provA) }()
		}, `group "/g": Provide is called after the group "/g/c" (at refusal_route_test.go:%d) was registered in this group, so it would not reach it: move Provide above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"group Override after a route of the group", func(a *bites.App) {
			a.Provide(provA)
			g := a.Group("/g")
			func() { here(); g.Get("/x", ok[Empty]) }()
			func() { hereFirst(); g.Override(provA) }()
		}, `group "/g": Override is called after GET /g/x (at refusal_route_test.go:%d) was registered in this group, so it would not reach it: move Override above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"app Provide after a route", func(a *bites.App) {
			func() { here(); a.Get("/x", ok[Empty]) }()
			func() { hereFirst(); a.Provide(provA) }()
		}, "app: Provide is called after GET /x (at refusal_route_test.go:%d) was registered, which was checked without it: move Provide above it\n\tregistered at refusal_route_test.go:%d", true},
		{"app Provide after a group", func(a *bites.App) {
			func() { here(); a.Group("/g") }()
			func() { hereFirst(); a.Provide(provA) }()
		}, `app: Provide is called after the group "/g" (at refusal_route_test.go:%d) was registered, which was checked without it: move Provide above it` + "\n\tregistered at refusal_route_test.go:%d", true},
		{"MaxInFlight of zero", func(a *bites.App) { here(); a.Post("/x", ok[UploadIn], bites.MaxBody(1<<20), bites.MaxInFlight(0)) },
			"POST /x: MaxInFlight(0) is not a limit: it must be a positive number of uploads", false},
		{"a group MaxInFlight below zero", func(a *bites.App) { here(); a.Group("/g", bites.MaxInFlight(-1)) },
			`group "/g": MaxInFlight(-1) is not a limit: it must be a positive number of uploads`, false},
		{"MaxParts of zero", func(a *bites.App) { here(); a.Post("/x", ok[UploadIn], bites.MaxBody(1<<20), bites.MaxParts(0)) },
			"POST /x: MaxParts(0) is not a limit: it must be a positive number of parts", false},
		{"Static with both Root and FS", func(a *bites.App) { here(); a.Static("/s", bites.Static{Root: &os.Root{}, FS: fstest.MapFS{}}) },
			"Static /s: give exactly one of Root and FS", false},
		{"Static with neither Root nor FS", func(a *bites.App) { here(); a.Static("/s", bites.Static{}) },
			"Static /s: give exactly one of Root and FS", false},
		{"Static with a prefix that ends in a slash", func(a *bites.App) { here(); a.Static("/s/", bites.Static{FS: fstest.MapFS{}}) },
			`Static /s/: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"Static with a wildcard in its prefix", func(a *bites.App) { here(); a.Static("/{tenant}", bites.Static{FS: fstest.MapFS{}}) },
			`Static /{tenant}: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"a group Static with a prefix that has no slash", func(a *bites.App) { g := a.Group("/g"); here(); g.Static("s", bites.Static{FS: fstest.MapFS{}}) },
			`Static /gs: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"Static with an Index that has a slash", func(a *bites.App) {
			a.Static("/s", at(bites.Static{FS: fstest.MapFS{}, Index: "pages/index.html"}))
		},
			`Static /s: Index "pages/index.html" is not a plain file name: give a name with no slash, such as index.html`, false},
		{"Static with a Fallback that does not exist", func(a *bites.App) { here(); a.Static("/", bites.Static{FS: fstest.MapFS{}, Fallback: "index.html"}) },
			`Static /: Fallback "index.html" is not a regular file in the directory: a fallback that does not exist would answer every navigation with a 404`, false},
		{"Static with a Fallback that leaves the directory", func(a *bites.App) {
			a.Static("/", at(bites.Static{FS: fstest.MapFS{}, Fallback: "../index.html"}))
		},
			`Static /: Fallback "../index.html" is not a file name inside the directory`, false},
		{"Static with a negative MaxAge", func(a *bites.App) { here(); a.Static("/s", bites.Static{FS: fstest.MapFS{}, MaxAge: -time.Second}) },
			"Static /s: MaxAge(-1s) is not a cache lifetime: give whole seconds, or zero for no-cache", false},
		{"Static with a MaxAge under a second", func(a *bites.App) {
			a.Static("/s", at(bites.Static{FS: fstest.MapFS{}, MaxAge: 500 * time.Millisecond}))
		},
			"Static /s: MaxAge(500ms) is not a cache lifetime: give whole seconds, or zero for no-cache", false},
		{"Static with a Summary", func(a *bites.App) {
			a.Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.Summary("files"))
		},
			"Static /s: Summary, Description, OperationID and Returns describe an operation of the API document, which leaves static files out; Tag is accepted and ignored", false},
		{"Static whose route conflicts with another", func(a *bites.App) {
			func() { hereFirst(); a.Static("/s", bites.Static{FS: fstest.MapFS{}}) }()
			func() { here(); a.Static("/s", bites.Static{FS: fstest.MapFS{}}) }()
		}, `pattern "GET /s/{path...}" (registered at refusal_route_test.go:%[1]d) conflicts with pattern "GET /s/{path...}" (registered at refusal_route_test.go:%[2]d): they match the same requests`, true},
		{"ServeMetrics with a nil Metrics", func(a *bites.App) { here(); a.ServeMetrics("/metrics", nil) },
			"ServeMetrics /metrics: the Metrics is nil: make one with NewMetrics and give the same one to WithObserver", false},
		{"ServeMetrics at a path with no slash", func(a *bites.App) { here(); a.ServeMetrics("metrics", bites.NewMetrics()) },
			"ServeMetrics metrics: the path must start with a slash and have no wildcard, query or fragment", false},
		{"ServeMetrics at a path a route already has", func(a *bites.App) {
			a.Get(atFirst("/metrics"), ok[Empty])
			a.ServeMetrics(at("/metrics"), bites.NewMetrics())
		},
			`pattern "GET /metrics" (registered at refusal_route_test.go:%[1]d) conflicts with pattern "GET /metrics" (registered at refusal_route_test.go:%[2]d): they match the same requests`, true},
		{"a route that states no policy is refused, saying what to add", func(*bites.App) { b := bites.New(); here(); b.Get("/users/{id}", ok[idPathSection]) },
			"GET /users/{id}: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())", false},
		{"a route of a group that states no policy is refused", func(*bites.App) { b := bites.New(); g := b.Group("/g"); here(); g.Post("/x", ok[Empty]) },
			"POST /g/x: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())", false},
		{"a WebSocket route that states no policy is refused", func(*bites.App) { b := bites.New(); here(); b.WebSocket("/ws", wsOK) },
			"WebSocket /ws: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())", false},
		{"a Static route that states no policy is refused", func(*bites.App) { b := bites.New(); here(); b.Static("/assets", bites.Static{FS: fstest.MapFS{}}) },
			"Static /assets: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())", false},
		{"the API document's route that states no policy is refused", func(*bites.App) {
			b := bites.New()
			here()
			b.OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		},
			"OpenAPI /openapi.json: the route states no policy: give it bites.Policy(fn) to say who may read it, or bites.Public() if anyone may, after its other arguments, or state one for the whole app with app.Policy(fn) or app.Public() above it", false},
		{"the metrics page that states no policy is refused", func(*bites.App) { b := bites.New(); here(); b.ServeMetrics("/metrics", bites.NewMetrics()) },
			"ServeMetrics /metrics: the route states no policy: give it bites.Policy(fn) to say who may read it, or bites.Public() if anyone may, after its other arguments, or state one for the whole app with app.Policy(fn) or app.Public() above it", false},
		{"an option that describes an operation, given to the API document's route, is refused", func(a *bites.App) {
			here()
			a.OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"}, bites.Summary("the doc"))
		},
			"OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Policy, Public, Provide, Override, Use and UseEach", false},
		{"a nil policy as an option is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Policy[struct{}](nil)) },
			"GET /x: Policy: the policy is nil: give the function that decides who may call the route, or Public() if anyone may", false},
		{"a nil policy on the app is refused", func(*bites.App) { b := bites.New(); here(); b.Policy[struct{}](nil) },
			"app: Policy: the policy is nil: give the function that decides who may call the route, or Public() if anyone may", false},
		{"a nil policy on a group is refused", func(a *bites.App) { g := a.Group("/g"); here(); g.Policy[struct{}](nil) },
			`group "/g": Policy: the policy is nil: give the function that decides who may call the route, or Public() if anyone may`, false},
		{"Public and then Policy on one route is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Public(), bites.Policy(allowAll)) },
			"GET /x: Policy: this scope also states Public (at refusal_route_test.go:%[1]d); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"Policy and then Public on one route is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Policy(allowAll), bites.Public()) },
			"GET /x: Public: this scope also states Policy (at refusal_route_test.go:%[1]d); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"Public and Policy on the app are refused", func(*bites.App) { b := bites.New(); hereFirst(); b.Public(); here(); b.Policy(allowAll) },
			"app: Policy: this scope also states Public (at refusal_route_test.go:%[2]d); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"a Public route in a group that states a policy is refused, saying where to register it", func(*bites.App) {
			b := bites.New()
			hereFirst()
			g := b.Group("/admin", bites.Policy(allowAll))
			here()
			g.Post("/sign-in", ok[Empty], bites.Public())
		},
			"POST /admin/sign-in: Public: an enclosing scope states Policy (at refusal_route_test.go:%[2]d), and a route inside it cannot be opened: register this route outside that scope, on the app or on a group made with Public() (a group may have the same prefix: app.Group(prefix, bites.Public()))\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"a Public group inside an app that states a policy is refused", func(*bites.App) {
			b := bites.New()
			hereFirst()
			b.Policy(allowAll)
			here()
			b.Group("/open", bites.Public())
		},
			`group "/open": Public: an enclosing scope states Policy (at refusal_route_test.go:%[2]d), and a route inside it cannot be opened: register this route outside that scope, on the app or on a group made with Public() (a group may have the same prefix: app.Group(prefix, bites.Public()))` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"Group.Public inside a group that states a policy is refused", func(*bites.App) {
			b := bites.New()
			hereFirst()
			g := b.Group("/admin", bites.Policy(allowAll)).Group("/open")
			here()
			g.Public()
		},
			`group "/admin/open": Public: an enclosing scope states Policy (at refusal_route_test.go:%[2]d), and a route inside it cannot be opened: register this route outside that scope, on the app or on a group made with Public() (a group may have the same prefix: app.Group(prefix, bites.Public()))` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"app Policy after a route is refused", func(*bites.App) {
			b := bites.New()
			b.Public()
			hereFirst()
			b.Get("/x", ok[Empty])
			here()
			b.Policy(allowAll)
		},
			"app: Policy is called after GET /x (at refusal_route_test.go:%[2]d) was registered, which was checked without it: move Policy above it\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"app Public after the API document's route is refused", func(*bites.App) {
			b := bites.New()
			hereFirst()
			b.OpenAPI("/d", bites.Info{Title: "t", Version: "1"}, bites.Public())
			here()
			b.Public()
		},
			"app: Public is called after OpenAPI /d (at refusal_route_test.go:%[2]d) was registered, which was checked without it: move Public above it\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"group Policy after a route of the group is refused", func(a *bites.App) {
			g := a.Group("/g")
			hereFirst()
			g.Get("/x", ok[Empty])
			here()
			g.Policy(allowAll)
		},
			`group "/g": Policy is called after GET /g/x (at refusal_route_test.go:%[2]d) was registered in this group, so it would not reach it: move Policy above it` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"a Summary given to a group", func(a *bites.App) { here(); a.Group("/g", bites.Summary("s")) },
			`group "/g": Summary is given to a group, but one summary cannot describe every operation in it: give it to each route`, false},
		{"a Description given to a group", func(a *bites.App) { here(); a.Group("/g", bites.Description("s")) },
			`group "/g": Description is given to a group, but one description cannot describe every operation in it: give it to each route`, false},
		{"an empty Summary", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Summary(" ")) },
			"GET /x: Summary is empty", false},
		{"an empty Description", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Description("")) },
			"GET /x: Description is empty", false},
		{"a Summary on an Undocumented route", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Summary("s"), bites.Undocumented()) },
			"GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"a Description on a route of an Undocumented group", func(a *bites.App) {
			a.Group("/g", bites.Undocumented()).Get(at("/x"), ok[Empty], bites.Description("d"))
		},
			"GET /g/x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"an OperationID on an Undocumented route", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.OperationID("x"), bites.Undocumented()) },
			"GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"a nil option in Options", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Options(bites.Tag("t"), nil)) },
			"GET /x: Options: option 2 is nil", false},
		{"a Summary inside an Options given to a group", func(a *bites.App) { here(); a.Group("/g", bites.Options(bites.Tag("t"), bites.Summary("s"))) },
			`group "/g": Summary is given to a group, but one summary cannot describe every operation in it: give it to each route`, false},
		{"a MaxBody(0) inside an Options", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Options(bites.MaxBody(0))) },
			"GET /x: MaxBody(0) is not a limit: it must be a positive number of bytes", false},
		{"an OperationID given to a group", func(a *bites.App) { here(); a.Group("/g", bites.OperationID("x")) },
			`group "/g": OperationID is given to a group, but an operationId names one operation: give it to each route`, false},
		{"an OperationID a client generator cannot name a method by", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.OperationID("list users")) },
			`GET /x: OperationID "list users" is not an operationId a client generator can name a method by: start with a letter and use letters, digits, '_', '.' and '-'`, false},
		{"two OperationIDs a client generator makes one method of", func(a *bites.App) {
			a.Get(atFirst("/a"), ok[Empty], bites.OperationID("listUsers"))
			a.Get(at("/b"), ok[Empty], bites.OperationID("list_users"))
		},
			`GET /b: OperationID "list_users" names the same method of a generated client as the operationId "listUsers" of the route registered at refusal_route_test.go:%[2]d (given with OperationID): give each operation its own` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"two routes whose method and path make one operationId", func(a *bites.App) {
			a.Get(atFirst("/x"), ok[Empty])
			a.Get(at("/x/"), ok[Empty])
		},
			`GET /x/: the operationId made from the method and path, "getX", names the same method of a generated client as the operationId "getX" of the route registered at refusal_route_test.go:%[2]d (made from its method and path): give this route its own with OperationID` + "\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"a Tag with no name", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Tag()) },
			"GET /x: Tag is given no name", false},
		{"a Tag with an empty name", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Tag("a", "")) },
			"GET /x: Tag is given an empty name", false},
		{"two paths that differ only in their wildcard names", func(a *bites.App) {
			a.Get(atFirst("/u/{id}"), ok[GetUser])
			a.Post(at("/u/{uid}"), ok[GetUser])
		},
			"POST /u/{uid}: the API document would hold /u/{uid} and /u/{id} as two paths, but OpenAPI treats paths that differ only in the names of their wildcards as one: use the same wildcard names in both (the other is registered at refusal_route_test.go:%[2]d)\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"two routes the document would hold as one operation", func(a *bites.App) {
			a.Get(atFirst("/x/"), ok[Empty])
			a.Get(at("/x/{$}"), ok[Empty])
		},
			"GET /x/{$}: the API document would hold GET /x/ twice: the route registered at refusal_route_test.go:%[2]d already describes it\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"OpenAPI called twice", func(a *bites.App) {
			a.OpenAPI(atFirst("/d"), bites.Info{Title: "t", Version: "1"})
			a.OpenAPI(at("/e"), bites.Info{Title: "t", Version: "1"})
		},
			"OpenAPI /e: the document is already served at /d (registered at refusal_route_test.go:%[2]d)\n\tregistered at refusal_route_test.go:%[1]d", true},
		{"OpenAPI at a path with no slash", func(a *bites.App) { here(); a.OpenAPI("d", bites.Info{Title: "t", Version: "1"}) },
			"OpenAPI d: the path must start with a slash and have no wildcard, query or fragment", false},
		{"OpenAPI with no title", func(a *bites.App) { here(); a.OpenAPI("/d", bites.Info{Version: "1"}) },
			"OpenAPI /d: Info.Title is empty: OpenAPI requires a title", false},
		{"OpenAPI with no version", func(a *bites.App) { here(); a.OpenAPI("/d", bites.Info{Title: "t"}) },
			"OpenAPI /d: Info.Version is empty: OpenAPI requires the version of the API (not of OpenAPI)", false},
		{"OpenAPI with a server of no URL", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{Description: "production"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "" is empty: give the URL the API is served at, such as https://api.example.com or /api`, false},
		{"OpenAPI with a server URL that ends with a slash", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://api.example.com/"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://api.example.com/" ends with a slash, and every path of the document begins with one, so a client would ask for //...: drop the trailing slash`, false},
		{"OpenAPI with a server URL of the root path", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "/" is "/", which OpenAPI reads when servers is absent: leave Servers out`, false},
		{"OpenAPI with a server variable", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://{region}.example.com"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://{region}.example.com" has a server variable, which is not supported: write the URL in full`, false},
		{"OpenAPI with a server URL with a query", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://api.example.com?v=1"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://api.example.com?v=1" has a query or a fragment: a server URL is scheme://host[:port][/path] or /path`, false},
		{"OpenAPI with a server URL that is not http or https", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "api.example.com/v1"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "api.example.com/v1" is neither an http or https URL nor a path that starts with a slash`, false},
		{"OpenAPI with a server URL with a userinfo", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://ada:pw@api.example.com"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://ada:pw@api.example.com" has a host that is not a host name, an IPv4 address or a bracketed IPv6 address with an optional port (a userinfo or a space is refused)`, false},
		{"OpenAPI with a server path that climbs out", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api/../admin"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "/api/../admin" has a path that is not an absolute path of RFC 3986 path characters with no empty, "." or ".." segment`, false},
		{"OpenAPI with a server URL given twice", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api"}, {URL: "/api", Description: "again"}}})
		},
			`OpenAPI /d: Info.Servers[1].URL "/api" is given twice (also Servers[0])`, false},
		{"a schema namer that gives two types one name", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Same" }})
			a.Get("/a", outOf[docAdmin])
			a.Get("/b", outOf[docMsg])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer gave github.com/nevindra/bites_test.docAdmin and github.com/nevindra/bites_test.docMsg the same name "Same", but each component needs its own`, false},
		{"a schema namer name with a character a component name cannot have", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Commitment List" }})
			a.Get("/a", outOf[docAdmin])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer named github.com/nevindra/bites_test.docAdmin "Commitment List", but a component name may use only A-Z a-z 0-9 . - and _`, false},
		{"a schema namer name that another type has by default", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, n string) string {
				if n == "docAdmin" {
					return "docMsg"
				}
				return ""
			}})
			a.Get("/a", outOf[docAdmin])
			a.Get("/b", outOf[docMsg])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer named github.com/nevindra/bites_test.docAdmin "docMsg", which is the name github.com/nevindra/bites_test.docMsg has without it: name both or neither`, false},
		{"two types the document cannot name apart", func(a *bites.App) {
			a.OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1"})
			registerTwins(a)
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: two different types are both named github.com.nevindra.bites_test.Twin in package "github.com/nevindra/bites_test", so they cannot get distinct component names; give one of them another name`, false},
	})
}
