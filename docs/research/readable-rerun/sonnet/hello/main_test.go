package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestHelloWithoutNameGreetsTheWorld(t *testing.T) {
	c := bitetest.New(t, newApp())
	r := c.Get("/hello").Expect(200)
	if got := string(r.Body); got != `{"message":"hello world"}` {
		t.Fatalf("body = %s", got)
	}
}

func TestHelloWithNameGreetsIt(t *testing.T) {
	c := bitetest.New(t, newApp())
	r := c.Get("/hello?name=x").Expect(200)
	if got := string(r.Body); got != `{"message":"hello x"}` {
		t.Fatalf("body = %s", got)
	}
}

func TestAKnownUserIsAnswered(t *testing.T) {
	c := bitetest.New(t, newApp())
	u := bitetest.JSON[User](c.Get("/users/1").Expect(200))
	if u.ID != 1 || u.Name != "Ada" {
		t.Fatalf("user = %+v", u)
	}
}

func TestAnUnknownUserIsA404ProblemJSON(t *testing.T) {
	c := bitetest.New(t, newApp())
	r := c.Get("/users/9").Expect(404)
	if ct := r.Get("content-type"); !strings.HasPrefix(ct, "application/problem+json") {
		t.Fatalf("content type = %q", ct)
	}
}

func TestANameOf65CharactersIsA400NamingTheQueryField(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/hello?name=" + strings.Repeat("a", 65)).Expect(400).ExpectInvalid("query.name")
}
