package bites_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/seal"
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
		if !strings.Contains(inThisDir(err.Error()), want) {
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
	got := inThisDir(logs.String())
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

// The constructors of a Policy that state a credential or compose others (ADR 0054, ADR 0102):
// Authenticated, APIKey, BearerToken and AnyOf.

func tokenReq(target, tok string) bitetest.Request {
	r := bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{}}
	if tok != "" {
		r.Header["Authorization"] = []string{"Bearer " + tok}
	}
	return r
}

func TestAuthenticatedAllowsARequestTheProviderAnswersAndIsTheProvidersAnswerOtherwise(t *testing.T) {
	var calls atomic.Int64
	app := newQuietApp()
	app.Provide(polBearer(&calls))
	app.Require(bites.Authenticated[polUser]()).Get("/me/{id}", polHandler)
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/me/3", "bob"); r.Status != 200 || r.Text() != `"bob 3"` {
		t.Fatalf("a signed in user: %d %s", r.Status, r.Text())
	}
	if calls.Load() != 1 {
		t.Fatalf("the Provider ran %d times for a route whose policy and Input both need it, want once", calls.Load())
	}
	if r := polGet(srv, "/me/3", ""); r.Status != 401 || r.Get("WWW-Authenticate") != `Bearer realm="api"` {
		t.Fatalf("no credential: %d %v", r.Status, r.Header)
	}
	if r := polGet(srv, "/me/3", "nobody"); r.Status != 401 || !strings.Contains(r.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("a credential that is not good: %d %v", r.Status, r.Header)
	}
}

func TestAuthenticatedNeedsNoHandlerFieldAndStillRunsTheProviderBeforeTheInputIsDecoded(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Authenticated[polUser]()).Get("/n/{id}", func(_ context.Context, in struct {
		ID int `path:"id"`
	}) (string, error) {
		return fmt.Sprint(in.ID), nil
	})
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/n/abc", ""); r.Status != 401 {
		t.Fatalf("an unauthenticated client with a bad path: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/n/abc", "bob"); r.Status != 400 || !strings.Contains(r.Text(), "path.id") {
		t.Fatalf("a signed in client with a bad path: %d %s", r.Status, r.Text())
	}
}

func TestAPIKeyAllowsTheKeyItIsGivenAnd401sTheRestWithTheChallenge(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret("k_live_123"))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	get := func(h ...string) *bitetest.Response {
		r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{}}
		for i := 0; i+1 < len(h); i += 2 {
			r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
		}
		return srv.Do(r)
	}
	if r := get("x-api-key", "k_live_123"); r.Status != 200 {
		t.Fatalf("the key: %d %s", r.Status, r.Text())
	}
	for name, r := range map[string]*bitetest.Response{
		"no key":      get(),
		"another key": get("X-API-Key", "k_live_124"),
		"a prefix":    get("X-API-Key", "k_live_12"),
		"empty":       get("X-API-Key", ""),
	} {
		if r.Status != 401 || r.Get("WWW-Authenticate") != `APIKey realm="api", header="X-API-Key"` {
			t.Errorf("%s: %d %v", name, r.Status, r.Header)
		}
	}
	if r := get("X-API-Key", "k_live_123", "x-api-key", "k_live_123"); r.Status != 400 {
		t.Errorf("the header twice: %d", r.Status)
	}
	if r := get("X-API-Key", "k live"); r.Status != 401 {
		t.Errorf("a key with a space that is not the key: %d", r.Status)
	}
}

func TestAnAPIKeyGivenTwoSecretsAllowsEitherSoAKeyRotatesWithoutDowntime(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret("new_key"), bites.NewSecret("old_key"))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	get := func(key string) int {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{"X-API-Key": {key}}}).Status
	}
	for key, want := range map[string]int{"new_key": 200, "old_key": 200, "older_key": 401} {
		if got := get(key); got != want {
			t.Errorf("key %q: %d, want %d", key, got, want)
		}
	}
}

func TestABearerTokenGivenTwoSecretsAllowsEitherSoATokenRotatesWithoutDowntime(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.BearerToken(bites.NewSecret("new.tok"), bites.NewSecret("old.tok"))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	for tok, want := range map[string]int{"new.tok": 200, "old.tok": 200, "older.tok": 401} {
		if got := srv.Do(tokenReq("/job", tok)).Status; got != want {
			t.Errorf("token %q: %d, want %d", tok, got, want)
		}
	}
}

func TestBearerTokenAllowsTheTokenItIsGivenAnd401sTheRestAndNeverWritesItAnywhere(t *testing.T) {
	const tok = "s3cr3t.t0ken"
	app := newQuietApp()
	app.Require(bites.BearerToken(bites.NewSecret(tok))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	if r := srv.Do(tokenReq("/job", tok)); r.Status != 200 {
		t.Fatalf("the token: %d %s", r.Status, r.Text())
	}
	r := srv.Do(tokenReq("/job", "other"))
	if r.Status != 401 || r.Get("WWW-Authenticate") != `Bearer realm="api", error="invalid_token"` {
		t.Fatalf("another token: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(tokenReq("/job", "")); r.Status != 401 || r.Get("WWW-Authenticate") != `Bearer realm="api"` {
		t.Fatalf("no token: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(tokenReq("/job", "a b")); r.Status != 400 {
		t.Fatalf("a malformed token: %d", r.Status)
	}
	for _, r := range []*bitetest.Response{srv.Do(tokenReq("/job", "other")), srv.Do(tokenReq("/job", ""))} {
		if strings.Contains(r.Text(), tok) || strings.Contains(fmt.Sprint(r.Header), tok) {
			t.Fatalf("the secret is in an answer: %v %s", r.Header, r.Text())
		}
	}
}

func TestASecretPrintsAsSecretWhateverPrintsIt(t *testing.T) {
	s := bites.NewSecret("hunter2")
	type settings struct {
		Token bites.Secret
		Key   bites.Key
	}
	st := settings{Token: s, Key: keyOf(7)}
	for name, got := range map[string]string{
		"%v":         fmt.Sprintf("%v", s),
		"%s":         fmt.Sprintf("%s", s),
		"%+v":        fmt.Sprintf("%+v", st),
		"%#v":        fmt.Sprintf("%#v", st),
		"%x":         fmt.Sprintf("%x", s),
		"%q":         fmt.Sprintf("%q", s),
		"Println":    fmt.Sprintln(s),
		"the struct": fmt.Sprint(st),
	} {
		if strings.Contains(got, "hunter2") || !strings.Contains(got, "[secret]") {
			t.Errorf("%s printed %q", name, got)
		}
	}
	if got := fmt.Sprintf("%v %x %#v", keyOf(7), keyOf(7), keyOf(7)); strings.Contains(got, "0707") || strings.Count(got, "[key]") != 3 {
		t.Errorf("a Key printed %q", got)
	}
	if s.Reveal() != "hunter2" {
		t.Errorf("Reveal = %q", s.Reveal())
	}
}

func TestAnyOfAllowsTheFirstPolicyWhoseCredentialTheRequestCarries(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.AnyOf(
		bites.BearerToken(bites.NewSecret("tok")),
		bites.APIKey("X-API-Key", bites.NewSecret("key")),
	)).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	do := func(h ...string) *bitetest.Response {
		r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{}}
		for i := 0; i+1 < len(h); i += 2 {
			r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
		}
		return srv.Do(r)
	}
	if r := do("Authorization", "Bearer tok"); r.Status != 200 {
		t.Errorf("the token: %d", r.Status)
	}
	if r := do("X-API-Key", "key"); r.Status != 200 {
		t.Errorf("the key: %d", r.Status)
	}
	// A credential that is present and wrong is the answer: it never falls back to the other.
	if r := do("Authorization", "Bearer wrong", "X-API-Key", "key"); r.Status != 401 || !strings.Contains(r.Get("WWW-Authenticate"), "invalid_token") {
		t.Errorf("a wrong token beside a good key: %d %v", r.Status, r.Header)
	}
	// With every credential absent the answer is the first one's, with the challenges of the others.
	r := do()
	got := headerValues(r, "WWW-Authenticate")
	if r.Status != 401 || strings.Join(got, " | ") != `Bearer realm="api" | APIKey realm="api", header="X-API-Key"` {
		t.Errorf("no credential: %d %q", r.Status, got)
	}
}

func TestAnyOfOfAnAuthenticatedPolicyAndATokenPassesAnAbsentCredentialOnAndAnswersABadOne(t *testing.T) {
	var calls atomic.Int64
	app := newQuietApp()
	app.Provide(func(_ context.Context, d struct {
		Key bites.APIKeyCredential `header:"X-Session"`
	}) (polUser, error) {
		calls.Add(1)
		if d.Key == "good" {
			return polUser{ID: "browser"}, nil
		}
		return polUser{}, bites.Unauthorized("the session is not valid")
	})
	app.Require(bites.AnyOf(bites.Authenticated[polUser](), bites.BearerToken(bites.NewSecret("tok")))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	do := func(h ...string) *bitetest.Response {
		r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{}}
		for i := 0; i+1 < len(h); i += 2 {
			r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
		}
		return srv.Do(r)
	}
	if r := do("X-Session", "good"); r.Status != 200 {
		t.Errorf("a session: %d %s", r.Status, r.Text())
	}
	if r := do("Authorization", "Bearer tok"); r.Status != 200 {
		t.Errorf("no session, a token: the session Provider's absent credential passes to the token: %d %s", r.Status, r.Text())
	}
	if r := do("X-Session", "bad", "Authorization", "Bearer tok"); r.Status != 401 || !strings.Contains(r.Text(), "the session is not valid") {
		t.Errorf("a session that is not good is the answer, not a fallback to the token: %d %s", r.Status, r.Text())
	}
	if r := do(); r.Status != 401 {
		t.Errorf("neither: %d", r.Status)
	}
}

func TestAnyOfOfASignedURLAndATokenOnOneRouteLetsEachInAndASignedLinkWorksWithoutAToken(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	app := newQuietApp(func(o *bites.Options) { o.Hosts = []string{"test"} })
	var show bites.Route[struct {
		ID int `path:"id"`
	}]
	show = app.Require(bites.AnyOf(seal.SignedURL(sg), bites.BearerToken(bites.NewSecret("tok")))).Get("/f/{id}", func(_ context.Context, in struct {
		ID int `path:"id"`
	}) (string, error) {
		return fmt.Sprint(in.ID), nil
	})
	srv := bitetest.New(t, app)
	if r := srv.Do(tokenReq("/f/3", "tok")); r.Status != 200 {
		t.Fatalf("the token: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(tokenReq("/f/3", "")); r.Status != 401 {
		t.Fatalf("no signature, no token: %d", r.Status)
	}
	link, err := sg.SignURL(show, struct {
		ID int `path:"id"`
	}{ID: 3}, signedAt.AddDate(10, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: link}); r.Status != 200 {
		t.Fatalf("the signed link: %d %s", r.Status, r.Text())
	}
	// A signature that is present and wrong never falls back to the token.
	if r := srv.Do(bitetest.Request{Method: "GET", Target: link + "0", Header: map[string][]string{"Authorization": {"Bearer tok"}}}); r.Status != 403 {
		t.Fatalf("an altered link beside a good token: %d %s", r.Status, r.Text())
	}
	if got := show.URL(struct {
		ID int `path:"id"`
	}{ID: 3}); got != "/f/3" {
		t.Fatalf("the plain URL of a route a token also opens: %q", got)
	}
}

func TestAProviderOnlyAnAnyOfNeedsIsNotRunWhenAnEarlierPolicyAlreadyKnowsTheAnswerItsCredentialIsAbsent(t *testing.T) {
	app := newQuietApp()
	app.Provide(func(_ context.Context, tok bites.BearerCredential) (polUser, error) { return polUser{ID: "u"}, nil })
	app.Require(bites.AnyOf(bites.Authenticated[polUser](), bites.APIKey("X-API-Key", bites.NewSecret("k")))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	// The Bearer credential is absent: the first policy passes, and the key decides.
	r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{"X-API-Key": {"k"}}}
	if got := srv.Do(r); got.Status != 200 {
		t.Fatalf("%d %s", got.Status, got.Text())
	}
	// A malformed bearer is not absent: it is the answer.
	r = bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{"Authorization": {"Bearer a b"}, "X-API-Key": {"k"}}}
	if got := srv.Do(r); got.Status != 400 {
		t.Fatalf("a malformed Bearer token beside a good key: %d %s", got.Status, got.Text())
	}
}

func TestTheDocumentOfARouteBehindAnyOfStatesEachPoliciesCredentialAsAnAlternative(t *testing.T) {
	app := newQuietApp()
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.APIKey("X-API-Key", bites.NewSecret("k")))).Get("/job", polPlain)
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret("k"))).Get("/keyed", polPlain)
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(string(doc), " ", "")
	for _, want := range []string{`"security":[{"bearerAuth":[]},{"apiKeyAuth":[]}]`, `"security":[{"apiKeyAuth":[]}]`, `"401"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the document lacks %s:\n%s", want, got)
		}
	}
}

// keyOf is a fixed Key whose bytes are all b.
func keyOf(b byte) bites.Key {
	var k bites.Key
	for i := range k {
		k[i] = b
	}
	return k
}

var signedAt = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

func TestAllowPolicyWithBearerCredentialCarriesWWWAuthenticateOn401(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.Allow(func(_ context.Context, tok bites.BearerCredential) error {
		if tok == "ok" {
			return nil
		}
		return bites.Unauthorized("bad token")
	})).Get("/secret", polPlain)
	srv := bitetest.New(t, app)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/secret"})
	if r.Status != 401 || !strings.Contains(r.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("missing bearer: status %d header %v body %s", r.Status, r.Header, r.Text())
	}
	r2 := srv.Do(bitetest.Request{Method: "GET", Target: "/secret", Header: map[string][]string{"Authorization": {"Bearer wrong"}}})
	if r2.Status != 401 || !strings.Contains(r2.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("wrong bearer: status %d header %v body %s", r2.Status, r2.Header, r2.Text())
	}
	r3 := srv.Do(bitetest.Request{Method: "GET", Target: "/secret", Header: map[string][]string{"Authorization": {"Bearer ok"}}})
	if r3.Status != 200 {
		t.Fatalf("good bearer: status %d body %s", r3.Status, r3.Text())
	}
}

func TestSignedURLRefusesProviderQueryNamedExpiresOrSig(t *testing.T) {
	sg := seal.NewSigner(keyOf(2))
	app := newQuietApp(func(o *bites.Options) { o.Hosts = []string{"test"} })
	type expVal struct{ V string }
	app.Provide(func(_ context.Context, q struct {
		Expires string `query:"expires"`
	}) (expVal, error) {
		return expVal{V: q.Expires}, nil
	})
	app.Require(seal.SignedURL(sg)).Get("/dl", func(_ context.Context, _ struct {
		E expVal
	}) (bites.Events[string], error) {
		return bites.Events[string]{}, nil
	})
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "expires") {
		t.Fatalf("expected SignedURL + Provider query conflict, got %v", err)
	}
}

func TestAnyOfEvaluatesLaterAlternativesLazilyWithoutRunningTheirProvidersOrHeaderDecoders(t *testing.T) {
	var alt2Calls atomic.Int64
	type alt2User struct{ ID string }
	app := newQuietApp()
	app.Provide(func(_ context.Context, d struct {
		Key   bites.APIKeyCredential `header:"X-Alt2-Key"`
		Count int                    `header:"X-Alt2-Count"`
	}) (alt2User, error) {
		alt2Calls.Add(1)
		if d.Key == "k2" {
			return alt2User{ID: "alt2"}, nil
		}
		return alt2User{}, bites.Unauthorized("bad alt2")
	})
	app.Require(bites.AnyOf(
		bites.BearerToken(bites.NewSecret("tok1")),
		bites.Authenticated[alt2User](),
	)).Get("/lazy", polPlain)
	srv := bitetest.New(t, app)
	// Alternative 1 matches: Alternative 2's Provider and its X-Alt2-Count int header decoder
	// must never run (even though X-Alt2-Count is missing/invalid).
	r := srv.Do(bitetest.Request{
		Method: "GET",
		Target: "/lazy",
		Header: map[string][]string{"Authorization": {"Bearer tok1"}, "X-Alt2-Count": {"not-an-int"}},
	})
	if r.Status != 200 {
		t.Fatalf("alt1 should succeed without decoding alt2 headers: %d %s", r.Status, r.Text())
	}
	if n := alt2Calls.Load(); n != 0 {
		t.Fatalf("alt2 Provider ran %d times when alt1 already succeeded", n)
	}
	// When Alternative 1's credential is absent, Alternative 2 runs normally.
	r2 := srv.Do(bitetest.Request{
		Method: "GET",
		Target: "/lazy",
		Header: map[string][]string{"X-Alt2-Key": {"k2"}, "X-Alt2-Count": {"3"}},
	})
	if r2.Status != 200 || alt2Calls.Load() != 1 {
		t.Fatalf("alt2 fallback: status=%d calls=%d body=%s", r2.Status, alt2Calls.Load(), r2.Text())
	}
}

func TestAnyOfRefusesTwoProviderPoliciesReadingTheSameRequiredCredential(t *testing.T) {
	type userA struct{ ID string }
	type userB struct{ ID string }
	app := newQuietApp()
	app.Provide(func(_ context.Context, _ bites.BearerCredential) (userA, error) { return userA{ID: "a"}, nil })
	app.Provide(func(_ context.Context, _ bites.BearerCredential) (userB, error) { return userB{ID: "b"}, nil })
	app.Require(bites.AnyOf(bites.Authenticated[userA](), bites.Authenticated[userB]())).Get("/dup", polPlain)
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "bearer scheme") {
		t.Fatalf("expected duplicate provider credential refusal in AnyOf, got %v", err)
	}
}

func TestAnyOfStillMaterializesOptInputProviderWhenEarlierAlternativeWins(t *testing.T) {
	type optUser struct{ ID string }
	app := newQuietApp()
	app.Provide(func(_ context.Context, d struct {
		Key bites.APIKeyCredential `header:"X-User-Key"`
	}) (optUser, error) {
		if d.Key == "u1" {
			return optUser{ID: "alice"}, nil
		}
		return optUser{}, bites.Unauthorized("bad")
	})
	app.Require(bites.AnyOf(
		bites.BearerToken(bites.NewSecret("tok")),
		bites.Authenticated[optUser](),
	)).Get("/me", func(_ context.Context, in struct {
		User bites.Opt[optUser]
	}) (string, error) {
		if u, ok := in.User.Get(); ok {
			return u.ID, nil
		}
		return "none", nil
	})
	srv := bitetest.New(t, app)
	// Bearer only -> Opt[optUser] is unset.
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {"Bearer tok"}}}); r.Status != 200 || r.Text() != `"none"` {
		t.Fatalf("bearer only: %d %s", r.Status, r.Text())
	}
	// Bearer + X-User-Key -> Alt 1 wins, Opt[optUser] still materialized for handler.
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {"Bearer tok"}, "X-User-Key": {"u1"}}}); r.Status != 200 || r.Text() != `"alice"` {
		t.Fatalf("bearer + user key: %d %s", r.Status, r.Text())
	}
}

// The scenarios of ADR 0121: a Guard is a Policy compiled at Registration and checked against a
// request that did not come through an HTTP route, so a gRPC call is decided by the same policies
// and Providers as an HTTP request.

// guardApp is an app with the Provider of polUser from a Bearer token, checked, and the Guard of p.
func guardApp(t *testing.T, o bites.Options, p bites.Policy, more ...bites.Policy) bites.Guard {
	t.Helper()
	if o.Clock == nil {
		o.Clock = bitetest.NewClock()
	}
	a := bites.New(o)
	a.Provide(polBearer(nil))
	g := a.Guard(p, more...)
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	return g
}

func bearer(tok string) bites.Header { return bites.Header{"authorization": {"Bearer " + tok}} }

func guardErr(t *testing.T, err error) *bites.GuardError {
	t.Helper()
	var ge *bites.GuardError
	if !errors.As(err, &ge) {
		t.Fatalf("Check returned %v, want a *bites.GuardError", err)
	}
	return ge
}

func TestAGuardDecidesACallWithTheAppsProvidersAndPolicies(t *testing.T) {
	g := guardApp(t, bites.Options{}, bites.Authenticated[polUser]())
	ctx := context.Background()

	t.Run("a call whose Bearer token the Provider accepts is allowed", func(t *testing.T) {
		if err := g.Check(ctx, bites.GuardRequest{Path: "/orders.Orders/Get", Header: bearer("bob")}); err != nil {
			t.Fatalf("Check = %v, want nil", err)
		}
	})
	t.Run("a call with no credential is a 401 that wraps ErrNoCredential", func(t *testing.T) {
		ge := guardErr(t, g.Check(ctx, bites.GuardRequest{Path: "/orders.Orders/Get"}))
		if ge.Status != 401 || !errors.Is(ge, bites.ErrNoCredential) {
			t.Fatalf("got status %d, ErrNoCredential %v; want 401 and true", ge.Status, errors.Is(ge, bites.ErrNoCredential))
		}
	})
	t.Run("a call with a token the Provider refuses is a 401 with the Provider's message", func(t *testing.T) {
		ge := guardErr(t, g.Check(ctx, bites.GuardRequest{Header: bearer("eve")}))
		if ge.Status != 401 || ge.Message != "the Bearer token is not valid" || errors.Is(ge, bites.ErrNoCredential) {
			t.Fatalf("got %d %q", ge.Status, ge.Message)
		}
	})
}

func TestAGuardsPolicyThatSaysNoIsA403NamingThePolicy(t *testing.T) {
	adminOnly := bites.Allow(func(_ context.Context, u polUser) error {
		if !u.Admin {
			return bites.Forbidden("only an admin may cancel an order").WithCode("not_admin")
		}
		return nil
	})
	g := guardApp(t, bites.Options{}, adminOnly)
	if err := g.Check(context.Background(), bites.GuardRequest{Header: bearer("ada")}); err != nil {
		t.Fatalf("the admin: Check = %v, want nil", err)
	}
	ge := guardErr(t, g.Check(context.Background(), bites.GuardRequest{Header: bearer("bob")}))
	if ge.Status != 403 || ge.Message != "only an admin may cancel an order" || ge.Code != "not_admin" {
		t.Fatalf("got %d %q %q", ge.Status, ge.Message, ge.Code)
	}
	if !strings.HasPrefix(inThisDir(ge.Policy), "bites_test.TestAGuardsPolicyThatSaysNoIsA403NamingThePolicy.func1 (at policy_test.go:") {
		t.Fatalf("Policy = %q", ge.Policy)
	}
}

func TestAGuardRunsEveryPolicyInOrderAndAnyOf(t *testing.T) {
	key := bites.NewSecret("k-123")
	g := guardApp(t, bites.Options{}, bites.AnyOf(bites.APIKey("X-API-Key", key), bites.Authenticated[polUser]()))
	ctx := context.Background()
	if err := g.Check(ctx, bites.GuardRequest{Header: bites.Header{"x-api-key": {"k-123"}}}); err != nil {
		t.Fatalf("the key: %v", err)
	}
	if err := g.Check(ctx, bites.GuardRequest{Header: bearer("bob")}); err != nil {
		t.Fatalf("the token: %v", err)
	}
	ge := guardErr(t, g.Check(ctx, bites.GuardRequest{}))
	if ge.Status != 401 || !errors.Is(ge, bites.ErrNoCredential) {
		t.Fatalf("neither: got %d", ge.Status)
	}
	ge = guardErr(t, g.Check(ctx, bites.GuardRequest{Header: bites.Header{"x-api-key": {"wrong"}}}))
	if ge.Status != 401 || ge.Message != "the API key is not valid" {
		t.Fatalf("a wrong key: got %d %q", ge.Status, ge.Message)
	}
}

func TestAGuardReadsBasicCredentials(t *testing.T) {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Provide(func(_ context.Context, c bites.BasicCredential) (polUser, error) {
		if c.User == "ada" && c.Password == "pw" {
			return polUser{ID: "ada"}, nil
		}
		return polUser{}, bites.Unauthorized("wrong password")
	})
	g := a.Guard(bites.Authenticated[polUser]())
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(context.Background(), bites.GuardRequest{Header: bites.Header{"Authorization": {"Basic YWRhOnB3"}}}); err != nil {
		t.Fatalf("Check = %v", err)
	}
}

func TestAGuardsPolicySeesTheRequestThroughTheRequestView(t *testing.T) {
	type seen struct {
		method, path, query, host, auth, cookie, scheme, id, publicURL string
		headers                                                        int
		remote                                                         netip.AddrPort
		client                                                         netip.Addr
		chains                                                         int
		attrs                                                          int
	}
	var got seen
	var kept bites.Request
	chain := [][]*x509.Certificate{{&x509.Certificate{}}}
	look := bites.Allow(func(_ context.Context, r bites.Request) error {
		kept = r
		c, _ := r.Cookie("sid")
		r.SetRequestID("req-7")
		observe.SetTrace(r, observe.Trace{})
		r.AddLogAttrs(slog.String("k", "v"))
		n := 0
		for range r.Headers() {
			n++
		}
		got = seen{r.Method(), r.Path(), r.RawQuery(), r.Host(), r.Header("Authorization"), c, r.Scheme(), r.RequestID(), r.PublicURL("/x"), n, r.RemoteAddr(), r.ClientAddr(), len(r.VerifiedChains()), len(r.AppendLogAttrs(nil))}
		return nil
	})
	g := guardApp(t, bites.Options{TrustedProxies: bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}}, look)
	peer := netip.MustParseAddrPort("10.1.2.3:4567")
	err := g.Check(context.Background(), bites.GuardRequest{
		Path:           "/orders.Orders/Get",
		Header:         bites.Header{"authorization": {"Bearer bob"}, "cookie": {"sid=s1"}, "host": {"api.example"}, "x-forwarded-for": {"203.0.113.9"}},
		Peer:           peer,
		TLS:            true,
		VerifiedChains: chain,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := seen{"POST", "/orders.Orders/Get", "", "api.example", "Bearer bob", "s1", "https", "req-7", "https://api.example/x", 4, peer, netip.MustParseAddr("203.0.113.9"), 1, 1}
	if got != want {
		t.Fatalf("\n got  %+v\n want %+v", got, want)
	}
	if kept.RemoteAddr().IsValid() || kept.RequestID() != "" || kept.VerifiedChains() != nil || kept.Scheme() != "" {
		t.Fatal("a Request kept past Check still reads its connection")
	}
}

func TestAGuardRefusesAHeaderThatWouldForgeALine(t *testing.T) {
	g := guardApp(t, bites.Options{}, bites.Authenticated[polUser]())
	for name, h := range map[string]bites.Header{
		"a value with a line break":  {"x-note": {"a\r\nAuthorization: Bearer ada"}},
		"a value with a NUL":         {"x-note": {"a\x00"}},
		"a value with a control":     {"x-note": {"a\x01b"}},
		"a value with a DEL":         {"x-note": {"a\x7fb"}},
		"a name that is not a token": {"bad name": {"v"}},
	} {
		t.Run(name, func(t *testing.T) {
			ge := guardErr(t, g.Check(context.Background(), bites.GuardRequest{Header: h}))
			if ge.Status != 400 {
				t.Fatalf("status %d, want 400", ge.Status)
			}
		})
	}
}

func TestAGuardReadsAHeaderValueWithATab(t *testing.T) {
	g := guardApp(t, bites.Options{}, bites.Authenticated[polUser]())
	h := bearer("bob")
	h["x-note"] = []string{"a\tb"}
	if err := g.Check(context.Background(), bites.GuardRequest{Header: h}); err != nil {
		t.Fatal(err)
	}
}

func TestAGuardResolvesAnErrorAsAnHTTPRouteWould(t *testing.T) {
	errDown := errors.New("the token store is down")
	errMapped := errors.New("rate limited by the partner")
	fail := func(err error) bites.Policy {
		return bites.Allow(func(context.Context, struct{}) error { return err })
	}
	o := bites.Options{ErrorMapper: func(err error) *bites.StatusError {
		if errors.Is(err, errMapped) {
			return bites.TooManyRequests("slow down")
		}
		return nil
	}}
	t.Run("an error with no status is a 500 with no message, the cause kept in Err", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(errDown)).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 500 || ge.Message != "" || !errors.Is(ge, errDown) {
			t.Fatalf("got %d %q", ge.Status, ge.Message)
		}
	})
	t.Run("an InternalServerError's text is for the log and is not the Message", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(bites.InternalServerError("table users_secret is gone"))).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 500 || ge.Message != "" || !strings.Contains(ge.Error(), "users_secret") {
			t.Fatalf("got %d %q, Error %q", ge.Status, ge.Message, ge.Error())
		}
	})
	t.Run("an error the app's ErrorMapper maps has the mapped status", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(errMapped)).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 429 || ge.Message != "slow down" {
			t.Fatalf("got %d %q", ge.Status, ge.Message)
		}
	})
	t.Run("a located input error is a 400 listing the field", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(bites.InvalidAt("header.x-tenant", "must name a tenant"))).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 400 || len(ge.Fields) != 1 || ge.Fields[0] != (bites.FieldError{Location: "header.x-tenant", Message: "must name a tenant"}) {
			t.Fatalf("got %d %+v", ge.Status, ge.Fields)
		}
	})
}

func TestAGuardThatIsNotCompiledNeverAllows(t *testing.T) {
	mustPanic := func(t *testing.T, want string, f func()) {
		t.Helper()
		defer func() {
			v := recover()
			if v == nil || !strings.Contains(v.(string), want) {
				t.Fatalf("panic %v, want one containing %q", v, want)
			}
		}()
		f()
	}
	t.Run("the zero Guard panics", func(t *testing.T) {
		mustPanic(t, "the zero Guard", func() { _ = bites.Guard{}.Check(context.Background(), bites.GuardRequest{}) })
	})
	t.Run("a Guard checked before app.Check panics", func(t *testing.T) {
		a := bites.New()
		g := a.Guard(bites.BearerToken(bites.NewSecret("t")))
		mustPanic(t, "before app.Check", func() { _ = g.Check(context.Background(), bites.GuardRequest{}) })
	})
	t.Run("a Guard app.Check refused panics", func(t *testing.T) {
		a := bites.New()
		g := a.Guard(bites.Authenticated[polUser]())
		if a.Check() == nil {
			t.Fatal("Check accepted a policy whose type nothing provides")
		}
		mustPanic(t, "a Guard that app.Check refused", func() { _ = g.Check(context.Background(), bites.GuardRequest{}) })
	})
}

func TestAGuardLeavesTheAPIDocumentAndTheHTTPRoutesAsTheyWere(t *testing.T) {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Provide(polBearer(nil))
	a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	before, err := func() ([]byte, error) {
		b := bites.New(bites.Options{Clock: bitetest.NewClock()})
		b.Provide(polBearer(nil))
		b.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		return b.OpenAPIDocument()
	}()
	if err != nil {
		t.Fatal(err)
	}
	a.Guard(bites.Authenticated[polUser]())
	after, err := a.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("the Guard changed the API document:\n%s\n%s", before, after)
	}
}

func TestGuardResolveReturnsTheProvidedValueOnceAndSupportsOptUnderAnyOf(t *testing.T) {
	var calls atomic.Int64
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Provide(polBearer(&calls))
	g := a.Guard(bites.Allow(func(_ context.Context, u polUser) error {
		if !u.Admin {
			return bites.Forbidden("admins only")
		}
		return nil
	}))
	anyG := a.Guard(bites.AnyOf(bites.Authenticated[polUser](), bites.APIKey("X-API-Key", bites.NewSecret("k"))))
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}

	u, err := g.Resolve[polUser](context.Background(), bites.GuardRequest{
		Header: bites.Header{"Authorization": {"Bearer ada"}},
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if u.ID != "ada" || !u.Admin || calls.Load() != 1 {
		t.Fatalf("got %+v calls=%d, want ada/admin calls=1", u, calls.Load())
	}

	// Denied request returns zero value and GuardError.
	if _, err := g.Resolve[polUser](context.Background(), bites.GuardRequest{
		Header: bites.Header{"Authorization": {"Bearer bob"}},
	}); err == nil {
		t.Fatal("expected 403 error for bob")
	}

	// Opt[polUser] under AnyOf: present when Bearer succeeded, absent when APIKey succeeded.
	ou, err := anyG.Resolve[bites.Opt[polUser]](context.Background(), bites.GuardRequest{
		Header: bites.Header{"Authorization": {"Bearer bob"}},
	})
	if v, ok := ou.Get(); err != nil || !ok || v.ID != "bob" {
		t.Fatalf("AnyOf Bearer branch: got %+v err=%v", ou, err)
	}
	ou2, err := anyG.Resolve[bites.Opt[polUser]](context.Background(), bites.GuardRequest{
		Header: bites.Header{"X-API-Key": {"k"}},
	})
	if _, ok := ou2.Get(); err != nil || ok {
		t.Fatalf("AnyOf APIKey branch: got %+v err=%v, want unset Opt", ou2, err)
	}

	// Non-Opt T under AnyOf returns an explicit error instead of silently returning zero T
	// when the alternative without T allowed the request.
	if _, err := anyG.Resolve[polUser](context.Background(), bites.GuardRequest{
		Header: bites.Header{"X-API-Key": {"k"}},
	}); err == nil {
		t.Fatal("expected error for non-Opt Resolve[polUser] when AnyOf allowed without resolving polUser")
	} else {
		ge := guardErr(t, err)
		if ge.Status != 500 || !strings.Contains(ge.Err.Error(), "Opt[") {
			t.Fatalf("got status=%d err=%v, want 500 suggesting Opt[T]", ge.Status, ge.Err)
		}
	}

	// Asking for a type the Guard's policies do not provide panics clearly.
	defer func() {
		v := recover()
		if v == nil || !strings.Contains(v.(string), "the Guard's policies do not provide") {
			t.Fatalf("panic = %v, want clear missing-type message", v)
		}
	}()
	_, _ = g.Resolve[Empty](context.Background(), bites.GuardRequest{})
}

func TestAGuardRequestKeptConcurrentlyDoesNotRaceOrPanicOnRelease(t *testing.T) {
	var wg sync.WaitGroup
	a := bites.New(bites.Options{
		Clock:  bitetest.NewClock(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	g := a.Guard(bites.Allow(func(_ context.Context, r bites.Request) error {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 64 {
				_ = r.RemoteAddr()
				_ = r.ClientAddr()
				_ = r.Scheme()
				_ = r.VerifiedChains()
				_ = r.Header("x-test")
				observe.SetTrace(r, observe.Trace{})
			}
		}()
		return nil
	}))
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	for range 64 {
		if err := g.Check(context.Background(), bites.GuardRequest{
			Peer:   netip.MustParseAddrPort("127.0.0.1:4321"),
			TLS:    true,
			Header: bites.Header{"X-Test": {"ok"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}

func TestAGuardRespectsTrustedProxiesUnixSocketsForZeroPeer(t *testing.T) {
	run := func(t *testing.T, tp bites.TrustedProxies) netip.Addr {
		t.Helper()
		var got netip.Addr
		a := bites.New(bites.Options{
			Clock:          bitetest.NewClock(),
			Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
			TrustedProxies: tp,
		})
		g := a.Guard(bites.Allow(func(_ context.Context, r bites.Request) error {
			got = r.ClientAddr()
			return nil
		}))
		if err := a.Check(); err != nil {
			t.Fatal(err)
		}
		if err := g.Check(context.Background(), bites.GuardRequest{
			Header: bites.Header{"X-Forwarded-For": {"198.51.100.7"}},
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := run(t, bites.TrustedProxies{UnixSockets: true}); got != netip.MustParseAddr("198.51.100.7") {
		t.Fatalf("with UnixSockets: ClientAddr = %v, want 198.51.100.7", got)
	}
	if got := run(t, bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}); got.IsValid() {
		t.Fatalf("without UnixSockets: ClientAddr = %v, want invalid zero Addr", got)
	}
}

func TestAGuardHeaderValidationIsDeterministicAcrossMixedCaseKeys(t *testing.T) {
	var seen string
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	g := a.Guard(bites.Allow(func(_ context.Context, r bites.Request) error {
		seen = r.Header("x-dup")
		return nil
	}))
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	hdr := bites.Header{
		"X-Dup": {"upper"},
		"x-dup": {"lower"},
		"X-DUP": {"allcaps"},
	}
	var first string
	for i := range 50 {
		if err := g.Check(context.Background(), bites.GuardRequest{Header: hdr}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = seen
		} else if seen != first {
			t.Fatalf("iteration %d: got %q, want deterministic %q", i, seen, first)
		}
	}
}

type polShared struct{ N int64 }

// needsShared is a policy that needs a Tenant and the credential K stands for.
func needsShared[K any](_ context.Context, _ struct {
	T polShared
	K K
}) error {
	return nil
}

func TestAProviderNeededByTwoAnyOfAlternativesRunsOnce(t *testing.T) {
	type sess struct{}
	type tok struct{}
	var made, after atomic.Int64
	app := newQuietApp()
	app.Provide(func(context.Context, struct{}) (polShared, error) { return polShared{made.Add(1)}, nil })
	app.Provide(func(_ context.Context, _ struct {
		K bites.APIKeyCredential `cookie:"sid"`
	}) (sess, error) {
		return sess{}, nil
	})
	app.Provide(func(_ context.Context, _ bites.BearerCredential) (tok, error) { return tok{}, nil })
	app.Require(
		bites.AnyOf(bites.Allow(needsShared[sess]), bites.Allow(needsShared[tok]), bites.APIKey("X-Key", bites.NewSecret("k"))),
		bites.Allow(func(context.Context, struct{}) error { after.Add(1); return nil }),
	).Get("/x", func(_ context.Context, in struct{ T bites.Opt[polShared] }) (string, error) {
		v, _ := in.T.Get()
		return fmt.Sprint("tenant ", v.N), nil
	})
	srv := bitetest.New(t, app)
	for _, c := range []struct {
		name, header, value string
		status              int
	}{
		{"the first alternative", "Cookie", "sid=1", 200},
		{"the second, after the first made the tenant", "Authorization", "Bearer abc", 200},
		{"the third, which needs no tenant", "X-Key", "k", 200},
		{"none", "X-None", "1", 401},
	} {
		made.Store(0)
		after.Store(0)
		r := srv.Do(bitetest.Request{Method: "GET", Target: "/x", Header: map[string][]string{c.header: {c.value}}})
		if r.Status != c.status || made.Load() != 1 {
			t.Errorf("%s: %d %s, the Provider of the tenant ran %d times, want once", c.name, r.Status, r.Text(), made.Load())
		}
		if c.status == 200 && (r.Text() != `"tenant 1"` || after.Load() != 1) {
			t.Errorf("%s: the handler saw %s, the next policy ran %d times", c.name, r.Text(), after.Load())
		}
	}
}

func TestAnAnyOfAlternativeThatReadsARequiredHeaderIsRefusedWhenAnotherFollowsItUnlessThatOneRequiresItToo(t *testing.T) {
	type sess struct{}
	type tok struct{}
	app := func(provide func(*bites.App), p func() bites.Policy) error {
		a := newQuietApp()
		a.Provide(func(_ context.Context, _ bites.BearerCredential) (tok, error) { return tok{}, nil })
		provide(a)
		a.Require(p()).Get("/x", polPlain)
		return a.Check()
	}
	required := func(a *bites.App) {
		a.Provide(func(_ context.Context, _ struct {
			K string `header:"X-Key"`
		}) (sess, error) {
			return sess{}, nil
		})
	}
	optional := func(a *bites.App) {
		a.Provide(func(_ context.Context, _ struct {
			K bites.Opt[string] `header:"X-Key"`
		}) (sess, error) {
			return sess{}, nil
		})
	}
	both := func() bites.Policy { return bites.AnyOf(bites.Authenticated[sess](), bites.Authenticated[tok]()) }
	if err := app(required, both); err == nil || !strings.Contains(err.Error(), "alternative 1 reads header X-Key") || !strings.Contains(err.Error(), "alternative 2 is never tried") {
		t.Errorf("a required header before another alternative: %v", err)
	}
	if err := app(optional, both); err != nil {
		t.Errorf("an Opt header: %v", err)
	}
	last := func() bites.Policy { return bites.AnyOf(bites.Authenticated[tok](), bites.Authenticated[sess]()) }
	if err := app(required, last); err != nil {
		t.Errorf("a required header in the last alternative: %v", err)
	}
	// The tenant every alternative needs is what the route asks of every request.
	shared := func(a *bites.App) {
		a.Provide(func(_ context.Context, _ struct {
			T int64 `header:"X-Tenant"`
		}) (polShared, error) {
			return polShared{}, nil
		})
		a.Provide(func(_ context.Context, _ bites.BasicCredential) (sess, error) { return sess{}, nil })
	}
	if err := app(shared, func() bites.Policy { return bites.AnyOf(bites.Allow(needsShared[sess]), bites.Allow(needsShared[tok])) }); err != nil {
		t.Errorf("a header every alternative requires: %v", err)
	}
	if err := app(shared, func() bites.Policy {
		return bites.AnyOf(bites.Allow(needsShared[sess]), bites.Allow(needsShared[tok]), bites.APIKey("X-Key", bites.NewSecret("k")))
	}); err == nil || !strings.Contains(err.Error(), "alternative 1 reads header X-Tenant") || !strings.Contains(err.Error(), "alternative 3 is never tried") {
		t.Errorf("a header the last alternative does not require: %v", err)
	}
}
