package bites_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The scenarios of ADR 0102: every route states the policy that decides who may call it, or that
// it is Public, and a policy runs after the Providers it needs and before the Input is decoded.

type polUser struct {
	ID    string
	Admin bool
}

// polToken is a token store: "ada" is an admin, "bob" is not, anything else is not a credential.
func polBearer(calls *atomic.Int64) bites.AuthProvider[polUser, struct{}] {
	return bites.BearerAuth(func(_ context.Context, tok string) (polUser, error) {
		if calls != nil {
			calls.Add(1)
		}
		switch tok {
		case "ada":
			return polUser{ID: "ada", Admin: true}, nil
		case "bob":
			return polUser{ID: "bob"}, nil
		}
		return polUser{}, bites.ErrInvalidCredentials
	})
}

func polSignedIn(context.Context, bites.Request, struct{ User polUser }) error { return nil }

func isAdmin(_ context.Context, _ bites.Request, d struct{ User polUser }) error {
	if !d.User.Admin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

type polIn struct {
	User polUser
	ID   int `path:"id"`
}

func polHandler(_ context.Context, in polIn) (string, error) {
	return in.User.ID + " " + string(rune('0'+in.ID%10)), nil
}

func polPlain(context.Context, struct{}) (string, error) { return "open", nil }

func polAs(tok string) map[string][]string {
	if tok == "" {
		return nil
	}
	return map[string][]string{"Authorization": {"Bearer " + tok}}
}

func polGet(srv *bitetest.Server, target, tok string) bitetest.Response {
	return srv.Do(bitetest.Request{Method: "GET", Target: target, Header: polAs(tok)})
}

func newQuietApp(set ...func(*bites.Options)) *bites.App {
	o := bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, f := range set {
		f(&o)
	}
	return bites.New(o)
}

func TestAPolicyAllowsWhatItReturnsNilForAndItsErrorIsTheAnswer(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).Get("/admin/{id}", polHandler)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/admin/7", "ada"); r.Status != 200 || r.Text() != `"ada 7"` {
		t.Fatalf("an admin: %d %s", r.Status, r.Text())
	}
	r := polGet(srv, "/admin/7", "bob")
	if r.Status != 403 || !strings.Contains(r.Text(), "this route is for administrators") {
		t.Fatalf("a user who is not an admin: %d %s", r.Status, r.Text())
	}
	if ct := r.Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
		t.Fatalf("the 403 is %q, not problem+json", ct)
	}
}

func TestAClientWithNoCredentialIsThe401OfTheProviderThePolicyNeedsAndThePolicyDoesNotRun(t *testing.T) {
	var ran atomic.Int64
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(func(_ context.Context, _ bites.Request, d struct{ User polUser }) error {
		ran.Add(1)
		return nil
	})).Get("/me", polPlain)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/me", ""); r.Status != 401 || r.Get("WWW-Authenticate") == "" {
		t.Fatalf("no credential: %d %v", r.Status, r.Header)
	}
	if r := polGet(srv, "/me", "nobody"); r.Status != 401 {
		t.Fatalf("a credential that is not good: %d", r.Status)
	}
	if n := ran.Load(); n != 0 {
		t.Fatalf("the policy ran %d times for requests its Provider refused", n)
	}
}

func TestTheProviderAPolicyAndTheInputShareRunsOnceAndThePolicySeesTheSameValue(t *testing.T) {
	var calls atomic.Int64
	var seen string
	app := newQuietApp()
	app.Provide(polBearer(&calls))
	app.Require(bites.Allow(func(_ context.Context, _ bites.Request, d struct{ User polUser }) error {
		seen = d.User.ID
		return nil
	})).Get("/admin/{id}", polHandler)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/admin/3", "bob"); r.Status != 200 || r.Text() != `"bob 3"` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if calls.Load() != 1 || seen != "bob" {
		t.Fatalf("the verifier ran %d times and the policy saw %q; want once and bob", calls.Load(), seen)
	}
}

func TestAPolicyRunsBeforeTheInputIsDecodedSoADeniedClientLearnsNothingFromValidation(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).Get("/admin/{id}", polHandler)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/admin/not-a-number", "bob"); r.Status != 403 || strings.Contains(r.Text(), "path.id") {
		t.Fatalf("a denied client with a bad path: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/admin/not-a-number", "ada"); r.Status != 400 || !strings.Contains(r.Text(), "path.id") {
		t.Fatalf("an allowed client with a bad path: %d %s", r.Status, r.Text())
	}
}

type polTenant struct{ Name string }

type polTenantIn struct {
	Tenant polTenant
	User   polUser
}

func TestAPolicyRunsBeforeTheInputsOtherProvidersSoADeniedRequestPaysForNoneOfThem(t *testing.T) {
	var tenants atomic.Int64
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Provide(func(_ context.Context, _ bites.Request, d struct {
		Header struct{ XTenant string }
	}) (polTenant, error) {
		tenants.Add(1)
		return polTenant{Name: d.Header.XTenant}, nil
	})
	app.Require(bites.Allow(isAdmin)).Get("/t", func(_ context.Context, in polTenantIn) (string, error) { return in.Tenant.Name, nil })
	srv := bitetest.Start(t, app)
	// No X-Tenant: a client who is denied gets the 403, not the 400 that names the header.
	if r := polGet(srv, "/t", "bob"); r.Status != 403 {
		t.Fatalf("a denied client without the tenant header: %d %s", r.Status, r.Text())
	}
	if n := tenants.Load(); n != 0 {
		t.Fatalf("the tenant Provider ran %d times for a denied request", n)
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/t", Header: map[string][]string{"Authorization": {"Bearer ada"}, "X-Tenant": {"acme"}}})
	if r.Status != 200 || r.Text() != `"acme"` || tenants.Load() != 1 {
		t.Fatalf("an allowed client: %d %s, tenant ran %d", r.Status, r.Text(), tenants.Load())
	}
}

func TestThePoliciesOfTheRoutersOfARouteAndOfTheRouteAllRunOutermostFirstAndEachMustAllow(t *testing.T) {
	var mu sync.Mutex
	var order []string
	step := func(name string, allow bool) func(context.Context, bites.Request, struct{}) error {
		return func(context.Context, bites.Request, struct{}) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			if !allow {
				return bites.Forbidden(name + " says no")
			}
			return nil
		}
	}
	app := newQuietApp()
	g := app.Require(bites.Allow(step("app", true))).Group("/g").Require(bites.Allow(step("group", true)))
	inner := g.Group("/inner").Require(bites.Allow(step("inner", true)))
	inner.Require(bites.Allow(step("route", true))).Get("/yes", polPlain)
	inner.Require(bites.Allow(step("route", false))).Get("/no", polPlain)
	g.Get("/plain", polPlain)
	srv := bitetest.Start(t, app)
	for _, tc := range []struct {
		target string
		status int
		order  string
	}{
		{"/g/inner/yes", 200, "app group inner route"},
		{"/g/inner/no", 403, "app group inner route"},
		{"/g/plain", 200, "app group"},
	} {
		order = nil
		if r := polGet(srv, tc.target, ""); r.Status != tc.status {
			t.Fatalf("%s: %d %s", tc.target, r.Status, r.Text())
		}
		if got := strings.Join(order, " "); got != tc.order {
			t.Fatalf("%s: the policies ran as %q, want %q", tc.target, got, tc.order)
		}
	}
}

func TestARouteThatMustBePublicBesideAGroupWithAPolicyIsRegisteredOnAGroupOfTheSamePrefixMadeFromPublic(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
	admin.Get("/users/{id}", polHandler)
	open := app.Public().Group("/admin")
	open.Post("/sign-in", polPlain)
	srv := bitetest.Start(t, app)
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/admin/sign-in"}); r.Status != 200 {
		t.Fatalf("the sign-in route: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/admin/users/1", "bob"); r.Status != 403 {
		t.Fatalf("an admin route for a user: %d", r.Status)
	}
}

func TestAPolicyOnOneRouterClosesTheRoutesItCoversAndLeavesThoseOfAPublicRouterOpen(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Public().Get("/health-ish", polPlain)
	admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
	admin.Get("/stats", polPlain)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/health-ish", ""); r.Status != 200 {
		t.Fatalf("a route of the public app: %d", r.Status)
	}
	if r := polGet(srv, "/admin/stats", ""); r.Status != 401 {
		t.Fatalf("a route of the admin group, no credential: %d", r.Status)
	}
	if r := polGet(srv, "/admin/stats", "bob"); r.Status != 403 {
		t.Fatalf("a route of the admin group, a user: %d", r.Status)
	}
	if r := polGet(srv, "/admin/stats", "ada"); r.Status != 200 {
		t.Fatalf("a route of the admin group, an admin: %d", r.Status)
	}
}

func TestATestSwapsWhoThePolicySeesByOverridingTheProviderNotThePolicy(t *testing.T) {
	// The application's routes, as a package would register them.
	routes := func(g *bites.Router) {
		g.Require(bites.Allow(isAdmin)).Get("/stats", polPlain)
	}
	app := newQuietApp()
	app.Provide(polBearer(nil))
	g := app.Public().Group("/admin")
	g.Provide(func(context.Context, bites.Request, struct{}) (polUser, error) {
		return polUser{ID: "fake", Admin: true}, nil
	})
	routes(g)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/admin/stats", ""); r.Status != 200 {
		t.Fatalf("the fake admin of the test: %d %s", r.Status, r.Text())
	}
}

func TestTheResourceLevelCheckIsTheHandlersForbiddenAfterThePolicyHasLetASignedInUserThrough(t *testing.T) {
	owners := map[int]string{1: "ada", 2: "bob"}
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(polSignedIn)).Delete("/posts/{id}", func(_ context.Context, in polIn) (bites.NoContent, error) {
		if owners[in.ID] != in.User.ID {
			return bites.NoContent{}, bites.Forbidden("only the author may delete a post")
		}
		return bites.NoContent{}, nil
	})
	srv := bitetest.Start(t, app)
	del := func(target, tok string) int {
		return srv.Do(bitetest.Request{Method: "DELETE", Target: target, Header: polAs(tok)}).Status
	}
	if s := del("/posts/2", ""); s != 401 {
		t.Fatalf("no credential: %d", s)
	}
	if s := del("/posts/2", "ada"); s != 403 {
		t.Fatalf("another author's post: %d", s)
	}
	if s := del("/posts/2", "bob"); s != 204 {
		t.Fatalf("the author's own post: %d", s)
	}
}

func TestAWebSocketRouteWithAPolicyRefusesTheHandshakeOfAClientItDenies(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).WebSocket("/ws", wsHandler[struct{}, wsOut, wsMsg])
	srv := bitetest.Start(t, app)
	if w, r := srv.TryDialWS(bitetest.WSRequest{Target: "/ws", Header: polAs("bob")}); w != nil || r.Status != 403 {
		t.Fatalf("a user: %v %d", w != nil, r.Status)
	}
	w := srv.DialWS(bitetest.WSRequest{Target: "/ws", Header: polAs("ada")})
	w.Close(1000, "")
}

func TestAStaticRouteRunsItsPolicyBeforeItLooksForTheFile(t *testing.T) {
	files := fstest.MapFS{"report.txt": {Data: []byte("q3")}}
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).Static("/reports", bites.Static{FS: files})
	app.Public().Static("/public", bites.Static{FS: files})
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/reports/report.txt", ""); r.Status != 401 {
		t.Fatalf("no credential: %d", r.Status)
	}
	if r := polGet(srv, "/reports/missing.txt", "bob"); r.Status != 403 {
		t.Fatalf("a user, a file that does not exist: %d (a 404 would tell which files exist)", r.Status)
	}
	if r := polGet(srv, "/reports/report.txt", "ada"); r.Status != 200 || r.Text() != "q3" {
		t.Fatalf("an admin: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/public/report.txt", ""); r.Status != 200 {
		t.Fatalf("the public files: %d", r.Status)
	}
}

func TestTheAPIDocumentAndTheMetricsPageStateTheirPolicyAsAnyRouteDoes(t *testing.T) {
	m := bites.NewMetrics()
	app := newQuietApp(func(o *bites.Options) { o.Observers = []bites.Observer{m} })
	app.Provide(polBearer(nil))
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Require(bites.Allow(isAdmin)).ServeMetrics("/metrics", m)
	app.Public().Get("/x", polPlain)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/openapi.json", ""); r.Status != 200 {
		t.Fatalf("the public document: %d", r.Status)
	}
	if r := polGet(srv, "/metrics", "bob"); r.Status != 403 {
		t.Fatalf("the metrics page for a user: %d", r.Status)
	}
	if r := polGet(srv, "/metrics", "ada"); r.Status != 200 {
		t.Fatalf("the metrics page for an admin: %d", r.Status)
	}
}

func TestTheAPIDocumentStatesA403ForARouteWithAPolicyAndTheCredentialOfTheProviderItNeeds(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Require(bites.Allow(isAdmin)).Get("/admin", polPlain)
	app.Public().Get("/open", polPlain)
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Paths map[string]map[string]struct {
			Security  []map[string][]string     `json:"security"`
			Responses map[string]map[string]any `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	admin, open := d.Paths["/admin"]["get"], d.Paths["/open"]["get"]
	if _, ok := admin.Responses["403"]; !ok {
		t.Errorf("the route with a policy states no 403: %v", admin.Responses)
	}
	if _, ok := admin.Responses["401"]; !ok || len(admin.Security) != 1 || admin.Security[0]["bearerAuth"] == nil {
		t.Errorf("the route whose policy needs the bearer user does not state its credential: %v %v", admin.Security, admin.Responses)
	}
	if _, ok := open.Responses["403"]; ok || open.Security != nil {
		t.Errorf("the public route states a 403 or a security requirement: %v %v", open.Security, open.Responses)
	}
}

func TestADenialNamesThePolicyThatSaidNoInTheAccessLogAndNotInTheAnswer(t *testing.T) {
	var logs strings.Builder
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logs.Write(p) })
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(w, nil)), Observers: []bites.Observer{bites.AccessLog()}})
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).Get("/admin", polPlain)
	srv := bitetest.Start(t, app)
	r := polGet(srv, "/admin", "bob")
	if r.Status != 403 || strings.Contains(r.Text(), "isAdmin") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	srv.WaitEnded()
	mu.Lock()
	got := logs.String()
	mu.Unlock()
	if !strings.Contains(got, `policy="bites_test.isAdmin (at policy_test.go:`) {
		t.Fatalf("the access log does not name the policy:\n%s", got)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type polRoleDeps struct {
	Header struct{ XRole string }
}

func TestAPolicyReadsAHeaderThroughASectionOfItsDependenciesWhichIsA400NamingIt(t *testing.T) {
	app := newQuietApp()
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Require(bites.Allow(func(_ context.Context, _ bites.Request, d polRoleDeps) error {
		if d.Header.XRole != "ops" {
			return bites.Forbidden("ops only")
		}
		return nil
	})).Get("/ops", polPlain)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/ops", ""); r.Status != 400 || !strings.Contains(r.Text(), "header.X-Role") {
		t.Fatalf("no X-Role: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/ops", Header: map[string][]string{"X-Role": {"dev"}}}); r.Status != 403 {
		t.Fatalf("another role: %d", r.Status)
	}
	doc, _ := app.OpenAPIDocument()
	if !strings.Contains(string(doc), `"name":"X-Role"`) {
		t.Fatalf("the header the policy reads is not a parameter of the route:\n%s", doc)
	}
}

func TestAPolicysPlainErrorIsA500AndItsStatusErrorIsTheAnswer(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.Allow(func(context.Context, bites.Request, struct{}) error {
		return errors.New("the permission store is down")
	})).Get("/down", polPlain)
	app.Require(bites.Allow(func(context.Context, bites.Request, struct{}) error {
		return bites.NewError(404, "no such thing")
	})).Get("/gone", polPlain)
	srv := bitetest.Start(t, app)
	if r := polGet(srv, "/down", ""); r.Status != 500 || strings.Contains(r.Text(), "permission store") {
		t.Fatalf("a policy that could not decide: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/gone", ""); r.Status != 404 {
		t.Fatalf("a policy that answers 404 to hide the route: %d", r.Status)
	}
}

// The policies of the refusal rows (refusal_test.go).
func allowAll(context.Context, bites.Request, struct{}) error             { return nil }
func needsUser(context.Context, bites.Request, struct{ User User }) error { return nil }

type (
	polPathDeps   struct{ Path struct{ ID int } }
	polBodyDeps   struct{ Body struct{ A int } }
	polQueryDeps  struct{ Query struct{ T string } }
	polHiddenDeps struct{ user User }
)

func pathPolicy(context.Context, bites.Request, polPathDeps) error     { return nil }
func bodyPolicy(context.Context, bites.Request, polBodyDeps) error     { return nil }
func queryPolicy(context.Context, bites.Request, polQueryDeps) error   { return nil }
func hiddenPolicy(context.Context, bites.Request, polHiddenDeps) error { return nil }
func intPolicy(context.Context, bites.Request, int) error              { return nil }

// seventeen is one policy more than a route runs.
func seventeen() []bites.Policy {
	ps := make([]bites.Policy, 17)
	for i := range ps {
		ps[i] = bites.Allow(allowAll)
	}
	return ps
}
