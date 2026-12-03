//go:build ignore

package main

import (
	"strings"
	"testing"

	"bites.dev/bites/bitetest"
)

func TestHelloDefaultsToWorld(t *testing.T) {
	c := bitetest.New(t, newApp())
	got := bitetest.Body[Greeting](c.Get("/hello").Expect(200))
	if got.Message != "hello, world" {
		t.Fatalf("message = %q", got.Message)
	}
}

func TestHelloUsesTheName(t *testing.T) {
	c := bitetest.New(t, newApp())
	got := bitetest.Body[Greeting](c.Get("/hello?name=ada").Expect(200))
	if got.Message != "hello, ada" {
		t.Fatalf("message = %q", got.Message)
	}
}

func TestANameOver64CharactersIsA400NamingQueryName(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/hello?name=" + strings.Repeat("a", 65)).Problem(400).HasLocation("query.name")
}

func TestAUserThatDoesNotExistIsA404Problem(t *testing.T) {
	c := bitetest.New(t, newApp())
	p := c.Get("/users/2").Problem(404)
	if p.Detail != "user 2 does not exist" {
		t.Fatalf("detail = %q", p.Detail)
	}
}

func TestAPathIdThatIsNotANumberIsA400NamingPathId(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/users/abc").Problem(400).HasLocation("path.id")
}

func TestAKnownUser(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := bitetest.Body[User](c.Get("/users/1").Expect(200)); got.Name != "ada" {
		t.Fatalf("user = %+v", got)
	}
}
