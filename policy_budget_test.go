package bites

import (
	"context"
	"testing"
)

// The allocation cost of a policy (ADR 0102, a row of ADR 0003): a policy is one more step of the
// route's Providers, whose dependencies live on its frame, so a route with policies costs what the
// same route with its Providers costs, and a Public route costs nothing at all.

func TestATypedJSONPOSTBehindPoliciesStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhZGEifQ.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	bearer := func(_ context.Context, tok BearerCredential) (budgetUser, error) {
		if string(tok) != token {
			return budgetUser{}, Unauthorized("the token is not valid")
		}
		return budgetUser{ID: "ada"}, nil
	}
	anyone := func(context.Context, struct{}) error { return nil }
	isAda := func(_ context.Context, u budgetUser) error {
		if u.ID != "ada" {
			return Forbidden("only ada")
		}
		return nil
	}
	admin := func(_ context.Context, d struct {
		Role string `header:"X-Role"`
	}) error {
		if d.Role != "admin" {
			return Forbidden("not an admin")
		}
		return nil
	}
	for _, tc := range []struct {
		name, extra string
		reg         func(a *App)
	}{
		{"a Public route", "", func(a *App) { a.Public().Post("/users/{id}", budgetHandler) }},
		{"a policy with no dependency", "", func(a *App) { a.Require(Allow(anyone)).Post("/users/{id}", budgetHandler) }},
		{"a policy that reads the User of a BearerCredential Provider, which the Input reads too", "Authorization: Bearer " + token + "\r\n", func(a *App) {
			a.Provide(bearer)
			a.Require(Allow(isAda)).Post("/users/{id}", budgetAuthedHandler)
		}},
		{"a policy that reads the User the Input does not read", "Authorization: Bearer " + token + "\r\n", func(a *App) {
			a.Provide(bearer)
			a.Require(Allow(isAda)).Post("/users/{id}", budgetHandler)
		}},
		{"three policies, a group's and the route's, one reading a header field", "Authorization: Bearer " + token + "\r\nX-Role: admin\r\n", func(a *App) {
			a.Provide(bearer)
			g := a.Require(Allow(anyone), Allow(admin)).Group("/users")
			g.Require(Allow(isAda)).Post("/{id}", budgetAuthedHandler)
		}},
	} {
		c := memRigWith(t, nil, tc.reg)
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0102: a policy is a step on the stack)", tc.name, got)
		}
	}
}

// A denial is an error answer, which pays for its problem+json as any client error does
// (ADR 0003). The attribute that names the policy for the access log goes into the request's list,
// whose room is kept from one request to the next, so it adds nothing.
func TestADenialByAPolicyCostsNoMoreThanAForbiddenFromTheHandler(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	deny := func(context.Context, struct{}) error { return Forbidden("no") }
	handlerDenies := func(context.Context, struct {
		Q string `query:"q"` // text, so the handler's route makes the slab a policy's chain makes
	}) (string, error) {
		return "", Forbidden("no")
	}
	measure := func(reg func(a *App)) float64 {
		c := memRigWith(t, nil, reg)
		return keepAlive(t, c, postWith("/x?q=a", "", "{}"), "HTTP/1.1 403 Forbidden")
	}
	byHandler := measure(func(a *App) { a.Public().Post("/x", handlerDenies) })
	byPolicy := measure(func(a *App) { a.Require(Allow(deny)).Post("/x", handlerDenies) })
	t.Logf("a 403 from the handler: %v allocations; from a policy: %v", byHandler, byPolicy)
	if byPolicy > byHandler {
		t.Errorf("a denial by a policy allocates %v, more than the handler's %v", byPolicy, byHandler)
	}
}
