package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// bitetest.New runs the app's Check, so one test that builds the client turns every mismatch in
// the app's types into a failing test (ADR 0007); the same app is then driven over memory (ADR 0027).
func TestAUserIsReadWithAnExpandedFlagAndAMissingOneIsA404(t *testing.T) {
	c := bitetest.New(t, newApp())

	got := c.Get("/users/1?expand=true").Expect(200).Text()
	if want := `{"id":1,"name":"Ada","admin":true}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got := c.Get("/users/1").Expect(200).JSON[User](); got.Admin {
		t.Fatalf("an admin without ?expand=true: %+v", got)
	}

	r := c.Get("/users/9").Expect(404)
	if want := `{"title":"Not Found","status":404,"detail":"no such user"}`; r.Text() != want {
		t.Fatalf("got %s, want %s", r.Text(), want)
	}
}

func TestAPathIdThatIsNotANumberIsA400NamingPathId(t *testing.T) {
	c := bitetest.New(t, newApp())

	r := c.Get("/users/abc").Expect(400).ExpectHeader("Content-Type", "application/problem+json").ExpectInvalid("path.id")
	want := `{"title":"Bad Request","status":400,"detail":"path.id: expected an integer","errors":[{"location":"path.id","message":"expected an integer","rule":"type"}]}`
	if r.Text() != want {
		t.Fatalf("got %s, want %s", r.Text(), want)
	}
}

func TestAUserIsCreatedWithItsLocationAndABlankNameIsA400NamingBodyName(t *testing.T) {
	c := bitetest.New(t, newApp())

	var create CreateUser
	create.Body.Name = "Grace"
	r := c.Post("/users", create.Body).Expect(201).ExpectHeader("Location", "/users/2")
	if want := `{"id":2,"name":"Grace"}`; r.Text() != want {
		t.Fatalf("got %s, want %s", r.Text(), want)
	}
	c.Get("/users/2").Expect(200)

	create.Body.Name = ""
	c.Post("/users", create.Body).ExpectInvalid("body.name")
}

// A route whose Input does not fit its pattern is a refusal before the first request, naming the
// route and the field (ADR 0007); Check returns it where a test can read it.
func TestARouteWhoseInputHasNoFieldForItsPathParameterIsRefused(t *testing.T) {
	app := bites.New()
	app.Public().Get("/users/{id}", func(context.Context, struct{}) (User, error) { return User{}, nil })

	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("Check returned %v, want a refusal naming the path parameter id", err)
	}
}

// The API document is the contract clients are built from, so it is held to a file in the
// repository: a change to a handler's types fails here with the lines that moved. Regenerate the
// file with BITETEST_UPDATE=1 go test ./examples/users.
func TestTheAPIDocumentIsTheOneInTestdata(t *testing.T) {
	app := newApp()
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users", Version: "1"})
	bitetest.Document(t, app, "testdata/openapi.json")
}
