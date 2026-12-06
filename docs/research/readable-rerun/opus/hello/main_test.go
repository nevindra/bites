package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestHelloWithoutANameGreetsTheWorld(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := c.Get("/hello").Expect(200).Text(); got != `{"message":"hello world"}` {
		t.Fatalf("body = %s", got)
	}
}

func TestHelloWithANameGreetsIt(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := bitetest.JSON[Greeting](c.Get("/hello?name=x").Expect(200)); got.Message != "hello x" {
		t.Fatalf("message = %q", got.Message)
	}
}

func TestAKnownUserIsAnsweredWithTheRightName(t *testing.T) {
	c := bitetest.New(t, newApp())
	if got := bitetest.JSON[User](c.Get("/users/2").Expect(200)); got.ID != 2 || got.Name != "Grace" {
		t.Fatalf("user = %+v", got)
	}
}

func TestAnUnknownUserIsA404ProblemJSON(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/users/3").Expect(404).ExpectHeader("Content-Type", "application/problem+json")
}

func TestANameOf65CharactersIsA400NamingTheQueryField(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/hello?name=" + strings.Repeat("a", 65)).ExpectInvalid("query.name")
}
