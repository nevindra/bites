//go:build ignore

package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestHelloDefaultsToWorld(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := c.Get("/hello").Expect(200).Text(); got != `{"message":"hello world"}` {
		t.Fatalf("got %s", got)
	}
}

func TestHelloGreetsTheName(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := bitetest.JSON[Greeting](c.Get("/hello?name=x").Expect(200)); got.Message != "hello x" {
		t.Fatalf("got %+v", got)
	}
}

func TestAKnownUserIsAnswered(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := bitetest.JSON[User](c.Get("/users/1").Expect(200)); got.Name != "Ada" {
		t.Fatalf("got %+v", got)
	}
}

func TestAnUnknownUserIsA404Problem(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/users/99").Expect(404).ExpectHeader("Content-Type", "application/problem+json")
}

func TestANameOver64CharactersIsA400NamingQueryName(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/hello?name=" + strings.Repeat("a", 65)).ExpectInvalid("query.name")
}
