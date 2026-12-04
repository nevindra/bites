package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestHelloDefaultsToWorld(t *testing.T) {
	c := bitetest.New(t, newApp())
	got := bitetest.JSON[Greeting](c.Get("/hello").Expect(200))
	if got.Message != "hello world" {
		t.Fatalf("message = %q", got.Message)
	}
	if body := c.Get("/hello").Text(); body != `{"message":"hello world"}` {
		t.Fatalf("body = %s", body)
	}
}

func TestHelloWithName(t *testing.T) {
	c := bitetest.New(t, newApp())
	got := bitetest.JSON[Greeting](c.Get("/hello?name=x").Expect(200))
	if got.Message != "hello x" {
		t.Fatalf("message = %q", got.Message)
	}
}

func TestKnownUser(t *testing.T) {
	c := bitetest.New(t, newApp())
	got := bitetest.JSON[User](c.Get("/users/1").Expect(200))
	if got.ID != 1 || got.Name != "Ada" {
		t.Fatalf("user = %+v", got)
	}
	got = bitetest.JSON[User](c.Get("/users/2").Expect(200))
	if got.Name != "Grace" {
		t.Fatalf("user = %+v", got)
	}
}

func TestUnknownUserIs404ProblemJSON(t *testing.T) {
	c := bitetest.New(t, newApp())
	r := c.Get("/users/99").Expect(404)
	r.ExpectHeader("Content-Type", "application/problem+json")
}

func TestLongNameIs400NamingQueryName(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/hello?name=" + strings.Repeat("a", 65)).ExpectInvalid("query.name")
	c.Get("/hello?name=" + strings.Repeat("a", 64)).Expect(200)
}

func TestTheWireNamesAreTheTasksNames(t *testing.T) {
	c := bitetest.New(t, newApp())
	if body := c.Get("/users/1").Expect(200).Text(); body != `{"id":1,"name":"Ada"}` {
		t.Fatalf("body = %s", body)
	}
}

func TestTheLimitCountsCharactersNotBytes(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/hello?name=" + strings.Repeat("%C3%A9", 64)).Expect(200) // 64 characters, 128 bytes
	c.Get("/hello?name=" + strings.Repeat("%C3%A9", 65)).ExpectInvalid("query.name")
}
