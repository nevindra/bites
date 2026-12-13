package bites_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
)

// The scenarios of ADR 0102: every route states the policy that decides who may call it, or that
// it is Public, and a policy runs after the Providers it needs and before the Input is decoded.

type polUser struct {
	ID    string
	Admin bool
}

// polBearer is the Provider of a polUser from a token store: "ada" is an admin, "bob" is not,
// anything else is not a credential.
func polBearer(calls *atomic.Int64) func(context.Context, bites.BearerCredential) (polUser, error) {
	return func(_ context.Context, tok bites.BearerCredential) (polUser, error) {
		if calls != nil {
			calls.Add(1)
		}
		switch tok {
		case "ada":
			return polUser{ID: "ada", Admin: true}, nil
		case "bob":
			return polUser{ID: "bob"}, nil
		}
		return polUser{}, bites.Unauthorized("the Bearer token is not valid")
	}
}

func polSignedIn(context.Context, polUser) error { return nil }

func isAdmin(_ context.Context, u polUser) error {
	if !u.Admin {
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

func polGet(srv *bitetest.Client, target, tok string) *bitetest.Response {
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
	srv := bitetest.New(t, app)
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
	app.Require(bites.Allow(func(_ context.Context, u polUser) error {
		ran.Add(1)
		return nil
	})).Get("/me", polPlain)
	srv := bitetest.New(t, app)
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
	app.Require(bites.Allow(func(_ context.Context, u polUser) error {
		seen = u.ID
		return nil
	})).Get("/admin/{id}", polHandler)
	srv := bitetest.New(t, app)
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
	srv := bitetest.New(t, app)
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
	app.Provide(func(_ context.Context, d struct {
		Tenant string `header:"X-Tenant"`
	}) (polTenant, error) {
		tenants.Add(1)
		return polTenant{Name: d.Tenant}, nil
	})
	app.Require(bites.Allow(isAdmin)).Get("/t", func(_ context.Context, in polTenantIn) (string, error) { return in.Tenant.Name, nil })
	srv := bitetest.New(t, app)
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
	step := func(name string, allow bool) func(context.Context, struct{}) error {
		return func(context.Context, struct{}) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			if !allow {
				return bites.Forbidden("%s says no", name)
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
	srv := bitetest.New(t, app)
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
	srv := bitetest.New(t, app)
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
	srv := bitetest.New(t, app)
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
	g.Provide(func(context.Context, struct{}) (polUser, error) {
		return polUser{ID: "fake", Admin: true}, nil
	})
	routes(g)
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/admin/stats", ""); r.Status != 200 {
		t.Fatalf("the fake admin of the test: %d %s", r.Status, r.Text())
	}
}

func TestAProvideOfATypeThePolicyDoesNotReadIsAllowedAfterTheRouterHoldingThePolicy(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
	admin.Provide(func(context.Context, struct{}) (polTenant, error) { return polTenant{Name: "t"}, nil })
	admin.Get("/stats", polPlain)
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/admin/stats", "ada"); r.Status != 200 {
		t.Fatalf("an admin on a route whose Router provides a tenant: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/admin/stats", "bob"); r.Status != 403 {
		t.Fatalf("a user who is no admin: %d, want 403", r.Status)
	}
}

func TestAProvideOfWhatThePolicyReadsAfterItsRouterWasMadeIsRefusedAtCheckNamingThePolicyAndTheProvide(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
	admin.Provide(func(context.Context, struct{}) (polUser, error) { return polUser{ID: "fake", Admin: true}, nil })
	admin.Get("/stats", polPlain)
	err := app.Check()
	if err == nil {
		t.Fatal("Check allowed a Provide that opens a route the policy closed")
	}
	for _, want := range []string{"Policy (at policy_test.go:", "reads polUser", "a Provide at policy_test.go:", "call Provide on the Router before Require"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q:\n%v", want, err)
		}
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
	srv := bitetest.New(t, app)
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
	srv := bitetest.New(t, app)
	if w, r := srv.WithHeader("Authorization", "Bearer bob").TryDial("/ws"); w != nil || r.Status != 403 {
		t.Fatalf("a user: %v %d", w != nil, r.Status)
	}
	w := srv.WithHeader("Authorization", "Bearer ada").Dial("/ws")
	w.Close(1000, "")
}

func TestAStaticRouteRunsItsPolicyBeforeItLooksForTheFile(t *testing.T) {
	files := fstest.MapFS{"report.txt": {Data: []byte("q3")}}
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).Static("/reports", bites.Static{FS: files})
	app.Public().Static("/public", bites.Static{FS: files})
	srv := bitetest.New(t, app)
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
	m := observe.NewMetrics()
	app := newQuietApp(func(o *bites.Options) { o.Observers = []bites.Observer{m} })
	app.Provide(polBearer(nil))
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	observe.ServeMetrics(app.Require(bites.Allow(isAdmin)), "/metrics", m)
	app.Public().Get("/x", polPlain)
	srv := bitetest.New(t, app)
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
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(w, nil)), Observers: []bites.Observer{observe.AccessLog()}})
	app.Provide(polBearer(nil))
	app.Require(bites.Allow(isAdmin)).Get("/admin", polPlain)
	srv := bitetest.New(t, app)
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

func TestAPolicyReadsAHeaderThroughAFieldOfItsBundleWhichIsA400NamingIt(t *testing.T) {
	app := newQuietApp()
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Require(bites.Allow(func(_ context.Context, d struct {
		Role string `header:"X-Role"`
	}) error {
		if d.Role != "ops" {
			return bites.Forbidden("ops only")
		}
		return nil
	})).Get("/ops", polPlain)
	srv := bitetest.New(t, app)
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
	app.Require(bites.Allow(func(context.Context, struct{}) error {
		return errors.New("the permission store is down")
	})).Get("/down", polPlain)
	app.Require(bites.Allow(func(context.Context, struct{}) error {
		return bites.NewError(404, "no such thing")
	})).Get("/gone", polPlain)
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/down", ""); r.Status != 500 || strings.Contains(r.Text(), "permission store") {
		t.Fatalf("a policy that could not decide: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/gone", ""); r.Status != 404 {
		t.Fatalf("a policy that answers 404 to hide the route: %d", r.Status)
	}
}

// The policies of the refusal rows (refusal_policy_test.go): each one's dependencies are an
// unnamed struct, as a bundle must be.
func allowAll(context.Context, struct{}) error             { return nil }
func needsUser(context.Context, struct{ User User }) error { return nil }

func pathPolicy(context.Context, struct {
	ID int `path:"id"`
}) error {
	return nil
}
func bodyPolicy(context.Context, struct{ Body struct{ A int } }) error { return nil }
func queryPolicy(context.Context, struct {
	T string `query:"t"`
}) error {
	return nil
}
func hiddenPolicy(context.Context, struct{ user User }) error { return nil }
func intPolicy(context.Context, int) error                    { return nil }

// seventeen is one policy more than a route runs.
func seventeen() []bites.Policy {
	ps := make([]bites.Policy, 17)
	for i := range ps {
		ps[i] = bites.Allow(allowAll)
	}
	return ps
}

// The scenarios of ADR 0102 and ADR 0023 for an object in the path: a Group prefix with a wildcard,
// a Provider of the Router that reads it, and a policy that decides through the type it made.

type orgT struct{ Name string }

// orgOf is the Provider of an Org from the prefix's {org}: "ghost" is not an organisation.
func orgOf(calls *atomic.Int64) func(context.Context, struct {
	Name string `path:"org"`
}) (orgT, error) {
	return func(_ context.Context, d struct {
		Name string `path:"org"`
	}) (orgT, error) {
		if calls != nil {
			calls.Add(1)
		}
		if d.Name == "ghost" {
			return orgT{}, bites.NotFound("no such organisation")
		}
		return orgT{Name: d.Name}, nil
	}
}

// orgMemberOnly allows ada, who belongs to acme and to nobody else, and bob, who belongs to globex.
func orgMemberOnly(_ context.Context, d struct {
	User polUser
	Org  orgT
}) error {
	if (d.User.ID == "ada" && d.Org.Name == "acme") || (d.User.ID == "bob" && d.Org.Name == "globex") {
		return nil
	}
	return bites.Forbidden("you are not a member of %s", d.Org.Name)
}

type orgProject struct {
	Org orgT
	ID  int `path:"id"`
}

func orgApp(t *testing.T, calls *atomic.Int64, ran *atomic.Int64) *bitetest.Client {
	t.Helper()
	app := newQuietApp()
	app.Provide(polBearer(nil))
	org := app.Require(bites.Authenticated[polUser]()).Group("/orgs/{org}")
	org.Provide(orgOf(calls))
	member := org.Require(bites.Allow(orgMemberOnly))
	member.Get("/projects/{id}", func(_ context.Context, in orgProject) (string, error) {
		ran.Add(1)
		return in.Org.Name + "/" + strconv.Itoa(in.ID), nil
	})
	member.Get("/name", func(_ context.Context, in struct {
		Org  orgT
		Name string `path:"org"`
	}) (string, error) {
		ran.Add(1)
		return in.Org.Name + " " + in.Name, nil
	})
	member.Group("/teams/{team}").Get("/{id}", func(_ context.Context, in struct {
		Org  orgT
		Team string `path:"team"`
		ID   int    `path:"id"`
	}) (string, error) {
		return in.Org.Name + "/" + in.Team + "/" + strconv.Itoa(in.ID), nil
	})
	return bitetest.New(t, app)
}

func TestAPolicyDecidesAboutTheOrgInThePathThroughTheTypeTheRoutersProviderMade(t *testing.T) {
	var ran atomic.Int64
	srv := orgApp(t, nil, &ran)
	if r := polGet(srv, "/orgs/acme/projects/7", "ada"); r.Status != 200 || r.Text() != `"acme/7"` {
		t.Fatalf("a member: %d %s", r.Status, r.Text())
	}
	r := polGet(srv, "/orgs/globex/projects/7", "ada")
	wantProblem(t, r, 403, `{"title":"Forbidden","status":403,"detail":"you are not a member of globex"}`)
	if got := ran.Load(); got != 1 {
		t.Fatalf("the handler ran %d times, want only the member's", got)
	}
}

func TestAnOrgTheProviderRefusesIsItsAnswerForEveryRouteUnderThePrefix(t *testing.T) {
	var ran atomic.Int64
	srv := orgApp(t, nil, &ran)
	for _, target := range []string{"/orgs/ghost/projects/1", "/orgs/ghost/name", "/orgs/ghost/teams/a/1"} {
		wantProblem(t, polGet(srv, target, "ada"), 404, `{"title":"Not Found","status":404,"detail":"no such organisation"}`)
	}
	if ran.Load() != 0 {
		t.Fatalf("a handler ran for an org that does not exist")
	}
}

func TestACallerWithNoCredentialIsThe401BeforeTheOrgIsLoaded(t *testing.T) {
	var loaded, ran atomic.Int64
	srv := orgApp(t, &loaded, &ran)
	if r := polGet(srv, "/orgs/acme/projects/7", ""); r.Status != 401 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if loaded.Load() != 0 || ran.Load() != 0 {
		t.Fatalf("the org was loaded %d times and the handler ran %d times for a caller who is not signed in", loaded.Load(), ran.Load())
	}
}

func TestAnInputMayDeclareAWildcardOfThePrefixAndGetsTheSameValueTheProviderRead(t *testing.T) {
	var loaded, ran atomic.Int64
	srv := orgApp(t, &loaded, &ran)
	if r := polGet(srv, "/orgs/acme/name", "ada"); r.Status != 200 || r.Text() != `"acme acme"` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if got := loaded.Load(); got != 1 {
		t.Fatalf("the Provider of Org ran %d times for one request, want once", got)
	}
}

func TestAWildcardOfAnInnerGroupAddsToThoseOfTheOuterOne(t *testing.T) {
	var ran atomic.Int64
	srv := orgApp(t, nil, &ran)
	if r := polGet(srv, "/orgs/acme/teams/blue/3", "ada"); r.Status != 200 || r.Text() != `"acme/blue/3"` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	wantProblem(t, polGet(srv, "/orgs/globex/teams/blue/3", "ada"), 403, `{"title":"Forbidden","status":403,"detail":"you are not a member of globex"}`)
}

func TestAProvidersPathValueThatDoesNotDecodeIsA400NamingThePathField(t *testing.T) {
	app := newQuietApp()
	r := app.Public().Group("/orgs/{org}")
	r.Provide(func(_ context.Context, d struct {
		N int `path:"org"`
	}) (orgT, error) {
		return orgT{Name: strconv.Itoa(d.N)}, nil
	})
	r.Get("/x", func(_ context.Context, in struct{ Org orgT }) (string, error) { return in.Org.Name, nil })
	srv := bitetest.New(t, app)
	if got := srv.Get("/orgs/12/x").Expect(200).Text(); got != `"12"` {
		t.Fatalf("%q", got)
	}
	srv.Get("/orgs/acme/x").ExpectInvalid("path.org")
}

func TestTheAPIDocumentListsTheWildcardsOfTheGroupPrefixOnEveryRouteUnderIt(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	org := app.Require(bites.Authenticated[polUser]()).Group("/orgs/{org}")
	org.Provide(orgOf(nil))
	org.Get("/a", func(context.Context, struct{ Org orgT }) (string, error) { return "a", nil })
	org.Get("/b/{id}", func(_ context.Context, in struct {
		ID int `path:"id"`
	}) (string, error) {
		return "b", nil
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name     string
				In       string
				Required bool
			}
		}
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][]string{"/orgs/{org}/a": {"org"}, "/orgs/{org}/b/{id}": {"id", "org"}} {
		var got []string
		for _, p := range d.Paths[path]["get"].Parameters {
			if p.In != "path" || !p.Required {
				t.Errorf("%s: parameter %+v is not a required path parameter", path, p)
			}
			got = append(got, p.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: path parameters %v, want %v", path, got, want)
		}
	}
}

type orgURLIn struct {
	Org string `path:"org"`
}

func TestARouteURLNeedsTheGroupWildcardsInItsInputAndSaysSoWhenTheyAreNotThere(t *testing.T) {
	app := newQuietApp()
	r := app.Public().Group("/orgs/{org}")
	with := r.Get("/with", func(context.Context, orgURLIn) (string, error) { return "x", nil })
	without := r.Get("/without", func(context.Context, struct{}) (string, error) { return "x", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	if u := with.URL(orgURLIn{Org: "acme"}); u != "/orgs/acme/with" {
		t.Fatalf("%q", u)
	}
	var le *bites.LinkError
	func() {
		defer func() { le, _ = recover().(*bites.LinkError) }()
		without.URL(struct{}{})
	}()
	if le == nil || !strings.Contains(le.Reason, "declare it with a path tag") {
		t.Fatalf("%v", le)
	}
}

type polSession struct{}

func TestAnAnyOfWhoseFirstPolicyWritesNoChallengeStillCarriesThoseOfTheOthers(t *testing.T) {
	app := newQuietApp()
	app.Provide(func(context.Context, struct{}) (polSession, error) {
		return polSession{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
	})
	app.Require(bites.AnyOf(bites.Authenticated[polSession](), bites.BearerToken(bites.NewSecret("t")), bites.APIKey("X-API-Key", bites.NewSecret("k")))).Get("/x", polPlain)
	r := bitetest.New(t, app).Get("/x").Expect(401)
	got := headerValues(r, "WWW-Authenticate")
	want := []string{`Bearer realm="api"`, `APIKey realm="api", header="X-API-Key"`}
	if !slices.Equal(got, want) {
		t.Fatalf("challenges %q, want %q", got, want)
	}
	if !strings.Contains(r.Text(), `"detail":"sign in first"`) {
		t.Fatalf("the answer is the first policy's 401: %s", r.Text())
	}
}
